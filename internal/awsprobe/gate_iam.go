package awsprobe

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/culiops/culibox/internal/awshost"
)

// simulateBatch caps the ActionNames of one SimulatePrincipalPolicy request.
// The API documents no cap; a batch keeps each request small, and every
// batch must succeed or the whole simulation is an error.
const simulateBatch = 100

type gateIAMClient interface {
	iam.ListRolePoliciesAPIClient
	iam.ListAttachedRolePoliciesAPIClient
	iam.SimulatePrincipalPolicyAPIClient
	GetRole(context.Context, *iam.GetRoleInput, ...func(*iam.Options)) (*iam.GetRoleOutput, error)
	GetRolePolicy(context.Context, *iam.GetRolePolicyInput, ...func(*iam.Options)) (*iam.GetRolePolicyOutput, error)
	GetPolicy(context.Context, *iam.GetPolicyInput, ...func(*iam.Options)) (*iam.GetPolicyOutput, error)
	GetPolicyVersion(context.Context, *iam.GetPolicyVersionInput, ...func(*iam.Options)) (*iam.GetPolicyVersionOutput, error)
}

type gateSTSClient interface {
	GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error)
}

type iamGate struct {
	iam gateIAMClient
	sts gateSTSClient
}

// NewIAMGate is the SDK-backed GateAPI, calling AWS with the permission set's
// own credentials. Errors are returned wrapped, never swallowed, so Gate can
// classify them; a missing field in a reply is an error. The client config is
// the SDK's load of the binding's source profile (host shared files, ca_bundle,
// retry settings), the same profile the broker's SSO and STS clients read, with
// only the credentials and region fixed. That includes the profile's endpoint_url:
// whoever can write the host's AWS config already controls the minter's clients on
// this profile, so this adds no privilege, but a local endpoint there answers the
// gate too. A config that cannot load is an error, which the caller treats as
// unverified.
func NewIAMGate(ctx context.Context, creds aws.Credentials, region, sourceProfile string) (GateAPI, error) {
	cfg, err := gateConfig(ctx, creds, region, sourceProfile)
	if err != nil {
		return nil, err
	}
	return iamGate{iam: iam.NewFromConfig(cfg), sts: sts.NewFromConfig(cfg)}, nil
}

// RolePolicy is one policy of a role: its document and, for an attached managed
// policy, its ARN. ARN is "" for an inline policy.
type RolePolicy struct{ ARN, Doc string }

// PolicyDocReader is what the guardrail check reads from IAM: every policy of a
// role, and one managed policy's default document (the workload boundary, which
// is attached to no role the check reads).
type PolicyDocReader interface {
	RolePolicies(ctx context.Context, roleName string) ([]RolePolicy, error)
	ManagedPolicyDoc(ctx context.Context, arn string) (string, error)
}

// NewIAMPolicyDocs is the SDK-backed PolicyDocReader, built from the same
// config as NewIAMGate.
func NewIAMPolicyDocs(ctx context.Context, creds aws.Credentials, region, sourceProfile string) (PolicyDocReader, error) {
	cfg, err := gateConfig(ctx, creds, region, sourceProfile)
	if err != nil {
		return nil, err
	}
	return iamGate{iam: iam.NewFromConfig(cfg), sts: sts.NewFromConfig(cfg)}, nil
}

// ConfigFor is the client config the readers here use, for a caller that reads
// another AWS service in the same way.
func ConfigFor(ctx context.Context, creds aws.Credentials, region, sourceProfile string) (aws.Config, error) {
	return gateConfig(ctx, creds, region, sourceProfile)
}

// gateConfig loads sourceProfile with creds as a static provider (it wins over
// any environment or profile credentials) and region. Naming the profile also
// stops a daemon AWS_PROFILE that names a missing profile from failing the load.
func gateConfig(ctx context.Context, creds aws.Credentials, region, sourceProfile string) (aws.Config, error) {
	opts := append(awshost.LoadOpts(), awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken)))
	if sourceProfile != "" {
		opts = append(opts, awsconfig.WithSharedConfigProfile(sourceProfile))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return aws.Config{}, fmt.Errorf("load AWS config for the gate: %w", err)
	}
	return cfg, nil
}

func (g iamGate) CallerARN(ctx context.Context) (string, error) {
	out, err := g.sts.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", fmt.Errorf("sts:GetCallerIdentity: %w", err)
	}
	return aws.ToString(out.Arn), nil
}

func (g iamGate) RoleARN(ctx context.Context, roleName string) (string, error) {
	out, err := g.iam.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String(roleName)})
	if err != nil {
		return "", fmt.Errorf("iam:GetRole: %w", err)
	}
	if out.Role == nil || aws.ToString(out.Role.Arn) == "" {
		return "", errors.New("iam:GetRole: reply has no role ARN")
	}
	return aws.ToString(out.Role.Arn), nil
}

// policyDocsParallel bounds the IAM reads RolePolicies has in flight at once.
// IAM has one region, so each read is a round trip there: about 285 ms from
// Singapore (measured 2026-12-05). Read one after another, a role with six
// managed policies took about 4 s, which with the sign-in passed the guardrail
// check's deadline every time (#331). If IAM throttles, the SDK retries within
// the deadline and otherwise the call fails: the check then reads unverified and
// a grant mints the full policy.
const policyDocsParallel = 8

// PolicyDocs is the documents of RolePolicies, in its order.
func (g iamGate) PolicyDocs(ctx context.Context, roleName string) ([]string, error) {
	ps, err := g.RolePolicies(ctx, roleName)
	if err != nil {
		return nil, err
	}
	docs := make([]string, len(ps))
	for i, p := range ps {
		docs[i] = p.Doc
	}
	return docs, nil
}

// RolePolicies returns every inline policy and the default version of every
// attached managed policy, reading every page. Any failure fails the whole
// call: a dropped Allow document would make the gate laxer. The two lists are
// read together, then the documents, at most policyDocsParallel at once; the
// result keeps the order inline documents first, each list in its own order.
func (g iamGate) RolePolicies(ctx context.Context, roleName string) ([]RolePolicy, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu    sync.Mutex
		first error
	)
	fail := func(err error) {
		mu.Lock()
		if first == nil {
			first = err
			cancel() // the other reads stop: their errors are not the cause
		}
		mu.Unlock()
	}
	var names, arns []string
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		var err error
		if names, err = g.inlineNames(ctx, roleName); err != nil {
			fail(err)
		}
	}()
	go func() {
		defer wg.Done()
		var err error
		if arns, err = g.attachedARNs(ctx, roleName); err != nil {
			fail(err)
		}
	}()
	wg.Wait()
	if first != nil {
		return nil, first
	}
	out := make([]RolePolicy, len(names)+len(arns))
	sem := make(chan struct{}, policyDocsParallel)
	read := func(i int, arn string, f func() (string, error)) {
		defer wg.Done()
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			fail(ctx.Err())
			return
		}
		defer func() { <-sem }()
		d, err := f()
		if err != nil {
			fail(err)
			return
		}
		out[i] = RolePolicy{ARN: arn, Doc: d}
	}
	for i, name := range names {
		wg.Add(1)
		go read(i, "", func() (string, error) { return g.inlineDoc(ctx, roleName, name) })
	}
	for i, arn := range arns {
		wg.Add(1)
		go read(len(names)+i, arn, func() (string, error) { return g.ManagedPolicyDoc(ctx, arn) })
	}
	wg.Wait()
	if first != nil {
		return nil, first
	}
	return out, nil
}

// inlineNames lists the role's inline policy names, every page.
func (g iamGate) inlineNames(ctx context.Context, roleName string) ([]string, error) {
	var names []string
	p := iam.NewListRolePoliciesPaginator(g.iam, &iam.ListRolePoliciesInput{RoleName: aws.String(roleName)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("iam:ListRolePolicies: %w", err)
		}
		names = append(names, page.PolicyNames...)
	}
	return names, nil
}

// attachedARNs lists the ARNs of the role's attached managed policies, every
// page.
func (g iamGate) attachedARNs(ctx context.Context, roleName string) ([]string, error) {
	var arns []string
	p := iam.NewListAttachedRolePoliciesPaginator(g.iam, &iam.ListAttachedRolePoliciesInput{RoleName: aws.String(roleName)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("iam:ListAttachedRolePolicies: %w", err)
		}
		for _, ap := range page.AttachedPolicies {
			arn := aws.ToString(ap.PolicyArn)
			if arn == "" {
				return nil, errors.New("iam:ListAttachedRolePolicies: attached policy without an ARN")
			}
			arns = append(arns, arn)
		}
	}
	return arns, nil
}

// inlineDoc is one inline policy's document.
func (g iamGate) inlineDoc(ctx context.Context, roleName, name string) (string, error) {
	out, err := g.iam.GetRolePolicy(ctx, &iam.GetRolePolicyInput{RoleName: aws.String(roleName), PolicyName: aws.String(name)})
	if err != nil {
		return "", fmt.Errorf("iam:GetRolePolicy %s: %w", name, err)
	}
	if aws.ToString(out.PolicyDocument) == "" {
		return "", fmt.Errorf("iam:GetRolePolicy %s: empty document", name)
	}
	return aws.ToString(out.PolicyDocument), nil
}

// ManagedPolicyDoc is the default version's document of one managed policy.
// The error wraps the SDK's, so a caller can tell NoSuchEntity from a failed read.
func (g iamGate) ManagedPolicyDoc(ctx context.Context, arn string) (string, error) {
	pol, err := g.iam.GetPolicy(ctx, &iam.GetPolicyInput{PolicyArn: aws.String(arn)})
	if err != nil {
		return "", fmt.Errorf("iam:GetPolicy %s: %w", arn, err)
	}
	if pol.Policy == nil || aws.ToString(pol.Policy.DefaultVersionId) == "" {
		return "", fmt.Errorf("iam:GetPolicy %s: no default version", arn)
	}
	ver, err := g.iam.GetPolicyVersion(ctx, &iam.GetPolicyVersionInput{PolicyArn: aws.String(arn), VersionId: pol.Policy.DefaultVersionId})
	if err != nil {
		return "", fmt.Errorf("iam:GetPolicyVersion %s: %w", arn, err)
	}
	if ver.PolicyVersion == nil || aws.ToString(ver.PolicyVersion.Document) == "" {
		return "", fmt.Errorf("iam:GetPolicyVersion %s: empty document", arn)
	}
	return aws.ToString(ver.PolicyVersion.Document), nil
}

// Simulate runs SimulatePrincipalPolicy on roleARN in batches of
// simulateBatch, following each batch's pagination.
func (g iamGate) Simulate(ctx context.Context, roleARN string, actions []string) (map[string]SimDecision, error) {
	out := map[string]SimDecision{}
	for start := 0; start < len(actions); start += simulateBatch {
		batch := actions[start:min(start+simulateBatch, len(actions))]
		p := iam.NewSimulatePrincipalPolicyPaginator(g.iam, &iam.SimulatePrincipalPolicyInput{
			PolicySourceArn: aws.String(roleARN),
			ActionNames:     batch,
		})
		for p.HasMorePages() {
			page, err := p.NextPage(ctx)
			if err != nil {
				return nil, fmt.Errorf("iam:SimulatePrincipalPolicy: %w", err)
			}
			for _, e := range page.EvaluationResults {
				missing := len(e.MissingContextValues) > 0
				for _, r := range e.ResourceSpecificResults {
					missing = missing || len(r.MissingContextValues) > 0
				}
				out[aws.ToString(e.EvalActionName)] = SimDecision{Decision: string(e.EvalDecision), MissingContext: missing}
			}
		}
	}
	return out, nil
}

// decisionDenyNotOwn is SimulateResources' decision for a resource the
// simulation explicitly denies with no matched statement from the role's own
// policies: a deny from an SCP, which the simulation leaves out of
// MatchedStatements. It never counts as denied (R17). A permissions boundary
// is a managed policy, so its Deny can still show as aws-managed or
// user-managed and pass this check; that is acceptable only because this
// check can refuse but never pass on its own (the static proof decides).
const decisionDenyNotOwn = "explicitDeny, but not by the permission set's own policies"

// SimulateResources runs SimulatePrincipalPolicy for one action on
// resourceARNs and returns each resource's EvalResourceDecision from
// ResourceSpecificResults, keyed by EvalResourceName (the top-level
// EvalResourceName is the resource type's ARN template, not a probe). An
// explicitDeny reads as explicitDeny only when MatchedStatements holds a
// statement of the role's own policies (inline, AWS managed or customer
// managed); otherwise it reads as decisionDenyNotOwn, since an SCP-only deny
// in one region must not vouch for others. A resource with two entries that
// disagree reads as "inconsistent", never as a deny; one with no entry is
// absent from the map.
func (g iamGate) SimulateResources(ctx context.Context, roleARN, action string, resourceARNs []string) (map[string]SimDecision, error) {
	out := map[string]SimDecision{}
	p := iam.NewSimulatePrincipalPolicyPaginator(g.iam, &iam.SimulatePrincipalPolicyInput{
		PolicySourceArn: aws.String(roleARN),
		ActionNames:     []string{action},
		ResourceArns:    resourceARNs,
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("iam:SimulatePrincipalPolicy: %w", err)
		}
		for _, e := range page.EvaluationResults {
			if !strings.EqualFold(aws.ToString(e.EvalActionName), action) {
				continue
			}
			for _, r := range e.ResourceSpecificResults {
				name := aws.ToString(r.EvalResourceName)
				d := SimDecision{Decision: string(r.EvalResourceDecision), MissingContext: len(r.MissingContextValues) > 0}
				if r.EvalResourceDecision == iamtypes.PolicyEvaluationDecisionTypeExplicitDeny && !slices.ContainsFunc(r.MatchedStatements, ownStatement) {
					d.Decision = decisionDenyNotOwn
				}
				if prev, dup := out[name]; dup && prev.Decision != d.Decision {
					d.Decision = "inconsistent"
				}
				out[name] = d
			}
		}
	}
	return out, nil
}

// ownStatement reports whether a matched statement is from the role's own
// identity policies: an inline role policy, an AWS managed or a customer
// managed policy.
func ownStatement(s iamtypes.Statement) bool {
	switch s.SourcePolicyType {
	case iamtypes.PolicySourceTypeRole, iamtypes.PolicySourceTypeAwsManaged, iamtypes.PolicySourceTypeUserManaged:
		return true
	}
	return false
}

// SourceCallerARN is who the host profile is: sts:GetCallerIdentity with the credentials the profile resolves to, the
// same load (awshost.ProfileLoadOpts) the broker's mint makes for that profile. It is the identity a role's trust
// policy has to name when an assume is denied (#425). The caller bounds it with ctx; an error says only that the
// identity is unknown.
func SourceCallerARN(ctx context.Context, sourceProfile, region string) (string, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awshost.ProfileLoadOpts(sourceProfile, region)...)
	if err != nil {
		return "", fmt.Errorf("load AWS config for the signer: %w", err)
	}
	return iamGate{sts: sts.NewFromConfig(cfg)}.CallerARN(ctx)
}

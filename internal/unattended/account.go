package unattended

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/rolesanywhere"
	ratypes "github.com/aws/aws-sdk-go-v2/service/rolesanywhere/types"
	"github.com/aws/smithy-go"

	"github.com/culiops/culibox/internal/awsprobe"
)

// TrustAnchor is a trust anchor as AWS has it. Bundle is empty when its source
// is not a certificate bundle; PrivateCA says that it is an AWS Private CA.
type TrustAnchor struct {
	ARN, Name, Bundle  string
	Enabled, PrivateCA bool
}

// Profile is a Roles Anywhere profile as AWS has it.
type Profile struct {
	ARN, Name string
	Enabled   bool
	Seconds   int // how long its sessions last at most
	Roles     []string
	// What the file does not set. SessionPolicy and Policies limit the sessions,
	// Mappings are the parts of a certificate that become tags ("x509Subject/*"),
	// OwnNames lets the caller name its session.
	SessionPolicy      string
	Policies, Mappings []string
	OwnNames           bool
}

// Role is a role's ARN, trust policy and permissions boundary ("" = none).
type Role struct{ ARN, Trust, Boundary string }

// AccountReader reads one AWS account in one region through a connection's read
// role. Every list is complete, or an error. An object that is not there is an
// error for which NotFound holds.
type AccountReader interface {
	awsprobe.PolicyDocReader
	TrustAnchors(ctx context.Context) ([]TrustAnchor, error)
	TrustAnchor(ctx context.Context, arn string) (TrustAnchor, error)
	Profiles(ctx context.Context) ([]Profile, error)
	Role(ctx context.Context, name string) (Role, error)
	// Bounded reports whether any role or user has the policy as its
	// permissions boundary.
	Bounded(ctx context.Context, policyARN string) (bool, error)
}

// ErrNotFound is AWS saying that an object does not exist.
var ErrNotFound = errors.New("AWS has no such object")

// NotFound tells "it is not there" from a read that failed.
func NotFound(err error) bool {
	if errors.Is(err, ErrNotFound) {
		return true
	}
	code := awsCode(err)
	return code == "NoSuchEntity" || code == "ResourceNotFoundException"
}

// awsCode is AWS's short name for an error, "" when it is not AWS's.
func awsCode(err error) string {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		return ae.ErrorCode()
	}
	return ""
}

type anywhereAPI interface {
	rolesanywhere.ListTrustAnchorsAPIClient
	rolesanywhere.ListProfilesAPIClient
	GetTrustAnchor(context.Context, *rolesanywhere.GetTrustAnchorInput, ...func(*rolesanywhere.Options)) (*rolesanywhere.GetTrustAnchorOutput, error)
}

type iamAPI interface {
	iam.ListEntitiesForPolicyAPIClient
	GetRole(context.Context, *iam.GetRoleInput, ...func(*iam.Options)) (*iam.GetRoleOutput, error)
}

type awsAccount struct {
	awsprobe.PolicyDocReader
	anywhere anywhereAPI
	iam      iamAPI
}

// NewAccountReader reads AWS with creds, those of a connection's read role.
func NewAccountReader(ctx context.Context, creds aws.Credentials, region, sourceProfile string) (AccountReader, error) {
	cfg, err := awsprobe.ConfigFor(ctx, creds, region, sourceProfile)
	if err != nil {
		return nil, err
	}
	docs, err := awsprobe.NewIAMPolicyDocs(ctx, creds, region, sourceProfile)
	if err != nil {
		return nil, err
	}
	return awsAccount{PolicyDocReader: docs, anywhere: rolesanywhere.NewFromConfig(cfg), iam: iam.NewFromConfig(cfg)}, nil
}

func (a awsAccount) TrustAnchors(ctx context.Context) ([]TrustAnchor, error) {
	var out []TrustAnchor
	p := rolesanywhere.NewListTrustAnchorsPaginator(a.anywhere, &rolesanywhere.ListTrustAnchorsInput{})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("rolesanywhere:ListTrustAnchors: %w", err)
		}
		for _, d := range page.TrustAnchors {
			out = append(out, anchorOf(d))
		}
	}
	return out, nil
}

func (a awsAccount) TrustAnchor(ctx context.Context, arn string) (TrustAnchor, error) {
	m := rolesAnywhereRE.FindStringSubmatch(arn)
	if m == nil || m[4] != "trust-anchor" {
		return TrustAnchor{}, fmt.Errorf("%q is not the ARN of a trust anchor", arn)
	}
	id := arn[len(arn)-36:]
	out, err := a.anywhere.GetTrustAnchor(ctx, &rolesanywhere.GetTrustAnchorInput{TrustAnchorId: &id})
	if err != nil {
		return TrustAnchor{}, fmt.Errorf("rolesanywhere:GetTrustAnchor: %w", err)
	}
	if out.TrustAnchor == nil {
		return TrustAnchor{}, errors.New("rolesanywhere:GetTrustAnchor: an empty answer")
	}
	got := anchorOf(*out.TrustAnchor)
	if got.ARN != arn { // the call names an id only; the account and region are the credential's
		return TrustAnchor{}, fmt.Errorf("rolesanywhere:GetTrustAnchor: %w", ErrNotFound)
	}
	return got, nil
}

func anchorOf(d ratypes.TrustAnchorDetail) TrustAnchor {
	t := TrustAnchor{ARN: aws.ToString(d.TrustAnchorArn), Name: aws.ToString(d.Name), Enabled: aws.ToBool(d.Enabled)}
	if d.Source != nil && d.Source.SourceType == ratypes.TrustAnchorTypeCertificateBundle {
		if x, ok := d.Source.SourceData.(*ratypes.SourceDataMemberX509CertificateData); ok {
			t.Bundle = x.Value
		}
	}
	t.PrivateCA = d.Source != nil && d.Source.SourceType == ratypes.TrustAnchorTypeAwsAcmPca
	return t
}

func (a awsAccount) Profiles(ctx context.Context) ([]Profile, error) {
	var out []Profile
	p := rolesanywhere.NewListProfilesPaginator(a.anywhere, &rolesanywhere.ListProfilesInput{})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("rolesanywhere:ListProfiles: %w", err)
		}
		for _, d := range page.Profiles {
			seconds := 3600 // what AWS uses when none is set
			if d.DurationSeconds != nil {
				seconds = int(*d.DurationSeconds)
			}
			var mappings []string
			for _, m := range d.AttributeMappings {
				for _, r := range m.MappingRules {
					mappings = append(mappings, string(m.CertificateField)+"/"+aws.ToString(r.Specifier))
				}
			}
			out = append(out, Profile{ARN: aws.ToString(d.ProfileArn), Name: aws.ToString(d.Name), Enabled: aws.ToBool(d.Enabled),
				Seconds: seconds, Roles: d.RoleArns, SessionPolicy: aws.ToString(d.SessionPolicy), Policies: d.ManagedPolicyArns,
				Mappings: mappings, OwnNames: aws.ToBool(d.AcceptRoleSessionName)})
		}
	}
	return out, nil
}

func (a awsAccount) Role(ctx context.Context, name string) (Role, error) {
	out, err := a.iam.GetRole(ctx, &iam.GetRoleInput{RoleName: &name})
	if err != nil {
		return Role{}, fmt.Errorf("iam:GetRole %s: %w", name, err)
	}
	if out.Role == nil || aws.ToString(out.Role.Arn) == "" || aws.ToString(out.Role.AssumeRolePolicyDocument) == "" {
		return Role{}, fmt.Errorf("iam:GetRole %s: the answer has no ARN or no trust policy", name)
	}
	role := Role{ARN: *out.Role.Arn, Trust: *out.Role.AssumeRolePolicyDocument}
	if b := out.Role.PermissionsBoundary; b != nil {
		role.Boundary = aws.ToString(b.PermissionsBoundaryArn)
	}
	return role, nil
}

func (a awsAccount) Bounded(ctx context.Context, policyARN string) (bool, error) {
	p := iam.NewListEntitiesForPolicyPaginator(a.iam, &iam.ListEntitiesForPolicyInput{PolicyArn: &policyARN,
		PolicyUsageFilter: iamtypes.PolicyUsageTypePermissionsBoundary})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return false, fmt.Errorf("iam:ListEntitiesForPolicy %s: %w", policyARN, err)
		}
		if len(page.PolicyRoles)+len(page.PolicyUsers)+len(page.PolicyGroups) > 0 {
			return true, nil
		}
	}
	return false, nil
}

package broker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/smithy-go"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/unattended"
)

// guardrailGrantTimeout bounds one attempt of the check a grant or extend
// runs (design §5.3): the mint of the read role plus the IAM reads. It covers
// the boundary read too (host row H3 measures it).
const guardrailGrantTimeout = 8 * time.Second // New's default for Broker.guardTimeout

// guardrailGrantAttempts is how many times a grant runs the check when it
// timed out or failed with an error (retryableGuardrail).
const guardrailGrantAttempts = 2

// PolicyDocsAPI is what the check needs from IAM: every policy of a role, and
// one managed policy's default document (the workload boundary).
// awsprobe.PolicyDocReader is the same set.
type PolicyDocsAPI = interface {
	RolePolicies(ctx context.Context, roleName string) ([]awsprobe.RolePolicy, error)
	ManagedPolicyDoc(ctx context.Context, arn string) (string, error)
}

// PolicyReader builds an IAM reader from the read role's credentials, the
// binding's region and its source profile (the SDK config the broker's own
// clients use). The daemon installs awsprobe.NewIAMPolicyDocs behind it.
type PolicyReader func(ctx context.Context, creds aws.Credentials, region, sourceProfile string) (PolicyDocsAPI, error)

// IAMPolicyReader is the real PolicyReader: awsprobe.NewIAMPolicyDocs behind the
// PolicyDocsAPI interface. The daemon installs it with SetPolicyReader and
// doctor passes it to CheckGuardrail.
func IAMPolicyReader(ctx context.Context, creds aws.Credentials, region, sourceProfile string) (PolicyDocsAPI, error) {
	api, err := awsprobe.NewIAMPolicyDocs(ctx, creds, region, sourceProfile)
	if err != nil {
		return nil, err
	}
	return api, nil
}

// GuardrailTarget is what the guardrail check needs from a binding: the read
// role it mints and the write role whose policies it reads. AllowIAM is the
// binding's allow_iam: it makes the check read the workload boundary too.
type GuardrailTarget struct {
	SourceProfile, Region, ReadRoleARN, WriteRoleARN string
	S3Read                                           []string
	AllowIAM                                         bool
}

// GuardrailTargetOf is the check target of a binding. It is false for a
// binding with no elevate role and for sso_direct (which never elevates).
func GuardrailTargetOf(b config.AWSBinding) (GuardrailTarget, bool) {
	if b.Elevate == nil || b.SSODirect() {
		return GuardrailTarget{}, false
	}
	return GuardrailTarget{SourceProfile: b.SourceProfile, Region: b.Region, ReadRoleARN: b.RoleARN,
		WriteRoleARN: b.Elevate.RoleARN, S3Read: slices.Clone(b.S3Read), AllowIAM: b.Elevate.AllowIAM}, true
}

// RoleNameOfARN is the IAM role name of a role ARN: the last segment after
// "role/", so an IAM path ("role/team/name") is dropped. "" for anything that
// is not a role ARN.
func RoleNameOfARN(arn string) string {
	_, rest, ok := strings.Cut(arn, ":role/")
	if !ok {
		return ""
	}
	if i := strings.LastIndex(rest, "/"); i >= 0 {
		rest = rest[i+1:]
	}
	return rest
}

// CheckGuardrail mints the read role the way ProbeRole does (same session
// policy, the given session name), reads the write role's policy documents
// with that credential and reports the guardrail state: current (attached, or
// opted out of the irreversible-delete class), outdated, missing or unverified.
// With allow_iam on and the write role current, it also reads the workload
// boundary the guardrail names and applies the class rule to it. It reports;
// the grant decides what to do with the state. The credential never leaves this
// function. Every failure is an unverified result with an enum reason, never
// AWS error text.
func CheckGuardrail(ctx context.Context, m Minter, read PolicyReader, t GuardrailTarget, sessionName string, now func() time.Time) awsprobe.GuardrailResult {
	res, _ := checkWriteRole(ctx, m, read, t, sessionName, now)
	return res
}

// checkWriteRole is CheckGuardrail that also answers, from the same documents,
// whether the write role leaves alone what lets apps run without a sign-in. The
// second answer is worked out only for a current guardrail, because no other
// state gets a window, and it costs no AWS call of its own.
func checkWriteRole(ctx context.Context, m Minter, read PolicyReader, t GuardrailTarget, sessionName string, now func() time.Time) (awsprobe.GuardrailResult, appTrust) {
	w, reason := readWriteRole(ctx, m, read, t, sessionName)
	if reason != "" {
		return awsprobe.GuardrailResult{State: awsprobe.GuardrailUnverified, Reason: reason, CheckedAt: now()}, appTrust{}
	}
	docs := docsOf(w.policies)
	res := awsprobe.CheckGuardrailDocs(docs, guardrailSpec())
	if t.AllowIAM && res.State.Current() {
		res = checkBoundary(ctx, w, docs, res)
	}
	var trust appTrust
	if res.State.Current() {
		trust = w.appTrust(ctx, t)
	}
	res.CheckedAt = now()
	return res, trust
}

// roleRead is a write role as the read role sees it: its policies, and the
// boundary policies asked for since, each read once.
type roleRead struct {
	api        PolicyDocsAPI
	policies   []awsprobe.RolePolicy
	boundaries map[string]boundaryRead
}

type boundaryRead struct {
	doc string
	err error
}

// readWriteRole mints the read role and reads the write role's policies with it.
// A reason other than "" says why they could not be read.
func readWriteRole(ctx context.Context, m Minter, read PolicyReader, t GuardrailTarget, sessionName string) (*roleRead, awsprobe.Reason) {
	if read == nil {
		return nil, awsprobe.ReasonProbeDisabled
	}
	roleName := RoleNameOfARN(t.WriteRoleARN)
	if roleName == "" {
		return nil, awsprobe.ReasonError
	}
	policy, err := awsscope.SessionPolicy(awsscope.PartitionOf(t.ReadRoleARN), t.S3Read)
	if err != nil {
		return nil, awsprobe.ReasonError
	}
	c, err := m.Mint(ctx, MintInput{SourceProfile: t.SourceProfile, Region: t.Region, RoleARN: t.ReadRoleARN,
		SessionName: sessionName, Policy: policy, Duration: credTTL})
	if err != nil {
		return nil, mintReason(ctx, err)
	}
	creds := aws.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey,
		SessionToken: c.SessionToken, Source: "agentbox-guardrail"}
	api, err := read(ctx, creds, t.Region, t.SourceProfile)
	if err != nil || api == nil {
		return nil, guardrailReadReason(ctx, err)
	}
	policies, err := api.RolePolicies(ctx, roleName)
	if err != nil {
		return nil, guardrailReadReason(ctx, err)
	}
	return &roleRead{api: api, policies: policies, boundaries: map[string]boundaryRead{}}, ""
}

// boundary is the document of the managed policy arn.
func (w *roleRead) boundary(ctx context.Context, arn string) (string, error) {
	r, ok := w.boundaries[arn]
	if !ok {
		r.doc, r.err = w.api.ManagedPolicyDoc(ctx, arn)
		w.boundaries[arn] = r
	}
	return r.doc, r.err
}

// docsOf is the documents of a role's policies, inline and managed.
func docsOf(ps []awsprobe.RolePolicy) []string {
	docs := make([]string, len(ps))
	for i, p := range ps {
		docs[i] = p.Doc
	}
	return docs
}

// guardrailSpec is what the check looks for: the #331 denies, the irreversible
// class (#392) and the Sid of the opt-out marker.
func guardrailSpec() awsprobe.GuardrailSpec {
	return awsprobe.GuardrailSpec{Required: awsscope.GuardrailDenies(), Class: awsscope.IrreversibleDenies(),
		OptOutSid: awsscope.DeletesAllowedSid}
}

// checkBoundary reads the workload boundary the write role's guardrail names
// (its CuliBoxBoundaryRequired statement) and folds the class rule's answer
// into write. No such statement, or a boundary policy that does not exist, is
// outdated; any other read failure is unverified.
func checkBoundary(ctx context.Context, w *roleRead, docs []string, write awsprobe.GuardrailResult) awsprobe.GuardrailResult {
	arn, ok := awsprobe.BoundaryRequiredARN(docs)
	if !ok {
		return awsprobe.GuardrailResult{State: awsprobe.GuardrailOutdated, Boundary: true}
	}
	doc, err := w.boundary(ctx, arn)
	if err != nil {
		var ae smithy.APIError
		if errors.As(err, &ae) && ae.ErrorCode() == "NoSuchEntity" {
			return awsprobe.GuardrailResult{State: awsprobe.GuardrailOutdated, Boundary: true}
		}
		return awsprobe.GuardrailResult{State: awsprobe.GuardrailUnverified, Reason: guardrailReadReason(ctx, err), Boundary: true}
	}
	return awsprobe.CombineBoundary(write, awsprobe.CheckBoundaryDoc(doc, guardrailSpec()))
}

// appTrust is whether a window on a write role leaves alone what lets apps run
// without a sign-in. The zero value is "not checked", which is not kept.
type appTrust struct {
	kept    bool
	missing []string        // what the policies lack
	reason  awsprobe.Reason // why there is no answer
}

// appTrust judges the role as the setup of that feature does, with
// unattended.TrustPolicies. With allow_iam a window can also act through a role
// it makes, so the boundary such a role must carry has to keep the trust too.
func (w *roleRead) appTrust(ctx context.Context, t GuardrailTarget) appTrust {
	partition, account := awsscope.PartitionOf(t.WriteRoleARN), awsscope.AccountOf(t.WriteRoleARN)
	good, missing, err := unattended.TrustPolicies(w.policies, partition, account)
	if err != nil {
		return appTrust{missing: missing, reason: awsprobe.ReasonError}
	}
	if len(good) == 0 {
		return appTrust{missing: missing}
	}
	if !t.AllowIAM {
		return appTrust{kept: true}
	}
	// One policy has to do it all: keep the trust, make a new role carry the
	// boundary, and be the one the boundary leaves attached. The role may carry
	// several good ones, and the boundary protects only those it names. A rule
	// that stands in another policy could be taken off with that policy.
	var out appTrust
	for _, p := range w.policies {
		if !slices.Contains(good, p.ARN) {
			continue
		}
		missing, reason := []string{"a rule that a new role must carry the workload boundary"}, awsprobe.Reason("")
		if arn, ok := awsprobe.BoundaryRequiredARN([]string{p.Doc}); ok {
			missing, reason = w.boundaryMissing(ctx, arn, p.ARN, partition, account)
		}
		if reason == "" && len(missing) == 0 {
			return appTrust{kept: true}
		}
		out.missing = append(out.missing, missing...)
		if reason != "" {
			out.reason = reason
		}
	}
	return out
}

// boundaryMissing is what the workload boundary arn lacks to keep the trust and
// the policy guard attached.
func (w *roleRead) boundaryMissing(ctx context.Context, arn, guard, partition, account string) ([]string, awsprobe.Reason) {
	doc, err := w.boundary(ctx, arn)
	if err != nil {
		return nil, guardrailReadReason(ctx, err)
	}
	missing, err := unattended.BoundaryKept(awsprobe.RolePolicy{ARN: arn, Doc: doc}, []string{guard}, partition, account)
	if err != nil {
		return nil, awsprobe.ReasonError
	}
	for i, m := range missing {
		missing[i] = "in the workload boundary: " + m
	}
	return missing, ""
}

// CheckAppTrust reports what a write window on t could still change of the trust
// that lets apps run without a sign-in: nothing missing and no error means it is
// kept. It reads as CheckGuardrail does, with one mint of the read role. On an
// error missing is never empty, and the error is a sentence for a person that
// holds none of AWS's words.
func CheckAppTrust(ctx context.Context, m Minter, read PolicyReader, t GuardrailTarget, sessionName string) (missing []string, err error) {
	w, reason := readWriteRole(ctx, m, read, t, sessionName)
	trust := appTrust{reason: reason}
	if reason == "" {
		trust = w.appTrust(ctx, t)
	}
	if trust.reason != "" {
		if len(trust.missing) == 0 {
			trust.missing = []string{"the write role's policies"}
		}
		return trust.missing, fmt.Errorf("the policies of the write role could not be checked. %s", guardrailReasonSentence(trust.reason))
	}
	return trust.missing, nil
}

// guardrailReadReason maps an IAM read failure to a Reason.
func guardrailReadReason(ctx context.Context, err error) awsprobe.Reason {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		return awsprobe.ReasonTimeout
	}
	var ae smithy.APIError
	if errors.As(err, &ae) {
		switch ae.ErrorCode() {
		case "AccessDenied", "AccessDeniedException":
			return awsprobe.ReasonMissingPerms
		}
	}
	return awsprobe.ReasonError
}

// guardKey is what a check measures: the write role as read through the read
// role from a source profile, and whether the boundary was read too.
type guardKey struct {
	src, readRole, writeRole string
	allowIAM                 bool
}

func guardKeyOf(t GuardrailTarget) guardKey {
	return guardKey{t.SourceProfile, t.ReadRoleARN, t.WriteRoleARN, t.AllowIAM}
}

func cloneGuardrail(r awsprobe.GuardrailResult) awsprobe.GuardrailResult {
	r.Missing = slices.Clone(r.Missing)
	return r
}

// SetPolicyReader installs the IAM reader the guardrail check uses. Call it
// before the broker serves. nil switches the check off: every check is
// unverified with probe_disabled, and no window uses the slim policy.
func (b *Broker) SetPolicyReader(r PolicyReader) {
	b.mu.Lock()
	b.polRead = r
	b.mu.Unlock()
}

// SetTrustNeeded installs the question whether an AWS account lets apps run
// without a sign-in. While it does, a window on any connection of that account
// needs a write role that cannot change it. nil, the default, means no account
// does. f is called without any lock of the broker held.
func (b *Broker) SetTrustNeeded(f func(account string) bool) {
	b.mu.Lock()
	b.trustNeed = f
	b.mu.Unlock()
}

// needsTrust asks the function of SetTrustNeeded. Never call it with b.mu held.
func (b *Broker) needsTrust(account string) bool {
	b.mu.Lock()
	f := b.trustNeed
	b.mu.Unlock()
	return f != nil && f(account)
}

// GuardrailOf is the last guardrail check result for a binding's write role,
// from the cache a grant, an extend, the spawn kick and the boot check
// (KickGuardrail) fill. GuardrailNotChecked when none has run (or the binding
// has no elevate role).
func (b *Broker) GuardrailOf(bnd config.AWSBinding) awsprobe.GuardrailResult {
	t, ok := GuardrailTargetOf(bnd)
	if !ok {
		return awsprobe.GuardrailNotChecked()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if r, ok := b.guard[guardKeyOf(t)]; ok {
		return cloneGuardrail(r)
	}
	return awsprobe.GuardrailNotChecked()
}

// storeGuardrailLocked caches r for k, the result of a check that started at
// started; no TTL. A result whose check started before the cached one's is
// dropped, so a slow spawn-time check cannot replace a newer grant's answer
// (display only: a grant decides its window from its own check).
func (b *Broker) storeGuardrailLocked(k guardKey, r awsprobe.GuardrailResult, started time.Time) {
	if prev, ok := b.guardStart[k]; ok && started.Before(prev) {
		return
	}
	b.guard[k] = cloneGuardrail(r)
	b.guardStart[k] = started
}

// checkGuardrail runs the check for one binding under ctx and caches the
// guardrail result; the answer on the trust of apps is for this caller alone.
// It takes b.mu itself and may block until ctx ends: never call it with b.mu
// held. The mint is audited like a probe mint. It never fails the
// caller: a binding it cannot check is unverified.
func (b *Broker) checkGuardrail(ctx context.Context, sid, agent, entry string, bnd config.AWSBinding) (awsprobe.GuardrailResult, appTrust) {
	t, ok := GuardrailTargetOf(bnd)
	if !ok {
		return awsprobe.GuardrailResult{State: awsprobe.GuardrailUnverified, Reason: awsprobe.ReasonError, CheckedAt: b.now()}, appTrust{}
	}
	b.mu.Lock()
	read := b.polRead
	b.mu.Unlock()
	started := b.now()
	m := probeAuditMinter{b: b, inner: b.minter, row: Row{SessionID: sid, Profile: agent,
		AccountID: awsscope.AccountOf(t.ReadRoleARN), RoleARN: t.ReadRoleARN, SourceIdentity: awsscope.SessionName(sid), Entry: entry}}
	res, trust := checkWriteRole(ctx, m, read, t, awsscope.SessionName(sid), b.now)
	b.mu.Lock()
	b.storeGuardrailLocked(guardKeyOf(t), res, started)
	b.mu.Unlock()
	logGuardrail(t.WriteRoleARN, res)
	return res, trust
}

func logGuardrail(role string, r awsprobe.GuardrailResult) {
	if r.Reason == awsprobe.ReasonProbeDisabled {
		return // no reader installed: nothing was tried
	}
	s := "broker: aws write guardrail " + role + " → " + string(r.State)
	if r.State == awsprobe.GuardrailUnverified {
		s += " (" + string(r.Reason) + ")"
	}
	log.Print(s)
}

// KickGuardrail is kickGuardrail for a session that already runs: the daemon
// calls it at boot for each surviving elevatable session, because the guardrail
// cache is in memory and the spawn's own kick ran before the restart (#331).
func (b *Broker) KickGuardrail(sid, agent string, bs config.Bindings) {
	b.kickGuardrail(sid, agent, bs)
}

// kickGuardrail checks, in the background, every elevate-capable connection of
// a session being spawned, or of one that survived a restart (KickGuardrail at
// boot), so the grant panel can warn before the click. One
// goroutine per distinct (source profile, read role, write role), and at most
// one in flight per key. Each runs under probeTimeout, derived from the
// broker's own context (cancelled by StopProbes), and is counted in probeWG,
// which StopProbes waits on; none starts once StopProbes ran. It never blocks
// the caller. With no reader installed it records probe_disabled at once.
func (b *Broker) kickGuardrail(sid, agent string, bs config.Bindings) {
	type job struct {
		entry string
		bnd   config.AWSBinding
	}
	jobs := map[guardKey]job{}
	add := func(entry string, bnd config.AWSBinding) {
		t, ok := GuardrailTargetOf(bnd)
		if !ok {
			return
		}
		k := guardKeyOf(t)
		if j, dup := jobs[k]; !dup || entry < j.entry { // the first name in sort order labels the audit row
			jobs[k] = job{entry, bnd}
		}
	}
	if bs.AWS != nil {
		add("", *bs.AWS)
	}
	for _, c := range bs.AWSConns {
		add(c.Name, c.AWSBinding)
	}
	for k, j := range jobs {
		b.mu.Lock()
		if b.polRead == nil {
			now := b.now()
			b.storeGuardrailLocked(k, awsprobe.GuardrailResult{State: awsprobe.GuardrailUnverified,
				Reason: awsprobe.ReasonProbeDisabled, CheckedAt: now}, now)
			b.mu.Unlock()
			continue
		}
		if _, busy := b.guardFlight[k]; busy || b.probeClosing {
			b.mu.Unlock()
			continue
		}
		b.guardFlight[k] = struct{}{}
		b.probeWG.Add(1) // under mu while !probeClosing: StopProbes' Wait sees it
		parent, timeout := b.baseCtx, b.probeTimeout
		b.mu.Unlock()
		go func() {
			defer b.probeWG.Done()
			defer func() {
				b.mu.Lock()
				delete(b.guardFlight, k)
				b.mu.Unlock()
			}()
			ctx, cancel := context.WithTimeout(parent, timeout)
			defer cancel()
			b.checkGuardrail(ctx, sid, agent, j.entry, j.bnd)
		}()
	}
}

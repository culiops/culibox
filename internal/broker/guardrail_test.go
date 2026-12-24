package broker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/smithy-go"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/config"
)

// guardrailDoc is a policy document that denies every guardrail entry and the
// irreversible-delete class (minus drop); powerUserDoc is the shape of
// PowerUserAccess (a NotAction Allow the check must ignore).
func guardrailDoc(t *testing.T, drop ...string) string {
	t.Helper()
	var acts []string
	for _, a := range append(awsscope.GuardrailDenies(), awsscope.IrreversibleDenies()...) {
		skip := false
		for _, d := range drop {
			skip = skip || a == d
		}
		if !skip {
			acts = append(acts, a)
		}
	}
	b, err := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{
		map[string]any{"Effect": "Deny", "Action": acts, "Resource": "*"}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const boundaryARN = "arn:aws:iam::123456789012:policy/agentbox-workload-boundary"

// boundaryDocOK is a boundary document that denies the class.
func boundaryDocOK(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{
		map[string]any{"Sid": awsscope.IrreversibleSid, "Effect": "Deny", "Action": awsscope.IrreversibleDenies(), "Resource": "*"}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// guardrailDocWithBoundary is guardrailDoc plus the CuliBoxBoundaryRequired
// statement naming arn as the boundary a created role must carry.
func guardrailDocWithBoundary(t *testing.T, arn string) string {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(guardrailDoc(t)), &d); err != nil {
		t.Fatal(err)
	}
	d["Statement"] = append(d["Statement"].([]any), map[string]any{"Sid": "CuliBoxBoundaryRequired", "Effect": "Deny",
		"Action": []string{"iam:CreateRole", "iam:PutRolePermissionsBoundary"}, "Resource": "*",
		"Condition": map[string]any{"StringNotEquals": map[string]any{"iam:PermissionsBoundary": arn}}})
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// iamTarget is guardTarget with allow_iam on.
func iamTarget() GuardrailTarget { tg := guardTarget(); tg.AllowIAM = true; return tg }

const powerUserDoc = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","NotAction":["iam:*","organizations:*"],"Resource":"*"}]}`

// fakeReader is a goroutine-safe PolicyReader. docs/buildErr/docsErr are
// swappable between calls; block, when set, holds RolePolicies until it is
// closed or ctx ends. docs are inline policies, attached the managed ones.
type fakeReader struct {
	mu       sync.Mutex
	docs     []string
	attached []awsprobe.RolePolicy
	byRole   map[string][]awsprobe.RolePolicy // when set, answers instead of docs and attached
	buildErr error
	docsErr  error
	block    chan struct{}
	errFirst int      // the first errFirst RolePolicies calls fail with a plain error (a glitch)
	managed  []string // ARNs ManagedPolicyDoc was asked for
	// boundaryDoc and boundaryErr answer ManagedPolicyDoc.
	boundaryDoc string
	boundaryErr error
	built       []aws.Credentials
	names       []string
	regions     []string
	profiles    []string
}

func (f *fakeReader) set(docs []string, docsErr error) {
	f.mu.Lock()
	f.docs, f.docsErr = docs, docsErr
	f.mu.Unlock()
}

func (f *fakeReader) reader() PolicyReader {
	return func(ctx context.Context, creds aws.Credentials, region, sourceProfile string) (PolicyDocsAPI, error) {
		f.mu.Lock()
		f.built = append(f.built, creds)
		f.regions = append(f.regions, region)
		f.profiles = append(f.profiles, sourceProfile)
		err := f.buildErr
		f.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return f, nil
	}
}

func (f *fakeReader) RolePolicies(ctx context.Context, roleName string) ([]awsprobe.RolePolicy, error) {
	f.mu.Lock()
	f.names = append(f.names, roleName)
	var ps []awsprobe.RolePolicy
	for _, d := range f.docs {
		ps = append(ps, awsprobe.RolePolicy{Doc: d})
	}
	ps = append(ps, f.attached...)
	if f.byRole != nil {
		ps = f.byRole[roleName]
	}
	err, block := f.docsErr, f.block
	if f.errFirst > 0 {
		f.errFirst--
		err = errors.New("transient")
	}
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return ps, err
}

func (f *fakeReader) ManagedPolicyDoc(_ context.Context, arn string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.managed = append(f.managed, arn)
	return f.boundaryDoc, f.boundaryErr
}

func (f *fakeReader) builds() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.built) }

func guardTarget() GuardrailTarget {
	return GuardrailTarget{SourceProfile: "sandbox", Region: "ap-southeast-1",
		ReadRoleARN: "arn:aws:iam::123456789012:role/agentbox-agent", WriteRoleARN: writeRole, S3Read: []string{"logs-bucket/app/"}}
}

func TestRoleNameOfARN(t *testing.T) {
	for in, want := range map[string]string{
		writeRole: "agentbox-agent-write",
		"arn:aws:iam::123456789012:role/team/agentbox-agent-write":  "agentbox-agent-write",
		"arn:aws:iam::123456789012:role/a/b/c/agentbox-agent-write": "agentbox-agent-write",
		"arn:aws-cn:iam::123456789012:role/p/agentbox-agent-write":  "agentbox-agent-write",
		"arn:aws:iam::123456789012:user/bob":                        "",
		"":                                                          "",
	} {
		if got := RoleNameOfARN(in); got != want {
			t.Errorf("RoleNameOfARN(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGuardrailTargetOf(t *testing.T) {
	if _, ok := GuardrailTargetOf(*binding()); ok {
		t.Fatal("no elevate: want no target")
	}
	d := *elevBnd()
	d.Mode = config.AWSModeSSODirect
	if _, ok := GuardrailTargetOf(d); ok {
		t.Fatal("sso_direct: want no target")
	}
	tg, ok := GuardrailTargetOf(*elevBnd())
	if !ok || tg.ReadRoleARN != elevBnd().RoleARN || tg.WriteRoleARN != writeRole || tg.SourceProfile != "sandbox-admin" || tg.AllowIAM {
		t.Fatalf("target %+v ok=%v", tg, ok)
	}
	iamB := *elevBnd()
	iamB.Elevate = &config.AWSElevate{RoleARN: writeRole, AllowIAM: true}
	if tg, ok := GuardrailTargetOf(iamB); !ok || !tg.AllowIAM {
		t.Fatalf("allow_iam is not copied: %+v ok=%v", tg, ok)
	}
}

func TestCheckGuardrailAttached(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	fm := &fakeMinter{now: func() time.Time { return now }}
	fr := &fakeReader{docs: []string{powerUserDoc, guardrailDoc(t)}}
	tg := guardTarget()
	res := CheckGuardrail(context.Background(), fm, fr.reader(), tg, "agentbox-s-1", func() time.Time { return now })
	if res.State != awsprobe.GuardrailAttached || !res.CheckedAt.Equal(now) {
		t.Fatalf("res = %+v", res)
	}
	if len(fm.calls) != 1 {
		t.Fatalf("mints: %+v", fm.calls)
	}
	pol, err := awsscope.SessionPolicy("aws", tg.S3Read)
	if err != nil {
		t.Fatal(err)
	}
	in := fm.calls[0]
	if in.RoleARN != tg.ReadRoleARN || in.Policy != pol || in.SessionName != "agentbox-s-1" ||
		in.SourceProfile != "sandbox" || in.Region != "ap-southeast-1" || in.Duration != credTTL {
		t.Fatalf("mint input %+v", in)
	}
	if len(fr.names) != 1 || fr.names[0] != "agentbox-agent-write" || fr.regions[0] != "ap-southeast-1" || fr.profiles[0] != "sandbox" {
		t.Fatalf("reader saw names=%v regions=%v profiles=%v", fr.names, fr.regions, fr.profiles)
	}
	if c := fr.built[0]; c.AccessKeyID != "ASIAFAKE" || c.Source != "agentbox-guardrail" {
		t.Fatalf("credential handed to the reader: %+v", c)
	}
}

func TestCheckGuardrailReadsBoundaryWhenAllowIAM(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fm := &fakeMinter{now: func() time.Time { return now }}
	fr := &fakeReader{docs: []string{powerUserDoc, guardrailDocWithBoundary(t, boundaryARN)}, boundaryDoc: boundaryDocOK(t)}
	res := CheckGuardrail(context.Background(), fm, fr.reader(), iamTarget(), "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailAttached || res.Boundary {
		t.Fatalf("res = %+v", res)
	}
	if len(fr.managed) != 1 || fr.managed[0] != boundaryARN {
		t.Fatalf("boundary reads = %v, want [%s]", fr.managed, boundaryARN)
	}
}

func TestCheckGuardrailSkipsBoundaryWithoutAllowIAM(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fm := &fakeMinter{now: func() time.Time { return now }}
	fr := &fakeReader{docs: []string{powerUserDoc, guardrailDocWithBoundary(t, boundaryARN)}, boundaryDoc: boundaryDocOK(t)}
	res := CheckGuardrail(context.Background(), fm, fr.reader(), guardTarget(), "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailAttached || len(fr.managed) != 0 {
		t.Fatalf("res = %+v, boundary reads = %v", res, fr.managed)
	}
}

func TestCheckGuardrailBoundaryMissingPolicyIsOutdated(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fm := &fakeMinter{now: func() time.Time { return now }}
	fr := &fakeReader{docs: []string{guardrailDocWithBoundary(t, boundaryARN)},
		boundaryErr: fmt.Errorf("iam:GetPolicy: %w", &smithy.GenericAPIError{Code: "NoSuchEntity", Message: "no such policy"})}
	res := CheckGuardrail(context.Background(), fm, fr.reader(), iamTarget(), "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailOutdated || !res.Boundary || !res.CheckedAt.Equal(now) {
		t.Fatalf("res = %+v", res)
	}
}

func TestCheckGuardrailNoBoundaryStatementIsOutdated(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fm := &fakeMinter{now: func() time.Time { return now }}
	fr := &fakeReader{docs: []string{powerUserDoc, guardrailDoc(t)}, boundaryDoc: boundaryDocOK(t)}
	res := CheckGuardrail(context.Background(), fm, fr.reader(), iamTarget(), "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailOutdated || !res.Boundary || len(fr.managed) != 0 {
		t.Fatalf("res = %+v, boundary reads = %v", res, fr.managed)
	}
}

func TestCheckGuardrailBoundaryReadErrorIsUnverified(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fm := &fakeMinter{now: func() time.Time { return now }}
	fr := &fakeReader{docs: []string{guardrailDocWithBoundary(t, boundaryARN)}, boundaryErr: errors.New("x")}
	res := CheckGuardrail(context.Background(), fm, fr.reader(), iamTarget(), "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailUnverified || res.Reason != awsprobe.ReasonError || !res.Boundary {
		t.Fatalf("res = %+v", res)
	}
	fr.boundaryErr = &smithy.GenericAPIError{Code: "AccessDenied"}
	res = CheckGuardrail(context.Background(), fm, fr.reader(), iamTarget(), "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailUnverified || res.Reason != awsprobe.ReasonMissingPerms || !res.Boundary {
		t.Fatalf("access denied: res = %+v", res)
	}
}

func TestCheckGuardrailBoundaryOptedOut(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fm := &fakeMinter{now: func() time.Time { return now }}
	marker := `{"Statement":[{"Sid":"` + awsscope.DeletesAllowedSid + `","Effect":"Deny","Action":"iam:DeletePolicy","Resource":"` + boundaryARN + `"}]}`
	fr := &fakeReader{docs: []string{guardrailDocWithBoundary(t, boundaryARN)}, boundaryDoc: marker}
	res := CheckGuardrail(context.Background(), fm, fr.reader(), iamTarget(), "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailDeletesAllowed || !res.Boundary {
		t.Fatalf("res = %+v", res)
	}
}

func TestCheckGuardrailBoundaryNotReadWhenWriteRoleNotCurrent(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fm := &fakeMinter{now: func() time.Time { return now }}
	fr := &fakeReader{docs: []string{powerUserDoc}, boundaryDoc: boundaryDocOK(t)}
	res := CheckGuardrail(context.Background(), fm, fr.reader(), iamTarget(), "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailMissing || res.Boundary || len(fr.managed) != 0 {
		t.Fatalf("res = %+v, boundary reads = %v", res, fr.managed)
	}
}

// The cache is keyed on allow_iam: two bindings that share the roles but not
// the flag each read their own result.
func TestGuardrailCacheKeysOnAllowIAM(t *testing.T) {
	b, _, _, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	plain := *elevBnd()
	iamB := *elevBnd()
	iamB.Elevate = &config.AWSElevate{RoleARN: writeRole, AllowIAM: true}
	tp, _ := GuardrailTargetOf(plain)
	ti, _ := GuardrailTargetOf(iamB)
	if guardKeyOf(tp) == guardKeyOf(ti) {
		t.Fatal("allow_iam is not part of the key")
	}
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	b.mu.Lock()
	b.storeGuardrailLocked(guardKeyOf(tp), awsprobe.GuardrailResult{State: awsprobe.GuardrailAttached}, t0)
	b.storeGuardrailLocked(guardKeyOf(ti), awsprobe.GuardrailResult{State: awsprobe.GuardrailOutdated, Boundary: true}, t0)
	b.mu.Unlock()
	if got := b.GuardrailOf(plain); got.State != awsprobe.GuardrailAttached {
		t.Errorf("allow_iam off: %+v", got)
	}
	if got := b.GuardrailOf(iamB); got.State != awsprobe.GuardrailOutdated || !got.Boundary {
		t.Errorf("allow_iam on: %+v", got)
	}
}

func TestCheckGuardrailMissingKeepsTheEntries(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fm := &fakeMinter{now: func() time.Time { return now }}
	drop := awsscope.GuardrailDenies()[0]
	fr := &fakeReader{docs: []string{powerUserDoc, guardrailDoc(t, drop)}}
	res := CheckGuardrail(context.Background(), fm, fr.reader(), guardTarget(), "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailMissing || len(res.Missing) != 1 || res.Missing[0] != drop {
		t.Fatalf("res = %+v", res)
	}
}

func TestCheckGuardrailMintFailures(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for name, c := range map[string]struct {
		err  error
		want awsprobe.Reason
	}{
		"sso expired":   {ErrSSOExpired, awsprobe.ReasonSSOExpired},
		"access denied": {&MintError{Code: "AccessDenied", Detail: "arn:aws:iam::1:role/x"}, awsprobe.ReasonAssumeDenied},
		"timeout":       {&MintError{Code: "Timeout"}, awsprobe.ReasonTimeout},
		"other":         {errors.New("boom 123456789012"), awsprobe.ReasonError},
	} {
		fm := &fakeMinter{now: func() time.Time { return now }, err: c.err}
		fr := &fakeReader{docs: []string{guardrailDoc(t)}}
		res := CheckGuardrail(context.Background(), fm, fr.reader(), guardTarget(), "n", func() time.Time { return now })
		if res.State != awsprobe.GuardrailUnverified || res.Reason != c.want || !res.CheckedAt.Equal(now) {
			t.Errorf("%s: %+v", name, res)
		}
		if fr.builds() != 0 {
			t.Errorf("%s: the reader ran after a failed mint", name)
		}
	}
	// A context that ended is a timeout whatever the minter said.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fm := &fakeMinter{now: func() time.Time { return now }, err: errors.New("x")}
	if res := CheckGuardrail(ctx, fm, (&fakeReader{}).reader(), guardTarget(), "n", func() time.Time { return now }); res.Reason != awsprobe.ReasonTimeout {
		t.Fatalf("ended ctx: %+v", res)
	}
}

func TestCheckGuardrailReadFailures(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	denied := &smithy.GenericAPIError{Code: "AccessDenied", Message: "arn:aws:iam::123456789012:role/x is not authorized"}
	deniedExc := &smithy.GenericAPIError{Code: "AccessDeniedException"}
	for name, c := range map[string]struct {
		build, docs error
		want        awsprobe.Reason
	}{
		"docs denied":       {nil, denied, awsprobe.ReasonMissingPerms},
		"docs denied (exc)": {nil, deniedExc, awsprobe.ReasonMissingPerms},
		"wrapped denied":    {nil, errors.Join(errors.New("iam:ListRolePolicies"), denied), awsprobe.ReasonMissingPerms},
		"build denied":      {denied, nil, awsprobe.ReasonMissingPerms},
		"deadline":          {nil, context.DeadlineExceeded, awsprobe.ReasonTimeout},
		"throttle":          {nil, &smithy.GenericAPIError{Code: "Throttling"}, awsprobe.ReasonError},
		"plain":             {nil, errors.New("connection reset"), awsprobe.ReasonError},
		"config":            {errors.New("load AWS config"), nil, awsprobe.ReasonError},
	} {
		fm := &fakeMinter{now: func() time.Time { return now }}
		fr := &fakeReader{buildErr: c.build, docsErr: c.docs}
		res := CheckGuardrail(context.Background(), fm, fr.reader(), guardTarget(), "n", func() time.Time { return now })
		if res.State != awsprobe.GuardrailUnverified || res.Reason != c.want {
			t.Errorf("%s: %+v", name, res)
		}
	}
}

func TestCheckGuardrailNoReaderOrBadRoleMintsNothing(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fm := &fakeMinter{now: func() time.Time { return now }}
	res := CheckGuardrail(context.Background(), fm, nil, guardTarget(), "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailUnverified || res.Reason != awsprobe.ReasonProbeDisabled {
		t.Fatalf("nil reader: %+v", res)
	}
	bad := guardTarget()
	bad.WriteRoleARN = "arn:aws:iam::123456789012:user/bob"
	res = CheckGuardrail(context.Background(), fm, (&fakeReader{}).reader(), bad, "n", func() time.Time { return now })
	if res.State != awsprobe.GuardrailUnverified || res.Reason != awsprobe.ReasonError {
		t.Fatalf("bad role: %+v", res)
	}
	if fm.callCount() != 0 {
		t.Fatalf("minted %d times", fm.callCount())
	}
}

// writeMint is the elevated mint's input among a fake minter's calls (the
// check's own mint is of the read role).
func writeMint(t *testing.T, fm *fakeMinter) MintInput {
	t.Helper()
	fm.mu.Lock()
	defer fm.mu.Unlock()
	var got []MintInput
	for _, c := range fm.calls {
		if c.RoleARN == writeRole {
			got = append(got, c)
		}
	}
	if len(got) == 0 {
		t.Fatalf("no write-role mint among %d calls", len(fm.calls))
	}
	return got[len(got)-1]
}

func policies(t *testing.T) (full, slim string) {
	t.Helper()
	bnd := elevBnd()
	var err error
	if full, err = awsscope.ElevatedPolicy("aws", bnd.S3Read, bnd.Elevate.Scope()); err != nil {
		t.Fatal(err)
	}
	if slim, err = awsscope.ElevatedPolicyGuarded("aws", bnd.S3Read, bnd.Elevate.Scope()); err != nil {
		t.Fatal(err)
	}
	if full == slim {
		t.Fatal("the slim and the full policy are the same: the test cannot tell them apart")
	}
	return full, slim
}

func lastApproval(rec *memRec) ApprovalRow { return rec.appr[len(rec.appr)-1] }

func TestElevateGuardrailAttachedMintsSlim(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	fr := &fakeReader{docs: []string{powerUserDoc, guardrailDoc(t)}}
	b.SetPolicyReader(fr.reader())
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	if r := lastApproval(rec); r.Action != ActionGranted || r.Guardrail != "attached" {
		t.Fatalf("row %+v", r)
	}
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailAttached {
		t.Fatalf("cache %+v", got)
	}
	// The check's own mint is the read role under the base session policy, and
	// it is audited like a probe mint.
	chk := fm.calls[0]
	base, _ := awsscope.SessionPolicy("aws", elevBnd().S3Read)
	if chk.RoleARN != elevBnd().RoleARN || chk.Policy != base || chk.SessionName != "agentbox-aws-1" {
		t.Fatalf("check mint %+v", chk)
	}
	found := false
	for _, r := range rec.snapshot() {
		if r.Outcome == OutcomeProbeMinted && r.RoleARN == elevBnd().RoleARN && r.SessionID == "aws-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no probe_minted row for the check's mint: %+v", rec.snapshot())
	}
	mintOnce(t, b)
	_, slim := policies(t)
	if got := writeMint(t, fm).Policy; got != slim {
		t.Fatalf("the window did not mint the slim policy:\n%s", got)
	}
}

// refusalOf is the message of an ErrElevateRefused error.
func refusalOf(t *testing.T, err error) string {
	t.Helper()
	if !errors.Is(err, ErrElevateRefused) {
		t.Fatalf("want a refusal, got %v", err)
	}
	return strings.TrimPrefix(err.Error(), ErrElevateRefused.Error()+": ")
}

// noWriteMint fails when a window minted (or could mint) a write credential.
func noWriteMint(t *testing.T, b *Broker, fm *fakeMinter) {
	t.Helper()
	fm.mu.Lock()
	for _, c := range fm.calls {
		if c.RoleARN == writeRole {
			fm.mu.Unlock()
			t.Fatalf("a write-role mint after a refused grant: %+v", c)
		}
	}
	fm.mu.Unlock()
	if v, _ := b.Elevation("aws-1"); v.Active {
		t.Fatalf("a window exists: %+v", v)
	}
}

func TestElevateRefusesWithoutGuardrail(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.SetPolicyReader((&fakeReader{docs: []string{powerUserDoc, guardrailDoc(t, awsscope.GuardrailDenies()[0])}}).reader())
	_, err := b.Elevate("aws-1", cookie(60))
	if got := refusalOf(t, err); got != msgGuardrailNeeded {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "missing" {
		t.Fatalf("row %+v", r)
	}
	noWriteMint(t, b, fm)
}

func TestElevateRefusesOutdatedGuardrail(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.SetPolicyReader((&fakeReader{docs: []string{guardrailDoc(t, "ec2:DeleteVolume")}}).reader())
	_, err := b.Elevate("aws-1", cookie(60))
	if got := refusalOf(t, err); got != msgGuardrailNeeded {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "outdated" {
		t.Fatalf("row %+v", r)
	}
	noWriteMint(t, b, fm)
}

func TestElevateRefusesUnverifiedGuardrail(t *testing.T) {
	denied := &smithy.GenericAPIError{Code: "AccessDenied"}
	for name, c := range map[string]struct {
		setReader func(*Broker)
		reason    string
	}{
		"read error":  {func(b *Broker) { b.SetPolicyReader((&fakeReader{docsErr: errors.New("boom")}).reader()) }, "Run culibox doctor to see why"},
		"read denied": {func(b *Broker) { b.SetPolicyReader((&fakeReader{docsErr: denied}).reader()) }, "The read role cannot read the write role's IAM policies: give it IAM read access (AWS ReadOnlyAccess has it)"},
		"build error": {func(b *Broker) { b.SetPolicyReader((&fakeReader{buildErr: errors.New("cfg")}).reader()) }, "Run culibox doctor to see why"},
	} {
		b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
		withTimers(b)
		c.setReader(b)
		_, err := b.Elevate("aws-1", cookie(60))
		want := msgGuardrailUnverifiedLead + " " + c.reason + ". Try again."
		if got := refusalOf(t, err); got != want {
			t.Fatalf("%s: message %q, want %q", name, got, want)
		}
		if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "unverified" {
			t.Fatalf("%s: row %+v", name, r)
		}
		noWriteMint(t, b, fm)
	}
}

// With no reader installed the grant is refused and mints nothing.
func TestElevateWithoutReaderRefusesWithoutAMint(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.SetPolicyReader(nil)
	_, err := b.Elevate("aws-1", cookie(60))
	if got := refusalOf(t, err); !strings.HasPrefix(got, msgGuardrailUnverifiedLead) {
		t.Fatalf("message %q", got)
	}
	if fm.callCount() != 0 {
		t.Fatalf("minted %d times for a refused grant", fm.callCount())
	}
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailUnverified || got.Reason != awsprobe.ReasonProbeDisabled {
		t.Fatalf("cache %+v", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "unverified" {
		t.Fatalf("row %+v", r)
	}
}

// A grant, an extend and a guardrail refusal carry the check's state; a drop
// and an expiry carry none.
func TestGrantExtendAndGuardrailRefusalRowsCarryTheGuardrail(t *testing.T) {
	b, _, rec, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	ts := withTimers(b)
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b.SetPolicyReader(fr.reader())
	b.Elevate("aws-1", cookie(30))
	*now = now.Add(time.Minute)
	b.Elevate("aws-1", cookie(60))
	b.Drop("aws-1", CredCookie)
	fr.set([]string{powerUserDoc}, nil)
	b.Elevate("aws-1", cookie(30)) // refused: the guardrail is gone
	fr.set([]string{guardrailDoc(t)}, nil)
	*now = now.Add(deniedWindow) // past the refusal throttle
	b.Elevate("aws-1", cookie(30))
	(*ts)[len(*ts)-1].f() // the window expires
	b.RefuseElevation("aws-1", CredBearer, "bad origin")
	var seen []Action
	for _, r := range rec.appr {
		seen = append(seen, r.Action)
		want := ""
		switch {
		case r.Action == ActionGranted || r.Action == ActionExtended:
			want = "attached"
		case r.Action == ActionRefused && r.Error == msgGuardrailNeeded:
			want = "missing"
		}
		if r.Guardrail != want {
			t.Errorf("%s row (%q) has guardrail %q, want %q", r.Action, r.Error, r.Guardrail, want)
		}
	}
	if len(seen) < 7 {
		t.Fatalf("actions %v", seen)
	}
}

// A blocked check is retried once, then refuses: two attempts, each under its own bound.
func TestElevateGuardrailTimeoutRetriesThenRefuses(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.guardTimeout = 50 * time.Millisecond
	fr := &fakeReader{docs: []string{guardrailDoc(t)}, block: make(chan struct{})} // never released: only ctx ends it
	b.SetPolicyReader(fr.reader())
	start := time.Now()
	_, err := b.Elevate("aws-1", cookie(60))
	want := msgGuardrailUnverifiedLead + " The check timed out. Try again."
	if got := refusalOf(t, err); got != want {
		t.Fatalf("message %q", got)
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("the grant waited %v", d)
	}
	if fr.builds() != 2 {
		t.Fatalf("%d attempts, want 2", fr.builds())
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "unverified" {
		t.Fatalf("row %+v", r)
	}
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailUnverified || got.Reason != awsprobe.ReasonTimeout {
		t.Fatalf("cache %+v", got)
	}
	noWriteMint(t, b, fm)
}

// A glitch on the first attempt is retried and the second one grants.
func TestElevateGuardrailRetriesOnce(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	fr := &fakeReader{docs: []string{guardrailDoc(t)}, errFirst: 1}
	b.SetPolicyReader(fr.reader())
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	if fr.builds() != 2 {
		t.Fatalf("%d attempts, want 2", fr.builds())
	}
	if r := lastApproval(rec); r.Action != ActionGranted || r.Guardrail != "attached" {
		t.Fatalf("row %+v", r)
	}
}

// A definite reason (here: no permission) is not retried.
func TestElevateGuardrailNoRetryOnDefiniteReasons(t *testing.T) {
	b, _, _, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	fr := &fakeReader{docsErr: &smithy.GenericAPIError{Code: "AccessDenied"}}
	b.SetPolicyReader(fr.reader())
	if _, err := b.Elevate("aws-1", cookie(60)); !errors.Is(err, ErrElevateRefused) {
		t.Fatalf("err %v", err)
	}
	if fr.builds() != 1 {
		t.Fatalf("%d attempts, want 1", fr.builds())
	}
}

// deletesAllowedDocs is a write role that opted out of the irreversible class
// (allow_irreversible_deletes): the #331 denies and the marker statement.
func deletesAllowedDocs(t *testing.T) []string {
	t.Helper()
	marker := `{"Statement":[{"Sid":"` + awsscope.DeletesAllowedSid + `","Effect":"Deny","Action":"iam:DeletePolicy","Resource":"*"}]}`
	return []string{guardrailDoc(t, awsscope.IrreversibleDenies()...), marker}
}

func TestElevateDeletesAllowedGrantsAndRecords(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.SetPolicyReader((&fakeReader{docs: deletesAllowedDocs(t)}).reader())
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	if r := lastApproval(rec); r.Action != ActionGranted || r.Guardrail != "deletes_allowed" {
		t.Fatalf("row %+v", r)
	}
	mintOnce(t, b)
	_, slim := policies(t)
	if got := writeMint(t, fm).Policy; got != slim {
		t.Fatalf("an opted-out account with allow_iam off mints the slim policy, got:\n%s", got)
	}
}

// #392 design G4: after a restart the display cache is empty (not checked), so a first grant on an opted-out account
// has no red line before the click. The grant's own check fills the cache GuardrailOf (and so the panel's status)
// reads: the panel shows the opt-out at the next view, with no doctor run or other check in between.
func TestElevateOwnCheckFillsTheDisplayCacheTheGrantPanelReads(t *testing.T) {
	b, _, _, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.SetPolicyReader((&fakeReader{docs: deletesAllowedDocs(t)}).reader())
	if got := b.GuardrailOf(*elevBnd()); got.Reason != awsprobe.ReasonNotChecked {
		t.Fatalf("a fresh broker has no result: %+v", got)
	}
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailDeletesAllowed {
		t.Fatalf("the grant's check did not reach the display cache: %+v", got)
	}
}

func TestElevateProdDeletesAllowedRefuses(t *testing.T) {
	sv := liveElev()
	sv.AWS = elevBnd()
	sv.AWS.Prod = true
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": sv})
	withTimers(b)
	b.SetPolicyReader((&fakeReader{docs: deletesAllowedDocs(t)}).reader())
	_, err := b.Elevate("aws-1", ElevateRequest{Minutes: 60, Cred: CredCookie, ConfirmLabel: sv.AWS.Label})
	if got := refusalOf(t, err); got != msgGuardrailProdDeletes {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "deletes_allowed" {
		t.Fatalf("row %+v", r)
	}
	noWriteMint(t, b, fm)
}

// grantedWindow grants a 60 minute window on the shared setup and returns what the tests
// below compare an extend against.
func grantedWindow(t *testing.T, sv SessionView, fr *fakeReader) (*Broker, *memRec, *time.Time, ElevationView) {
	t.Helper()
	b, _, rec, now := setup(t, map[string]SessionView{"aws-1": sv})
	withTimers(b)
	b.SetPolicyReader(fr.reader())
	v, err := b.Elevate("aws-1", ElevateRequest{Minutes: 60, Cred: CredCookie, ConfirmLabel: sv.AWS.Label})
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(5 * time.Minute)
	return b, rec, now, v
}

func windowStillOpen(t *testing.T, b *Broker, want ElevationView) {
	t.Helper()
	v, _ := b.Elevation("aws-1")
	if !v.Active || !v.Until.Equal(want.Until) {
		t.Fatalf("the window changed: %+v, want until %v", v, want.Until)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.elevatedLocked("aws-1", b.now()); !ok {
		t.Fatal("the window no longer mints write credentials")
	}
}

func TestExtendRefusedKeepsTheWindow(t *testing.T) {
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b, rec, _, v := grantedWindow(t, liveElev(), fr)
	fr.set([]string{powerUserDoc}, nil)
	_, err := b.Elevate("aws-1", cookie(60))
	if got := refusalOf(t, err); got != msgGuardrailNeeded {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "missing" {
		t.Fatalf("row %+v", r)
	}
	windowStillOpen(t, b, v)
}

func TestExtendProdDeletesAllowedRefusesAndKeepsTheWindow(t *testing.T) {
	sv := liveElev()
	sv.AWS = elevBnd()
	sv.AWS.Prod = true
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b, rec, _, v := grantedWindow(t, sv, fr)
	fr.set(deletesAllowedDocs(t), nil)
	_, err := b.Elevate("aws-1", ElevateRequest{Minutes: 60, Cred: CredCookie, ConfirmLabel: sv.AWS.Label})
	if got := refusalOf(t, err); got != msgGuardrailProdDeletes {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "deletes_allowed" {
		t.Fatalf("row %+v", r)
	}
	windowStillOpen(t, b, v)
}

// An extend whose check cannot finish goes ahead on the result its own window
// was granted on, and says so in the row.
func TestExtendUnverifiedUsesTheWindowsLastVerifiedResult(t *testing.T) {
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b, rec, _, v := grantedWindow(t, liveElev(), fr)
	b.mu.Lock()
	first := b.elev["aws-1"].verified
	b.mu.Unlock()
	fr.set(nil, errors.New("boom"))
	ev, err := b.Elevate("aws-1", cookie(60))
	if err != nil {
		t.Fatal(err)
	}
	if !ev.Until.After(v.Until) {
		t.Fatalf("the extend did not move the end: %v then %v", v.Until, ev.Until)
	}
	if r := lastApproval(rec); r.Action != ActionExtended || r.Guardrail != "attached_last_verified" {
		t.Fatalf("row %+v", r)
	}
	b.mu.Lock()
	got := b.elev["aws-1"].verified
	b.mu.Unlock()
	if got.State != awsprobe.GuardrailAttached || !got.CheckedAt.Equal(first.CheckedAt) {
		t.Fatalf("the window's verified result changed: %+v, was %+v", got, first)
	}
}

// Fallbacks do not chain past one window: the result keeps its CheckedAt, so a
// second fallback more than a window after it is refused.
func TestExtendFallbackIsBoundedByTheResultsAge(t *testing.T) {
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b, rec, now, _ := grantedWindow(t, liveElev(), fr) // verified at T; now = T+5m
	t0 := now.Add(-5 * time.Minute)
	fr.set(nil, errors.New("boom"))
	*now = t0.Add(55 * time.Minute)
	v1, err := b.Elevate("aws-1", cookie(60)) // first fallback: the result is 55 minutes old
	if err != nil {
		t.Fatal(err)
	}
	if r := lastApproval(rec); r.Action != ActionExtended || r.Guardrail != "attached_last_verified" {
		t.Fatalf("row %+v", r)
	}
	*now = t0.Add(61 * time.Minute) // inside the extended window (to T+115), but the result is 61 minutes old
	_, err = b.Elevate("aws-1", cookie(60))
	if got := refusalOf(t, err); !strings.HasPrefix(got, msgGuardrailUnverifiedLead) {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "unverified" {
		t.Fatalf("row %+v", r)
	}
	windowStillOpen(t, b, v1)
}

// An extend does not fall back over a window that is still pending.
func TestExtendFallbackNeverUsesAPendingWindow(t *testing.T) {
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b, rec, _, v := grantedWindow(t, liveElev(), fr)
	b.mu.Lock()
	b.elev["aws-1"].pending = true
	b.mu.Unlock()
	fr.set(nil, errors.New("boom"))
	_, err := b.Elevate("aws-1", cookie(60))
	if got := refusalOf(t, err); !strings.HasPrefix(got, msgGuardrailUnverifiedLead) {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "unverified" {
		t.Fatalf("row %+v", r)
	}
	b.mu.Lock()
	b.elev["aws-1"].pending = false
	b.mu.Unlock()
	windowStillOpen(t, b, v)
}

// Each condition of the fallback, one at a time. A window for another
// connection never reaches it through Elevate (the conflict check refuses it
// first), so the connection condition is pinned here.
func TestFallbackOKConditions(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	max := 60 * time.Minute
	good := func() *elevation {
		return &elevation{conn: "a", verified: awsprobe.GuardrailResult{State: awsprobe.GuardrailAttached, CheckedAt: t0}}
	}
	for name, c := range map[string]struct {
		mod  func(*elevation) *elevation
		conn string
		at   time.Time
		want bool
	}{
		"verified and fresh":     {func(e *elevation) *elevation { return e }, "a", t0.Add(30 * time.Minute), true},
		"exactly one window old": {func(e *elevation) *elevation { return e }, "a", t0.Add(max), true},
		"older than a window":    {func(e *elevation) *elevation { return e }, "a", t0.Add(max + time.Second), false},
		"no window":              {func(*elevation) *elevation { return nil }, "a", t0, false},
		"pending":                {func(e *elevation) *elevation { e.pending = true; return e }, "a", t0, false},
		"another connection":     {func(e *elevation) *elevation { return e }, "b", t0, false},
		"no verified result":     {func(e *elevation) *elevation { e.verified = awsprobe.GuardrailResult{}; return e }, "a", t0, false},
		"opted-out result":       {func(e *elevation) *elevation { e.verified.State = awsprobe.GuardrailDeletesAllowed; return e }, "a", t0, true},
	} {
		if got := c.mod(good()).fallbackOK(c.conn, c.at, max); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestExtendUnverifiedAfterNoVerifiedResultRefuses(t *testing.T) {
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b, rec, _, v := grantedWindow(t, liveElev(), fr)
	b.mu.Lock()
	b.elev["aws-1"].verified = awsprobe.GuardrailResult{} // a window with no current result of its own
	b.mu.Unlock()
	fr.set(nil, errors.New("boom"))
	_, err := b.Elevate("aws-1", cookie(60))
	if got := refusalOf(t, err); !strings.HasPrefix(got, msgGuardrailUnverifiedLead) {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "unverified" {
		t.Fatalf("row %+v", r)
	}
	windowStillOpen(t, b, v)
}

// The window ends between the fallback snapshot and the decision: what is left
// is a first grant, and a first grant never runs on a cached result.
func TestExtendFallbackNeverBecomesAFirstGrant(t *testing.T) {
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b, rec, _, _ := grantedWindow(t, liveElev(), fr)
	fr.set(nil, errors.New("boom"))
	// Clock reads after the extend's last failed attempt: 1 its CheckedAt, 2 the
	// fallback's age check, 3 the grant's own "measured from here" one, after the
	// snapshot: drop there.
	base := b.now
	reads, fired := 0, false
	b.now = func() time.Time {
		if fr.builds() >= 3 && !fired {
			if reads++; reads == 3 {
				fired = true
				b.Drop("aws-1", CredCookie)
			}
		}
		return base()
	}
	_, err := b.Elevate("aws-1", cookie(60))
	if !fired {
		t.Fatal("the window was never dropped between the snapshot and the decision")
	}
	if got := refusalOf(t, err); !strings.HasPrefix(got, msgGuardrailUnverifiedLead) {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "unverified" {
		t.Fatalf("row %+v", r)
	}
	if v, _ := b.Elevation("aws-1"); v.Active {
		t.Fatalf("a window exists: %+v", v)
	}
}

// KickGuardrail fills the display cache; a first grant ignores it and checks live.
func TestFirstGrantNeverUsesACachedResult(t *testing.T) {
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b.SetPolicyReader(fr.reader())
	b.KickGuardrail("aws-1", "aws", config.Bindings{AWS: elevBnd()})
	b.probeWG.Wait()
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailAttached {
		t.Fatalf("cache %+v", got)
	}
	fr.set(nil, errors.New("boom"))
	_, err := b.Elevate("aws-1", cookie(60))
	if got := refusalOf(t, err); !strings.HasPrefix(got, msgGuardrailUnverifiedLead) {
		t.Fatalf("message %q", got)
	}
	if r := lastApproval(rec); r.Action != ActionRefused || r.Guardrail != "unverified" {
		t.Fatalf("row %+v", r)
	}
	noWriteMint(t, b, fm)
}

// An extend checks again: an account that opts out of the irreversible class
// meanwhile is extended on its new state, and the cache key follows the extend.
func TestExtendRechecksTheGuardrailAndFollowsAnOptOut(t *testing.T) {
	b, fm, rec, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	fr := &fakeReader{docs: []string{powerUserDoc, guardrailDoc(t)}}
	b.SetPolicyReader(fr.reader())
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	mintOnce(t, b)
	_, slim := policies(t)
	if got := writeMint(t, fm).Policy; got != slim {
		t.Fatal("the first window should be slim")
	}
	keyOf := func() string {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.planLocked("aws-1", "", *elevBnd(), "k", b.now(), false).key
	}
	k1 := keyOf()

	// The account opts out of the class; the extend re-checks and records it.
	fr.set(append([]string{powerUserDoc}, deletesAllowedDocs(t)...), nil)
	*now = now.Add(5 * time.Minute)
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatalf("extend: %v", err)
	}
	if r := lastApproval(rec); r.Action != ActionExtended || r.Guardrail != "deletes_allowed" {
		t.Fatalf("extend row %+v", r)
	}
	if k2 := keyOf(); k2 == k1 {
		t.Fatalf("the cache key did not change on extend: %s", k1)
	}
	*now = now.Add(time.Second) // a new key misses the cache
	mintOnce(t, b)
	if got := writeMint(t, fm).Policy; got != slim {
		t.Fatalf("an extend over an opted-out role (allow_iam off) should mint the slim policy")
	}

	// And back: attached again on the next extend.
	fr.set([]string{powerUserDoc, guardrailDoc(t)}, nil)
	if _, err := b.Elevate("aws-1", cookie(30)); err != nil {
		t.Fatal(err)
	}
	if r := lastApproval(rec); r.Action != ActionExtended || r.Guardrail != "attached" {
		t.Fatalf("extend row %+v", r)
	}
	mintOnce(t, b)
	if got := writeMint(t, fm).Policy; got != slim {
		t.Fatal("an extend over a role with the guardrail should mint the slim policy")
	}
}

// A grant refused before the check (here: not a cookie) runs no check.
func TestRefusedGrantRunsNoGuardrailCheck(t *testing.T) {
	b, fm, _, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b.SetPolicyReader(fr.reader())
	b.Elevate("aws-1", ElevateRequest{Minutes: 60, Cred: CredBearer})
	b.Elevate("aws-1", cookie(45))
	if fm.callCount() != 0 || fr.builds() != 0 {
		t.Fatalf("a refused grant ran the check: %d mints, %d reads", fm.callCount(), fr.builds())
	}
}

func elevBindings(names ...string) config.Bindings {
	if len(names) == 0 {
		return config.Bindings{AWS: elevBnd()}
	}
	var bs config.Bindings
	for _, n := range names {
		bs.AWSConns = append(bs.AWSConns, config.AWSConnection{Name: n, AWSBinding: *elevBnd()})
	}
	return bs
}

func TestProbeBaseKicksGuardrailCheck(t *testing.T) {
	b, fm, rec, _ := setup(t, nil)
	fr := &fakeReader{docs: []string{powerUserDoc, guardrailDoc(t)}, block: make(chan struct{})}
	b.SetPolicyReader(fr.reader())

	done := make(chan struct{})
	go func() { b.ProbeBase("aws-1", "aws", elevBindings()); close(done) }()
	select {
	case <-done: // returns while the check is still blocked on the reader
	case <-time.After(5 * time.Second):
		t.Fatal("ProbeBase waited for the guardrail check")
	}
	if got := b.GuardrailOf(*elevBnd()); got.Reason != awsprobe.ReasonNotChecked {
		t.Fatalf("before the check ends: %+v", got)
	}
	close(fr.block)
	b.probeWG.Wait()
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailAttached {
		t.Fatalf("after the check: %+v", got)
	}
	// The mint is audited like a probe mint.
	if fm.callCount() != 1 {
		t.Fatalf("mints %d", fm.callCount())
	}
	rows := rec.snapshot()
	if len(rows) != 1 || rows[0].Outcome != OutcomeProbeMinted || rows[0].SessionID != "aws-1" || rows[0].RoleARN != elevBnd().RoleARN {
		t.Fatalf("rows %+v", rows)
	}
}

func TestProbeBaseKickChecksOnlyElevateConnections(t *testing.T) {
	b, fm, _, _ := setup(t, nil)
	fr := &fakeReader{docs: []string{guardrailDoc(t)}}
	b.SetPolicyReader(fr.reader())
	direct := *elevBnd()
	direct.Mode = config.AWSModeSSODirect
	bs := config.Bindings{AWSConns: []config.AWSConnection{
		{Name: "plain", AWSBinding: *binding()},
		{Name: "direct", AWSBinding: direct},
	}}
	b.ProbeBase("aws-1", "aws", bs)
	b.ProbeBase("aws-2", "aws", config.Bindings{AWS: binding()})
	b.probeWG.Wait()
	if fm.callCount() != 0 || fr.builds() != 0 {
		t.Fatalf("a connection without elevate (or sso_direct) was checked: %d mints", fm.callCount())
	}
	if got := b.GuardrailOf(*elevBnd()); got.Reason != awsprobe.ReasonNotChecked {
		t.Fatalf("cache %+v", got)
	}
}

// Connections that share a (profile, read role, write role) are checked once,
// and a second spawn while the check is in flight starts no second one.
func TestProbeBaseKickDedupes(t *testing.T) {
	b, fm, _, _ := setup(t, nil)
	fr := &fakeReader{docs: []string{guardrailDoc(t)}, block: make(chan struct{})}
	b.SetPolicyReader(fr.reader())
	b.ProbeBase("aws-1", "aws", elevBindings("a", "b", "c"))
	b.ProbeBase("aws-2", "aws", elevBindings("a"))
	close(fr.block)
	b.probeWG.Wait()
	if fm.callCount() != 1 || fr.builds() != 1 {
		t.Fatalf("%d mints, %d reads; want one check", fm.callCount(), fr.builds())
	}
	// Once it ended the next spawn checks again.
	b.ProbeBase("aws-3", "aws", elevBindings("a"))
	b.probeWG.Wait()
	if fr.builds() != 2 {
		t.Fatalf("%d reads after the next spawn", fr.builds())
	}
}

func TestProbeBaseKickWithoutReaderRecordsProbeDisabled(t *testing.T) {
	b, fm, _, _ := setup(t, nil)
	b.SetPolicyReader(nil)
	b.ProbeBase("aws-1", "aws", elevBindings())
	b.probeWG.Wait()
	if fm.callCount() != 0 {
		t.Fatalf("minted %d times with no reader", fm.callCount())
	}
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailUnverified || got.Reason != awsprobe.ReasonProbeDisabled {
		t.Fatalf("cache %+v", got)
	}
}

// StopProbes ends a check still blocked on IAM and no check starts after it.
func TestStopProbesEndsGuardrailChecks(t *testing.T) {
	b, fm, _, _ := setup(t, nil)
	b.probeTimeout = time.Minute // only the broker's own context can end it
	fr := &fakeReader{docs: []string{guardrailDoc(t)}, block: make(chan struct{})}
	b.SetPolicyReader(fr.reader())
	b.ProbeBase("aws-1", "aws", elevBindings())
	for i := 0; i < 500 && fr.builds() == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if fr.builds() == 0 {
		t.Fatal("the check never reached the reader")
	}
	start := time.Now()
	b.StopProbes(50 * time.Millisecond)
	waited := make(chan struct{})
	go func() { b.probeWG.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("the check goroutine outlived StopProbes")
	}
	if time.Since(start) > 4*time.Second {
		t.Fatal("StopProbes did not return promptly")
	}
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailUnverified || got.Reason != awsprobe.ReasonTimeout {
		t.Fatalf("cache after a cancelled check: %+v", got)
	}
	n := fm.callCount()
	b.ProbeBase("aws-2", "aws", elevBindings())
	b.probeWG.Wait()
	if fm.callCount() != n {
		t.Fatal("a check started after StopProbes")
	}
}

func TestGuardrailCheckErrorsNeverReachTheReasons(t *testing.T) {
	b, _, rec, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.SetPolicyReader((&fakeReader{docsErr: errors.New("secret arn:aws:iam::123456789012:role/x AKIA123")}).reader())
	b.Elevate("aws-1", cookie(30))
	got := b.GuardrailOf(*elevBnd())
	s, _ := json.Marshal(got)
	if strings.Contains(string(s), "123456789012") || strings.Contains(string(s), "AKIA") || got.Reason != awsprobe.ReasonError {
		t.Fatalf("result %s", s)
	}
	if r := lastApproval(rec); strings.Contains(r.Error+r.Guardrail, "AKIA") {
		t.Fatalf("row %+v", r)
	}
}

// An old store gains the column on open, an old row reads back empty and the
// value round-trips.
func TestApprovalRowGuardrailColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		approvalSchemaBeforeEntry,
		`INSERT INTO approval_audit (ts, session_id, action, minutes, reason, cred) VALUES (1, 'old', 'granted', 30, 'old grant', 'cookie')`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	var a *Audit
	for i := 0; i < 2; i++ { // idempotent
		if a != nil {
			a.Close()
		}
		if a, err = OpenAudit(path); err != nil {
			t.Fatal(err)
		}
	}
	defer a.Close()
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('approval_audit') WHERE name = 'guardrail'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("guardrail column: n=%d err=%v", n, err)
	}
	t0 := time.Unix(1_800_000_000, 0)
	for _, g := range []string{"attached", "missing", "unverified", ""} {
		if err := a.RecordApproval(ApprovalRow{Time: t0, SessionID: "new-" + g, Action: ActionGranted, Minutes: 30, Cred: "cookie", Guardrail: g}); err != nil {
			t.Fatal(err)
		}
	}
	if rows, err := a.ApprovalsForSession("old", 10); err != nil || len(rows) != 1 || rows[0].Guardrail != "" || rows[0].Reason != "old grant" {
		t.Fatalf("old row: %+v %v", rows, err)
	}
	for _, g := range []string{"attached", "missing", "unverified", ""} {
		rows, err := a.ApprovalsForSession("new-"+g, 10)
		if err != nil || len(rows) != 1 || rows[0].Guardrail != g {
			t.Fatalf("%q: %+v %v", g, rows, err)
		}
		act, err := a.ActivityApprovals("new-"+g, 0, 0, 10)
		if err != nil || len(act) != 1 || act[0].Guardrail != g {
			t.Fatalf("activity %q: %+v %v", g, act, err)
		}
	}
}

// With allow_iam on the agent could remove a deny held in an inline or custom
// policy, so the window mints the full policy even though the guardrail is
// attached; the row still records the check's state.
func TestElevateGuardrailAttachedAllowIAMMintsFull(t *testing.T) {
	sv := liveElev()
	sv.AWS = elevBnd()
	sv.AWS.Elevate.AllowIAM = true
	b, fm, rec, _ := setup(t, map[string]SessionView{"aws-1": sv})
	withTimers(b)
	b.SetPolicyReader((&fakeReader{docs: []string{powerUserDoc, guardrailDocWithBoundary(t, boundaryARN)}, boundaryDoc: boundaryDocOK(t)}).reader())
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	if r := lastApproval(rec); r.Action != ActionGranted || r.Guardrail != "attached" {
		t.Fatalf("row %+v", r)
	}
	if got := b.GuardrailOf(*sv.AWS); got.State != awsprobe.GuardrailAttached {
		t.Fatalf("cache %+v", got)
	}
	mintOnce(t, b)
	el := sv.AWS.Elevate.Scope()
	full, err := awsscope.ElevatedPolicy("aws", sv.AWS.S3Read, el)
	if err != nil {
		t.Fatal(err)
	}
	slim, err := awsscope.ElevatedPolicyGuarded("aws", sv.AWS.S3Read, el)
	if err != nil {
		t.Fatal(err)
	}
	if full == slim {
		t.Fatal("the slim and the full policy are the same: the test cannot tell them apart")
	}
	if got := writeMint(t, fm).Policy; got != full {
		t.Fatalf("allow_iam on must mint the full policy, got:\n%s", got)
	}
}

func TestSlimWindowRule(t *testing.T) {
	att := awsprobe.GuardrailResult{State: awsprobe.GuardrailAttached}
	for name, c := range map[string]struct {
		res  awsprobe.GuardrailResult
		el   *config.AWSElevate
		want bool
	}{
		"attached, allow_iam off":        {att, &config.AWSElevate{}, true},
		"attached, allow_iam on":         {att, &config.AWSElevate{AllowIAM: true}, false},
		"deletes_allowed, allow_iam off": {awsprobe.GuardrailResult{State: awsprobe.GuardrailDeletesAllowed}, &config.AWSElevate{}, true},
		"deletes_allowed, allow_iam on":  {awsprobe.GuardrailResult{State: awsprobe.GuardrailDeletesAllowed}, &config.AWSElevate{AllowIAM: true}, false},
		"attached, no elevate":           {att, nil, false},
		"missing":                        {awsprobe.GuardrailResult{State: awsprobe.GuardrailMissing}, &config.AWSElevate{}, false},
		"outdated":                       {awsprobe.GuardrailResult{State: awsprobe.GuardrailOutdated}, &config.AWSElevate{}, false},
		"unverified":                     {awsprobe.GuardrailNotChecked(), &config.AWSElevate{}, false},
	} {
		if got := slimWindow(c.res, c.el); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// A check that started before the cached one (a slow spawn-time check that
// ends after a grant's) does not replace the newer result (host review minor).
func TestGuardrailCacheKeepsTheLaterStartedCheck(t *testing.T) {
	b, _, _, _ := setup(t, map[string]SessionView{"aws-1": liveElev()})
	tg, _ := GuardrailTargetOf(*elevBnd())
	k := guardKeyOf(tg)
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	b.mu.Lock()
	b.storeGuardrailLocked(k, awsprobe.GuardrailResult{State: awsprobe.GuardrailAttached}, t0.Add(time.Second))
	b.storeGuardrailLocked(k, awsprobe.GuardrailResult{State: awsprobe.GuardrailUnverified, Reason: awsprobe.ReasonTimeout}, t0)
	b.mu.Unlock()
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailAttached {
		t.Fatalf("an older-started check replaced the newer result: %+v", got)
	}
	b.mu.Lock()
	b.storeGuardrailLocked(k, awsprobe.GuardrailResult{State: awsprobe.GuardrailMissing}, t0.Add(time.Second))
	b.mu.Unlock()
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailMissing {
		t.Fatalf("a check started at the same time must replace it (last wins): %+v", got)
	}
}

// KickGuardrail is the check the daemon runs at boot for a session that
// survived a restart: it fills GuardrailOf, in the background, once.
func TestKickGuardrailChecksASurvivingSessionsBindings(t *testing.T) {
	b, fm, _, _ := setup(t, nil)
	b.SetPolicyReader((&fakeReader{docs: []string{powerUserDoc, guardrailDoc(t)}}).reader())
	if got := b.GuardrailOf(*elevBnd()); got.Reason != awsprobe.ReasonNotChecked {
		t.Fatalf("a fresh broker has nothing cached: %+v", got)
	}
	b.KickGuardrail("aws-1", "aws", elevBindings())
	b.probeWG.Wait()
	if got := b.GuardrailOf(*elevBnd()); got.State != awsprobe.GuardrailAttached {
		t.Fatalf("after the kick: %+v", got)
	}
	if fm.callCount() != 1 {
		t.Fatalf("mints %d", fm.callCount())
	}
	// After StopProbes no check starts.
	b2, fm2, _, _ := setup(t, nil)
	b2.SetPolicyReader((&fakeReader{docs: []string{guardrailDoc(t)}}).reader())
	b2.StopProbes(time.Second)
	b2.KickGuardrail("aws-1", "aws", elevBindings())
	b2.probeWG.Wait()
	if fm2.callCount() != 0 {
		t.Fatalf("a check started after StopProbes: %d mints", fm2.callCount())
	}
}

// --- the trust of apps that run without a sign-in ----------------------------

const (
	guardARN     = "arn:aws:iam::123456789012:policy/agentbox-write-guardrail"
	appTrustARN  = "arn:aws:iam::123456789012:policy/agentbox-app-trust-0a1b2c3d"
	sidTrust     = "CuliBoxAppTrustKept"
	sidRoles     = "CuliBoxAppRolesKept"
	sidAttached  = "CuliBoxGuardrailAttached"
	testAccount  = "123456789012"
	otherAccount = "111122223333"
)

var optOutRE = regexp.MustCompile(`(?s)%\{ if allow_irreversible_deletes ~\}\n.*?%\{ else ~\}\n(.*?)%\{ endif ~\}\n`)

// agentRoleDoc is a policy of docs/aws/agent-role as Terraform renders it for the
// test account, with only the statements that keep accepts.
func agentRoleDoc(t *testing.T, name string, keep func(sid string) bool) string {
	t.Helper()
	raw, err := os.ReadFile("../../docs/aws/agent-role/" + name + ".json.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.NewReplacer("${guardrail_arn}", guardARN, "${boundary_arn}", boundaryARN,
		"${partition}", "aws", "${account}", testAccount).Replace(optOutRE.ReplaceAllString(string(raw), "$1"))
	var d struct {
		Version   string
		Statement []map[string]any
	}
	if err := json.Unmarshal([]byte(text), &d); err != nil {
		t.Fatal(err)
	}
	d.Statement = slices.DeleteFunc(d.Statement, func(s map[string]any) bool { return !keep(s["Sid"].(string)) })
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func current(string) bool { return true }

// older is a policy from before the denies for apps without a sign-in: the two
// statements are all that was added to either template for them.
func older(sid string) bool { return sid != sidTrust && sid != sidRoles }

func guardPolicy(t *testing.T, keep func(string) bool) awsprobe.RolePolicy {
	return awsprobe.RolePolicy{ARN: guardARN, Doc: agentRoleDoc(t, "guardrail", keep)}
}

// appTrustPolicy is the policy CuliBox's own file puts on a write role: the
// denies alone, protecting itself.
func appTrustPolicy(t *testing.T) awsprobe.RolePolicy {
	doc := agentRoleDoc(t, "guardrail", func(sid string) bool { return sid == sidTrust || sid == sidRoles || sid == sidAttached })
	return awsprobe.RolePolicy{ARN: appTrustARN, Doc: strings.ReplaceAll(doc, guardARN, appTrustARN)}
}

func pols(ps ...awsprobe.RolePolicy) []awsprobe.RolePolicy { return ps }

// trustCases are the write roles a window is and is not opened on while the
// account lets apps run without a sign-in. Every one passes the guardrail check.
func trustCases(t *testing.T) map[string]struct {
	role     []awsprobe.RolePolicy
	allowIAM bool
	boundary string
	missing  string // "" = kept
} {
	oldGuard, guard, app := guardPolicy(t, older), guardPolicy(t, current), appTrustPolicy(t)
	inline := func(p awsprobe.RolePolicy) awsprobe.RolePolicy { p.ARN = ""; return p }
	renamed := func(p awsprobe.RolePolicy, arn string) awsprobe.RolePolicy {
		return awsprobe.RolePolicy{ARN: arn, Doc: strings.ReplaceAll(p.Doc, p.ARN, arn)}
	}
	power := awsprobe.RolePolicy{ARN: "arn:aws:iam::aws:policy/PowerUserAccess", Doc: powerUserDoc}
	otherBoundary := awsprobe.RolePolicy{ARN: guardARN,
		Doc: strings.ReplaceAll(guard.Doc, boundaryARN, "arn:aws:iam::123456789012:policy/team-boundary")}
	boundary, oldBoundary := agentRoleDoc(t, "boundary", current), agentRoleDoc(t, "boundary", older)
	return map[string]struct {
		role     []awsprobe.RolePolicy
		allowIAM bool
		boundary string
		missing  string
	}{
		"the current guardrail":                            {role: pols(power, guard)},
		"an older guardrail and the file's policy":         {role: pols(power, oldGuard, app)},
		"an older guardrail":                               {role: pols(power, oldGuard), missing: "rolesanywhere:Update* on *"},
		"the denies in an inline policy":                   {role: pols(power, inline(guard)), missing: "a policy named agentbox-*"},
		"the denies under a name nothing protects":         {role: pols(renamed(guard, "arn:aws:iam::123456789012:policy/my-guardrail")), missing: "a policy named agentbox-*"},
		"the denies split over two policies":               {role: pols(guardPolicy(t, func(s string) bool { return s != sidRoles }), renamed(awsprobe.RolePolicy{ARN: guardARN, Doc: agentRoleDoc(t, "guardrail", func(s string) bool { return s == sidRoles })}, appTrustARN)), missing: "rolesanywhere:Update* on *"},
		"allow_iam, both files current":                    {role: pols(power, guard), allowIAM: true, boundary: boundary},
		"allow_iam, both policies on the role":             {role: pols(app, guard), allowIAM: true, boundary: boundary},
		"allow_iam, an older boundary":                     {role: pols(power, guard), allowIAM: true, boundary: oldBoundary, missing: "in the workload boundary: rolesanywhere:Update* on *"},
		"allow_iam, a boundary with another name":          {role: pols(power, otherBoundary), allowIAM: true, boundary: boundary, missing: "a boundary named agentbox-*"},
		"allow_iam, the file's policy is not enough":       {role: pols(oldGuard, app), allowIAM: true, boundary: boundary, missing: "iam:CreateRole"},
		"allow_iam, the boundary rule in an inline policy": {role: pols(inline(oldGuard), guardPolicy(t, func(s string) bool { return s != "CuliBoxBoundaryRequired" })), allowIAM: true, boundary: boundary, missing: "iam:CreateRole"},
		"allow_iam, an older guardrail and boundary":       {role: pols(power, oldGuard, app), allowIAM: true, boundary: oldBoundary, missing: "iam:CreateRole"},
		"allow_iam, a boundary that can be taken off":      {role: pols(power, guard), allowIAM: true, boundary: agentRoleDoc(t, "boundary", func(s string) bool { return s != "CuliBoxBoundaryKept" }), missing: "in the workload boundary: iam:DeleteRolePermissionsBoundary"},
		"allow_iam, a guardrail that lets it be taken off": {role: pols(power, guardPolicy(t, func(s string) bool { return s != "CuliBoxBoundaryKept" })), allowIAM: true, boundary: boundary, missing: "iam:DeleteRolePermissionsBoundary"},
		"no allow_iam, an older boundary":                  {role: pols(guard), boundary: oldBoundary},
	}
}

func TestCheckAppTrust(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for name, c := range trustCases(t) {
		fm := &fakeMinter{now: func() time.Time { return now }}
		fr := &fakeReader{attached: c.role, boundaryDoc: c.boundary}
		tg := guardTarget()
		tg.AllowIAM = c.allowIAM
		missing, err := CheckAppTrust(context.Background(), fm, fr.reader(), tg, "agentbox-s-1")
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if (len(missing) == 0) != (c.missing == "") || !strings.Contains(strings.Join(missing, "\n"), c.missing) {
			t.Errorf("%s: missing %v, want %q", name, missing, c.missing)
		}
		if len(fm.calls) != 1 || fm.calls[0].RoleARN != tg.ReadRoleARN || len(fr.names) != 1 || fr.names[0] != "agentbox-agent-write" {
			t.Errorf("%s: mints %+v, roles read %v", name, fm.calls, fr.names)
		}
		if !c.allowIAM && len(fr.managed) != 0 {
			t.Errorf("%s: the boundary was read: %v", name, fr.managed)
		}
	}
}

// What cannot be read is an error and never "nothing missing"; the error holds
// none of AWS's words.
func TestCheckAppTrustUnread(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	fm := &fakeMinter{now: func() time.Time { return now }}
	denied := &smithy.GenericAPIError{Code: "AccessDenied", Message: "secret detail"}
	guard := pols(guardPolicy(t, current))
	bare := guardTarget()
	bare.WriteRoleARN = ""
	for name, c := range map[string]struct {
		m    Minter
		read PolicyReader
		t    GuardrailTarget
	}{
		"no reader":           {fm, nil, guardTarget()},
		"no write role":       {fm, (&fakeReader{attached: guard}).reader(), bare},
		"no sign-in":          {&fakeMinter{now: fm.now, err: fmt.Errorf("secret detail: %w", ErrSSOExpired)}, (&fakeReader{attached: guard}).reader(), guardTarget()},
		"no reader built":     {fm, (&fakeReader{buildErr: denied}).reader(), guardTarget()},
		"policies unread":     {fm, (&fakeReader{docsErr: denied}).reader(), guardTarget()},
		"boundary unread":     {fm, (&fakeReader{attached: guard, boundaryErr: denied}).reader(), iamTarget()},
		"not a document":      {fm, (&fakeReader{attached: pols(awsprobe.RolePolicy{ARN: guardARN, Doc: "{"})}).reader(), guardTarget()},
		"boundary not a text": {fm, (&fakeReader{attached: guard, boundaryDoc: "{"}).reader(), iamTarget()},
	} {
		missing, err := CheckAppTrust(context.Background(), c.m, c.read, c.t, "n")
		if err == nil || len(missing) == 0 {
			t.Errorf("%s: missing %v, err %v", name, missing, err)
			continue
		}
		if strings.Contains(err.Error(), "secret detail") {
			t.Errorf("%s: the error holds AWS's words: %v", name, err)
		}
	}
}

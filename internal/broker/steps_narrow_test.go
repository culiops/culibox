package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
)

// An app step on an sso_direct connection: AWS limits its credential to the
// app's reads where it can, and an approval that says it is limited never gets
// the credential of the whole permission set again.

type scopeAsk struct {
	c                    Creds
	region, policy, note string
}

// fakeScoper is AWS narrowing a credential. answer nil narrows.
type fakeScoper struct {
	mu     sync.Mutex
	asks   []scopeAsk
	answer func(call int, c Creds) (Creds, error)
}

func (f *fakeScoper) Scope(_ context.Context, c Creds, region, policy, note string) (Creds, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks = append(f.asks, scopeAsk{c, region, policy, note})
	if f.answer != nil {
		return f.answer(len(f.asks), c)
	}
	return narrowCreds(c), nil
}

func (f *fakeScoper) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.asks) }

// ssoPrincipal is the session of the role ssoRoleARN, as STS writes it.
const ssoPrincipal = "arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_ReadOnly_0123456789abcdef/someone@example.com"

func narrowCreds(c Creds) Creds {
	return Creds{AccessKeyID: "ASIANARROW", SecretAccessKey: "ns", SessionToken: "nt", Expiration: c.Expiration.Add(-45 * time.Minute), Principal: ssoPrincipal}
}

var (
	errScopeDenied = &MintError{Code: "AccessDenied", Detail: "User: " + ssoPrincipal + " is not authorized", cause: ErrScopeNotAllowed}
	errScopeBroken = &MintError{Code: "Timeout", Detail: "User: " + ssoPrincipal + " waited"}
)

// ssoStepRig is an app step on an sso_direct connection whose record says n.
type ssoStepRig struct {
	*appStep
	aws *fakeScoper
	tok string
}

func newSSOStep(t *testing.T, n permission.Narrowing, setting bool) *ssoStepRig {
	t.Helper()
	ssoDirectFiles(t)
	b, fm, rec, now := setup(t, nil)
	fm.exp = func(MintInput) time.Time { return now.Add(time.Hour) }
	g := &fakeGate{}
	for range 12 {
		g.results = append(g.results, readOnly())
	}
	b.SetGate(g.fn)
	want := permission.Target{Provider: permission.ProviderAWS, Connection: "ro", Account: "123456789012", Identity: "AWSReservedSSO_ReadOnly",
		Region: "ap-southeast-1", NarrowedBy: n, Actions: stepActions}
	r := &ssoStepRig{aws: &fakeScoper{}, appStep: &appStep{b: b, fm: fm, rec: rec, now: now, gate: g, want: want,
		ap: &fakeApprovals{power: &permission.Power{Targets: []permission.Target{want}}},
		sc: StepConn{Conn: config.AWSConnection{Name: "ro", AWSBinding: *ssoDirectBinding()}, Actions: stepActions, MayScope: setting}}}
	b.SetApprovals(r.ap)
	b.SetScoper(r.aws)
	r.tok = addStep(t, b, stepGrant(r.sc))
	return r
}

func (r *ssoStepRig) ask() *httptest.ResponseRecorder { return r.call(r.tok) }

// record is how the record says the connection is narrowed.
func (r *ssoStepRig) record() permission.Narrowing {
	n, _ := r.ap.Narrowing(stepReq, "ro")
	return n
}

// set makes the record say n from now on.
func (r *ssoStepRig) set(n permission.Narrowing) {
	r.ap.mu.Lock()
	defer r.ap.mu.Unlock()
	r.ap.setNarrowingLocked("ro", n)
}

func wide(w *httptest.ResponseRecorder) bool { return strings.Contains(w.Body.String(), "ASIAFAKE") }
func narrow(w *httptest.ResponseRecorder) bool {
	return strings.Contains(w.Body.String(), "ASIANARROW")
}

// noneWide fails when the broker holds the credential of the whole set.
func (r *ssoStepRig) noneWide(t *testing.T) {
	t.Helper()
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	for _, c := range r.b.cache {
		if c.creds.AccessKeyID != "ASIANARROW" {
			t.Errorf("the cache holds %s", c.creds.AccessKeyID)
		}
	}
}

// withheld fails unless w is a refusal with a static text, nothing wide is
// cached, and no row says that a credential left.
func (r *ssoStepRig) withheld(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var body map[string]string
	decode(t, w, &body)
	if w.Code == http.StatusOK || len(body) != 1 || (body["error"] != stepDeniedReply && body["error"] != boxNotNarrowed) {
		t.Fatalf("status %d body %s; want a static refusal", w.Code, w.Body)
	}
	r.noneWide(t)
	for _, row := range r.rec.snapshot() {
		if row.Outcome == OutcomeMinted && row.Narrowed != permission.PerTask {
			t.Errorf("row %+v", row)
		}
		if strings.Contains(row.Error, "someone@example.com") {
			t.Errorf("the row names the person's sign-in: %q", row.Error)
		}
	}
}

// One test for each cell of the table: the setting, what the record says, and
// what AWS answers.
func TestStepNarrowingTable(t *testing.T) {
	works := func(_ int, c Creds) (Creds, error) { return narrowCreds(c), nil }
	fails := func(err error) func(int, Creds) (Creds, error) {
		return func(int, Creds) (Creds, error) { return Creds{}, err }
	}
	const never, today, limited, lost, retry = "never asked", "as today", "limited", "lost", "retry"
	for name, tc := range map[string]struct {
		setting bool
		record  permission.Narrowing
		answer  func(int, Creds) (Creds, error)
		want    string
	}{
		"off, not narrowed":              {false, permission.NotNarrowed, works, never},
		"on, not narrowed, works":        {true, permission.NotNarrowed, works, limited},
		"on, not narrowed, not allowed":  {true, permission.NotNarrowed, fails(errScopeDenied), today},
		"on, not narrowed, other error":  {true, permission.NotNarrowed, fails(errScopeBroken), today},
		"on, per task, works":            {true, permission.PerTask, works, limited},
		"off, per task, works":           {false, permission.PerTask, works, limited},
		"on, per task, not allowed":      {true, permission.PerTask, fails(errScopeDenied), lost},
		"off, per task, not allowed":     {false, permission.PerTask, fails(errScopeDenied), lost},
		"on, per task, other error":      {true, permission.PerTask, fails(errScopeBroken), retry},
		"off, per task, other error":     {false, permission.PerTask, fails(errScopeBroken), retry},
		"off, per task, a short sign-in": {false, permission.PerTask, fails(&MintError{Code: CodeSessionTooShort}), retry},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSSOStep(t, tc.record, tc.setting)
			r.aws.answer = tc.answer
			w := r.ask()
			row := lastRow(r.rec)
			asked := 1
			if tc.want == never {
				asked = 0
			}
			if r.aws.count() != asked {
				t.Fatalf("AWS was asked %d times to narrow, want %d", r.aws.count(), asked)
			}
			switch tc.want {
			case never, today:
				if w.Code != 200 || !wide(w) || row.Outcome != OutcomeMinted || row.Narrowed != permission.NotNarrowed {
					t.Fatalf("%d %s; row %+v", w.Code, w.Body, row)
				}
				if r.record() != permission.NotNarrowed || r.ap.narrowed != 0 || r.b.StepRefused(stepID) != nil {
					t.Fatalf("record %s, %d calls of Narrowed, refused %v", r.record(), r.ap.narrowed, r.b.StepRefused(stepID))
				}
			case limited:
				if w.Code != 200 || !narrow(w) || wide(w) || row.Outcome != OutcomeMinted || row.Narrowed != permission.PerTask {
					t.Fatalf("%d %s; row %+v", w.Code, w.Body, row)
				}
				r.noneWide(t)
				wrote := 0
				if tc.record == permission.NotNarrowed {
					wrote = 1
				}
				if r.record() != permission.PerTask || r.ap.narrowed != wrote || r.b.StepRefused(stepID) != nil {
					t.Fatalf("record %s, %d calls of Narrowed, refused %v", r.record(), r.ap.narrowed, r.b.StepRefused(stepID))
				}
				a := r.aws.asks[0]
				policy, err := awsscope.AllowListPolicy("aws", stepActions, nil)
				if err != nil || a.c.AccessKeyID != "ASIAFAKE" || a.region != "ap-southeast-1" || a.policy != policy || a.note == "" {
					t.Fatalf("asked %+v (%v)", a, err)
				}
			case lost, retry:
				r.withheld(t, w)
				status := http.StatusForbidden
				if tc.want == retry {
					status = http.StatusServiceUnavailable
				}
				var ne *NarrowingError
				if err := r.b.StepRefused(stepID); !errors.As(err, &ne) || ne.Lost != (tc.want == lost) || ne.Connection != "ro" || ne.Code == "" {
					t.Fatalf("refused = %+v", err)
				}
				if w.Code != status || row.Outcome != OutcomeSTSError || !strings.Contains(row.Error, ne.Code) || row.Narrowed != permission.PerTask {
					t.Fatalf("status %d, row %+v", w.Code, row)
				}
				if r.record() != permission.PerTask {
					t.Fatalf("record %s", r.record())
				}
			}
		})
	}
}

// The mode is read at every mint: what AWS did once in a step it must do for the
// rest of that step.
func TestTryBecomesMustInsideOneStep(t *testing.T) {
	r := newSSOStep(t, permission.NotNarrowed, true)
	r.aws.answer = func(call int, c Creds) (Creds, error) {
		if call == 1 {
			return narrowCreds(c), nil
		}
		return Creds{}, errScopeDenied
	}
	if w := r.ask(); w.Code != 200 || !narrow(w) {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	*r.now = r.now.Add(11 * time.Minute) // less than refreshMargin left
	w := r.ask()
	if r.fm.callCount() != 2 || r.aws.count() != 2 {
		t.Fatalf("%d mints, %d narrowings, want 2 and 2", r.fm.callCount(), r.aws.count())
	}
	r.withheld(t, w)
	var ne *NarrowingError
	if err := r.b.StepRefused(stepID); !errors.As(err, &ne) || !ne.Lost {
		t.Fatalf("refused = %v", err)
	}
	// It works again: the step was not refused after all.
	r.aws.answer = nil
	if w := r.ask(); w.Code != 200 || !narrow(w) || r.b.StepRefused(stepID) != nil {
		t.Fatalf("again: %d %s, refused %v", w.Code, w.Body, r.b.StepRefused(stepID))
	}
}

// A record that says per_task never gets the wide credential, whatever is wrong
// with the narrowing, with the setting on or off.
func TestPerTaskNeverFallsBack(t *testing.T) {
	change := func(f func(got *Creds, caller Creds)) func(int, Creds) (Creds, error) {
		return func(_ int, c Creds) (Creds, error) {
			got := narrowCreds(c)
			f(&got, c)
			return got, nil
		}
	}
	for name, tc := range map[string]struct {
		answer func(int, Creds) (Creds, error)
		prep   func(r *ssoStepRig)
	}{
		"no scoper":              {prep: func(r *ssoStepRig) { r.b.SetScoper(nil) }},
		"denied":                 {answer: func(int, Creds) (Creds, error) { return Creds{}, errScopeDenied }},
		"fails":                  {answer: func(int, Creds) (Creds, error) { return Creds{}, errScopeBroken }},
		"fails, with the wide":   {answer: func(_ int, c Creds) (Creds, error) { return c, errScopeBroken }},
		"the wide one":           {answer: func(_ int, c Creds) (Creds, error) { return c, nil }},
		"the wide one, as right": {answer: change(func(got *Creds, c Creds) { p := got.Principal; *got = c; got.Principal = p })},
		"the wide one's token":   {answer: change(func(got *Creds, c Creds) { got.SessionToken = c.SessionToken })},
		"nothing":                {answer: func(int, Creds) (Creds, error) { return Creds{}, nil }},
		"nobody":                 {answer: change(func(got *Creds, _ Creds) { got.Principal = "" })},
		"another set":            {answer: change(func(got *Creds, _ Creds) { got.Principal = strings.Replace(ssoPrincipal, "_ReadOnly_", "_Admin_", 1) })},
		"another role of the set's name": {answer: change(func(got *Creds, _ Creds) {
			got.Principal = strings.Replace(ssoPrincipal, "0123456789abcdef", "fedcba9876543210", 1)
		})},
		"another account": {answer: change(func(got *Creds, _ Creds) {
			got.Principal = strings.Replace(ssoPrincipal, "123456789012", "111122223333", 1)
		})},
		"a role, not a session":  {answer: change(func(got *Creds, _ Creds) { got.Principal = ssoRoleARN })},
		"longer than the caller": {answer: change(func(got *Creds, c Creds) { got.Expiration = c.Expiration.Add(time.Second) })},
	} {
		for _, setting := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				r := newSSOStep(t, permission.PerTask, setting)
				r.aws.answer = tc.answer
				if tc.prep != nil {
					tc.prep(r)
				}
				for range 2 {
					r.withheld(t, r.ask())
				}
				var ne *NarrowingError
				if err := r.b.StepRefused(stepID); !errors.As(err, &ne) {
					t.Fatalf("refused = %v", err)
				}
			})
		}
	}
}

// The check is about the narrowing the credential really has: a record that
// becomes per_task at any of the three checks gets nothing wide.
func TestEveryCheckRefusesAWideCredential(t *testing.T) {
	for at := 1; at <= 3; at++ {
		r := newSSOStep(t, permission.NotNarrowed, false)
		r.ap.refuse = func(call int) error { // called with the lock of ap held
			if call == at {
				r.ap.setNarrowingLocked("ro", permission.PerTask)
			}
			return nil
		}
		w := r.ask()
		refusedPlainly(t, w)
		r.noneWide(t)
		if n := len(r.ap.asked()); n != at {
			t.Fatalf("refused at check %d, want %d", n, at)
		}
		if row := lastRow(r.rec); row.Outcome != OutcomeDeniedApproval || !errors.Is(r.b.StepRefused(stepID), permission.ErrOtherPower) {
			t.Fatalf("check %d: row %+v", at, row)
		}
	}
}

// A wide credential that was cached before the record became per_task is not
// served after it, and the other way round.
func TestNarrowingIsInTheCacheKey(t *testing.T) {
	r := newSSOStep(t, permission.NotNarrowed, false)
	if w := r.ask(); !wide(w) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r.set(permission.PerTask)
	if w := r.ask(); !narrow(w) || r.fm.callCount() != 2 {
		t.Fatalf("per task: %d %s, %d mints", w.Code, w.Body, r.fm.callCount())
	}
	if w := r.ask(); !narrow(w) || r.fm.callCount() != 2 { // from the cache
		t.Fatalf("again: %d %s, %d mints", w.Code, w.Body, r.fm.callCount())
	}
	r.set(permission.NotNarrowed)
	if w := r.ask(); !wide(w) || r.fm.callCount() != 3 {
		t.Fatalf("not narrowed: %d %s, %d mints", w.Code, w.Body, r.fm.callCount())
	}
}

// The read-only gate comes first: a permission set it refuses is not narrowed
// into one that passes.
func TestScopedKeepsTheGate(t *testing.T) {
	for _, n := range []permission.Narrowing{permission.NotNarrowed, permission.PerTask} {
		r := newSSOStep(t, n, true)
		r.gate.results = []awsprobe.GateResult{wideResult("s3:Put*")}
		w := r.ask()
		if w.Code == 200 || wide(w) || narrow(w) || r.aws.count() != 0 {
			t.Fatalf("%s: %d %s, %d narrowings", n, w.Code, w.Body, r.aws.count())
		}
		if row := lastRow(r.rec); row.Outcome != OutcomeDeniedNotReadOnly {
			t.Fatalf("row %+v", row)
		}
	}
}

// A set that passes only by the app's acceptance is narrowed too, and the row does
// not call the narrowed credential one with full access.
func TestScopedUnderTheAppsAck(t *testing.T) {
	r := newSSOStep(t, permission.PerTask, false)
	res := wideResult("s3:Put*")
	r.gate.results = []awsprobe.GateResult{res}
	c, ack := wideSSOConn("ro", res)
	r.b.RemoveStep(stepID)
	r.tok = addStep(t, r.b, stepGrant(StepConn{Conn: c, Actions: stepActions, Ack: ack}))
	if w := r.ask(); w.Code != 200 || !narrow(w) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if row := lastRow(r.rec); row.Narrowed != permission.PerTask || row.FullAccess != "" {
		t.Fatalf("row %+v", row)
	}
}

// The record says per_task before the narrowed credential leaves, or the
// credential does not leave.
func TestNarrowedMustBeWritten(t *testing.T) {
	r := newSSOStep(t, permission.NotNarrowed, true)
	r.ap.narrowedErr = errors.New("the audit row could not be written")
	w := r.ask()
	refusedPlainly(t, w)
	if r.isCached() || r.b.StepRefused(stepID) != r.ap.narrowedErr {
		t.Fatalf("cached %v, refused %v", r.isCached(), r.b.StepRefused(stepID))
	}
	if row := lastRow(r.rec); row.Outcome != OutcomeUnresolved || row.Error == "" {
		t.Fatalf("row %+v", row)
	}
	// The record is per_task by then; the next request is judged by it.
	if w := r.ask(); w.Code != 200 || !narrow(w) || r.ap.narrowed != 1 {
		t.Fatalf("next: %d %s, %d calls of Narrowed", w.Code, w.Body, r.ap.narrowed)
	}
}

// A session gets the credential of its sign-in as always.
func TestSessionIsNeverScoped(t *testing.T) {
	b, _, _, _ := ssoDirectSetup(t, &fakeGate{results: []awsprobe.GateResult{readOnly()}})
	sc := &fakeScoper{}
	b.SetScoper(sc)
	if w := call(b, tokA("s-1")); w.Code != 200 || !wide(w) || sc.count() != 0 {
		t.Fatalf("%d %s, %d narrowings", w.Code, w.Body, sc.count())
	}
}

// A narrowed credential that could open another role would lose the narrowing
// there, so nothing that does can be in the policy: it is one Allow of exactly
// the step's actions, and no such action is accepted for a step.
func TestScopePolicyNeverAllowsAnotherRole(t *testing.T) {
	r := newSSOStep(t, permission.PerTask, false)
	if w := r.ask(); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var doc struct {
		Statement []struct {
			Effect string
			Action any
		}
	}
	if err := json.Unmarshal([]byte(r.aws.asks[0].policy), &doc); err != nil {
		t.Fatal(err)
	}
	var allows, denies int
	for _, s := range doc.Statement {
		if s.Effect != "Allow" {
			denies++
			continue
		}
		allows++
		var got []string
		for _, a := range s.Action.([]any) {
			got = append(got, a.(string))
		}
		if !slices.Equal(got, stepActions) {
			t.Errorf("allowed %v, want %v", got, stepActions)
		}
	}
	if allows != 1 || denies != 3 {
		t.Errorf("%d allows and %d denies", allows, denies)
	}
	assume := append(awsprobe.Expand("*:*Assume*"), "sts:AssumeRole", "sts:AssumeRoleWithWebIdentity", "sts:AssumeRoleWithSAML", "sts:AssumeRoot",
		"sts:GetFederationToken", "sts:GetSessionToken", "sts:GetScopedCredentials", "sts:GetDelegatedAccessToken", "sso:GetRoleCredentials", "iam:PassRole")
	for _, a := range assume {
		g := stepGrant(StepConn{Conn: r.sc.Conn, Actions: []string{a}, MayScope: true})
		g.ID, g.Box = "step-ffffffffffffffff", "ab-step-ffffffffffffffff"
		if _, err := r.b.AddStep(g); err == nil {
			t.Errorf("a step may have %s", a)
			r.b.RemoveStep(g.ID)
		}
	}
}

// A list of reads that is too long for AWS's policy limit changes nothing for a
// connection that is not narrowed, and gives nothing on one that must be.
func TestStepWithTooManyReadsToNarrow(t *testing.T) {
	many := manyActions(t, 120)
	if _, err := awsscope.AllowListPolicy("aws", many, nil); err == nil {
		t.Fatal("the list fits")
	}
	for _, n := range []permission.Narrowing{permission.NotNarrowed, permission.PerTask} {
		r := newSSOStep(t, n, true)
		r.ap.power.Targets[0].Actions = many
		r.b.RemoveStep(stepID)
		r.sc.Actions = many
		r.tok = addStep(t, r.b, stepGrant(r.sc))
		w := r.ask()
		if r.aws.count() != 0 {
			t.Fatalf("%s: AWS was asked", n)
		}
		if n == permission.NotNarrowed {
			if w.Code != 200 || !wide(w) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			continue
		}
		r.withheld(t, w)
		var ne *NarrowingError
		if err := r.b.StepRefused(stepID); !errors.As(err, &ne) || ne.Lost || ne.Code != CodeScopeTooLarge || r.fm.callCount() != 0 {
			t.Fatalf("refused = %v, %d mints", err, r.fm.callCount())
		}
	}
}

// What the step got, for its row: not what its connection could give.
func TestStepNotLimitedSaysWhatLeft(t *testing.T) {
	r := newSSOStep(t, permission.PerTask, false)
	r.aws.answer = func(int, Creds) (Creds, error) { return Creds{}, errScopeDenied }
	r.withheld(t, r.ask())
	if r.b.StepNotLimited(stepID) {
		t.Error("nothing left")
	}
	r.aws.answer = nil
	for range 2 { // made, then from the cache
		if w := r.ask(); !narrow(w) || r.b.StepNotLimited(stepID) {
			t.Errorf("limited: %d, not limited %v", w.Code, r.b.StepNotLimited(stepID))
		}
	}
	r.set(permission.NotNarrowed)
	if w := r.ask(); !wide(w) || !r.b.StepNotLimited(stepID) {
		t.Errorf("not limited: %d %s", w.Code, w.Body)
	}
	// The requester was gone before the first answer, so only the cached one leaves.
	r.b.steps.steps[stepID].notLimited = false
	if w := r.ask(); !wide(w) || r.fm.callCount() != 3 || !r.b.StepNotLimited(stepID) {
		t.Errorf("not limited, from the cache: %d, %d mints", w.Code, r.fm.callCount())
	}
	r.set(permission.PerTask)
	if w := r.ask(); !narrow(w) || !r.b.StepNotLimited(stepID) {
		t.Errorf("one that left stays said: %d", w.Code)
	}
	if r.b.StepNotLimited("step-ffffffffffffffff") {
		t.Error("a step that is not there")
	}
	r = newSSOStep(t, permission.NotNarrowed, false)
	r.b.SetGate((&fakeGate{results: []awsprobe.GateResult{wideResult("s3:Put*")}}).fn)
	if w := r.ask(); w.Code == 200 || r.b.StepNotLimited(stepID) {
		t.Errorf("refused by the gate: %d", w.Code)
	}
}

// An old reason goes when the record does not ask for a limit any more and the
// step got its credential.
func TestReasonGoesWithTheLimit(t *testing.T) {
	for _, setting := range []bool{false, true} { // not asked, and asked in vain
		r := newSSOStep(t, permission.PerTask, setting)
		r.aws.answer = func(int, Creds) (Creds, error) { return Creds{}, errScopeDenied }
		r.withheld(t, r.ask())
		if r.b.StepRefused(stepID) == nil {
			t.Fatal("no reason")
		}
		r.set(permission.NotNarrowed)
		if w := r.ask(); !wide(w) {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if err := r.b.StepRefused(stepID); err != nil {
			t.Errorf("setting %v: %v stays", setting, err)
		}
	}
}

// The same answer again is told apart from a moment's trouble, and trouble with
// the clock from the rest.
func TestNarrowingErrorCauses(t *testing.T) {
	at := func(d time.Duration) func(*ssoStepRig) {
		return func(r *ssoStepRig) {
			r.aws.answer = func(_ int, c Creds) (Creds, error) {
				got := narrowCreds(c)
				got.Expiration = r.now.Add(d)
				return got, nil
			}
		}
	}
	code := func(err error) func(*ssoStepRig) {
		return func(r *ssoStepRig) { r.aws.answer = func(int, Creds) (Creds, error) { return Creds{}, err } }
	}
	for name, tc := range map[string]struct {
		prep    func(*ssoStepRig)
		code    string
		lasting bool
	}{
		"not allowed":        {code(errScopeDenied), "AccessDenied", true},
		"packed too large":   {code(&MintError{Code: CodePackedTooLarge}), CodePackedTooLarge, true},
		"a hiccup":           {code(errScopeBroken), "Timeout", false},
		"a short sign-in":    {code(&MintError{Code: CodeSessionTooShort}), CodeSessionTooShort, false},
		"ended by our clock": {at(-time.Minute), CodeScopeClock, false},
		"too long by it":     {at(credTTL + scopeClockSkew + time.Minute), CodeScopeClock, false},
		"not a session":      {func(r *ssoStepRig) { r.aws.answer = func(int, Creds) (Creds, error) { return Creds{}, nil } }, codeScopeAnswer, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSSOStep(t, permission.PerTask, false)
			tc.prep(r)
			r.withheld(t, r.ask())
			var ne *NarrowingError
			if err := r.b.StepRefused(stepID); !errors.As(err, &ne) || ne.Code != tc.code || ne.Lasting() != tc.lasting {
				t.Fatalf("%+v; want %s, lasting %v", ne, tc.code, tc.lasting)
			}
		})
	}
	if !(&NarrowingError{Code: CodeScopeTooLarge}).Lasting() {
		t.Error("a list that does not fit is no lasting cause")
	}
}

// Of two connections the cause that stays is told, wherever its name sorts: the
// next run ends on it too.
func TestTheLastingCauseIsTold(t *testing.T) {
	lasting := &NarrowingError{Connection: "x", Code: "AccessDenied", Lost: true}
	other := &NarrowingError{Connection: "z", Code: "AccessDenied", Lost: true}
	passing := &NarrowingError{Connection: "y", Code: "Timeout"}
	for name, c := range map[string]struct {
		a, b error
		want error
	}{
		"the first one":   {lasting, passing, lasting},
		"the second one":  {passing, lasting, lasting},
		"only a passing":  {passing, nil, passing},
		"neither lasting": {errScopeBroken, passing, passing},
		"both lasting":    {lasting, other, other},
	} {
		b, _ := answers(t)
		sp := b.stepOf(stepID)
		b.noteUnnarrowed(sp, "a", c.a)
		b.noteUnnarrowed(sp, "b", c.b)
		if err := b.StepRefused(stepID); err != c.want {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

// Two requests at once while the record becomes per_task: the first was let start
// without the limit, and AWS then refuses it one, so its credential is the wide
// one. Only the second leaves.
func TestTwoRequestsAcrossTheChange(t *testing.T) {
	r := newSSOStep(t, permission.NotNarrowed, true)
	asked, release := make(chan struct{}), make(chan struct{})
	first := true
	var mu sync.Mutex
	r.b.SetScoper(scopeFn(func(c Creds) (Creds, error) {
		mu.Lock()
		mine := first
		first = false
		mu.Unlock()
		if !mine {
			return narrowCreds(c), nil
		}
		close(asked)
		<-release
		return Creds{}, errScopeDenied
	}))
	old := make(chan *httptest.ResponseRecorder, 1)
	go func() { old <- r.ask() }()
	<-asked
	r.set(permission.PerTask)
	if w := r.ask(); w.Code != 200 || !narrow(w) {
		t.Errorf("the second: %d %s", w.Code, w.Body)
	}
	close(release)
	refusedPlainly(t, <-old)
	r.noneWide(t)
	for _, row := range r.rec.snapshot() {
		if row.Outcome == OutcomeMinted && row.Narrowed != permission.PerTask {
			t.Errorf("row %+v", row)
		}
	}
	if r.b.StepNotLimited(stepID) {
		t.Error("a credential without the limit left")
	}
	if w := r.ask(); w.Code != 200 || !narrow(w) {
		t.Errorf("after both: %d %s", w.Code, w.Body)
	}
}

// A record that says the app's own role signs for the connection does not allow
// the credential of the person's sign-in, limited or not.
func TestPremadeRoleIsNotTheSignIn(t *testing.T) {
	for _, setting := range []bool{false, true} {
		r := newSSOStep(t, permission.PremadeRole, setting)
		w := r.ask()
		refusedPlainly(t, w)
		if r.fm.callCount() != 0 || r.aws.count() != 0 || r.isCached() || !errors.Is(r.b.StepRefused(stepID), permission.ErrOtherPower) {
			t.Errorf("setting %v: %d mints, %d narrowings, refused %v", setting, r.fm.callCount(), r.aws.count(), r.b.StepRefused(stepID))
		}
	}
}

type scopeFn func(Creds) (Creds, error)

func (f scopeFn) Scope(_ context.Context, c Creds, _, _, _ string) (Creds, error) { return f(c) }

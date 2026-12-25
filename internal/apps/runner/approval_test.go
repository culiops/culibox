package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
)

// approve90 approves the instance for 90 days from the rig's clock, which it sets
// to the real time: the broker has the real one.
func (r *runRig) approve90() permission.Request {
	r.t.Helper()
	now := time.Now().Truncate(time.Second)
	r.at(now)
	in, id := r.instance(), newRunID()
	last := r.record()
	if err := r.st.ReplaceRequest(testInst, last.ID, permission.Void, permission.Request{ID: id, InstanceID: testInst, Project: in.Project,
		App: in.App, Mode: permission.Reusable, State: permission.Trial, NeedsHash: in.NeedsHash, Term: permission.Term90Days,
		Power: r.power(), CreatedAt: now}); err != nil {
		r.t.Fatal(err)
	}
	if ok, err := r.st.ApproveTrial(testInst, in.Version, in.NeedsHash, "trial-run", "web", "CuliBox", now); !ok || err != nil {
		r.t.Fatalf("ApproveTrial = %v %v", ok, err)
	}
	return r.record()
}

// record is the instance's newest approval record.
func (r *runRig) record() permission.Request {
	r.t.Helper()
	q, err := r.st.LatestRequest(testInst)
	if err != nil {
		r.t.Fatal(err)
	}
	return q
}

// signsAs points the connection at another role of the same account, which the
// needs hash does not see.
func (r *runRig) signsAs(role string) {
	r.setProject(func(p *needs.Project) { p.AWSConnections[0].Identity = role })
}

const otherTestRole = "arn:aws:iam::123456789012:role/other"

// goodMinter is the broker's minter when AWS answers.
type goodMinter struct{}

func (goodMinter) Mint(context.Context, broker.MintInput) (broker.Creds, error) {
	return broker.Creds{AccessKeyID: "id", SecretAccessKey: "secret", SessionToken: "token", Expiration: time.Now().Add(time.Hour)}, nil
}

// rigApprovals are the service's with the rig's clock, until the rig says that
// asking them fails.
type rigApprovals struct {
	broker.Approvals
	r *runRig
}

func (a rigApprovals) Check(ap broker.StepApproval, t permission.Target, _ time.Time) error {
	a.r.mu.Lock()
	err := a.r.askErr
	a.r.mu.Unlock()
	if err != nil {
		return err
	}
	return a.Approvals.Check(ap, t, a.r.clock())
}

// realBroker gives the rig a real broker that asks the rig's service, and
// returns what a step's box gets when it asks for a credential.
func (r *runRig) realBroker() (ask func(s stepbox.Step) *httptest.ResponseRecorder) {
	return r.realBrokerOn(config.AWSBinding{SourceProfile: "host-main", RoleARN: testRole, Region: "us-east-1"}, false, func(*broker.Broker) {})
}

// realBrokerOn is realBroker with the connection as given, the setting
// apps_scoped_sso, and what else edit gives the broker.
func (r *runRig) realBrokerOn(main config.AWSBinding, mayScope bool, edit func(*broker.Broker)) (ask func(s stepbox.Step) *httptest.ResponseRecorder) {
	r.t.Helper()
	root, err := os.MkdirTemp("/tmp", "ap")
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { os.RemoveAll(root) })
	b := broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, goodMinter{}, nopRec{})
	b.SetBoxSource(anyBox{})
	b.SetApprovals(rigApprovals{r.svc.Approvals(), r})
	edit(b)
	cfg := r.runner.cfg
	cfg.Broker = NewServiceBroker(broker.Hooks{B: b, StateRoot: root, EP: broker.Endpoint{BoxURL: "http://172.29.72.1:9999"}},
		func(string) ([]config.AWSConnection, error) {
			return []config.AWSConnection{{Name: "main", AWSBinding: main}}, nil
		}, mayScope)
	cfg.Broker.(*serviceBroker).signIn = func(context.Context, config.AWSConnection, time.Time) broker.SignIn {
		return broker.SignIn{State: broker.SignInNotSSO}
	}
	r.runner = New(cfg)
	return func(s stepbox.Step) *httptest.ResponseRecorder {
		tok, _ := envValue(s.Broker.Env, broker.TokenEnv)
		req := httptest.NewRequest(http.MethodPost, "/v1/credentials", strings.NewReader(`{"name":"main"}`))
		req.RemoteAddr = "100.64.0.9:4000"
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		b.Handler().ServeHTTP(w, req)
		return w
	}
}

// An approval that ends, or is stopped, while a run goes: no new credential, and
// the run ends with that in words, not as a crash. Nothing is tried again.
func TestRunEndsInWordsWhenApprovalEnds(t *testing.T) {
	stop := func(r *runRig) {
		if err := r.svc.Disable("demo", "fixture", "web"); err != nil {
			r.t.Fatal(err)
		}
	}
	end := func(r *runRig) { r.at(r.record().EndsAt) }
	for name, tc := range map[string]struct {
		change func(r *runRig)
		words  func(q permission.Request) string
	}{
		"ended":   {end, func(q permission.Request) string { return apps.EndedWords(q.EndsAt) }},
		"stopped": {stop, func(permission.Request) string { return apps.ReasonStopped }},
	} {
		t.Run(name+" between two steps", func(t *testing.T) {
			r := newRunRig(t)
			q := r.approve90()
			collect := r.play["collect"]
			r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				defer tc.change(r)
				return collect(f, s)
			}
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassNeedUnmet)
			think := r.steps(row.ID)["think"]
			if len(think) != 1 || think[0].Reason != tc.words(q) || row.Reason != "step think: "+tc.words(q) {
				t.Fatalf("think %+v, run %q; want one row with %q", think, row.Reason, tc.words(q))
			}
			if !slices.Equal(r.calls, []string{"collect"}) {
				t.Fatalf("boxes %v; want none after the approval was over", r.calls)
			}
		})
		t.Run(name+" before an agent's second try", func(t *testing.T) {
			r := newRunRig(t)
			q := r.approve90()
			r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				tc.change(r)
				return stepbox.Result{Stdout: []byte(stream(sessionOf(s), `{"not":"the schema"}`, 0.25))}, nil
			}
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassNeedUnmet)
			think := r.steps(row.ID)["think"]
			if len(think) != 2 || think[0].Class != string(ClassSchemaInvalid) || think[1].Reason != tc.words(q) || r.callsOf("think") != 1 {
				t.Fatalf("think ran %d times, rows %+v", r.callsOf("think"), think)
			}
		})
		// The checker refused the first answer. With no second one it is not left
		// as the answer of the step, which the page serves and an export takes.
		t.Run(name+" before the second try a checker asked for", func(t *testing.T) {
			r := newRunRig(t)
			q := r.approve90()
			retry := r.verdicts(`{"check":"retry","message":"again"}`)
			r.play["check"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				defer tc.change(r)
				return retry(f, s)
			}
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassNeedUnmet)
			if think := r.steps(row.ID)["think"]; len(think) != 2 || think[1].Reason != tc.words(q) || r.callsOf("think") != 1 {
				t.Fatalf("think ran %d times, rows %+v", r.callsOf("think"), think)
			}
			if b, ok := r.kept(row.ID, "think", "output.json"); ok {
				t.Fatalf("the refused answer is still the step's: %s", b)
			}
			if _, ok := r.kept(row.ID, "think", "a1/output.json"); !ok {
				t.Fatal("the refused answer is not in the folder of its attempt")
			}
		})
	}

	note := func(r *runRig) { // as Tick does it
		end(r)
		if ok, err := r.st.MoveRequest(r.record().ID, permission.Approved, permission.Ended, r.clock()); !ok || err != nil {
			r.t.Fatalf("MoveRequest = %v %v", ok, err)
		}
	}
	for name, tc := range map[string]struct {
		change func(r *runRig)
		res    stepbox.Result
		class  Class
		words  func(q permission.Request) string
	}{
		"ended": {note, stepbox.Result{ExitCode: 1}, ClassNeedUnmet, func(q permission.Request) string { return apps.EndedWords(q.EndsAt) }},
		"ended, and the tool waits": {note, stepbox.Result{ExitCode: -1, Fail: stepbox.FailTimeout}, ClassNeedUnmet,
			func(q permission.Request) string { return apps.EndedWords(q.EndsAt) }},
		"stopped": {stop, stepbox.Result{ExitCode: 1}, ClassNeedUnmet, func(permission.Request) string { return apps.ReasonStopped }},
		"the store is gone": {func(r *runRig) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.askErr = errors.New("disk I/O error")
		}, stepbox.Result{ExitCode: 1}, ClassNeedUnmet, func(permission.Request) string { return apps.ReasonUnread }},
		// CuliBox stopping is not a refused answer.
		"stopped, and CuliBox stops the step": {stop, stepbox.Result{ExitCode: -1, Fail: stepbox.FailCrash, Reason: "CuliBox stopped the step", Stopped: true},
			ClassCrash, func(permission.Request) string { return "CuliBox stopped the step" }},
		"nothing changed": {func(*runRig) {}, stepbox.Result{ExitCode: 1}, ClassCrash, nil},
	} {
		t.Run("in the middle of a step: "+name, func(t *testing.T) {
			r := newRunRig(t)
			q := r.approve90()
			ask := r.realBroker()
			var before, after *httptest.ResponseRecorder
			r.play["collect"] = func(_ *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				before = ask(s)
				tc.change(r)
				after = ask(s)
				return tc.res, nil
			}
			row := r.runNow()
			wantRun(t, row, store.StateFailed, tc.class)
			if before.Code != http.StatusOK {
				t.Fatalf("the first credential: %d %s", before.Code, before.Body)
			}
			collect := r.steps(row.ID)["collect"]
			if len(collect) != 1 || r.callsOf("collect") != 1 {
				t.Fatalf("collect ran %d times, rows %+v; want once", r.callsOf("collect"), collect)
			}
			if tc.words == nil {
				return
			}
			if collect[0].Reason != tc.words(q) {
				t.Fatalf("reason %q; want %q", collect[0].Reason, tc.words(q))
			}
			if after.Code != http.StatusForbidden || strings.Contains(after.Body.String(), "approval") || strings.Contains(after.Body.String(), "secret") {
				t.Fatalf("the box was told %d %s", after.Code, after.Body)
			}
		})
	}
	// The step got over it: it did its job, so it is not a failure. The next one
	// does not start.
	t.Run("in the middle of a step that finishes", func(t *testing.T) {
		r := newRunRig(t)
		r.approve90()
		ask, collect := r.realBroker(), r.play["collect"]
		r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			stop(r)
			ask(s)
			return collect(f, s)
		}
		row := r.runNow()
		wantStep(t, r.steps(row.ID)["collect"], store.StateSucceeded, ClassOK, "")
		wantStep(t, r.steps(row.ID)["think"], store.StateFailed, ClassNeedUnmet, apps.ReasonStopped)
	})
}

// The approval can end between the look at it and the grant: the grant says it in
// words, and any other refusal of it stays a crash.
func TestGrantRefusedByTheApproval(t *testing.T) {
	r := newRig(t)
	ran := false
	r.box.run = func(*stepbox.Folder, stepbox.Step) (stepbox.Result, error) { ran = true; return stepbox.Result{}, nil }
	root, err := os.MkdirTemp("/tmp", "ap")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	b := broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, nil, nil)
	r.exec.broker = NewServiceBroker(broker.Hooks{B: b, StateRoot: root, EP: broker.Endpoint{BoxURL: "http://172.29.72.1:9999"}},
		func(string) ([]config.AWSConnection, error) {
			return []config.AWSConnection{{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p", RoleARN: testRole, Region: "us-east-1"}}}, nil
		}, false)
	b.SetApprovals(allowAll{})
	past := time.Now().Add(-time.Hour)
	cs := r.cs("collect")
	cs.Hosts, cs.AWS = slices.Clone(demoHosts), slices.Clone(demoAWS)
	cs.Approval = broker.StepApproval{RequestID: "q", NeedsHash: "h", Ends: past}
	res := r.runCS(cs)
	var ae *ApprovalError
	if res.Outcome.Class != ClassNeedUnmet || res.Outcome.Reason != apps.EndedWords(past) || !errors.As(res.Outcome.Err, &ae) ||
		ae.Reason != res.Outcome.Reason || !errors.Is(ae, permission.ErrEnded) {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	if ran || len(res.Paid) != 0 || r.eg.liveCount() != 0 {
		t.Fatalf("ran %v, paid %v, egress principals %d", ran, res.Paid, r.eg.liveCount())
	}
}

// allowAll is an approval that allows everything.
type allowAll struct{}

func (allowAll) Narrowing(string, string) (permission.Narrowing, error) {
	return permission.PerTask, nil
}
func (allowAll) Check(broker.StepApproval, permission.Target, time.Time) error { return nil }
func (allowAll) Narrowed(string, string) error                                 { return nil }
func (allowAll) AppRole(string, string) (*broker.UnattendedRole, error)        { return nil, nil }

// The connection signs in as another role of the same account. The needs hash is
// the same, so the run is claimed; no box starts, and the app waits for a confirm.
func TestStepPausesWhenSigningChanged(t *testing.T) {
	check := func(t *testing.T, r *runRig, row store.Run, step string, boxes []string) {
		t.Helper()
		wantRun(t, row, store.StateFailed, ClassNeedUnmet)
		wantStep(t, r.steps(row.ID)[step], store.StateFailed, ClassNeedUnmet, apps.ReasonSigningChanged)
		if !slices.Equal(r.calls, boxes) {
			t.Fatalf("boxes %v, want %v", r.calls, boxes)
		}
		if in := r.instance(); in.Paused != apps.PausedNeedReconfirm || in.PauseReason != apps.ReasonSigningChanged || in.ApprovedHash != "" {
			t.Fatalf("paused %q (%q), approval %q", in.Paused, in.PauseReason, in.ApprovedHash)
		}
		if q := r.record(); q.State != permission.Void {
			t.Fatalf("record %q, want void", q.State)
		}
	}
	t.Run("before the run", func(t *testing.T) {
		r := newRunRig(t)
		r.signsAs(otherTestRole)
		check(t, r, r.runNow(), "collect", nil)
		if len(r.br.grantList()) != 0 {
			t.Fatalf("grants %+v", r.br.grantList())
		}
	})
	t.Run("before a trial", func(t *testing.T) {
		r := newTrialRig(t)
		r.signsAs(otherTestRole)
		check(t, r, r.runTrial(), "collect", nil)
	})
	t.Run("between two steps", func(t *testing.T) {
		r := newRunRig(t)
		collect := r.play["collect"]
		r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			defer r.signsAs(otherTestRole)
			return collect(f, s)
		}
		check(t, r, r.runNow(), "think", []string{"collect"})
	})
	// A migration has no cloud, but it writes: it does not run either, and the
	// pause is the one above, not a failed migration.
	t.Run("before the migration", func(t *testing.T) {
		r := newRunRig(t)
		if err := r.st.SetStateVersion(testInst, "0.9.0"); err != nil {
			t.Fatal(err)
		}
		r.signsAs(otherTestRole)
		row := r.runNow()
		check(t, r, row, "migrate", nil)
		if row.Reason != "step migrate: "+apps.ReasonSigningChanged {
			t.Fatalf("run reason %q", row.Reason)
		}
	})
}

// swapStore replaces the approval right after the claim.
type swapStore struct {
	RunStore
	swap func()
}

func (s swapStore) ClaimRun(r store.Run) (string, error) {
	id, err := s.RunStore.ClaimRun(r)
	if err == nil {
		s.swap()
	}
	return id, err
}

// A run lives and ends with the record it was claimed under. A new one, even for
// the same needs, is for the next run.
func TestRunKeepsTheRequestItWasClaimedUnder(t *testing.T) {
	r := newRunRig(t)
	old := r.record()
	cfg := r.runner.cfg
	cfg.Store = swapStore{r.st, r.approve}
	r.runner = New(cfg)
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassNeedUnmet)
	if len(r.calls) != 0 || len(r.br.grantList()) != 0 {
		t.Fatalf("boxes %v, grants %+v; want none", r.calls, r.br.grantList())
	}
	if q := r.record(); q.ID == old.ID || q.State != permission.Approved {
		t.Fatalf("the new record %+v; want it left alone", q)
	}
	if in := r.instance(); in.Paused != "" {
		t.Fatalf("paused %q", in.Paused)
	}
	// The next run is under the new one.
	cfg.Store = r.st
	r.runner = New(cfg)
	wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
	if g := r.br.grantList(); len(g) != 1 || g[0].Approval.RequestID != r.record().ID {
		t.Fatalf("grants %+v", g)
	}
}

// Every grant names what the run was claimed under.
func TestGrantCarriesTheApproval(t *testing.T) {
	r := newRunRig(t)
	q := r.approve90()
	wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
	want := broker.StepApproval{RequestID: q.ID, NeedsHash: r.instance().NeedsHash, Ends: q.EndsAt}
	if g := r.br.grantList(); len(g) != 1 || g[0].Approval.RequestID != want.RequestID || g[0].Approval.NeedsHash != want.NeedsHash ||
		g[0].Approval.Trial || !g[0].Approval.Ends.Equal(want.Ends) || want.Ends.IsZero() {
		t.Fatalf("grants %+v; want %+v", g, want)
	}
	r = newTrialRig(t)
	wantRun(t, r.runTrial(), store.StateSucceeded, ClassOK)
	if g := r.br.grantList(); len(g) != 1 || !g[0].Approval.Trial || g[0].Approval.RequestID != r.record().ID {
		t.Fatalf("a trial's grants %+v", g)
	}
}

// The box layer (on macOS the box VM) is not readied for a run whose approval
// does not let it start, and the refusal keeps its reason for the scheduler.
func TestEndedNeverStartsTheBoxLayer(t *testing.T) {
	for name, tc := range map[string]struct {
		trigger string
		change  func(r *runRig, q permission.Request)
		want    error
	}{
		"ended by its date": {"schedule", func(r *runRig, q permission.Request) { r.at(q.EndsAt) }, permission.ErrEnded},
		"ended": {"schedule", func(r *runRig, q permission.Request) {
			r.st.MoveRequest(q.ID, permission.Approved, permission.Ended, r.clock())
		}, permission.ErrEnded},
		"a trial after the end": {store.TriggerTrial, func(r *runRig, q permission.Request) { r.at(q.EndsAt) }, permission.ErrEnded},
		"the clock went back":   {"now", func(r *runRig, _ permission.Request) { r.at(r.clock().Add(-time.Hour)) }, permission.ErrNotYet},
		"in trial":              {"now", func(r *runRig, _ permission.Request) { putInTrial(r.t, r.st, testInst, r.power()) }, permission.ErrTrialOnly},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			q := r.approve90()
			r.runner.cfg.Ready = func(context.Context, store.Instance, string) error {
				t.Error("the box layer was readied")
				return nil
			}
			tc.change(r, q)
			row, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: tc.trigger})
			if !errors.Is(err, tc.want) || row.ID != "" {
				t.Fatalf("Run = %+v, %v; want %v", row, err, tc.want)
			}
			if rows, _ := r.st.ListRuns(testInst, 0); len(rows) != 0 || len(r.calls) != 0 {
				t.Fatalf("rows %+v, boxes %v", rows, r.calls)
			}
		})
	}
}

// Asking about the approval reads the project, which can hang on a dead disk, and
// is code that can fail: no step starts without its answer, and the run ends.
func TestNoStepWithoutAnAnswerAboutTheApproval(t *testing.T) {
	for name, tc := range map[string]struct {
		ask    func(stop func(), release chan struct{})
		class  Class
		reason string
	}{
		"it hangs":                    {func(_ func(), release chan struct{}) { <-release }, ClassNeedUnmet, apps.ReasonUnread},
		"it panics":                   {func(func(), chan struct{}) { panic("a bug") }, ClassNeedUnmet, apps.ReasonUnread},
		"it ends its own":             {func(func(), chan struct{}) { runtime.Goexit() }, ClassNeedUnmet, apps.ReasonUnread},
		"CuliBox stops while it asks": {func(stop func(), release chan struct{}) { stop(); <-release }, ClassCrash, "CuliBox stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			release := make(chan struct{})
			defer close(release)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cfg := r.runner.cfg
			cfg.BeforeStep = func(broker.StepApproval) error { tc.ask(cancel, release); return nil }
			r.runner = New(cfg)
			r.runner.askTimeout = 50 * time.Millisecond
			if tc.class == ClassCrash {
				r.runner.askTimeout = time.Hour
			}
			row, err := r.runner.Run(ctx, Request{InstanceID: testInst, Trigger: "now"})
			if err != nil {
				t.Fatal(err)
			}
			wantRun(t, row, store.StateFailed, tc.class)
			wantStep(t, r.steps(row.ID)["collect"], store.StateFailed, tc.class, tc.reason)
			if len(r.calls) != 0 {
				t.Fatalf("boxes %v", r.calls)
			}
		})
	}
}

// A runner that has nothing to ask about the approval runs no step.
func TestRunnerWithNothingToAskRunsNoStep(t *testing.T) {
	r := newRunRig(t)
	cfg := r.runner.cfg
	cfg.BeforeStep = nil
	r.runner = New(cfg)
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassNeedUnmet)
	wantStep(t, r.steps(row.ID)["collect"], store.StateFailed, ClassNeedUnmet, apps.ReasonUnread)
	if len(r.calls) != 0 {
		t.Fatalf("boxes %v", r.calls)
	}
}

// scoperFunc is AWS narrowing an SSO credential.
type scoperFunc func(c broker.Creds) (broker.Creds, error)

func (f scoperFunc) Scope(_ context.Context, c broker.Creds, _, _, _ string) (broker.Creds, error) {
	return f(c)
}

// An app on an SSO connection, over runs: AWS limits it, then does not allow that
// any more, and then the person accepts it. The run in between ends in words, with
// nothing in place of the limited credential.
func TestRunsWhileAWSLimitsAndStops(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte("[profile sso-ro]\nsso_account_id = 123456789012\nsso_role_name = ReadOnly\n"+
		"sso_start_url = https://example.awsapps.com/start\nsso_region = us-east-1\nregion = us-east-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "none"))

	r := newRunRig(t)
	r.setProject(func(p *needs.Project) { p.AWSConnections[0].Kind = needs.KindSSODirect })
	r.confirm()
	q := r.approve90()
	if q.Power.Targets[0].NarrowedBy != permission.NotNarrowed {
		t.Fatalf("record %+v", q)
	}
	var lost bool
	const role = "AWSReservedSSO_ReadOnly_0123456789abcdef"
	ask := r.realBrokerOn(config.AWSBinding{SourceProfile: "sso-ro", Region: "us-east-1", Mode: config.AWSModeSSODirect}, true, func(b *broker.Broker) {
		b.SetGate(func(context.Context, broker.Creds, string, string, string) awsprobe.GateResult {
			return awsprobe.GateResult{State: awsprobe.GateReadOnly, RoleARN: "arn:aws:iam::123456789012:role/aws-reserved/sso.amazonaws.com/" + role}
		})
		b.SetScoper(scoperFunc(func(c broker.Creds) (broker.Creds, error) {
			if lost {
				return broker.Creds{}, fmt.Errorf("denied: %w", broker.ErrScopeNotAllowed)
			}
			return broker.Creds{AccessKeyID: "limited", SecretAccessKey: "l", SessionToken: "lt", Expiration: time.Now().Add(15 * time.Minute),
				Principal: "arn:aws:sts::123456789012:assumed-role/" + role + "/someone"}, nil
		}))
	})
	collect, got, fails := r.play["collect"], "", false
	asks := func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		w := ask(s)
		got = w.Body.String()
		if w.Code != http.StatusOK || fails {
			return stepbox.Result{ExitCode: 1}, nil
		}
		return collect(f, s)
	}
	r.play["collect"] = asks
	// A limited credential, or none, is not one without the limit.
	run := func(key string) []store.Step {
		t.Helper()
		got = ""
		row := r.runNow()
		if has := strings.Contains(got, key); !has || strings.Contains(got, `"id"`) != (key == `"id"`) {
			t.Fatalf("the box got %s, want %s", got, key)
		}
		steps := r.steps(row.ID)["collect"]
		if steps[0].NotNarrowed != (key == `"id"`) {
			t.Fatalf("it got %s, and the row says not narrowed %v", key, steps[0].NotNarrowed)
		}
		return steps
	}
	offered := func() (apps.LostLimit, bool) {
		t.Helper()
		l, ok, err := r.svc.LostLimit(r.instance(), r.svc.Live(r.instance()))
		if err != nil {
			t.Fatal(err)
		}
		return l, ok && l.Offered
	}

	wantStep(t, run(`"limited"`), store.StateSucceeded, ClassOK, "")
	if now := r.record(); now.ID != q.ID || now.Power.Targets[0].NarrowedBy != permission.PerTask {
		t.Fatalf("record %+v; want the same one, limited", now)
	}
	// AWS refuses a read the app has: not all of its services take a limited
	// credential. The approval is not what is missing.
	fails = true
	wantStep(t, run(`"limited"`), store.StateFailed, ClassCrash, "the step exited with code 1")
	fails = false
	// The step says itself that the limit is lost. It is not believed.
	var words *apps.Refusal
	errors.As(apps.Refused(&broker.NarrowingError{Connection: "main", Code: "AccessDenied", Lost: true}, time.Time{}), &words)
	r.play["collect"] = func(_ *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		got = ask(s).Body.String()
		return stepbox.Result{ExitCode: 1, Fail: stepbox.FailCrash, Reason: "the step exited with code 1: " + words.Words}, nil
	}
	if st := run(`"limited"`)[0]; !strings.Contains(st.Reason, words.Words) || st.NoLimit != (store.NoLimit{}) {
		t.Fatalf("step %+v", st)
	}
	if l, ok := offered(); ok {
		t.Fatalf("offered on the word of the step: %+v", l)
	}
	r.play["collect"] = asks

	lost = true
	st := run(`no live AWS access`)[0]
	if want := (store.NoLimit{Connection: "main", Code: "MintFailed", Lost: true}); st.Class != string(ClassNeedUnmet) || st.Reason != words.Words || st.NoLimit != want {
		t.Fatalf("step %+v", st)
	}
	l, ok := offered()
	if !ok || l.Connection != "main" || l.Words != words.Words {
		t.Fatalf("offered %+v, %v", l, ok)
	}
	if err := r.svc.AcceptNotNarrowed("demo", "fixture", l.RequestID, apps.Shown{NeedsHash: r.instance().NeedsHash, PowerDigest: l.Power.Digest()}, "web"); err != nil {
		t.Fatal(err)
	}
	wantStep(t, run(`"id"`), store.StateSucceeded, ClassOK, "")
}

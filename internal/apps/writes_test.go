package apps

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
)

// ---- two unlike runners ----

// tool is what both runners share: a cloud that is changed only with a grant,
// and what the runner was shown.
type tool struct {
	print  permission.Printer
	mu     sync.Mutex
	seen   []permission.Request
	grants []permission.WriteGrant
	cloud  string
	// Steps of a test: edit changes the prints of an Apply, before runs in it
	// before the slip is redeemed, fail is what it ends with after it.
	edit   func(*permission.Fingerprints)
	before func(permission.Slip)
	fail   error
	// open is what a call that makes a credential would ask; opened is the id
	// it gave during the change.
	open     func(permission.WriteGrant) (string, permission.Power, bool)
	opened   string
	proposal func(*permission.Proposal)
	broken   error // what Propose ends with
}

func (c *tool) prints(id, plan, summary string) (f permission.Fingerprints, err error) {
	for _, p := range []struct {
		to      *string
		kind    string
		content []byte
	}{{&f.Plan, permission.PrintPlan, []byte(plan)}, {&f.Summary, permission.PrintSummary, []byte(summary)},
		{&f.Policy, permission.PrintPolicy, permission.PolicyContent(writePower())}} {
		if *p.to, err = c.print(id, p.kind, p.content); err != nil {
			return f, err
		}
	}
	return f, nil
}

func (c *tool) see(r permission.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, r)
}

func writePower() permission.Power {
	return permission.Power{Format: "example.write/1", Body: json.RawMessage(`{"allow":["db:Resize"]}`), Targets: []permission.Target{{
		Provider: "example", Connection: "prod", Account: "123456789012", Identity: "writer", NarrowedBy: permission.PerTask, Actions: []string{"db:Resize"}}}}
}

func (c *tool) propose(r permission.Request, plan, summary string) (permission.Proposal, error) {
	c.see(r)
	if c.broken != nil {
		return permission.Proposal{}, c.broken
	}
	f, err := c.prints(r.ID, plan, summary)
	if err != nil {
		return permission.Proposal{}, err
	}
	b := *r.Bound
	b.Prints = f
	p := permission.Proposal{Power: writePower(), Bound: b, Summary: summary}
	if c.proposal != nil {
		c.proposal(&p)
	}
	return p, nil
}

func (c *tool) apply(ctx context.Context, r permission.Request, s permission.Slip, plan, summary string) error {
	c.see(r)
	f, err := c.prints(r.ID, plan, summary)
	if err != nil {
		return err
	}
	if c.edit != nil {
		c.edit(&f)
	}
	if c.before != nil {
		c.before(s)
	}
	g, err := s.Redeem(ctx, f)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.grants = append(c.grants, g)
	if c.open != nil {
		if id, p, ok := c.open(g); ok && p.Digest() == writePower().Digest() {
			c.opened = id
		}
	}
	if c.fail != nil {
		return c.fail
	}
	c.cloud = plan
	return nil
}

func (c *tool) Stop(context.Context, string) error { return nil }

// replanner works its plan out again before the change, from the code and the
// cloud as they are then.
type replanner struct{ tool }

func (*replanner) Name() string { return "replanner" }
func (r *replanner) plan(q permission.Request) string {
	return "from " + r.cloud + " to " + q.Bound.Repo + "@" + q.Bound.Commit
}
func (r *replanner) Propose(_ context.Context, q permission.Request) (permission.Proposal, error) {
	return r.propose(q, r.plan(q), "it changes")
}
func (r *replanner) Apply(ctx context.Context, q permission.Request, s permission.Slip) error {
	return r.apply(ctx, q, s, r.plan(q), "it changes")
}

// changeSets has its plan stored in the cloud, where nobody can change it, and
// carries that one out. It knows no repository.
type changeSets struct {
	tool
	stored map[string][2]string
}

func (*changeSets) Name() string { return "change sets" }
func (c *changeSets) Propose(_ context.Context, q permission.Request) (permission.Proposal, error) {
	c.stored[q.ID] = [2]string{"set for " + q.Bound.Stack + " " + q.Bound.Commit, "one resource"}
	return c.propose(q, c.stored[q.ID][0], c.stored[q.ID][1])
}
func (c *changeSets) Apply(ctx context.Context, q permission.Request, s permission.Slip) error {
	set, ok := c.stored[q.ID]
	if !ok {
		return errors.New("no change set")
	}
	return c.apply(ctx, q, s, set[0], set[1])
}

// ---- places ----

type place struct {
	name string
	err  error
}

func (p place) Name() string { return p.name }
func (p place) Check(_ permission.Decision, r permission.Request) error {
	if r.Bound != nil { // what a place does with its copy is its own matter
		r.Bound.Commit, r.Bound.Prints = "", permission.Fingerprints{}
	}
	return p.err
}

// ---- the rig ----

const writeInstance = "00000000000000a1"

type writeRig struct {
	*rig
	run *replanner
	now time.Time
}

func newWriteRig(t *testing.T) *writeRig {
	t.Helper()
	w := &writeRig{rig: newRig(t, fixtureCatalog(t, nil)), run: &replanner{}, now: testNow}
	w.st.SetClock(func() time.Time { return w.now })
	if err := w.st.InsertInstance(store.Instance{ID: writeInstance, Project: "proj", App: "fixture", Version: "1.0.0", Enabled: true,
		ConfirmedNeeds: "{}", NeedsHash: "h1", ScheduleHHMM: "06:30"}); err != nil {
		t.Fatal(err)
	}
	w.run.print = w.svc.Printer()
	w.svc.RegisterRunner("fixture", w.run)
	w.svc.RegisterPlace(place{name: permission.PlaceCuliBox})
	return w
}

var change = permission.Binding{Repo: "example/infra", Change: "7", Commit: "c1", Stack: "net"}

func (w *writeRig) ask(t *testing.T) permission.Request {
	t.Helper()
	r, err := w.svc.AskWrite(t.Context(), writeInstance, "resize", "it is too small", change)
	if err != nil {
		t.Fatalf("AskWrite: %v", err)
	}
	return r
}

func (w *writeRig) yes(r permission.Request) permission.Decision {
	return permission.Decision{RequestID: r.ID, Approve: true, By: "web", At: w.now, Prints: r.Bound.Prints, Commit: r.Bound.Commit}
}

func (w *writeRig) approved(t *testing.T) permission.Request {
	t.Helper()
	r := w.ask(t)
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, w.yes(r)); err != nil {
		t.Fatalf("DecideWrite: %v", err)
	}
	return r
}

func (w *writeRig) wantState(t *testing.T, id string, want permission.State) permission.Request {
	t.Helper()
	r, err := w.st.GetRequest(id)
	if err != nil || r.State != want {
		t.Fatalf("request %s is %q, %v; want %q", id, r.State, err, want)
	}
	return r
}

func (w *writeRig) wantAudit(t *testing.T, want ...string) {
	t.Helper()
	if got := w.au.actions(); !slices.Equal(got, want) {
		t.Fatalf("audit rows = %v, want %v", got, want)
	}
}

func (w *writeRig) wantNothingGiven(t *testing.T) {
	t.Helper()
	if len(w.run.grants) != 0 || w.run.cloud != "" || slices.Contains(w.au.actions(), ActionWriteUsed) {
		t.Fatalf("%d grants, cloud %q, audit %v", len(w.run.grants), w.run.cloud, w.au.actions())
	}
}

// ---- tests ----

func TestNoRunnerNoWrite(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	if err := r.st.InsertInstance(store.Instance{ID: writeInstance, Project: "proj", App: "fixture", Version: "1.0.0", Enabled: true, NeedsHash: "h1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.AskWrite(t.Context(), writeInstance, "resize", "", change); !errors.Is(err, ErrNoRunner) {
		t.Fatalf("AskWrite: %v", err)
	}
	if err := r.svc.RunWrite(t.Context(), "nope"); !errors.Is(err, ErrNoWrite) {
		t.Fatalf("RunWrite: %v", err)
	}
	if list, err := r.st.ListRequests(writeInstance, 0); err != nil || len(list) != 0 || len(r.au.events) != 0 {
		t.Fatalf("records %v, %v, audit %v", list, err, r.au.actions())
	}
}

func TestAWriteFromAskToUsed(t *testing.T) {
	for name, b := range map[string]permission.Binding{"replanner": change, "change sets": {Commit: "v12", Stack: "net"}} {
		t.Run(name, func(t *testing.T) {
			w := newRig(t, fixtureCatalog(t, nil))
			w.st.SetClock(func() time.Time { return testNow })
			if err := w.st.InsertInstance(store.Instance{ID: writeInstance, Project: "proj", App: "fixture", Version: "1.0.0", Enabled: true, NeedsHash: "h1"}); err != nil {
				t.Fatal(err)
			}
			plans, sets := &replanner{}, &changeSets{stored: map[string][2]string{}}
			var run permission.Runner = plans
			c := &plans.tool
			if name == "change sets" {
				run, c = sets, &sets.tool
			}
			c.print, c.open = w.svc.Printer(), w.svc.writes.mint.Open
			w.svc.RegisterRunner("fixture", run)
			w.svc.RegisterPlace(place{name: permission.PlaceCuliBox})

			asked := b
			asked.Prints.Plan = strings.Repeat("0", 64) // what a caller says is planned does not count
			r, err := w.svc.AskWrite(t.Context(), writeInstance, "resize", "it is too small", asked)
			if err != nil {
				t.Fatal(err)
			}
			if r.State != permission.Waiting || r.Mode != permission.SingleUse || r.Term != "" || r.Project != "proj" || r.App != "fixture" ||
				r.Task != "resize" || r.Reason != "it is too small" || !r.Bound.Prints.Valid() || r.Bound.Prints.Plan == asked.Prints.Plan ||
				r.Bound.SameChange(b) != nil || r.Power.Digest() != writePower().Digest() {
				t.Fatalf("asked: %+v", r)
			}
			if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrNotApproved) {
				t.Fatalf("RunWrite before the decision: %v", err)
			}
			if err := w.svc.DecideWrite(permission.PlaceCuliBox, permission.Decision{RequestID: r.ID, Approve: true, By: "web", At: testNow,
				Prints: r.Bound.Prints, Commit: b.Commit}); err != nil {
				t.Fatal(err)
			}
			if got, _ := w.st.GetRequest(r.ID); got.State != permission.Approved || got.ApprovedBy != "web" || got.ApprovedWhere != permission.PlaceCuliBox ||
				!got.EndsAt.Equal(testNow.Add(24*time.Hour)) {
				t.Fatalf("approved: %+v", got)
			}
			if err := w.svc.RunWrite(t.Context(), r.ID); err != nil {
				t.Fatalf("RunWrite: %v", err)
			}
			if got, _ := w.st.GetRequest(r.ID); got.State != permission.Used || c.cloud == "" || len(c.grants) != 1 {
				t.Fatalf("state %s, cloud %q, %d grants", got.State, c.cloud, len(c.grants))
			}
			if c.opened != r.ID {
				t.Errorf("during the change the grant opened as %q", c.opened)
			}
			if id, p, ok := w.svc.writes.mint.Open(c.grants[0]); ok {
				t.Errorf("after the change a kept grant opens as %q %+v", id, p)
			}
			if len(c.seen) != 2 {
				t.Fatalf("the runner was called %d times", len(c.seen))
			}
			for i, q := range c.seen {
				if q.Bound.Prints != (permission.Fingerprints{}) || q.Bound.SameChange(b) != nil || q.ID != r.ID {
					t.Errorf("call %d of the runner got %+v", i, q)
				}
			}
			if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrUsed) {
				t.Errorf("a second time: %v", err)
			}
			if got, want := w.au.actions(), []string{ActionWriteAsked, ActionWriteApproved, ActionWriteUsed}; !slices.Equal(got, want) {
				t.Errorf("audit rows = %v, want %v", got, want)
			}
			for i, e := range w.au.events {
				if e.Kind != auditKind || e.Name != "proj/fixture" || !strings.Contains(e.Detail, r.ID) || (e.Actor == "web") != (i == 1) {
					t.Errorf("audit row %+v", e)
				}
			}
		})
	}
}

func TestWriteIsUsedOnce(t *testing.T) {
	t.Run("twenty at once", func(t *testing.T) {
		w := newWriteRig(t)
		r := w.approved(t)
		var mu sync.Mutex
		given := 0
		redeem := func(s permission.Slip) {
			f, err := w.run.prints(r.ID, w.run.plan(r), "it changes")
			if err != nil {
				t.Error(err)
			}
			if _, err := s.Redeem(t.Context(), f); err == nil {
				mu.Lock()
				given++
				mu.Unlock()
			} else if !errors.Is(err, permission.ErrUsed) {
				t.Errorf("Redeem: %v", err)
			}
		}
		// Four runs of the request at once, each with five Redeems.
		var runs, ready sync.WaitGroup
		ready.Add(4)
		w.run.before = func(s permission.Slip) {
			ready.Done()
			ready.Wait()
			var wg sync.WaitGroup
			for range 5 {
				wg.Go(func() { redeem(s) })
			}
			wg.Wait()
		}
		for range 4 {
			runs.Go(func() {
				if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrUsed) {
					t.Errorf("RunWrite: %v", err) // the redeem after the twenty is one too many
				}
			})
		}
		runs.Wait()
		if given != 1 || len(w.run.grants) != 0 {
			t.Fatalf("%d grants", given+len(w.run.grants))
		}
		w.wantState(t, r.ID, permission.Used)
		w.wantAudit(t, ActionWriteAsked, ActionWriteApproved, ActionWriteUsed)
	})
	t.Run("a failed change does not give it back", func(t *testing.T) {
		w := newWriteRig(t)
		r := w.approved(t)
		w.run.fail = errors.New("access denied")
		if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, w.run.fail) {
			t.Fatalf("RunWrite: %v", err)
		}
		w.wantState(t, r.ID, permission.Used)
		if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrUsed) {
			t.Fatalf("again: %v", err)
		}
	})
	t.Run("CuliBox stops after Redeem", func(t *testing.T) {
		w := newWriteRig(t)
		r := w.approved(t)
		func() {
			defer func() { recover() }() //nolint:errcheck // the runner dies with its process
			w.run.before = func(s permission.Slip) {
				f, _ := w.run.prints(r.ID, w.run.plan(r), "it changes")
				if _, err := s.Redeem(t.Context(), f); err != nil {
					t.Error(err)
				}
				panic("power cut")
			}
			w.svc.RunWrite(t.Context(), r.ID) //nolint:errcheck // it does not return
		}()
		if err := w.st.Close(); err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(filepath.Join(w.data, "apps", "apps.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		st.SetClock(func() time.Time { return testNow })
		cfg := w.svc.cfg
		cfg.Store = st
		again, run := New(cfg), &replanner{}
		run.print = again.Printer()
		again.RegisterRunner("fixture", run)
		if err := again.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrUsed) || len(run.seen) != 0 {
			t.Fatalf("after the restart: %v, %d calls", err, len(run.seen))
		}
	})
}

func TestAnotherPrintVoidsTheRequest(t *testing.T) {
	for i, name := range []string{"plan", "summary", "policy"} {
		t.Run(name, func(t *testing.T) {
			w := newWriteRig(t)
			r := w.approved(t)
			w.run.edit = func(f *permission.Fingerprints) {
				*[]*string{&f.Plan, &f.Summary, &f.Policy}[i] = strings.Repeat("a", 64)
			}
			if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrOtherPlan) || !strings.Contains(err.Error(), name) {
				t.Fatalf("RunWrite: %v", err)
			}
			w.wantState(t, r.ID, permission.Void)
			w.run.edit = nil
			if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrNotApproved) {
				t.Fatalf("with the approved plan again: %v", err)
			}
			w.wantNothingGiven(t)
			w.wantAudit(t, ActionWriteAsked, ActionWriteApproved, ActionWriteVoid)
		})
	}
	t.Run("the cloud changed", func(t *testing.T) {
		w := newWriteRig(t)
		r := w.approved(t)
		w.run.cloud = "moved"
		if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrOtherPlan) {
			t.Fatalf("RunWrite: %v", err)
		}
		w.wantState(t, r.ID, permission.Void)
	})
}

func TestMalformedPrintsAreRefusedEverywhere(t *testing.T) {
	for _, bad := range []string{"", "abc", strings.Repeat("G", 64)} {
		w := newWriteRig(t)
		w.run.proposal = func(p *permission.Proposal) { p.Bound.Prints.Plan = bad }
		if _, err := w.svc.AskWrite(t.Context(), writeInstance, "resize", "", change); !errors.Is(err, permission.ErrBadBinding) {
			t.Fatalf("AskWrite with the plan's print %q: %v", bad, err)
		}
		if list, _ := w.st.ListRequests(writeInstance, 0); len(list) != 0 || len(w.au.events) != 0 {
			t.Fatalf("records %v, audit %v", list, w.au.actions())
		}
		w.run.proposal = nil
		r := w.ask(t)
		d := w.yes(r)
		d.Prints.Policy = bad
		if err := w.svc.DecideWrite(permission.PlaceCuliBox, d); !errors.Is(err, permission.ErrBadBinding) {
			t.Fatalf("DecideWrite with the policy's print %q: %v", bad, err)
		}
		if err := w.svc.DecideWrite(permission.PlaceCuliBox, w.yes(r)); err != nil {
			t.Fatal(err)
		}
		w.run.edit = func(f *permission.Fingerprints) { f.Plan = bad }
		if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrBadBinding) {
			t.Fatalf("Redeem with the plan's print %q: %v", bad, err)
		}
		// The same on both sides, as a damaged record would have it.
		same := *r.Bound
		same.Prints.Plan = bad
		if err := same.Matches(same.Prints); !errors.Is(err, permission.ErrBadBinding) {
			t.Fatalf("%q on both sides: %v", bad, err)
		}
		w.wantNothingGiven(t)
	}
}

func TestAskWriteRefused(t *testing.T) {
	for what, c := range map[string]struct {
		edit func(*permission.Proposal)
		want error
	}{
		"another repository": {func(p *permission.Proposal) { p.Bound.Repo = "example/other" }, permission.ErrOtherPlan},
		"another change":     {func(p *permission.Proposal) { p.Bound.Change = "8" }, permission.ErrOtherPlan},
		"another commit":     {func(p *permission.Proposal) { p.Bound.Commit = "c2" }, permission.ErrOtherPlan},
		"another stack":      {func(p *permission.Proposal) { p.Bound.Stack = "dns" }, permission.ErrOtherPlan},
		"another summary":    {func(p *permission.Proposal) { p.Summary = "nothing changes" }, permission.ErrBadBinding},
		"no summary":         {func(p *permission.Proposal) { p.Summary = "" }, permission.ErrBadBinding},
		"another power":      {func(p *permission.Proposal) { p.Power.Body = json.RawMessage(`{"allow":["*"]}`) }, permission.ErrOtherPlan},
		"another policy":     {func(p *permission.Proposal) { p.Bound.Prints.Policy = p.Bound.Prints.Plan }, permission.ErrOtherPlan},
		"no format":          {func(p *permission.Proposal) { p.Power.Format = "" }, nil},
		"an unknown account": {func(p *permission.Proposal) { p.Power.Targets[0].Account = "" }, nil},
	} {
		w := newWriteRig(t)
		w.run.proposal = func(p *permission.Proposal) {
			c.edit(p)
			if c.want == nil { // so that only what the power says is wrong
				p.Bound.Prints.Policy, _ = w.run.print(w.run.seen[len(w.run.seen)-1].ID, permission.PrintPolicy, permission.PolicyContent(p.Power))
			}
		}
		if _, err := w.svc.AskWrite(t.Context(), writeInstance, "resize", "", change); err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("a proposal with %s: %v", what, err)
		}
		if list, _ := w.st.ListRequests(writeInstance, 0); len(list) != 0 || len(w.au.events) != 0 {
			t.Errorf("%s: records %v, audit %v", what, list, w.au.actions())
		}
	}
	w := newWriteRig(t)
	w.run.broken = errors.New("no plan")
	if _, err := w.svc.AskWrite(t.Context(), writeInstance, "resize", "", change); !errors.Is(err, w.run.broken) {
		t.Errorf("a runner that cannot plan: %v", err)
	}
	w.run.broken = nil
	w.run.proposal = func(*permission.Proposal) {
		if err := w.st.SetConfirmed(writeInstance, store.Confirmed{Version: "1.0.1", ConfirmedNeeds: "{}", NeedsHash: "h2"}); err != nil {
			t.Error(err)
		}
	}
	if _, err := w.svc.AskWrite(t.Context(), writeInstance, "resize", "", change); !errors.Is(err, store.ErrOtherNeeds) {
		t.Errorf("confirmed for other needs while the runner planned: %v", err)
	}
	w.run.proposal = nil
	calls := len(w.run.seen)
	if _, err := w.svc.AskWrite(t.Context(), writeInstance, "resize", "", permission.Binding{Repo: "example/infra"}); !errors.Is(err, permission.ErrBadBinding) {
		t.Errorf("no commit: %v", err)
	}
	if _, err := w.svc.AskWrite(t.Context(), "00000000000000ff", "resize", "", change); !errors.Is(err, ErrNoInstance) {
		t.Errorf("an unknown app: %v", err)
	}
	if err := w.st.SetPaused(writeInstance, PausedBudgetCeiling, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.AskWrite(t.Context(), writeInstance, "resize", "", change); !errors.Is(err, ErrWriteOff) {
		t.Errorf("paused: %v", err)
	}
	if len(w.run.seen) != calls {
		t.Error("the runner was asked for a request that could not be")
	}
}

func TestDecisionsThatDoNotCount(t *testing.T) {
	w := newWriteRig(t)
	w.svc.RegisterPlace(place{name: "chat"})
	r := w.ask(t)
	w.run.cloud = "moved" // a second request, for another plan
	other := w.ask(t)
	w.run.cloud = ""
	w.now = testNow.Add(time.Hour)
	for what, c := range map[string]struct {
		place string
		edit  func(*permission.Decision)
		want  error
	}{
		"a place nobody registered":   {"elsewhere", nil, ErrNoPlace},
		"no place":                    {"", nil, ErrNoPlace},
		"a place not chosen":          {"chat", nil, ErrNoPlace},
		"another commit":              {"", func(d *permission.Decision) { d.Commit = "c2" }, permission.ErrOtherPlan},
		"no commit":                   {"", func(d *permission.Decision) { d.Commit = "" }, permission.ErrBadBinding},
		"the plan of another":         {"", func(d *permission.Decision) { d.Prints = other.Bound.Prints }, permission.ErrOtherPlan},
		"a request that is not there": {"", func(d *permission.Decision) { d.RequestID = "nope" }, ErrNoWrite},
		"nobody":                      {"", func(d *permission.Decision) { d.By = "" }, permission.ErrBadDecision},
		"before the request":          {"", func(d *permission.Decision) { d.At = testNow.Add(-time.Second) }, permission.ErrBadDecision},
		"in the future":               {"", func(d *permission.Decision) { d.At = w.now.Add(time.Second) }, permission.ErrBadDecision},
	} {
		at, d := c.place, w.yes(r)
		if c.edit != nil {
			c.edit(&d)
			at = permission.PlaceCuliBox
		}
		if err := w.svc.DecideWrite(at, d); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", what, err, c.want)
		}
	}
	w.wantState(t, r.ID, permission.Waiting)

	no := errors.New("not on the list")
	strict := New(w.svc.cfg)
	strict.RegisterPlace(place{name: permission.PlaceCuliBox, err: no})
	if err := strict.DecideWrite(permission.PlaceCuliBox, w.yes(r)); !errors.Is(err, no) {
		t.Errorf("a place that says no: %v", err)
	}
	w.wantState(t, r.ID, permission.Waiting)
	w.wantAudit(t, ActionWriteAsked, ActionWriteAsked)

}

// Taking power away needs a place that counts and a name, and nothing else to
// be right.
func TestANoAlwaysCounts(t *testing.T) {
	no := func(id string) permission.Decision { return permission.Decision{RequestID: id, By: "web"} }
	w := newWriteRig(t)
	w.svc.RegisterPlace(place{name: "chat"})
	waiting, approved, used := w.ask(t), w.approved(t), w.approved(t)
	if err := w.svc.RunWrite(t.Context(), used.ID); err != nil {
		t.Fatal(err)
	}
	w.au.events = nil
	nobody := no(waiting.ID)
	nobody.By = " "
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, nobody); !errors.Is(err, permission.ErrBadDecision) {
		t.Errorf("a no of nobody: %v", err)
	}
	if err := w.svc.DecideWrite("chat", no(waiting.ID)); !errors.Is(err, ErrNoPlace) {
		t.Errorf("a no from a place that was not chosen: %v", err)
	}
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, no("nope")); !errors.Is(err, ErrNoWrite) {
		t.Errorf("a no to nothing: %v", err)
	}
	w.wantState(t, waiting.ID, permission.Waiting)

	strange := no(approved.ID)
	strange.Commit, strange.At, strange.Prints.Plan = "c9", testNow.Add(-time.Hour), "abc"
	for _, d := range []permission.Decision{no(waiting.ID), strange} {
		if err := w.svc.DecideWrite(permission.PlaceCuliBox, d); err != nil {
			t.Errorf("a no: %v", err)
		}
		if err := w.svc.DecideWrite(permission.PlaceCuliBox, d); !errors.Is(err, ErrWriteDecided) {
			t.Errorf("a second no: %v", err)
		}
	}
	w.wantState(t, waiting.ID, permission.Refused)
	w.wantState(t, approved.ID, permission.Void)
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, w.yes(waiting)); !errors.Is(err, ErrWriteDecided) {
		t.Errorf("a yes after the no: %v", err)
	}
	if err := w.svc.RunWrite(t.Context(), approved.ID); !errors.Is(err, permission.ErrNotApproved) {
		t.Errorf("RunWrite after the no: %v", err)
	}
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, no(used.ID)); !errors.Is(err, permission.ErrUsed) {
		t.Errorf("a no that comes too late: %v", err)
	}
	w.wantAudit(t, ActionWriteRefused, ActionWriteVoid)
	for _, e := range w.au.events {
		if e.Actor != "web" {
			t.Errorf("audit row %+v", e)
		}
	}
}

// An app's own approval is no write request: it is not carried out, decided or
// voided as one, and a write is never an approval of the app.
func TestAReusableRequestIsNoWrite(t *testing.T) {
	w := newWriteRig(t)
	in, err := w.st.GetInstance(writeInstance)
	if err != nil {
		t.Fatal(err)
	}
	own := permission.Request{ID: "own", InstanceID: in.ID, Project: in.Project, App: in.App, Mode: permission.Reusable, State: permission.Trial,
		Term: permission.TermUntilStopped, NeedsHash: in.NeedsHash, Power: writePower()}
	if err := w.st.ReplaceRequest(in.ID, "", "", own); err != nil {
		t.Fatal(err)
	}
	if ok, err := w.st.ApproveTrial(in.ID, in.Version, in.NeedsHash, "t1", "web", "culibox", testNow); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := w.svc.RunWrite(t.Context(), "own"); !errors.Is(err, ErrNoWrite) || len(w.run.seen) != 0 {
		t.Errorf("RunWrite: %v, %d calls", err, len(w.run.seen))
	}
	if err := w.svc.VoidWrite("own", "x"); !errors.Is(err, ErrNoWrite) {
		t.Errorf("VoidWrite: %v", err)
	}
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, permission.Decision{RequestID: "own", By: "web", At: testNow}); !errors.Is(err, ErrNoWrite) {
		t.Errorf("DecideWrite, a no: %v", err)
	}
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, permission.Decision{RequestID: "own", Approve: true, By: "web", At: testNow}); !errors.Is(err, ErrNoWrite) {
		t.Errorf("DecideWrite, a yes: %v", err)
	}
	r := w.approved(t)
	if err := w.st.SetPaused(in.ID, PausedBudgetCeiling, "x"); err != nil {
		t.Fatal(err)
	}
	w.wantState(t, r.ID, permission.Void)
	w.wantState(t, "own", permission.Approved)
}

func TestAnApprovedWriteLastsADay(t *testing.T) {
	w := newWriteRig(t)
	r := w.approved(t)
	w.now = testNow.Add(24 * time.Hour)
	if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrEnded) || len(w.run.seen) != 1 {
		t.Fatalf("after a day: %v, %d calls", err, len(w.run.seen))
	}
	w.now = testNow.Add(time.Hour)
	if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrEnded) {
		t.Fatalf("with the clock set back after it: %v", err)
	}
	w.wantAudit(t, ActionWriteAsked, ActionWriteApproved, ActionWriteEnded)
	// It ends while the runner is still planning.
	w = newWriteRig(t)
	r = w.approved(t)
	w.now = testNow.Add(24*time.Hour - time.Second)
	w.run.before = func(permission.Slip) { w.now = testNow.Add(24 * time.Hour) }
	if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, permission.ErrEnded) {
		t.Fatalf("it ended during the run: %v", err)
	}
	w.wantState(t, r.ID, permission.Ended)
	w.wantAudit(t, ActionWriteAsked, ActionWriteApproved, ActionWriteEnded)
	w.wantNothingGiven(t)
}

// Whatever stops the app or the request while the runner is planning is seen
// by Redeem itself.
func TestStoppedBetweenRunAndRedeem(t *testing.T) {
	for what, c := range map[string]struct {
		stop func(*writeRig, string) error
		want error
	}{
		"off":    {func(w *writeRig, _ string) error { return w.st.SetEnabled(writeInstance, false) }, permission.ErrNotApproved},
		"paused": {func(w *writeRig, _ string) error { return w.st.SetPaused(writeInstance, PausedNeedReconfirm, "x") }, permission.ErrNotApproved},
		"budget": {func(w *writeRig, _ string) error { return w.st.SetPaused(writeInstance, PausedBudgetCeiling, "x") }, permission.ErrNotApproved},
		"off and on again": {func(w *writeRig, _ string) error {
			return errors.Join(w.st.SetEnabled(writeInstance, false), w.st.SetEnabled(writeInstance, true))
		}, permission.ErrNotApproved},
		"voided": {func(w *writeRig, id string) error { return w.svc.VoidWrite(id, "the person stopped it") }, permission.ErrNotApproved},
		"confirmed again": {func(w *writeRig, _ string) error {
			return w.st.SetConfirmed(writeInstance, store.Confirmed{Version: "1.0.1", ConfirmedNeeds: "{}", NeedsHash: "h2"})
		}, permission.ErrNotApproved},
		// An older CuliBox does not void the request, so Redeem does.
		"off, older":             {func(w *writeRig, _ string) error { w.exec(t, `UPDATE instances SET enabled = 0`); return nil }, ErrWriteOff},
		"paused, older":          {func(w *writeRig, _ string) error { w.exec(t, `UPDATE instances SET paused = 'x'`); return nil }, ErrWriteOff},
		"confirmed again, older": {func(w *writeRig, _ string) error { w.exec(t, `UPDATE instances SET needs_hash = 'h2'`); return nil }, store.ErrOtherNeeds},
		"a no": {func(w *writeRig, id string) error {
			return w.svc.DecideWrite(permission.PlaceCuliBox, permission.Decision{RequestID: id, By: "web"})
		}, permission.ErrNotApproved},
		"deleted": {func(w *writeRig, _ string) error { return w.st.DeleteInstance(writeInstance, "2026-12") }, ErrNoWrite},
	} {
		t.Run(what, func(t *testing.T) {
			w := newWriteRig(t)
			r := w.approved(t)
			w.run.before = func(permission.Slip) {
				if err := c.stop(w, r.ID); err != nil {
					t.Error(err)
				}
			}
			if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, c.want) {
				t.Fatalf("RunWrite: %v, want %v", err, c.want)
			}
			w.wantNothingGiven(t)
			if what == "deleted" {
				return
			}
			w.wantState(t, r.ID, permission.Void)
			if err := w.svc.tellVoided(); err != nil {
				t.Fatal(err)
			}
			w.wantAudit(t, ActionWriteAsked, ActionWriteApproved, ActionWriteVoid)
		})
	}
	t.Run("before RunWrite", func(t *testing.T) {
		w := newWriteRig(t)
		r := w.approved(t)
		w.exec(t, `UPDATE instances SET enabled = 0`)
		if err := w.svc.RunWrite(t.Context(), r.ID); !errors.Is(err, ErrWriteOff) || len(w.run.seen) != 1 {
			t.Fatalf("RunWrite: %v", err)
		}
		w.wantState(t, r.ID, permission.Void)
	})
	t.Run("the run was cancelled", func(t *testing.T) {
		w := newWriteRig(t)
		r := w.approved(t)
		ctx, cancel := context.WithCancel(t.Context())
		w.run.before = func(s permission.Slip) {
			cancel()
			// Whatever context the runner has at hand.
			if _, err := s.Redeem(context.Background(), r.Bound.Prints); !errors.Is(err, context.Canceled) {
				t.Errorf("Redeem with a context of its own: %v", err)
			}
		}
		if err := w.svc.RunWrite(ctx, r.ID); !errors.Is(err, context.Canceled) {
			t.Fatalf("RunWrite: %v", err)
		}
		w.wantNothingGiven(t)
	})
}

func TestAnAppTurnedOffVoidsItsWrites(t *testing.T) {
	w := newWriteRig(t)
	waiting, approved, used := w.ask(t), w.approved(t), w.approved(t)
	if err := w.svc.RunWrite(t.Context(), used.ID); err != nil {
		t.Fatal(err)
	}
	w.au.events = nil
	if err := errors.Join(w.st.SetEnabled(writeInstance, false), w.svc.tellVoided(), w.svc.tellVoided()); err != nil {
		t.Fatal(err)
	}
	w.wantState(t, waiting.ID, permission.Void)
	w.wantState(t, approved.ID, permission.Void)
	w.wantState(t, used.ID, permission.Used)
	w.wantAudit(t, ActionWriteVoid, ActionWriteVoid)
	for _, e := range w.au.events {
		if e.Name != "proj/fixture" || !strings.Contains(e.Detail, "the app was turned off") {
			t.Errorf("audit row %+v", e)
		}
	}
	if err := w.svc.VoidWrite(used.ID, "too late"); !errors.Is(err, permission.ErrUsed) {
		t.Errorf("voiding a used one: %v", err)
	}
	if err := w.svc.VoidWrite(waiting.ID, "again"); err != nil {
		t.Errorf("voiding a void one: %v", err)
	}
	w.wantAudit(t, ActionWriteVoid, ActionWriteVoid)
}

func TestWritesWithoutAnAuditRow(t *testing.T) {
	w := newWriteRig(t)
	w.au.failOn = ActionWriteAsked
	if _, err := w.svc.AskWrite(t.Context(), writeInstance, "resize", "", change); err == nil {
		t.Error("asked without a row")
	}
	if list, _ := w.st.ListRequests(writeInstance, 0); len(list) != 0 {
		t.Errorf("records %v", list)
	}
	w.au.failOn = ActionWriteApproved
	r := w.ask(t)
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, w.yes(r)); err == nil {
		t.Error("approved without a row")
	}
	w.wantState(t, r.ID, permission.Waiting)
	w.au.failOn = ActionWriteUsed
	r = w.approved(t)
	if err := w.svc.RunWrite(t.Context(), r.ID); err == nil {
		t.Error("used without a row")
	}
	w.wantNothingGiven(t)
	w.wantState(t, r.ID, permission.Approved)

	// What takes power away happens anyway, and says that the row is missing.
	w.au.failOn = "*"
	if err := w.svc.VoidWrite(r.ID, "x"); err == nil || !strings.Contains(err.Error(), "audit") {
		t.Errorf("VoidWrite: %v", err)
	}
	w.wantState(t, r.ID, permission.Void)
	w.au.failOn = ""
	asked, off, no := w.approved(t), w.approved(t), w.ask(t)
	w.au.failOn = "*"
	w.run.edit = func(f *permission.Fingerprints) { f.Plan = strings.Repeat("a", 64) }
	if err := w.svc.RunWrite(t.Context(), asked.ID); !errors.Is(err, permission.ErrOtherPlan) || !strings.Contains(err.Error(), "audit") {
		t.Errorf("RunWrite with another plan: %v", err)
	}
	w.wantState(t, asked.ID, permission.Void)
	d := w.yes(no)
	d.Approve = false
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, d); err == nil || !strings.Contains(err.Error(), "audit") {
		t.Errorf("a no: %v", err)
	}
	w.wantState(t, no.ID, permission.Refused)
	if err := w.st.SetEnabled(writeInstance, false); err != nil {
		t.Fatal(err)
	}
	w.wantState(t, off.ID, permission.Void)
	if err := w.svc.tellVoided(); err == nil || !strings.Contains(err.Error(), "audit") {
		t.Errorf("tellVoided: %v", err)
	}
	// The rows that are missing (the first request still waited) are written as
	// soon as they can be, and once.
	w.au.failOn, w.au.events = "", nil
	if err := errors.Join(w.svc.tellVoided(), w.svc.tellVoided()); err != nil {
		t.Fatal(err)
	}
	w.wantAudit(t, ActionWriteVoid, ActionWriteVoid)
}

func TestTheSlipIsGoodDuringItsApplyOnly(t *testing.T) {
	w := newWriteRig(t)
	r := w.approved(t)
	var kept permission.Slip
	idle := &idleRunner{keep: &kept}
	svc := New(w.svc.cfg)
	svc.RegisterRunner("fixture", idle)
	if err := svc.RunWrite(t.Context(), r.ID); !errors.Is(err, ErrNotRedeemed) {
		t.Fatalf("a runner that says it is done and never asked for the power: %v", err)
	}
	if _, err := kept.Redeem(t.Context(), r.Bound.Prints); !errors.Is(err, ErrSlipOver) {
		t.Fatalf("Redeem after Apply: %v", err)
	}
	w.wantState(t, r.ID, permission.Approved)
}

type idleRunner struct {
	replanner
	keep *permission.Slip
}

func (i *idleRunner) Apply(_ context.Context, _ permission.Request, s permission.Slip) error {
	*i.keep = s
	return nil
}

func TestRegisterTwice(t *testing.T) {
	w := newWriteRig(t)
	for what, register := range map[string]func(){
		"a runner": func() { w.svc.RegisterRunner("fixture", &replanner{}) },
		"a place":  func() { w.svc.RegisterPlace(place{name: permission.PlaceCuliBox}) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s took the place of the one that was there", what)
				}
			}()
			register()
		}()
	}
}

// ---- the key of the prints ----

func TestWriteKey(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	keys := make([]string, 20)
	for i := range keys {
		wg.Go(func() {
			k, err := writeKey(dir)
			if err != nil {
				t.Error(err)
			}
			keys[i] = string(k)
		})
	}
	wg.Wait()
	if len(keys[0]) != permission.PrintKeyBytes || len(slices.Compact(keys)) != 1 {
		t.Fatal("starts at once do not have one key")
	}
	fi, err := os.Lstat(filepath.Join(dir, writeKeyFile))
	if err != nil || fi.Mode() != 0o600 {
		t.Fatalf("%v %v", fi.Mode(), err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("left beside the key: %v", left)
	}
}

func TestWriteKeyRefused(t *testing.T) {
	good := []byte(strings.Repeat("k", permission.PrintKeyBytes))
	for what, put := range map[string]func(dir, path string) error{
		"a link": func(dir, path string) error {
			return errors.Join(os.WriteFile(dir+"/other", good, 0o600), os.Symlink("other", path))
		},
		"a dangling link": func(_, path string) error { return os.Symlink("other", path) },
		"a folder":        func(_, path string) error { return os.Mkdir(path, 0o700) },
		"a pipe":          func(_, path string) error { return syscall.Mkfifo(path, 0o600) },
		"readable by others": func(_, path string) error {
			return errors.Join(os.WriteFile(path, good, 0o600), os.Chmod(path, 0o640))
		},
		"empty":     func(_, path string) error { return os.WriteFile(path, nil, 0o600) },
		"too short": func(_, path string) error { return os.WriteFile(path, good[1:], 0o600) },
		"too long":  func(_, path string) error { return os.WriteFile(path, append(good, 'k'), 0o600) },
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, writeKeyFile)
		if err := put(dir, path); err != nil {
			t.Fatal(err)
		}
		before, _ := os.Lstat(path)
		if k, err := writeKey(dir); err == nil || k != nil {
			t.Errorf("%s: used", what)
		}
		if after, err := os.Lstat(path); err != nil || !os.SameFile(before, after) {
			t.Errorf("%s: replaced", what)
		}
	}
	if _, err := writeKey(filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Error("a data folder that is not there: used")
	}
}

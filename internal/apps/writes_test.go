package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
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
	in  string // the instance that asks
	run *replanner
	now time.Time
}

func newWriteRig(t *testing.T) *writeRig {
	t.Helper()
	w := &writeRig{rig: newRig(t, fixtureCatalog(t, nil)), in: writeInstance, run: &replanner{}, now: testNow}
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

// newAppWriteRig is a writeRig of an app that was turned on and approved. It has
// the clock of its rig.
func newAppWriteRig(t *testing.T) *writeRig {
	t.Helper()
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	w := &writeRig{rig: r, in: in.ID, run: &replanner{}, now: testNow}
	w.run.print = w.svc.Printer()
	w.svc.RegisterRunner("fixture", w.run)
	w.svc.RegisterPlace(place{name: permission.PlaceCuliBox})
	return w
}

// writes are the write requests of the app, oldest first, and writeRows the
// audit rows about them.
func (w *writeRig) writes(t *testing.T) []permission.Request {
	t.Helper()
	list, _ := w.st.ListRequests(w.in, 0) // the error is about the damaged ones
	list = slices.DeleteFunc(list, func(r permission.Request) bool { return r.Mode != permission.SingleUse })
	slices.Reverse(list)
	return list
}

func (w *writeRig) writeRows() (rows []broker.CredEvent) {
	for _, e := range w.au.events {
		if strings.HasPrefix(e.Action, "app_write_") {
			rows = append(rows, e)
		}
	}
	return rows
}

var change = permission.Binding{Repo: "example/infra", Change: "7", Commit: "c1", Stack: "net"}

func (w *writeRig) ask(t *testing.T) permission.Request {
	t.Helper()
	r, err := w.svc.AskWrite(t.Context(), w.in, "resize", "it is too small", change)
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
			if err := w.svc.tellWrites(); err != nil {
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
	if err := errors.Join(w.st.SetEnabled(writeInstance, false), w.svc.tellWrites(), w.svc.tellWrites()); err != nil {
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
	if err := w.svc.tellWrites(); err == nil || !strings.Contains(err.Error(), "audit") {
		t.Errorf("tellWrites: %v", err)
	}
	// The rows that are missing are written as soon as they can be, once, and as
	// they would have been: the first request still waited, the last one got a no.
	w.au.failOn, w.au.events = "", nil
	if err := errors.Join(w.svc.tellWrites(), w.svc.tellWrites()); err != nil {
		t.Fatal(err)
	}
	w.wantAudit(t, ActionWriteVoid, ActionWriteVoid, ActionWriteVoid, ActionWriteVoid, ActionWriteRefused)
	for i, want := range []string{"the app was turned off", "x", permission.ErrOtherPlan.Error() + ": the plan is another one", "the app was turned off", "a no in culibox"} {
		if e := w.au.events[i]; !strings.HasSuffix(e.Detail, " · "+want) || (e.Actor == "web") != (i == 4) {
			t.Errorf("row %d: %+v, want %q", i, e, want)
		}
	}
}

// Every way the service turns an app off, pauses it or confirms it for something
// else takes the open requests back, each with one row. Without the row it holds
// too: the press says so, and the row comes with a later Tick.
func TestTheServiceVoidsOpenWrites(t *testing.T) {
	otherAccount := needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1"}
	for name, c := range map[string]struct {
		do  func(*testing.T, *writeRig) error
		why string
	}{
		"turned off": {func(_ *testing.T, w *writeRig) error { return w.svc.Disable("proj", "fixture", "web") }, "the app was turned off"},
		"an update asks for more": {func(t *testing.T, w *writeRig) error {
			w.svc.SetCatalog(growing(t))
			return w.svc.OnCatalogLoad()
		}, "the approval of the app was cleared"},
		"an update keeps the approval, for other needs": {func(t *testing.T, w *writeRig) error {
			w.svc.SetCatalog(retold(t))
			err := w.svc.OnCatalogLoad()
			if q := w.latest(t, w.in); q.State != permission.Approved {
				t.Errorf("the app's own approval is %q", q.State)
			}
			return err
		}, "the app was confirmed for something else"},
		"signs in as somebody else": {func(_ *testing.T, w *writeRig) error {
			w.signsAs(otherRole)
			return w.svc.Tick(w.clock())
		}, "the approval of the app was cleared"},
		"signs in as somebody else, before a trial": {func(t *testing.T, w *writeRig) error {
			w.signsAs(otherRole)
			return w.svc.BeforeTrial(w.get(t, w.in))
		}, "the approval of the app was cleared"},
		"confirmed for another account": {func(t *testing.T, w *writeRig) error {
			w.setConns(otherAccount)
			return w.svc.ReconfirmShown("proj", "fixture", nil, nil, nil, w.shown(t, nil, nil), "web")
		}, "the approval of the app was cleared"},
		"paused by the runner": {func(t *testing.T, w *writeRig) error {
			if ok, err := w.st.SetPausedIfClear(w.in, PausedBudgetCeiling, "x"); !ok || err != nil {
				t.Fatal(ok, err)
			}
			return w.svc.Tick(w.clock())
		}, "the app was paused"},
		"turned off by an older CuliBox": {func(t *testing.T, w *writeRig) error {
			w.exec(t, `UPDATE instances SET enabled = 0`)
			return w.svc.Reconcile()
		}, "the app was turned off"},
	} {
		for _, down := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, audit down %v", name, down), func(t *testing.T) {
				w := newAppWriteRig(t)
				used, approved, waiting := w.approved(t), w.approved(t), w.ask(t)
				if err := w.svc.RunWrite(t.Context(), used.ID); err != nil {
					t.Fatal(err)
				}
				w.au.events = nil
				if down {
					w.au.failOn = ActionWriteVoid
				}
				err := c.do(t, w)
				if (err != nil) != down || (down && !strings.Contains(err.Error(), "audit")) {
					t.Fatalf("the press: %v", err)
				}
				if off := errors.Is(err, ErrOffNotRecorded); off != (down && name == "turned off") {
					t.Errorf("turned off, not recorded: %v", err)
				}
				w.wantState(t, used.ID, permission.Used)
				w.wantState(t, approved.ID, permission.Void)
				w.wantState(t, waiting.ID, permission.Void)
				if down {
					w.au.failOn, w.au.events = "", nil
				}
				w.tick(t)
				w.tick(t)
				rows := w.writeRows()
				if len(rows) != 2 {
					t.Fatalf("rows %+v", rows)
				}
				for i, r := range []permission.Request{approved, waiting} {
					if e := rows[i]; e.Action != ActionWriteVoid || e.Name != "proj/fixture" || e.Actor != systemActor ||
						e.Detail != "request "+r.ID+" · "+c.why {
						t.Errorf("row %+v", e)
					}
				}
			})
		}
	}
}

// Deleting an app that is on takes its open requests along; its row says so.
func TestDeleteSaysWhatWasOpen(t *testing.T) {
	w := newAppWriteRig(t)
	w.approved(t)
	w.ask(t)
	_, token, err := w.svc.DeleteFacts("proj", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.Delete("proj", "fixture", token, "web"); err != nil {
		t.Fatal(err)
	}
	if e := w.au.events[len(w.au.events)-1]; e.Action != ActionDelete || !strings.HasSuffix(e.Detail, ", 2 open requests for a change") {
		t.Errorf("row %+v", e)
	}
}

// A no that comes while the app is deleted keeps its row. Delete writes it and
// tries once more, and stops when that is not enough.
func TestDeleteBesideANo(t *testing.T) {
	for name, c := range map[string]struct {
		nos  int
		down bool
		rows []string
		left int // requests, when the app stays
	}{
		"one":                     {nos: 1, rows: []string{ActionDelete, ActionWriteRefused}},
		"one more after that":     {nos: 2, rows: []string{ActionDelete, ActionWriteRefused}, left: 2},
		"its row is not possible": {nos: 1, down: true, rows: []string{ActionDelete}, left: 2},
	} {
		t.Run(name, func(t *testing.T) {
			w := newAppWriteRig(t)
			ids := []string{w.ask(t).ID, w.ask(t).ID}
			_, token, err := w.svc.DeleteFacts("proj", "fixture")
			if err != nil {
				t.Fatal(err)
			}
			w.au.events = nil
			if c.down {
				w.au.failOn = ActionWriteRefused
			}
			said := 0
			w.au.onRecord = func(e broker.CredEvent) { // each row leaves time for the next no
				if said < c.nos {
					if ok, err := w.st.RefuseWrite(ids[said], "web", "a no in culibox"); !ok || err != nil {
						t.Error(ok, err)
					}
					said++
				}
			}
			err = w.svc.Delete("proj", "fixture", token, "web")
			w.wantAudit(t, c.rows...)
			if c.left == 0 {
				if _, gerr := w.st.GetInstance(w.in); err != nil || !errors.Is(gerr, store.ErrNotFound) {
					t.Fatalf("Delete: %v, the app: %v", err, gerr)
				}
				return
			}
			if err == nil || len(w.writes(t)) != c.left {
				t.Fatalf("Delete: %v, %d requests", err, len(w.writes(t)))
			}
			w.get(t, w.in)
			w.au.failOn = ""
			w.tick(t)
			if rows := w.writeRows(); len(rows) != c.nos {
				t.Errorf("rows %+v, want %d", rows, c.nos)
			}
		})
	}
}

// Requests that cannot be read are not taken for none.
func TestDeleteNeedsToReadTheRequests(t *testing.T) {
	w := newAppWriteRig(t)
	w.approved(t)
	_, token, err := w.svc.DeleteFacts("proj", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	w.au.events = nil
	w.exec(t, `ALTER TABLE permission_requests RENAME COLUMN task TO other`)
	if err := w.svc.Delete("proj", "fixture", token, "web"); err == nil {
		t.Error("deleted")
	}
	w.wantAudit(t)
	w.get(t, w.in)
}

// The rows that are still missing are about records that go with the app.
func TestDeleteWritesTheMissingRowsFirst(t *testing.T) {
	w := newAppWriteRig(t)
	w.approved(t)
	w.au.failOn = ActionWriteVoid
	if err := w.svc.Disable("proj", "fixture", "web"); !errors.Is(err, ErrOffNotRecorded) {
		t.Fatal(err)
	}
	_, token, err := w.svc.DeleteFacts("proj", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	w.au.events = nil
	if err := w.svc.Delete("proj", "fixture", token, "web"); err == nil || len(w.au.events) != 0 || len(w.writes(t)) != 1 {
		t.Fatalf("Delete without the row: %v, rows %v", err, w.au.actions())
	}
	w.au.failOn = ""
	if err := w.svc.Delete("proj", "fixture", token, "web"); err != nil {
		t.Fatal(err)
	}
	w.wantAudit(t, ActionWriteVoid, ActionDelete)
}

// An approved change that nobody made in its day ends by itself. One that is
// damaged ends too and does not keep the others.
func TestTickEndsWrites(t *testing.T) {
	w := newAppWriteRig(t)
	damagedOne, second, waiting := w.approved(t), w.approved(t), w.ask(t)
	w.exec(t, `UPDATE permission_requests SET power = '{', bound_to = 'x' WHERE id = ?`, damagedOne.ID)
	w.at(testNow.Add(time.Hour))
	later := w.ask(t)
	d := w.yes(later)
	d.At = w.clock()
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, d); err != nil {
		t.Fatal(err)
	}
	w.au.events = nil
	w.at(testNow.Add(24*time.Hour - time.Second))
	w.tick(t)
	if rows := w.writeRows(); len(rows) != 0 {
		t.Fatalf("before the end: %+v", rows)
	}
	w.at(testNow.Add(24 * time.Hour))
	if err := w.svc.Tick(w.clock()); err == nil || !strings.Contains(err.Error(), damagedOne.ID) {
		t.Errorf("the damage is not told: %v", err)
	}
	w.tick(t) // and it is over
	var got []permission.State
	for _, r := range w.writes(t) {
		got = append(got, r.State)
	}
	if want := []permission.State{permission.Ended, permission.Ended, permission.Waiting, permission.Approved}; !slices.Equal(got, want) {
		t.Errorf("states %v, want %v", got, want)
	}
	rows := w.writeRows()
	if len(rows) != 2 || len(w.au.events) != 2 {
		t.Fatalf("rows %+v", w.au.events)
	}
	for i, r := range []permission.Request{damagedOne, second} {
		if e := rows[i]; e.Action != ActionWriteEnded || e.Name != "proj/fixture" || e.Actor != systemActor || !strings.HasPrefix(e.Detail, "request "+r.ID+" · ") {
			t.Errorf("row %+v", e)
		}
	}
	w.wantState(t, waiting.ID, permission.Waiting)
	if q := w.latest(t, w.in); q.State != permission.Approved {
		t.Errorf("the app's own approval is %q", q.State)
	}
}

// Tick ends one also when the audit row cannot be written.
func TestTickEndsWritesWithoutAudit(t *testing.T) {
	w := newAppWriteRig(t)
	r := w.approved(t)
	w.at(testNow.Add(24 * time.Hour))
	w.au.failOn = ActionWriteEnded
	if err := w.svc.Tick(w.clock()); err == nil || !strings.Contains(err.Error(), "audit") {
		t.Errorf("Tick: %v", err)
	}
	w.wantState(t, r.ID, permission.Ended)
	w.au.failOn, w.au.events = "", nil
	w.tick(t)
	w.tick(t)
	w.wantAudit(t, ActionWriteEnded)
}

// CuliBox stopped after the store closed or used a request, and before its row
// was sure to be there: the next start writes it.
func TestAStopDoesNotLoseARow(t *testing.T) {
	w := newAppWriteRig(t)
	used, voided := w.approved(t), w.approved(t)
	if err := w.svc.RunWrite(t.Context(), used.ID); err != nil {
		t.Fatal(err)
	}
	w.au.events = nil
	w.tick(t)
	w.wantAudit(t) // its row is there
	w.exec(t, `UPDATE permission_requests SET extra = json_set(extra, '$.row_due', json('{}')) WHERE id = ?`, used.ID)
	if ok, err := w.st.VoidWrite(voided.ID, "web", "x"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	svc := New(w.svc.cfg)
	if err := errors.Join(svc.Reconcile(), svc.Tick(w.clock())); err != nil {
		t.Fatal(err)
	}
	w.wantAudit(t, ActionWriteUsed, ActionWriteVoid)
	if e := w.au.events[0]; e.Name != "proj/fixture" || e.Detail != "request "+used.ID+" · commit c1 · approved by web · recorded again after a stop, the change was let go once" {
		t.Errorf("row %+v", e)
	}
}

// From the use of a request until its row is noted no other row is written, or a
// Tick in between would take the row for a missing one.
func TestNoRowsBesideAUse(t *testing.T) {
	w := newAppWriteRig(t)
	r := w.approved(t)
	held := false
	w.au.onRecord = func(e broker.CredEvent) {
		if e.Action == ActionWriteUsed {
			if held = !w.svc.writes.rows.TryLock(); !held {
				w.svc.writes.rows.Unlock()
			}
		}
	}
	if err := w.svc.RunWrite(t.Context(), r.ID); err != nil || !held {
		t.Errorf("RunWrite: %v, the lock is held: %v", err, held)
	}
}

// Ticks that go on during a change and a no do not write their rows twice.
func TestRowsAreWrittenOnce(t *testing.T) {
	w := newAppWriteRig(t)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				if err := w.svc.Tick(w.clock()); err != nil {
					t.Error(err)
				}
			}
		}
	}()
	var want []string
	for range 20 {
		r, no := w.approved(t), w.ask(t)
		if err := w.svc.RunWrite(t.Context(), r.ID); err != nil {
			t.Error(err)
		}
		if err := w.svc.DecideWrite(permission.PlaceCuliBox, permission.Decision{RequestID: no.ID, By: "web"}); err != nil {
			t.Error(err)
		}
		want = append(want, r.ID, no.ID)
	}
	close(stop)
	<-done
	var got []string
	for _, e := range w.writeRows() {
		if e.Action == ActionWriteUsed || e.Action == ActionWriteRefused {
			got = append(got, strings.Fields(e.Detail)[1])
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%d rows, want %d", len(got), len(want))
	}
}

// The credentials of an app's runs come from the app's own approval. A request
// for one change gives none, whatever it covers.
func TestAWriteIsNoApprovalOfARun(t *testing.T) {
	w := newAppWriteRig(t)
	own := w.latest(t, w.in)
	for _, r := range []permission.Request{w.ask(t), w.approved(t)} {
		// Even with the very power of the approval, and dates to match.
		w.exec(t, `UPDATE permission_requests SET (power, trial_run, term) = (SELECT power, trial_run, term FROM permission_requests WHERE id = ?) WHERE id = ?`, own.ID, r.ID)
		target := firstTarget(own)
		a := w.svc.Approvals()
		for _, trial := range []bool{false, true} {
			ap := broker.StepApproval{RequestID: r.ID, NeedsHash: r.NeedsHash, Trial: trial}
			if err := a.Check(ap, target, w.clock()); !errors.Is(err, permission.ErrNotApproved) {
				t.Errorf("Check of a %s write, trial %v: %v", r.State, trial, err)
			}
			if err := w.svc.BeforeStep(ap); !errors.Is(err, permission.ErrNotApproved) {
				t.Errorf("BeforeStep for a %s write, trial %v: %v", r.State, trial, err)
			}
		}
		if n, err := a.Narrowing(r.ID, target.Connection); n != "" || !errors.Is(err, permission.ErrNotApproved) {
			t.Errorf("Narrowing of a %s write: %q, %v", r.State, n, err)
		}
		if err := a.Narrowed(r.ID, target.Connection); !errors.Is(err, permission.ErrNotApproved) {
			t.Errorf("Narrowed of a %s write: %v", r.State, err)
		}
	}
	if err := w.svc.Approvals().Check(broker.StepApproval{RequestID: own.ID, NeedsHash: own.NeedsHash}, firstTarget(own), w.clock()); err != nil {
		t.Errorf("the app's own approval: %v", err)
	}
}

// leavesWrites checks that do gives the app another approval and neither touches
// nor copies its open requests for a change.
func leavesWrites(t *testing.T, w *writeRig, do func() error) {
	t.Helper()
	w.ask(t)
	d := w.yes(w.ask(t))
	d.At = w.clock()
	if err := w.svc.DecideWrite(permission.PlaceCuliBox, d); err != nil {
		t.Fatal(err)
	}
	own, before := w.latest(t, w.in), w.writes(t)
	w.au.events = nil
	if err := do(); err != nil {
		t.Fatal(err)
	}
	if q := w.latest(t, w.in); q.ID == own.ID || q.State != permission.Approved {
		t.Fatalf("nothing happened: %+v", q)
	}
	if after := w.writes(t); len(before) != 2 || !reflect.DeepEqual(before, after) {
		t.Errorf("before %+v\nafter %+v", before, after)
	}
	if rows := w.writeRows(); len(rows) != 0 {
		t.Errorf("rows %+v", rows)
	}
}

func TestRenewLeavesWrites(t *testing.T) {
	w := newAppWriteRig(t)
	w.at(ninety(testNow).Add(-time.Hour))
	leavesWrites(t, w, func() error {
		return w.svc.Renew("proj", "fixture", w.card(t, w.in), permission.Term90Days, "web")
	})
}

func TestReconcileLeavesWrites(t *testing.T) {
	w := newAppWriteRig(t)
	leavesWrites(t, w, func() error {
		w.approvedElsewhere(t, w.in)
		return w.svc.Reconcile()
	})
}

func TestResignLeavesWrites(t *testing.T) {
	w := newAppWriteRig(t)
	leavesWrites(t, w, func() error {
		w.svc.cfg.Signer = w.premade()
		return w.svc.Resign("prod", "web", "test")
	})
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

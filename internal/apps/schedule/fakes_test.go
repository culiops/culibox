package schedule

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
)

// ict is the host zone of the tests: UTC+7, no daylight saving.
var ict = time.FixedZone("ICT", 7*3600)

// mon7 is a Monday 07:00 in the host zone, the weekly slot of the fixture.
var mon7 = time.Date(2026, 12, 7, 7, 0, 0, 0, ict)

const week = 7 * 24 * time.Hour

// fakeClock is a settable clock whose timers fire when the clock passes them.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
	made   chan struct{} // one value per NewTimer
}

type fakeTimer struct {
	c       *fakeClock
	at      time.Time
	ch      chan time.Time
	stopped bool
	fired   bool
}

func (t *fakeTimer) C() <-chan time.Time { return t.ch }
func (t *fakeTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := !t.stopped && !t.fired
	t.stopped = true
	return was
}

func newClock(t time.Time) *fakeClock { return &fakeClock{now: t, made: make(chan struct{}, 100)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	ft := &fakeTimer{c: c, at: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.timers = append(c.timers, ft)
	select {
	case c.made <- struct{}{}:
	default:
	}
	return ft
}

// set moves the clock and fires every timer it passed.
func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
	for _, ft := range c.timers {
		if !ft.stopped && !ft.fired && !ft.at.After(t) {
			ft.fired = true
			ft.ch <- t
		}
	}
}

func (c *fakeClock) live() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, ft := range c.timers {
		if !ft.stopped && !ft.fired {
			n++
		}
	}
	return n
}

// fakeRunner claims a run in the real store, the way runner.Run does, then
// holds it until released (when block is set) or the context ends.
type fakeRunner struct {
	st    *store.Store
	clock *fakeClock

	mu      sync.Mutex
	reqs    []runner.Request
	block   chan struct{} // nil: runs end at once
	err     error         // returned before the claim, like runner's refusals
	late    error         // returned after the claim with the row, like runner's store failures
	started chan runner.Request
	// live, when set, is the live needs hash a trial runs under (the runner
	// works it out from the project); nil: the instance's stored hash.
	live func(store.Instance) string
}

func (f *fakeRunner) Run(ctx context.Context, req runner.Request) (store.Run, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	err, block, late := f.err, f.block, f.late
	f.mu.Unlock()
	if err != nil {
		return store.Run{}, err
	}
	now := f.clock.Now()
	// The run's needs hash, as the runner's: the instance's, and for a trial
	// the live one.
	var hash string
	if in, err := f.st.GetInstance(req.InstanceID); err == nil {
		hash = in.NeedsHash
		if req.Trigger == TriggerTrial && f.live != nil {
			hash = f.live(in)
		}
	}
	row := store.Run{ID: hexID(), InstanceID: req.InstanceID, Trigger: req.Trigger, Slot: req.Slot,
		State: store.StateRunning, AppVersion: "1.0.0", NeedsHash: hash, CreatedAt: now, StartedAt: now}
	if err := f.st.InsertRun(row); err != nil {
		return store.Run{}, err
	}
	f.started <- req
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
		}
	}
	row.State, row.EndedAt = store.StateSucceeded, f.clock.Now()
	if ctx.Err() != nil {
		row.State, row.Class, row.Reason = store.StateFailed, store.ClassCrash, "CuliBox stopped"
	}
	if late != nil {
		return row, late
	}
	return row, f.st.UpdateRun(row)
}

func (f *fakeRunner) requests() []runner.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]runner.Request(nil), f.reqs...)
}

type fakeAudit struct {
	mu   sync.Mutex
	rows []broker.CredEvent
	err  error
}

func (a *fakeAudit) RecordCred(e broker.CredEvent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return a.err
	}
	a.rows = append(a.rows, e)
	return nil
}

func (a *fakeAudit) events() []broker.CredEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]broker.CredEvent(nil), a.rows...)
}

func hexID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

type rig struct {
	t     *testing.T
	st    *store.Store
	clock *fakeClock
	run   *fakeRunner
	audit *fakeAudit
	app   *catalog.App
	sch   *Scheduler
	// gate, when set, is the whole gate (the live half reads nothing);
	// live and decide, when set, are its two halves (Config.Live, Gate).
	gate   func(store.Instance) (bool, string)
	live   func(store.Instance) apps.Live
	decide Gate
	loc    *time.Location // the host zone, ict unless a test sets it
	hhmm   string         // the time of day addInstance stores, "07:00" unless set
}

func fixtureApp(cron, missed string) *catalog.App {
	return &catalog.App{Name: "cost", Version: "1.0.0", Manifest: &manifest.Manifest{
		App: "cost", Version: "1.0.0", Workspace: "none",
		Schedule: manifest.Schedule{Default: cron, Timezone: "host", Missed: missed},
	}}
}

// newRig opens a store at clock time start, with the weekly fixture app.
func newRig(t *testing.T, missed string, start time.Time) *rig {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	clock := newClock(start)
	st.SetClock(clock.Now)
	r := &rig{t: t, st: st, clock: clock, audit: &fakeAudit{},
		run: &fakeRunner{st: st, clock: clock, started: make(chan runner.Request, 64)},
		app: fixtureApp("0 7 * * 1", missed), loc: ict, hhmm: "07:00"}
	r.sch = r.newScheduler(Config{})
	return r
}

// newScheduler is a scheduler on the rig's store, clock, runner and audit
// (a second one is a CuliBox restart). Fields set in cfg win.
func (r *rig) newScheduler(cfg Config) *Scheduler {
	if cfg.Store == nil {
		cfg.Store = r.st
	}
	if cfg.Runner == nil {
		cfg.Runner = r.run
	}
	if cfg.App == nil {
		cfg.App = func(name string) (*catalog.App, bool) { return r.app, name == r.app.Name }
	}
	if cfg.Audit == nil {
		cfg.Audit = r.audit
	}
	if cfg.Clock == nil {
		cfg.Clock = r.clock
	}
	if cfg.Location == nil {
		cfg.Location = r.loc
	}
	if cfg.Live == nil {
		cfg.Live = func(in store.Instance) apps.Live {
			if r.live == nil {
				return apps.Live{}
			}
			return r.live(in)
		}
	}
	if cfg.Gate == nil {
		cfg.Gate = func(in store.Instance, lv apps.Live) (bool, string) {
			if r.decide != nil {
				return r.decide(in, lv)
			}
			if r.gate == nil {
				return true, ""
			}
			return r.gate(in)
		}
	}
	s := New(cfg)
	r.t.Cleanup(s.Stop)
	return s
}

func (r *rig) addInstance(id, project string, created time.Time) store.Instance {
	r.t.Helper()
	in := store.Instance{ID: id, Project: project, App: "cost", Version: "1.0.0", Enabled: true,
		ConfirmedNeeds: "{}", NeedsHash: "h", ScheduleHHMM: r.hhmm, CreatedAt: created}
	if err := r.st.InsertInstance(in); err != nil {
		r.t.Fatal(err)
	}
	// Approved after its trial (E5), so its runs pass the claim; the rig's
	// gate is open unless a test sets one.
	approveInStore(r.t, r.st, id, permission.Power{Format: permission.ReadFormat}, "0123456789abcdef")
	in, _ = r.st.GetInstance(id)
	return in
}

// runs lists an instance's rows, oldest first.
func (r *rig) runs(id string) []store.Run {
	r.t.Helper()
	rows, err := r.st.ListRuns(id, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows
}

func byClass(rows []store.Run, class string) []store.Run {
	var out []store.Run
	for _, x := range rows {
		if x.State == store.StateSkipped && x.Class == class {
			out = append(out, x)
		}
	}
	return out
}

func notSkipped(rows []store.Run) []store.Run {
	var out []store.Run
	for _, x := range rows {
		if x.State != store.StateSkipped {
			out = append(out, x)
		}
	}
	return out
}

// waitStarted waits for the next run the fake runner claims.
func (r *rig) waitStarted() runner.Request {
	r.t.Helper()
	select {
	case req := <-r.run.started:
		return req
	case <-time.After(5 * time.Second):
		r.t.Fatal("no run started")
	}
	return runner.Request{}
}

// noStart checks no run is claimed for a short while.
func (r *rig) noStart() {
	r.t.Helper()
	select {
	case req := <-r.run.started:
		r.t.Fatalf("unexpected run %+v", req)
	case <-time.After(50 * time.Millisecond):
	}
}

// putInTrial gives the instance a new approval record in trial, for the needs
// it is confirmed with, as a confirm does.
func putInTrial(t *testing.T, st *store.Store, id string, p permission.Power) store.Instance {
	t.Helper()
	in, err := st.GetInstance(id)
	if err != nil {
		t.Fatal(err)
	}
	last, err := st.LatestRequest(id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	rid, err := permission.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRequest(id, last.ID, permission.Void, permission.Request{ID: rid, InstanceID: id, Project: in.Project, App: in.App,
		Mode: permission.Reusable, State: permission.Trial, NeedsHash: in.NeedsHash, Term: permission.TermUntilStopped,
		Power: p, CreatedAt: approvedAt}); err != nil {
		t.Fatal(err)
	}
	return in
}

// approvedAt is before every clock of the tests.
var approvedAt = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

// approveInStore puts it in trial and approves that trial until it is stopped.
func approveInStore(t *testing.T, st *store.Store, id string, p permission.Power, trialRun string) {
	t.Helper()
	in := putInTrial(t, st, id, p)
	if ok, err := st.ApproveTrial(id, in.Version, in.NeedsHash, trialRun, "web", "CuliBox", approvedAt); !ok || err != nil {
		t.Fatalf("ApproveTrial = %v %v", ok, err)
	}
}

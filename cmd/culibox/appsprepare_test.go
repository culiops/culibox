package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/box"
)

// logRec records log lines.
type logRec struct {
	mu    sync.Mutex
	lines []string
}

func (l *logRec) logf(f string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, strings.TrimSpace(fmt.Sprintf(f, a...)))
}

func (l *logRec) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.lines, func(s string) bool { return strings.Contains(s, sub) })
}

// rowsOf is the details of the audit rows of one action.
func (r *recAudit) rowsOf(action string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.rows {
		if e.Action == action {
			out = append(out, e.Detail)
		}
	}
	return out
}

// appsReady, the runner's Ready: a VM this run started is logged; the VM
// restarting for a folder apply refuses the run before its claim (the
// scheduler records the slot as missed, a Run now as not started: never a
// claimed run that then fails); any other failure is logged and the run goes
// on, so the runner's own fences refuse its steps with the reason.
func TestAppsReady(t *testing.T) {
	in := store.Instance{ID: "00000000000000f1", Project: "proj", App: "fixture"}
	for _, c := range []struct {
		name    string
		started bool
		err     error
		refuse  bool
		log     string
	}{
		{name: "ready", log: ""},
		{name: "VM started", started: true, log: "box VM started for an app run of proj/fixture (instance 00000000000000f1)"},
		{name: "VM restarting", err: box.ErrVMRestarting, refuse: true},
		{name: "not ready", err: errors.New("the box VM did not start"), log: "readying the box layer for a run of proj/fixture: the box VM did not start"},
	} {
		var lr logRec
		err := appsReady(func(context.Context) (bool, error) { return c.started, c.err }, nil, lr.logf)(context.Background(), in, "now")
		if u := (*runner.Unready)(nil); c.refuse && !errors.As(err, &u) {
			t.Errorf("%s: no words for a person: %#v", c.name, err)
		}
		if c.refuse != (err != nil) || (c.refuse && !errors.Is(err, box.ErrVMRestarting)) {
			t.Errorf("%s: Ready = %v, refuse %v", c.name, err, c.refuse)
		}
		if c.log == "" && len(lr.lines) != 0 || c.log != "" && !lr.has(c.log) {
			t.Errorf("%s: logged %q, want %q", c.name, lr.lines, c.log)
		}
	}
}

// A run Halt cancelled while its box layer was being readied is refused
// before its claim with the context's error: never a claimed row that then
// crashes. That holds whether the prepare noticed the cancel or finished.
func TestAppsReadyRefusesACancelledRun(t *testing.T) {
	in := store.Instance{ID: "00000000000000f1", Project: "proj", App: "fixture"}
	for _, prepErr := range []error{context.Canceled, nil, errors.New("the box VM did not start")} {
		ctx, cancel := context.WithCancel(context.Background())
		var lr logRec
		err := appsReady(func(context.Context) (bool, error) { cancel(); return false, prepErr }, nil, lr.logf)(ctx, in, "schedule")
		if !errors.Is(err, context.Canceled) {
			t.Errorf("prepare %v, then cancelled: Ready = %v; want context.Canceled", prepErr, err)
		}
	}
}

// macOS: the boot never starts the box VM (D3); a run that would start does,
// through the box layer's Prepare path, and the log says so. A run that is
// refused anyway (an unknown instance, a paused one, a project that is gone)
// does not start it. While the VM restarts for a folder apply, a Run now is
// not started: no run row, a "not started" audit row.
func TestAppsRunStartsTheVM(t *testing.T) {
	d, pj, au := appsTestDeps(t)
	l, fc, _ := darwinLayer(t, false)
	d.layer, d.dataDir = l, l.dataDir
	var lr logRec
	d.logf = lr.logf
	parts := appsWiring(d)
	if parts.run.Ready == nil {
		t.Fatal("the runner has no Ready with a box layer")
	}
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	starts := func() int {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		n := 0
		for _, c := range fc.calls {
			if strings.HasPrefix(c, "start") {
				n++
			}
		}
		return n
	}
	if starts() != 0 {
		t.Fatal("the boot started the box VM")
	}
	// Approved (E5): an instance in trial gets no Run now at the claim.
	in := approveFixture(t, eng, enableFixture(t, eng.Svc))
	ctx := context.Background()
	if _, err := eng.runner.Run(ctx, runner.Request{InstanceID: "00000000000000f1", Trigger: "now"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown instance: %v", err)
	}
	if err := eng.Store.SetPaused(in.ID, apps.PausedBudgetCeiling, "this month's paid-API limit is reached"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.runner.Run(ctx, runner.Request{InstanceID: in.ID, Trigger: "now"}); !errors.Is(err, store.ErrNotRunnable) {
		t.Fatalf("paused: %v", err)
	}
	if _, err := eng.Store.ClearPaused(in.ID, apps.PausedBudgetCeiling); err != nil {
		t.Fatal(err)
	}
	pj.mu.Lock()
	p := pj.projects["proj"]
	delete(pj.projects, "proj")
	pj.mu.Unlock()
	if row, err := eng.runner.Run(ctx, runner.Request{InstanceID: in.ID, Trigger: "now"}); err != nil || row.ID == "" {
		t.Fatalf("project gone: %+v, %v (want a claimed run, refused by its steps)", row, err)
	}
	pj.mu.Lock()
	pj.projects["proj"] = p
	pj.mu.Unlock()
	if n := starts(); n != 0 {
		t.Fatalf("a run that is refused anyway started the box VM (%d start(s))", n)
	}

	// The VM is restarting for a folder apply: the Run now is not started.
	ctl := newLayerVMControl(l, nil)
	ctl.applying.Store(true)
	before, _ := eng.Store.ListRuns(in.ID, 0)
	if err := eng.Sched.RunNow(in.ID, "web"); err != nil {
		t.Fatalf("Run now: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !slices.ContainsFunc(au.rowsOf(apps.ActionRunNow), func(s string) bool { return strings.Contains(s, "not started: the box VM is restarting") }) {
		if time.Now().After(deadline) {
			t.Fatalf("no \"not started\" row for a Run now while the VM restarts: %v", au.rowsOf(apps.ActionRunNow))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if after, _ := eng.Store.ListRuns(in.ID, 0); len(after) != len(before) {
		t.Fatalf("a run was claimed while the VM restarts: %d row(s), %d before", len(after), len(before))
	}
	if n := starts(); n != 0 {
		t.Fatalf("the VM was started during its restart (%d start(s))", n)
	}

	// A run that starts starts the VM, and says so.
	ctl.applying.Store(false)
	if row, err := eng.runner.Run(ctx, runner.Request{InstanceID: in.ID, Trigger: "now"}); row.ID == "" {
		t.Fatalf("Run = %+v, %v; want a claimed run", row, err)
	}
	if starts() != 1 {
		t.Fatalf("the run did not start the box VM; colima calls: %v", fc.calls)
	}
	if !lr.has("box VM started for an app run of proj/fixture (instance " + in.ID + ")") {
		t.Fatalf("no line for the VM start: %q", lr.lines)
	}
}

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/config"
)

// markFile is whether the layer's "stopped by hand" mark is on disk.
func markFile(t *testing.T, l *boxLayer) bool {
	t.Helper()
	_, err := os.Lstat(vmHandStopPath(l.vm.Config()))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// putMark writes the mark as `culibox box stop` leaves it, for a layer whose
// VM folder may not exist yet (a VM not set up).
func putMark(t *testing.T, l *boxLayer) {
	t.Helper()
	p := vmHandStopPath(l.vm.Config())
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("stopped by hand\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// F5: `culibox box stop` marks the box VM as stopped by hand, whether it
// stopped a running VM, forced one, or found it already stopped (the person
// still asked for it off). A stop it refused (boxes running) marks nothing.
// The mark lives under the data root, next to the VM's own files.
func TestBoxStopMarksTheVMStoppedByHand(t *testing.T) {
	ctx := context.Background()
	t.Run("stopped", func(t *testing.T) {
		// The data root as given is a symlink, the way /tmp is on macOS
		// (/private/tmp): the VM's files sit under the resolved root (#462).
		real := shortRoot(t)
		root := real + "-ln"
		if err := os.Symlink(real, root); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(root) })
		l, fc, d := darwinLayerAt(t, root, false)
		fc.running = true
		d.set(t, "ps", "")
		if rc, out := runVM(t, l, cliArgs{Sub: "stop"}); rc != 0 || !fc.called("stop") {
			t.Fatalf("stop = %d:\n%s", rc, out)
		}
		if !markFile(t, l) || !l.vmStoppedByHand() || !l.vmOffByHand(ctx) {
			t.Fatal("box stop left no stopped-by-hand mark")
		}
		// The VM spells its root symlink-resolved (boxvm.NewVM), so the mark is
		// checked against the data root resolved the same way.
		dataRoot, err := filepath.EvalSymlinks(l.dataDir)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(vmHandStopPath(l.vm.Config()), dataRoot+string(filepath.Separator)) {
			t.Fatalf("the mark %s is not under the data root %s", vmHandStopPath(l.vm.Config()), dataRoot)
		}
	})
	t.Run("forced", func(t *testing.T) {
		l, fc, d := darwinLayer(t, false)
		fc.running = true
		d.set(t, "ps", "ab-box-1\trunning\t/Users/a/p\t2026-10-15 10:00:00 +0000 UTC\n")
		if rc, out := runVM(t, l, cliArgs{Sub: "stop"}); rc != 1 {
			t.Fatalf("stop with a running box = %d:\n%s", rc, out)
		}
		if markFile(t, l) {
			t.Fatal("a refused stop marked the VM stopped by hand")
		}
		if rc, out := runVM(t, l, cliArgs{Sub: "stop", Force: true}); rc != 0 {
			t.Fatalf("forced stop = %d:\n%s", rc, out)
		}
		if !markFile(t, l) {
			t.Fatal("a forced stop left no mark")
		}
	})
	t.Run("already stopped", func(t *testing.T) {
		l, fc, _ := darwinLayer(t, false)
		if rc, out := runVM(t, l, cliArgs{Sub: "stop"}); rc != 0 || fc.called("stop") {
			t.Fatalf("stop of a stopped VM = %d:\n%s", rc, out)
		}
		if !markFile(t, l) {
			t.Fatal("box stop of a stopped VM left no mark")
		}
	})
}

// The mark is cleared when the person starts the VM by any means: a boxed
// session's spawn that starts it, `box setup`, and a folder apply (which
// starts it again). An app run that starts it (Run now, Run trial) leaves the
// mark: that is not the person starting the VM.
func TestHandStopMarkClearedWhenThePersonStartsTheVM(t *testing.T) {
	ctx := context.Background()
	t.Run("boxed spawn", func(t *testing.T) {
		l, fc, _ := darwinLayer(t, false)
		putMark(t, l)
		_ = l.prepare(ctx) // the image check may refuse; the VM started
		if !fc.called("start") {
			t.Fatalf("the spawn did not start the VM: %v", fc.calls)
		}
		if markFile(t, l) {
			t.Fatal("a boxed spawn started the VM and the mark stayed")
		}
	})
	t.Run("spawn with the VM already up", func(t *testing.T) {
		l, fc, _ := darwinLayer(t, false)
		fc.running = true
		putMark(t, l)
		_ = l.prepare(ctx)
		if !markFile(t, l) {
			t.Fatal("a spawn that started nothing cleared the mark")
		}
	})
	t.Run("box setup", func(t *testing.T) {
		l, _, _ := readySetup(t, "default")
		putMark(t, l)
		if rc, out := runVM(t, l, cliArgs{Sub: "setup"}); rc != 0 {
			t.Fatalf("setup = %d:\n%s", rc, out)
		}
		if markFile(t, l) {
			t.Fatal("box setup started the VM and the mark stayed")
		}
	})
	t.Run("folder apply", func(t *testing.T) {
		l, fc, _ := pendingLayer(t)
		fc.running = false
		putMark(t, l)
		a := shareArgs("apply", "")
		a.Force = true
		if rc, out := runVM(t, l, a); rc != 0 || !fc.called("start") {
			t.Fatalf("forced apply = %d:\n%s", rc, out)
		}
		if markFile(t, l) {
			t.Fatal("a folder apply started the VM and the mark stayed")
		}
	})
	t.Run("app run", func(t *testing.T) {
		l, fc, _ := darwinLayer(t, false)
		putMark(t, l)
		if started, _ := l.appsPrepare(ctx); !started || !fc.called("start") {
			t.Fatalf("the app run did not start the VM: %v", fc.calls)
		}
		if !markFile(t, l) {
			t.Fatal("an app run that started the VM cleared the mark")
		}
	})
}

// Linux has no box VM: there is nothing to mark, and nothing is ever off by
// hand. The same code runs; only the layer's missing VM makes it a no-op.
func TestHandStopIsANoOpWithoutAVM(t *testing.T) {
	root := t.TempDir()
	l, err := newBoxLayer(config.Config{DockerBin: "/bin/sh"}, root, t.TempDir(), "linux", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.setVMStoppedByHand(true); err != nil {
		t.Fatal(err)
	}
	if l.vmStoppedByHand() || l.vmOffByHand(context.Background()) {
		t.Fatal("a layer with no VM reads as stopped by hand")
	}
	ents, _ := os.ReadDir(root)
	if len(ents) != 0 {
		t.Fatalf("the mark wrote into the data root of a layer with no VM: %v", ents)
	}
}

// vmOffByHand is what a scheduled run and the card ask: the mark is set AND
// the VM is down. A VM that runs (Run now started it; the mark stays) is not
// off; a VM that is down with no mark (a reboot, never started) is not off by
// hand.
func TestVMOffByHandNeedsTheMarkAndAStoppedVM(t *testing.T) {
	ctx := context.Background()
	l, fc, _ := darwinLayer(t, false)
	if l.vmOffByHand(ctx) {
		t.Fatal("down with no mark reads as off by hand")
	}
	putMark(t, l)
	if !l.vmOffByHand(ctx) {
		t.Fatal("marked and down does not read as off by hand")
	}
	fc.running = true
	if l.vmOffByHand(ctx) {
		t.Fatal("a running VM reads as off by hand")
	}
}

// appsReady (F5): a scheduled run (schedule, catch_up) of a VM off by hand is
// refused with runner.ErrVMOff and the VM is not started (prepare is never
// called); Run now and Run trial still start it, and the log says the mark
// stays. No mark: every trigger prepares as before.
func TestAppsReadyLeavesAHandStoppedVMOffForScheduledRuns(t *testing.T) {
	in := store.Instance{ID: "00000000000000f1", Project: "proj", App: "fixture"}
	for _, c := range []struct {
		trigger string
		off     bool
		refuse  bool
		log     string
	}{
		{trigger: "schedule", off: true, refuse: true, log: "box VM was stopped by hand"},
		{trigger: "catch_up", off: true, refuse: true, log: "box VM was stopped by hand"},
		{trigger: "now", off: true, log: "box VM started for a Run now of proj/fixture (instance 00000000000000f1); it was stopped by hand"},
		{trigger: "trial", off: true, log: "box VM started for a Run trial of proj/fixture (instance 00000000000000f1); it was stopped by hand"},
		{trigger: "schedule", log: "box VM started for an app run of proj/fixture"},
		{trigger: "now", log: "box VM started for an app run of proj/fixture"},
	} {
		var lr logRec
		prepared := 0
		prepare := func(context.Context) (bool, error) { prepared++; return true, nil }
		off := func(context.Context) bool { return c.off }
		err := appsReady(prepare, off, lr.logf)(context.Background(), in, c.trigger)
		if c.refuse {
			if !errors.Is(err, runner.ErrVMOff) || prepared != 0 {
				t.Errorf("%s, off %v: Ready = %v, prepared %d; want ErrVMOff and no prepare", c.trigger, c.off, err, prepared)
			}
		} else if err != nil || prepared != 1 {
			t.Errorf("%s, off %v: Ready = %v, prepared %d; want the VM readied", c.trigger, c.off, err, prepared)
		}
		if !lr.has(c.log) {
			t.Errorf("%s, off %v: logged %q, want %q", c.trigger, c.off, lr.lines, c.log)
		}
	}
}

// The engine end to end on a darwin layer over the fakes (F5): with the VM
// stopped by hand a scheduled run claims nothing and starts nothing, and the
// engine says the VM is off for the card; a Run now starts it and the mark
// stays; with no mark a VM that is down (a reboot) is started by a scheduled
// run.
func TestAppsScheduledRunLeavesAHandStoppedVMOff(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	l, fc, _ := darwinLayer(t, false)
	d.layer, d.dataDir = l, l.dataDir
	var lr logRec
	d.logf = lr.logf
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	in := approveFixture(t, eng.Store, enableFixture(t, eng.Svc))
	ctx := context.Background()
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

	if eng.VMOffByHand(ctx) {
		t.Fatal("no mark: the engine says the VM is off by hand")
	}
	putMark(t, l)
	if !eng.VMOffByHand(ctx) {
		t.Fatal("marked and down: the engine does not say the VM is off by hand")
	}
	for _, trig := range []string{"schedule", "catch_up"} {
		row, err := eng.runner.Run(ctx, runner.Request{InstanceID: in.ID, Trigger: trig, Slot: time.Now()})
		if !errors.Is(err, runner.ErrVMOff) || row.ID != "" {
			t.Fatalf("%s with the VM off by hand: %+v, %v; want ErrVMOff before the claim", trig, row, err)
		}
	}
	if rows, _ := eng.Store.ListRuns(in.ID, 0); len(rows) != 0 || starts() != 0 {
		t.Fatalf("rows %+v, %d start(s); want none", rows, starts())
	}

	// Run now: the person pressed the button, so the VM starts; the mark stays.
	if row, err := eng.runner.Run(ctx, runner.Request{InstanceID: in.ID, Trigger: "now"}); row.ID == "" {
		t.Fatalf("Run now: %+v, %v; want a claimed run", row, err)
	}
	if starts() != 1 || !markFile(t, l) {
		t.Fatalf("Run now: %d start(s), mark %v; want the VM started and the mark kept", starts(), markFile(t, l))
	}
	if !lr.has("it was stopped by hand") {
		t.Fatalf("no line for the Run now start of a hand-stopped VM: %q", lr.lines)
	}
	if eng.VMOffByHand(ctx) {
		t.Fatal("the VM runs: the engine says it is off")
	}

	// A VM down for another reason (a reboot), with no mark: started.
	fc.mu.Lock()
	fc.running = false
	fc.mu.Unlock()
	if err := l.setVMStoppedByHand(false); err != nil {
		t.Fatal(err)
	}
	if row, err := eng.runner.Run(ctx, runner.Request{InstanceID: in.ID, Trigger: "schedule", Slot: time.Now()}); row.ID == "" {
		t.Fatalf("scheduled run with the VM down after a reboot: %+v, %v; want a claimed run", row, err)
	}
	if starts() != 2 {
		t.Fatalf("the scheduled run did not start a VM that was down for another reason: %d start(s)", starts())
	}
}

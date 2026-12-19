package main

import (
	"slices"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/session"
)

// A folder apply restarts the box VM, which ends a running app step (a paid
// step is charged its whole remaining cap). The folder page and the apply's
// confirm and audit row name what ends from RunningBoxed (vmsharesvc View,
// vmShareSvc.Apply), so it names the running app runs too, apart from the
// sessions: "app step <project>/<app>/<step>", or "app run <project>/<app>"
// between two steps; a store it cannot read is named too. Once the engine
// has stopped it names none.
func TestVMApplyNamesRunningAppSteps(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	l, fc, _ := darwinLayer(t, false)
	fc.running = true
	d.layer, d.dataDir = l, l.dataDir
	eng := startApps(d)
	ctl := newLayerVMControl(l, func() []session.Info {
		return []session.Info{{Name: "infra", Runtime: "box"}, {Name: "host", Runtime: "host"}}
	})
	if got := ctl.RunningBoxed(); !slices.Equal(got, []string{"infra"}) {
		t.Fatalf("no app run: RunningBoxed = %v", got)
	}
	in := approveFixture(t, eng.Store, enableFixture(t, eng.Svc))
	now := time.Now()
	if err := eng.Store.InsertRun(store.Run{ID: "aaaaaaaaaaaaaab1", InstanceID: in.ID, Trigger: "now", State: store.StateRunning,
		AppVersion: "1.0.0", NeedsHash: in.NeedsHash, CreatedAt: now, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if got := ctl.RunningBoxed(); !slices.Equal(got, []string{"infra", "app run proj/fixture"}) {
		t.Fatalf("between steps: RunningBoxed = %v", got)
	}
	for _, st := range []store.Step{
		{RunID: "aaaaaaaaaaaaaab1", Step: "migrate", Attempt: 1, State: store.StateSucceeded, StartedAt: now, EndedAt: now},
		{RunID: "aaaaaaaaaaaaaab1", Step: "collect", Attempt: 1, State: store.StateRunning, StartedAt: now},
	} {
		if err := eng.Store.InsertStep(st); err != nil {
			t.Fatal(err)
		}
	}
	if got := ctl.RunningBoxed(); !slices.Equal(got, []string{"infra", "app step proj/fixture/collect"}) {
		t.Fatalf("in a step: RunningBoxed = %v", got)
	}
	// A store that cannot be read is named, never taken for "nothing runs".
	_ = eng.Store.Close()
	if got := ctl.RunningBoxed(); !slices.Equal(got, []string{"infra", "app runs (the apps store cannot be read)"}) {
		t.Fatalf("store unreadable: RunningBoxed = %v", got)
	}
	eng.Begin()
	eng.Wait(5 * time.Second)
	if got := ctl.RunningBoxed(); !slices.Equal(got, []string{"infra"}) {
		t.Fatalf("after the engine stopped: RunningBoxed = %v", got)
	}
}

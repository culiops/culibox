package schedule

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
)

// haltRunner refuses each run, before its claim, with the error of a context
// Halt cancelled while the box layer was being readied (cmd/culibox
// appsReady): it waits for the cancel, then returns ctx.Err() and no row.
type haltRunner struct{ started chan runner.Request }

func (h haltRunner) Run(ctx context.Context, req runner.Request) (store.Run, error) {
	h.started <- req
	<-ctx.Done()
	return store.Run{}, ctx.Err()
}

// A run that Halt cancelled before its claim has no row: a scheduled slot is
// recorded missed because CuliBox stopped, and a Run now's second audit row
// says CuliBox stopped, not "context canceled".
func TestRunCancelledBeforeItsClaimSaysCuliBoxStopped(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	other := r.addInstance("aaaaaaaaaaaaaaa2", "p2", mon7.Add(-24*time.Hour))
	hr := haltRunner{started: make(chan runner.Request, 4)}
	s := r.newScheduler(Config{Runner: hr})
	s.tick() // both slots of mon7, on time
	<-hr.started
	<-hr.started
	s.Stop()
	for _, id := range []string{in.ID, other.ID} {
		rows := r.runs(id)
		if len(rows) != 1 || rows[0].Class != store.ClassSkippedMissed || rows[0].Reason != reasonStoppedStarting {
			t.Fatalf("rows of %s %+v; want one skipped_missed %q", id, rows, reasonStoppedStarting)
		}
	}

	r2 := newRig(t, "catch_up_once", mon7.Add(time.Hour))
	a := r2.addInstance("aaaaaaaaaaaaaaa3", "p3", mon7.Add(-24*time.Hour))
	hr2 := haltRunner{started: make(chan runner.Request, 4)}
	s2 := r2.newScheduler(Config{Runner: hr2})
	if err := s2.RunNow(a.ID, "web"); err != nil {
		t.Fatal(err)
	}
	<-hr2.started
	s2.Stop()
	ev := r2.audit.events()
	last := ev[len(ev)-1]
	if last.Action != apps.ActionRunNow || !strings.HasPrefix(last.Detail, "not started: ") || !strings.Contains(last.Detail, "CuliBox stopped") || strings.Contains(last.Detail, "context canceled") {
		t.Fatalf("audit %+v; want a \"not started\" row saying CuliBox stopped", ev)
	}
}

// F5: the person stopped the box VM by hand, so the runner refuses a
// scheduled run before its claim (runner.ErrVMOff) and the VM is not
// started. The slot gets one skipped row that says so, and the next look does
// not try that slot again.
func TestScheduledSlotSkippedWhileTheVMIsOffByHand(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.run.err = fmt.Errorf("the box VM: %w", runner.ErrVMOff)
	r.sch.tick()
	r.sch.runWG.Wait()
	rows := r.runs(in.ID)
	if len(rows) != 1 {
		t.Fatalf("rows %+v; want one skipped row", rows)
	}
	got := rows[0]
	if got.State != store.StateSkipped || got.Class != store.ClassSkippedVMOff || got.Trigger != TriggerSchedule ||
		!got.Slot.Equal(mon7) || !strings.HasPrefix(got.Reason, "box VM is off") {
		t.Fatalf("row %+v; want skipped/%s for the slot, reason \"box VM is off…\"", got, store.ClassSkippedVMOff)
	}
	r.sch.tick()
	r.sch.runWG.Wait()
	if n := len(r.run.requests()); n != 1 || len(r.runs(in.ID)) != 1 {
		t.Fatalf("the slot was tried again: %d request(s), rows %+v", n, r.runs(in.ID))
	}
}

// A catch_up run refused because the VM is off by hand gets its own row (the
// missed slot already has its skipped_missed row): the card shows why the
// catch-up did not run.
func TestCatchUpSkippedWhileTheVMIsOffByHand(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(2*time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.run.err = runner.ErrVMOff
	r.sch.tick()
	r.sch.runWG.Wait()
	if req := r.run.requests(); len(req) != 1 || req[0].Trigger != TriggerCatchUp {
		t.Fatalf("requests %+v; want one catch_up", req)
	}
	rows := r.runs(in.ID)
	missed, off := byClass(rows, store.ClassSkippedMissed), byClass(rows, store.ClassSkippedVMOff)
	if len(rows) != 2 || len(missed) != 1 || len(off) != 1 || off[0].Trigger != TriggerCatchUp || !off[0].Slot.Equal(mon7) ||
		!strings.HasPrefix(off[0].Reason, "box VM is off") {
		t.Fatalf("rows %+v; want the missed row and one catch_up skipped_vm_off row", rows)
	}
}

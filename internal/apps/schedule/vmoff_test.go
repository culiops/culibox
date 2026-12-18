package schedule

import (
	"context"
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

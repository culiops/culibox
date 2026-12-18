package schedule

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/store"
)

// the runner's own words for a month at its ceiling (runner.runCode).
const ceilingReason = "this month's paid-API limit is reached"

// Spec §5.2 "never silent": an app paused at the month's ceiling runs nothing,
// and says so each way it is asked: a slot records a skipped_paused row with
// the reason, a slot the runner turns away after the scheduler looked records
// the same row, and Run now is refused with an audited row. Raising the
// ceiling (which clears the pause) is the only thing that lets the next slot run.
func TestRunRefusedWhenMonthAtCeiling(t *testing.T) {
	t.Run("a slot is recorded", func(t *testing.T) {
		r := newRig(t, "catch_up_once", mon7.Add(time.Hour))
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
		r.st.SetPaused(in.ID, apps.PausedBudgetCeiling, ceilingReason)
		r.sch.tick()
		r.noStart()
		rows := r.runs(in.ID)
		got := byClass(rows, store.ClassSkippedPaused)
		if len(rows) != 1 || len(got) != 1 || !got[0].Slot.Equal(mon7) || !strings.Contains(got[0].Reason, ceilingReason) {
			t.Fatalf("rows %+v; want one skipped_paused for the slot, saying why", rows)
		}
	})

	t.Run("a slot the runner turns away is recorded", func(t *testing.T) {
		r := newRig(t, "catch_up_once", mon7) // on time: a schedule run, not a catch-up
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
		// The instance is not paused when the scheduler looks; the pause lands
		// (a run that just reached the ceiling) before the runner's claim.
		r.gate = func(store.Instance) (bool, string) {
			r.st.SetPaused(in.ID, apps.PausedBudgetCeiling, ceilingReason)
			return true, ""
		}
		r.run.err = store.ErrNotRunnable
		r.sch.tick()
		r.sch.runWG.Wait()
		rows := r.runs(in.ID)
		got := byClass(rows, store.ClassSkippedPaused)
		if len(rows) != 1 || len(got) != 1 || !got[0].Slot.Equal(mon7) || !strings.Contains(got[0].Reason, ceilingReason) {
			t.Fatalf("rows %+v; want one skipped_paused for the slot, saying why", rows)
		}
	})

	t.Run("Run now is refused and audited", func(t *testing.T) {
		r := newRig(t, "catch_up_once", mon7.Add(time.Hour))
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
		r.st.SetPaused(in.ID, apps.PausedBudgetCeiling, ceilingReason)
		err := r.sch.RunNow(in.ID, "web")
		var ref *Refused
		if !errors.As(err, &ref) || !strings.Contains(ref.Reason, ceilingReason) {
			t.Fatalf("run now: %v; want a refusal that says why", err)
		}
		ev := r.audit.events()
		if len(ev) != 1 || ev[0].Action != apps.ActionRunNow || ev[0].Name != "p/cost" || ev[0].Actor != "web" ||
			!strings.HasPrefix(ev[0].Detail, "refused: ") || !strings.Contains(ev[0].Detail, ceilingReason) {
			t.Fatalf("audit %+v; want one refused app_run_now row with the reason", ev)
		}
		r.noStart()
	})

	t.Run("raising the ceiling is what lets the next slot run", func(t *testing.T) {
		r := newRig(t, "catch_up_once", mon7.Add(time.Hour))
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
		r.st.SetPaused(in.ID, apps.PausedBudgetCeiling, ceilingReason)
		r.sch.tick()
		r.noStart()
		if _, err := r.st.ClearPaused(in.ID, apps.PausedBudgetCeiling); err != nil {
			t.Fatal(err)
		}
		r.clock.set(mon7.Add(week + time.Minute))
		r.sch.tick()
		if req := r.waitStarted(); !req.Slot.Equal(mon7.Add(week)) {
			t.Fatalf("request %+v; want next week's slot", req)
		}
		r.sch.runWG.Wait()
	})
}

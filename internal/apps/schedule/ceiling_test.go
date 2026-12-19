package schedule

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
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

// ceilingInstance is an instance of the rig whose confirmed needs carry a paid
// source of $5 a month at 1 cent a request, December's ledger at that ceiling,
// and a budget_ceiling pause (the runner's, set in December).
func (r *rig) ceilingInstance(kind string) store.Instance {
	r.t.Helper()
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	needs, err := json.Marshal(&manifest.Manifest{App: "cost", Version: "1.0.0", Sources: map[string]manifest.Source{
		"demo": {PaidAPI: &manifest.PaidAPI{Name: "Demo API", USDPerRequest: 0.01, PerRunRequests: 20, PerMonthUSD: 5, BackfillRequests: 100}}}})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.SetConfirmed(in.ID, store.Confirmed{Version: "1.0.0", ConfirmedNeeds: string(needs), NeedsHash: "h", SourcesOn: `["demo"]`}); err != nil {
		r.t.Fatal(err)
	}
	r.st.AddLedger(in.ID, "2026-12", "demo", 500, 5)
	r.st.SetPaused(in.ID, kind, ceilingReason)
	got, _ := r.st.GetInstance(in.ID)
	return got
}

// withResume is a scheduler that ends a budget_ceiling pause in a new month,
// through the service, as cmd/culibox wires it.
func (r *rig) withResume() *Scheduler {
	svc := apps.New(apps.Config{Store: r.st, Audit: r.audit})
	return r.newScheduler(Config{Resume: svc.ResumeIfNewMonth})
}

var jan4 = time.Date(2027, 1, 4, 7, 0, 0, 0, ict) // the first Monday slot of January

// The ceiling is the month's: December's slots after it was reached are
// recorded as skipped_paused, and the first slot of January runs, with the
// resume audited.
func TestNewMonthEndsTheCeilingPause(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(7*24*time.Hour+time.Minute))
	in := r.ceilingInstance(apps.PausedBudgetCeiling)
	r.sch = r.withResume()
	for _, d := range []int{14, 21, 28} {
		r.clock.set(time.Date(2026, 12, d, 7, 1, 0, 0, ict))
		r.sch.tick()
		r.noStart()
	}
	if got := byClass(r.runs(in.ID), store.ClassSkippedPaused); len(got) != 4 {
		t.Fatalf("December rows %+v; want a skipped_paused for each of Dec 7, 14, 21 and 28", r.runs(in.ID))
	}
	if len(r.audit.events()) != 0 {
		t.Fatalf("audit %+v in December", r.audit.events())
	}
	r.clock.set(jan4.Add(time.Minute))
	r.sch.tick()
	if req := r.waitStarted(); req.Trigger != TriggerSchedule || !req.Slot.Equal(jan4) {
		t.Fatalf("request %+v; want the Jan 4 slot", req)
	}
	r.sch.runWG.Wait()
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "" {
		t.Fatalf("still paused: %+v", got)
	}
	ev := r.audit.events()
	if len(ev) != 1 || ev[0].Action != apps.ActionResumed || ev[0].Detail != "a new month started" || ev[0].Name != "p/cost" {
		t.Fatalf("audit %+v; want one app_resumed", ev)
	}
}

// Run now in a new month goes through; in the month of the ceiling it does not.
func TestRunNowAfterANewMonth(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(time.Hour))
	in := r.ceilingInstance(apps.PausedBudgetCeiling)
	s := r.withResume()
	var ref *Refused
	if err := s.RunNow(in.ID, "web"); !errors.As(err, &ref) || !strings.Contains(ref.Reason, ceilingReason) {
		t.Fatalf("December: %v; want a refusal that says why", err)
	}
	r.clock.set(jan4.Add(time.Hour))
	if err := s.RunNow(in.ID, "web"); err != nil {
		t.Fatalf("January: %v", err)
	}
	if req := r.waitStarted(); req.Trigger != TriggerNow {
		t.Fatalf("request %+v", req)
	}
	s.runWG.Wait()
	var acts []string
	for _, e := range r.audit.events() {
		acts = append(acts, e.Action)
	}
	if want := []string{apps.ActionRunNow, apps.ActionResumed, apps.ActionRunNow}; !slices.Equal(acts, want) {
		t.Fatalf("audit %v; want %v", acts, want)
	}
}

// No other pause is the month's: a reconfirm waits for the person, in any month.
func TestNewMonthLeavesOtherPausesAlone(t *testing.T) {
	r := newRig(t, "catch_up_once", jan4.Add(time.Minute))
	in := r.ceilingInstance(apps.PausedNeedReconfirm)
	s := r.withResume()
	s.tick()
	r.noStart()
	if got := byClass(r.runs(in.ID), store.ClassSkippedReconf); len(got) == 0 {
		t.Fatalf("rows %+v; want skipped_reconfirm", r.runs(in.ID))
	}
	var ref *Refused
	if err := s.RunNow(in.ID, "web"); !errors.As(err, &ref) {
		t.Fatalf("run now: %v", err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != apps.PausedNeedReconfirm {
		t.Fatalf("pause %q", got.Paused)
	}
	for _, e := range r.audit.events() {
		if e.Action == apps.ActionResumed {
			t.Fatalf("audit %+v", e)
		}
	}
}

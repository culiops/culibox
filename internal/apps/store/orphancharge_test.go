package store

import (
	"math"
	"reflect"
	"testing"
	"time"
)

// dec17 is a step start in December 2026; the orphan sweep runs in January,
// so a charge must go to the month the step started in, as settlePaid's does.
var (
	dec17 = time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	jan2  = time.Date(2027, 1, 2, 8, 0, 0, 0, time.Local)
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// ledgerRow reads one ledger row: requests and usd, and whether it exists.
func ledgerRow(t *testing.T, s *Store, instance, month, source string, trial bool) (int, float64, bool) {
	t.Helper()
	var n int
	var usd float64
	err := s.db.QueryRow(`SELECT requests, usd FROM ledger WHERE instance_id = ? AND month = ? AND source = ? AND trial = ?`,
		instance, month, source, b2i(trial)).Scan(&n, &usd)
	if err != nil {
		return 0, 0, false
	}
	return n, usd, true
}

// A step's paid caps (each source's cap and price, and whether the run is a
// trial) are written with the step row and read back; ListSteps on a step
// with no paid source has none.
func TestStepPaidCapsRoundTrip(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "r1", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	caps := &PaidCaps{Trial: true, Sources: []PaidCap{{Source: "ce", Cap: 20, USDPerRequest: 0.01}}}
	if err := s.InsertStep(Step{RunID: "r1", Step: "collect", Attempt: 1, State: StateRunning, PaidCaps: caps}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertStep(Step{RunID: "r1", Step: "think", Attempt: 1, State: StateRunning}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListSteps("r1")
	if err != nil || len(got) != 2 {
		t.Fatalf("ListSteps = %+v %v", got, err)
	}
	if got[0].PaidCaps == nil || !reflect.DeepEqual(*got[0].PaidCaps, *caps) {
		t.Errorf("paid caps read back %+v, want %+v", got[0].PaidCaps, caps)
	}
	if got[1].PaidCaps != nil {
		t.Errorf("a step with no paid source reads back caps %+v", got[1].PaidCaps)
	}
}

// Slice E review I1 (R14: a crash must not undercount the ceiling): a paid
// step a stopped CuliBox left running is charged its whole cap at the next
// start, in the sweep's own transaction, to the month it started in. A
// source with a cap of 0 never started, so it makes no row; a step that ended
// before the crash is not charged again. The charge of an approved run counts
// as paid for (the backfill is used up), as settlePaid's does.
func TestOrphanPaidStepCharged(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "orphan", InstanceID: "i1", Trigger: "schedule", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	ended := &PaidCaps{Sources: []PaidCap{{Source: "ce", Cap: 7, USDPerRequest: 0.01}}}
	s.InsertStep(Step{RunID: "orphan", Step: "one", Attempt: 1, State: StateSucceeded, StartedAt: dec17, PaidCaps: ended})
	running := &PaidCaps{Sources: []PaidCap{
		{Source: "ce", Cap: 50, USDPerRequest: 0.01},
		{Source: "lens", Cap: 0, USDPerRequest: 0.05},
	}}
	s.InsertStep(Step{RunID: "orphan", Step: "two", Attempt: 1, State: StateRunning, StartedAt: dec17, PaidCaps: running})

	n, err := s.MarkOrphansCrashed(jan2)
	if err != nil || n != 1 {
		t.Fatalf("MarkOrphansCrashed = %d %v, want 1", n, err)
	}
	if req, usd, ok := ledgerRow(t, s, "i1", "2026-12", "ce", false); !ok || req != 50 || !near(usd, 0.50) {
		t.Fatalf("ce ledger = %d %v %v, want 50 requests, $0.50 in 2026-12", req, usd, ok)
	}
	if usd, _ := s.MonthUSD("i1", "2026-12"); !near(usd, 0.50) {
		t.Fatalf("MonthUSD = %v, want the orphan's whole cap 0.50", usd)
	}
	if _, _, ok := ledgerRow(t, s, "i1", "2026-12", "lens", false); ok {
		t.Fatal("a source with cap 0 (never started) got a ledger row")
	}
	if usd, _ := s.MonthUSD("i1", "2027-01"); usd != 0 {
		t.Fatalf("charged to the sweep's month: %v", usd)
	}
	if ok, _ := s.HasLedger("i1", "ce"); !ok {
		t.Fatal("the orphan's charge does not use up the backfill")
	}
	// A second start finds nothing left to charge.
	if n, err := s.MarkOrphansCrashed(jan2); err != nil || n != 0 {
		t.Fatalf("second sweep = %d %v", n, err)
	}
	if usd, _ := s.MonthUSD("i1", "2026-12"); !near(usd, 0.50) {
		t.Fatalf("MonthUSD after a second sweep = %v, want still 0.50", usd)
	}
}

// A trial's orphaned paid step is charged to the trial ledger: it counts
// toward the month, never toward the backfill (plan §8 A2).
func TestOrphanTrialStepChargesTheTrialLedger(t *testing.T) {
	s, _ := openTemp(t)
	insertTrial(t, s, inst("i1", "p", "a"))
	if err := s.InsertRun(Run{ID: "trial", InstanceID: "i1", Trigger: TriggerTrial, State: StateRunning, AppVersion: "1", NeedsHash: "h1"}); err != nil {
		t.Fatal(err)
	}
	caps := &PaidCaps{Trial: true, Sources: []PaidCap{{Source: "ce", Cap: 20, USDPerRequest: 0.01}}}
	s.InsertStep(Step{RunID: "trial", Step: "collect", Attempt: 1, State: StateRunning, StartedAt: dec17, PaidCaps: caps})
	if _, err := s.MarkOrphansCrashed(jan2); err != nil {
		t.Fatal(err)
	}
	if req, usd, ok := ledgerRow(t, s, "i1", "2026-12", "ce", true); !ok || req != 20 || !near(usd, 0.20) {
		t.Fatalf("trial ledger = %d %v %v, want 20, 0.20", req, usd, ok)
	}
	if _, _, ok := ledgerRow(t, s, "i1", "2026-12", "ce", false); ok {
		t.Fatal("a trial's orphan charged the normal ledger")
	}
	if ok, _ := s.HasLedger("i1", "ce"); ok {
		t.Fatal("a trial's orphan charge used up the backfill")
	}
	if usd, _ := s.MonthUSD("i1", "2026-12"); !near(usd, 0.20) {
		t.Fatalf("MonthUSD = %v, want 0.20", usd)
	}
}

// A running step with no start time (it cannot happen through the runner) is
// charged to the sweep's month rather than not at all.
func TestOrphanPaidStepWithNoStartUsesTheSweepMonth(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "orphan", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	s.InsertStep(Step{RunID: "orphan", Step: "two", Attempt: 1, State: StateRunning,
		PaidCaps: &PaidCaps{Sources: []PaidCap{{Source: "ce", Cap: 5, USDPerRequest: 0.01}}}})
	if _, err := s.MarkOrphansCrashed(jan2); err != nil {
		t.Fatal(err)
	}
	if usd, _ := s.MonthUSD("i1", "2027-01"); !near(usd, 0.05) {
		t.Fatalf("MonthUSD(2027-01) = %v, want 0.05", usd)
	}
}

// ChargeStep is the runner's settle: the step's charges go to the ledger (the
// trial ledger for a trial) and its caps are marked settled in the same
// transaction, so a crash after it is never charged a second time by the
// boot sweep. A settle with no charge (the step reported 0) settles too.
func TestChargeStepSettlesTheCaps(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "r1", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	caps := &PaidCaps{Sources: []PaidCap{{Source: "ce", Cap: 50, USDPerRequest: 0.01}}}
	s.InsertStep(Step{RunID: "r1", Step: "a", Attempt: 1, State: StateRunning, StartedAt: dec17, PaidCaps: caps})
	s.InsertStep(Step{RunID: "r1", Step: "b", Attempt: 1, State: StateRunning, StartedAt: dec17, PaidCaps: caps})
	if err := s.ChargeStep("r1", "a", 1, "i1", "2026-12", false, []Charge{{Source: "ce", Requests: 3, USD: 0.03}}); err != nil {
		t.Fatal(err)
	}
	if err := s.ChargeStep("r1", "b", 1, "i1", "2026-12", false, nil); err != nil {
		t.Fatal(err)
	}
	steps, _ := s.ListSteps("r1")
	for _, st := range steps {
		if st.PaidCaps != nil {
			t.Errorf("step %s still has caps after its settle: %+v", st.Step, st.PaidCaps)
		}
	}
	if usd, _ := s.MonthUSD("i1", "2026-12"); !near(usd, 0.03) {
		t.Fatalf("MonthUSD after the settle = %v, want 0.03", usd)
	}
	// CuliBox dies before the step rows are ended: nothing more is charged.
	if _, err := s.MarkOrphansCrashed(jan2); err != nil {
		t.Fatal(err)
	}
	if usd, _ := s.MonthUSD("i1", "2026-12"); !near(usd, 0.03) {
		t.Fatalf("MonthUSD after the sweep = %v, want still 0.03", usd)
	}
	// A trial settle goes to the trial ledger.
	s.InsertStep(Step{RunID: "r1", Step: "c", Attempt: 1, State: StateRunning, PaidCaps: caps})
	if err := s.ChargeStep("r1", "c", 1, "i1", "2026-12", true, []Charge{{Source: "ce", Requests: 2, USD: 0.02}}); err != nil {
		t.Fatal(err)
	}
	if req, _, ok := ledgerRow(t, s, "i1", "2026-12", "ce", true); !ok || req != 2 {
		t.Fatalf("trial ledger = %d %v", req, ok)
	}
	if err := s.ChargeStep("r1", "nope", 1, "i1", "2026-12", false, nil); err == nil {
		t.Fatal("ChargeStep on an unknown step = nil")
	}
}

// Only a running step of a running run is an orphan: a step row left running
// in a run that already ended is not charged by the sweep.
func TestOrphanChargeOnlyForRunningRuns(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "done", InstanceID: "i1", Trigger: "now", State: StateSucceeded, AppVersion: "1", NeedsHash: "h1"})
	s.InsertStep(Step{RunID: "done", Step: "two", Attempt: 1, State: StateRunning, StartedAt: dec17,
		PaidCaps: &PaidCaps{Sources: []PaidCap{{Source: "ce", Cap: 5, USDPerRequest: 0.01}}}})
	if _, err := s.MarkOrphansCrashed(jan2); err != nil {
		t.Fatal(err)
	}
	if usd, _ := s.MonthUSD("i1", "2026-12"); usd != 0 {
		t.Fatalf("MonthUSD = %v, want 0", usd)
	}
}

// Slice E re-review (doubt 2, N3): caps that cannot be read (only a hand
// edit or damage makes them) fail closed for that row alone. Its step and run
// end crashed with no charge (nothing readable to charge), and its instance is
// paused for a confirm with a reason that says so, unless another pause is
// there already; every other left-over run ends as usual. ListSteps still
// reads the run, the bad caps as unknown (nil).
func TestOrphanUnreadableCapsPausesOnlyItsInstance(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	insertApproved(t, s, inst("i2", "p", "b"))
	insertApproved(t, s, inst("i3", "p", "c"))
	s.InsertRun(Run{ID: "bad", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	s.InsertStep(Step{RunID: "bad", Step: "two", Attempt: 1, State: StateRunning, StartedAt: dec17,
		PaidCaps: &PaidCaps{Sources: []PaidCap{{Source: "ce", Cap: 5, USDPerRequest: 0.01}}}})
	if _, err := s.db.Exec(`UPDATE steps SET paid_caps = '{not json' WHERE run_id = 'bad'`); err != nil {
		t.Fatal(err)
	}
	// An unrelated run between two steps, and a readable orphan.
	s.InsertRun(Run{ID: "between", InstanceID: "i2", Trigger: "schedule", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	s.InsertStep(Step{RunID: "between", Step: "one", Attempt: 1, State: StateSucceeded})
	s.InsertRun(Run{ID: "good", InstanceID: "i3", Trigger: "schedule", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	s.InsertStep(Step{RunID: "good", Step: "two", Attempt: 1, State: StateRunning, StartedAt: dec17,
		PaidCaps: &PaidCaps{Sources: []PaidCap{{Source: "ce", Cap: 5, USDPerRequest: 0.01}}}})

	res, err := s.MarkOrphansCrashedReport(jan2)
	if err != nil || res.Ended != 3 {
		t.Fatalf("MarkOrphansCrashedReport = %+v, %v; want 3 runs ended", res, err)
	}
	if len(res.Paused) != 1 || res.Paused[0] != "i1" || len(res.Unreadable) != 1 || res.Unreadable[0] != "i1" {
		t.Fatalf("paused %v, unreadable %v; want only i1 in both", res.Paused, res.Unreadable)
	}
	for _, id := range []string{"bad", "between", "good"} {
		if r, _ := s.GetRun(id); r.State != StateFailed || r.Class != ClassCrash {
			t.Errorf("run %s = %s/%s, want failed/crash", id, r.State, r.Class)
		}
	}
	in1, _ := s.GetInstance("i1")
	if in1.Paused != "need_reconfirm" || in1.PauseReason != ReasonPaidCapsUnreadable {
		t.Fatalf("i1 paused %q %q", in1.Paused, in1.PauseReason)
	}
	for _, id := range []string{"i2", "i3"} {
		if in, _ := s.GetInstance(id); in.Paused != "" {
			t.Errorf("%s paused %q", id, in.Paused)
		}
	}
	if usd, _ := s.MonthUSD("i1", "2026-12"); usd != 0 {
		t.Errorf("i1 charged %v from caps it could not read", usd)
	}
	if usd, _ := s.MonthUSD("i3", "2026-12"); !near(usd, 0.05) {
		t.Errorf("i3 month %v, want its cap 0.05", usd)
	}
	steps, err := s.ListSteps("bad")
	if err != nil || len(steps) != 1 || steps[0].PaidCaps != nil || steps[0].State != StateFailed {
		t.Fatalf("ListSteps(bad) = %+v, %v; want the step, ended, caps unknown", steps, err)
	}
	// The next start finds nothing.
	if n, err := s.MarkOrphansCrashed(jan2); err != nil || n != 0 {
		t.Fatalf("second sweep = %d %v", n, err)
	}
}

// A pause that is already there stays (the same rule as SetPausedIfClear).
func TestOrphanUnreadableCapsKeepsAnEarlierPause(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "bad", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	s.InsertStep(Step{RunID: "bad", Step: "two", Attempt: 1, State: StateRunning, StartedAt: dec17})
	s.db.Exec(`UPDATE steps SET paid_caps = '[' WHERE run_id = 'bad'`)
	s.SetPaused("i1", "budget_ceiling", "limit")
	res, err := s.MarkOrphansCrashedReport(jan2)
	if err != nil || res.Ended != 1 || len(res.Paused) != 0 || len(res.Unreadable) != 1 || res.Unreadable[0] != "i1" {
		t.Fatalf("= %+v %v; want i1 unreadable but not paused by the sweep", res, err)
	}
	if in, _ := s.GetInstance("i1"); in.Paused != "budget_ceiling" || in.PauseReason != "limit" {
		t.Fatalf("earlier pause replaced: %q %q", in.Paused, in.PauseReason)
	}
}

// Final review A m1 (R14): a paid step whose ChargeStep write failed ended
// failed with crash and ReasonPaidUncounted, caps still set. The next start
// charges those caps (to the month the step started in, to the trial ledger
// for a trial) and clears them, so a second start does not charge again. A
// failed step with any other reason (a box that never started) keeps its
// caps uncharged: nothing ran.
func TestOrphanSweepChargesAStepWhoseChargeFailed(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "ended", InstanceID: "i1", Trigger: "schedule", State: StateFailed, AppVersion: "1", NeedsHash: "h1"})
	caps := &PaidCaps{Sources: []PaidCap{{Source: "ce", Cap: 20, USDPerRequest: 0.01}}}
	s.InsertStep(Step{RunID: "ended", Step: "uncounted", Attempt: 1, State: StateRunning, StartedAt: dec17, PaidCaps: caps})
	if err := s.UpdateStep(Step{RunID: "ended", Step: "uncounted", Attempt: 1, State: StateFailed, Class: ClassCrash,
		Reason: ReasonPaidUncounted, StartedAt: dec17, EndedAt: dec17}); err != nil {
		t.Fatal(err)
	}
	s.InsertStep(Step{RunID: "ended", Step: "neverran", Attempt: 1, State: StateRunning, StartedAt: dec17, PaidCaps: caps})
	if err := s.UpdateStep(Step{RunID: "ended", Step: "neverran", Attempt: 1, State: StateFailed, Class: ClassCrash,
		Reason: "the step could not be started", StartedAt: dec17, EndedAt: dec17}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkOrphansCrashed(jan2); err != nil {
		t.Fatal(err)
	}
	if req, usd, ok := ledgerRow(t, s, "i1", "2026-12", "ce", false); !ok || req != 20 || !near(usd, 0.20) {
		t.Fatalf("ledger = %d %v %v, want the uncounted step's 20 requests, $0.20 (not the never-ran step's)", req, usd, ok)
	}
	if _, err := s.MarkOrphansCrashed(jan2); err != nil {
		t.Fatal(err)
	}
	if usd, _ := s.MonthUSD("i1", "2026-12"); !near(usd, 0.20) {
		t.Fatalf("MonthUSD after a second start = %v, want still 0.20", usd)
	}
	steps, _ := s.ListSteps("ended")
	for _, st := range steps {
		if st.Step == "uncounted" && st.PaidCaps != nil {
			t.Fatalf("the charged step still has caps %+v", st.PaidCaps)
		}
	}
}

func TestOrphanSweepChargesAnUncountedTrialStepToTheTrialLedger(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "trial", InstanceID: "i1", Trigger: TriggerTrial, State: StateFailed, AppVersion: "1", NeedsHash: "h1"})
	caps := &PaidCaps{Trial: true, Sources: []PaidCap{{Source: "ce", Cap: 5, USDPerRequest: 0.01}}}
	s.InsertStep(Step{RunID: "trial", Step: "c", Attempt: 1, State: StateRunning, StartedAt: dec17, PaidCaps: caps})
	s.UpdateStep(Step{RunID: "trial", Step: "c", Attempt: 1, State: StateFailed, Class: ClassCrash, Reason: ReasonPaidUncounted, StartedAt: dec17})
	if _, err := s.MarkOrphansCrashed(jan2); err != nil {
		t.Fatal(err)
	}
	if req, _, ok := ledgerRow(t, s, "i1", "2026-12", "ce", true); !ok || req != 5 {
		t.Fatalf("trial ledger = %d %v, want 5", req, ok)
	}
	if _, _, ok := ledgerRow(t, s, "i1", "2026-12", "ce", false); ok {
		t.Fatal("a trial's uncounted step charged the normal ledger")
	}
}

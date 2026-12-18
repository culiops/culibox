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
	s.InsertInstance(inst("i1", "p", "a"))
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

// Caps that cannot be read are never taken for "nothing to charge": the sweep
// fails and ends nothing, so the run stays running and its instance cannot
// claim another run.
func TestOrphanUnreadableCapsFailTheSweep(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "orphan", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	s.InsertStep(Step{RunID: "orphan", Step: "two", Attempt: 1, State: StateRunning, StartedAt: dec17})
	if _, err := s.db.Exec(`UPDATE steps SET paid_caps = '{not json' WHERE run_id = 'orphan'`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.MarkOrphansCrashed(jan2); err == nil || n != 0 {
		t.Fatalf("MarkOrphansCrashed = %d, %v; want an error", n, err)
	}
	if r, _ := s.GetRun("orphan"); r.State != StateRunning {
		t.Fatalf("run %+v ended although its charge was not made", r)
	}
}

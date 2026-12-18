package runner

import (
	"database/sql"
	"math"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
)

// crashAt is a collect player that, while its box "runs", records the step
// rows and snapshots apps.db as a CuliBox killed at that moment leaves it,
// then plays the step as usual.
type crashAt struct {
	r     *runRig
	snap  string // the snapshot's path
	steps []store.Step
	next  player
}

func (c *crashAt) play(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
	t := c.r.t
	runs, err := c.r.st.RunningRuns()
	if err != nil || len(runs) != 1 {
		t.Fatalf("running runs while the box runs: %+v %v", runs, err)
	}
	if c.steps, err = c.r.st.ListSteps(runs[0].ID); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(c.r.data, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c.snap = filepath.Join(t.TempDir(), "crashed.db")
	if _, err := db.Exec(`VACUUM INTO ?`, c.snap); err != nil {
		t.Fatal(err)
	}
	return c.next(f, s)
}

// sweepSnapshot opens the snapshot as the next start does and ends its
// orphans.
func (c *crashAt) sweepSnapshot() *store.Store {
	t := c.r.t
	st, err := store.Open(c.snap)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if n, err := st.MarkOrphansCrashed(c.r.now); err != nil || n != 1 {
		t.Fatalf("MarkOrphansCrashed on the crashed store = %d %v", n, err)
	}
	return st
}

func (c *crashAt) collectCaps() *store.PaidCaps {
	for _, s := range c.steps {
		if s.Step == "collect" {
			return s.PaidCaps
		}
	}
	c.r.t.Fatalf("no collect row while its box ran: %+v", c.steps)
	return nil
}

func nearUSD(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// Slice E review I1 (R14): a paid step's caps are in its row before its box
// starts, so a CuliBox killed while the box runs is charged them at the next
// start. A run of an approved instance on its first paid run has the
// backfill cap (100 at $0.01) and the charge uses the backfill up; a step
// that settles normally clears its caps, so the sweep never charges it twice.
func TestPaidCapsWrittenBeforeTheBoxStarts(t *testing.T) {
	r := newRunRig(t)
	c := &crashAt{r: r, next: r.play["collect"]}
	r.play["collect"] = c.play
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)

	want := store.PaidCaps{Sources: []store.PaidCap{{Source: "demo", Cap: 100, USDPerRequest: 0.01}}}
	if got := c.collectCaps(); got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("collect's caps while its box ran: %+v, want %+v", got, want)
	}
	crashed := c.sweepSnapshot()
	if usd, _ := crashed.MonthUSD(testInst, "2026-12"); !nearUSD(usd, 1.00) {
		t.Fatalf("crashed store month total = %v, want the whole backfill cap 1.00", usd)
	}
	if ok, _ := crashed.HasLedger(testInst, "demo"); !ok {
		t.Fatal("the orphan's charge did not use up the backfill")
	}

	// The live run settled: its caps are gone and the ledger holds its own
	// count (3), which a later sweep leaves alone.
	if got := r.steps(row.ID)["collect"]; len(got) != 1 || got[0].PaidCaps != nil {
		t.Fatalf("collect after its settle: %+v; want no caps left", got)
	}
	if usd, _ := r.st.MonthUSD(testInst, "2026-12"); !nearUSD(usd, 0.03) {
		t.Fatalf("live month total = %v, want 0.03", usd)
	}
}

// A trial's paid step carries the trial flag and its per-run cap (20): the
// sweep charges the trial ledger, which never uses up the backfill.
func TestTrialPaidCapsWrittenBeforeTheBoxStarts(t *testing.T) {
	r := newTrialRig(t)
	c := &crashAt{r: r, next: r.play["collect"]}
	r.play["collect"] = c.play
	wantRun(t, r.runTrial(), store.StateSucceeded, ClassOK)

	want := store.PaidCaps{Trial: true, Sources: []store.PaidCap{{Source: "demo", Cap: 20, USDPerRequest: 0.01}}}
	if got := c.collectCaps(); got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("trial collect's caps: %+v, want %+v", got, want)
	}
	crashed := c.sweepSnapshot()
	if usd, _ := crashed.MonthUSD(testInst, "2026-12"); !nearUSD(usd, 0.20) {
		t.Fatalf("crashed trial month total = %v, want 0.20", usd)
	}
	if ok, _ := crashed.HasLedger(testInst, "demo"); ok {
		t.Fatal("a trial's orphan charge used up the backfill")
	}
}

// A step that reported 0 paid requests settles too: no ledger row (R14's
// "0 requests = no row") and no caps left for the sweep to charge.
func TestZeroCountSettlesTheCaps(t *testing.T) {
	r := newRunRig(t)
	r.play["collect"] = r.collectWith(`{"count":3,"paid":{"demo":0}}`)
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if got := r.steps(row.ID)["collect"]; len(got) != 1 || got[0].PaidCaps != nil {
		t.Fatalf("collect after a 0 count: %+v; want no caps left", got)
	}
	if ok, _ := r.st.HasLedger(testInst, "demo"); ok {
		t.Fatal("a 0 count made a ledger row")
	}
}

// After an orphan's charge brings the month to its ceiling, the next run's
// paid step does not start and the instance pauses budget_ceiling, as any
// run at the ceiling does.
func TestOrphanChargeAtTheCeilingPausesTheNextRun(t *testing.T) {
	r := newRunRig(t)
	r.st.AddLedger(testInst, "2026-12", "demo", 490, 4.90) // $0.10 left: a cap of 10
	in := r.instance()
	if err := r.st.InsertRun(store.Run{ID: "aaaaaaaaaaaaaaa9", InstanceID: testInst, Trigger: "schedule", State: store.StateRunning,
		AppVersion: in.Version, NeedsHash: in.NeedsHash, StartedAt: r.now}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.InsertStep(store.Step{RunID: "aaaaaaaaaaaaaaa9", Step: "collect", Attempt: 1, State: store.StateRunning, StartedAt: r.now,
		PaidCaps: &store.PaidCaps{Sources: []store.PaidCap{{Source: "demo", Cap: 10, USDPerRequest: 0.01}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.MarkOrphansCrashed(r.now); err != nil {
		t.Fatal(err)
	}
	if usd, _ := r.st.MonthUSD(testInst, "2026-12"); !nearUSD(usd, 5.00) {
		t.Fatalf("month total after the orphan = %v, want the 5.00 ceiling", usd)
	}
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassBudgetHit)
	if len(r.calls) != 0 {
		t.Fatalf("a step ran past the ceiling: %v", r.calls)
	}
	if in := r.instance(); in.Paused != apps.PausedBudgetCeiling {
		t.Fatalf("paused %q, want budget_ceiling", in.Paused)
	}
}

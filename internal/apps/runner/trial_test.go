package runner

import (
	"context"
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/store"
)

func (r *runRig) runTrial() store.Run {
	r.t.Helper()
	row, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: store.TriggerTrial})
	if err != nil {
		r.t.Fatalf("Run: %v", err)
	}
	return row
}

// Plan §8 A2: a trial is a real run with every fence but no backfill. Its
// paid source is capped at per_run_requests (20), not the first run's
// backfill_requests (100), although no request was ever paid for.
func TestTrialHasNoBackfill(t *testing.T) {
	r := newRunRig(t)
	row := r.runTrial()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if got := r.envs["collect"]; len(got) != 1 || got[0]["APP_PAID_DEMO_PER_RUN"] != "20" {
		t.Fatalf("trial caps %v, want the per-run 20", got)
	}
	// A trial reporting more than per_run is over its cap, as any run is.
	r2 := newRunRig(t)
	r2.play["collect"] = r2.collectWith(`{"count":3,"paid":{"demo":21}}`)
	wantRun(t, r2.runTrial(), store.StateFailed, ClassBudgetHit)
}

// A trial never uses up the backfill: its charge counts toward the month,
// and the first approved run with a paid charge still gets the backfill cap;
// the run after that gets per_run.
func TestTrialDoesNotConsumeBackfill(t *testing.T) {
	r := newRunRig(t)
	r.runTrial() // charged 3 requests
	if usd, _ := r.st.MonthUSD(testInst, "2026-12"); usd < 0.0299 || usd > 0.0301 {
		t.Fatalf("month total after the trial %v, want its 0.03", usd)
	}
	r.runNow()
	r.runNow()
	got := r.envs["collect"]
	if len(got) != 3 || got[1]["APP_PAID_DEMO_PER_RUN"] != "100" || got[2]["APP_PAID_DEMO_PER_RUN"] != "20" {
		t.Fatalf("caps trial, first approved, second approved = %v; want 20, 100, 20", got)
	}
}

// The run row keeps the confirmed needs hash it started under, which Approve
// binds a trial to.
func TestRunRecordsItsNeedsHash(t *testing.T) {
	r := newRunRig(t)
	want := r.instance().NeedsHash
	row := r.runTrial()
	if row.NeedsHash != want || r.stored(row.ID).NeedsHash != want || row.Trigger != store.TriggerTrial {
		t.Fatalf("run %+v; want needs hash %q and trigger trial", row, want)
	}
}

// Approve (apps) accepts a trial whose step failures are only the agent's
// answer failing its checks; those are this package's words.
func TestApprovableClassesAreTheRunnersCheckClasses(t *testing.T) {
	want := []string{string(ClassCheckFailed), string(ClassSchemaInvalid), string(ClassMissingFile)}
	if got := apps.ApprovableClasses(); !slices.Equal(got, want) {
		t.Fatalf("apps.ApprovableClasses() = %v; want %v", got, want)
	}
}

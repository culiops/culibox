package apps

import (
	"errors"
	"testing"

	"github.com/culiops/culibox/internal/apps/store"
)

// F5 fix round 1: deleting an app does not reset its month's paid-API ceiling. The month's spending stays counted for the next
// instance of the same app in the same project; the older months go; nothing else about the instance is kept.

func (r *rig) deleteApp(t *testing.T, project string) {
	t.Helper()
	_, token, err := r.svc.DeleteFacts(project, "fixture")
	if err != nil {
		t.Fatalf("DeleteFacts: %v", err)
	}
	if err := r.svc.Delete(project, "fixture", token, "web"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

func near2(got, want float64) bool { return got > want-1e-6 && got < want+1e-6 }

func TestDeleteAndEnableAgainKeepsTheMonthsSpending(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	month := testNow.Format("2006-01")
	r.st.AddLedger(in.ID, month, "demo", 3, 0.03)
	r.st.AddLedger(in.ID, "2026-11", "demo", 100, 1)
	r.deleteApp(t, "proj")

	in2 := r.enable(t, "proj")
	if in2.ID == in.ID {
		t.Fatal("a new Enable after a delete has the old id")
	}
	b, err := r.svc.Budget("proj", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if !near2(b.SpentUSD, 0.03) {
		t.Fatalf("spent after delete and enable = %v, want 0.03", b.SpentUSD)
	}
	if got, _ := r.st.MonthUSD(in2.ID, "2026-11"); got != 0 {
		t.Errorf("an older month was kept: %v", got)
	}
	// What else is not carried: the approval (a new trial), the ledger as the instance's own (a first run's backfill).
	if in2.ApprovedHash != "" {
		t.Errorf("the new instance is approved: %q", in2.ApprovedHash)
	}
	if has, _ := r.st.HasLedger(in2.ID, "demo"); has {
		t.Error("the kept spending counts as the new instance's own paid history")
	}
}

func TestTheCeilingStillHoldsAfterDeleteAndEnable(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	month := testNow.Format("2006-01")
	r.st.AddLedger(in.ID, month, "demo", 500, 5) // the fixture's ceiling is 5
	r.deleteApp(t, "proj")
	in2 := r.enable(t, "proj")
	r.st.SetPaused(in2.ID, PausedBudgetCeiling, "this month's paid-API limit is reached")
	cur, _ := r.st.GetInstance(in2.ID)
	got, err := r.svc.ResumeIfNewMonth(cur, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if got.Paused != PausedBudgetCeiling {
		t.Fatalf("the ceiling pause was lifted in the same month after a delete: %q", got.Paused)
	}
	b, _ := r.svc.Budget("proj", "fixture")
	if !near2(b.SpentUSD, 5) || !near2(b.CeilingUSD, 5) {
		t.Fatalf("budget %+v", b)
	}
	// The raise is the person's own, as always: it adds to the ceiling, never to what is spent.
	if err := r.svc.RaiseCeiling("proj", "fixture", month, b.RaiseToUSD, "web"); err != nil {
		t.Fatal(err)
	}
	if b, _ := r.svc.Budget("proj", "fixture"); !near2(b.SpentUSD, 5) || !near2(b.CeilingUSD, 10) {
		t.Fatalf("after the raise %+v", b)
	}
}

func TestTwoDeleteCyclesInAMonthAddUp(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	month := testNow.Format("2006-01")
	in := r.enable(t, "proj")
	r.st.AddLedger(in.ID, month, "demo", 3, 0.03)
	r.deleteApp(t, "proj")
	in = r.enable(t, "proj")
	r.st.AddLedger(in.ID, month, "demo", 2, 0.02)
	r.deleteApp(t, "proj")
	in = r.enable(t, "proj")
	if b, _ := r.svc.Budget("proj", "fixture"); !near2(b.SpentUSD, 0.05) {
		t.Fatalf("after two cycles spent = %v, want 0.05", b.SpentUSD)
	}
}

func TestDeleteDoesNotCarryIntoAnotherProject(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	month := testNow.Format("2006-01")
	in := r.enable(t, "proj")
	other := r.enable(t, "other")
	r.st.AddLedger(in.ID, month, "demo", 3, 0.03)
	r.st.AddLedger(other.ID, month, "demo", 1, 0.40)
	r.deleteApp(t, "proj")
	if b, _ := r.svc.Budget("other", "fixture"); !near2(b.SpentUSD, 0.40) {
		t.Fatalf("the other project's spending changed: %v", b.SpentUSD)
	}
	r.enable(t, "proj")
	if b, _ := r.svc.Budget("proj", "fixture"); !near2(b.SpentUSD, 0.03) {
		t.Fatalf("proj spent %v", b.SpentUSD)
	}
	if b, _ := r.svc.Budget("other", "fixture"); !near2(b.SpentUSD, 0.40) {
		t.Fatalf("the other project's spending changed after the re-enable: %v", b.SpentUSD)
	}
}

func TestDeleteKeepsATrialChargeAsATrialCharge(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	month := testNow.Format("2006-01")
	in := r.enable(t, "proj")
	r.st.AddTrialLedger(in.ID, month, "demo", 2, 0.02)
	r.deleteApp(t, "proj")
	in2 := r.enable(t, "proj")
	if b, _ := r.svc.Budget("proj", "fixture"); !near2(b.SpentUSD, 0.02) {
		t.Fatalf("a trial's money is money: spent %v", b.SpentUSD)
	}
	if has, _ := r.st.HasLedger(in2.ID, "demo"); has {
		t.Error("a kept trial charge used up the backfill")
	}
}

// F5 review: an app whose project was deleted is shown with its Delete button; the facts and the delete itself work for it.
func TestDeleteOnMissingProject(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	seedInstanceData(t, r, in)
	r.pmu.Lock()
	r.known["proj"] = false
	r.pmu.Unlock()

	f, token, err := r.svc.DeleteFacts("proj", "fixture")
	if err != nil {
		t.Fatalf("DeleteFacts with the project gone: %v", err)
	}
	if f.Runs != 2 || token == "" {
		t.Fatalf("facts %+v, token %q", f, token)
	}
	if err := r.svc.Delete("proj", "fixture", token, "web"); err != nil {
		t.Fatalf("Delete with the project gone: %v", err)
	}
	if _, err := r.st.GetInstance(in.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("instance still there: %v", err)
	}
	if a := r.au.actions(); len(a) == 0 || a[len(a)-1] != "app_delete" {
		t.Fatalf("audit %v", a)
	}
}

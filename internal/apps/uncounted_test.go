package apps

import (
	"strings"
	"testing"
)

// Slice E round 3: unreadable caps on an instance that was paused already
// are still recorded, so the uncounted spend is not forgotten when that
// pause ends by itself.
func TestRecordUncountedSpend(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.st.SetPaused(in.ID, PausedBudgetCeiling, "limit")
	if err := r.svc.RecordUncountedSpend(in.ID); err != nil {
		t.Fatal(err)
	}
	e := r.au.lastEvent()
	if e.Action != ActionPaidUncounted || e.Name != "proj/fixture" || e.Actor != systemActor ||
		!strings.Contains(e.Detail, "could not be read from apps.db") || !strings.Contains(e.Detail, "paused already (budget_ceiling)") {
		t.Fatalf("audit %+v", e)
	}
}

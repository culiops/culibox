package apps

import (
	"errors"
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/broker"
)

// lastEvent is the newest audit row, or a zero one.
func (f *fakeAudit) lastEvent() broker.CredEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.events) == 0 {
		return broker.CredEvent{}
	}
	return f.events[len(f.events)-1]
}

// Slice E review m5: an instance already waiting for a reconfirm when a
// growth comes has its approval cleared, and that writes an app_paused row
// saying so. One with no approval to clear writes none.
func TestGrowthWhileWaitingAuditsTheClearedApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	r.st.SetPaused(in.ID, PausedNeedReconfirm, ReasonProjectChanged)
	before := len(r.au.appActions())
	r.svc.SetCatalog(growing(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got := r.get(t, in.ID); got.ApprovedHash != "" {
		t.Fatalf("approval %q not cleared", got.ApprovedHash)
	}
	a := r.au.appActions()
	e := r.au.events[slices.Index(r.au.actions(), ActionPaused)]
	if len(a) != before+1 || e.Action != ActionPaused || e.Name != "proj/fixture" || e.Actor != systemActor ||
		e.Detail != "approval cleared: v1.1.0 asks for more" {
		t.Fatalf("audit %v, last %+v; want one app_paused row saying the approval was cleared", a[before:], e)
	}

	// Waiting, never approved: nothing is cleared, no row.
	r2 := newRig(t, fixtureCatalog(t, nil))
	in2 := r2.enable(t, "proj")
	r2.st.SetPaused(in2.ID, PausedNeedReconfirm, ReasonProjectChanged)
	before = len(r2.au.appActions())
	r2.svc.SetCatalog(growing(t))
	if err := r2.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if a := r2.au.appActions(); len(a) != before {
		t.Fatalf("a growth with no approval to clear wrote %v", a[before:])
	}
}

// The approval is cleared even when its audit row cannot be written (it only
// tightens); the error says so.
func TestGrowthWhileWaitingClearsWithTheAuditDown(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	r.st.SetPaused(in.ID, PausedNeedReconfirm, ReasonProjectChanged)
	r.au.mu.Lock()
	r.au.failOn = ActionPaused
	r.au.mu.Unlock()
	r.svc.SetCatalog(growing(t))
	r.svc.OnCatalogLoad() //nolint:errcheck // the per-instance error is logged; the state is what counts
	if got := r.get(t, in.ID); got.ApprovedHash != "" {
		t.Fatalf("approval %q kept because the audit was down", got.ApprovedHash)
	}
}

// Slice E review m5: Enable's take-back after a project delete that raced it
// writes an app_delete row, so the log does not end at app_enable.
func TestEnableTakeBackIsAudited(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.cfg.Project = func(name string) (needs.Project, error) {
		if _, err := r.st.FindInstance(name, "fixture"); err == nil {
			return needs.Project{}, ErrNoProject
		}
		return r.proj, nil
	}
	if _, err := r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web"); !errors.Is(err, ErrNoProject) {
		t.Fatalf("Enable = %v, want ErrNoProject", err)
	}
	a := r.au.appActions()
	e := r.au.lastEvent()
	if len(a) != 2 || a[0] != ActionEnable || e.Action != ActionDelete || e.Name != "proj/fixture" ||
		e.Actor != systemActor || e.Detail != "project deleted while turning on" {
		t.Fatalf("audit %v, last %+v; want app_enable then app_delete \"project deleted while turning on\"", a, e)
	}
}

package apps

import (
	"errors"
	"testing"

	"github.com/culiops/culibox/internal/apps/store"
)

// Slice E re-review doubt 2: the pause of an instance whose interrupted paid
// step had caps that could not be read holds until the person confirms. A
// catalog load at the same version or an upgrade that asks for nothing new
// does not end it; a confirm does.
func TestCatalogLoadKeepsTheUnreadableCapsPause(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidCapsUnreadable)
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got := r.get(t, in.ID); got.Paused != PausedNeedReconfirm || got.PauseReason != store.ReasonPaidCapsUnreadable {
		t.Fatalf("same version: paused %q %q", got.Paused, got.PauseReason)
	}
	r.svc.SetCatalog(moved(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got := r.get(t, in.ID)
	if got.Version != "1.0.1" || got.Paused != PausedNeedReconfirm || got.PauseReason != store.ReasonPaidCapsUnreadable {
		t.Fatalf("upgrade with nothing new: %+v", got)
	}
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); err != nil {
		t.Fatalf("Reconfirm: %v", err)
	}
	if got := r.get(t, in.ID); got.Paused != "" {
		t.Fatalf("after the confirm: paused %q", got.Paused)
	}
}

// The boot writes an app_paused row for each instance the orphan sweep
// paused, with the reason.
func TestRecordOrphanPause(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	if err := r.svc.RecordOrphanPause(in.ID); err != nil {
		t.Fatal(err)
	}
	e := r.au.lastEvent()
	if e.Action != ActionPaused || e.Name != "proj/fixture" || e.Actor != systemActor || e.Detail != store.ReasonPaidCapsUnreadable {
		t.Fatalf("audit %+v", e)
	}
	if err := r.svc.RecordOrphanPause("ffffffffffffffff"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown instance: %v", err)
	}
}

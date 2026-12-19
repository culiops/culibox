package apps

import (
	"errors"
	"testing"
	"time"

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

// Final re-review N1: a paid step whose charge write failed pauses the app for a
// confirm (ReasonPaidUncountedPause). The month has room, because that step is
// what the ledger lacks, so ResumeIfNewMonth must not end it (it ends a
// budget_ceiling pause) and neither may a catalog load; only the person's
// confirm does, and no audit row claims a new month.
func TestUncountedPauseHoldsUntilTheConfirm(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidUncountedPause)
	before := len(r.au.actions())
	cur := r.get(t, in.ID)
	got, err := r.svc.ResumeIfNewMonth(cur, time.Now())
	if err != nil || got.Paused != PausedNeedReconfirm || got.PauseReason != store.ReasonPaidUncountedPause {
		t.Fatalf("ResumeIfNewMonth: %+v %v", got, err)
	}
	for i := 0; i < 2; i++ {
		if err := r.svc.OnCatalogLoad(); err != nil {
			t.Fatal(err)
		}
	}
	if a := r.au.actions(); len(a) != before {
		t.Fatalf("wrote %v: no app_resumed or upgrade row may appear while it waits", a[before:])
	}
	if g := r.get(t, in.ID); g.Paused != PausedNeedReconfirm || g.PauseReason != store.ReasonPaidUncountedPause {
		t.Fatalf("paused %q %q", g.Paused, g.PauseReason)
	}
	r.svc.SetCatalog(moved(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if g := r.get(t, in.ID); g.Version != "1.0.1" || g.Paused != PausedNeedReconfirm || g.PauseReason != store.ReasonPaidUncountedPause {
		t.Fatalf("upgrade with nothing new: %+v", g)
	}
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); err != nil {
		t.Fatalf("Reconfirm: %v", err)
	}
	if g := r.get(t, in.ID); g.Paused != "" {
		t.Fatalf("after the confirm: paused %q", g.Paused)
	}
}

package apps

import (
	"testing"

	"github.com/culiops/culibox/internal/apps/store"
)

// Slice E round 3, M1: while the caps pause holds at the same version, a
// catalog load changes nothing and writes nothing: no app_upgrade row "back
// to v…" at every start.
func TestCatalogLoadWithTheCapsPauseWritesNoRow(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidCapsUnreadable)
	before := len(r.au.actions())
	for i := 0; i < 3; i++ {
		if err := r.svc.OnCatalogLoad(); err != nil {
			t.Fatal(err)
		}
	}
	if a := r.au.actions(); len(a) != before {
		t.Fatalf("3 catalog loads wrote %v", a[before:])
	}
	if got := r.get(t, in.ID); got.Paused != PausedNeedReconfirm || got.PauseReason != store.ReasonPaidCapsUnreadable {
		t.Fatalf("paused %q %q", got.Paused, got.PauseReason)
	}
}

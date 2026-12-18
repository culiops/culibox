package apps

import (
	"errors"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
)

// Slice E re-review N4: the take-back's app_delete row is written only once
// the instance is gone. When the delete fails (here: a run holds it), no row
// claims a delete that did not happen, as Delete writes none after a failed
// delete either; the error names the failure.
func TestEnableTakeBackAuditsOnlyADoneDelete(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.cfg.Project = func(name string) (needs.Project, error) {
		in, err := r.st.FindInstance(name, "fixture")
		if err != nil {
			return r.proj, nil
		}
		// A run of the new instance holds it, so the take-back cannot delete it.
		if ok, err := r.st.SetApproval(in.ID, in.Version, in.NeedsHash, "trial"); !ok || err != nil {
			t.Fatalf("SetApproval = %v %v", ok, err)
		}
		if err := r.st.InsertRun(store.Run{ID: "aaaaaaaaaaaaaaa1", InstanceID: in.ID, Trigger: "now", State: store.StateRunning,
			AppVersion: in.Version, NeedsHash: in.NeedsHash}); err != nil {
			t.Fatal(err)
		}
		return needs.Project{}, ErrNoProject
	}
	_, err = r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web")
	if err == nil || !errors.Is(err, store.ErrBusy) {
		t.Fatalf("Enable = %v; want the failed take-back", err)
	}
	if a := r.au.actions(); len(a) != 1 || a[0] != ActionEnable {
		t.Fatalf("audit %v; want only app_enable (no delete happened)", a)
	}
}

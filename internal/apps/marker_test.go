package apps

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
)

// Slice E re-review N1: a new instance's folder is made at Enable with a
// marker naming the store it was made under; the boot sweep removes a folder
// with no row only when its marker names the current store.
func TestEnableMarksTheInstanceFolder(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	want, err := r.st.StoreID()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(r.instanceDir(in.ID), InstanceMarker))
	if err != nil || string(b) != want {
		t.Fatalf("marker %q, %v; want the store id %q", b, err, want)
	}
	if fi, err := os.Stat(r.instanceDir(in.ID)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("instance folder %v, %v; want 0700", fi, err)
	}
}

// Enable's take-back leaves no folder behind.
func TestEnableTakeBackLeavesNoFolder(t *testing.T) {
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
		t.Fatalf("Enable = %v", err)
	}
	ents, _ := os.ReadDir(filepath.Join(r.data, "apps"))
	for _, e := range ents {
		if e.IsDir() {
			t.Fatalf("a folder %s was left by the take-back", e.Name())
		}
	}
}

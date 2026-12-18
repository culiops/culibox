package apps

import (
	"errors"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
)

// E3: the project delete guard (CheckProjectDelete) runs under the project
// store's lock, and Enable reads the project through that same lock. A delete
// that runs between Enable's first project check and its insert sees no
// instance and goes through; Enable must then find the project gone when it
// checks again after the insert, and take the instance back, so no instance
// is left for a project that no longer exists.
func TestEnableRechecksTheProjectAfterInsert(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	// From the insert on, the project reads as deleted.
	r.svc.cfg.Project = func(name string) (needs.Project, error) {
		if _, err := r.st.FindInstance(name, "fixture"); err == nil {
			return needs.Project{}, ErrNoProject
		}
		return r.proj, nil
	}
	if _, err := r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web"); !errors.Is(err, ErrNoProject) {
		t.Fatalf("Enable = %v, want ErrNoProject", err)
	}
	if in, err := r.st.FindInstance("proj", "fixture"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an instance of a deleted project was left: %+v, %v", in, err)
	}
	// A project that is still there keeps its new instance.
	r.svc.cfg.Project = func(string) (needs.Project, error) { return r.proj, nil }
	if _, err := r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if _, err := r.st.FindInstance("proj", "fixture"); err != nil {
		t.Fatalf("the instance is gone: %v", err)
	}
}

// E3: the project store calls CheckProjectDelete with its own lock held, and
// Enable holds the service lock while it reads the project (through the
// project store's lock). CheckProjectDelete taking the service lock would
// invert that order and deadlock a delete against an Enable.
func TestCheckProjectDeleteNeverTakesTheServiceLock(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- r.svc.CheckProjectDelete("proj") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("CheckProjectDelete: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("CheckProjectDelete waits for the service lock")
	}
}

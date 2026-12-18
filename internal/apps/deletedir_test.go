package apps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Slice E round 3, M2: a delete that stops halfway (here a folder it cannot
// empty) keeps the folder's store marker, so the next start's sweep finishes
// it; the marker goes last, then the folder.
func TestDeleteRemovesTheMarkerLast(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the folder mode")
	}
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	dir := r.instanceDir(in.ID)
	locked := filepath.Join(dir, "runs", "0000000000000001")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "report.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	_, token, err := r.svc.DeleteFacts("proj", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Delete("proj", "fixture", token, "web"); err == nil || !strings.Contains(err.Error(), "could not be fully removed") {
		t.Fatalf("Delete = %v; want the folder not fully removed", err)
	}
	want, _ := r.st.StoreID()
	if b, err := os.ReadFile(filepath.Join(dir, InstanceMarker)); err != nil || string(b) != want {
		t.Fatalf("marker after a half-done delete: %q, %v; want it kept", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.db")); !os.IsNotExist(err) {
		t.Fatalf("state.db left: %v", err)
	}
	// Unlocked, a delete removes everything, the marker last.
	os.Chmod(locked, 0o700)
	if err := removeInstanceDir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("folder left: %v", err)
	}
	// No folder at all is nothing to remove.
	if err := removeInstanceDir(dir); err != nil {
		t.Fatalf("missing folder: %v", err)
	}
}

// An instance folder that is a link is removed as a link: what it points at
// is never emptied.
func TestRemoveInstanceDirNeverFollowsALink(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "0123456789abcdef")
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	if err := removeInstanceDir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("link left: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatalf("removed through the link: %v", err)
	}
}

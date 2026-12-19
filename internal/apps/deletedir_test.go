package apps

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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

// Slice E round 4: a folder swapped for a link (or a FIFO) between the
// check and the open is never followed: the other app's folder it points at
// keeps everything, and nothing hangs.
func TestRemoveInstanceDirRefusesASwapAfterTheCheck(t *testing.T) {
	for _, tc := range []struct{ name, kind string }{
		{"link to a sibling", "sibling"},
		{"link outside", "outside"},
		{"fifo", "fifo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			apps := filepath.Join(base, "apps")
			dir := filepath.Join(apps, "0123456789abcdef")
			sib := filepath.Join(apps, "fedcba9876543210")
			outside := filepath.Join(base, "outside")
			for _, d := range []string{dir, sib, outside} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
				for _, f := range []string{"keep", InstanceMarker} {
					if err := os.WriteFile(filepath.Join(d, f), []byte("x"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			instanceDirOpenHook = func(string) {
				instanceDirOpenHook = nil
				if err := os.Rename(dir, filepath.Join(base, "moved")); err != nil {
					t.Error(err)
					return
				}
				var err error
				switch tc.kind {
				case "sibling":
					err = os.Symlink(filepath.Base(sib), dir)
				case "outside":
					err = os.Symlink("../outside", dir)
				case "fifo":
					err = syscall.Mkfifo(dir, 0o600)
				}
				if err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(func() { instanceDirOpenHook = nil })
			done := make(chan error, 1)
			go func() { done <- removeInstanceDir(dir) }()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("removeInstanceDir = nil; want the swap refused")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("removeInstanceDir hangs on the swap")
			}
			for _, d := range []string{sib, outside} {
				for _, f := range []string{"keep", InstanceMarker} {
					if _, err := os.Lstat(filepath.Join(d, f)); err != nil {
						t.Fatalf("%s removed through the swap: %v", filepath.Join(d, f), err)
					}
				}
			}
		})
	}
}

package stepbox_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

// F6: a run's conversation is opened from a fresh copy, never from the folder
// the run kept and never from the project's conversations folder. The copy
// lives beside the step folders, under <data>/boxstate/.appsteps: boxstate is
// the one data folder the box VM shares on macOS (boxvm.DataMounts), so the
// same path serves both systems (D14, R3).
func TestOpenFolderLivesUnderTheStepRoot(t *testing.T) {
	_, data := newRunner(t, &fakeDocker{}, nil)
	id, dir, err := stepbox.NewOpenFolder(data)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(id) {
		t.Fatalf("id %q", id)
	}
	want := filepath.Join(data, "boxstate", ".appsteps", "open-"+id)
	if dir != want {
		t.Fatalf("dir %q, want %q", dir, want)
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("folder: %v %v", st, err)
	}
	id2, dir2, err := stepbox.NewOpenFolder(data)
	if err != nil || id2 == id || dir2 == dir {
		t.Fatalf("a second open shares the first's folder: %q %q %v", id2, dir2, err)
	}
}

// The step sweep lists run ids only: an open folder is never mistaken for a
// leftover run (its session may be live), and the sweep never removes it.
func TestOpenFolderIsNotALeftoverRun(t *testing.T) {
	r, data := newRunner(t, &fakeDocker{}, nil)
	if _, _, err := stepbox.NewOpenFolder(data); err != nil {
		t.Fatal(err)
	}
	if got, err := r.LeftoverRuns(); err != nil || len(got) != 0 {
		t.Fatalf("LeftoverRuns = %v, %v", got, err)
	}
}

// Removal is the step folder's: a folder the session made unreadable or a
// link it planted never stops it and is never followed.
func TestRemoveOpenFolderIsHardened(t *testing.T) {
	_, data := newRunner(t, &fakeDocker{}, nil)
	id, dir, err := stepbox.NewOpenFolder(data)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(dir, "conv", "-work")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "a.jsonl"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "conv", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	if err := stepbox.RemoveOpenFolder(data, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("folder still there: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("a link was followed: %v", err)
	}
	// A second removal, and a bad id, are safe.
	if err := stepbox.RemoveOpenFolder(data, id); err != nil {
		t.Fatalf("again: %v", err)
	}
	for _, bad := range []string{"", "..", "../x", "0123", "0123456789ABCDEF"} {
		if err := stepbox.RemoveOpenFolder(data, bad); err == nil {
			t.Errorf("id %q accepted", bad)
		}
	}
}

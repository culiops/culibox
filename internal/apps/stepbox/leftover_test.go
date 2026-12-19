package stepbox_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// LeftoverRuns lists the run folders under <data>/boxstate/.appsteps for the
// boot sweep (cmd/culibox): only names that are a run id (16 lowercase hex)
// and a real folder. A link (the macOS VM can write boxstate), a file and any
// other name are not listed, so the sweep never turns them into a removal. A
// missing folder is none; a .appsteps that is a link is refused.
func TestLeftoverRunsListsRealRunFolders(t *testing.T) {
	r, data := newRunner(t, &fakeDocker{}, nil)
	if got, err := r.LeftoverRuns(); err != nil || len(got) != 0 {
		t.Fatalf("no folder: %v, %v", got, err)
	}
	steps := filepath.Join(data, "boxstate", ".appsteps")
	outside := t.TempDir()
	for _, d := range []string{"00000000000000b2", "00000000000000a1", "not-a-run", "00000000000000A3"} {
		if err := os.MkdirAll(filepath.Join(steps, d, "step"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(steps, "00000000000000c4")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(steps, "00000000000000d5"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := r.LeftoverRuns()
	if err != nil || !slices.Equal(got, []string{"00000000000000a1", "00000000000000b2"}) {
		t.Fatalf("LeftoverRuns = %v, %v", got, err)
	}

	r2, data2 := newRunner(t, &fakeDocker{}, nil)
	if err := os.MkdirAll(filepath.Join(data2, "boxstate"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(steps, filepath.Join(data2, "boxstate", ".appsteps")); err != nil {
		t.Fatal(err)
	}
	if got, err := r2.LeftoverRuns(); err == nil {
		t.Fatalf("a .appsteps link was listed: %v", got)
	}
}

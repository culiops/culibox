package upgradebackup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A symlink planted at the stamp's temp name must not make the stamp write
// overwrite the link's target.
func TestWriteStampDoesNotFollowPlantedTmpSymlink(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "credentials.json", `{"secret":"keep"}`)
	if err := os.Symlink("credentials.json", filepath.Join(dir, StampName+".tmp")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	if err := writeStamp(root, "v2", "abc"); err != nil {
		t.Fatalf("writeStamp: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "credentials.json")); string(b) != `{"secret":"keep"}` {
		t.Errorf("credentials.json = %q: the stamp write followed the planted link", b)
	}
	fi, err := os.Lstat(filepath.Join(dir, StampName))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("last-version is not a regular file: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, StampName)); string(b) != "v2 abc\n" {
		t.Errorf("last-version = %q, want %q", b, "v2 abc\n")
	}
	if _, err := os.Lstat(filepath.Join(dir, StampName+".tmp")); err == nil {
		t.Error("the temp file is left behind")
	}
}

func TestWriteStampThenRunTakesNoBackup(t *testing.T) {
	dir := t.TempDir()
	if err := WriteStamp(dir, "", "abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, StampName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a dev build must not stamp: %v", err)
	}
	if err := WriteStamp(dir, "v2", "abc"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, StampName)); string(b) != "v2 abc\n" {
		t.Fatalf("stamp %q", b)
	}
	writeFile(t, dir, "accounts.json", "[]") // what init leaves behind
	res, err := Run(Options{DataDir: dir, Version: "v2", Commit: "abc", Now: time.Now()})
	if err != nil || res.Taken {
		t.Fatalf("same version after the stamp: %+v %v", res, err)
	}
	res, err = Run(Options{DataDir: dir, Version: "v3", Commit: "def", Now: time.Now()})
	if err != nil || !res.Taken || res.From != "v2" {
		t.Fatalf("a later upgrade still backs up: %+v %v", res, err)
	}
}

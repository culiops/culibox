package renamex

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// NoReplace moves a name that is free and refuses one that is taken,
// whatever is there, on every OS CuliBox builds for.
func TestNoReplace(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"src", "src2", "empty"} {
		if err := os.Mkdir(filepath.Join(dir, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	fd := int(d.Fd())
	for _, taken := range []string{"empty", "file"} {
		if err := NoReplace(fd, "src", fd, taken); !errors.Is(err, syscall.EEXIST) {
			t.Fatalf("onto %s: %v, want EEXIST", taken, err)
		}
	}
	if err := NoReplace(fd, "src", fd, "free"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"free", "empty", "file", "src2"} {
		if _, err := os.Lstat(filepath.Join(dir, p)); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
}

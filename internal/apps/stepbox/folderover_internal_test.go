package stepbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Final review A m2: folderOver counts every entry (empty files, folders and
// links), says which limit was crossed, and stops walking once one is.
func TestFolderOverCountsEntries(t *testing.T) {
	base := t.TempDir()
	rel := "step"
	dir := filepath.Join(base, rel)
	for i := 0; i < 5; i++ {
		d := filepath.Join(dir, fmt.Sprintf("d%d", i))
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 4; j++ {
			os.WriteFile(filepath.Join(d, fmt.Sprintf("f%d", j)), nil, 0o600)
		}
	}
	os.Symlink("/nonexistent", filepath.Join(dir, "link"))
	// 5 folders + 20 empty files + 1 link = 26 entries, 0 bytes.
	cases := []struct {
		entries int
		want    diskOver
	}{{26, overNone}, {25, overEntries}, {1, overEntries}}
	for _, c := range cases {
		if got := folderOver(context.Background(), base, rel, 1<<30, c.entries, 64); got != c.want {
			t.Errorf("limit %d entries: got %v, want %v", c.entries, got, c.want)
		}
	}
	// Bytes still win when they are what is crossed first.
	os.WriteFile(filepath.Join(dir, "d0", "big"), make([]byte, 100), 0o600)
	if got := folderOver(context.Background(), base, rel, 50, 1000, 64); got != overBytes {
		t.Errorf("bytes over: got %v", got)
	}
}

// chain makes folders nested n deep under base/rel, through an os.Root (a path of
// that length is otherwise past what one open takes), with one 100-byte file at the bottom.
func chain(t *testing.T, base, rel string, n int) {
	t.Helper()
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	p := rel
	if err := root.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		p = filepath.Join(p, "d")
		if err := root.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.WriteFile(filepath.Join(p, "f"), make([]byte, 100), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Final re-review N2: the walk opens each folder by its path from the top, so a chain of
// folders costs more than the square of its depth (measured: 14 s at 1000 deep, 103 s at
// 2100), long enough to blind both caps. A chain nested past the depth limit is over.
func TestFolderOverCountsTooDeepANestingAsOver(t *testing.T) {
	base := t.TempDir()
	chain(t, base, "step", 20)
	if got := folderOver(context.Background(), base, "step", 1<<30, 1000, 20); got != overNone {
		t.Errorf("a chain exactly at the limit: %v", got)
	}
	if got := folderOver(context.Background(), base, "step", 1<<30, 1000, 19); got != overDepth {
		t.Errorf("a chain one past the limit: %v, want overDepth", got)
	}
}

// With the real limit, a chain of 1500 folders (about 3000 bytes of path, under PATH_MAX) is
// refused after one bounded walk, not after minutes.
func TestFolderOverStopsADeepChainInBoundedTime(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a deep chain")
	}
	base := t.TempDir()
	chain(t, base, "step", 400)
	start := time.Now()
	got := folderOver(context.Background(), base, "step", 1<<30, DefaultDiskEntries, DefaultDiskDepth)
	took := time.Since(start)
	if got != overDepth {
		t.Fatalf("a chain 400 deep: %v, want overDepth", got)
	}
	if took > 3*time.Second {
		t.Fatalf("the walk took %s: the depth limit does not bound it", took)
	}
	if DefaultDiskDepth != 128 {
		t.Fatalf("DefaultDiskDepth = %d", DefaultDiskDepth)
	}
}

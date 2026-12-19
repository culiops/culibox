package stepbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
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
		if got := folderOver(context.Background(), base, rel, 1<<30, c.entries); got != c.want {
			t.Errorf("limit %d entries: got %v, want %v", c.entries, got, c.want)
		}
	}
	// Bytes still win when they are what is crossed first.
	os.WriteFile(filepath.Join(dir, "d0", "big"), make([]byte, 100), 0o600)
	if got := folderOver(context.Background(), base, rel, 50, 1000); got != overBytes {
		t.Errorf("bytes over: got %v", got)
	}
}

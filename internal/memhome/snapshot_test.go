package memhome

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/boxread"
)

func writeF(t *testing.T, p string, b []byte) {
	t.Helper()
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
}

func openRoot(t *testing.T, d string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func names(t *testing.T, d string) []string {
	t.Helper()
	es, err := os.ReadDir(d)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func eq(a, b []string) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

func TestSyncSnapshotCopiesTopLevelMarkdown(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	writeF(t, filepath.Join(src, "MEMORY.md"), []byte("# idx\n"))
	writeF(t, filepath.Join(src, "a.md"), []byte("a"))
	writeF(t, filepath.Join(src, "b.txt"), []byte("b"))
	if err := os.Mkdir(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeF(t, filepath.Join(src, "sub", "c.md"), []byte("c"))
	res, err := SyncSnapshot(src, openRoot(t, dst))
	if err != nil {
		t.Fatal(err)
	}
	if got := names(t, dst); !eq(got, []string{"MEMORY.md", "a.md"}) {
		t.Fatalf("dst = %v", got)
	}
	if res.Files != 2 {
		t.Fatalf("Files = %d", res.Files)
	}
	fi, _ := os.Stat(filepath.Join(dst, "a.md"))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestSyncSnapshotSkipsSymlinksAndFifos(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	writeF(t, filepath.Join(src, "ok.md"), []byte("ok"))
	if err := os.Symlink("/etc/hostname", filepath.Join(src, "l.md")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(src, "f.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncSnapshot(src, openRoot(t, dst)); err != nil {
		t.Fatal(err)
	}
	if got := names(t, dst); !eq(got, []string{"ok.md"}) {
		t.Fatalf("dst = %v", got)
	}
}

func inode(t *testing.T, p string) uint64 {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Ino
}

func TestSyncSnapshotRemovesGoneFiles(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	writeF(t, filepath.Join(src, "a.md"), []byte("a"))
	writeF(t, filepath.Join(src, "b.md"), []byte("b"))
	r := openRoot(t, dst)
	if _, err := SyncSnapshot(src, r); err != nil {
		t.Fatal(err)
	}
	ino := inode(t, filepath.Join(dst, "b.md"))
	writeF(t, filepath.Join(dst, ".tmp-stale.md"), []byte("x"))
	oldT := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dst, ".tmp-stale.md"), oldT, oldT); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(src, "a.md"))
	if _, err := SyncSnapshot(src, r); err != nil {
		t.Fatal(err)
	}
	if got := names(t, dst); !eq(got, []string{"b.md"}) {
		t.Fatalf("dst = %v", got)
	}
	if inode(t, filepath.Join(dst, "b.md")) != ino {
		t.Fatal("unchanged file was rewritten")
	}
}

func TestSyncSnapshotCaps(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	writeF(t, filepath.Join(src, "MEMORY.md"), bytes.Repeat([]byte("m"), SnapshotMaxFile))
	writeF(t, filepath.Join(src, "big.md"), bytes.Repeat([]byte("x"), 300<<10))
	writeF(t, filepath.Join(src, "small.md"), []byte("s"))
	res, err := SyncSnapshot(src, openRoot(t, dst))
	if err != nil {
		t.Fatal(err)
	}
	if got := names(t, dst); !eq(got, []string{"MEMORY.md", "small.md"}) {
		t.Fatalf("dst = %v", got)
	}
	if !eq(res.Left, []string{"big.md"}) {
		t.Fatalf("Left = %v", res.Left)
	}
}

func TestSyncSnapshotTotalCapDropsLargestFirst(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	// 63 full-size files + MEMORY.md of 256 KiB = 16 MiB exactly; one more must go.
	writeF(t, filepath.Join(src, "MEMORY.md"), bytes.Repeat([]byte("m"), SnapshotMaxFile))
	for i := 0; i < 63; i++ {
		writeF(t, filepath.Join(src, fmt.Sprintf("n%02d.md", i)), bytes.Repeat([]byte("x"), SnapshotMaxFile))
	}
	writeF(t, filepath.Join(src, "tiny.md"), []byte("t"))
	res, err := SyncSnapshot(src, openRoot(t, dst))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "MEMORY.md")); err != nil {
		t.Fatal("MEMORY.md must always be taken")
	}
	if _, err := os.Stat(filepath.Join(dst, "tiny.md")); err == nil {
		// tiny is smallest so it is taken first, which pushes the last big one out.
	} else {
		t.Fatal("tiny.md should be kept")
	}
	if len(res.Left) != 1 {
		t.Fatalf("Left = %v", res.Left)
	}
	if res.Files != 64 {
		t.Fatalf("Files = %d", res.Files)
	}
}

func TestSyncSnapshotUpdatesInPlace(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	writeF(t, filepath.Join(src, "a.md"), []byte("one"))
	r := openRoot(t, dst)
	if _, err := SyncSnapshot(src, r); err != nil {
		t.Fatal(err)
	}
	writeF(t, filepath.Join(src, "a.md"), []byte("two"))
	if _, err := SyncSnapshot(src, r); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dst, "a.md"))
	if err != nil || string(b) != "two" {
		t.Fatalf("got %q %v", b, err)
	}
	if got := names(t, dst); !eq(got, []string{"a.md"}) {
		t.Fatalf("dst = %v", got)
	}
}

func TestWriteReplaceInterleavedWritersBothComplete(t *testing.T) {
	d := t.TempDir()
	r := openRoot(t, d)
	inner := false
	hookBeforeRename = func() {
		if inner {
			return
		}
		inner = true
		if err := writeReplace(r, "a.md", []byte("second writer")); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { hookBeforeRename = nil })
	if err := writeReplace(r, "a.md", []byte("first writer")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(d, "a.md"))
	if err != nil || (string(b) != "first writer" && string(b) != "second writer") {
		t.Fatalf("got %q %v", b, err)
	}
	if got := names(t, d); !eq(got, []string{"a.md"}) {
		t.Fatalf("temp left over: %v", got)
	}
}

func TestSyncSnapshotSweepsOnlyStaleTemps(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	writeF(t, filepath.Join(src, "a.md"), []byte("a"))
	for _, n := range []string{".tmp-fresh", ".culibox-fresh.tmp", ".tmp-old", ".culibox-old.tmp"} {
		writeF(t, filepath.Join(dst, n), []byte("x"))
	}
	old := time.Now().Add(-11 * time.Minute)
	for _, n := range []string{".tmp-old", ".culibox-old.tmp"} {
		if err := os.Chtimes(filepath.Join(dst, n), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SyncSnapshot(src, openRoot(t, dst)); err != nil {
		t.Fatal(err)
	}
	if got := names(t, dst); !eq(got, []string{".culibox-fresh.tmp", ".tmp-fresh", "a.md"}) {
		t.Fatalf("dst = %v", got)
	}
}

func TestSyncSnapshotHugeDirKeepsMemoryIndex(t *testing.T) {
	old := snapListMax
	snapListMax = 2
	t.Cleanup(func() { snapListMax = old })
	src, dst := t.TempDir(), t.TempDir()
	writeF(t, filepath.Join(src, "MEMORY.md"), []byte("# idx\n"))
	sroot := openRoot(t, src)
	// add files until MEMORY.md is beyond the first two entries the listing returns
	beyond := false
	for i := 0; i < 300 && !beyond; i++ {
		writeF(t, filepath.Join(src, fmt.Sprintf("n%03d.md", i)), []byte("x"))
		es, _, _ := boxread.ReadDirIn(sroot, ".", 2)
		beyond = true
		for _, e := range es {
			if e.Name == "MEMORY.md" {
				beyond = false
			}
		}
	}
	if !beyond {
		t.Fatal("could not place MEMORY.md beyond the listing limit")
	}
	res, err := SyncSnapshot(src, openRoot(t, dst))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "MEMORY.md")); err != nil || string(b) != "# idx\n" {
		t.Fatalf("MEMORY.md = %q %v", b, err)
	}
	found := false
	for _, l := range res.Left {
		if l == SnapshotOverflow {
			found = true
		}
	}
	if !found {
		t.Fatalf("overflow not recorded: %v", res.Left)
	}
}

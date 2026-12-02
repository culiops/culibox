package health

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const mib = int64(1) << 20

type walkResult struct {
	bytes      int64
	unreadable int
	mounts     int
}

func walkAll(t *testing.T, ctx context.Context, root string) (walkResult, error) {
	t.Helper()
	var r walkResult
	err := walkTree(ctx, root, map[[2]uint64]bool{},
		func(rel string, isDir bool, blocks int64) { r.bytes += blocks * 512 },
		func(rel string, kind skipKind) {
			switch kind {
			case skipUnreadable:
				r.unreadable++
			case skipMount:
				r.mounts++
			}
		})
	return r, err
}

func writeFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWalkUsesBlocksNotSize(t *testing.T) {
	root := t.TempDir()
	f, err := os.Create(filepath.Join(root, "sparse.img"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 30); err != nil {
		t.Skipf("filesystem cannot make a sparse file: %v", err)
	}
	f.Close()
	r, err := walkAll(t, context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if r.bytes >= mib {
		t.Fatalf("sparse 1 GiB file counted %d bytes, want < 1 MiB", r.bytes)
	}
}

func TestWalkHardLinkOnce(t *testing.T) {
	root := t.TempDir()
	orig := filepath.Join(root, "a")
	writeFile(t, orig, int(mib))
	for _, n := range []string{"b", "c", "d"} {
		if err := os.Link(orig, filepath.Join(root, n)); err != nil {
			t.Skipf("hard links unsupported: %v", err)
		}
	}
	r, err := walkAll(t, context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	// 1 MiB once, plus the root dir's own block(s); never ~4 MiB.
	if r.bytes < mib || r.bytes > mib+64*1024 {
		t.Fatalf("1 MiB file with 3 links counted %d bytes, want about 1 MiB", r.bytes)
	}
}

func TestWalkNoSymlinkFollow(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "big"), int(4*mib))
	root := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "big"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "dirlink")); err != nil {
		t.Fatal(err)
	}
	r, err := walkAll(t, context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if r.bytes > 64*1024 {
		t.Fatalf("symlinks to 4 MiB counted %d bytes, want about 0", r.bytes)
	}
}

func TestWalkUnreadableCounted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 directory")
	}
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "ok", "f"), int(mib))
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	r, err := walkAll(t, context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if r.unreadable != 1 {
		t.Fatalf("unreadable = %d, want 1", r.unreadable)
	}
	if r.bytes < mib {
		t.Fatalf("readable files missing from the total: %d bytes", r.bytes)
	}
}

func TestWalkSkipReportsRelOfUnreadableDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 directory")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "accounts", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	var got []string
	err := walkTree(context.Background(), root, map[[2]uint64]bool{},
		func(string, bool, int64) {},
		func(rel string, kind skipKind) { got = append(got, rel) })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != filepath.Join("accounts", "locked") {
		t.Fatalf("skip events = %v, want [accounts/locked]", got)
	}
}

func TestWalkStopsOnCancel(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"a", "b", "c", "d"} {
		writeFile(t, filepath.Join(root, n), 4096)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var entries int
	err := walkTree(ctx, root, map[[2]uint64]bool{},
		func(rel string, isDir bool, blocks int64) {
			entries++
			if entries == 2 {
				cancel()
			}
		}, func(string, skipKind) {})
	if err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if entries >= 5 {
		t.Fatalf("walk went on after cancel: %d entries", entries)
	}
}

func TestWalkMountCounted(t *testing.T) {
	// A mount cannot be made without privileges: walk /dev, which holds
	// /dev/shm (and often /dev/pts) on another filesystem.
	dev, err := os.Lstat("/dev")
	if err != nil {
		t.Skip("no /dev")
	}
	shm, err := os.Lstat("/dev/shm")
	if err != nil || shm.Sys().(*syscall.Stat_t).Dev == dev.Sys().(*syscall.Stat_t).Dev {
		t.Skip("/dev/shm is not a separate filesystem here")
	}
	r, err := walkAll(t, context.Background(), "/dev")
	if err != nil {
		t.Fatal(err)
	}
	if r.mounts < 1 {
		t.Fatalf("mounts = %d, want >= 1 (/dev/shm)", r.mounts)
	}
}

func TestMeasureNamesNeverLeak(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "accounts", "AKIAPLANTEDSECRET.json"), 4096)
	writeFile(t, filepath.Join(root, "boxstate", "ab-box-1", ".claude", "acme-secret-repo", "x"), 4096)
	writeFile(t, filepath.Join(root, "boxstate", ".kept", "customer-prod-keys", "y"), 4096)
	writeFile(t, filepath.Join(root, "config.json"), 100)
	cats, partial := MeasureDataDir(context.Background(), root, nil)
	if partial {
		t.Fatal("partial on a small tree")
	}
	b, err := json.Marshal(cats)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"AKIAPLANTEDSECRET", "acme-secret-repo", "customer-prod-keys"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("category JSON leaks %q: %s", bad, b)
		}
	}
	byKey := map[string]Category{}
	for _, c := range cats {
		byKey[c.Key] = c
	}
	for _, k := range []string{"accounts", "boxstate.homes", "boxstate.kept"} {
		if byKey[k].Bytes < 4096 {
			t.Errorf("%s = %d bytes, want >= 4096", k, byKey[k].Bytes)
		}
	}
}

func TestMeasureDataDirShape(t *testing.T) {
	root := t.TempDir()
	cats, partial := MeasureDataDir(context.Background(), root, nil)
	if partial {
		t.Fatal("partial on an empty tree")
	}
	var keys []string
	for _, c := range cats {
		keys = append(keys, c.Key)
	}
	want := CategoryKeys[:len(CategoryKeys)-1]
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("keys = %v, want %v (CategoryKeys without clones)", keys, want)
	}
	// A cancelled walk still returns every category, never nil.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cats, partial = MeasureDataDir(ctx, root, nil)
	if !partial || cats == nil || len(cats) != len(want) {
		t.Fatalf("cancelled: partial=%v cats=%v", partial, cats)
	}
	b, _ := json.Marshal(cats)
	if strings.HasPrefix(string(b), "null") {
		t.Fatal("categories marshal as null")
	}
}

func TestMeasureCancelKeepsBytesSoFar(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "store", "a"), int(mib))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cats, partial := MeasureDataDir(ctx, root, nil)
	if !partial {
		t.Fatal("partial = false on a cancelled context")
	}
	if len(cats) == 0 {
		t.Fatal("no categories returned")
	}
}

func TestMeasureAttributesBytesAndSkips(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "store", "a"), int(mib))
	writeFile(t, filepath.Join(root, "audit.db"), int(mib))
	writeFile(t, filepath.Join(root, "audit.db-wal"), int(mib))
	writeFile(t, filepath.Join(root, "service.log"), 4096)
	writeFile(t, filepath.Join(root, "x.bak"), 4096)
	cats, _ := MeasureDataDir(context.Background(), root, nil)
	by := map[string]Category{}
	for _, c := range cats {
		by[c.Key] = c
	}
	if by["store"].Bytes < mib || by["store"].Bytes > mib+64*1024 {
		t.Errorf("store = %d", by["store"].Bytes)
	}
	if by["databases"].Bytes < 2*mib {
		t.Errorf("databases = %d, want >= 2 MiB", by["databases"].Bytes)
	}
	if by["logs"].Bytes < 4096 || by["backups"].Bytes < 4096 {
		t.Errorf("logs=%d backups=%d", by["logs"].Bytes, by["backups"].Bytes)
	}
	// The root folder's own blocks land in other. APFS gives a small
	// directory 0 blocks, so the expectation is the folder's own stat.
	fi, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := fi.Sys().(*syscall.Stat_t).Blocks * 512; by["other"].Bytes < want {
		t.Errorf("other = %d, want at least the root dir's own blocks %d", by["other"].Bytes, want)
	}
}

func TestMeasureUnreadableAttributedToItsCategory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 directory")
	}
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "store", "a"), 4096)
	locked := filepath.Join(root, "accounts", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	cats, _ := MeasureDataDir(context.Background(), root, nil)
	by := map[string]Category{}
	for _, c := range cats {
		by[c.Key] = c
	}
	if by["accounts"].Unreadable != 1 || by["store"].Unreadable != 0 || by["other"].Unreadable != 0 {
		t.Fatalf("unreadable accounts=%d store=%d other=%d, want 1/0/0",
			by["accounts"].Unreadable, by["store"].Unreadable, by["other"].Unreadable)
	}
}

func TestMeasureExtraDB(t *testing.T) {
	root := t.TempDir()
	out := t.TempDir()
	writeFile(t, filepath.Join(out, "an.db"), int(mib))
	writeFile(t, filepath.Join(out, "an.db-wal"), int(mib))
	inside := filepath.Join(root, "analytics.db")
	writeFile(t, inside, int(mib))
	extra := []string{
		filepath.Join(out, "an.db"), filepath.Join(out, "an.db-wal"),
		filepath.Join(out, "an.db-shm"), // absent: not an error
		inside,                          // inside root: already counted
	}
	cats, _ := MeasureDataDir(context.Background(), root, extra)
	by := map[string]Category{}
	for _, c := range cats {
		by[c.Key] = c
	}
	d := by["databases"]
	if d.Bytes < 3*mib || d.Bytes > 3*mib+64*1024 {
		t.Errorf("databases = %d, want about 3 MiB (inside file once)", d.Bytes)
	}
	if d.Unreadable != 0 {
		t.Errorf("absent -shm counted unreadable: %d", d.Unreadable)
	}
}

func TestMeasureClonesDedupe(t *testing.T) {
	base := t.TempDir()
	a := filepath.Join(base, "a")
	b := filepath.Join(base, "b")
	writeFile(t, filepath.Join(a, "f"), int(mib))
	writeFile(t, filepath.Join(a, "sub", "g"), int(mib))
	writeFile(t, filepath.Join(b, "h"), int(mib))
	c, partial := MeasureClones(context.Background(), []string{a, a + "/", filepath.Join(a, "sub"), b})
	if partial {
		t.Fatal("partial")
	}
	if c.Key != "clones" || c.Count != 2 {
		t.Fatalf("key=%q count=%d, want clones/2", c.Key, c.Count)
	}
	// a (2 MiB incl. sub, once) + b (1 MiB) + directory blocks.
	if c.Bytes < 3*mib || c.Bytes > 3*mib+256*1024 {
		t.Fatalf("bytes = %d, want about 3 MiB (sub counted once)", c.Bytes)
	}
}

func TestMeasureClonesEmpty(t *testing.T) {
	c, partial := MeasureClones(context.Background(), nil)
	if partial || c.Key != "clones" || c.Count != 0 || c.Bytes != 0 {
		t.Fatalf("got %+v partial=%v", c, partial)
	}
}

func TestMeasureClonesMissingDirNotUnreadable(t *testing.T) {
	c, _ := MeasureClones(context.Background(), []string{filepath.Join(t.TempDir(), "gone")})
	if c.Unreadable != 0 {
		t.Fatalf("a removed clone folder counted unreadable: %+v", c)
	}
}

func TestWalkVanishedEntryNotUnreadable(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a"), 4096)
	writeFile(t, filepath.Join(root, "b"), 4096)
	writeFile(t, filepath.Join(root, "c", "f"), 4096)
	var skips []string
	err := walkTree(context.Background(), root, map[[2]uint64]bool{},
		func(rel string, isDir bool, blocks int64) {
			// The root listing is already read: "b" and "c" vanish before
			// the walk reaches them.
			if rel == "a" {
				os.Remove(filepath.Join(root, "b"))
				os.RemoveAll(filepath.Join(root, "c"))
			}
		},
		func(rel string, kind skipKind) { skips = append(skips, rel) })
	if err != nil {
		t.Fatal(err)
	}
	if len(skips) != 0 {
		t.Fatalf("vanished entries reported as skipped: %v", skips)
	}
}

func TestWalkDirVanishedBeforeListingNotUnreadable(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "d", "f"), 4096)
	var skips []string
	err := walkTree(context.Background(), root, map[[2]uint64]bool{},
		func(rel string, isDir bool, blocks int64) {
			// "d" is added, then removed before WalkDir lists it.
			if rel == "d" {
				os.RemoveAll(filepath.Join(root, "d"))
			}
		},
		func(rel string, kind skipKind) { skips = append(skips, rel) })
	if err != nil {
		t.Fatal(err)
	}
	if len(skips) != 0 {
		t.Fatalf("vanished directory reported as skipped: %v", skips)
	}
}

// A data folder reached through a link (macOS /var is /private/var): an
// extra database file named through the link but inside the folder is
// counted once, not again as an outside file.
func TestMeasureExtraDBInsideThroughLink(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	writeFile(t, filepath.Join(real, "analytics.db"), int(mib))
	cats, _ := MeasureDataDir(context.Background(), link, []string{filepath.Join(link, "analytics.db")})
	for _, c := range cats {
		if c.Key == "databases" && (c.Bytes < mib || c.Bytes > mib+64*1024) {
			t.Errorf("databases = %d, want about 1 MiB (counted once)", c.Bytes)
		}
	}
}

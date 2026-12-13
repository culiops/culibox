package clone

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"
)

// The host review's example (#410): a folder share that holds a tracked file and
// an ignored one is not named, as the copy lacks the ignored one and Stop sharing
// would take it from the box. A folder share whose every file is HEAD's still is.
func TestTrackedSharesMixedFolderIsNotNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{
		".claude/settings.json": "{}",
		"docs/a.md":             "a",
		"docs/sub/b.md":         "b",
		".gitignore":            ".claude/settings.local.json\n",
	})
	writeTracked(t, of, ".claude/settings.local.json", `{"local":true}`)
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{".claude", "docs", ".claude/settings.json"}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []TrackedShare{{"docs", 2}, {".claude/settings.json", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTrackedSharesUntrackedFileIsNotNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"docs/a.md": "a", "other/b.md": "b"})
	writeTracked(t, of, "docs/deep/new.md", "n") // untracked, not ignored
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"docs", "other"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"other", 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The copy has HEAD's version: a tracked file with edits not committed is not
// what the share shows, alone or inside a folder share.
func TestTrackedSharesUncommittedEditIsNotNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"CLAUDE.md": "c", "docs/a.md": "a", "keep/k.md": "k"})
	writeTracked(t, of, "CLAUDE.md", "c, edited")
	writeTracked(t, of, "docs/a.md", "a, edited")
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"CLAUDE.md", "docs", "keep"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"keep", 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// A tracked file deleted on the host leaves the share showing less than the
// copy holds; the copy still has everything the share shows.
func TestTrackedSharesDeletedTrackedFileStillNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"docs/a.md": "a", "docs/b.md": "b"})
	if err := os.Remove(filepath.Join(of, "docs/b.md")); err != nil {
		t.Fatal(err)
	}
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"docs"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"docs", 2}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// A share missing on the host cannot be checked: not named.
func TestTrackedSharesMissingOnHostIsNotNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"CLAUDE.md": "c"})
	if err := os.Remove(filepath.Join(of, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"CLAUDE.md"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want empty", got, err)
	}
}

// A symlink inside a folder share is checked by its target: the same tracked
// link is in the copy, a changed or untracked one is not. A share that is itself
// a symlink is not named (the box would see what it points at).
func TestTrackedSharesSymlinks(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"docs/a.md": "a", "other/x.md": "x", "real.md": "r"})
	link := func(target, at string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(of, at)); err != nil {
			t.Fatal(err)
		}
	}
	link("a.md", "docs/l.md")
	link("../real.md", "LINK.md")
	fixtureGit(t, of, "add", "-A")
	fixtureGit(t, of, "commit", "-q", "-m", "links")
	link("x.md", "other/untracked-link")
	ctx := context.Background()
	got, err := TrackedShares(ctx, g, of, testNoCopy, []string{"docs", "other", "LINK.md"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"docs", 2}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// the tracked link now points elsewhere: not HEAD's
	if err := os.Remove(filepath.Join(of, "docs/l.md")); err != nil {
		t.Fatal(err)
	}
	link("../real.md", "docs/l.md")
	got, err = TrackedShares(ctx, g, of, testNoCopy, []string{"docs"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("changed link: got %v, %v; want empty", got, err)
	}
}

// A file that is neither regular nor a symlink (a FIFO here) is not in the copy.
// The walk does not open it, so it cannot block on it.
func TestTrackedSharesFIFOIsNotNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"docs/a.md": "a"})
	if err := syscall.Mkfifo(filepath.Join(of, "docs/pipe"), 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"docs"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want empty", got, err)
	}
}

// A file whose type changed from HEAD's (a tracked file is now a folder, a
// tracked link is now a file) is not HEAD's.
func TestTrackedSharesKindChangeIsNotNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"docs/a.md": "a"})
	if err := os.Symlink("a.md", filepath.Join(of, "docs/l")); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, of, "add", "-A")
	fixtureGit(t, of, "commit", "-q", "-m", "link")
	if err := os.Remove(filepath.Join(of, "docs/l")); err != nil {
		t.Fatal(err)
	}
	writeTracked(t, of, "docs/l", "a.md") // same bytes as the link's target, but a file
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"docs"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want empty", got, err)
	}
}

// A share that cannot be checked whole within the budget is not named; one that
// fits is.
func TestCopyHoldsBudget(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"docs/a.md": "aaaa", "docs/b.md": "bbbb"})
	m := newShareMatcher([]string{"docs"}, false)
	m.collect = true
	out, err := g.Run(context.Background(), of, CleanEnv(), hardened("ls-tree", "-r", "-z", "--full-tree", "HEAD")...)
	if err != nil {
		t.Fatal(err)
	}
	m.Write(out)
	m.flush()
	root, err := os.OpenRoot(of)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	ctx := context.Background()
	for _, c := range []struct {
		b    verifyBudget
		want bool
	}{
		{verifyBudget{entries: 2, bytes: 8}, true},
		{verifyBudget{entries: 1, bytes: 8}, false},
		{verifyBudget{entries: 2, bytes: 7}, false},
	} {
		b := c.b
		if got := m.copyHolds(ctx, root, "docs", &b); got != c.want {
			t.Errorf("budget %+v: got %v, want %v", c.b, got, c.want)
		}
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if m.copyHolds(cctx, root, "docs", &verifyBudget{entries: 9, bytes: 99}) {
		t.Error("a cancelled walk named the share")
	}
}

// A tree record too long to read may be any share's file or submodule: the
// answer is not whole, so nothing is named (#410 host review).
func TestTrackedSharesDroppedRecordNamesNothing(t *testing.T) {
	t.Parallel()
	m := newShareMatcher([]string{"docs"}, false)
	m.Write(append([]byte("100644 blob 1\tdocs/"), bytes.Repeat([]byte{'x'}, maxTrackedName)...))
	m.Write([]byte("\x00100644 blob 1\tdocs/ok\x00"))
	m.flush()
	if !m.dropped {
		t.Error("a dropped record is not marked")
	}
	split := newShareMatcher([]string{"docs"}, false)
	long := append([]byte("100644 blob 1\tdocs/"), bytes.Repeat([]byte{'x'}, maxTrackedName)...)
	split.Write(long[:100])
	split.Write(long[100:])
	split.Write([]byte{0})
	split.flush()
	if !split.dropped {
		t.Error("a dropped record split across writes is not marked")
	}
}

// Two tracked names that fold to one (a case-only pair in git) cannot be told
// apart on a folding file system: neither is checked as HEAD's.
func TestCopyHoldsFoldAmbiguous(t *testing.T) {
	t.Parallel()
	m := newShareMatcher([]string{"docs"}, true)
	m.collect = true
	m.Write([]byte("100644 blob 1\tdocs/A.md\x00100644 blob 2\tdocs/a.md\x00"))
	m.flush()
	if _, ok := m.head("docs/a.md"); ok {
		t.Error("a case-only pair is taken as one tracked file")
	}
}

// A chmod not committed is an edit the copy lacks (git's mode is the owner's
// execute bit): not named either way. A committed executable that is still one
// is named.
func TestTrackedSharesUncommittedModeIsNotNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"scripts/run.sh": "echo", "bin/tool": "t", "keep/x": "x"})
	if err := os.Chmod(filepath.Join(of, "keep/x"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, of, "add", "-A")
	fixtureGit(t, of, "commit", "-q", "-m", "exec")
	if err := os.Chmod(filepath.Join(of, "scripts/run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"scripts", "keep"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"keep", 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if err := os.Chmod(filepath.Join(of, "keep/x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = TrackedShares(context.Background(), g, of, testNoCopy, []string{"keep"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("exec bit dropped: got %v, %v; want empty", got, err)
	}
}

// An empty folder inside a share is not in the copy (git makes no empty
// folder). The share folder itself holding only tracked files is fine.
func TestTrackedSharesEmptySubfolderIsNotNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"docs/a.md": "a"})
	if err := os.MkdirAll(filepath.Join(of, "docs/empty/deeper"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"docs"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want empty", got, err)
	}
}

// testNoCopy is a copy location that does not exist: a copy not made yet.
const testNoCopy = "/nonexistent/culibox-test-copy-410"

// Once the copy exists, HEAD is not what it holds: a later start moves only its
// base branch, by fast-forward. A share is named only when the copy also holds
// every file the host share shows (#410 rework, founder pick 2026-12-07).
func TestTrackedSharesExistingCopyMustHoldEveryFile(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"CLAUDE.md": "c", ".claude/a.md": "a", "docs/x.md": "x"})
	dir := filepath.Join(t.TempDir(), "copy")
	fixtureGit(t, filepath.Dir(dir), "clone", "-q", of, dir)
	// the host commits a new file after the copy was made
	writeTracked(t, of, ".claude/b.md", "b")
	fixtureGit(t, of, "add", "-A")
	fixtureGit(t, of, "commit", "-q", "-m", "later")
	// the copy changed CLAUDE.md on its own branch
	writeTracked(t, dir, "CLAUDE.md", "box edit")
	ctx := context.Background()
	shares := []string{"CLAUDE.md", ".claude", "docs"}
	got, err := TrackedShares(ctx, g, of, dir, shares, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"docs", 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("existing copy: got %v, want %v", got, want)
	}
	// no copy yet: HEAD is what it will hold
	got, err = TrackedShares(ctx, g, of, filepath.Join(t.TempDir(), "not-yet"), shares, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"CLAUDE.md", 1}, {".claude", 2}, {"docs", 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("no copy: got %v, want %v", got, want)
	}
	// the copy's file swapped for a symlink to the host's: not HEAD's kind
	if err := os.Remove(filepath.Join(dir, "docs/x.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(of, "docs/x.md"), filepath.Join(dir, "docs/x.md")); err != nil {
		t.Fatal(err)
	}
	got, err = TrackedShares(ctx, g, of, dir, []string{"docs"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("copy holds a symlink: got %v, %v; want empty", got, err)
	}
	// a copy location that is not a folder cannot hold the share
	file := filepath.Join(t.TempDir(), "file")
	writeTracked(t, filepath.Dir(file), "file", "f")
	if got, err := TrackedShares(ctx, g, of, file, []string{"docs"}, false); err == nil && len(got) != 0 {
		t.Errorf("copy is a file: got %v; want an error or empty", got)
	}
}

// The copy folder gets create.go's guards before it is read (#410 security
// review): a copy that is a symlink (here to the repo, which would name every
// share), a symlink above it, or a FIFO in its place names nothing, and the FIFO
// does not hang the call.
func TestTrackedSharesCopyGuards(t *testing.T) {
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"CLAUDE.md": "c", "docs/x.md": "x"})
	ctx := context.Background()
	shares := []string{"CLAUDE.md", "docs"}
	base := t.TempDir()

	link := filepath.Join(base, "copy-link")
	if err := os.Symlink(of, link); err != nil {
		t.Fatal(err)
	}
	if got, err := TrackedShares(ctx, g, of, link, shares, false); err == nil || len(got) != 0 {
		t.Errorf("copy is a symlink to the repo: got %v, %v; want a refusal", got, err)
	}

	realParent := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(realParent, "copy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realParent, filepath.Join(base, "via")); err != nil {
		t.Fatal(err)
	}
	if got, err := TrackedShares(ctx, g, of, filepath.Join(base, "via", "copy"), shares, false); err == nil || len(got) != 0 {
		t.Errorf("a symlink above the copy: got %v, %v; want a refusal", got, err)
	}

	fifo := filepath.Join(base, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		got, err := TrackedShares(ctx, g, of, fifo, shares, false)
		if len(got) != 0 {
			t.Errorf("copy is a FIFO: got %v; want nothing named", got)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("copy is a FIFO: no refusal")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a FIFO in the copy's place hung the call")
	}
}

// A folder of the copy that is a symlink (even to a folder with the same
// files) is not HEAD's tree: the share is not named.
func TestTrackedSharesCopyFolderSymlinkIsNotNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"docs/x.md": "x", "keep/k.md": "k"})
	dir := filepath.Join(t.TempDir(), "copy")
	fixtureGit(t, filepath.Dir(dir), "clone", "-q", of, dir)
	if err := os.Rename(filepath.Join(dir, "docs"), filepath.Join(dir, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(dir, "docs")); err != nil {
		t.Fatal(err)
	}
	got, err := TrackedShares(context.Background(), g, of, dir, []string{"docs", "keep"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"keep", 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

package clone

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// trackedRepo makes a repo whose first commit holds files (path -> content),
// with an author set by fixtureGit.
func trackedRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	of := filepath.Join(t.TempDir(), "of")
	if err := os.MkdirAll(of, 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, of, "init", "-q")
	for p, body := range files {
		writeTracked(t, of, p, body)
	}
	if len(files) > 0 {
		fixtureGit(t, of, "add", "-A")
		fixtureGit(t, of, "commit", "-q", "-m", "c")
	}
	return of
}

func writeTracked(t *testing.T, root, p, body string) {
	t.Helper()
	full := filepath.Join(root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTrackedSharesFileAndFolder(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{
		"CLAUDE.md":         "c",
		"docs/notes/a.md":   "a",
		"docs/notes/x/b.md": "b",
		".gitignore":        "local/\n",
	})
	writeTracked(t, of, "local/k.txt", "k") // ignored, untracked
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"CLAUDE.md", "docs/notes", "local", "missing"}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []TrackedShare{{"CLAUDE.md", 1}, {"docs/notes", 2}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// hardened and clean-env, like every host git call
	if len(g.calls) == 0 {
		t.Fatal("no git call recorded")
	}
	prefix := hardened()
	for _, c := range g.calls {
		if c.dir != of {
			t.Errorf("git call %v ran in %q", c.args, c.dir)
		}
		if len(c.args) < len(prefix) || !reflect.DeepEqual(c.args[:len(prefix)], prefix) {
			t.Errorf("git call %v does not start with the hardened flags %v", c.args, prefix)
		}
		if !reflect.DeepEqual(c.env, CleanEnv()) {
			t.Errorf("git call %v ran with env %v, want CleanEnv()", c.args, c.env)
		}
	}
}

func TestTrackedSharesOrderFollowsShares(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"a": "a", "b": "b"})
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"b", "a"}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []TrackedShare{{"b", 1}, {"a", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTrackedSharesComponentPrefix(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"docs/x.md": "x"})
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"doc"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want empty", got, err)
	}
}

func TestTrackedSharesFold(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"CLAUDE.md": "c", "docs/notes/a.md": "a"})
	ctx := context.Background()
	got, err := TrackedShares(ctx, g, of, testNoCopy, []string{"claude.md"}, false)
	if err != nil || len(got) != 0 {
		t.Errorf("fold false: got %v, %v; want empty", got, err)
	}
	got, err = TrackedShares(ctx, g, of, testNoCopy, []string{"claude.md", "Docs/Notes"}, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []TrackedShare{{"claude.md", 1}, {"Docs/Notes", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fold true: got %v, want %v", got, want)
	}
}

func TestTrackedSharesNoCommit(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, nil)
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"a"}, false)
	if got != nil || err != nil {
		t.Errorf("got %v, %v; want nil, nil", got, err)
	}
}

func TestTrackedSharesOddNames(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"a b/é*.md": "x", "a b/plain": "y"})
	ctx := context.Background()
	got, err := TrackedShares(ctx, g, of, testNoCopy, []string{"a b", "a b/é*.md", "a b/*"}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []TrackedShare{{"a b", 2}, {"a b/é*.md", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// runOnlyGit is a Git that is not a StreamGit: the listing comes back whole. It
// still takes stdin, as the attribute check needs.
type runOnlyGit struct{ g Git }

func (r runOnlyGit) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	return r.g.(StdinGit).RunStdin(ctx, dir, env, stdin, args...)
}

func (r runOnlyGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return r.g.Run(ctx, dir, env, args...)
}

func TestTrackedSharesStreamsFromExecGit(t *testing.T) {
	t.Parallel()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	var _ StreamGit = g
	of := trackedRepo(t, map[string]string{"docs/a.md": "a", "docs/b.md": "b", "a b/é*.md": "x"})
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"docs", "a b"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"docs", 2}, {"a b", 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTrackedSharesWithoutStreaming(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"docs/a.md": "a", "docs/b.md": "b"})
	got, err := TrackedShares(context.Background(), runOnlyGit{g}, of, testNoCopy, []string{"docs"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"docs", 2}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestShareMatcherSplitWrites(t *testing.T) {
	t.Parallel()
	m := newShareMatcher([]string{"docs"}, false)
	for _, p := range []string{"100644 blob 1\tdo", "cs/a.md\x00100644 blob 1\tdo", "cs/b", ".md\x00100644 blob 1\tdocsx/c\x00", "100644 blob 1\tdocs/tail"} {
		m.Write([]byte(p))
	}
	m.flush()
	if m.counts[0] != 3 {
		t.Errorf("count = %d, want 3", m.counts[0])
	}
}

func TestShareMatcherDropsOverlongRecord(t *testing.T) {
	t.Parallel()
	m := newShareMatcher([]string{"docs"}, false)
	const hdr = "100644 blob 1\tdocs/"
	long := make([]byte, maxTrackedName+10)
	copy(long, hdr)
	for i := len(hdr); i < len(long); i++ {
		long[i] = 'x'
	}
	m.Write(long[:maxTrackedName-1])
	m.Write(long[maxTrackedName-1:])
	m.Write([]byte("\x00100644 blob 1\tdocs/ok\x00"))
	m.flush()
	if m.counts[0] != 1 {
		t.Errorf("count = %d, want 1 (the long record dropped, the next kept)", m.counts[0])
	}
}

func TestShareMatcherDropsOverlongRecordWrittenWhole(t *testing.T) {
	t.Parallel()
	m := newShareMatcher([]string{"docs"}, false)
	long := append([]byte("100644 blob 1\tdocs/"), bytes.Repeat([]byte{'x'}, maxTrackedName)...)
	m.Write(append(long, "\x00100644 blob 1\tdocs/ok\x00"...))
	m.flush()
	if m.counts[0] != 1 {
		t.Errorf("count = %d, want 1 (the long record dropped, the next kept)", m.counts[0])
	}
}

type failGit struct{ t *testing.T }

func (f failGit) Run(context.Context, string, []string, ...string) ([]byte, error) {
	f.t.Error("git ran with no shares")
	return nil, nil
}

func TestTrackedSharesNoShares(t *testing.T) {
	t.Parallel()
	for _, s := range [][]string{nil, {}} {
		got, err := TrackedShares(context.Background(), failGit{t}, "/nowhere", testNoCopy, s, false)
		if got != nil || err != nil {
			t.Errorf("got %v, %v; want nil, nil", got, err)
		}
	}
}

func TestShareMatcherGitlinkRecord(t *testing.T) {
	t.Parallel()
	m := newShareMatcher([]string{"vendor/lib", "vendor", "vendor/README", "other"}, false)
	m.Write([]byte("100644 blob 1\tvendor/README\x00160000 commit 2\tvendor/lib\x00100644 blob 3\tother/a\x00"))
	m.flush()
	if want := []bool{true, true, false, false}; !reflect.DeepEqual(m.blocked, want) {
		t.Errorf("blocked = %v, want %v", m.blocked, want)
	}
	// the gitlink is never a file
	if want := []int{0, 1, 1, 1}; !reflect.DeepEqual(m.counts, want) {
		t.Errorf("counts = %v, want %v", m.counts, want)
	}
}

func TestShareMatcherPathBoundMarksUnverified(t *testing.T) {
	t.Parallel()
	m := newShareMatcher([]string{"docs", "other"}, false)
	m.collect = true
	for i := 0; i < maxFilterPaths; i++ {
		m.paths = append(m.paths, "x")
	}
	m.Write([]byte("100644 blob 1\tdocs/a.md\x00"))
	if want := []bool{true, false}; !reflect.DeepEqual(m.unverified, want) {
		t.Errorf("unverified = %v, want %v", m.unverified, want)
	}
}

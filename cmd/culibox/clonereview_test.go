package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/handback"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

// reviewRepo is a real host repo: main with a.txt, and a box/b branch that
// changes the files given. git runs setup commands; run() is the repo's tip.
type reviewRepo struct {
	t    *testing.T
	bin  string
	of   string
	home string
}

func (r *reviewRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command(r.bin, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = r.of
	cmd.Env = []string{"HOME=" + r.t.TempDir(), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *reviewRepo) write(rel, content string) {
	r.t.Helper()
	p := filepath.Join(r.of, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git("add", "-f", "--", rel)
}

// boxBranch commits files on box/<name> (made from main's tip, or from the
// branch's own tip when it exists) and returns to main.
func (r *reviewRepo) boxBranch(name string, files map[string]string) string {
	r.t.Helper()
	if r.git("branch", "--list", "box/"+name) != "" {
		r.git("checkout", "-q", "box/"+name)
	} else {
		r.git("checkout", "-q", "-b", "box/"+name, "main")
	}
	for rel, c := range files {
		r.write(rel, c)
	}
	r.git("commit", "-q", "-m", "box")
	tip := r.git("rev-parse", "HEAD")
	r.git("checkout", "-q", "main")
	return tip
}

func newReviewRepo(t *testing.T) *reviewRepo {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	r := &reviewRepo{t: t, bin: bin, of: filepath.Join(t.TempDir(), "repo"), home: t.TempDir()}
	if err := os.MkdirAll(r.of, 0o755); err != nil {
		t.Fatal(err)
	}
	r.git("init", "-q", "-b", "main")
	r.write("a.txt", "a\n")
	r.git("commit", "-q", "-m", "base")
	return r
}

// argLog is a StreamGit over the real git that remembers every argument list.
type argLog struct {
	clone.ExecGit
	mu    sync.Mutex
	calls [][]string
	envs  [][]string // the whole environment of each Run, in call order
}

func (a *argLog) note(args []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, append([]string{}, args...))
}

func (a *argLog) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	a.note(args)
	a.mu.Lock()
	a.envs = append(a.envs, append([]string{}, env...))
	a.mu.Unlock()
	return a.ExecGit.Run(ctx, dir, env, args...)
}

func (a *argLog) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	a.note(args)
	return a.ExecGit.Stream(ctx, dir, env, stdin, stdout, args...)
}

// reviewFix is a cloneReview of profile "cl" over repo, with a hand-back store.
type reviewFix struct {
	c     *cloneReview
	r     *reviewRepo
	store handback.Store
	git   *argLog
	lists int
}

func newReviewFix(t *testing.T, r *reviewRepo) *reviewFix {
	t.Helper()
	cl := config.Clone{Of: r.of, Dir: t.TempDir(), Profile: "cl"}
	h := testHooks(t, func() []config.Clone { return []config.Clone{cl} })
	h.env.Home = r.home
	f := &reviewFix{r: r, git: &argLog{ExecGit: clone.ExecGit{Bin: r.bin}},
		store: handback.Store{Dir: filepath.Join(t.TempDir(), "handback")}}
	h.env.Git = f.git
	ch := newCameHome(h, newFlaggedView(f.store, nil))
	f.c = ch.review
	return f
}

func (f *reviewFix) countLists() {
	inner := f.c.list
	f.c.list = func(ctx context.Context, g clone.Git, of, home, base, ref string, lim clone.HostFileLimits) clone.HostFiles {
		f.lists++
		return inner(ctx, g, of, home, base, ref, lim)
	}
}

func rowPaths(rows []clone.HostFile) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Path)
	}
	return out
}

func TestCloneReviewListsHostFilesOfARealBranch(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{".mcp.json": "{}", "src/x.go": "package x\n"})
	f := newReviewFix(t, r)
	v, err := f.c.Review(context.Background(), web.CloneReviewSel{Profile: "cl", Branch: "b"})
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if v.Profile != "cl" || v.Branch != "b" || v.Base != "main" {
		t.Errorf("view %+v", v)
	}
	got := rowPaths(v.Rows)
	if len(got) != 1 || got[0] != ".mcp.json" || v.Rows[0].Kind != clone.KindMCP {
		t.Errorf("rows = %v, want just .mcp.json (mcp); src/x.go does not run by itself", v.Rows)
	}
}

func TestCloneReviewRecordResolvesToCloneOfAndBranch(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{".mcp.json": "{}"})
	f := newReviewFix(t, r)
	at := time.Unix(100, 0).UTC()
	rep := handback.Report{Flags: []handback.Flag{{Path: ".mcp.json"}}}
	rec, err := f.store.Merge(handback.CloneKey(r.of, "b"),
		handback.Record{Kind: handback.KindClone, CloneOf: r.of, Branch: "box/b"}, at, rep)
	if err != nil {
		t.Fatal(err)
	}
	inplace, err := f.store.Merge(handback.InPlaceKey(r.of), handback.Record{Kind: handback.KindInPlace, Workspace: r.of}, at, rep)
	if err != nil {
		t.Fatal(err)
	}
	// A record whose branch the store holds in a form no git call may be given.
	bad, err := f.store.Merge(handback.CloneKey(r.of, "x"),
		handback.Record{Kind: handback.KindClone, CloneOf: r.of, Branch: "box/--output=x"}, at, rep)
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.c.Review(context.Background(), web.CloneReviewSel{Record: rec.ID})
	if err != nil || v.Error != "" || v.Profile != "cl" || v.Branch != "b" || len(v.Rows) != 1 {
		t.Fatalf("record: %+v %v", v, err)
	}
	bf, err := f.c.File(context.Background(), web.CloneReviewSel{Record: rec.ID}, ".mcp.json")
	if err != nil || bf.Kind != clone.FileText || !strings.Contains(bf.Diff, "+{}") {
		t.Fatalf("file via record: %+v %v", bf, err)
	}
	for _, id := range []string{"nope", inplace.ID, bad.ID, "", "../x"} {
		sel := web.CloneReviewSel{Record: id}
		if id == "" {
			sel = web.CloneReviewSel{}
		}
		if _, err := f.c.Review(context.Background(), sel); err == nil {
			t.Errorf("record %q: no error", id)
		} else if id != "" && !errors.Is(err, web.ErrCloneReviewNotFound) {
			t.Errorf("record %q: %v, want not found", id, err)
		}
	}
	// Review, File, and nothing else: no ref moved, no file written.
	for _, c := range f.git.calls {
		for _, a := range c {
			if a == "update-ref" || a == "checkout" || a == "merge" || a == "fetch" || a == "branch" {
				t.Errorf("a writing git command ran: %v", c)
			}
		}
	}
}

func TestCloneReviewUnknownAndInvalidSelections(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{".mcp.json": "{}"})
	f := newReviewFix(t, r)
	ctx := context.Background()
	if _, err := f.c.Review(ctx, web.CloneReviewSel{Profile: "cl", Branch: "missing"}); !errors.Is(err, web.ErrCloneReviewNotFound) {
		t.Errorf("unknown branch: %v, want not found", err)
	}
	if _, err := f.c.File(ctx, web.CloneReviewSel{Profile: "cl", Branch: "missing"}, "a.txt"); !errors.Is(err, web.ErrCloneReviewNotFound) {
		t.Errorf("unknown branch file: %v, want not found", err)
	}
	if _, err := f.c.Review(ctx, web.CloneReviewSel{Profile: "other", Branch: "b"}); !errors.Is(err, web.ErrCameHomeNotClone) {
		t.Errorf("not a clone profile: %v, want ErrCameHomeNotClone", err)
	}
	f.git.calls = nil
	for _, b := range []string{"--output=x", "../x", "a b", "-x", "b:c", "refs/../x", strings.Repeat("a", 300), "x\n"} {
		if _, err := f.c.Review(ctx, web.CloneReviewSel{Profile: "cl", Branch: b}); !errors.Is(err, web.ErrCloneReviewBadInput) {
			t.Errorf("branch %q: %v, want bad input", b, err)
		}
		if _, err := f.c.File(ctx, web.CloneReviewSel{Profile: "cl", Branch: b}, "a.txt"); !errors.Is(err, web.ErrCloneReviewBadInput) {
			t.Errorf("branch %q file: %v, want bad input", b, err)
		}
	}
	if len(f.git.calls) != 0 {
		t.Errorf("an invalid branch name reached git: %v", f.git.calls)
	}
}

func TestCloneReviewFileHostilePath(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{"--output=x": "opt\n", ":(glob)*": "magic\n", "other": "o\n"})
	f := newReviewFix(t, r)
	ctx := context.Background()
	sel := web.CloneReviewSel{Profile: "cl", Branch: "b"}

	hostile := []string{"--output=/tmp/x", "--output=x ", ":(glob)o*", ":(glob)**", "*", "../x", "../../etc/passwd", "a.txt", "ot", "other/",
		"x\ny", "", ".git/config", "/etc/passwd", ":(top)other", "other\x00--output=x"}
	f.git.calls = nil
	for _, p := range hostile {
		if _, err := f.c.File(ctx, sel, p); !errors.Is(err, web.ErrCloneReviewNotFound) {
			t.Errorf("path %q: %v, want not found", p, err)
		}
	}
	for _, c := range f.git.calls {
		for _, a := range c {
			for _, p := range hostile {
				if p != "" && (a == p || a == ":(literal)"+p) {
					t.Errorf("path %q reached git in %v", p, c)
				}
			}
		}
	}

	// A changed file whose name is an option or pathspec magic is that one file.
	for p, want := range map[string]string{"--output=x": "+opt", ":(glob)*": "+magic"} {
		bf, err := f.c.File(ctx, sel, p)
		if err != nil || bf.Kind != clone.FileText || !strings.Contains(bf.Diff, want) || strings.Contains(bf.Diff, "+o\n") {
			t.Errorf("%q: %+v %v", p, bf, err)
		}
	}
	if _, err := os.Stat(filepath.Join(r.of, "x")); err == nil {
		t.Error("--output=x wrote a file")
	}
	for _, c := range f.git.calls {
		for i, a := range c {
			if (strings.HasPrefix(a, "--output") || a == ":(glob)*") || (a == ":(literal)--output=x" && c[i-1] != "--") {
				t.Errorf("a path reached git as an option or magic: %v", c)
			}
		}
	}
}

func TestCloneReviewFileOfAnyChangedPath(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{"src/x.go": "package x\n", "bin/t": "MZ\x00\x01"})
	f := newReviewFix(t, r)
	ctx := context.Background()
	sel := web.CloneReviewSel{Profile: "cl", Branch: "b"}
	bf, err := f.c.File(ctx, sel, "src/x.go")
	if err != nil || bf.Kind != clone.FileText || !strings.Contains(bf.Diff, "+package x") {
		t.Fatalf("a #346-style flag row that is not a guard row: %+v %v", bf, err)
	}
	bf, err = f.c.File(ctx, sel, "bin/t")
	if err != nil || bf.Kind != clone.FileBinary || len(bf.SHA256) != 64 {
		t.Fatalf("binary: %+v %v", bf, err)
	}
	if _, err := f.c.File(ctx, sel, "a.txt"); !errors.Is(err, web.ErrCloneReviewNotFound) {
		t.Errorf("a file the branch does not change: %v", err)
	}
}

func TestCloneReviewCacheKeyedByTips(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{".mcp.json": "{}"})
	f := newReviewFix(t, r)
	f.countLists()
	ctx := context.Background()
	sel := web.CloneReviewSel{Profile: "cl", Branch: "b"}
	review := func() web.CloneReviewView {
		t.Helper()
		v, err := f.c.Review(ctx, sel)
		if err != nil || v.Error != "" {
			t.Fatalf("%v %q", err, v.Error)
		}
		return v
	}
	review()
	review()
	if f.lists != 1 {
		t.Fatalf("two looks at one tip ran the list %d times, want 1", f.lists)
	}
	// A new commit on the branch: recomputed, and the new file is there.
	r.boxBranch("b", map[string]string{".envrc": "use flake"})
	v := review()
	if f.lists != 2 {
		t.Fatalf("a new branch tip ran the list %d times, want 2", f.lists)
	}
	if got := rowPaths(v.Rows); len(got) != 2 {
		t.Errorf("rows after the new commit = %v, want .mcp.json and .envrc", got)
	}
	// The host moves the base: recomputed.
	r.write("host.txt", "h\n")
	r.git("commit", "-q", "-m", "host")
	review()
	if f.lists != 3 {
		t.Fatalf("a new base tip ran the list %d times, want 3", f.lists)
	}
	// A force-updated branch (a different commit, even with the same files).
	r.git("checkout", "-q", "-B", "box/b", "main")
	r.write(".mcp.json", "{}")
	r.git("commit", "-q", "-m", "again")
	r.git("checkout", "-q", "main")
	review()
	if f.lists != 4 {
		t.Fatalf("a force-updated branch ran the list %d times, want 4", f.lists)
	}
	review()
	if f.lists != 4 {
		t.Fatalf("a repeat after that ran the list again (%d)", f.lists)
	}
}

// A folder added to the Library, or taken out, within the cache's life changes
// the list at once; the order the folders are named in does not.
func TestCloneReviewListFollowsToolDirs(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{"tools/deploy": "#!/bin/sh\n", "src/x.go": "package x\n"})
	f := newReviewFix(t, r)
	f.countLists()
	var dirs []string
	f.c.hooks.toolDirs = func() []string { return dirs }
	review := func(wantLists int, want ...clone.HostFile) {
		t.Helper()
		v, err := f.c.Review(context.Background(), web.CloneReviewSel{Profile: "cl", Branch: "b"})
		if err != nil || v.Error != "" {
			t.Fatalf("%v %q", err, v.Error)
		}
		if len(v.Rows) != len(want) || (len(want) > 0 && !reflect.DeepEqual(v.Rows, want)) {
			t.Errorf("rows = %v, want %v", v.Rows, want)
		}
		if f.lists != wantLists {
			t.Errorf("the list ran %d times, want %d", f.lists, wantLists)
		}
	}
	tool := clone.HostFile{Path: "tools/deploy", Kind: clone.KindTools}
	review(1)
	other := filepath.Join(filepath.Dir(r.of), "other")
	dirs = []string{filepath.Join(r.of, "tools"), other}
	review(2, tool)
	dirs = []string{other, filepath.Join(r.of, "tools")}
	review(2, tool)
	if dirs[0] != other {
		t.Error("the caller's list was reordered")
	}
	dirs = nil
	review(2)
}

func TestCloneReviewFailedListIsNotCached(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{".mcp.json": "{}"})
	f := newReviewFix(t, r)
	calls := 0
	f.c.list = func(_ context.Context, _ clone.Git, _, _, base, ref string, _ clone.HostFileLimits) clone.HostFiles {
		calls++
		if calls == 1 {
			return clone.HostFiles{Base: base, Branch: ref, Rows: []clone.HostFile{}, Error: "cannot list the files host tools run: timed out"}
		}
		return clone.HostFiles{Base: base, Branch: ref, Rows: []clone.HostFile{{Path: ".mcp.json", Kind: clone.KindMCP}}}
	}
	sel := web.CloneReviewSel{Profile: "cl", Branch: "b"}
	v, err := f.c.Review(context.Background(), sel)
	if err != nil || v.Error == "" || len(v.Rows) != 0 || v.Rows == nil {
		t.Fatalf("first: %+v %v", v, err)
	}
	v, err = f.c.Review(context.Background(), sel)
	if err != nil || v.Error != "" || len(v.Rows) != 1 || calls != 2 {
		t.Fatalf("second: %+v %v calls %d", v, err, calls)
	}
}

func TestHostFilesCacheBoundsAndExpiry(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newHostFilesCache(200, 5*time.Minute)
	c.now = func() time.Time { return now }
	key := func(i int) hostFilesKey {
		return hostFilesKey{of: "of", base: "base", tip: string(rune('a'+i%26)) + strings.Repeat("x", i)}
	}
	for i := 0; i < 250; i++ {
		c.put(key(i), clone.HostFiles{More: i})
		now = now.Add(time.Millisecond)
	}
	if c.len() != 200 {
		t.Fatalf("len = %d, want 200", c.len())
	}
	if _, ok := c.get(key(49)); ok {
		t.Error("an entry past the bound (the oldest) is still cached")
	}
	if hf, ok := c.get(key(50)); !ok || hf.More != 50 {
		t.Errorf("the oldest kept entry is gone: %+v %v", hf, ok)
	}
	if hf, ok := c.get(key(249)); !ok || hf.More != 249 {
		t.Errorf("the newest entry is gone: %+v %v", hf, ok)
	}
	// Five minutes, then asked again.
	now = now.Add(5*time.Minute - 400*time.Millisecond)
	if _, ok := c.get(key(249)); !ok {
		t.Error("an entry under 5 minutes old is gone")
	}
	now = now.Add(time.Second)
	if _, ok := c.get(key(249)); ok {
		t.Error("an entry past 5 minutes is served")
	}
	// Putting the same key again replaces it without growing the cache.
	n := c.len()
	c.put(key(249), clone.HostFiles{More: 1})
	if hf, ok := c.get(key(249)); !ok || hf.More != 1 || c.len() > n {
		t.Errorf("replace: %+v %v len %d (was %d)", hf, ok, c.len(), n)
	}
}

func TestCameHomeBranchesCarryHostFiles(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("many", map[string]string{".mcp.json": "{}", ".envrc": "x", ".claude/settings.json": "{}", "CLAUDE.md": "x", ".npmrc": "x"})
	r.boxBranch("none", map[string]string{"src/x.go": "package x\n"})
	f := newReviewFix(t, r)
	h := f.c.hooks
	ch := newCameHome(h, newFlaggedView(f.store, nil))
	v, err := ch.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	by := map[string]web.CameHomeBranch{}
	for _, b := range v.Branches {
		by[b.Branch] = b
	}
	many := by["many"].HostFiles
	if many == nil || many.Error != "" || many.Count != 5 || len(many.Rows) != 3 {
		t.Fatalf("many: %+v, want count 5 and the first 3 rows", many)
	}
	none := by["none"].HostFiles
	if none == nil || none.Error != "" || none.Count != 0 || none.Rows == nil || len(none.Rows) != 0 {
		t.Fatalf("none: %+v, want an empty list and no error", none)
	}
}

func TestCameHomeBranchesHostFilesErrorIsASentence(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{".mcp.json": "{}"})
	f := newReviewFix(t, r)
	f.c.list = func(_ context.Context, _ clone.Git, _, _, base, ref string, _ clone.HostFileLimits) clone.HostFiles {
		return clone.HostFiles{Rows: []clone.HostFile{}, Error: "cannot list the files host tools run: .mcp.json is not readable"}
	}
	ch := newCameHome(f.c.hooks, newFlaggedView(f.store, nil))
	ch.review = f.c
	v, err := ch.Branches(context.Background(), "cl")
	if err != nil || len(v.Branches) != 1 {
		t.Fatalf("%v %+v", err, v)
	}
	hf := v.Branches[0].HostFiles
	if hf == nil || hf.Error == "" || !strings.Contains(hf.Error, "not readable") || len(hf.Rows) != 0 {
		t.Fatalf("host_files = %+v, want the error sentence", hf)
	}
}

// The list and the file say which repo and which commit they were read at, and a branch that moved says its new tip (#405).
func TestCloneReviewAnswersCarryRepoAndTip(t *testing.T) {
	r := newReviewRepo(t)
	tip1 := r.boxBranch("b", map[string]string{"CLAUDE.md": "one\n"})
	f := newReviewFix(t, r)
	ctx := context.Background()
	sel := web.CloneReviewSel{Profile: "cl", Branch: "b"}
	v, err := f.c.Review(ctx, sel)
	if err != nil || v.Repo != r.of || v.Tip != tip1[:8] {
		t.Fatalf("list: repo %q tip %q, want %q %q (%v)", v.Repo, v.Tip, r.of, tip1[:8], err)
	}
	bf, err := f.c.File(ctx, sel, "CLAUDE.md")
	if err != nil || bf.Repo != r.of || bf.Tip != tip1[:8] || bf.Profile != "cl" || bf.Base != "main" {
		t.Fatalf("file: %+v %v", bf, err)
	}
	tip2 := r.boxBranch("b", map[string]string{"CLAUDE.md": "two\n"})
	bf, err = f.c.File(ctx, sel, "CLAUDE.md")
	if err != nil || bf.Tip != tip2[:8] || bf.Tip == tip1[:8] || !strings.Contains(bf.Diff, "+two") {
		t.Fatalf("after the branch moved: %+v %v", bf, err)
	}
}

// #405: the host-run notes of a return: one per branch that came home without a
// flagged note, with files the host runs by itself, sorted by branch.
func TestCloneReviewHostRunNotes(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("zeta", map[string]string{".claude/settings.json": "{}"})
	r.boxBranch("many", map[string]string{".mcp.json": "{}", ".envrc": "x", "CLAUDE.md": "x"})
	r.boxBranch("none", map[string]string{"src/x.go": "package x\n"})
	r.boxBranch("flag", map[string]string{".mcp.json": "{}"})
	f := newReviewFix(t, r)
	ctx := context.Background()
	home := []string{"box/zeta", "box/none", "box/flag", "box/many"}
	got := f.c.hostRunNotes(ctx, f.git, r.of, home, nil, []session.HandbackNote{{ID: "r", Count: 1, Branch: "box/flag"}})
	want := []session.HostRunNote{{Branch: "many", Count: 3}, {Branch: "zeta", Count: 1}}
	if !slices.Equal(got, want) {
		t.Fatalf("notes = %+v, want %+v (flag has a note, none has no host-run file)", got, want)
	}
	// A flagged note whose Branch has no "box/" prefix still excludes it.
	got = f.c.hostRunNotes(ctx, f.git, r.of, []string{"box/flag"}, nil, []session.HandbackNote{{ID: "r", Branch: "flag"}})
	if len(got) != 0 {
		t.Fatalf("a flagged branch (bare name) was listed: %+v", got)
	}
	if got := f.c.hostRunNotes(ctx, f.git, r.of, nil, nil, nil); len(got) != 0 {
		t.Fatalf("no home branches gave %+v", got)
	}
}

func TestCloneReviewHostRunNotesFailures(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("a", map[string]string{".mcp.json": "{}"})
	r.boxBranch("b", map[string]string{".mcp.json": "{\"b\":1}"}) // other content: a different commit id, so another cache key
	f := newReviewFix(t, r)

	// A branch whose tip cannot be read is Failed, never dropped.
	got := f.c.hostRunNotes(context.Background(), f.git, r.of, []string{"box/a", "box/ghost"}, nil, nil)
	want := []session.HostRunNote{{Branch: "a", Count: 1}, {Branch: "ghost", Failed: true}}
	if !slices.Equal(got, want) {
		t.Fatalf("unreadable tip: %+v, want %+v", got, want)
	}

	// A list that fails is Failed.
	f.c.list = func(_ context.Context, _ clone.Git, _, _, base, ref string, _ clone.HostFileLimits) clone.HostFiles {
		return clone.HostFiles{Rows: []clone.HostFile{}, Error: "cannot list: timed out"}
	}
	got = f.c.hostRunNotes(context.Background(), f.git, r.of, []string{"box/b"}, nil, nil) // b is not cached yet
	if want := []session.HostRunNote{{Branch: "b", Failed: true}}; !slices.Equal(got, want) {
		t.Fatalf("failed list: %+v, want %+v", got, want)
	}

	// Once the budget is spent every remaining branch is Failed.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.c.list = func(_ context.Context, _ clone.Git, _, _, base, ref string, _ clone.HostFileLimits) clone.HostFiles {
		cancel()
		return clone.HostFiles{Rows: []clone.HostFile{{Path: ".mcp.json"}}}
	}
	f.c.cache = newHostFilesCache(hostFilesCacheMax, hostFilesCacheTTL)
	got = f.c.hostRunNotes(ctx, f.git, r.of, []string{"box/b", "box/a"}, nil, nil)
	want = []session.HostRunNote{{Branch: "a", Count: 1}, {Branch: "b", Failed: true}}
	if !slices.Equal(got, want) {
		t.Fatalf("spent budget: %+v, want %+v", got, want)
	}

	// An unreadable base fails every branch.
	got = f.c.hostRunNotes(context.Background(), f.git, filepath.Join(t.TempDir(), "nope"), []string{"box/a", "box/b"}, nil, nil)
	want = []session.HostRunNote{{Branch: "a", Failed: true}, {Branch: "b", Failed: true}}
	if !slices.Equal(got, want) {
		t.Fatalf("unreadable base: %+v, want %+v", got, want)
	}
}

// The host-run listings of a return never take more than a quarter of what is
// left of the return's own budget: the return before a Host spawn shares one
// budget across clones, and a clone it does not reach is deferred (#405).
func TestHostRunBudgetLeavesTheReturnItsTime(t *testing.T) {
	if got := hostRunBudgetOf(context.Background()); got != hostRunBudget {
		t.Fatalf("no deadline: %v, want %v", got, hostRunBudget)
	}
	long, cancel := context.WithTimeout(context.Background(), 10*hostRunBudget)
	defer cancel()
	if got := hostRunBudgetOf(long); got != hostRunBudget {
		t.Fatalf("plenty left: %v, want %v", got, hostRunBudget)
	}
	short, cancel2 := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel2()
	if got := hostRunBudgetOf(short); got > 2*time.Second || got < time.Second {
		t.Fatalf("8 s left: %v, want about 2 s (a quarter)", got)
	}
	spent, cancel3 := context.WithTimeout(context.Background(), -time.Second)
	defer cancel3()
	if got := hostRunBudgetOf(spent); got > 0 {
		t.Fatalf("spent: %v, want <= 0", got)
	}
}

// #405: a branch that has host-run files and is still not merged keeps its note at the next returns, though nothing
// came home this time (prev = the notes of the session's last return). It leaves when merged, deleted or flagged.
func TestCloneReviewHostRunNotesCarried(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("a", map[string]string{".mcp.json": "{}"})
	r.boxBranch("b", map[string]string{".envrc": "x", ".mcp.json": "{\"b\":1}"})
	r.boxBranch("c", map[string]string{"src/x.go": "package x\n"})
	f := newReviewFix(t, r)
	ctx := context.Background()

	// Nothing came home: both carried branches keep their notes, sorted; one with no host-run file is not invented.
	got := f.c.hostRunNotes(ctx, f.git, r.of, nil, []string{"b", "a", "c"}, nil)
	if want := []session.HostRunNote{{Branch: "a", Count: 1}, {Branch: "b", Count: 2}}; !slices.Equal(got, want) {
		t.Fatalf("carried: %+v, want %+v", got, want)
	}
	// Home and carried together: deduplicated and sorted.
	got = f.c.hostRunNotes(ctx, f.git, r.of, []string{"box/b", "box/a"}, []string{"a", "b"}, nil)
	if want := []session.HostRunNote{{Branch: "a", Count: 1}, {Branch: "b", Count: 2}}; !slices.Equal(got, want) {
		t.Fatalf("home and carried: %+v, want %+v", got, want)
	}
	// A carried branch that has a flagged note now (it came home again with a flag) is left to the flagged line.
	got = f.c.hostRunNotes(ctx, f.git, r.of, []string{"box/a"}, []string{"a", "b"}, []session.HandbackNote{{ID: "i", Count: 1, Branch: "box/a"}})
	if want := []session.HostRunNote{{Branch: "b", Count: 2}}; !slices.Equal(got, want) {
		t.Fatalf("flagged: %+v, want %+v", got, want)
	}
	// Merged on the host: the range is empty, so the carried branch drops.
	r.git("merge", "-q", "--no-ff", "-m", "merge a", "box/a")
	got = f.c.hostRunNotes(ctx, f.git, r.of, nil, []string{"a", "b"}, nil)
	if want := []session.HostRunNote{{Branch: "b", Count: 2}}; !slices.Equal(got, want) {
		t.Fatalf("merged: %+v, want %+v", got, want)
	}
	// Deleted or pruned: its tip is gone, so it drops. (A branch that came home this time and is gone stays Failed.)
	r.git("branch", "-D", "box/b")
	got = f.c.hostRunNotes(ctx, f.git, r.of, nil, []string{"a", "b"}, nil)
	if len(got) != 0 {
		t.Fatalf("deleted: %+v, want none", got)
	}
	got = f.c.hostRunNotes(ctx, f.git, r.of, []string{"box/b"}, nil, nil)
	if want := []session.HostRunNote{{Branch: "b", Failed: true}}; !slices.Equal(got, want) {
		t.Fatalf("a home branch that is gone: %+v, want %+v", got, want)
	}
}

func TestCloneReviewHostRunNotesCarriedFailuresStayVisible(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("a", map[string]string{".mcp.json": "{}"})
	f := newReviewFix(t, r)
	f.c.list = func(_ context.Context, _ clone.Git, _, _, base, ref string, _ clone.HostFileLimits) clone.HostFiles {
		return clone.HostFiles{Rows: []clone.HostFile{}, Error: "cannot list: timed out"}
	}
	got := f.c.hostRunNotes(context.Background(), f.git, r.of, nil, []string{"a"}, nil)
	if want := []session.HostRunNote{{Branch: "a", Failed: true}}; !slices.Equal(got, want) {
		t.Fatalf("a carried branch whose list fails: %+v, want %+v", got, want)
	}
	// A spent budget: the carried branch is Failed, not silently dropped.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got = f.c.hostRunNotes(ctx, f.git, r.of, nil, []string{"a"}, nil)
	if want := []session.HostRunNote{{Branch: "a", Failed: true}}; !slices.Equal(got, want) {
		t.Fatalf("a carried branch with no budget: %+v, want %+v", got, want)
	}
	// An unreadable base fails it too.
	got = f.c.hostRunNotes(context.Background(), f.git, filepath.Join(t.TempDir(), "nope"), nil, []string{"a"}, nil)
	if want := []session.HostRunNote{{Branch: "a", Failed: true}}; !slices.Equal(got, want) {
		t.Fatalf("a carried branch, base unreadable: %+v, want %+v", got, want)
	}
}

// scriptOn commits an executable shell script on box/<name> (or main when
// name is "") and returns to main.
func (r *reviewRepo) scriptOn(name, rel, body string) {
	r.t.Helper()
	if name != "" {
		if r.git("branch", "--list", "box/"+name) != "" {
			r.git("checkout", "-q", "box/"+name)
		} else {
			r.git("checkout", "-q", "-b", "box/"+name, "main")
		}
	}
	p := filepath.Join(r.of, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		r.t.Fatal(err)
	}
	r.git("add", "-f", "--", rel)
	r.git("commit", "-q", "-m", "script")
	r.git("checkout", "-q", "main")
}

func TestCloneReviewCarriesEditedScripts(t *testing.T) {
	r := newReviewRepo(t)
	r.scriptOn("", "scripts/x.sh", "#!/bin/sh\necho one\n")
	r.scriptOn("b", "scripts/x.sh", "#!/bin/sh\necho two\n")
	r.boxBranch("b", map[string]string{"src/y.go": "package y\n"})
	f := newReviewFix(t, r)
	v, err := f.c.Review(context.Background(), web.CloneReviewSel{Profile: "cl", Branch: "b"})
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if v.Edited == nil || !slices.Equal(v.Edited.Rows, []string{"scripts/x.sh"}) || v.Edited.Count != 1 || v.Edited.Error != "" {
		t.Fatalf("edited = %+v, want scripts/x.sh once", v.Edited)
	}
}

// .husky/pre-commit runs on the host (#405) and was only edited: it is on both lists.
func TestCloneReviewEditedHostRunFileStaysOnHostList(t *testing.T) {
	r := newReviewRepo(t)
	r.scriptOn("", ".husky/pre-commit", "#!/bin/sh\necho one\n")
	r.scriptOn("b", ".husky/pre-commit", "#!/bin/sh\necho two\n")
	f := newReviewFix(t, r)
	v, err := f.c.Review(context.Background(), web.CloneReviewSel{Profile: "cl", Branch: "b"})
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if got := rowPaths(v.Rows); !slices.Equal(got, []string{".husky/pre-commit"}) {
		t.Errorf("host-run rows = %v, want .husky/pre-commit", got)
	}
	if v.Edited == nil || !slices.Equal(v.Edited.Rows, []string{".husky/pre-commit"}) || v.Edited.Count != 1 {
		t.Errorf("edited = %+v, want .husky/pre-commit", v.Edited)
	}
}

func TestCloneReviewEditedErrorIsASentence(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{"src/y.go": "package y\n", ".envrc": "export A=1\n"})
	f := newReviewFix(t, r)
	f.c.listEdited = func(context.Context, clone.Git, string, string, string) clone.EditedScripts {
		return clone.EditedScripts{Paths: []string{}, Error: "could not list the edited scripts: ran out of time or was cancelled before it finished"}
	}
	v, err := f.c.Review(context.Background(), web.CloneReviewSel{Profile: "cl", Branch: "b"})
	if err != nil || v.Error != "" {
		t.Fatalf("a failed edited list must not fail the view: %v %q", err, v.Error)
	}
	if v.Edited == nil || v.Edited.Error == "" || v.Edited.Count != 0 || v.Edited.Rows == nil || len(v.Edited.Rows) != 0 {
		t.Fatalf("edited = %+v, want the sentence with empty rows", v.Edited)
	}
	// The host-run rows are the same as when the edited list works.
	if got := rowPaths(v.Rows); !slices.Equal(got, []string{".envrc"}) {
		t.Fatalf("host-run rows = %v, want .envrc while the edited list failed", got)
	}
	// Without a streaming git the real lister also answers with a sentence, not a count.
	got := f.c.edited(context.Background(), plainGit{f.git}, r.of, "nothex", "nothex")
	if got.Error == "" || got.Count != 0 {
		t.Fatalf("bad ids: %+v", got)
	}
}

// plainGit hides the streaming half of a Git.
type plainGit struct{ g clone.Git }

func (p plainGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return p.g.Run(ctx, dir, env, args...)
}

func TestCloneReviewEditedCached(t *testing.T) {
	r := newReviewRepo(t)
	r.scriptOn("", "scripts/x.sh", "#!/bin/sh\necho one\n")
	r.scriptOn("b", "scripts/x.sh", "#!/bin/sh\necho two\n")
	f := newReviewFix(t, r)
	calls := 0
	inner := f.c.listEdited
	f.c.listEdited = func(ctx context.Context, g clone.Git, of, base, tip string) clone.EditedScripts {
		calls++
		return inner(ctx, g, of, base, tip)
	}
	sel := web.CloneReviewSel{Profile: "cl", Branch: "b"}
	for i := 0; i < 2; i++ {
		v, err := f.c.Review(context.Background(), sel)
		if err != nil || v.Edited == nil || v.Edited.Count != 1 {
			t.Fatalf("look %d: %+v %v", i, v.Edited, err)
		}
	}
	if calls != 1 {
		t.Fatalf("two looks at one tip listed the edited scripts %d times, want 1", calls)
	}
	// A new tip is listed again.
	r.scriptOn("b", "scripts/z.sh", "#!/bin/sh\n")
	f.c.Review(context.Background(), sel)
	if calls != 2 {
		t.Fatalf("a new tip listed %d times, want 2", calls)
	}
	// A failure is not cached.
	n := 0
	f.c.listEdited = func(context.Context, clone.Git, string, string, string) clone.EditedScripts {
		n++
		if n == 1 {
			return clone.EditedScripts{Paths: []string{}, Error: "could not list the edited scripts: x"}
		}
		return clone.EditedScripts{Paths: []string{"a.sh"}, Count: 1}
	}
	r.scriptOn("b", "scripts/w.sh", "#!/bin/sh\n")
	v, _ := f.c.Review(context.Background(), sel)
	if v.Edited == nil || v.Edited.Error == "" {
		t.Fatalf("first: %+v", v.Edited)
	}
	v, _ = f.c.Review(context.Background(), sel)
	if v.Edited == nil || v.Edited.Error != "" || n != 2 {
		t.Fatalf("second: %+v calls %d", v.Edited, n)
	}
}

// fastImport feeds a fast-import stream to the repo's git.
func (r *reviewRepo) fastImport(stream string) {
	r.t.Helper()
	cmd := exec.Command(r.bin, "fast-import", "--quiet")
	cmd.Dir = r.of
	cmd.Env = []string{"HOME=" + r.t.TempDir(), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}
	cmd.Stdin = strings.NewReader(stream)
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("fast-import: %v\n%s", err, out)
	}
}

// manyBranch makes refs/heads/box/<name> of commits commits off main, each adding
// perCommit files (named f<commit>-<n>.txt), the first commit's subject
// first. The commits are not run through the working tree, so 5000 are quick.
func (r *reviewRepo) manyBranch(name string, commits, perCommit int, first string) {
	r.t.Helper()
	var b strings.Builder
	for i := 0; i < commits; i++ {
		msg := "commit " + strconv.Itoa(i)
		if i == 0 && first != "" {
			msg = first
		}
		fmt.Fprintf(&b, "commit refs/heads/box/%s\ncommitter t <t@example.com> %d +0000\ndata %d\n%s\n", name, 1700000000+i, len(msg), msg)
		if i == 0 {
			b.WriteString("from refs/heads/main\n")
		}
		for n := 0; n < perCommit; n++ {
			fmt.Fprintf(&b, "M 100644 inline f%d-%d.txt\ndata 2\nx\n", i, n)
		}
		b.WriteString("\n")
	}
	r.fastImport(b.String())
}

func changesOf(t *testing.T, f *reviewFix, branch string) web.CloneReviewChanges {
	t.Helper()
	v, err := f.c.Changes(context.Background(), web.CloneReviewSel{Profile: "cl", Branch: branch})
	if err != nil {
		t.Fatalf("Changes(%q): %v", branch, err)
	}
	return v
}

func TestCloneReviewChangesOfARealBranch(t *testing.T) {
	r := newReviewRepo(t)
	r.write("gone.txt", "bye\n")
	r.git("commit", "-q", "-m", "more base")
	r.boxBranch("b", map[string]string{"new.txt": "n\n", "a.txt": "changed\n"})
	r.git("checkout", "-q", "box/b")
	r.git("rm", "-q", "gone.txt")
	r.git("commit", "-q", "-m", "second\n\nbody line that is not the subject")
	r.git("checkout", "-q", "main")
	f := newReviewFix(t, r)
	v := changesOf(t, f, "b")
	if v.Base != "main" || v.CommitsCut || v.FilesCut {
		t.Fatalf("view %+v", v)
	}
	if len(v.Commits) != 2 || v.Commits[0].Subject != "second" || v.Commits[1].Subject != "box" || len(v.Commits[0].ID) != 40 {
		t.Errorf("commits (newest first, subject only) = %+v", v.Commits)
	}
	got := map[string]string{}
	for _, f := range v.Files {
		got[f.Path] = f.Status
	}
	if len(got) != 3 || got["new.txt"] != "A" || got["a.txt"] != "M" || got["gone.txt"] != "D" {
		t.Errorf("files = %v, want new.txt A, a.txt M, gone.txt D", got)
	}
	// The base is main as it is now: a commit main has and the branch lacks is not the branch's.
	r.write("late.txt", "l\n")
	r.git("commit", "-q", "-m", "main moved")
	v = changesOf(t, f, "b")
	for _, f := range v.Files {
		if f.Path == "late.txt" {
			t.Errorf("a file only main has is listed: %+v", v.Files)
		}
	}
	// Every listed file opens in the viewer (the same list ReadBranchFile reads from).
	for _, cf := range v.Files {
		if _, err := f.c.File(context.Background(), web.CloneReviewSel{Profile: "cl", Branch: "b"}, cf.Path); err != nil {
			t.Errorf("%s does not open: %v", cf.Path, err)
		}
	}
}

func TestCloneReviewChangesBounds(t *testing.T) {
	r := newReviewRepo(t)
	r.manyBranch("big", 250, 9, "")    // 250 commits, 2250 files
	r.manyBranch("exact", 200, 10, "") // exactly the caps: not cut
	r.manyBranch("over1", 201, 10, "") // one commit and 10 files over
	f := newReviewFix(t, r)

	v := changesOf(t, f, "big")
	if len(v.Commits) != 200 || !v.CommitsCut || len(v.Files) != 2000 || !v.FilesCut {
		t.Fatalf("big: %d commits cut=%v, %d files cut=%v", len(v.Commits), v.CommitsCut, len(v.Files), v.FilesCut)
	}
	if v.Commits[0].Subject != "commit 249" {
		t.Errorf("newest first, cut at the oldest: %+v", v.Commits[0])
	}
	v = changesOf(t, f, "exact")
	if len(v.Commits) != 200 || v.CommitsCut || len(v.Files) != 2000 || v.FilesCut {
		t.Fatalf("exact: %d commits cut=%v, %d files cut=%v; a branch at the cap is not cut", len(v.Commits), v.CommitsCut, len(v.Files), v.FilesCut)
	}
	v = changesOf(t, f, "over1")
	if len(v.Commits) != 200 || !v.CommitsCut || len(v.Files) != 2000 || !v.FilesCut {
		t.Fatalf("over1: %d commits cut=%v, %d files cut=%v", len(v.Commits), v.CommitsCut, len(v.Files), v.FilesCut)
	}
}

func TestCloneReviewChangesHostileText(t *testing.T) {
	r := newReviewRepo(t)
	long := strings.Repeat("é", 300)
	subject := "<img src=x onerror=alert(1)> ‮evil\x1b[31m " + long
	longPath := strings.Repeat(strings.Repeat("d", 200)+"/", 21) + "x.txt" // over 4096 bytes, 21 levels
	// Few levels, long names: a git with a tree-depth limit (core.maxTreeDepth, git 2.43 on the host) refuses a deep path
	// before CuliBox sees it, so a deep one tests git, not the 4096-byte cut (#426 host review).
	if len(longPath) <= 4096 || strings.Count(longPath, "/") > 64 {
		t.Fatalf("longPath: %d bytes, %d levels; want over 4096 bytes in at most 64 levels", len(longPath), strings.Count(longPath, "/"))
	}
	stream := "commit refs/heads/box/h\ncommitter t <t@example.com> 1700000000 +0000\n" +
		fmt.Sprintf("data %d\n%s\n", len(subject), subject) + "from refs/heads/main\n" +
		"M 100644 inline \":000000 000000 aaaa bbbb A\"\ndata 2\nx\n" + // a path shaped like a raw change line
		"M 100644 inline sp ace/<b>.txt\ndata 2\nx\n" +
		"M 100644 inline " + longPath + "\ndata 2\nx\n\n"
	r.fastImport(stream)
	f := newReviewFix(t, r)
	v := changesOf(t, f, "h")
	if len(v.Commits) != 1 {
		t.Fatalf("commits %+v", v.Commits)
	}
	s := v.Commits[0].Subject
	if strings.ContainsAny(s, "\x1b‮") || !strings.Contains(s, "<img src=x onerror=alert(1)>") || len([]rune(s)) != 200 {
		t.Errorf("subject = %q (runes %d): control and bidi characters must be marked, text kept, 200 runes", s, len([]rune(s)))
	}
	paths := map[string]bool{}
	for _, cf := range v.Files {
		paths[cf.Path] = true
		if len(cf.Path) > 4096 {
			t.Errorf("a path over 4096 bytes was listed")
		}
	}
	if !paths[":000000 000000 aaaa bbbb A"] || !paths["sp ace/<b>.txt"] || len(v.Files) != 2 || !v.FilesCut {
		t.Errorf("files = %+v cut=%v, want the two openable paths and a cut flag for the too-long one", v.Files, v.FilesCut)
	}
}

func TestCloneReviewChangesUnknownAndNotBox(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{"x.txt": "x\n"})
	r.git("branch", "plain", "box/b") // a branch that is not box/*
	f := newReviewFix(t, r)
	ctx := context.Background()
	for _, b := range []string{"missing", "main", "plain"} {
		if _, err := f.c.Changes(ctx, web.CloneReviewSel{Profile: "cl", Branch: b}); !errors.Is(err, web.ErrCloneReviewNotFound) {
			t.Errorf("branch %q: %v, want not found (only refs/heads/box/* is read)", b, err)
		}
	}
	if _, err := f.c.Changes(ctx, web.CloneReviewSel{Profile: "other", Branch: "b"}); !errors.Is(err, web.ErrCameHomeNotClone) {
		t.Errorf("not a clone profile: %v", err)
	}
	f.git.calls = nil
	for _, b := range []string{"--output=x", "../x", "a b", "-x", "b:c", "refs/../x", strings.Repeat("a", 300), "x\n"} {
		if _, err := f.c.Changes(ctx, web.CloneReviewSel{Profile: "cl", Branch: b}); !errors.Is(err, web.ErrCloneReviewBadInput) {
			t.Errorf("branch %q: %v, want bad input", b, err)
		}
	}
	if len(f.git.calls) != 0 {
		t.Errorf("an invalid branch name reached git: %v", f.git.calls)
	}
	// A repo with no main or master says so, in words the page can show.
	r2 := newReviewRepo(t)
	r2.git("branch", "-m", "main", "trunk")
	f2 := newReviewFix(t, r2)
	var unavailable *web.CameHomeUnavailable
	if _, err := f2.c.Changes(ctx, web.CloneReviewSel{Profile: "cl", Branch: "b"}); !errors.As(err, &unavailable) {
		t.Errorf("no base branch: %v, want CameHomeUnavailable", err)
	}
}

// Every git call of the changes read is the hardened runner of the other review
// reads: hardenFlags first, no commit graph, no replace refs, no grafts, an
// empty transport list, never a signature check or a diff/text program.
func TestCloneReviewChangesUsesTheHardenedRunner(t *testing.T) {
	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{"x.txt": "x\n"})
	f := newReviewFix(t, r)
	f.git.calls, f.git.envs = nil, nil
	changesOf(t, f, "b")
	if len(f.git.calls) < 4 || len(f.git.calls) != len(f.git.envs) {
		t.Fatalf("calls %d envs %d", len(f.git.calls), len(f.git.envs))
	}
	seen := map[string]bool{}
	for i, c := range f.git.calls {
		joined := strings.Join(c, " ")
		for _, want := range []string{"core.hooksPath=/dev/null", "core.fsmonitor=false", "log.showSignature=false", "protocol.allow=never"} {
			if !strings.Contains(joined, want) {
				t.Errorf("call %v lacks -c %s", c, want)
			}
		}
		if strings.Contains(joined, "--show-signature") && !strings.Contains(joined, "--no-show-signature") {
			t.Errorf("call %v asks for signatures", c)
		}
		// The ref lookups (shared with the sibling reads) run on CleanEnv; the three
		// reads of history run with no replace refs and no grafts as well.
		env := f.git.envs[i]
		if !slices.Contains(env, "GIT_ALLOW_PROTOCOL=") {
			t.Errorf("call %v env has no empty transport list: %v", c, env)
		}
		if !slices.Contains(c, "rev-parse") && (!slices.Contains(env, "GIT_NO_REPLACE_OBJECTS=1") || !slices.Contains(env, "GIT_GRAFT_FILE=/nonexistent/grafts")) {
			t.Errorf("call %v reads history with replace refs or grafts on: %v", c, env)
		}
		for j, a := range c {
			if a == "log" || a == "diff-tree" {
				seen[a] = true
				if !slices.Contains(c[j:], "--no-ext-diff") || !slices.Contains(c[j:], "--no-textconv") {
					t.Errorf("%v may run a diff or text program", c)
				}
				if !strings.Contains(joined, "core.commitGraph=false") {
					t.Errorf("%v reads a commit graph", c)
				}
			}
		}
	}
	if !seen["log"] || !seen["diff-tree"] {
		t.Errorf("the changes read did not run log and diff-tree: %v", f.git.calls)
	}
}

// A repo that says log.showSignature=true with a gpg.program of its own never
// has that program run by the changes read, even over a commit with a signature
// header (the control shows plain `git log` does run it).
func TestCloneReviewChangesNeverRunsRepoProgram(t *testing.T) {
	r := newReviewRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	prog := filepath.Join(t.TempDir(), "gpg.sh")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\necho ran >> "+marker+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.boxBranch("b", map[string]string{"x.txt": "x\n"})
	tree := r.git("rev-parse", "box/b^{tree}")
	parent := r.git("rev-parse", "main")
	obj := "tree " + tree + "\nparent " + parent + "\nauthor t <t@example.com> 1700000000 +0000\ncommitter t <t@example.com> 1700000000 +0000\n" +
		"gpgsig -----BEGIN PGP SIGNATURE-----\n \n abc\n -----END PGP SIGNATURE-----\n\nsigned one\n"
	cmd := exec.Command(r.bin, "hash-object", "-t", "commit", "-w", "--stdin")
	cmd.Dir = r.of
	cmd.Stdin = strings.NewReader(obj)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("hash-object: %v %s", err, out)
	}
	r.git("update-ref", "refs/heads/box/b", strings.TrimSpace(string(out)))
	r.git("config", "log.showSignature", "true")
	r.git("config", "gpg.program", prog)
	r.git("config", "core.fsmonitor", prog)
	r.git("config", "core.hooksPath", filepath.Dir(prog))
	r.git("config", "diff.external", prog)
	r.git("config", "log.mailmap", "true")

	r.git("log", "-1", "refs/heads/box/b") // control: the repo's own config runs the program
	if _, err := os.Stat(marker); err != nil {
		t.Skipf("this git does not run gpg.program for log.showSignature: %v", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	f := newReviewFix(t, r)
	v := changesOf(t, f, "b")
	if len(v.Commits) != 1 || v.Commits[0].Subject != "signed one" || len(v.Files) != 1 {
		t.Fatalf("view %+v", v)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a program set in the repo's config ran during the changes read")
	}
}

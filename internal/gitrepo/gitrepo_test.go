package gitrepo

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, p, s string) {
	t.Helper()
	mkdir(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLocateMainCheckout(t *testing.T) {
	repo := t.TempDir()
	mkdir(t, filepath.Join(repo, ".git"))
	sub := filepath.Join(repo, "a", "b")
	mkdir(t, sub)
	r, ok := Locate(sub)
	if !ok || r.Top != repo || r.Common != filepath.Join(repo, ".git") || r.Linked {
		t.Fatalf("Locate = %+v, %v", r, ok)
	}
	common, wt, ok := CheckoutOf(sub)
	if !ok || common != filepath.Join(repo, ".git") || wt != "" {
		t.Fatalf("CheckoutOf = %q %q %v", common, wt, ok)
	}
}

func TestLocateLinkedWorktree(t *testing.T) {
	repo := t.TempDir()
	common := filepath.Join(repo, ".git")
	mkdir(t, filepath.Join(common, "worktrees", "wt"))
	wt := filepath.Join(t.TempDir(), "wt")
	write(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(common, "worktrees", "wt")+"\n")
	mkdir(t, filepath.Join(wt, "x"))
	r, ok := Locate(filepath.Join(wt, "x"))
	if !ok || r.Top != wt || r.Common != common || !r.Linked {
		t.Fatalf("Locate = %+v, %v", r, ok)
	}
	c, root, ok := CheckoutOf(wt)
	if !ok || c != common || root != wt {
		t.Fatalf("CheckoutOf = %q %q %v", c, root, ok)
	}
}

func TestLocateSubmoduleGitFile(t *testing.T) {
	d := t.TempDir()
	write(t, filepath.Join(d, ".git"), "gitdir: /m/.git/worktrees/wt/modules/sub\n")
	r, ok := Locate(d)
	if !ok || r.Linked || r.Top != d || r.Common != "/m/.git/worktrees/wt/modules/sub" {
		t.Fatalf("Locate = %+v, %v", r, ok)
	}
	if _, wt, _ := CheckoutOf(d); wt != "" {
		t.Fatalf("submodule taken as worktree %q", wt)
	}
}

func TestLocateNone(t *testing.T) {
	if r, ok := Locate(t.TempDir()); ok {
		// a stray .git above the tmp dir would make this flaky; report it plainly
		t.Skipf("a .git exists above the temp dir: %+v", r)
	}
}

// all is a check that serves every dir.
func all(string) bool { return true }

// addWorktree registers a linked worktree the way git does: <common>/worktrees/<name>/gitdir names <wt>/.git, and
// <wt>/.git names that gitdir back.
func addWorktree(t *testing.T, common, name, wt string) {
	t.Helper()
	gd := filepath.Join(common, "worktrees", name)
	write(t, filepath.Join(gd, "gitdir"), filepath.Join(wt, ".git")+"\n")
	write(t, filepath.Join(wt, ".git"), "gitdir: "+gd+"\n")
}

// Worktrees finds a linked worktree wherever it lives: beside the repository, under .worktrees, under
// .claude/worktrees. Relative pointers (git worktree add --relative-paths) count too, both ways.
func TestWorktreesSiblingAndNested(t *testing.T) {
	// git writes the checkout's real path into both pointers (measured 2026-11-24 with Apple git 2.50.1: /private/tmp/..., /private/var/...), and a temp dir on macOS sits under the /var link, so the fixture uses the real path too.
	base := real(t, t.TempDir())
	root := filepath.Join(base, "proj")
	common := filepath.Join(root, ".git")
	mkdir(t, common)
	sib, dot, cl := filepath.Join(base, "proj-wt"), filepath.Join(root, ".worktrees", "x"), filepath.Join(root, ".claude", "worktrees", "y")
	addWorktree(t, common, "proj-wt", sib)
	addWorktree(t, common, "x", dot)
	addWorktree(t, common, "y", cl)
	write(t, filepath.Join(cl, ".git"), "gitdir: ../../../.git/worktrees/y\n")
	write(t, filepath.Join(common, "worktrees", "proj-wt", "gitdir"), "../../../../proj-wt/.git\n")
	want := []string{dot, cl, sib}
	sort.Strings(want)
	got := Worktrees(common, 64, all)
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("Worktrees = %v, want %v", got, want)
	}
	if got := Worktrees(common, 0, all); len(got) != 0 {
		t.Fatalf("max=0: %v", got)
	}
	if got := Worktrees(filepath.Join(base, "nothing", ".git"), 64, all); len(got) != 0 {
		t.Fatalf("no worktrees dir: %v", got)
	}
}

// Everything in <common>/worktrees is written by whoever owns the repository (an agent): a pointer that is not
// answered by the checkout it names, a link, a FIFO, a huge file or a relative path is skipped, and nothing blocks.
func TestWorktreesHostile(t *testing.T) {
	// git writes the checkout's real path into both pointers (measured 2026-11-24 with Apple git 2.50.1: /private/tmp/..., /private/var/...), and a temp dir on macOS sits under the /var link, so the fixture uses the real path too.
	base := real(t, t.TempDir())
	root := filepath.Join(base, "proj")
	common := filepath.Join(root, ".git")
	good := filepath.Join(base, "good")
	addWorktree(t, common, "good", good)
	// gitdir names a folder whose .git does not point back (the classic forged pointer to some other place).
	write(t, filepath.Join(common, "worktrees", "etc", "gitdir"), "/etc/.git\n")
	elsewhere := filepath.Join(base, "elsewhere")
	write(t, filepath.Join(elsewhere, ".git"), "gitdir: "+filepath.Join(base, "other", ".git", "worktrees", "z")+"\n")
	write(t, filepath.Join(common, "worktrees", "noback", "gitdir"), filepath.Join(elsewhere, ".git")+"\n")
	// gitdir is a symlink to a real gitdir file.
	real := filepath.Join(base, "realwt")
	addWorktree(t, common, "realwt", real)
	mkdir(t, filepath.Join(common, "worktrees", "lnk"))
	if err := os.Symlink(filepath.Join(common, "worktrees", "realwt", "gitdir"), filepath.Join(common, "worktrees", "lnk", "gitdir")); err != nil {
		t.Fatal(err)
	}
	// gitdir is a FIFO.
	mkdir(t, filepath.Join(common, "worktrees", "fifo"))
	if err := syscall.Mkfifo(filepath.Join(common, "worktrees", "fifo", "gitdir"), 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	// gitdir is 1 MiB: the read is cut at 4 KiB and what is left is no path.
	big := make([]byte, 1<<20)
	for i := range big {
		big[i] = 'a'
	}
	write(t, filepath.Join(common, "worktrees", "big", "gitdir"), "/"+string(big))
	// A relative gitdir that leads to no checkout, and one that does not end in .git.
	write(t, filepath.Join(common, "worktrees", "rel", "gitdir"), "../good/.git\n")
	write(t, filepath.Join(common, "worktrees", "nogit", "gitdir"), good+"\n")
	// The worktree dir itself is a symlink (its .git does point back).
	lw := filepath.Join(base, "linkwt")
	if err := os.Symlink(good, lw); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(common, "worktrees", "linkwt", "gitdir"), filepath.Join(lw, ".git")+"\n")
	// A plain file among the entries.
	write(t, filepath.Join(common, "worktrees", "plainfile"), "x")

	done := make(chan []string, 1)
	go func() { done <- Worktrees(common, 64, all) }()
	select {
	case got := <-done:
		want := []string{good, real}
		sort.Strings(want)
		if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("Worktrees = %v, want %v", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Worktrees blocked")
	}
}

// <common>/worktrees itself being a link is refused whole; and the directory read is bounded.
func TestWorktreesLinkedDirAndBound(t *testing.T) {
	// git writes the checkout's real path into both pointers (measured 2026-11-24 with Apple git 2.50.1: /private/tmp/..., /private/var/...), and a temp dir on macOS sits under the /var link, so the fixture uses the real path too.
	base := real(t, t.TempDir())
	common := filepath.Join(base, "proj", ".git")
	store := filepath.Join(base, "store")
	addWorktree(t, store, "a", filepath.Join(base, "a"))
	mkdir(t, common)
	if err := os.Symlink(filepath.Join(store, "worktrees"), filepath.Join(common, "worktrees")); err != nil {
		t.Fatal(err)
	}
	if got := Worktrees(common, 64, all); len(got) != 0 {
		t.Fatalf("linked worktrees dir: %v", got)
	}
	c2 := filepath.Join(base, "p2", ".git")
	for i := 0; i < 100; i++ {
		n := string(rune('a'+i/26)) + string(rune('a'+i%26))
		addWorktree(t, c2, n, filepath.Join(base, "w", n))
	}
	if got := Worktrees(c2, 64, all); len(got) > 64 || !sort.StringsAreSorted(got) {
		t.Fatalf("max=64: %d %v", len(got), sort.StringsAreSorted(got))
	}
	if got := Worktrees(c2, 1000, all); len(got) != 100 {
		t.Fatalf("max=1000: %d", len(got))
	}
}

// A boxed agent owns the files under its mount and can swap .git between a
// regular file and a FIFO, so a check-then-open loses the race and the plain open
// of the FIFO blocks the poll forever. OpenRegular must decide on the OPENED fd
// and never block.
func TestOpenRegularRejectsFIFOWithoutBlocking(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".git")
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	done := make(chan bool, 1)
	go func() {
		f, ok := OpenRegular(p)
		if f != nil {
			f.Close()
		}
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a FIFO was accepted as a regular file")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OpenRegular blocked on a FIFO")
	}
}

func TestOpenRegularRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	write(t, target, "gitdir: /x/.git/worktrees/wt")
	link := filepath.Join(dir, ".git")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if f, ok := OpenRegular(link); ok {
		f.Close()
		t.Fatal("a symlinked .git was followed")
	}
	if f, ok := OpenRegular(target); !ok {
		t.Fatal("a regular file was rejected")
	} else {
		f.Close()
	}
}

// real is the symlink-free spelling of a temp dir (macOS temp dirs sit behind
// /var -> /private/var), the form WorkspaceRoot reports.
func real(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestWorkspaceRootMainCheckout(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	mkdir(t, filepath.Join(repo, ".git"))
	mkdir(t, filepath.Join(repo, "a", "b"))
	if got, want := WorkspaceRoot(filepath.Join(repo, "a", "b")), real(t, repo); got != want {
		t.Fatalf("WorkspaceRoot = %q, want %q", got, want)
	}
}

func TestWorkspaceRootLinkedWorktree(t *testing.T) {
	// git writes the checkout's real path into both pointers (measured 2026-11-24 with Apple git 2.50.1: /private/tmp/..., /private/var/...), and a temp dir on macOS sits under the /var link, so the fixture uses the real path too.
	root := real(t, t.TempDir())
	repo := filepath.Join(root, "repo")
	mkdir(t, filepath.Join(repo, ".git", "worktrees", "wt"))
	wt := filepath.Join(root, "wt")
	write(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(repo, ".git", "worktrees", "wt")+"\n")
	mkdir(t, filepath.Join(wt, "sub"))
	if got, want := WorkspaceRoot(filepath.Join(wt, "sub")), real(t, repo); got != want {
		t.Fatalf("WorkspaceRoot = %q, want the main repo %q", got, want)
	}
}

// The .git file is box-writable: a pointer at a worktree gitdir that does not
// exist (or is not a directory) must not make the session report that other
// repository, only its own checkout.
func TestWorkspaceRootIgnoresAForgedGitFile(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(root, "victim")
	mkdir(t, filepath.Join(victim, ".git", "worktrees"))
	wt := filepath.Join(root, "wt")
	mkdir(t, wt)
	forged := filepath.Join(victim, ".git", "worktrees", "y")
	write(t, filepath.Join(wt, ".git"), "gitdir: "+forged+"\n")
	if got, want := WorkspaceRoot(wt), real(t, wt); got != want {
		t.Fatalf("missing gitdir: WorkspaceRoot = %q, want the checkout's own top %q", got, want)
	}
	// A file where the gitdir should be is no gitdir either.
	write(t, forged, "x")
	if got, want := WorkspaceRoot(wt), real(t, wt); got != want {
		t.Fatalf("gitdir is a file: WorkspaceRoot = %q, want the checkout's own top %q", got, want)
	}
}

// A worktree of a bare repository has no main checkout to group under: its own
// top is the workspace.
func TestWorkspaceRootWorktreeOfBareRepo(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "bare.git", "worktrees", "wt"))
	wt := filepath.Join(root, "wt")
	write(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(root, "bare.git", "worktrees", "wt")+"\n")
	if got, want := WorkspaceRoot(wt), real(t, wt); got != want {
		t.Fatalf("WorkspaceRoot = %q, want the worktree's own top %q", got, want)
	}
}

func TestWorkspaceRootOutsideRepo(t *testing.T) {
	if got := WorkspaceRoot(t.TempDir()); got != "" {
		t.Fatalf("WorkspaceRoot outside a repo = %q, want empty", got)
	}
	if got := WorkspaceRoot(""); got != "" {
		t.Fatalf("WorkspaceRoot of empty = %q, want empty", got)
	}
}

func TestWorkspaceRootResolvesSymlinks(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	mkdir(t, filepath.Join(repo, ".git"))
	mkdir(t, filepath.Join(repo, "a"))
	link := filepath.Join(root, "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	viaLink, direct := WorkspaceRoot(filepath.Join(link, "a")), WorkspaceRoot(filepath.Join(repo, "a"))
	if viaLink != direct || viaLink != Normalize(link) || viaLink != real(t, repo) {
		t.Fatalf("via link %q, direct %q, Normalize(link) %q: want one spelling", viaLink, direct, Normalize(link))
	}
}

func TestNormalize(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(root, filepath.Join(root, "l")); err != nil {
		t.Fatal(err)
	}
	if got, want := Normalize(filepath.Join(root, "l")+"/"), real(t, root); got != want {
		t.Fatalf("Normalize(link) = %q, want %q", got, want)
	}
	// A path that does not exist falls back to Clean.
	if got := Normalize("/no/such/../dir/"); got != "/no/dir" {
		t.Fatalf("Normalize(missing) = %q, want /no/dir", got)
	}
	if got := Normalize(""); got != "" {
		t.Fatalf("Normalize(empty) = %q, want empty", got)
	}
}

// recordIO swaps the package's filesystem seams for ones that note every path they are handed, for the test's life.
func recordIO(t *testing.T) *[]string {
	t.Helper()
	var seen []string
	ol, oo, oe := lstat, openFile, evalSymlinks
	lstat = func(p string) (os.FileInfo, error) { seen = append(seen, p); return ol(p) }
	evalSymlinks = func(p string) (string, error) { seen = append(seen, p); return oe(p) }
	openFile = func(p string, flag int, perm os.FileMode) (*os.File, error) {
		seen = append(seen, p)
		return oo(p, flag, perm)
	}
	t.Cleanup(func() { lstat, openFile, evalSymlinks = ol, oo, oe })
	return &seen
}

// #364: a worktree dir read from git's registry is text the repository's owner (an agent) wrote. The caller's
// no-I/O check (allow) judges it before anything stats or opens it, and nothing on the way to it follows a link: a
// planted pointer to a path outside what the caller serves, or to a path inside it that crosses a link out, makes no
// filesystem call on that path at all.
func TestWorktreesAskBeforeTouching(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	served := filepath.Join(base, "served")
	common := filepath.Join(served, "proj", ".git")
	inside := filepath.Join(served, "inside")
	addWorktree(t, common, "inside", inside)
	// A real checkout that answers the pointer, but outside what the caller serves.
	outside := filepath.Join(base, "outside")
	addWorktree(t, common, "far", filepath.Join(outside, "far"))
	// A path inside the served tree, through a link that leads outside it.
	if err := os.Symlink(outside, filepath.Join(served, "evil")); err != nil {
		t.Fatal(err)
	}
	gd := filepath.Join(common, "worktrees", "via")
	write(t, filepath.Join(gd, "gitdir"), filepath.Join(served, "evil", "via", ".git")+"\n")
	write(t, filepath.Join(outside, "via", ".git"), "gitdir: "+gd+"\n")

	var asked []string
	allow := func(dir string) bool {
		asked = append(asked, dir)
		return dir == served || strings.HasPrefix(dir, served+"/")
	}
	seen := recordIO(t)
	got := Worktrees(common, 64, allow)
	if len(got) != 1 || got[0] != inside {
		t.Errorf("Worktrees = %v, want [%s]", got, inside)
	}
	for _, p := range *seen {
		if strings.HasPrefix(p, outside+"/") || strings.HasPrefix(p, filepath.Join(served, "evil")+"/") {
			t.Errorf("touched %s: a path outside the served tree", p)
		}
	}
	if !slices.Contains(asked, filepath.Join(outside, "far")) {
		t.Errorf("allow was not asked about the outside checkout: %v", asked)
	}
	// A nil check serves nothing: the caller must say what it serves.
	if got := Worktrees(common, 64, nil); len(got) != 0 {
		t.Errorf("nil allow: %v", got)
	}
}

// A linked worktree under the repository (Claude Code's .claude/worktrees) groups under the main checkout.
func TestWorkspaceRootWorktreeUnderRepo(t *testing.T) {
	repo := real(t, t.TempDir())
	mkdir(t, filepath.Join(repo, ".git", "worktrees", "x"))
	wt := filepath.Join(repo, ".claude", "worktrees", "x")
	write(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(repo, ".git", "worktrees", "x")+"\n")
	if got := WorkspaceRoot(wt); got != repo {
		t.Fatalf("WorkspaceRoot = %q, want the main repo %q", got, repo)
	}
}

// #364: in an in-place session the box writes the .git file WorkspaceRoot reads (at spawn, at load, and from the
// workspace-roots API), so the gitdir it names is judged by its text before anything stats it: the main checkout it
// implies must hold the checkout or sit beside it, and the walk to the gitdir follows no link. A pointer anywhere else,
// or one through a link out of the checkout's folder, is never touched, and the checkout stands as its own workspace.
func TestWorkspaceRootJudgesPointerBeforeTouching(t *testing.T) {
	base := real(t, t.TempDir())
	outside := filepath.Join(base, "outside")
	mkdir(t, filepath.Join(outside, ".git", "worktrees", "wt"))
	ws := filepath.Join(base, "ws")
	far := filepath.Join(ws, "far")
	write(t, filepath.Join(far, ".git"), "gitdir: "+filepath.Join(outside, ".git", "worktrees", "wt")+"\n")
	if err := os.Symlink(outside, filepath.Join(ws, "evil")); err != nil {
		t.Fatal(err)
	}
	via := filepath.Join(ws, "via")
	write(t, filepath.Join(via, ".git"), "gitdir: "+filepath.Join(ws, "evil", ".git", "worktrees", "wt")+"\n")

	seen := recordIO(t)
	for _, wt := range []string{far, via} {
		if got := WorkspaceRoot(wt); got != wt {
			t.Errorf("WorkspaceRoot(%s) = %q, want the checkout's own top", wt, got)
		}
	}
	for _, p := range *seen {
		if p == outside || strings.HasPrefix(p, outside+"/") || strings.HasPrefix(p, filepath.Join(ws, "evil")+"/") {
			t.Errorf("touched %s: a path the pointer chose outside the checkout's repository", p)
		}
	}
}

// A pointer spelled through a link (git never writes one: it records real paths) is not followed, even when the
// link only sits above the checkout: Worktrees walks the path it was given link-free from "/".
func TestWorktreesPointerThroughALinkIsSkipped(t *testing.T) {
	base := real(t, t.TempDir())
	root := filepath.Join(base, "proj")
	common := filepath.Join(root, ".git")
	mkdir(t, common)
	realdir := filepath.Join(base, "realdir")
	mkdir(t, realdir)
	if err := os.Symlink(realdir, filepath.Join(base, "lnk")); err != nil {
		t.Fatal(err)
	}
	// The checkout is real, but its gitdir entry names it through base/lnk.
	wt := filepath.Join(realdir, "wt")
	addWorktree(t, common, "wt", wt)
	write(t, filepath.Join(common, "worktrees", "wt", "gitdir"), filepath.Join(base, "lnk", "wt", ".git")+"\n")
	if got := Worktrees(common, 64, all); len(got) != 0 {
		t.Fatalf("Worktrees = %v, want none (the pointer goes through a link)", got)
	}
	// The same checkout named by its real path is found.
	write(t, filepath.Join(common, "worktrees", "wt", "gitdir"), filepath.Join(wt, ".git")+"\n")
	if got := Worktrees(common, 64, all); len(got) != 1 || got[0] != wt {
		t.Fatalf("Worktrees = %v, want [%s]", got, wt)
	}
}

// byActivity registers n worktrees t-0..t-(n-1) and sets each registry HEAD's mtime to base+i hours, so t-i is the
// i-th oldest.
func byActivity(t *testing.T, common, root string, n int) (dirs []string, base time.Time) {
	t.Helper()
	base = time.Now().Add(-100 * time.Hour).Truncate(time.Second)
	for i := 0; i < n; i++ {
		name := "t-" + strconv.Itoa(i)
		wt := filepath.Join(root, name)
		addWorktree(t, common, name, wt)
		head := filepath.Join(common, "worktrees", name, "HEAD")
		write(t, head, "ref: refs/heads/x\n")
		if err := os.Chtimes(head, base, base.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, wt)
	}
	return dirs, base
}

func TestWorktreesByActivityOrdersNewestFirst(t *testing.T) {
	base := real(t, t.TempDir())
	common := filepath.Join(base, "proj", ".git")
	dirs, t0 := byActivity(t, common, filepath.Join(base, "w"), 3)
	got := WorktreesByActivity(common, 64, 64, all)
	if len(got) != 3 || got[0].Dir != dirs[2] || got[1].Dir != dirs[1] || got[2].Dir != dirs[0] {
		t.Fatalf("order = %+v, want %v newest first", got, dirs)
	}
	if !got[0].Active.Equal(t0.Add(2*time.Hour)) || !got[2].Active.Equal(t0) {
		t.Errorf("Active = %v .. %v", got[0].Active, got[2].Active)
	}
}

func TestWorktreesByActivityKeepDropsOldest(t *testing.T) {
	base := real(t, t.TempDir())
	common := filepath.Join(base, "proj", ".git")
	dirs, _ := byActivity(t, common, filepath.Join(base, "w"), 5)
	got := WorktreesByActivity(common, 64, 2, all)
	if len(got) != 2 || got[0].Dir != dirs[4] || got[1].Dir != dirs[3] {
		t.Fatalf("keep=2: %+v, want %v then %v", got, dirs[4], dirs[3])
	}
	if got := WorktreesByActivity(common, 64, 0, all); len(got) != 0 {
		t.Errorf("keep=0: %v", got)
	}
	if got := WorktreesByActivity(common, 0, 5, all); len(got) != 0 {
		t.Errorf("max=0: %v", got)
	}
	// max bounds what is READ, keep what is returned: reading 2 entries never yields more than 2.
	if got := WorktreesByActivity(common, 2, 5, all); len(got) != 2 {
		t.Errorf("max=2: %v", got)
	}
}

// A registry file that is a link, or no regular file, counts as no activity; ties break by Dir.
func TestWorktreesByActivityIgnoresLinksAndTies(t *testing.T) {
	base := real(t, t.TempDir())
	common := filepath.Join(base, "proj", ".git")
	old := filepath.Join(base, "old")
	fresh := filepath.Join(base, "fresh")
	addWorktree(t, common, "old", old)
	addWorktree(t, common, "fresh", fresh)
	// old's index is a symlink to a brand-new file: it must not make old look busy.
	target := filepath.Join(base, "newfile")
	write(t, target, "x")
	if err := os.Symlink(target, filepath.Join(common, "worktrees", "old", "index")); err != nil {
		t.Fatal(err)
	}
	// old's HEAD is a directory (not regular).
	mkdir(t, filepath.Join(common, "worktrees", "old", "HEAD"))
	write(t, filepath.Join(common, "worktrees", "fresh", "HEAD"), "x")
	got := WorktreesByActivity(common, 64, 64, all)
	if len(got) != 2 || got[0].Dir != fresh || got[1].Dir != old || !got[1].Active.IsZero() {
		t.Fatalf("got %+v", got)
	}
	// Equal activity (both zero) sorts by Dir.
	common2 := filepath.Join(base, "p2", ".git")
	addWorktree(t, common2, "b", filepath.Join(base, "zz", "b"))
	addWorktree(t, common2, "a", filepath.Join(base, "zz", "a"))
	got = WorktreesByActivity(common2, 64, 64, all)
	if len(got) != 2 || got[0].Dir != filepath.Join(base, "zz", "a") {
		t.Fatalf("tie order: %+v", got)
	}
}

// Same proof as TestWorktreesAskBeforeTouching: allow judges a checkout dir before anything under it is touched.
func TestWorktreesByActivityAsksBeforeTouching(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	served := filepath.Join(base, "served")
	common := filepath.Join(served, "proj", ".git")
	inside := filepath.Join(served, "inside")
	addWorktree(t, common, "inside", inside)
	outside := filepath.Join(base, "outside")
	addWorktree(t, common, "far", filepath.Join(outside, "far"))
	if err := os.Symlink(outside, filepath.Join(served, "evil")); err != nil {
		t.Fatal(err)
	}
	gd := filepath.Join(common, "worktrees", "via")
	write(t, filepath.Join(gd, "gitdir"), filepath.Join(served, "evil", "via", ".git")+"\n")
	write(t, filepath.Join(outside, "via", ".git"), "gitdir: "+gd+"\n")

	var asked []string
	allow := func(dir string) bool {
		asked = append(asked, dir)
		return dir == served || strings.HasPrefix(dir, served+"/")
	}
	seen := recordIO(t)
	got := WorktreesByActivity(common, 64, 64, allow)
	if len(got) != 1 || got[0].Dir != inside {
		t.Errorf("WorktreesByActivity = %v, want [%s]", got, inside)
	}
	for _, p := range *seen {
		if strings.HasPrefix(p, outside+"/") || strings.HasPrefix(p, filepath.Join(served, "evil")+"/") {
			t.Errorf("touched %s: a path outside the served tree", p)
		}
	}
	if !slices.Contains(asked, filepath.Join(outside, "far")) {
		t.Errorf("allow was not asked about the outside checkout: %v", asked)
	}
	if got := WorktreesByActivity(common, 64, 64, nil); len(got) != 0 {
		t.Errorf("nil allow: %v", got)
	}
}

// The same hostile registry as TestWorktreesHostile: the same entries are excluded, and nothing blocks.
func TestWorktreesByActivityHostile(t *testing.T) {
	base := real(t, t.TempDir())
	root := filepath.Join(base, "proj")
	common := filepath.Join(root, ".git")
	good := filepath.Join(base, "good")
	addWorktree(t, common, "good", good)
	write(t, filepath.Join(common, "worktrees", "etc", "gitdir"), "/etc/.git\n")
	elsewhere := filepath.Join(base, "elsewhere")
	write(t, filepath.Join(elsewhere, ".git"), "gitdir: "+filepath.Join(base, "other", ".git", "worktrees", "z")+"\n")
	write(t, filepath.Join(common, "worktrees", "noback", "gitdir"), filepath.Join(elsewhere, ".git")+"\n")
	realwt := filepath.Join(base, "realwt")
	addWorktree(t, common, "realwt", realwt)
	mkdir(t, filepath.Join(common, "worktrees", "lnk"))
	if err := os.Symlink(filepath.Join(common, "worktrees", "realwt", "gitdir"), filepath.Join(common, "worktrees", "lnk", "gitdir")); err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(common, "worktrees", "fifo"))
	if err := syscall.Mkfifo(filepath.Join(common, "worktrees", "fifo", "gitdir"), 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	big := make([]byte, 1<<20)
	for i := range big {
		big[i] = 'a'
	}
	write(t, filepath.Join(common, "worktrees", "big", "gitdir"), "/"+string(big))
	write(t, filepath.Join(common, "worktrees", "rel", "gitdir"), "../good/.git\n")
	write(t, filepath.Join(common, "worktrees", "nogit", "gitdir"), good+"\n")
	lw := filepath.Join(base, "linkwt")
	if err := os.Symlink(good, lw); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(common, "worktrees", "linkwt", "gitdir"), filepath.Join(lw, ".git")+"\n")
	write(t, filepath.Join(common, "worktrees", "plainfile"), "x")

	done := make(chan []Worktree, 1)
	go func() { done <- WorktreesByActivity(common, 64, 64, all) }()
	select {
	case got := <-done:
		var dirs []string
		for _, w := range got {
			dirs = append(dirs, w.Dir)
		}
		sort.Strings(dirs)
		want := []string{good, realwt}
		sort.Strings(want)
		if !slices.Equal(dirs, want) {
			t.Fatalf("WorktreesByActivity = %v, want %v", dirs, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WorktreesByActivity blocked")
	}
}

// Worktrees and WorktreesByActivity judge the same registry the same way.
func TestWorktreesUnchanged(t *testing.T) {
	base := real(t, t.TempDir())
	common := filepath.Join(base, "proj", ".git")
	byActivity(t, common, filepath.Join(base, "w"), 4)
	write(t, filepath.Join(common, "worktrees", "etc", "gitdir"), "/etc/.git\n")
	want := Worktrees(common, 64, all)
	var got []string
	for _, w := range WorktreesByActivity(common, 64, 64, all) {
		got = append(got, w.Dir)
	}
	sort.Strings(got)
	if len(want) != 4 || !slices.Equal(got, want) {
		t.Fatalf("Worktrees = %v, WorktreesByActivity = %v", want, got)
	}
}

func TestLinkedWorktreePointer(t *testing.T) {
	d := real(t, t.TempDir())
	cases := []struct {
		name string
		mk   func(p string)
		want bool
	}{
		{"worktree", func(p string) { write(t, p, "gitdir: /r/.git/worktrees/x\n") }, true},
		{"relative worktree", func(p string) { write(t, p, "gitdir: ../../.git/worktrees/x\n") }, true},
		{"submodule", func(p string) { write(t, p, "gitdir: /r/.git/modules/x\n") }, false},
		{"directory", func(p string) { mkdir(t, p) }, false},
		{"no gitdir prefix", func(p string) { write(t, p, "/r/.git/worktrees/x\n") }, false},
		{"bare worktrees segment", func(p string) { write(t, p, "gitdir: ../worktrees\n") }, false},
		{"worktrees is the leaf", func(p string) { write(t, p, "gitdir: /r/.git/worktrees\n") }, false},
		{"empty", func(p string) { write(t, p, "") }, false},
		{"fifo", func(p string) {
			if err := syscall.Mkfifo(p, 0o644); err != nil {
				t.Skip("mkfifo:", err)
			}
		}, false},
		{"symlink", func(p string) {
			tgt := p + ".real"
			write(t, tgt, "gitdir: /r/.git/worktrees/x\n")
			if err := os.Symlink(tgt, p); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for i, c := range cases {
		p := filepath.Join(d, string(rune('a'+i)), ".git")
		mkdir(t, filepath.Dir(p))
		c.mk(p)
		done := make(chan bool, 1)
		go func() { done <- LinkedWorktreePointer(p) }()
		select {
		case got := <-done:
			if got != c.want {
				t.Errorf("%s: LinkedWorktreePointer = %v, want %v", c.name, got, c.want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: blocked", c.name)
		}
	}
	if LinkedWorktreePointer(filepath.Join(d, "missing", ".git")) {
		t.Error("missing file is no pointer")
	}
}

// The gitdir text is matched as a string: the path it names is never touched.
func TestLinkedWorktreePointerNeverTouchesTheText(t *testing.T) {
	d := real(t, t.TempDir())
	p := filepath.Join(d, ".git")
	named := filepath.Join(d, "named", ".git", "worktrees", "x")
	write(t, p, "gitdir: "+named+"\n")
	seen := recordIO(t)
	if !LinkedWorktreePointer(p) {
		t.Fatal("want true")
	}
	for _, s := range *seen {
		if s != p {
			t.Errorf("touched %s, only %s may be opened", s, p)
		}
	}
}

// swapRegistryOnOpen makes the package's open of <common>/worktrees find something else there: right before the real
// open, the registry folder is moved aside and swap puts its replacement in place. Any check made before the open
// (an Lstat) saw the real folder, so only a judgment made on the opened descriptor can notice.
func swapRegistryOnOpen(t *testing.T, common string, swap func(reg string)) {
	t.Helper()
	reg := filepath.Join(common, "worktrees")
	oo := openFile
	var once sync.Once
	openFile = func(p string, flag int, perm os.FileMode) (*os.File, error) {
		if p == reg {
			once.Do(func() {
				if err := os.Rename(reg, reg+".moved"); err != nil {
					t.Error(err)
					return
				}
				swap(reg)
			})
		}
		return oo(p, flag, perm)
	}
	t.Cleanup(func() { openFile = oo })
}

// listWithin runs list in a goroutine and fails the test when it has not returned within a second.
func listWithin[T any](t *testing.T, list func() []T) []T {
	t.Helper()
	done := make(chan []T, 1)
	go func() { done <- list() }()
	select {
	case got := <-done:
		return got
	case <-time.After(time.Second):
		t.Fatal("the registry read blocked")
		return nil
	}
}

// A box that owns the repository swaps the registry folder for a FIFO between the Lstat and the open: the open must
// not wait for a writer, and nothing is listed.
func TestWorktreesRegistrySwappedForFIFODoesNotBlock(t *testing.T) {
	base := real(t, t.TempDir())
	common := filepath.Join(base, "proj", ".git")
	byActivity(t, common, filepath.Join(base, "w"), 2)
	for _, list := range []func() int{
		func() int { return len(listWithin(t, func() []string { return Worktrees(common, 64, all) })) },
		func() int {
			return len(listWithin(t, func() []Worktree { return WorktreesByActivity(common, 64, 64, all) }))
		},
	} {
		reg := filepath.Join(common, "worktrees")
		os.RemoveAll(reg + ".moved")
		swapRegistryOnOpen(t, common, func(reg string) {
			if err := syscall.Mkfifo(reg, 0o644); err != nil {
				t.Error(err)
			}
		})
		if n := list(); n != 0 {
			t.Fatalf("listed %d worktrees from a FIFO", n)
		}
		// Put the real registry back for the next list.
		os.Remove(reg)
		if err := os.Rename(reg+".moved", reg); err != nil {
			t.Fatal(err)
		}
	}
}

// The same swap for a link to a folder that holds a well-formed entry, answered by its checkout: the link is not
// followed, so nothing is listed.
func TestWorktreesRegistrySwappedForLinkIsNotFollowed(t *testing.T) {
	base := real(t, t.TempDir())
	common := filepath.Join(base, "proj", ".git")
	mkdir(t, filepath.Join(common, "worktrees"))
	elsewhere := filepath.Join(base, "elsewhere")
	wt := filepath.Join(base, "planted")
	// The entry is spelled through the registry's own path, so once the link is followed every later check passes.
	write(t, filepath.Join(elsewhere, "x", "gitdir"), filepath.Join(wt, ".git")+"\n")
	write(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(common, "worktrees", "x")+"\n")
	for _, list := range []func() int{
		func() int { return len(listWithin(t, func() []string { return Worktrees(common, 64, all) })) },
		func() int {
			return len(listWithin(t, func() []Worktree { return WorktreesByActivity(common, 64, 64, all) }))
		},
	} {
		reg := filepath.Join(common, "worktrees")
		swapRegistryOnOpen(t, common, func(reg string) {
			if err := os.Symlink(elsewhere, reg); err != nil {
				t.Error(err)
			}
		})
		if n := list(); n != 0 {
			t.Fatalf("listed %d worktrees through a link", n)
		}
		os.Remove(reg)
		if err := os.Rename(reg+".moved", reg); err != nil {
			t.Fatal(err)
		}
	}
}

// LinkedWorktreePointerIn judges the .git of an open folder exactly as LinkedWorktreePointer judges a path, without
// blocking, and reads the folder it was handed even once a link has been swapped in for it.
func TestLinkedWorktreePointerIn(t *testing.T) {
	d := real(t, t.TempDir())
	pointer := func(p string) { write(t, p, "gitdir: /r/.git/worktrees/x\n") }
	cases := []struct {
		name string
		mk   func(p string)
		want bool
	}{
		{"worktree", pointer, true},
		{"submodule", func(p string) { write(t, p, "gitdir: /r/.git/modules/x\n") }, false},
		{"directory", func(p string) { mkdir(t, p) }, false},
		{"fifo", func(p string) {
			if err := syscall.Mkfifo(p, 0o644); err != nil {
				t.Skip("mkfifo:", err)
			}
		}, false},
		{"symlink", func(p string) {
			pointer(p + ".real")
			if err := os.Symlink(p+".real", p); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"missing", func(string) {}, false},
	}
	for i, c := range cases {
		dir := filepath.Join(d, string(rune('a'+i)))
		mkdir(t, dir)
		c.mk(filepath.Join(dir, ".git"))
		f, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan bool, 1)
		go func() { done <- LinkedWorktreePointerIn(f) }()
		select {
		case got := <-done:
			if got != c.want {
				t.Errorf("%s: LinkedWorktreePointerIn = %v, want %v", c.name, got, c.want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: blocked", c.name)
		}
		f.Close()
	}
	// The folder is swapped for a link to one holding a pointer after it was opened: the open folder is read.
	plain, other := filepath.Join(d, "plain"), filepath.Join(d, "other")
	mkdir(t, plain)
	pointer(filepath.Join(other, ".git"))
	f, err := os.Open(plain)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(plain, plain+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, plain); err != nil {
		t.Fatal(err)
	}
	if LinkedWorktreePointerIn(f) {
		t.Fatal("read the .git of the link's target, not of the open folder")
	}
}

package memhome

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-c", "user.email=m@x", "-c", "user.name=m"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func realTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestClaudeProjectSlug(t *testing.T) {
	if got := ClaudeProjectSlug("/home/u/my.repo_x"); got != "-home-u-my-repo-x" {
		t.Fatalf("got %q", got)
	}
}

func mainRepo(t *testing.T) (base, main string) {
	base = realTemp(t)
	main = filepath.Join(base, "main")
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, main, "init", "-q")
	gitIn(t, main, "commit", "-q", "--allow-empty", "-m", "i")
	return base, main
}

func TestClaudeProjectRootMainTree(t *testing.T) {
	_, main := mainRepo(t)
	if got := ClaudeProjectRoot(main); got != main {
		t.Fatalf("got %q want %q", got, main)
	}
}

func TestClaudeProjectRootWorktree(t *testing.T) {
	base, main := mainRepo(t)
	wt := filepath.Join(base, "wt")
	gitIn(t, main, "worktree", "add", "-q", wt)
	if got := ClaudeProjectRoot(wt); got != main {
		t.Fatalf("got %q want %q", got, main)
	}
}

func TestClaudeProjectRootSubdir(t *testing.T) {
	_, main := mainRepo(t)
	sub := filepath.Join(main, "sub", "dir")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ClaudeProjectRoot(sub); got != main {
		t.Fatalf("got %q want %q", got, main)
	}
}

func TestClaudeProjectRootNoGit(t *testing.T) {
	d := realTemp(t)
	if got := ClaudeProjectRoot(d); got != d {
		t.Fatalf("got %q want %q", got, d)
	}
}

func TestClaudeProjectRootSymlinkedParent(t *testing.T) {
	base, main := mainRepo(t)
	lnk := filepath.Join(realTemp(t), "lnk")
	if err := os.Symlink(base, lnk); err != nil {
		t.Fatal(err)
	}
	if got := ClaudeProjectRoot(filepath.Join(lnk, "main")); got != main {
		t.Fatalf("got %q want %q", got, main)
	}
}

// #462: a worktree whose .git file names its admin dir through a symlink (the
// way a macOS temp path runs through /var → /private/var) still gets the main
// tree's resolved path, the same one the main tree itself gets.
func TestClaudeProjectRootWorktreeGitdirThroughSymlink(t *testing.T) {
	base, main := mainRepo(t)
	wt := filepath.Join(base, "wt")
	gitIn(t, main, "worktree", "add", "-q", wt)
	lnk := filepath.Join(realTemp(t), "lnk")
	if err := os.Symlink(base, lnk); err != nil {
		t.Fatal(err)
	}
	line := "gitdir: " + filepath.Join(lnk, "main", ".git", "worktrees", "wt") + "\n"
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ClaudeProjectRoot(wt); got != main {
		t.Fatalf("got %q want %q", got, main)
	}
	if got := ClaudeProjectRoot(main); got != main {
		t.Fatalf("main tree: got %q want %q", got, main)
	}
}

func TestClaudeProjectRootGitfileWithoutCommondir(t *testing.T) {
	base := realTemp(t)
	proj := filepath.Join(base, "proj")
	gd := filepath.Join(base, "gd")
	for _, d := range []string{proj, gd} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(proj, ".git"), []byte("gitdir: "+gd+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(proj, "a")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ClaudeProjectRoot(sub); got != proj {
		t.Fatalf("got %q want %q", got, proj)
	}
}

func rootOrFast(t *testing.T, dir, want string) {
	t.Helper()
	done := make(chan string, 1)
	go func() { done <- ClaudeProjectRoot(dir) }()
	select {
	case got := <-done:
		if got != want {
			t.Fatalf("got %q want %q", got, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ClaudeProjectRoot blocked")
	}
}

func TestClaudeProjectRootGitFifo(t *testing.T) {
	d := realTemp(t)
	if err := syscall.Mkfifo(filepath.Join(d, ".git"), 0o600); err != nil {
		t.Fatal(err)
	}
	rootOrFast(t, d, d)
}

// worktreeOf makes a real worktree wt of main and returns its path.
func worktreeOf(t *testing.T) (main, wt string) {
	base, main := mainRepo(t)
	wt = filepath.Join(base, "wt")
	gitIn(t, main, "worktree", "add", "-q", wt)
	return main, wt
}

func TestClaudeProjectRootGitSymlink(t *testing.T) {
	main, wt := worktreeOf(t)
	d := filepath.Join(filepath.Dir(wt), "proj")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	// .git is a link to a valid worktree .git FILE: following it would give main
	if err := os.Symlink(filepath.Join(wt, ".git"), filepath.Join(d, ".git")); err != nil {
		t.Fatal(err)
	}
	if got := ClaudeProjectRoot(wt); got != main {
		t.Fatalf("sanity: worktree gives %q", got)
	}
	rootOrFast(t, d, d)
}

func TestClaudeProjectRootOversize(t *testing.T) {
	main, wt := worktreeOf(t)
	b, err := os.ReadFile(filepath.Join(wt, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimRight(string(b), "\n")
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte(line+strings.Repeat(" ", 5000)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = main
	rootOrFast(t, wt, wt) // padded past 4 KiB: refused, not resolved to main
}

func TestClaudeProjectRootCommondirSymlink(t *testing.T) {
	_, wt := worktreeOf(t)
	b, _ := os.ReadFile(filepath.Join(wt, ".git"))
	admin := strings.TrimSpace(strings.TrimPrefix(string(b), "gitdir:"))
	cd := filepath.Join(admin, "commondir")
	real := filepath.Join(realTemp(t), "cd")
	if err := os.WriteFile(real, []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cd); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, cd); err != nil {
		t.Fatal(err)
	}
	rootOrFast(t, wt, wt)
}

func TestClaudeProjectRootCommondirFifoOrSymlink(t *testing.T) {
	base, main := mainRepo(t)
	wt := filepath.Join(base, "wt")
	gitIn(t, main, "worktree", "add", "-q", wt)
	cd := filepath.Join(main, ".git", "worktrees", "wt", "commondir")
	if err := os.Remove(cd); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(cd, 0o600); err != nil {
		t.Fatal(err)
	}
	rootOrFast(t, wt, wt)
}

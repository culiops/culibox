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

func TestClaudeProjectRootGitSymlink(t *testing.T) {
	base, main := mainRepo(t)
	d := filepath.Join(base, "proj")
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(main, ".git"), filepath.Join(d, ".git")); err != nil {
		t.Fatal(err)
	}
	rootOrFast(t, d, d) // never followed: the dir holding the link
}

func TestClaudeProjectRootOversize(t *testing.T) {
	d := realTemp(t)
	big := "gitdir: /x\n" + strings.Repeat("a", 5000)
	if err := os.WriteFile(filepath.Join(d, ".git"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	rootOrFast(t, d, d)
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

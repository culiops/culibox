package desk

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Below is by identity: a folder inside Desk, also through a link, is below;
// Desk itself, a sibling and an ancestor are not.
func TestBelow(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dp := filepath.Join(home, "culibox")
	sub := filepath.Join(dp, "notes", "deep")
	other := filepath.Join(home, "other")
	for _, d := range []string{sub, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(home, "link")
	if err := os.Symlink(dp, link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		cwd  string
		want bool
	}{
		{"subfolder", filepath.Join(dp, "notes"), true},
		{"deep subfolder", sub, true},
		{"through a link", filepath.Join(link, "notes"), true},
		{"not made yet", filepath.Join(dp, "new", "folder"), true},
		{"Desk itself", dp, false},
		{"Desk through a link", link, false},
		{"a sibling", other, false},
		{"an ancestor", home, false},
	} {
		if got := Below(dp, c.cwd, false); got != c.want {
			t.Errorf("%s: Below = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestHasGit(t *testing.T) {
	dp := t.TempDir()
	if ok, err := HasGit(dp); ok || err != nil {
		t.Fatalf("empty: %v, %v", ok, err)
	}
	if ok, err := HasGit(filepath.Join(dp, "absent")); ok || err != nil {
		t.Fatalf("absent folder: %v, %v", ok, err)
	}
	if err := os.WriteFile(filepath.Join(dp, ".git"), []byte("gitdir: x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := HasGit(dp); !ok || err != nil {
		t.Fatalf("gitdir file: %v, %v", ok, err)
	}
}

// GitFolder is the first folder from cwd up to and including Desk's folder that
// holds a .git (git walks up and stops there); a .git below cwd is not seen.
func TestGitFolder(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dp := filepath.Join(home, "culibox")
	notes := filepath.Join(dp, "notes")
	deep := filepath.Join(notes, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	// A .git above Desk is not Desk's to refuse.
	if err := os.Mkdir(filepath.Join(home, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := func(cwd string) string {
		t.Helper()
		p, err := GitFolder(dp, cwd, false)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := got(deep); p != "" {
		t.Fatalf("no .git up to Desk: %q", p)
	}
	if err := os.Mkdir(filepath.Join(notes, "a", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p := got(notes); p != "" {
		t.Fatalf("a .git below cwd: %q", p)
	}
	if p := got(deep); p != filepath.Join(notes, "a") {
		t.Fatalf("nearest .git = %q, want %s", p, filepath.Join(notes, "a"))
	}
	if err := os.WriteFile(filepath.Join(dp, ".git"), []byte("gitdir: x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := got(notes); p != dp {
		t.Fatalf("Desk's own .git = %q, want %s", p, dp)
	}
	if p := got(dp); p != dp {
		t.Fatalf("at Desk = %q, want %s", p, dp)
	}
}

// Git finds its .git from the physical folder (getcwd), so a folder reached
// through a symlink inside Desk is walked as resolved: notes -> x/y with x/.git
// is x's .git, though the spelled chain (notes, Desk) holds none. The spelled
// chain is still walked: a .git it reaches through a link stays refused.
func TestGitFolderWalksTheResolvedFolder(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dp := filepath.Join(home, "culibox")
	x := filepath.Join(dp, "x")
	if err := os.MkdirAll(filepath.Join(x, "y"), 0o755); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(dp, "notes")
	if err := os.Symlink(filepath.Join("x", "y"), notes); err != nil {
		t.Fatal(err)
	}
	if p, err := GitFolder(dp, notes, false); err != nil || p != "" {
		t.Fatalf("no .git anywhere: %q, %v", p, err)
	}
	if err := os.Mkdir(filepath.Join(x, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p, err := GitFolder(dp, notes, false); err != nil || p != x {
		t.Fatalf("notes -> x/y with x/.git: %q, %v; want %s", p, err, x)
	}
	// Desk reached through a symlinked spelling of Desk itself.
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(dp, alias); err != nil {
		t.Fatal(err)
	}
	if p, err := GitFolder(alias, filepath.Join(alias, "notes"), false); err != nil || p != x {
		t.Fatalf("through Desk's alias: %q, %v; want %s", p, err, x)
	}
	// A link inside Desk to a repo outside it: the spelled chain still sees it.
	out := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(out, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dp, "link")
	if err := os.Symlink(out, link); err != nil {
		t.Fatal(err)
	}
	if p, err := GitFolder(dp, link, false); err != nil || p != link {
		t.Fatalf("link to a repo outside Desk: %q, %v; want %s", p, err, link)
	}
}

// A folder whose real path is too long to resolve, reached through short links
// inside Desk (notes -> l1/l2), cannot be walked as git walks it: that is a
// refusal, never "no .git" from the spelling alone.
func TestGitFolderRefusesAFolderItCannotResolve(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dp := filepath.Join(home, "culibox")
	if err := os.MkdirAll(filepath.Join(dp, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 18 levels of 240-byte names below x: the real path passes 4096 bytes, so
	// it is built relative to each level (os.Root), as a box could.
	var names []string
	r, err := os.OpenRoot(filepath.Join(dp, "x"))
	if err != nil {
		t.Fatal(err)
	}
	roots := []*os.Root{r}
	defer func() {
		for _, r := range roots {
			r.Close()
		}
	}()
	for i := 0; i < 18; i++ {
		n := strings.Repeat(string(rune('a'+i)), 240)
		names = append(names, n)
		if err := r.Mkdir(n, 0o755); err != nil {
			t.Fatal(err)
		}
		if r, err = r.OpenRoot(n); err != nil {
			t.Fatal(err)
		}
		roots = append(roots, r)
	}
	// roots[9] is x/a…/…/i…: l1 reaches it, l2 inside it reaches the bottom.
	if err := os.Symlink(filepath.Join(append([]string{"x"}, names[:9]...)...), filepath.Join(dp, "l1")); err != nil {
		t.Fatal(err)
	}
	if err := roots[9].Symlink(filepath.Join(names[9:]...), "l2"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("l1", "l2"), filepath.Join(dp, "notes")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dp, "x", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := filepath.EvalSymlinks(filepath.Join(dp, "notes")); err == nil {
		t.Skip("this filesystem resolves the long path; nothing to test")
	}
	p, err := GitFolder(dp, filepath.Join(dp, "notes"), false)
	if err == nil {
		t.Fatalf("GitFolder = %q, nil; want a refusal for a folder it cannot resolve", p)
	}
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if p != filepath.Join(dp, "notes") || len(err.Error()) > 600 {
		t.Fatalf("refusal names %q in %d bytes; want the folder as given, a short sentence", p, len(err.Error()))
	}
}

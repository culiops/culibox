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

func TestGitEntry(t *testing.T) {
	dp := t.TempDir()
	if e, err := GitEntry(dp); e != "" || err != nil {
		t.Fatalf("empty: %q, %v", e, err)
	}
	if e, err := GitEntry(filepath.Join(dp, "absent")); e != "" || err != nil {
		t.Fatalf("absent folder: %q, %v", e, err)
	}
	if err := os.WriteFile(filepath.Join(dp, ".git"), []byte("gitdir: x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if e, err := GitEntry(dp); e != ".git" || err != nil {
		t.Fatalf("gitdir file: %q, %v", e, err)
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
		var first string
		for i, fold := range []bool{false, true} {
			p, e, err := GitFolder(dp, cwd, fold)
			if err != nil {
				t.Fatal(err)
			}
			if (p == "") != (e == "") || (p != "" && e != ".git") {
				t.Fatalf("GitFolder(%s, fold=%v) = %q, entry %q; want a .git entry exactly when a folder is named", cwd, fold, p, e)
			}
			if i == 0 {
				first = p
			} else if p != first {
				t.Fatalf("GitFolder(%s): fold=false names %q, fold=true names %q", cwd, first, p)
			}
		}
		return first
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
// is x's .git, though the spelled chain (notes, Desk) holds none. A folder of
// Desk that leads outside Desk is refused whatever is there: git walks folders
// a box may have chosen, which CuliBox does not check.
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
	for _, fold := range []bool{false, true} {
		if p, _, err := GitFolder(dp, notes, fold); err != nil || p != "" {
			t.Fatalf("no .git anywhere (fold=%v): %q, %v", fold, p, err)
		}
	}
	if err := os.Mkdir(filepath.Join(x, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, fold := range []bool{false, true} {
		if p, e, err := GitFolder(dp, notes, fold); err != nil || p != x || e != ".git" {
			t.Fatalf("notes -> x/y with x/.git (fold=%v): %q, %q, %v; want %s", fold, p, e, err, x)
		}
	}
	// Desk reached through a symlinked spelling of Desk itself.
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(dp, alias); err != nil {
		t.Fatal(err)
	}
	for _, fold := range []bool{false, true} {
		if p, e, err := GitFolder(alias, filepath.Join(alias, "notes"), fold); err != nil || p != x || e != ".git" {
			t.Fatalf("through Desk's alias (fold=%v): %q, %q, %v; want %s", fold, p, e, err, x)
		}
	}
	// Links inside Desk that lead outside it: to a repo, below a folder whose
	// .git git would find, or to a plain folder.
	out := filepath.Join(home, "out")
	for _, d := range []string{filepath.Join(out, "repo", ".git"), filepath.Join(out, "a", "b"), filepath.Join(out, "a", ".git"), filepath.Join(out, "plain")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{filepath.Join(out, "repo"), filepath.Join(out, "a", "b"), filepath.Join(out, "plain")} {
		link := filepath.Join(dp, "link-"+filepath.Base(target))
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		for _, fold := range []bool{false, true} {
			p, _, err := GitFolder(dp, link, fold)
			if !errors.Is(err, ErrGitInDesk) || p != link || !strings.Contains(err.Error(), link+" leads to a folder outside Desk") {
				t.Fatalf("link to %s (fold=%v): %q, %v; want ErrGitInDesk naming %s", target, fold, p, err, link)
			}
		}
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
	// it is built relative to each level (os.Root), as a box could. Every third
	// level holds a link to the next three (a target under 1000 bytes, as macOS
	// caps one at 1024), and notes is l/l/l/l/l/l.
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
	var names []string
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
	if err := os.Symlink(filepath.Join("x", names[0], names[1], names[2]), filepath.Join(dp, "l")); err != nil {
		t.Fatal(err)
	}
	for i := 3; i < 18; i += 3 {
		if err := roots[i].Symlink(filepath.Join(names[i], names[i+1], names[i+2]), "l"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("l", "l", "l", "l", "l", "l"), filepath.Join(dp, "notes")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dp, "x", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := filepath.EvalSymlinks(filepath.Join(dp, "notes")); err == nil {
		t.Skip("this filesystem resolves the long path; nothing to test")
	}
	for _, fold := range []bool{false, true} {
		p, _, err := GitFolder(dp, filepath.Join(dp, "notes"), fold)
		if err == nil {
			t.Fatalf("GitFolder(fold=%v) = %q, nil; want a refusal for a folder it cannot resolve", fold, p)
		}
		if !errors.Is(err, ErrGitInDesk) {
			t.Fatalf("err = %v, want ErrGitInDesk", err)
		}
		if p != filepath.Join(dp, "notes") || len(err.Error()) > 600 {
			t.Fatalf("refusal names %q in %d bytes; want the folder as given, a short sentence", p, len(err.Error()))
		}
	}
}

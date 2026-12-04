package desk

import (
	"os"
	"path/filepath"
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

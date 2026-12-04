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

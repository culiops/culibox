package desk

import (
	"os"
	"path/filepath"
	"testing"
)

// Contains: p is ws or below it, by identity. A link to ws, a `..`, a trailing
// slash and a link into a folder below ws are all spellings of the same place.
func TestContains(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(home, "culibox", "sub")
	deeper := filepath.Join(ws, "deeper")
	sibling := filepath.Join(home, "culibox", "sibling")
	outside := filepath.Join(home, "outside")
	for _, d := range []string{deeper, sibling, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkToWs := filepath.Join(outside, "ws")
	linkToDeeper := filepath.Join(outside, "deeper")
	if err := os.Symlink(ws, linkToWs); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(deeper, linkToDeeper); err != nil {
		t.Fatal(err)
	}
	for _, fold := range []bool{false, true} {
		for _, c := range []struct {
			name string
			p    string
			want bool
		}{
			{"ws itself", ws, true},
			{"trailing slash", ws + "/", true},
			{"dot dot", filepath.Join(deeper, "..", "deeper"), true},
			{"below ws", deeper, true},
			{"not made yet", filepath.Join(deeper, "new", "x"), true},
			{"a link to ws", linkToWs, true},
			{"below a link to ws", filepath.Join(linkToWs, "deeper"), true},
			{"a link to a folder below ws", linkToDeeper, true},
			{"a sibling", sibling, false},
			{"the parent of ws", filepath.Dir(ws), false},
			{"another folder", outside, false},
			{"a name that only starts like ws", ws + "-2", false},
		} {
			if got := Contains(ws, c.p, fold); got != c.want {
				t.Errorf("fold=%v %s: Contains(%q, %q) = %v, want %v", fold, c.name, ws, c.p, got, c.want)
			}
		}
		// A link to ws as the workspace: its target is the workspace.
		if !Contains(linkToWs, deeper, fold) {
			t.Errorf("fold=%v: a link as the workspace does not cover a folder below its target", fold)
		}
	}
}

// When ws cannot be read the comparison is lexical, case-folded only when fold is
// set (macOS). When it can be read, identity decides whatever the spelling says.
func TestContainsFoldFallback(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "culibox", "sub") // nothing below root exists
	for _, c := range []struct {
		p    string
		fold bool
		want bool
	}{
		{ws, false, true},
		{filepath.Join(ws, "x"), false, true},
		{filepath.Join(root, "Culibox", "SUB"), false, false},
		{filepath.Join(root, "Culibox", "SUB"), true, true},
		{filepath.Join(root, "Culibox", "SUB", "x"), true, true},
		{filepath.Join(root, "culibox"), true, false},
		{ws + "-2", true, false},
	} {
		if got := Contains(ws, c.p, c.fold); got != c.want {
			t.Errorf("Contains(%q, %q, fold=%v) = %v, want %v", ws, c.p, c.fold, got, c.want)
		}
	}
}

// Two folders whose names differ only by case are two folders when both exist,
// even with fold set (a case-sensitive volume).
func TestContainsIdentityBeatsFold(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b := filepath.Join(root, "sub"), filepath.Join(root, "Sub")
	for _, d := range []string{a, b} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "SUB")); err == nil {
		t.Skip("case-insensitive filesystem: the two names are one folder")
	}
	if Contains(a, b, true) {
		t.Error("a different folder whose name differs by case is covered (fold=true)")
	}
}

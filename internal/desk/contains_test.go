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

// Contains covers every way a box over ws can redirect p (#404): p spelled
// through a link that sits in ws (it can swap the link), a chain of links that
// passes through one in ws though neither p nor where it ends is in ws, a
// relative target that goes down into ws and back out with `..`. A walk that
// cannot finish (a loop) is covered: where p leads cannot be told. A box beside
// or below where p leads, with no link of the walk in it, is not.
func TestContainsThroughLinks(t *testing.T) {
	dp, sub, other := walkTree(t)
	symlink(t, other, filepath.Join(sub, "link"))                      // Desk/sub/link -> Desk/other
	symlink(t, filepath.Join(sub, "y2"), filepath.Join(dp, "x"))       // Desk/x -> Desk/sub/y2
	symlink(t, other, filepath.Join(sub, "y2"))                        // Desk/sub/y2 -> Desk/other
	symlink(t, "sub/deep/../../other", filepath.Join(dp, "dotdot"))    // Desk/dotdot -> Desk/other, through sub/deep
	symlink(t, filepath.Join(dp, "loop2"), filepath.Join(dp, "loop1")) // a loop
	symlink(t, filepath.Join(dp, "loop1"), filepath.Join(dp, "loop2")) //
	symlink(t, other, filepath.Join(dp, "plain"))                      // Desk/plain -> Desk/other, nothing in sub
	for _, fold := range []bool{false, true} {
		for _, c := range []struct {
			name, ws, p string
			want        bool
		}{
			{"spelled through a link in ws", sub, filepath.Join(sub, "link"), true},
			{"a chain through a link in ws", sub, filepath.Join(dp, "x"), true},
			{"a target down into ws and back out", sub, filepath.Join(dp, "dotdot"), true},
			{"not made yet below a link in ws", sub, filepath.Join(sub, "link", "new"), true},
			{"not made yet through a chain", sub, filepath.Join(dp, "x", "new"), true},
			{"a link loop", sub, filepath.Join(dp, "loop1"), true},
			{"below a link loop", other, filepath.Join(dp, "loop1", "x"), true},
			{"a link outside ws to beside it", sub, filepath.Join(dp, "plain"), false},
			{"beside ws", sub, other, false},
			{"Desk above ws", sub, dp, false},
			{"ws below where p leads", filepath.Join(sub, "deep"), sub, false},
			{"ws is where the chain ends", other, filepath.Join(dp, "x"), true},
		} {
			if got := Contains(c.ws, c.p, fold); got != c.want {
				t.Errorf("fold=%v %s: Contains(%q, %q) = %v, want %v", fold, c.name, c.ws, c.p, got, c.want)
			}
		}
	}
}

// walkTree is a Desk-like folder with sub/y, sub/deep and other in it, under a
// resolved temp root.
func walkTree(t *testing.T) (dp, sub, other string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dp = filepath.Join(root, "desk")
	sub = filepath.Join(dp, "sub")
	other = filepath.Join(dp, "other")
	for _, d := range []string{filepath.Join(sub, "y"), filepath.Join(sub, "deep"), other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dp, sub, other
}

func symlink(t *testing.T, target, at string) {
	t.Helper()
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}

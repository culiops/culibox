package box

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
)

// linkWalkTree is a Desk-like folder with sub/y, sub/deep and other in it, under a
// resolved temp root.
func linkWalkTree(t *testing.T) (dp, sub, other string) {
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

// WalkPath resolves as the kernel does and names every folder it looked a name up
// in (#404): a link's own folder, each folder of a chain of links, a folder a
// relative target goes down into and back out of with `..`.
func TestWalkPathLookedFolders(t *testing.T) {
	dp, sub, other := linkWalkTree(t)
	symlink(t, "sub/y", filepath.Join(dp, "rel"))                         // relative target
	symlink(t, other, filepath.Join(sub, "abs"))                          // absolute target, in sub
	symlink(t, filepath.Join(sub, "toother"), filepath.Join(dp, "chain")) // Desk/chain -> Desk/sub/toother
	symlink(t, other, filepath.Join(sub, "toother"))                      // -> Desk/other
	symlink(t, "sub/deep/../../other", filepath.Join(dp, "dotdot"))       // down into sub/deep and back out
	for _, c := range []struct {
		name, p, folder string
		looked          []string // must be in Looked
		notLooked       []string // must not be
	}{
		{"a plain folder", filepath.Join(sub, "y"), filepath.Join(sub, "y"), []string{dp, sub}, []string{filepath.Join(sub, "y"), other}},
		{"a relative target", filepath.Join(dp, "rel"), filepath.Join(sub, "y"), []string{dp, sub}, []string{other}},
		{"an absolute target in a folder of its own", filepath.Join(sub, "abs"), other, []string{dp, sub}, nil},
		{"a chain through a link in sub", filepath.Join(dp, "chain"), other, []string{dp, sub}, nil},
		{"a target that goes down and back up", filepath.Join(dp, "dotdot"), other, []string{dp, sub}, []string{filepath.Join(sub, "deep")}},
		{"the root", "/", "/", nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, err := WalkPath(c.p)
			if err != nil {
				t.Fatal(err)
			}
			if w.Folder != c.folder {
				t.Errorf("Folder = %q, want %q", w.Folder, c.folder)
			}
			for _, l := range c.looked {
				if !slices.Contains(w.Looked, l) {
					t.Errorf("Looked = %q, want it to hold %q", w.Looked, l)
				}
			}
			for _, l := range c.notLooked {
				if slices.Contains(w.Looked, l) {
					t.Errorf("Looked = %q, must not hold %q", w.Looked, l)
				}
			}
			if len(w.Looked) != len(slices.Compact(slices.Clone(w.Looked))) {
				t.Errorf("Looked repeats a folder: %q", w.Looked)
			}
			if got := w.Forms(); !slices.Contains(got, w.Folder) {
				t.Errorf("Forms = %q, want Folder in it", got)
			}
		})
	}
}

// For a path that exists the walk ends where filepath.EvalSymlinks does (box.Wrap
// resolves the workspace with it), whatever links and `..` are on the way.
func TestWalkPathFolderIsEvalSymlinks(t *testing.T) {
	dp, sub, other := linkWalkTree(t)
	symlink(t, "sub/y", filepath.Join(dp, "rel"))
	symlink(t, "../other", filepath.Join(sub, "up"))
	symlink(t, dp, filepath.Join(other, "back"))
	for _, p := range []string{
		dp, sub, filepath.Join(dp, "rel"), filepath.Join(sub, "up"),
		filepath.Join(other, "back", "sub", "up"), filepath.Join(dp, "rel") + "/",
		filepath.Join(sub, "y", "..", "deep"),
	} {
		want, err := filepath.EvalSymlinks(p)
		if err != nil {
			t.Fatal(err)
		}
		w, err := WalkPath(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if w.Folder != want {
			t.Errorf("WalkPath(%q).Folder = %q, EvalSymlinks = %q", p, w.Folder, want)
		}
	}
}

// The temp root as the OS spells it, not resolved first: on a Mac it sits under
// /var, a link to /private/var, so the walk takes a system link on its way, as a
// Desk under such a path would.
func TestWalkPathFolderIsEvalSymlinksFromTheUnresolvedTempRoot(t *testing.T) {
	root := t.TempDir()
	d := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{root, d} {
		want, err := filepath.EvalSymlinks(p)
		if err != nil {
			t.Fatal(err)
		}
		w, err := WalkPath(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if w.Folder != want {
			t.Errorf("WalkPath(%q).Folder = %q, EvalSymlinks = %q", p, w.Folder, want)
		}
		if !slices.Contains(w.Looked, filepath.Dir(want)) {
			t.Errorf("WalkPath(%q).Looked = %q, want it to hold %s", p, w.Looked, filepath.Dir(want))
		}
	}
}

// A missing name ends the walk at the nearest folder that exists, resolved, with
// the rest joined on: a folder not made yet, a dangling link, a name below a
// file. The folders looked in up to there are kept.
func TestWalkPathMissingTail(t *testing.T) {
	dp, sub, other := linkWalkTree(t)
	file := filepath.Join(dp, "notes.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join(sub, "none"), filepath.Join(dp, "dangling"))
	symlink(t, file, filepath.Join(sub, "tofile"))
	symlink(t, "sub", filepath.Join(dp, "s"))
	for _, c := range []struct {
		name, p, folder, looked string
	}{
		{"not made yet", filepath.Join(sub, "new", "x"), filepath.Join(sub, "new", "x"), sub},
		{"not made yet through a link", filepath.Join(dp, "s", "new"), filepath.Join(sub, "new"), sub},
		{"a dangling link", filepath.Join(dp, "dangling"), filepath.Join(sub, "none"), sub},
		{"a link to a file", filepath.Join(sub, "tofile"), file, sub},
		{"below a link to a file", filepath.Join(sub, "tofile", "more"), filepath.Join(file, "more"), sub},
		{"below a file", filepath.Join(file, "x"), filepath.Join(file, "x"), dp},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, err := WalkPath(c.p)
			if err != nil {
				t.Fatal(err)
			}
			if w.Folder != c.folder {
				t.Errorf("Folder = %q, want %q", w.Folder, c.folder)
			}
			if !slices.Contains(w.Looked, c.looked) {
				t.Errorf("Looked = %q, want it to hold %q", w.Looked, c.looked)
			}
			if slices.Contains(w.Looked, other) {
				t.Errorf("Looked = %q holds a folder the walk never entered", w.Looked)
			}
		})
	}
}

// A loop, and a chain longer than filepath.EvalSymlinks follows (255 links), are
// errors: callers fail closed on them.
func TestWalkPathLoopAndHopCap(t *testing.T) {
	dp, _, _ := linkWalkTree(t)
	a, b := filepath.Join(dp, "a"), filepath.Join(dp, "b")
	symlink(t, b, a)
	symlink(t, a, b)
	for _, p := range []string{a, filepath.Join(a, "x")} {
		if _, err := WalkPath(p); !errors.Is(err, syscall.ELOOP) {
			t.Errorf("WalkPath(%q) err = %v, want ELOOP", p, err)
		}
	}
	// l0 -> l1 -> ... -> l<n> -> a real folder: n+1 links.
	chain := func(dir string, links int) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "end"), 0o755); err != nil {
			t.Fatal(err)
		}
		for i := links - 1; i >= 0; i-- {
			next := "end"
			if i < links-1 {
				next = "l" + strconv.Itoa(i+1)
			}
			symlink(t, next, filepath.Join(dir, "l"+strconv.Itoa(i)))
		}
		return filepath.Join(dir, "l0")
	}
	ok := chain(filepath.Join(dp, "ok"), maxLinkHops)
	if w, err := WalkPath(ok); err != nil || w.Folder != filepath.Join(dp, "ok", "end") {
		t.Errorf("%d links: %+v %v, want the end folder", maxLinkHops, w, err)
	}
	if _, err := filepath.EvalSymlinks(ok); err != nil {
		t.Fatalf("EvalSymlinks refuses %d links too: %v", maxLinkHops, err)
	}
	long := chain(filepath.Join(dp, "long"), maxLinkHops+1)
	if _, err := WalkPath(long); !errors.Is(err, syscall.ELOOP) {
		t.Errorf("%d links: err = %v, want ELOOP", maxLinkHops+1, err)
	}
	if _, err := filepath.EvalSymlinks(long); err == nil {
		t.Errorf("EvalSymlinks follows %d links: the cap is not EvalSymlinks'", maxLinkHops+1)
	}
}

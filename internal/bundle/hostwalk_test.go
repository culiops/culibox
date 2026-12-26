package bundle

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// walkHome is a home with a config folder, a skill x in it and a credential
// folder (~/.aws, on the deny list), and the guard a copy uses there.
func walkHome(t *testing.T) (home, skill string, g *HostGuard) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(base, "home")
	source := filepath.Join(home, ".claude")
	skill = filepath.Join(source, "skills", "x")
	for rel, body := range map[string]string{
		"SKILL.md": "---\nname: x\n---\n", "sub/a.md": "a\n", "sub/b.md": "b\n",
	} {
		p := filepath.Join(skill, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	aws := filepath.Join(home, ".aws")
	if err := os.MkdirAll(aws, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aws, "b.md"), []byte("aws\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	return home, skill, newHostGuard(source, home, []string{aws})
}

// M2 (c), B6 security review: a folder swapped for a link to a credential
// folder after the walk opened it cannot redirect the walk: the files below it
// are read through the folder the walk holds, so the copy gets the skill's own
// sub/b.md, never ~/.aws/b.md.
func TestHostWalkHoldsFoldersOpen(t *testing.T) {
	home, skill, g := walkHome(t)
	got := map[string]string{}
	_, err := g.Walk(skill, 1000, func(f HostFile) error {
		fh, err := f.Open()
		if err != nil {
			return err
		}
		b, err := io.ReadAll(fh)
		fh.Close()
		if err != nil {
			return err
		}
		got[f.Rel] = string(b)
		if f.Rel == "sub/a.md" {
			sub := filepath.Join(skill, "sub")
			if err := os.Rename(sub, sub+".old"); err != nil {
				return err
			}
			if err := os.Symlink(filepath.Join(home, ".aws"), sub); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if got["sub/b.md"] != "b\n" || len(got) != 3 {
		t.Fatalf("read %q, want the skill's own sub/b.md", got)
	}
}

// openChild opens a folder only if it is still the folder its Lstat saw: one
// swapped for a link (inside the parent, or out to a credential folder) or for
// a named pipe is refused, and the pipe never blocks the open.
func TestHostWalkOpenChildRefusesASwap(t *testing.T) {
	home, skill, g := walkHome(t)
	slash, err := os.OpenRoot("/")
	if err != nil {
		t.Fatal(err)
	}
	defer slash.Close()
	w := &hostWalk{g: g, slash: slash, seen: map[string]bool{}}
	sub := filepath.Join(skill, "sub")
	swap := func(t *testing.T, plant func() error) {
		t.Helper()
		r, err := w.resolve(heldDir{}, skill)
		if err != nil {
			t.Fatal(err)
		}
		defer r.close()
		fi, err := os.Lstat(sub)
		if err != nil || !fi.IsDir() {
			t.Fatalf("sub: %v %v", fi, err)
		}
		if err := os.Rename(sub, sub+".old"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			os.Remove(sub)
			os.Rename(sub+".old", sub)
		})
		if err := plant(); err != nil {
			t.Skipf("cannot make the swap: %v", err)
		}
		done := make(chan error, 1)
		go func() {
			d, err := w.openChild(r.dir(), "sub", fi)
			if err == nil {
				d.root.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("openChild opened a swapped folder")
			}
		case <-time.After(5 * time.Second):
			if f, err := os.OpenFile(sub, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				f.Close()
			}
			t.Fatal("openChild blocked")
		}
	}
	t.Run("link-inside", func(t *testing.T) {
		other := filepath.Join(skill, "other")
		if err := os.Mkdir(other, 0o755); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(other)
		swap(t, func() error { return os.Symlink("other", sub) })
	})
	t.Run("link-to-aws", func(t *testing.T) {
		swap(t, func() error { return os.Symlink(filepath.Join(home, ".aws"), sub) })
	})
	t.Run("fifo", func(t *testing.T) {
		swap(t, func() error { return syscall.Mkfifo(sub, 0o600) })
	})
	// A folder swapped for another real folder is the changed error.
	t.Run("other-folder", func(t *testing.T) {
		r, err := w.resolve(heldDir{}, skill)
		if err != nil {
			t.Fatal(err)
		}
		defer r.close()
		fi, _ := os.Lstat(sub)
		if err := os.Rename(sub, sub+".old"); err != nil {
			t.Fatal(err)
		}
		defer func() { os.Remove(sub); os.Rename(sub+".old", sub) }()
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := w.openChild(r.dir(), "sub", fi); !errors.Is(err, ErrWalkChanged) {
			t.Fatalf("err = %v, want ErrWalkChanged", err)
		}
	})
}

// resolve follows a path as the kernel does, one held step at a time: a link
// spliced in where it sits, ".." after a link taken from the link's target, a
// file used as a folder ENOTDIR, a loop ELOOP, a missing step not-exist.
func TestHostWalkResolve(t *testing.T) {
	home, skill, g := walkHome(t)
	slash, err := os.OpenRoot("/")
	if err != nil {
		t.Fatal(err)
	}
	defer slash.Close()
	w := &hostWalk{g: g, slash: slash, seen: map[string]bool{}}
	mk := func(rel, target string) {
		if err := os.Symlink(target, filepath.Join(home, rel)); err != nil {
			t.Fatal(err)
		}
	}
	mk("toskill", skill)                // absolute
	mk("tosub", ".claude/skills/x/sub") // relative
	mk("loop1", "loop2")
	mk("loop2", "loop1")
	for in, want := range map[string]string{
		filepath.Join(home, "toskill", "sub", "a.md"): filepath.Join(skill, "sub", "a.md"),
		home + "/tosub/../SKILL.md":                   filepath.Join(skill, "SKILL.md"),
		filepath.Join(home, "tosub"):                  filepath.Join(skill, "sub"),
	} {
		r, err := w.resolve(heldDir{}, in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if r.path != want {
			t.Errorf("%s resolves to %s, want %s", in, r.path, want)
		}
		r.close()
	}
	// One descriptor per held step: a path deeper than maxResolveSteps is
	// refused as a loop.
	deep := home
	for i := 0; i < maxResolveSteps+10; i++ {
		deep = filepath.Join(deep, "d")
	}
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]error{
		filepath.Join(skill, "SKILL.md", "x"):  syscall.ENOTDIR,
		filepath.Join(skill, "SKILL.md") + "/": syscall.ENOTDIR,
		deep:                                   syscall.ELOOP,
		filepath.Join(home, "loop1"):           syscall.ELOOP,
		filepath.Join(home, "nothing", "x"):    os.ErrNotExist,
	} {
		if _, err := w.resolve(heldDir{}, in); !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", in, err, want)
		}
	}
}

// Fix round 2: a link out of the walked folder is told by identity, and its
// "~/" origin is built from the folder that IS the home by identity, so a
// second spelling of the home (a macOS firmlink, a bind mount: simulated by a
// guard that knows the home under another spelling only) still names it.
// Without a home in the chain the origin is the real path, never "".
func TestHostWalkNamesLinksOutByIdentity(t *testing.T) {
	home, skill, g := walkHome(t)
	if err := os.MkdirAll(filepath.Join(home, "code"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "code", "a.md"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "code", "a.md"), filepath.Join(skill, "ref.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub/a.md", filepath.Join(skill, "inner.md")); err != nil {
		t.Fatal(err)
	}
	g.homes = []string{"/System/Volumes/Data" + home} // the guard's only spelling of home
	out, err := g.Walk(skill, 1000, func(HostFile) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0] != (HostLinkOut{Rel: "ref.md", Origin: "~/code/a.md"}) {
		t.Fatalf("links out = %+v", out)
	}
	if got := g.homeRel(filepath.Join(home, "code", "a.md")); got != "" {
		t.Fatalf("the simulated spelling still matches homeRel: %q", got)
	}
	noHome := &HostGuard{source: g.source}
	if got := noHome.heldHomeRel("/x/y", []os.FileInfo{nil, nil, nil}); got != "/x/y" {
		t.Fatalf("no home: %q", got)
	}
}

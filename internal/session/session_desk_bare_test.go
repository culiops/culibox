package session

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/launcher"
)

// bareLayout writes the files of a bare git directory into dir: a HEAD, an
// objects folder and a refs folder, plain files only (no config, no hooks).
func bareLayout(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "refs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// wantBareRefusal: err is the Desk git refusal for the files of a git
// repository in folder.
func wantBareRefusal(t *testing.T, err error, folder string) {
	t.Helper()
	if !errors.Is(err, desk.ErrGitInDesk) || errors.Is(err, desk.ErrDeskBusy) {
		t.Fatalf("err = %v, want desk.ErrGitInDesk only", err)
	}
	if !strings.Contains(err.Error(), folder+" holds the files of a git repository") {
		t.Fatalf("err = %q, want it to name %s and say it holds the files of a git repository", err, folder)
	}
}

// The files of a git directory in Desk's folder (a bare layout) refuse a spawn
// in it on either tier, before any box or process, as a .git does: first with
// Prepare's word for it, then with a real Desk that has the layout on disk.
func TestSpawnDeskWithBareLayoutIsRefused(t *testing.T) {
	for _, tier := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(tier+"/prepared", func(t *testing.T) {
			dp := filepath.Join(realDir(t), "culibox")
			if err := os.Mkdir(dp, 0o755); err != nil {
				t.Fatal(err)
			}
			fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Git: "HEAD"}}
			m, boxes := deskSpawnManager(t, tier, fd)
			_, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: dp})
			wantBareRefusal(t, err, dp)
			if w, _, _ := boxes.counts(); w != 0 {
				t.Fatalf("Wrap ran %d times for a refused spawn", w)
			}
			if n := len(m.List()); n != 0 {
				t.Fatalf("%d sessions after a refused spawn", n)
			}
		})
		t.Run(tier+"/real", func(t *testing.T) {
			home := realDir(t)
			if err := os.Mkdir(filepath.Join(home, "data"), 0o755); err != nil {
				t.Fatal(err)
			}
			d := desk.New(desk.Options{Home: home, DataDir: filepath.Join(home, "data"), DefaultInstance: true})
			d.SetProfileName("desk")
			d.SetGuides(fstest.MapFS{"README.md": {Data: []byte("# readme\n")}}, "v9.9.9", "abc123")
			if st, err := d.Create(""); err != nil || st.Kind != desk.Ours {
				t.Fatalf("Create = %+v, %v", st, err)
			}
			m, boxes := deskSpawnManager(t, tier, d)
			// A clean Desk starts; the layout then refuses the next start.
			s := spawnOK(t, m, launcher.SpawnSpec{Agent: "desk", Cwd: d.Path()})
			if err := m.Kill(s.ID); err != nil {
				t.Fatal(err)
			}
			wraps, _, _ := boxes.counts()
			bareLayout(t, d.Path())
			_, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: d.Path()})
			wantBareRefusal(t, err, d.Path())
			if w, _, _ := boxes.counts(); w != wraps {
				t.Fatalf("Wrap ran for a refused spawn (%d -> %d)", wraps, w)
			}
		})
	}
}

// Git walks up from the session's folder and tries each folder as a bare
// directory too, so a Host spawn inside Desk is refused for the layout at
// Desk's top and in any folder from its own up to Desk (naming that folder),
// and not for one in a folder it does not walk through.
func TestDeskBareLayoutFoldersUpToDeskAreChecked(t *testing.T) {
	h := newHoldSetup(t)
	a := filepath.Join(h.dp, "a")
	ab := filepath.Join(a, "b")
	other := filepath.Join(h.dp, "other")
	for _, d := range []string{ab, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The layout at Desk's top: every folder inside is refused.
	bareLayout(t, h.dp)
	for _, cwd := range []string{a, ab, other} {
		_, err := h.host(t, cwd)
		wantBareRefusal(t, err, h.dp)
		h.noPending(t)
	}
	if err := os.RemoveAll(filepath.Join(h.dp, "HEAD")); err != nil {
		t.Fatal(err)
	}
	// The layout in Desk/a: a and a/b are refused naming a; other is not.
	bareLayout(t, a)
	for _, cwd := range []string{a, ab} {
		_, err := h.host(t, cwd)
		wantBareRefusal(t, err, a)
		h.noPending(t)
	}
	hs, err := h.host(t, other)
	h.live(t, hs, err)
	// A layout below the session's folder is not on git's walk.
	if err := os.RemoveAll(filepath.Join(a, "HEAD")); err != nil {
		t.Fatal(err)
	}
	bareLayout(t, ab)
	hs, err = h.host(t, a)
	h.live(t, hs, err)
}

// A process the idle box left behind can plant the files of a git directory
// while CuliBox stops the box, after the spawn's first look: the folder is read
// again once the box is gone, and the reservation is released.
func TestDeskBareLayoutPlantedDuringClaimIsRefused(t *testing.T) {
	h := newHoldSetup(t)
	sub := filepath.Join(h.dp, "notes")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	h.boxes.claimFn = func(string, string) (box.GrantBlock, error) {
		bareLayout(t, h.dp)
		return box.GrantBlock{}, nil
	}
	clear := func() {
		for _, n := range []string{"HEAD", "objects", "refs"} {
			if err := os.RemoveAll(filepath.Join(h.dp, n)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, cwd := range []string{h.dp, sub} {
		_, err := h.host(t, cwd)
		wantBareRefusal(t, err, h.dp)
		h.noPending(t)
		clear()
	}
	if n := len(h.m.List()); n != 0 {
		t.Fatalf("%d sessions after refused spawns", n)
	}
	// A folder inside Desk gets the same re-read.
	h.boxes.claimFn = func(string, string) (box.GrantBlock, error) {
		bareLayout(t, sub)
		return box.GrantBlock{}, nil
	}
	_, err := h.host(t, sub)
	wantBareRefusal(t, err, sub)
	h.noPending(t)
}

// A folder reached through a symlink outside Desk that leads into Desk is
// checked as git walks it: elsewhere/link -> Desk/a/b with the layout in Desk/a
// is refused and names Desk/a, the folder git would use.
func TestDeskBareLayoutThroughSymlinkOutsideDeskIsRefused(t *testing.T) {
	h := newHoldSetup(t)
	ab := filepath.Join(h.dp, "a", "b")
	if err := os.MkdirAll(ab, 0o755); err != nil {
		t.Fatal(err)
	}
	bareLayout(t, filepath.Join(h.dp, "a"))
	link := filepath.Join(h.other, "link")
	if err := os.Symlink(ab, link); err != nil {
		t.Fatal(err)
	}
	_, err := h.host(t, link)
	wantBareRefusal(t, err, filepath.Join(h.dp, "a"))
	h.noPending(t)
}

// ceilingLauncher is tieredLauncher with an env of its own.
type ceilingLauncher struct {
	tieredLauncher
	env []string
}

func (l ceilingLauncher) Build(launcher.SpawnSpec) ([]string, []string, error) {
	return l.argv, slices.Clone(l.env), nil
}

// ceilingSetup is a Desk that is CuliBox's, a folder inside it, a folder
// outside it, and a manager over a fake backend that keeps the env each process
// starts with.
type ceilingSetup struct {
	m      *Manager
	fb     *fakeBackend
	boxes  *fakeBoxes
	dp     string
	inside string
	other  string
}

func newCeilingSetup(t *testing.T, env []string) *ceilingSetup {
	t.Helper()
	return newCeilingSetupAt(t, env, filepath.Join("work", "desk"))
}

// newCeilingSetupAt is newCeilingSetup with Desk at deskRel below a fresh home.
func newCeilingSetupAt(t *testing.T, env []string, deskRel string) *ceilingSetup {
	t.Helper()
	home := realDir(t)
	dp := filepath.Join(home, deskRel)
	inside := filepath.Join(dp, "notes")
	other := filepath.Join(home, "elsewhere")
	for _, d := range []string{inside, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l := ceilingLauncher{tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeBox}, env}
	fb := newFakeBackend()
	m := NewManager(l, fb, 1<<16, time.Minute)
	boxes := &fakeBoxes{}
	m.SetBoxes(boxes)
	m.SetDesk(&fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}})
	return &ceilingSetup{m: m, fb: fb, boxes: boxes, dp: dp, inside: inside, other: other}
}

// started is the env the session's process was created with.
func (c *ceilingSetup) started(t *testing.T, tier, cwd string) []string {
	t.Helper()
	s, err := c.m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: cwd, Runtime: tier})
	if err != nil {
		t.Fatalf("Spawn(%s in %s): %v", tier, cwd, err)
	}
	t.Cleanup(func() { _ = c.m.Kill(s.ID) })
	c.fb.mu.Lock()
	defer c.fb.mu.Unlock()
	env, ok := c.fb.envs[s.ID]
	if !ok {
		t.Fatalf("no env recorded for %s", s.ID)
	}
	return env
}

func ceilingEntries(env []string) []string {
	var out []string
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_CEILING_DIRECTORIES=") {
			out = append(out, kv)
		}
	}
	return out
}

// A Host session in Desk's folder or in a folder inside it starts with git's
// ceiling at Desk's parent, and keeps the rest of its env. A boxed Desk session
// and a Host session outside Desk get none. Each start has a Manager of its own:
// a live Host session in Desk would refuse the boxed starts.
func TestHostDeskSessionGetsAGitCeiling(t *testing.T) {
	launcherEnv := []string{"TERM=xterm", "KEEP=1"}
	dir := func(c *ceilingSetup, which string) string {
		return map[string]string{"desk": c.dp, "inside": c.inside, "other": c.other}[which]
	}
	for _, tc := range []struct {
		tier, where string
		ceiling     bool
	}{
		{config.RuntimeHost, "desk", true},
		{config.RuntimeHost, "inside", true},
		{config.RuntimeBox, "desk", false},
		{config.RuntimeBox, "inside", false},
		{config.RuntimeHost, "other", false},
		{config.RuntimeBox, "other", false},
	} {
		t.Run(tc.tier+"/"+tc.where, func(t *testing.T) {
			c := newCeilingSetup(t, launcherEnv)
			env := c.started(t, tc.tier, dir(c, tc.where))
			got := ceilingEntries(env)
			if tc.ceiling {
				want := "GIT_CEILING_DIRECTORIES=" + filepath.Dir(c.dp)
				if !slices.Equal(got, []string{want}) {
					t.Fatalf("ceiling entries = %q, want %q", got, want)
				}
				if !slices.Contains(env, "TERM=xterm") || !slices.Contains(env, "KEEP=1") {
					t.Fatalf("env = %q lost the launcher's entries", env)
				}
				return
			}
			if got != nil {
				t.Fatalf("env has %q, want no ceiling", got)
			}
			if got := ceilingEntries(c.boxes.lastEnv); got != nil {
				t.Fatalf("the box's env has %q, want no ceiling", got)
			}
		})
	}
}

// A ceiling the launcher's env already carries stays, after ours; exactly one
// entry reaches the process. A launcher with no env at all still gets the
// ceiling and nothing else (a nil env is the empty env, never "inherit").
func TestHostDeskGitCeilingKeepsAnExistingValue(t *testing.T) {
	c := newCeilingSetup(t, []string{"GIT_CEILING_DIRECTORIES=/mnt/x", "TERM=xterm"})
	env := c.started(t, config.RuntimeHost, c.dp)
	want := "GIT_CEILING_DIRECTORIES=" + filepath.Dir(c.dp) + ":/mnt/x"
	if got := ceilingEntries(env); !slices.Equal(got, []string{want}) {
		t.Fatalf("ceiling entries = %q, want %q", got, want)
	}
	c = newCeilingSetup(t, nil)
	env = c.started(t, config.RuntimeHost, c.inside)
	if want := []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(c.dp)}; !slices.Equal(env, want) {
		t.Fatalf("env from a nil launcher env = %q, want only %q", env, want)
	}
}

// Git splits GIT_CEILING_DIRECTORIES on ':' with no escape, so a ceiling whose
// path holds one stops nothing. A Host start that would get the ceiling is
// refused instead (fail closed), in Desk's folder and inside it, before any hold,
// box or process; a boxed start there has no ceiling and is not refused.
func TestHostDeskStartRefusedWhenCeilingHoldsAColon(t *testing.T) {
	for _, where := range []string{"desk", "inside"} {
		t.Run("host/"+where, func(t *testing.T) {
			c := newCeilingSetupAt(t, []string{"TERM=xterm"}, filepath.Join("a:b", "Desk"))
			cwd := map[string]string{"desk": c.dp, "inside": c.inside}[where]
			_, err := c.m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: cwd, Runtime: config.RuntimeHost})
			if !errors.Is(err, desk.ErrGitInDesk) || errors.Is(err, desk.ErrDeskBusy) {
				t.Fatalf("err = %v, want desk.ErrGitInDesk only", err)
			}
			if want := "Desk is in " + filepath.Dir(c.dp) + ", whose path holds a ':'"; !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %q, want it to say %q", err, want)
			}
			c.m.mu.Lock()
			pending := len(c.m.deskPending)
			c.m.mu.Unlock()
			if pending != 0 {
				t.Fatalf("%d Desk reservations leaked", pending)
			}
			if n := len(c.m.List()); n != 0 {
				t.Fatalf("%d sessions after a refused spawn", n)
			}
			c.fb.mu.Lock()
			started := len(c.fb.envs)
			c.fb.mu.Unlock()
			if started != 0 {
				t.Fatalf("%d processes started for a refused spawn", started)
			}
			// Nothing is held: a boxed start in the same folder goes through.
			if env := c.started(t, config.RuntimeBox, cwd); len(ceilingEntries(env)) != 0 {
				t.Fatalf("a boxed start got a ceiling: %q", ceilingEntries(env))
			}
		})
	}
	t.Run("box is not refused", func(t *testing.T) {
		c := newCeilingSetupAt(t, nil, filepath.Join("a:b", "Desk"))
		for _, cwd := range []string{c.dp, c.inside} {
			c.started(t, config.RuntimeBox, cwd)
		}
	})
	t.Run("a ':' in Desk's own name is not the parent", func(t *testing.T) {
		c := newCeilingSetupAt(t, nil, filepath.Join("work", "de:sk"))
		c.started(t, config.RuntimeHost, c.dp)
	})
}

func TestGitCeilingOf(t *testing.T) {
	root := realDir(t)
	t.Run("parent", func(t *testing.T) {
		d := filepath.Join(root, "home", "culibox")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		got, err := gitCeilingOf(d)
		if err != nil || got != filepath.Join(root, "home") {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("colon in the parent", func(t *testing.T) {
		d := filepath.Join(root, "a:b", "Desk")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		got, err := gitCeilingOf(d)
		if !errors.Is(err, desk.ErrGitInDesk) || got != "" {
			t.Fatalf("got %q, %v; want no value and desk.ErrGitInDesk", got, err)
		}
	})
	t.Run("colon in Desk's name only", func(t *testing.T) {
		d := filepath.Join(root, "work", "a:b")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if got, err := gitCeilingOf(d); err != nil || got != filepath.Join(root, "work") {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("colon above the parent is part of the path", func(t *testing.T) {
		d := filepath.Join(root, "x:y", "w", "Desk")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := gitCeilingOf(d); !errors.Is(err, desk.ErrGitInDesk) {
			t.Fatalf("err = %v, want desk.ErrGitInDesk", err)
		}
	})
	t.Run("a link whose resolved parent has a colon", func(t *testing.T) {
		real := filepath.Join(root, "l:m", "Desk")
		if err := os.MkdirAll(real, 0o755); err != nil {
			t.Fatal(err)
		}
		via := filepath.Join(root, "plain-link")
		if err := os.Symlink(real, via); err != nil {
			t.Fatal(err)
		}
		if _, err := gitCeilingOf(via); !errors.Is(err, desk.ErrGitInDesk) {
			t.Fatalf("err = %v, want desk.ErrGitInDesk (the ceiling is the resolved parent)", err)
		}
	})
	t.Run("desk at the root", func(t *testing.T) {
		if got, err := gitCeilingOf("/"); err != nil || got != "" {
			t.Fatalf("got %q, %v; want no ceiling", got, err)
		}
	})
}

func TestWithGitCeiling(t *testing.T) {
	root := realDir(t)
	desk1 := filepath.Join(root, "home", "culibox")
	if err := os.MkdirAll(desk1, 0o755); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "home")
	const name = "GIT_CEILING_DIRECTORIES"
	// of is the ceiling Spawn computes once and applies at the end.
	of := func(deskPath string) string {
		t.Helper()
		c, err := gitCeilingOf(deskPath)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	t.Run("none", func(t *testing.T) {
		in := []string{"A=1"}
		got := withGitCeiling(in, of(desk1))
		if !slices.Equal(got, []string{"A=1", name + "=" + parent}) {
			t.Fatalf("got %q", got)
		}
		if !slices.Equal(in, []string{"A=1"}) {
			t.Fatalf("the input changed: %q", in)
		}
	})
	t.Run("existing value follows ours", func(t *testing.T) {
		got := withGitCeiling([]string{name + "=/a:/b", "A=1"}, of(desk1))
		if !slices.Equal(got, []string{"A=1", name + "=" + parent + ":/a:/b"}) {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("empty value", func(t *testing.T) {
		// An empty value would be kept as a leading empty entry, after which git
		// stops resolving: it is dropped, not appended.
		got := withGitCeiling([]string{name + "=", "A=1"}, of(desk1))
		if !slices.Equal(got, []string{"A=1", name + "=" + parent}) {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("one entry only", func(t *testing.T) {
		got := withGitCeiling([]string{name + "=/a", "A=1", name + "=/b"}, of(desk1))
		if n := len(ceilingEntries(got)); n != 1 {
			t.Fatalf("got %q, want exactly one entry", got)
		}
		if v := envValue(got, name); v != parent+":/b" {
			t.Fatalf("value = %q, want ours then the last value exec would have used", v)
		}
	})
	t.Run("symlinked desk resolves", func(t *testing.T) {
		// Desk reached through a link elsewhere: the ceiling is the parent of
		// where Desk really is, not of the link.
		link := filepath.Join(root, "elsewhere")
		if err := os.MkdirAll(link, 0o755); err != nil {
			t.Fatal(err)
		}
		via := filepath.Join(link, "desk-link")
		if err := os.Symlink(desk1, via); err != nil {
			t.Fatal(err)
		}
		got := withGitCeiling(nil, of(via))
		if !slices.Equal(got, []string{name + "=" + parent}) {
			t.Fatalf("got %q, want the parent of %s", got, of(desk1))
		}
	})
	t.Run("desk that is not there", func(t *testing.T) {
		got := withGitCeiling(nil, of(filepath.Join(root, "gone", "x", "..")))
		if !slices.Equal(got, []string{name + "=" + root}) {
			t.Fatalf("got %q, want the parent of the cleaned path", got)
		}
	})
	t.Run("desk at a root-level path", func(t *testing.T) {
		got := withGitCeiling([]string{"A=1"}, of("/culibox-406-no-such-desk"))
		if !slices.Equal(got, []string{"A=1", name + "=/"}) {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("desk at the root", func(t *testing.T) {
		in := []string{"A=1", name + "=/a"}
		got := withGitCeiling(in, of("/"))
		if !slices.Equal(got, in) {
			t.Fatalf("got %q, want the env unchanged", got)
		}
	})
}

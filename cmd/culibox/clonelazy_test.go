package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
)

// fakeProbe is a lazyGate probe with a fixed answer that counts its runs.
type fakeProbe struct {
	honoured bool
	err      error
	runs     int
}

func (p *fakeProbe) probe(context.Context) (bool, error) {
	p.runs++
	return p.honoured, p.err
}

// The gate probes once and keeps the verdict: a git that honours
// GIT_NO_LAZY_FETCH for honouredTTL, one that does not (or a probe that failed)
// for notHonouredTTL only, so an updated git is picked up without a restart. A
// failed probe is "not honoured" (fail closed), with its error.
func TestLazyGateCachesItsVerdict(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	clock := func() time.Time { return now }
	for _, c := range []struct {
		name string
		p    fakeProbe
		ttl  time.Duration
	}{
		{"honoured", fakeProbe{honoured: true}, honouredTTL},
		{"not honoured", fakeProbe{}, notHonouredTTL},
		{"probe error", fakeProbe{honoured: true, err: errors.New("boom")}, notHonouredTTL},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := c.p
			g := &lazyGate{probe: p.probe, now: clock}
			wantOK := c.p.honoured && c.p.err == nil
			for i := 0; i < 50; i++ {
				ok, err := g.honoured()
				if ok != wantOK || (err != nil) != (c.p.err != nil) {
					t.Fatalf("call %d: honoured = %v, %v; want %v (err %v)", i, ok, err, wantOK, c.p.err)
				}
			}
			if p.runs != 1 {
				t.Fatalf("50 calls ran the probe %d times, want 1", p.runs)
			}
			now = now.Add(c.ttl - time.Second)
			g.honoured()
			if p.runs != 1 {
				t.Fatalf("a call inside the TTL ran the probe again (%d runs)", p.runs)
			}
			now = now.Add(2 * time.Second)
			g.honoured()
			if p.runs != 2 {
				t.Fatalf("a call after the TTL did not probe again (%d runs)", p.runs)
			}
		})
	}
	if notHonouredTTL > 5*time.Minute || honouredTTL < time.Hour {
		t.Errorf("TTLs honoured %v, not honoured %v: a git update must be seen within minutes, and a good verdict must not cost a probe per spawn", honouredTTL, notHonouredTTL)
	}
}

// promisorSource builds a repo at of whose config (directly, or through an
// [include]) declares a promisor remote with an upload-pack command that writes
// marker, and a ref naming a commit the repo lacks: on a git that lazy-fetches,
// the copy's git clone runs that command.
func promisorSource(t *testing.T, g clone.ExecGit, of, marker string, viaInclude bool) {
	t.Helper()
	ctx := context.Background()
	if err := os.MkdirAll(of, 0o755); err != nil {
		t.Fatal(err)
	}
	env := append(clone.CleanEnv(), "GIT_AUTHOR_NAME=F", "GIT_AUTHOR_EMAIL=f@x", "GIT_COMMITTER_NAME=F", "GIT_COMMITTER_EMAIL=f@x")
	run := func(args ...string) {
		if _, err := g.Run(ctx, of, env, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(of, "f.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("init", "-q", "-b", "master")
	run("add", "f.txt")
	run("commit", "-q", "-m", "f")
	if err := os.WriteFile(filepath.Join(of, ".git", "refs", "heads", "main"), []byte(strings.Repeat("2", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	remote := fmt.Sprintf("[remote \"origin\"]\n\turl = %s\n\tpromisor = true\n\tuploadpack = touch '%s'; false\n", filepath.Join(of, "nowhere"), marker)
	base := "[core]\n\trepositoryformatversion = 0\n\tbare = false\n"
	cfg := base + remote
	if viaInclude {
		inc := of + ".included.cfg"
		if err := os.WriteFile(inc, []byte(remote), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg = base + "[include]\n\tpath = " + inc + "\n"
	}
	if err := os.WriteFile(filepath.Join(of, ".git", "config"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Founder decision (#372, option B): on a host git that ignores
// GIT_NO_LAZY_FETCH, a clone_of whose config declares a promisor remote or
// includes another file is refused whatever its in-place record says: a repo
// CuliBox never recorded (the user's own, or a box-written one moved out of a
// recorded folder) and one released with git_guarded true. On a git that
// honours it, the same sources pass as before. The gate is the real probe on an
// old-git emulation (lazyGit), and the first copy runs no command.
func TestCheckOfRefusesLazySourcesOnAnOldGit(t *testing.T) {
	g, err := clone.NewExecGit()
	if err != nil {
		t.Skip("git not on PATH")
	}
	ctx := context.Background()
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "MARKER")
	if strings.ContainsAny(marker+home, "'") {
		t.Skip("the temp dir has a quote in it")
	}
	direct := filepath.Join(home, "direct")
	included := filepath.Join(home, "included")
	released := filepath.Join(home, "released")
	plain := filepath.Join(home, "plain")
	promisorSource(t, g, direct, marker, false)
	promisorSource(t, g, included, marker, true)
	promisorSource(t, g, released, marker, false)
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Run(ctx, plain, clone.CleanEnv(), "init", "-q"); err != nil {
		t.Fatal(err)
	}
	old := lazyGit{g}
	if ok, err := clone.LazyFetchHonoured(ctx, old); err != nil || ok {
		t.Skipf("the old-git emulation is not seen as old by the probe (%v, %v)", ok, err)
	}
	// Without the refusal, the copy's git clone of such a source runs the
	// command on this emulation: what the subtests below must prevent.
	_, _ = clone.EnsureClone(ctx, old, config.Clone{Of: direct, Dir: filepath.Join(t.TempDir(), "copy")}, home)
	if _, err := os.Stat(marker); err != nil {
		t.Skip("this git does not lazy-fetch through a local clone of the fixture")
	}
	os.Remove(marker)

	reg, _ := inPlaceRegistry(t)
	if err := reg.RecordInPlace(released, true); err != nil { // the user's git_guarded release
		t.Fatal(err)
	}
	hooks := func(gate *lazyGate) *cloneHooks {
		h := testHooks(t, noClones)
		h.boxed = reg
		h.env = clone.Env{Git: old, Home: home}
		h.prepare = clone.Prepare
		h.lazy = gate
		return h
	}
	noMarker := func(t *testing.T) {
		t.Helper()
		if _, err := os.Stat(marker); err == nil {
			os.Remove(marker)
			t.Fatal("the copy's git clone ran the source config's command on the host")
		}
	}
	refused := func(t *testing.T, err error, of string) {
		t.Helper()
		msg := fmt.Sprint(err)
		if !errors.Is(err, box.ErrUnboxableWorkspace) || !strings.Contains(msg, "clone_of "+of) ||
			!strings.Contains(msg, "this computer's git is too old") || !strings.Contains(msg, "Update git") {
			t.Fatalf("err = %v, want the old-git refusal naming %s", err, of)
		}
	}

	oldGate := &lazyGate{probe: func(ctx context.Context) (bool, error) { return clone.LazyFetchHonoured(ctx, old) }}
	h := hooks(oldGate)
	for _, of := range []string{direct, included, released} {
		t.Run("old git: "+filepath.Base(of), func(t *testing.T) {
			refused(t, h.checkOf(of), of)
			dir := filepath.Join(t.TempDir(), "copy")
			_, _, err := h.Prepare(ctx, config.Clone{Of: of, Dir: dir}, session.CloneMemory{})
			noMarker(t)
			refused(t, err, of)
			if _, err := os.Lstat(dir); err == nil {
				t.Error("the copy dir was made")
			}
		})
	}
	t.Run("old git: a source with no promisor or include passes", func(t *testing.T) {
		if err := h.checkOf(plain); err != nil {
			t.Fatalf("checkOf(plain) = %v", err)
		}
	})

	t.Run("probe error: refused", func(t *testing.T) {
		p := &fakeProbe{honoured: true, err: errors.New("no git")}
		h := hooks(&lazyGate{probe: p.probe})
		err := h.checkOf(direct)
		refused(t, err, direct)
		if !strings.Contains(fmt.Sprint(err), "no git") {
			t.Errorf("err = %v, want the probe's error named", err)
		}
	})

	t.Run("honoured git: the same sources pass, and the probe runs only for them", func(t *testing.T) {
		p := &fakeProbe{honoured: true}
		h := hooks(&lazyGate{probe: p.probe})
		for _, of := range []string{direct, included, released} {
			if err := h.checkOf(of); err != nil {
				t.Errorf("checkOf(%s) on a git that honours GIT_NO_LAZY_FETCH = %v, want nil", filepath.Base(of), err)
			}
		}
		if p.runs != 1 {
			t.Errorf("3 checks ran the probe %d times, want 1 (cached)", p.runs)
		}
		q := &fakeProbe{}
		if err := hooks(&lazyGate{probe: q.probe}).checkOf(plain); err != nil || q.runs != 0 {
			t.Errorf("checkOf(plain) = %v with %d probe runs; want nil and no probe", err, q.runs)
		}
	})
}

// Every path to the first copy and the bundle import goes through checkOf, so
// the old-git refusal reaches a return too (the bundle import), before any git.
func TestDoReturnRefusesALazySourceOnAnOldGit(t *testing.T) {
	g, err := clone.NewExecGit()
	if err != nil {
		t.Skip("git not on PATH")
	}
	home := t.TempDir()
	of := filepath.Join(home, "repo")
	promisorSource(t, g, of, filepath.Join(t.TempDir(), "MARKER"), true)
	ran := false
	h := testHooks(t, noClones)
	h.lazy = &lazyGate{probe: (&fakeProbe{}).probe}
	h.ret = func(context.Context, clone.Git, clone.Docker, clone.ReturnRequest) clone.ReturnResult {
		ran = true
		return clone.ReturnResult{}
	}
	dir := filepath.Join(t.TempDir(), "copy")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := h.doReturn(context.Background(), config.Clone{Of: of, Dir: dir, Profile: "p"}, "now", clone.ReturnForced, nil, nil)
	if ran || !strings.Contains(s.Error, "too old") {
		t.Fatalf("return ran=%v error=%q; want refused before it runs", ran, s.Error)
	}
}

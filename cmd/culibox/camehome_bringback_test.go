package main

import (
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/web"
)

// hostContainer runs what a return asks of its container as git on this host:
// the one faked step of the tests below. clone's own fakeDocker does the same
// and also checks the argv.
type hostContainer struct{ home string }

func (h hostContainer) RunStream(ctx context.Context, args []string, stdout io.Writer) error {
	i := slices.Index(args, "--entrypoint")
	env := append(clone.CleanEnv(), "HOME="+h.home)
	for j, a := range args[:i] {
		if a != "-e" {
			continue
		}
		if v := args[j+1]; strings.HasPrefix(v, "GIT_ALTERNATE_OBJECT_DIRECTORIES=") ||
			strings.HasPrefix(v, "GIT_CONFIG_") && !strings.HasPrefix(v, "GIT_CONFIG_NOSYSTEM=") {
			env = append(env, v)
		}
	}
	cmd := exec.CommandContext(ctx, args[i+1], args[i+3:]...) // skip --entrypoint git|sh <image>
	cmd.Env, cmd.Stdout = env, stdout
	return cmd.Run()
}

func (hostContainer) Remove(context.Context, string) error { return nil }

// realBringBack is bringFix with a real copy that has the deleted commit as
// branch, and the real ReturnWork and clone.Return behind the press.
func realBringBack(t *testing.T, branch string) (*deleteFix, string) {
	t.Helper()
	d := discardFix(t)
	w := d.w(t)
	home := t.TempDir()
	g := clone.ExecGit{Bin: d.bin}
	d.cl.Dir = filepath.Join(t.TempDir(), "copy")
	if _, err := clone.EnsureClone(context.Background(), g, d.cl, home); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(d.bin, "-C", d.cl.Dir, "update-ref", "refs/heads/"+branch, w.Tip).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := clone.ResetBaseRecord(d.c.hooks.dataDir, d.cl.Dir, d.git(t, "rev-parse", "main")); err != nil {
		t.Fatal(err)
	}
	if err := d.discard(t, w); err != nil {
		t.Fatal(err)
	}
	h := d.c.hooks
	h.env = clone.Env{Git: g, Home: home}
	h.ret, h.docker, h.image, h.instance = clone.Return, hostContainer{home}, "img:1", "T"
	h.listBoxes = func(context.Context) ([]box.BoxInfo, error) { return nil, nil }
	d.c.ret = h.ReturnWork
	return d, w.Tip
}

// pressAndWait presses Bring it back for box/w at tip and waits for the run.
func pressAndWait(t *testing.T, d *deleteFix, tip string) {
	t.Helper()
	if err := d.c.BringBack("cl", "web", web.CameHomeDelete{Branch: "w", Tip: tip}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run to end", func() bool {
		d.c.mu.Lock()
		defer d.c.mu.Unlock()
		return len(d.c.returning) == 0
	})
}

// The entry works by commit, so the press does too: a branch renamed in the
// box at the deleted commit comes home, and nothing says the work is lost.
func TestCameHomeBringBackThroughTheRealReturn(t *testing.T) {
	for name, branch := range map[string]string{"plain": "w", "renamed in the box": "renamed"} {
		t.Run(name, func(t *testing.T) {
			d, tip := realBringBack(t, branch)
			pressAndWait(t, d, tip)
			if got := d.git(t, "for-each-ref", "--format=%(objectname)", "refs/heads/box/"+branch); got != tip {
				d.c.mu.Lock()
				defer d.c.mu.Unlock()
				t.Fatalf("box/%s = %q, want %s (last %+v)", branch, got, tip, d.c.last["cl"])
			}
			v, err := d.c.Branches(context.Background(), "cl")
			if err != nil {
				t.Fatal(err)
			}
			if l := d.listed(t); len(l) != 0 || len(v.Deleted) != 0 || v.Last != nil {
				t.Fatalf("list %v, deleted %v, last %+v", l, v.Deleted, v.Last)
			}
		})
	}
}

// A renamed branch that was refused says why, under the name it has now.
func TestCameHomeBringBackOfARenamedBranchSaysWhyItWasRefused(t *testing.T) {
	d, tip := realBringBack(t, "renamed")
	d.git(t, "branch", "box/renamed", d.git(t, "commit-tree", "-p", "main", "-m", "other", "main^{tree}"))
	pressAndWait(t, d, tip)
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	if l := d.c.last["cl"]; l == nil || !strings.HasPrefix(l.Error, "box/renamed did not come home: ") {
		t.Fatalf("last %+v", l)
	}
}

// The base branch is never taken by commit, so when only it holds the commit
// nothing comes, and the note claims no more than that.
func TestCameHomeBringBackWithOnlyTheBaseAtTheCommit(t *testing.T) {
	d, tip := realBringBack(t, "main")
	pressAndWait(t, d, tip)
	v, err := d.c.Branches(context.Background(), "cl")
	if err != nil {
		t.Fatal(err)
	}
	if got := d.git(t, "for-each-ref", "refs/heads/box/main"); got != "" || len(d.listed(t)) != 1 {
		t.Fatalf("box/main %q, list %v", got, d.listed(t))
	}
	if v.Last == nil || v.Last.Error != "box/w did not come home from cl's copy." {
		t.Fatalf("last %+v", v.Last)
	}
}

// A bring-back marks every copy of the repo, so a copy that never returned has
// a return state with the mark alone: its rows show nothing for it.
func TestNotHomeOfAStateWithOnlyAMark(t *testing.T) {
	h := testHooks(t, noClones)
	h.dataDir = t.TempDir()
	c := config.Clone{Of: t.TempDir(), Dir: t.TempDir(), Profile: "p"}
	if err := clone.AddOverrideMark(h.dataDir, c.Dir, clone.OverrideMark{Branch: "w", Tip: tipA, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := h.NotHome(c); got != nil {
		t.Fatalf("not home %+v", got)
	}
}

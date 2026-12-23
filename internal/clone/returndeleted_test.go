package clone

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

// deletedFx is a returnFx (feat with two commits, main one ahead) whose branches
// came home. The copy's refs/keep/part, which no return lists, is feat's first
// commit.
func deletedFx(t *testing.T) *fetchFx {
	t.Helper()
	x := newReturnFx(t)
	x.inClone("update-ref", "refs/keep/part", "refs/heads/feat")
	x.inClone("checkout", "-q", "feat")
	x.commitInClone("feat2.txt", "2", "more feat")
	x.inClone("checkout", "-q", "main")
	if res := x.ret(ReturnAuto); !slices.Equal(res.Home, []string{"box/feat", "box/main"}) || res.Skipped != 0 {
		t.Fatalf("first return: %+v", res)
	}
	x.rec.reset()
	x.dock.calls = 0
	return x
}

func (x *fetchFx) discard(name string) {
	x.t.Helper()
	b := BoxBranch{Name: name, Tip: x.hostTip("box/" + name)}
	kept, err := DiscardBoxBranch(context.Background(), newRec(x.t), x.req.DataDir, x.of, "main", x.hostTip("main"), b, func() error { return nil })
	if kept != "" || err != nil {
		x.t.Fatalf("discard %s: kept=%q err=%v", name, kept, err)
	}
}

func (x *fetchFx) list() []string { x.t.Helper(); return deletedNames(x.t, x.req.DataDir, x.of) }

// onList is the branch names on the list, oldest first.
func (x *fetchFx) onList() []string {
	x.t.Helper()
	out := []string{}
	for _, e := range x.list() {
		n, _, _ := strings.Cut(e, "@")
		out = append(out, n)
	}
	return out
}

func (x *fetchFx) hasBox(name string) bool { return refExists(x.t, x.of, "refs/heads/box/"+name) }

// secondCopy is another private copy of the same repo with every branch of the
// first, and its own trusted base record.
func (x *fetchFx) secondCopy() *fetchFx {
	x.t.Helper()
	y := *x
	y.req.Clone = config.Clone{Of: x.of, Dir: filepath.Join(x.t.TempDir(), "clone2")}
	if _, err := EnsureClone(context.Background(), x.rec, y.req.Clone, x.req.Home); err != nil {
		x.t.Fatal(err)
	}
	if err := ResetBaseRecord(y.req.DataDir, y.req.Clone.Dir, x.hostTip("main")); err != nil {
		x.t.Fatal(err)
	}
	y.inClone("checkout", "-q", "--detach")
	y.inClone("fetch", "-q", x.req.Clone.Dir, "+refs/heads/*:refs/heads/*")
	y.dock = &fakeDocker{t: x.t, tempDir: x.req.TempDir}
	return &y
}

func TestReturnLeavesADeletedBranchInTheBox(t *testing.T) {
	t.Parallel()
	for name, mode := range map[string]ReturnMode{"auto": ReturnAuto, "forced": ReturnForced, "dry": ReturnDry} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := deletedFx(t)
			x.discard("feat")
			for i := 0; i < 2; i++ {
				res := x.ret(mode)
				if res.Error != "" || len(res.Home) != 0 || len(res.NotHome) != 0 || res.Skipped != 1 || len(res.Warnings) != 0 {
					t.Fatalf("return %d: %+v; want feat left out, silently", i+1, res)
				}
			}
			if x.hasBox("feat") || !slices.Equal(x.onList(), []string{"feat"}) {
				t.Fatalf("box/feat is back or its entry gone: %q", x.list())
			}
			if x.dock.calls != 2 {
				t.Errorf("%d containers, want the two listings", x.dock.calls)
			}
			st, _, err := ReadReturnState(x.req.DataDir, x.req.Clone.Dir)
			if err != nil || len(st.NotHome) != 0 {
				t.Errorf("state = %+v, %v; a deleted branch is not reported as not home", st, err)
			}
		})
	}
}

func TestReturnOfASecondCopyLeavesTheDeletedBranchToo(t *testing.T) {
	t.Parallel()
	x := deletedFx(t)
	y := x.secondCopy()
	x.discard("feat")
	res := y.ret(ReturnAuto)
	if res.Error != "" || len(res.Home) != 0 || len(res.NotHome) != 0 || res.Skipped != 1 || x.hasBox("feat") {
		t.Fatalf("second copy: %+v", res)
	}
}

// A smaller branch inside the deleted work was home through it, never under its
// own name. It must not appear as box/part now.
func TestReturnLeavesASmallerBranchOfDeletedWork(t *testing.T) {
	t.Parallel()
	x := deletedFx(t)
	x.inClone("branch", "part", "refs/keep/part")
	if res := x.ret(ReturnAuto); len(res.Home) != 0 || res.Skipped != 0 {
		t.Fatalf("part is not home through box/feat: %+v", res)
	}
	x.discard("feat")
	res := x.ret(ReturnAuto)
	if res.Error != "" || len(res.Home) != 0 || len(res.NotHome) != 0 || res.Skipped != 2 || x.hasBox("part") {
		t.Fatalf("%+v", res)
	}
	// feat itself goes from the box; part is still there, so the entry stays, also
	// with every copy known.
	x.inClone("branch", "-D", "feat")
	req := x.retReq(ReturnAuto)
	req.Copies = []string{x.req.Clone.Dir}
	for i := 0; i < 2; i++ {
		res = Return(context.Background(), x.rec, x.dock, req)
		if len(res.Home) != 0 || res.Skipped != 1 || x.hasBox("part") || !slices.Equal(x.onList(), []string{"feat"}) {
			t.Fatalf("return %d without feat: %+v, list %q", i+1, res, x.list())
		}
	}
	// part goes too: nothing needs the entry any more.
	x.inClone("branch", "-D", "part")
	if Return(context.Background(), x.rec, x.dock, req); len(x.list()) != 0 {
		t.Fatalf("list = %q, want it empty", x.list())
	}
}

func TestReturnBringsNewWorkOnADeletedBranch(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		noRecord bool // the branch came home before the import record existed
		change   func(x *fetchFx)
		onList   []string
	}{
		{"new commit", false, func(x *fetchFx) { x.commitInClone("feat3.txt", "3", "even more") }, []string{}},
		{"new commit and no import record yet", true, func(x *fetchFx) { x.commitInClone("feat3.txt", "3", "even more") }, []string{}},
		{"amended", false, func(x *fetchFx) { x.inClone("commit", "-q", "--amend", "-m", "said better") }, []string{"feat"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			x := deletedFx(t)
			if c.noRecord {
				if err := os.RemoveAll(filepath.Join(x.req.DataDir, importRecordDir)); err != nil {
					t.Fatal(err)
				}
			}
			x.discard("feat")
			x.inClone("checkout", "-q", "feat")
			c.change(x)
			res := x.ret(ReturnAuto)
			if !slices.Equal(res.Home, []string{"box/feat"}) || len(res.NotHome) != 0 || res.Skipped != 0 {
				t.Fatalf("%+v", res)
			}
			if got, want := x.hostTip("box/feat"), gitIn(t, x.req.Clone.Dir, "", "rev-parse", "feat"); got != want {
				t.Errorf("box/feat = %s, want the box's %s", got, want)
			}
			// A new commit carries the deleted tip home with it: the entry is done.
			if !slices.Equal(x.onList(), c.onList) {
				t.Errorf("list = %q, want %q", x.list(), c.onList)
			}
		})
	}
}

// Every doubt brings the work home: a list that cannot be read, an ancestor check
// that cannot run.
func TestReturnInDoubtBringsTheWorkHome(t *testing.T) {
	t.Parallel()
	t.Run("unreadable list", func(t *testing.T) {
		x := deletedFx(t)
		x.discard("feat")
		p := deletedPath(t, x.req.DataDir, x.of)
		if err := os.WriteFile(p, []byte(`{"v":1,"deleted":[{}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		res := x.ret(ReturnAuto)
		if res.Error != "" || !slices.Equal(res.Home, []string{"box/feat"}) || res.Skipped != 0 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "deleted branches") {
			t.Fatalf("%+v", res)
		}
		if raw, _ := os.ReadFile(p); string(raw) != `{"v":1,"deleted":[{}]}` {
			t.Errorf("the unreadable list was rewritten: %s", raw)
		}
	})
	for _, sub := range []string{"cat-file", "rev-list"} {
		t.Run(sub+" fails", func(t *testing.T) {
			x := deletedFx(t)
			x.discard("feat")
			x.inClone("branch", "part", "refs/keep/part")
			g := failsStdin{x.rec, sub, "--not"}
			res := Return(context.Background(), g, x.dock, x.retReq(ReturnAuto))
			// feat is at the listed tip, which needs no git; part cannot be checked.
			if res.Error != "" || !slices.Equal(res.Home, []string{"box/part"}) || res.Skipped != 1 {
				t.Fatalf("%+v", res)
			}
			if !slices.Equal(x.onList(), []string{"feat"}) {
				t.Errorf("list = %q", x.list())
			}
		})
	}
}

// failsStdin fails the calls of one subcommand that read stdin, except those with
// the argument but (another check that must go on working).
type failsStdin struct {
	*recGit
	sub, but string
}

func (f failsStdin) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	// The fetch's own checks use both too; only the deleted list's run before it.
	if gitSubcommand(args) == f.sub && !slices.Contains(args, f.but) && !f.fetching() {
		return nil, errors.New("git " + f.sub + ": injected")
	}
	return f.recGit.RunStdin(ctx, dir, env, stdin, args...)
}

// fetching: a fetch has verified its bundle, so the calls from here are its own.
func (f failsStdin) fetching() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.calls, func(c call) bool { return gitSubcommand(c.args) == "bundle" })
}

// After git gc the deleted commits are gone from the host. The deleted branch is
// still known by its tip; a smaller one cannot be compared, so it comes home.
func TestReturnAfterGcSkipsByEqualTipOnly(t *testing.T) {
	t.Parallel()
	x := deletedFx(t)
	x.inClone("branch", "part", "refs/keep/part")
	tip := x.hostTip("box/feat")
	x.discard("feat")
	fixtureGit(t, x.of, "reflog", "expire", "--expire=now", "--expire-unreachable=now", "--all")
	fixtureGit(t, x.of, "gc", "-q", "--prune=now")
	if _, err := x.ofRev(tip + "^{commit}"); err == nil {
		t.Fatal("the deleted commit is still there; the test proves nothing")
	}
	x.rec.reset()
	res := x.ret(ReturnAuto)
	if !slices.Equal(res.Home, []string{"box/part"}) || res.Skipped != 1 || len(res.NotHome) != 0 || x.hasBox("feat") {
		t.Fatalf("%+v", res)
	}
	if !slices.Equal(x.onList(), []string{"feat"}) {
		t.Errorf("list = %q", x.list())
	}
}

// A person who names the branch for an override gets it, like `clone fetch`.
func TestReturnBringsADeletedBranchNamedForAnOverride(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(r *ReturnRequest){
		"overwrite": func(r *ReturnRequest) { r.Overwrite = []string{"feat"} },
		"old history": func(r *ReturnRequest) {
			r.AllowOldHistory = []string{"feat"}
			r.BeforeOverride = func(Override) error { return nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := deletedFx(t)
			x.discard("feat")
			x.discard("main")
			req := x.retReq(ReturnForced)
			edit(&req)
			res := Return(context.Background(), x.rec, x.dock, req)
			if !slices.Equal(res.Home, []string{"box/feat"}) || res.Skipped != 1 || len(res.NotHome) != 0 {
				t.Fatalf("%+v", res)
			}
			// The host has feat again, so its entry is done; main's is not.
			if !slices.Equal(x.onList(), []string{"main"}) {
				t.Errorf("list = %q", x.list())
			}
		})
	}
	// The same name in a run that ignores it (dry) changes nothing.
	x := deletedFx(t)
	x.discard("feat")
	req := x.retReq(ReturnDry)
	req.AllowOldHistory, req.BeforeOverride = []string{"feat"}, func(Override) error { return nil }
	if res := Return(context.Background(), x.rec, x.dock, req); res.Skipped != 1 || len(res.NotHome) != 0 {
		t.Fatalf("dry: %+v", res)
	}
}

// A person asks for x back. Its own entry is gone, but x is also inside the
// deleted y, whose entry would keep it away: asked for by name, it comes home, and
// y stays deleted.
func TestReturnBringsBackABranchInsideOtherDeletedWork(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*fetchFx, ReturnRequest) {
		x := deletedFx(t)
		x.inClone("branch", "part", "refs/keep/part")
		fixtureGit(t, x.of, "update-ref", "refs/heads/box/part", gitIn(t, x.req.Clone.Dir, "", "rev-parse", "part"))
		x.discard("part")
		x.discard("feat")
		if ok, err := ForgetDeleted(context.Background(), x.req.DataDir, x.of, "part", ""); !ok || err != nil {
			t.Fatalf("forget: %v, %v", ok, err)
		}
		if res := x.ret(ReturnAuto); len(res.Home) != 0 || res.Skipped != 2 {
			t.Fatalf("control: %+v; want part kept away by feat's entry", res)
		}
		return x, x.retReq(ReturnAuto)
	}
	// The entry works by commit, so asking does too: renamed in the box, it
	// still comes home, under its new name.
	t.Run("renamed in the box", func(t *testing.T) {
		t.Parallel()
		x, req := setup(t)
		tip := gitIn(t, req.Clone.Dir, "", "rev-parse", "part")
		x.inClone("branch", "-m", "part", "renamed")
		req.BringBack, req.Copies = []Asked{{Branch: "part", Tip: tip}}, []string{req.Clone.Dir}
		res := Return(context.Background(), x.rec, x.dock, req)
		if res.Error != "" || !slices.Equal(res.Home, []string{"box/renamed"}) || res.Skipped != 1 {
			t.Fatalf("result %+v; want box/renamed home and feat still skipped", res)
		}
	})
	for name, mode := range map[string]ReturnMode{"auto": ReturnAuto, "forced": ReturnForced} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x, req := setup(t)
			req.Mode, req.BringBack, req.Copies = mode, []Asked{{Branch: "part"}}, []string{req.Clone.Dir}
			res := Return(context.Background(), x.rec, x.dock, req)
			if res.Error != "" || !slices.Equal(res.Home, []string{"box/part"}) || res.Skipped != 1 || len(res.NotHome) != 0 {
				t.Fatalf("%+v", res)
			}
			if x.hasBox("feat") || !slices.Equal(x.onList(), []string{"feat"}) {
				t.Fatalf("box/feat there: %v, list %q; want feat still deleted", x.hasBox("feat"), x.list())
			}
		})
	}
	// The page leaves the entry in place for the run it starts: that run's own
	// tidy drops it once the branch is home.
	t.Run("the entry goes once it is home", func(t *testing.T) {
		t.Parallel()
		x := deletedFx(t)
		x.discard("feat")
		req := x.retReq(ReturnAuto)
		req.BringBack, req.Copies = []Asked{{Branch: "feat"}}, []string{req.Clone.Dir, x.secondCopy().req.Clone.Dir}
		res := Return(context.Background(), x.rec, x.dock, req)
		if res.Error != "" || !slices.Equal(res.Home, []string{"box/feat"}) || len(x.list()) != 0 {
			t.Fatalf("%+v, list %q", res, x.list())
		}
	})
	t.Run("dry ignores it", func(t *testing.T) {
		t.Parallel()
		x, req := setup(t)
		req.Mode, req.BringBack = ReturnDry, []Asked{{Branch: "part"}}
		if res := Return(context.Background(), x.rec, x.dock, req); res.Skipped != 2 || len(res.NotHome) != 0 {
			t.Fatalf("%+v", res)
		}
	})
	// It is no override: a box/part the host moved on is kept.
	t.Run("only fast-forwards", func(t *testing.T) {
		t.Parallel()
		x, req := setup(t)
		racer := strings.TrimSpace(gitIn(t, x.of, "", "commit-tree", "-m", "racer", "main^{tree}"))
		fixtureGit(t, x.of, "update-ref", "refs/heads/box/part", racer)
		req.Mode, req.BringBack = ReturnForced, []Asked{{Branch: "part"}}
		res := Return(context.Background(), x.rec, x.dock, req)
		if !slices.Equal(branchesOf(res.NotHome), []string{"part:not-ff"}) || x.hostTip("box/part") != racer {
			t.Fatalf("%+v", res)
		}
	})
	// It goes first, so the cap of one run cannot defer what the click was for.
	t.Run("first", func(t *testing.T) {
		t.Parallel()
		x, req := setup(t)
		for i := 0; i < maxReturnAttempts; i++ {
			x.inClone("checkout", "-q", "-b", fmt.Sprintf("a%02d", i), "main")
			x.inClone("commit", "-q", "--allow-empty", "-m", fmt.Sprint(i))
		}
		req.BringBack = []Asked{{Branch: "part"}}
		if res := Return(context.Background(), x.rec, x.dock, req); !slices.Contains(res.Home, "box/part") || len(res.NotHome) != 1 {
			t.Fatalf("%+v", res)
		}
	})
}

// atBundle runs do once, when the first bundle container starts.
type atBundle struct {
	Docker
	do func()
}

func (d *atBundle) RunStream(ctx context.Context, args []string, stdout io.Writer) error {
	if d.do != nil && slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, LabelCloneFetch+"=") }) {
		do := d.do
		d.do = nil
		do()
	}
	return d.Docker.RunStream(ctx, args, stdout)
}

// The second copy's return looked at feat and found it neither home nor deleted.
// While it fetches another branch, the first copy brings feat home and a person
// deletes it. feat, and the smaller branch inside it, must not come back.
func TestReturnSeesADeleteMadeBeforeItsFetch(t *testing.T) {
	t.Parallel()
	for name, listed := range map[string]bool{"no list before": false, "a list before": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newReturnFx(t)
			x.inClone("branch", "part", "feat")
			x.inClone("checkout", "-q", "feat")
			x.commitInClone("feat2.txt", "2", "more feat")
			y := x.secondCopy()
			y.inClone("branch", "-D", "main")
			y.inClone("checkout", "-q", "-b", "aaa", "old")
			y.commitInClone("a.txt", "a", "fetched first")
			x.inClone("branch", "-D", "part") // the first copy has only feat
			if listed {
				// Neither copy has it, so this run's tidy drops it, and must not judge
				// feat's entry, which came after its listing.
				putDeleted(t, x.req.DataDir, x.of, DeletedBranch{Branch: "other", Tip: shaN(1), At: time.Now()})
			}
			ran := false
			dock := &atBundle{Docker: y.dock, do: func() {
				ran = true
				if res := x.ret(ReturnAuto); !slices.Contains(res.Home, "box/feat") {
					t.Errorf("first copy: %+v", res)
				}
				x.discard("feat")
			}}
			req := y.retReq(ReturnAuto)
			req.Copies = []string{x.req.Clone.Dir, y.req.Clone.Dir}
			res := Return(context.Background(), y.rec, dock, req)
			if !ran || res.Error != "" || !slices.Equal(res.Home, []string{"box/aaa"}) || res.Skipped != 2 || len(res.NotHome) != 0 {
				t.Fatalf("ran=%v %+v", ran, res)
			}
			if x.hasBox("feat") || x.hasBox("part") || !slices.Equal(x.onList(), []string{"feat"}) || x.goneMarks() != 0 {
				t.Fatalf("feat %v, part %v, list %q; want only feat's entry, unjudged", x.hasBox("feat"), x.hasBox("part"), x.list())
			}
			if res := y.ret(ReturnAuto); len(res.Home) != 0 || res.Skipped != 2 {
				t.Fatalf("next return: %+v", res)
			}
		})
	}
}

// MergeHome gets the clone's tips as ever. With box/main deleted there is
// nothing to merge and nothing to say.
func TestReturnMergesNothingForADeletedBranch(t *testing.T) {
	t.Parallel()
	x := deletedFx(t)
	x.discard("main")
	before := x.hostTip("main")
	a := &auditRec{}
	res := Return(context.Background(), x.rec, x.dock, x.mergeReq(ReturnAuto, a))
	if res.Error != "" || res.Merge != nil || res.Skipped != 1 || len(a.calls) != 0 || x.hostTip("main") != before {
		t.Fatalf("%+v, audit %q", res, a.calls)
	}
	st, ok, err := ReadReturnState(x.req.DataDir, x.req.Clone.Dir)
	if err != nil || !ok || st.Merge != nil {
		t.Errorf("state = %+v, %v; want no word about a merge", st, err)
	}
}

func TestReturnWithoutAListTakesNoLockAndRunsNoGitForIt(t *testing.T) {
	t.Parallel()
	x := deletedFx(t)
	if res := x.ret(ReturnAuto); res.Error != "" {
		t.Fatal(res.Error)
	}
	if _, err := os.Lstat(filepath.Join(x.req.DataDir, deletedListDir)); err == nil {
		t.Error("a return made the list's folder")
	}
	if n := len(callsWith(x.rec, "rev-list")); n != 0 {
		t.Errorf("%d rev-list calls with nothing on a list", n)
	}
	for _, c := range callsWith(x.rec, "cat-file") {
		if slices.Contains(c.args, "--batch-check") {
			t.Errorf("a batch check with nothing on a list: %v", c.args)
		}
	}
}

func TestReturnDropsAnEntryTheHostHasAgain(t *testing.T) {
	t.Parallel()
	for name, again := range map[string]func(x *fetchFx, tip string){
		"the branch is back": func(x *fetchFx, tip string) { fixtureGit(x.t, x.of, "update-ref", "refs/heads/box/feat", tip) },
		"in another branch":  func(x *fetchFx, tip string) { fixtureGit(x.t, x.of, "branch", "rescued", tip) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := deletedFx(t)
			tip := x.hostTip("box/feat")
			x.discard("feat")
			x.discard("main")
			again(x, tip)
			if res := x.ret(ReturnAuto); res.Skipped != 1 || len(res.Home) != 0 || len(res.Warnings) != 0 {
				t.Fatalf("%+v", res)
			}
			if !slices.Equal(x.onList(), []string{"main"}) {
				t.Fatalf("list = %q, want only main", x.list())
			}
		})
	}
}

// goneMarks is how many copies the one entry on the list is done with.
func (x *fetchFx) goneMarks() int {
	x.t.Helper()
	list, err := ReadDeleted(x.req.DataDir, x.of)
	if err != nil || len(list) != 1 {
		x.t.Fatalf("list = %+v, %v; want one entry", list, err)
	}
	return len(list[0].Gone)
}

func TestReturnDropsAnEntryNoCopyNeeds(t *testing.T) {
	t.Parallel()
	retWith := func(x *fetchFx, copies ...string) {
		x.t.Helper()
		req := x.retReq(ReturnAuto)
		req.Copies = copies
		if res := Return(context.Background(), x.rec, x.dock, req); res.Error != "" || len(res.Warnings) != 0 || len(res.Home) != 0 {
			x.t.Fatalf("%+v", res)
		}
	}
	x := deletedFx(t)
	y := x.secondCopy()
	d1, d2 := x.req.Clone.Dir, y.req.Clone.Dir
	x.discard("feat")

	// Both copies still have it.
	retWith(x, d1, d2)
	if n := x.goneMarks(); n != 0 {
		t.Fatalf("%d copies done with it, want 0", n)
	}
	// Gone from the first copy, not from the second.
	x.inClone("branch", "-D", "feat")
	retWith(x, d1, d2)
	if n := x.goneMarks(); n != 1 {
		t.Fatalf("%d copies done with it, want 1", n)
	}
	// It is back in the first copy: the mark goes.
	x.inClone("fetch", "-q", d2, "refs/heads/feat:refs/heads/feat")
	retWith(x, d1, d2)
	if n := x.goneMarks(); n != 0 {
		t.Fatalf("%d copies done with it, want 0 again", n)
	}
	// Which copies there are is not known: marked, never dropped.
	x.inClone("branch", "-D", "feat")
	retWith(x)
	if n := x.goneMarks(); n != 1 {
		t.Fatalf("%d copies done with it, want 1", n)
	}
	// A third copy nobody has listed since: unknown, so it stays.
	d3 := t.TempDir()
	y.inClone("branch", "-D", "feat")
	retWith(y, d1, d2, d3)
	if n := x.goneMarks(); n != 2 {
		t.Fatalf("%d copies done with it, want 2", n)
	}
	// That copy has no folder any more: nobody needs the entry.
	retWith(y, d1, d2, filepath.Join(d3, "no-such-folder"))
	if got := x.list(); len(got) != 0 {
		t.Fatalf("list = %q, want none", got)
	}
}

// listEdit changes a listing's text before the return reads it.
type listEdit struct {
	*fakeDocker
	edit func(string) string
}

func (l listEdit) RunStream(ctx context.Context, args []string, stdout io.Writer) error {
	if !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, LabelCloneList+"=") }) {
		return l.fakeDocker.RunStream(ctx, args, stdout)
	}
	var b strings.Builder
	if err := l.fakeDocker.RunStream(ctx, args, &b); err != nil {
		return err
	}
	_, err := io.WriteString(stdout, l.edit(b.String()))
	return err
}

// unknownHead cannot tell whether the host has one commit.
type unknownHead struct {
	*recGit
	sha string
}

func (u unknownHead) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if slices.Contains(args, "--contains") && slices.Contains(args, u.sha) {
		return nil, errors.New("injected")
	}
	return u.recGit.Run(ctx, dir, env, args...)
}

// What was not looked at in full says nothing about who needs an entry.
func TestReturnKeepsEntriesAfterAnIncompleteListing(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(x *fetchFx, req ReturnRequest) ReturnResult{
		"cut": func(x *fetchFx, req ReturnRequest) ReturnResult {
			torn := func(s string) string { s, _, _ = strings.Cut(s, statusSep); return s[:len(s)-5] }
			return Return(context.Background(), x.rec, listEdit{x.dock, torn}, req)
		},
		"a branch could not be checked": func(x *fetchFx, req ReturnRequest) ReturnResult {
			return Return(context.Background(), unknownHead{x.rec, gitIn(x.t, x.req.Clone.Dir, "", "rev-parse", "old")}, x.dock, req)
		},
		"failed": func(x *fetchFx, req ReturnRequest) ReturnResult {
			x.dock.stderr = "fatal: boom"
			return Return(context.Background(), x.rec, x.dock, req)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := deletedFx(t)
			x.discard("feat")
			x.inClone("branch", "-D", "feat")
			req := x.retReq(ReturnAuto)
			req.Copies = []string{x.req.Clone.Dir}
			run(x, req)
			if n := x.goneMarks(); n != 0 {
				t.Fatalf("the entry was judged by it: %d marks", n)
			}
			// Control: the same return with a whole listing drops it.
			x.dock.stderr = ""
			if Return(context.Background(), x.rec, x.dock, req); len(x.list()) != 0 {
				t.Fatalf("control: list = %q", x.list())
			}
		})
	}
}

// duringList runs do once, right after the container listed the clone.
type duringList struct {
	Docker
	do func()
}

func (d *duringList) RunStream(ctx context.Context, args []string, stdout io.Writer) error {
	err := d.Docker.RunStream(ctx, args, stdout)
	if d.do != nil {
		do := d.do
		d.do = nil
		do()
	}
	return err
}

// An entry written while or after the clone was listed is not judged by that
// listing: the branch may have been made, brought home and deleted since.
func TestReturnDoesNotJudgeAnEntryNewerThanItsListing(t *testing.T) {
	t.Parallel()
	t.Run("return", func(t *testing.T) {
		t.Parallel()
		x := deletedFx(t)
		x.inClone("branch", "-D", "feat") // what the listing says
		req := x.retReq(ReturnAuto)
		req.Copies = []string{x.req.Clone.Dir}
		Return(context.Background(), x.rec, &duringList{Docker: x.dock, do: func() { x.discard("feat") }}, req)
		if n := x.goneMarks(); n != 0 {
			t.Fatalf("%d marks", n)
		}
	})
	// The spawn pass lists before the return starts: its listing is as old as the
	// container, not as the return.
	t.Run("spawn pass", func(t *testing.T) {
		t.Parallel()
		x, rr, d := newFramePass(t)
		of := rr.Clone.Of
		fixtureGit(t, of, "checkout", "-q", "-b", "box/w")
		commitIn(t, of, "w-file")
		fixtureGit(t, of, "checkout", "-q", "main")
		w := wantOf(t, of, "w")[0]
		rr.Copies = []string{rr.Clone.Dir}
		list := ofRev(t, of, "main") + " refs/heads/main\n" + statusSep + "\n"
		d.out = fmt.Sprintf("%s 0 %d\n%s", listHeader, len(list), list)
		dk := &duringList{Docker: d, do: func() {
			if _, err := DiscardBoxBranch(context.Background(), newRec(t), rr.DataDir, of, "main", baseOf(t, of), w, func() error { return nil }); err != nil {
				t.Error(err)
			}
		}}
		if ret, _ := ReturnAndRefresh(context.Background(), time.Minute, x.rec, dk, rr, x.req); ret.Error != "" {
			t.Fatalf("%+v", ret)
		}
		es, err := ReadDeleted(rr.DataDir, of)
		if err != nil || len(es) != 1 || len(es[0].Gone) != 0 {
			t.Fatalf("list = %+v, %v; want the entry, unjudged", es, err)
		}
	})
}

// deletesOnCheck runs do once, as the return asks whether the host has sha.
type deletesOnCheck struct {
	*recGit
	sha string
	do  *func()
}

func (d deletesOnCheck) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if *d.do != nil && slices.Contains(args, d.sha+"^{commit}") {
		do := *d.do
		*d.do = nil
		do()
	}
	return d.recGit.Run(ctx, dir, env, args...)
}

// The branch is deleted while the other copy's return checks its branches: the
// host lacks the tip by then, and the list, read after that check, says why.
func TestReturnReadsTheListAfterItsHostChecks(t *testing.T) {
	t.Parallel()
	x := deletedFx(t)
	y := x.secondCopy()
	do := func() { x.discard("feat") }
	g := deletesOnCheck{y.rec, x.hostTip("box/feat"), &do}
	res := Return(context.Background(), g, y.dock, y.retReq(ReturnAuto))
	if do != nil {
		t.Fatal("the hook did not run")
	}
	if res.Error != "" || len(res.Home) != 0 || res.Skipped != 1 || x.hasBox("feat") || !slices.Equal(x.onList(), []string{"feat"}) {
		t.Fatalf("%+v, list %q", res, x.list())
	}
}

// D2: a return of the other copy runs while the branch is deleted, at the worst
// moment: the entry is written and the ref is still there, so "the host has that
// tip" is true and the entry looks done. The list's lock makes it wait.
func TestReturnOfAnotherCopyDuringADeleteKeepsTheEntry(t *testing.T) {
	t.Parallel()
	x := deletedFx(t)
	y := x.secondCopy()
	w := BoxBranch{Name: "feat", Tip: x.hostTip("box/feat")}
	base := x.hostTip("main")
	done := make(chan ReturnResult, 1)
	g := looksAtTxn{newRec(t), func() {
		listed := make(chan struct{})
		go func() {
			done <- Return(context.Background(), y.rec, &duringList{Docker: y.dock, do: func() { close(listed) }}, y.retReq(ReturnAuto))
		}()
		<-listed
		select {
		case res := <-done:
			t.Errorf("the return did not wait for the delete: %+v", res)
			done <- res
		case <-time.After(700 * time.Millisecond): // it is at the lock by now
		}
	}}
	if kept, err := DiscardBoxBranch(context.Background(), g, x.req.DataDir, x.of, "main", base, w, func() error { return nil }); kept != "" || err != nil {
		t.Fatalf("kept=%q err=%v", kept, err)
	}
	if res := <-done; res.Error != "" || len(res.Home) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("the return meanwhile: %+v", res)
	}
	if !slices.Equal(x.onList(), []string{"feat"}) || x.hasBox("feat") {
		t.Fatalf("list = %q, box/feat there: %v", x.list(), x.hasBox("feat"))
	}
	for _, c := range []*fetchFx{y, x} {
		if res := c.ret(ReturnAuto); len(res.Home) != 0 || res.Skipped != 1 || x.hasBox("feat") {
			t.Fatalf("the next return: %+v", res)
		}
	}
}

// A list that stays locked costs a warning, never the return.
func TestReturnGoesOnWhenTheListStaysLocked(t *testing.T) {
	t.Parallel()
	x := deletedFx(t)
	x.discard("feat")
	l, err := lockDeleted(context.Background(), x.req.DataDir, x.of)
	if err != nil {
		t.Fatal(err)
	}
	defer l.unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res := Return(ctx, x.rec, x.dock, x.retReq(ReturnAuto))
	if res.Error != "" || res.Skipped != 1 || len(res.NotHome) != 0 || len(res.Warnings) != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestTipsInHost(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := deleteRepo(t)
	w, m := ofRev(t, of, "box/w"), ofRev(t, of, "main")
	inside := ofRev(t, of, "main~1")
	s := ofRev(t, of, "box/s")
	tree := ofRev(t, of, "main^{tree}")
	fixtureGit(t, of, "branch", "-D", "box/s")
	missing := strings.Repeat("a", 40)
	got, err := TipsInHost(context.Background(), g, of, []string{w, m, inside, s, tree, missing, w})
	if err != nil {
		t.Fatal(err)
	}
	for tip, want := range map[string]bool{w: true, m: true, inside: true, s: false, tree: false, missing: false} {
		if in, known := got[tip]; in != want || !known {
			t.Errorf("%s: %v (known %v), want %v", tip[:7], in, known, want)
		}
	}
	if got, err := TipsInHost(context.Background(), g, of, nil); err != nil || len(got) != 0 {
		t.Errorf("no tips: %v, %v", got, err)
	}
	n := len(g.calls)
	if _, err := TipsInHost(context.Background(), g, of, []string{"HEAD"}); err == nil || len(g.calls) != n {
		t.Errorf("a tip that is not a commit id: %v", err)
	}
	if _, err := TipsInHost(context.Background(), g, t.TempDir(), []string{w}); err == nil {
		t.Error("no repo: no error")
	}
	for _, c := range g.calls {
		if !slices.Equal(c.env, CleanEnv()) || !slices.Equal(c.args[:len(hardenFlags)], hardenFlags) {
			t.Fatalf("a call not hardened: %+v", c)
		}
	}
}

// bringBack runs req with branch asked back at tip.
func (x *fetchFx) bringBack(req ReturnRequest, branch, tip string) ReturnResult {
	x.t.Helper()
	req.BringBack, req.Copies = []Asked{{Branch: branch, Tip: tip}}, []string{req.Clone.Dir}
	return Return(context.Background(), x.rec, x.dock, req)
}

// The commit only stands in for a name the copy no longer has there: one
// branch comes back, never more.
func TestReturnBringBackTakesOneBranch(t *testing.T) {
	t.Parallel()
	// home is a copy whose feat and others, all at one commit, came home; feat
	// and also are then deleted.
	home := func(t *testing.T, others []string, also ...string) (*fetchFx, string) {
		x := newReturnFx(t)
		for _, b := range others {
			x.inClone("branch", b, "feat")
		}
		if res := x.ret(ReturnAuto); res.Error != "" || len(res.NotHome) != 0 {
			t.Fatalf("first return: %+v", res)
		}
		tip := x.hostTip("box/feat")
		for _, b := range append([]string{"feat"}, also...) {
			x.discard(b)
		}
		return x, tip
	}
	t.Run("the asked name is there", func(t *testing.T) {
		t.Parallel()
		x, tip := home(t, []string{"twin"}, "twin")
		res := x.bringBack(x.retReq(ReturnAuto), "feat", tip)
		if res.Error != "" || !slices.Equal(res.Home, []string{"box/feat"}) || x.hasBox("twin") {
			t.Fatalf("result %+v; twin was deleted and stays so", res)
		}
	})
	t.Run("renamed twice over", func(t *testing.T) {
		t.Parallel()
		x, tip := home(t, nil)
		x.inClone("branch", "-m", "feat", "b-two")
		x.inClone("branch", "a-one", "b-two")
		res := x.bringBack(x.retReq(ReturnAuto), "feat", tip)
		if res.Error != "" || !slices.Equal(res.Home, []string{"box/a-one"}) || x.hasBox("b-two") || res.ByTip["feat"] != "a-one" {
			t.Fatalf("result %+v; want the first by name only", res)
		}
	})
	t.Run("one of them was deleted itself", func(t *testing.T) {
		t.Parallel()
		x, tip := home(t, []string{"a-one"}, "a-one")
		x.inClone("branch", "-m", "feat", "b-two")
		res := x.bringBack(x.retReq(ReturnAuto), "feat", tip)
		if res.Error != "" || !slices.Equal(res.Home, []string{"box/b-two"}) || x.hasBox("a-one") {
			t.Fatalf("result %+v; want the one not deleted", res)
		}
	})
}

// A bring-back must not put deleted work on the host's own branch.
func TestReturnBringBackNeverMergesByCommit(t *testing.T) {
	t.Parallel()
	// deleted is a copy whose main and topic, at one commit, came home and were
	// deleted.
	deleted := func(t *testing.T) (*fetchFx, string) {
		x := newReturnFx(t)
		x.inClone("branch", "topic", "main")
		if res := x.ret(ReturnAuto); res.Error != "" || len(res.NotHome) != 0 {
			t.Fatalf("first return: %+v", res)
		}
		tip := x.hostTip("box/topic")
		x.discard("main")
		x.discard("topic")
		return x, tip
	}
	for name, c := range map[string]struct {
		prepare func(x *fetchFx)
		home    []string
	}{
		"the base beside the asked branch": {func(*fetchFx) {}, []string{"box/topic"}},
		"the base is the only one left":    {func(x *fetchFx) { x.inClone("branch", "-D", "topic") }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x, tip := deleted(t)
			c.prepare(x)
			before := x.hostTip("main")
			res := x.bringBack(x.mergeReq(ReturnAuto, &auditRec{}), "topic", tip)
			if res.Error != "" || !slices.Equal(res.Home, c.home) || x.hasBox("main") {
				t.Fatalf("result %+v; want %v", res, c.home)
			}
			if x.hostTip("main") != before || res.Merge != nil && res.Merge.Merged {
				t.Fatalf("host main moved: %+v", res.Merge)
			}
		})
	}
	// Under another name, the work is not merged by the run that brings it,
	// also when that name is the one the host has checked out.
	t.Run("renamed to the checked-out branch", func(t *testing.T) {
		t.Parallel()
		x, tip := deleted(t)
		x.inClone("branch", "-m", "topic", "dev")
		fixtureGit(t, x.of, "checkout", "-q", "-b", "dev")
		before := x.hostTip("dev")
		res := x.bringBack(x.mergeReq(ReturnAuto, &auditRec{}), "topic", tip)
		if res.Error != "" || !slices.Equal(res.Home, []string{"box/dev"}) {
			t.Fatalf("result %+v", res)
		}
		if x.hostTip("dev") != before || res.Merge != nil && res.Merge.Merged {
			t.Fatalf("host dev moved: %+v", res.Merge)
		}
	})
}

// A bring-back merges nothing home, and no later automatic return merges what
// it brought: the person deleted it, and asking for it back is not asking for a
// merge. Commits on top of it are held the same way, as after an override.
func TestReturnBringBackIsNeverMergedHome(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ head, asked, now string }{
		"by name":   {"main", "main", "main"},
		"by commit": {"dev", "topic", "dev"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newReturnFx(t)
			x.inClone("branch", "topic", "main")
			if res := x.ret(ReturnAuto); res.Error != "" || len(res.NotHome) != 0 {
				t.Fatalf("first return: %+v", res)
			}
			tip := x.hostTip("box/topic")
			x.discard("main")
			x.discard("topic")
			if c.now != c.asked {
				x.inClone("branch", "-m", c.asked, c.now)
				fixtureGit(t, x.of, "checkout", "-q", "-b", c.head)
			}
			before := x.hostTip(c.head)
			res := x.bringBack(x.mergeReq(ReturnAuto, &auditRec{}), c.asked, tip)
			if res.Error != "" || !slices.Equal(res.Home, []string{"box/" + c.now}) || res.Merge != nil {
				t.Fatalf("bring back: %+v merge %+v", res, res.Merge)
			}
			later := func(when string) {
				t.Helper()
				got := Return(context.Background(), x.rec, x.dock, x.mergeReq(ReturnAuto, &auditRec{}))
				if x.hostTip(c.head) != before || got.Merge == nil || got.Merge.Merged || got.Merge.Reason != MergeOverride {
					t.Fatalf("%s: host %s moved or merge %+v", when, c.head, got.Merge)
				}
			}
			later("the next return")
			if c.now != "main" {
				x.inClone("checkout", "-q", c.now)
			}
			x.commitInClone("more.txt", "m", "more")
			later("after a new commit")
		})
	}
}

// main, master and the host's base are never taken for their commit.
func TestTakenByTipLeavesTheBaseBranches(t *testing.T) {
	t.Parallel()
	const tip = "1111111111111111111111111111111111111111"
	for name, c := range map[string]struct {
		branches []string
		base     string
		want     string
	}{
		"main":        {[]string{"main", "zz"}, "master", "zz"},
		"master":      {[]string{"master", "zz"}, "main", "zz"},
		"the base":    {[]string{"trunk", "zz"}, "trunk", "zz"},
		"only bases":  {[]string{"main", "master", "trunk"}, "trunk", ""},
		"no base yet": {[]string{"a"}, "", "a"},
	} {
		tips := map[string]string{}
		for _, b := range c.branches {
			tips[b] = tip
		}
		if got := takenByTip([]Asked{{Branch: "w", Tip: tip}}, tips, nil, c.base)["w"]; got != c.want {
			t.Errorf("%s: took %q, want %q", name, got, c.want)
		}
	}
}

// box/<b> is one ref for every copy of the repo, so the hold on brought-back
// work is every copy's: another copy with the same commit must not merge it.
func TestReturnBringBackHoldsTheWorkInEveryCopy(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (x, y *fetchFx, req ReturnRequest, tip string) {
		x = newReturnFx(t)
		if res := x.ret(ReturnAuto); res.Error != "" || len(res.NotHome) != 0 {
			t.Fatalf("first return: %+v", res)
		}
		tip = x.hostTip("box/main")
		x.discard("main")
		y = x.secondCopy()
		req = x.retReq(ReturnAuto)
		req.BringBack = []Asked{{Branch: "main", Tip: tip}}
		req.Copies = []string{req.Clone.Dir, y.req.Clone.Dir, y.req.Clone.Dir, filepath.Join(t.TempDir(), "never made")}
		return x, y, req, tip
	}
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		x, y, req, tip := setup(t)
		before := x.hostTip("main")
		if res := Return(context.Background(), x.rec, x.dock, req); !slices.Equal(res.Home, []string{"box/main"}) {
			t.Fatalf("bring back: %+v", res)
		}
		st, ok, err := ReadReturnState(req.DataDir, y.req.Clone.Dir)
		if err != nil || !ok || len(st.Overrides) != 1 || st.Overrides[0].Tip != tip || !st.At.IsZero() || st.Base != "" || st.Merge != nil {
			t.Fatalf("the other copy's state: %+v, %v, %v; want the mark and nothing else", st, ok, err)
		}
		if _, ok, _ := ReadReturnState(req.DataDir, req.Copies[3]); ok {
			t.Fatal("a copy with no folder got a state")
		}
		res := Return(context.Background(), y.rec, y.dock, y.mergeReq(ReturnAuto, &auditRec{}))
		if x.hostTip("main") != before || res.Merge == nil || res.Merge.Reason != MergeOverride {
			t.Fatalf("host main moved, or merge %+v", res.Merge)
		}
	})
	t.Run("a copy that cannot be marked", func(t *testing.T) {
		t.Parallel()
		x, y, req, _ := setup(t)
		name, err := returnStateName(y.req.Clone.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(req.DataDir, returnStateDir, name), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		res := Return(context.Background(), x.rec, x.dock, req)
		if len(res.Home) != 0 || x.hasBox("main") || len(res.NotHome) != 1 || res.NotHome[0].Reason != ReasonFailed {
			t.Fatalf("result %+v; want nothing brought", res)
		}
	})
}

// movesBeforeBundle runs move once, right before the bundle container: after
// the listing, as a box that keeps working does.
type movesBeforeBundle struct {
	Docker
	move func()
}

func (m *movesBeforeBundle) RunStream(ctx context.Context, args []string, stdout io.Writer) error {
	if m.move != nil && slices.Contains(args, "bundle") {
		m.move()
		m.move = nil
	}
	return m.Docker.RunStream(ctx, args, stdout)
}

// The mark is on the commit listed, so only that commit comes: a branch that
// moved in between stays for the next press.
func TestReturnBringBackBringsOnlyTheCommitItMarked(t *testing.T) {
	t.Parallel()
	for name, asked := range map[string]bool{"asked back": true, "any other branch": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newReturnFx(t)
			x.inClone("checkout", "-q", "feat")
			req := x.retReq(ReturnAuto)
			if asked {
				req.BringBack = []Asked{{Branch: "feat", Tip: gitIn(t, x.req.Clone.Dir, "", "rev-parse", "feat")}}
			}
			d := &movesBeforeBundle{Docker: x.dock, move: func() { x.commitInClone("late.txt", "l", "late") }}
			// feat goes first: it is the branch checked out in the copy.
			x.inClone("branch", "-D", "old")
			x.inClone("branch", "-D", "main")
			res := Return(context.Background(), x.rec, d, req)
			if !asked {
				if !slices.Equal(res.Home, []string{"box/feat"}) {
					t.Fatalf("result %+v", res)
				}
				return
			}
			if len(res.Home) != 0 || x.hasBox("feat") || len(res.NotHome) != 1 || res.NotHome[0].Reason != ReasonFailed ||
				!strings.Contains(res.NotHome[0].Detail, "changed") {
				t.Fatalf("result %+v; want feat left, with why", res)
			}
		})
	}
}

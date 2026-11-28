package clone

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// callsWith returns the recorded calls whose subcommand (after hardenFlags) is sub.
func callsWith(g *recGit, sub string) []call {
	var out []call
	for _, c := range g.calls {
		if len(c.args) > len(hardenFlags) && c.args[len(hardenFlags)] == sub {
			out = append(out, c)
		}
	}
	return out
}

// boxFeatRepo is a repo on main with box/old (merged) and box/feat (two commits ahead).
func boxFeatRepo(t *testing.T) string {
	t.Helper()
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	fixtureGit(t, of, "branch", "box/old")
	fixtureGit(t, of, "checkout", "-q", "-b", "box/feat")
	commitIn(t, of, "feat-1")
	commitIn(t, of, "feat-2")
	fixtureGit(t, of, "checkout", "-q", "main")
	return of
}

func TestListBoxBranchesAheadAndMerged(t *testing.T) {
	g := newRec(t)
	of := boxFeatRepo(t)
	got, err := ListBoxBranches(context.Background(), g, of, 50, true)
	if err != nil || got.Base != "main" || len(got.Ahead) != 1 || got.Ahead[0] != (BoxBranch{Name: "feat", Ahead: 2}) ||
		!slices.Equal(got.Merged, []string{"old"}) || got.Skipped != 0 || got.Cut {
		t.Fatalf("got %+v, %v", got, err)
	}
	if len(g.calls) == 0 {
		t.Fatal("no git call recorded")
	}
	for _, c := range g.calls {
		if c.dir != of || !slices.Equal(c.env, CleanEnv()) || !slices.Equal(c.args[:len(hardenFlags)], hardenFlags) {
			t.Fatalf("a call not hardened: %+v", c)
		}
	}
	rl := callsWith(g, "rev-list")
	if len(rl) != 1 || !slices.Contains(rl[0].args, "--end-of-options") ||
		rl[0].args[len(rl[0].args)-1] != "refs/heads/main..refs/heads/box/feat" {
		t.Fatalf("rev-list calls = %+v", rl)
	}
}

func TestListBoxBranchesWithoutCountsRunsNoRevList(t *testing.T) {
	g := newRec(t)
	of := boxFeatRepo(t)
	got, err := ListBoxBranches(context.Background(), g, of, 200, false)
	if err != nil || len(got.Ahead) != 1 || got.Ahead[0] != (BoxBranch{Name: "feat", Ahead: 0}) || !slices.Equal(got.Merged, []string{"old"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if rl := callsWith(g, "rev-list"); len(rl) != 0 {
		t.Fatalf("counts=false ran rev-list: %+v", rl)
	}
	if fe := callsWith(g, "for-each-ref"); len(fe) != 2 {
		t.Fatalf("for-each-ref calls = %d, want 2 (not merged, merged)", len(fe))
	}
}

func TestListBoxBranchesSortsByName(t *testing.T) {
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	for _, n := range []string{"zed", "alpha", "mid"} {
		fixtureGit(t, of, "branch", "box/"+n)
	}
	got, err := ListBoxBranches(context.Background(), g, of, 50, false)
	if err != nil || !slices.Equal(got.Merged, []string{"alpha", "mid", "zed"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestListBoxBranchesSkipsNamesThatFailValidBranch(t *testing.T) {
	g := newRec(t)
	of := boxFeatRepo(t)
	fixtureGit(t, of, "branch", "-D", "box/old")
	feat := ofRev(t, of, "box/feat")
	fixtureGit(t, of, "update-ref", "refs/heads/box/a;b", "main")  // merged side
	fixtureGit(t, of, "update-ref", "refs/heads/box/x$(id)", feat) // not-merged side
	fixtureGit(t, of, "update-ref", "refs/heads/box/-x", "main")   // merged side
	got, err := ListBoxBranches(context.Background(), g, of, 50, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Skipped != 3 || len(got.Ahead) != 1 || got.Ahead[0] != (BoxBranch{Name: "feat", Ahead: 2}) || len(got.Merged) != 0 {
		t.Fatalf("got %+v", got)
	}
	for _, c := range g.calls {
		for _, a := range c.args {
			for _, bad := range []string{"a;b", "$(id)", "-x"} {
				if strings.Contains(a, bad) {
					t.Fatalf("a skipped name reached git: %q in %v", bad, c.args)
				}
			}
		}
	}
}

func TestListBoxBranchesIgnoresRefsOutsideBox(t *testing.T) {
	g := newRec(t)
	of := boxFeatRepo(t)
	fixtureGit(t, of, "branch", "feature-x", "main")
	fixtureGit(t, of, "branch", "boxy/z", "main")
	got, err := ListBoxBranches(context.Background(), g, of, 50, true)
	if err != nil || got.Skipped != 0 || !slices.Equal(got.Merged, []string{"old"}) || len(got.Ahead) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestListBoxBranchesNoBaseAndCut(t *testing.T) {
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "trunk")
	fixtureGit(t, of, "branch", "box/x")
	got, err := ListBoxBranches(context.Background(), g, of, 50, true)
	if err != nil || got.Base != "" || len(got.Ahead) != 0 || len(got.Merged) != 0 || got.Skipped != 0 || got.Cut {
		t.Fatalf("no base: got %+v, %v", got, err)
	}
	if fe := callsWith(g, "for-each-ref"); len(fe) != 0 {
		t.Fatalf("for-each-ref ran without a base: %+v", fe)
	}

	// Three branches ahead and three merged, max 2: each list stops at 2 and Cut is set.
	g = newRec(t)
	of = makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	for i := 1; i <= 3; i++ {
		fixtureGit(t, of, "branch", fmt.Sprintf("box/m%d", i))
	}
	for i := 1; i <= 3; i++ {
		fixtureGit(t, of, "checkout", "-q", "-b", fmt.Sprintf("box/f%d", i), "main")
		commitIn(t, of, fmt.Sprintf("f%d", i))
	}
	fixtureGit(t, of, "checkout", "-q", "main")
	got, err = ListBoxBranches(context.Background(), g, of, 2, true)
	if err != nil || len(got.Ahead) != 2 || got.Ahead[0].Name != "f1" || got.Ahead[1].Name != "f2" ||
		!slices.Equal(got.Merged, []string{"m1", "m2"}) || !got.Cut {
		t.Fatalf("cut: got %+v, %v", got, err)
	}
	if rl := callsWith(g, "rev-list"); len(rl) != 2 {
		t.Fatalf("rev-list ran %d times for 2 listed branches", len(rl))
	}
	for _, c := range callsWith(g, "for-each-ref") {
		if !slices.Contains(c.args, "--count=3") {
			t.Fatalf("for-each-ref is not bounded to max+1: %v", c.args)
		}
	}

	// Exactly max on each side is not a cut.
	got, err = ListBoxBranches(context.Background(), g, of, 3, false)
	if err != nil || got.Cut || len(got.Ahead) != 3 || len(got.Merged) != 3 {
		t.Fatalf("exactly max: got %+v, %v", got, err)
	}
}

func TestListBoxBranchesErrors(t *testing.T) {
	g := newRec(t)
	if _, err := ListBoxBranches(context.Background(), g, t.TempDir(), 50, true); err == nil {
		t.Fatal("a directory that is not a repo listed without error")
	} else {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || !strings.HasPrefix(err.Error(), "list box branches: ") {
			t.Fatalf("err = %v, want a wrapped git failure", err)
		}
	}
	if _, err := ListBoxBranches(context.Background(), g, t.TempDir(), 0, true); err == nil {
		t.Fatal("max 0 accepted")
	}
}

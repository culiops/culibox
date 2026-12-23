package clone

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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

// mergedNames is the names of the merged side.
func mergedNames(l BoxBranchList) []string {
	var out []string
	for _, b := range l.Merged {
		out = append(out, b.Name)
	}
	return out
}

// whenOf is the commit date of rev, in unix seconds.
func whenOf(t *testing.T, of, rev string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(gitIn(t, of, "", "show", "-s", "--format=%ct", rev), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestListBoxBranchesAheadAndMerged(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := boxFeatRepo(t)
	got, err := ListBoxBranches(context.Background(), g, of, 50, 50, 50)
	feat, old := ofRev(t, of, "box/feat"), ofRev(t, of, "box/old")
	if err != nil || got.Base != "main" || len(got.Ahead) != 1 || got.Ahead[0] != (BoxBranch{Name: "feat", Tip: feat, Ahead: 2, When: whenOf(t, of, feat), Counted: true}) ||
		!slices.Equal(got.Merged, []BoxBranch{{Name: "old", Tip: old, When: whenOf(t, of, old)}}) || got.Skipped != 0 || got.CutAhead || got.CutMerged {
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
		rl[0].args[len(rl[0].args)-1] != ofRev(t, of, "main")+".."+feat {
		t.Fatalf("rev-list calls = %+v", rl)
	}
}

func TestListBoxBranchesWithoutCountsRunsNoRevList(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := boxFeatRepo(t)
	got, err := ListBoxBranches(context.Background(), g, of, 200, 200, 0)
	if err != nil || len(got.Ahead) != 1 || got.Ahead[0] != (BoxBranch{Name: "feat", Tip: ofRev(t, of, "box/feat"), When: whenOf(t, of, "box/feat")}) || len(got.Merged) != 1 || got.Merged[0].Name != "old" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if rl := callsWith(g, "rev-list"); len(rl) != 0 {
		t.Fatalf("counts 0 ran rev-list: %+v", rl)
	}
	if fe := callsWith(g, "for-each-ref"); len(fe) != 2 {
		t.Fatalf("for-each-ref calls = %d, want 2 (not merged, merged)", len(fe))
	}
}

func TestListBoxBranchesSortsByName(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	for _, n := range []string{"zed", "alpha", "mid"} {
		fixtureGit(t, of, "branch", "box/"+n)
	}
	got, err := ListBoxBranches(context.Background(), g, of, 50, 50, 0)
	if err != nil || !slices.Equal(mergedNames(got), []string{"alpha", "mid", "zed"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestListBoxBranchesSkipsNamesThatFailValidBranch(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := boxFeatRepo(t)
	fixtureGit(t, of, "branch", "-D", "box/old")
	feat := ofRev(t, of, "box/feat")
	fixtureGit(t, of, "update-ref", "refs/heads/box/a;b", "main")  // merged side
	fixtureGit(t, of, "update-ref", "refs/heads/box/x$(id)", feat) // not-merged side
	fixtureGit(t, of, "update-ref", "refs/heads/box/-x", "main")   // merged side
	got, err := ListBoxBranches(context.Background(), g, of, 50, 50, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got.Skipped != 3 || len(got.Ahead) != 1 || got.Ahead[0] != (BoxBranch{Name: "feat", Tip: feat, Ahead: 2, When: whenOf(t, of, feat), Counted: true}) || len(got.Merged) != 0 {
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
	t.Parallel()
	g := newRec(t)
	of := boxFeatRepo(t)
	fixtureGit(t, of, "branch", "feature-x", "main")
	fixtureGit(t, of, "branch", "boxy/z", "main")
	got, err := ListBoxBranches(context.Background(), g, of, 50, 50, 50)
	if err != nil || got.Skipped != 0 || !slices.Equal(mergedNames(got), []string{"old"}) || len(got.Ahead) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestListBoxBranchesNoBaseAndCut(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "trunk")
	fixtureGit(t, of, "branch", "box/x")
	got, err := ListBoxBranches(context.Background(), g, of, 50, 50, 50)
	if err != nil || got.Base != "" || len(got.Ahead) != 0 || len(got.Merged) != 0 || got.Skipped != 0 || got.CutAhead || got.CutMerged || got.BaseSha != "" {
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
	// The oldest sorts first by name: the not-merged side must drop that one.
	for i := 1; i <= 3; i++ {
		boxAt(t, of, fmt.Sprintf("f%d", i), fmt.Sprintf("%d +0000", 1_000_000_000+i))
	}
	got, err = ListBoxBranches(context.Background(), g, of, 2, 2, 50)
	if err != nil || len(got.Ahead) != 2 || got.Ahead[0].Name != "f3" || got.Ahead[1].Name != "f2" ||
		!slices.Equal(mergedNames(got), []string{"m1", "m2"}) || !got.CutAhead || !got.CutMerged {
		t.Fatalf("cut: got %+v, %v", got, err)
	}
	if rl := callsWith(g, "rev-list"); len(rl) != 2 {
		t.Fatalf("rev-list ran %d times for 2 listed branches", len(rl))
	}
	// git knows names, not dates it can be trusted to sort by, so the not-merged
	// side asks for more than it keeps: at --count=3 the newest could be missing.
	// Both sides stay bounded.
	for _, c := range callsWith(g, "for-each-ref") {
		want := "--count=3"
		if slices.Contains(c.args, "--no-merged=refs/heads/main") {
			want = fmt.Sprintf("--count=%d", maxNotMergedRead+1)
		}
		if !slices.Contains(c.args, want) {
			t.Fatalf("for-each-ref without %s: %v", want, c.args)
		}
	}

	// Exactly max on each side is not a cut.
	got, err = ListBoxBranches(context.Background(), g, of, 3, 3, 0)
	if err != nil || got.CutAhead || got.CutMerged || len(got.Ahead) != 3 || len(got.Merged) != 3 {
		t.Fatalf("exactly max: got %+v, %v", got, err)
	}
}

func TestListBoxBranchesErrors(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	if _, err := ListBoxBranches(context.Background(), g, t.TempDir(), 50, 50, 50); err == nil {
		t.Fatal("a directory that is not a repo listed without error")
	} else {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || !strings.HasPrefix(err.Error(), "list box branches: ") {
			t.Fatalf("err = %v, want a wrapped git failure", err)
		}
	}
	if _, err := ListBoxBranches(context.Background(), g, t.TempDir(), 0, 50, 50); err == nil {
		t.Fatal("max 0 accepted")
	}
}

func TestListBoxBranchesCarriesTips(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := boxFeatRepo(t)
	got, err := ListBoxBranches(context.Background(), g, of, 50, 50, 0)
	if err != nil || len(got.Ahead) != 1 || len(got.Merged) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if want := ofRev(t, of, "box/feat"); got.Ahead[0].Tip != want || !shaRE.MatchString(want) {
		t.Fatalf("feat tip = %q, want %q", got.Ahead[0].Tip, want)
	}
	if want := ofRev(t, of, "box/old"); got.Merged[0].Tip != want {
		t.Fatalf("old tip = %q, want %q", got.Merged[0].Tip, want)
	}
	if want := ofRev(t, of, "refs/heads/main"); got.BaseSha != want {
		t.Fatalf("BaseSha = %q, want %q", got.BaseSha, want)
	}
}

func TestListBoxBranchesMergedCapIsSeparate(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	fixtureGit(t, of, "branch", "box/m1")
	fixtureGit(t, of, "branch", "box/m2")
	for _, n := range []string{"f1", "f2"} {
		fixtureGit(t, of, "checkout", "-q", "-b", "box/"+n, "main")
		commitIn(t, of, n)
	}
	fixtureGit(t, of, "checkout", "-q", "main")
	got, err := ListBoxBranches(context.Background(), g, of, 1, 3, 0)
	if err != nil || len(got.Ahead) != 1 || len(got.Merged) != 2 || !got.CutAhead || got.CutMerged {
		t.Fatalf("got %+v, %v", got, err)
	}
	// Each side has its own bound: not-merged the read bound (the newest are picked
	// from it), merged 3+1.
	counts := map[string]string{}
	for _, c := range callsWith(g, "for-each-ref") {
		for _, a := range c.args {
			if a == "--no-merged=refs/heads/main" || a == "--merged=refs/heads/main" {
				for _, x := range c.args {
					if strings.HasPrefix(x, "--count=") {
						counts[a] = x
					}
				}
			}
		}
	}
	want := map[string]string{"--no-merged=refs/heads/main": fmt.Sprintf("--count=%d", maxNotMergedRead+1), "--merged=refs/heads/main": "--count=4"}
	if n := len(callsWith(g, "for-each-ref")); !reflect.DeepEqual(counts, want) || n != 2 {
		t.Fatalf("for-each-ref counts = %v (calls %d), want %v", counts, n, want)
	}
}

// badTipGit answers for-each-ref with every tip replaced by text that is not a commit id.
type badTipGit struct{ Git }

func (b badTipGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	out, err := b.Git.Run(ctx, dir, env, args...)
	if err == nil && len(args) > len(hardenFlags) && args[len(hardenFlags)] == "for-each-ref" {
		var lines []string
		for _, l := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
			ref, _, _ := strings.Cut(l, " ")
			lines = append(lines, ref+" nothex")
		}
		out = []byte(strings.Join(lines, "\n") + "\n")
	}
	return out, err
}

func TestListBoxBranchesSkipsATipThatIsNotACommitId(t *testing.T) {
	t.Parallel()
	of := boxFeatRepo(t)
	got, err := ListBoxBranches(context.Background(), badTipGit{newRec(t)}, of, 50, 50, 50)
	if err != nil || got.Skipped != 2 || len(got.Ahead) != 0 || len(got.Merged) != 0 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// boxAt makes box/<name> on main's tree with date as the committer date, written
// into the commit as it is: what a box can hand over, not what git would write.
func boxAt(t *testing.T, of, name, date string) string {
	t.Helper()
	tree, parent := ofRev(t, of, "main^{tree}"), ofRev(t, of, "main")
	raw := "tree " + tree + "\nparent " + parent + "\nauthor F <f@x> 1 +0000\ncommitter F <f@x> " + date + "\n\n" + name + "\n"
	sha := gitIn(t, of, raw, "hash-object", "-t", "commit", "-w", "--stdin", "--literally")
	fixtureGit(t, of, "update-ref", "refs/heads/box/"+name, sha)
	return sha
}

// The box writes the commit date, so any of these can come home. None may fail
// the list, a future one is now, and one that cannot be read goes last.
func TestListBoxBranchesNewestFirstWithOddDates(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	start := time.Now().Unix()
	boxAt(t, of, "a-old", "1000000000 +0000")
	boxAt(t, of, "b-newer", "1700000000 +0000")
	boxAt(t, of, "c-future", "4102444800 +0000")
	boxAt(t, of, "d-negative", "-5 +0000") // git prints it wrapped, near 2^64
	boxAt(t, of, "e-overflow", "99999999999999999999 +0000")
	boxAt(t, of, "f-junk", "yesterday")
	boxAt(t, of, "g-same", "1700000000 +0000")
	got, err := ListBoxBranches(context.Background(), g, of, 50, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range got.Ahead {
		names = append(names, b.Name)
	}
	want := []string{"c-future", "d-negative", "b-newer", "g-same", "a-old", "e-overflow", "f-junk"}
	if !slices.Equal(names, want) {
		t.Fatalf("order = %q, want %q", names, want)
	}
	end := time.Now().Unix()
	for _, b := range got.Ahead {
		switch b.Name {
		case "c-future", "d-negative":
			if b.When < start || b.When > end {
				t.Errorf("%s: When = %d, want now (%d..%d)", b.Name, b.When, start, end)
			}
		case "e-overflow", "f-junk":
			if b.When != 0 {
				t.Errorf("%s: When = %d, want 0 (unknown)", b.Name, b.When)
			}
		}
	}
	for _, c := range callsWith(g, "for-each-ref") {
		for _, a := range c.args {
			if strings.HasPrefix(a, "--sort") {
				t.Fatalf("git sorts by a date the box wrote: %v", c.args)
			}
		}
	}
}

func TestBoxDate(t *testing.T) {
	t.Parallel()
	const now = 1_700_000_000
	for s, want := range map[string]int64{
		"": 0, "0": 0, "junk": 0, "-5": 0, "12x": 0, "1699999999": 1_699_999_999, "1700000000": now, "1700000001": now,
		"9223372036854775808": now, "18446744073709551611": now, "99999999999999999999999": now,
	} {
		if got := boxDate(s, now); got != want {
			t.Errorf("boxDate(%q) = %d, want %d", s, got, want)
		}
	}
}

// Only the newest get a count, and the count is of the listed tip.
func TestListBoxBranchesCountsOnlyTheNewestByTip(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	boxAt(t, of, "a-oldest", "1000000000 +0000")
	mid := boxAt(t, of, "b-mid", "1100000000 +0000")
	top := boxAt(t, of, "c-new", "1200000000 +0000")
	got, err := ListBoxBranches(context.Background(), g, of, 50, 50, 2)
	if err != nil || len(got.Ahead) != 3 {
		t.Fatalf("got %+v, %v", got, err)
	}
	for i, want := range []BoxBranch{
		{Name: "c-new", Tip: top, Ahead: 1, When: 1200000000, Counted: true},
		{Name: "b-mid", Tip: mid, Ahead: 1, When: 1100000000, Counted: true},
		{Name: "a-oldest", Tip: got.Ahead[2].Tip, When: 1000000000},
	} {
		if got.Ahead[i] != want {
			t.Errorf("Ahead[%d] = %+v, want %+v", i, got.Ahead[i], want)
		}
	}
	rl := callsWith(g, "rev-list")
	base := ofRev(t, of, "main")
	if len(rl) != 2 || rl[0].args[len(rl[0].args)-1] != base+".."+top || rl[1].args[len(rl[1].args)-1] != base+".."+mid {
		t.Fatalf("rev-list calls = %+v; want the two newest, by id", rl)
	}
}

func TestListBoxBranchesPast500(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	tip := boxAt(t, of, "b000", "1000000000 +0000")
	var in strings.Builder
	for i := 1; i <= 500; i++ {
		fmt.Fprintf(&in, "create refs/heads/box/b%03d %s\n", i, tip)
	}
	gitIn(t, of, in.String(), "update-ref", "--stdin")
	boxAt(t, of, "z-newest", "1700000000 +0000") // last by name
	got, err := ListBoxBranches(context.Background(), g, of, 500, 500, 0)
	if err != nil || len(got.Ahead) != 500 || got.Ahead[0].Name != "z-newest" || !got.CutAhead || got.CutMerged {
		t.Fatalf("%d ahead, cut=%v, err=%v; want 500 and cut", len(got.Ahead), got.CutAhead, err)
	}
}

// countGit counts the rev-list calls of a list, and fails or stalls them.
type countGit struct {
	Git
	calls int
	fail  error
	stall bool
}

func (g *countGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if gitSub(args) == "rev-list" {
		g.calls++
		if g.stall {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if g.fail != nil {
			return nil, g.fail
		}
	}
	return g.Git.Run(ctx, dir, env, args...)
}

// countRepo has two box branches one commit ahead of main.
func countRepo(t *testing.T) string {
	t.Helper()
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	for _, b := range []string{"a", "b"} {
		fixtureGit(t, of, "checkout", "-q", "-b", "box/"+b, "main")
		fixtureGit(t, of, "commit", "-q", "--allow-empty", "-m", b)
	}
	fixtureGit(t, of, "checkout", "-q", "main")
	return of
}

func countsOf(t *testing.T, g Git, of string) []string {
	t.Helper()
	list, err := ListBoxBranches(context.Background(), g, of, 50, 50, 50)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, b := range list.Ahead {
		out = append(out, fmt.Sprintf("%s:%d:%v", b.Name, b.Ahead, b.Counted))
	}
	slices.Sort(out)
	return out
}

// A count that cannot be made leaves its row without a number; the box chooses
// what is counted, so it must never take the list with it.
func TestListBoxBranchesCountsAreBestEffort(t *testing.T) {
	want := []string{"a:0:false", "b:0:false"}
	t.Run("fails", func(t *testing.T) {
		g := &countGit{Git: newRec(t), fail: errors.New("boom")}
		if got := countsOf(t, g, countRepo(t)); !slices.Equal(got, want) {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("stalls", func(t *testing.T) {
		defer func(d time.Duration) { boxCountBudget = d }(boxCountBudget)
		boxCountBudget = 100 * time.Millisecond
		g := &countGit{Git: newRec(t), stall: true}
		// One budget for the whole list, not one for each branch.
		if got := countsOf(t, g, countRepo(t)); !slices.Equal(got, want) || g.calls != 1 {
			t.Fatalf("got %v after %d counts", got, g.calls)
		}
	})
}

// The page polls: a count of the same commits is made once.
func TestListBoxBranchesKeepsCounts(t *testing.T) {
	of := countRepo(t)
	g := &countGit{Git: newRec(t), fail: errors.New("boom")}
	countsOf(t, g, of)
	g.fail = nil // a failed count is not kept
	want := []string{"a:1:true", "b:1:true"}
	if got := countsOf(t, g, of); !slices.Equal(got, want) || g.calls != 4 {
		t.Fatalf("got %v after %d counts", got, g.calls)
	}
	if got := countsOf(t, g, of); !slices.Equal(got, want) || g.calls != 4 {
		t.Fatalf("the second list: %v after %d counts", got, g.calls)
	}
	// Another base is another count.
	fixtureGit(t, of, "commit", "-q", "--allow-empty", "-m", "on main")
	if got := countsOf(t, g, of); !slices.Equal(got, want) || g.calls != 6 {
		t.Fatalf("a moved base: %v after %d counts", got, g.calls)
	}
}

func TestCountCacheIsBounded(t *testing.T) {
	var c countCache
	for i := range maxCountCache + 10 {
		c.put(countKey{tip: strconv.Itoa(i)}, i)
	}
	if n := len(c.m); n > maxCountCache {
		t.Fatalf("%d entries", n)
	}
}

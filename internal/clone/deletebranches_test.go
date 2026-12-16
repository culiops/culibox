package clone

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// deleteRepo is a repo on main with box/m (merged), box/s (the same change as a
// commit on main, cherry-picked, so not merged) and box/w (waiting).
func deleteRepo(t *testing.T) string {
	t.Helper()
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	fixtureGit(t, of, "branch", "box/m")
	fixtureGit(t, of, "checkout", "-q", "-b", "box/s")
	commitIn(t, of, "s-file")
	fixtureGit(t, of, "checkout", "-q", "-b", "box/w", "main")
	commitIn(t, of, "w-file")
	fixtureGit(t, of, "checkout", "-q", "main")
	commitIn(t, of, "main-extra") // a different parent, so the cherry-pick is a new commit id
	fixtureGit(t, of, "cherry-pick", "box/s")
	return of
}

func wantOf(t *testing.T, of string, names ...string) []BoxBranch {
	t.Helper()
	var w []BoxBranch
	for _, n := range names {
		w = append(w, BoxBranch{Name: n, Tip: ofRev(t, of, "box/"+n)})
	}
	return w
}

func refExists(t *testing.T, of, ref string) bool {
	t.Helper()
	g := newRec(t)
	_, err := g.Run(context.Background(), of, CleanEnv(), "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

func baseOf(t *testing.T, of string) string { return ofRev(t, of, "main") }

func keptMap(r DeleteResult) map[string]string {
	m := map[string]string{}
	for _, k := range r.Kept {
		m[k.Branch] = k.Why
	}
	return m
}

func TestDeleteMergedDeletesOnlyMerged(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := deleteRepo(t)
	var seen []BoxBranch
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), wantOf(t, of, "m", "s", "w"),
		func(del []BoxBranch) error { seen = del; return nil })
	if err != nil || !slices.Equal(res.Deleted, []string{"m"}) {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	k := keptMap(res)
	if len(k) != 2 || k["s"] != "not merged into main" || k["w"] != "not merged into main" {
		t.Fatalf("kept = %+v", res.Kept)
	}
	if len(seen) != 1 || seen[0].Name != "m" {
		t.Fatalf("before saw %+v", seen)
	}
	if refExists(t, of, "refs/heads/box/m") || !refExists(t, of, "refs/heads/box/s") || !refExists(t, of, "refs/heads/box/w") || !refExists(t, of, "refs/heads/main") {
		t.Fatal("wrong refs left")
	}
	for _, c := range g.calls {
		// Every call that reads a commit sees no replace refs; the worktree list reads none.
		wantEnv := CleanEnv()
		if slices.Contains(c.args, "worktree") {
			wantEnv = CleanEnv()
		}
		if c.dir != of || !slices.Equal(c.env, wantEnv) || !slices.Equal(c.args[:len(hardenFlags)], hardenFlags) {
			t.Fatalf("a call not hardened or not free of replace refs: %+v", c)
		}
	}
}

func TestDeleteMergedKeepsMovedAndCheckedOut(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	for _, b := range []string{"a", "b", "c", "d"} {
		fixtureGit(t, of, "branch", "box/"+b)
	}
	want := wantOf(t, of, "a", "b", "c", "d")
	// a: moved (still merged, new commit on main side is irrelevant: tip differs)
	fixtureGit(t, of, "checkout", "-q", "box/a")
	commitIn(t, of, "a-more")
	fixtureGit(t, of, "checkout", "-q", "main")
	fixtureGit(t, of, "merge", "-q", "--ff-only", "box/a")
	// b: checked out in a linked worktree
	fixtureGit(t, of, "worktree", "add", "-q", t.TempDir()+"/wt", "box/b")
	// c: deleted by someone else
	fixtureGit(t, of, "branch", "-D", "box/c")
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), want, func([]BoxBranch) error { return nil })
	if err != nil || !slices.Equal(res.Deleted, []string{"d"}) {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	k := keptMap(res)
	if k["a"] != "moved" || k["b"] != "checked out" || k["c"] != "moved" || len(k) != 3 {
		t.Fatalf("kept = %+v", res.Kept)
	}
	if !refExists(t, of, "refs/heads/box/a") || !refExists(t, of, "refs/heads/box/b") || refExists(t, of, "refs/heads/box/d") {
		t.Fatal("wrong refs left")
	}
}

func TestDeleteMergedBeforeErrorDeletesNothing(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := deleteRepo(t)
	boom := errors.New("no audit")
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), wantOf(t, of, "m"),
		func([]BoxBranch) error { return boom })
	if !errors.Is(err, boom) || len(res.Deleted) != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if !refExists(t, of, "refs/heads/box/m") {
		t.Fatal("deleted although before failed")
	}
	// The -c pairs of hardenFlags sit before the subcommand,
	// so the call is found by its word, not by its position.
	n := 0
	for _, c := range g.calls {
		if slices.Contains(c.args, "update-ref") {
			n++
		}
	}
	if n != 0 {
		t.Fatalf("update-ref ran %d times", n)
	}
}

// movesOnTxn moves a ref right before the first update-ref --stdin call.
type movesOnTxn struct {
	*recGit
	t     *testing.T
	of    string
	moved bool
}

func (m *movesOnTxn) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	if !m.moved && slices.Contains(args, "update-ref") {
		m.moved = true
		fixtureGit(m.t, m.of, "checkout", "-q", "box/m2")
		commitIn(m.t, m.of, "late")
		fixtureGit(m.t, m.of, "checkout", "-q", "main")
	}
	return m.recGit.RunStdin(ctx, dir, env, stdin, args...)
}

func TestDeleteMergedTransactionIsAllOrNothing(t *testing.T) {
	t.Parallel()
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	fixtureGit(t, of, "branch", "box/m1")
	fixtureGit(t, of, "branch", "box/m2")
	g := &movesOnTxn{recGit: newRec(t), t: t, of: of}
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), wantOf(t, of, "m1", "m2"), func([]BoxBranch) error { return nil })
	if !errors.Is(err, ErrBranchesMoved) || len(res.Deleted) != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if !g.moved || !refExists(t, of, "refs/heads/box/m1") || !refExists(t, of, "refs/heads/box/m2") {
		t.Fatalf("moved=%v: a ref is gone", g.moved)
	}
}

func TestDeleteMergedBaseMoved(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	fixtureGit(t, of, "branch", "box/m")
	want := wantOf(t, of, "m")
	old := baseOf(t, of)
	commitIn(t, of, "later")
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), want, func([]BoxBranch) error { return nil })
	if err != nil || !slices.Equal(res.Deleted, []string{"m"}) {
		t.Fatalf("main gained commits: res=%+v err=%v", res, err)
	}
	// main reset behind the tip: the branch is no longer merged
	fixtureGit(t, of, "branch", "box/n")
	want = wantOf(t, of, "n")
	fixtureGit(t, of, "update-ref", "refs/heads/main", old)
	res, err = DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), want, func([]BoxBranch) error { return nil })
	if err != nil || len(res.Deleted) != 0 || keptMap(res)["n"] != "not merged into main" {
		t.Fatalf("main reset: res=%+v err=%v", res, err)
	}
	if !refExists(t, of, "refs/heads/box/n") {
		t.Fatal("unmerged branch deleted")
	}
}

// movesBase resets main right before the transaction.
type movesBase struct {
	*recGit
	t     *testing.T
	of    string
	to    string
	moved bool
}

func (m *movesBase) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	if !m.moved && slices.Contains(args, "update-ref") {
		m.moved = true
		fixtureGit(m.t, m.of, "update-ref", "refs/heads/main", m.to)
	}
	return m.recGit.RunStdin(ctx, dir, env, stdin, args...)
}

func TestDeleteMergedBaseMovedDuringTransactionDeletesNothing(t *testing.T) {
	t.Parallel()
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	first := ofRev(t, of, "main~1")
	fixtureGit(t, of, "branch", "box/m")
	g := &movesBase{recGit: newRec(t), t: t, of: of, to: first}
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), wantOf(t, of, "m"), func([]BoxBranch) error { return nil })
	if !errors.Is(err, ErrBranchesMoved) || len(res.Deleted) != 0 || !refExists(t, of, "refs/heads/box/m") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestDeleteMergedTwiceSecondKeepsAll(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := deleteRepo(t)
	want := wantOf(t, of, "m")
	ok := func([]BoxBranch) error { return nil }
	if res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), want, ok); err != nil || len(res.Deleted) != 1 {
		t.Fatalf("first: %+v %v", res, err)
	}
	called := false
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), want, func([]BoxBranch) error { called = true; return nil })
	if err != nil || len(res.Deleted) != 0 || keptMap(res)["m"] != "moved" || called {
		t.Fatalf("second: %+v %v before=%v", res, err, called)
	}
}

func TestDeleteMergedNeverOutsideBox(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := deleteRepo(t)
	tip := baseOf(t, of)
	for _, name := range []string{"../main", "", "-x", "a b", "x\ny", "main..x"} {
		_, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", tip, []BoxBranch{{Name: name, Tip: tip}},
			func([]BoxBranch) error { t.Fatal("before ran"); return nil })
		if err == nil {
			t.Fatalf("name %q accepted", name)
		}
	}
	if _, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", tip, []BoxBranch{{Name: "m", Tip: "HEAD"}},
		func([]BoxBranch) error { t.Fatal("before ran"); return nil }); err == nil {
		t.Fatal("a tip that is not a commit id accepted")
	}
	if _, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", "refs/heads/main", wantOf(t, of, "m"),
		func([]BoxBranch) error { t.Fatal("before ran"); return nil }); err == nil {
		t.Fatal("a base sha that is not a commit id accepted")
	}
	if len(g.calls) != 0 {
		t.Fatalf("git ran before validation: %+v", g.calls)
	}
	if !refExists(t, of, "refs/heads/main") {
		t.Fatal("main gone")
	}
}

func TestDeleteMergedEmptyAndDuplicates(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := deleteRepo(t)
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), nil, func([]BoxBranch) error { t.Fatal("before ran"); return nil })
	if err != nil || len(res.Deleted) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	m := wantOf(t, of, "m")
	res, err = DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), append(m, m...), func([]BoxBranch) error { return nil })
	if err != nil || !slices.Equal(res.Deleted, []string{"m"}) {
		t.Fatalf("duplicates: %+v %v", res, err)
	}
}

func TestDeleteMergedUsesStdinNotArgv(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := deleteRepo(t)
	if _, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), wantOf(t, of, "m"), func([]BoxBranch) error { return nil }); err != nil {
		t.Fatal(err)
	}
	var ur []call
	for _, c := range g.calls {
		if slices.Contains(c.args, "update-ref") {
			ur = append(ur, c)
		}
	}
	if len(ur) != 1 || strings.Join(ur[0].args[len(hardenFlags):], " ") != "update-ref --no-deref --stdin" {
		t.Fatalf("update-ref calls = %+v", ur)
	}
}

// A box/ ref that is a symbolic ref is kept: update-ref's delete would follow it
// and remove the branch it points at (measured on git 2.39.5).
func TestDeleteMergedNeverFollowsASymref(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"feature", "main"} {
		g := newRec(t)
		of := makeOf(t, true)
		fixtureGit(t, of, "branch", "-M", "main")
		fixtureGit(t, of, "branch", "feature")
		fixtureGit(t, of, "branch", "box/m")
		fixtureGit(t, of, "symbolic-ref", "refs/heads/box/alias", "refs/heads/"+target)
		mainTip := baseOf(t, of)
		want := append(wantOf(t, of, "m"), BoxBranch{Name: "alias", Tip: ofRev(t, of, target)})
		res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", mainTip, want, func(del []BoxBranch) error {
			if len(del) != 1 || del[0].Name != "m" {
				t.Fatalf("before saw %+v", del)
			}
			return nil
		})
		if err != nil || !slices.Equal(res.Deleted, []string{"m"}) || keptMap(res)["alias"] != "not a plain branch" {
			t.Fatalf("%s: res=%+v err=%v", target, res, err)
		}
		if !refExists(t, of, "refs/heads/"+target) || !refExists(t, of, "refs/heads/box/alias") || refExists(t, of, "refs/heads/box/m") {
			t.Fatalf("%s: a symref or its target was deleted", target)
		}
		// Only the symref is asked for: nothing is deleted at all.
		res, err = DeleteMergedBoxBranches(context.Background(), g, of, "main", mainTip, want[1:], func([]BoxBranch) error { t.Fatal("before ran"); return nil })
		if err != nil || len(res.Deleted) != 0 || !refExists(t, of, "refs/heads/"+target) {
			t.Fatalf("%s: res=%+v err=%v", target, res, err)
		}
	}
}

// Even if a symref got past the list (it moved there after the check), the
// transaction does not follow it.
func TestDeleteTransactionUsesNoDeref(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	fixtureGit(t, of, "branch", "feature")
	fixtureGit(t, of, "branch", "box/m")
	tip := ofRev(t, of, "feature")
	fixtureGit(t, of, "symbolic-ref", "refs/heads/box/alias", "refs/heads/feature")
	_, err := g.RunStdin(context.Background(), of, CleanEnv(), strings.NewReader("start\ndelete refs/heads/box/alias "+tip+"\nprepare\ncommit\n"),
		hardened("update-ref", "--no-deref", "--stdin")...)
	if !refExists(t, of, "refs/heads/feature") {
		t.Fatalf("--no-deref still deleted the target (err=%v)", err)
	}
}

func TestDeleteMergedFinishesWhenTheRequestIsCancelled(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := deleteRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	res, err := DeleteMergedBoxBranches(ctx, g, of, "main", baseOf(t, of), wantOf(t, of, "m"), func([]BoxBranch) error { cancel(); return nil })
	if err != nil || !slices.Equal(res.Deleted, []string{"m"}) || refExists(t, of, "refs/heads/box/m") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// failsAfterTxn runs the transaction for real and then reports a failure, as a
// git that died after the commit would.
type failsAfterTxn struct{ *recGit }

func (f failsAfterTxn) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	out, err := f.recGit.RunStdin(ctx, dir, env, stdin, args...)
	if err == nil && slices.Contains(args, "update-ref") {
		return out, errors.New("git update-ref: died after commit")
	}
	return out, err
}

func TestDeleteMergedFailureAfterDeleteIsUnconfirmedNotNothingDeleted(t *testing.T) {
	t.Parallel()
	of := deleteRepo(t)
	g := failsAfterTxn{newRec(t)}
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), wantOf(t, of, "m"), func([]BoxBranch) error { return nil })
	if !errors.Is(err, ErrDeleteUnconfirmed) || errors.Is(err, ErrBranchesMoved) || len(res.Deleted) != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// failsBeforeTxn fails the transaction without running it.
type failsBeforeTxn struct{ *recGit }

func (f failsBeforeTxn) RunStdin(context.Context, string, []string, io.Reader, ...string) ([]byte, error) {
	return nil, errors.New("git update-ref: cannot lock")
}

func TestDeleteMergedFailureWithRefsIntactIsPlain(t *testing.T) {
	t.Parallel()
	of := deleteRepo(t)
	g := failsBeforeTxn{newRec(t)}
	_, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), wantOf(t, of, "m"), func([]BoxBranch) error { return nil })
	if err == nil || errors.Is(err, ErrDeleteUnconfirmed) || errors.Is(err, ErrBranchesMoved) || !refExists(t, of, "refs/heads/box/m") {
		t.Fatalf("err=%v", err)
	}
}

// A refs/replace entry that gives main's tip the unmerged box tip as a parent
// must not make the branch read as merged (measured on git 2.39.5:
// for-each-ref --merged follows the replacement of the commit it walks from).
func TestDeleteMergedIgnoresReplaceRefs(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := deleteRepo(t)
	w := wantOf(t, of, "w")
	base := baseOf(t, of)
	g2, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	fake, err := g2.Run(context.Background(), of, append(CleanEnv(), "GIT_AUTHOR_NAME=F", "GIT_AUTHOR_EMAIL=f@x", "GIT_COMMITTER_NAME=F", "GIT_COMMITTER_EMAIL=f@x"),
		"commit-tree", "-p", w[0].Tip, "-m", "fake", base+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, of, "replace", base, strings.TrimSpace(string(fake)))
	// The repo's own core.useReplaceRefs=true beats GIT_NO_REPLACE_OBJECTS on
	// git before 2.42 (measured on 2.39.5, #422 review): only a command-line
	// -c core.useReplaceRefs=false turns it off there.
	fixtureGit(t, of, "config", "core.useReplaceRefs", "true")
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), w, func([]BoxBranch) error {
		t.Fatal("before ran: the branch was taken for merged")
		return nil
	})
	if err != nil || len(res.Deleted) != 0 || keptMap(res)["w"] != "not merged into main" || !refExists(t, of, "refs/heads/box/w") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// A refs/heads/box (or refs/heads, or a folder under box/) that is a link
// makes `delete refs/heads/box/feature` remove refs/heads/feature: the whole
// request is refused, nothing is audited or deleted.
func TestDeleteMergedRefusesLinkedRefsFolders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, link, target string }{
		{"box", "refs/heads/box", "."},
		{"heads", "refs/heads", "heads.real"},
		{"subfolder", "refs/heads/box/team", ".."},
		{"logs box", "logs/refs/heads/box", "."},
		{"logs heads", "logs/refs/heads", "heads.real"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRec(t)
			of := makeOf(t, true)
			fixtureGit(t, of, "branch", "-M", "main")
			fixtureGit(t, of, "branch", "feature")
			fixtureGit(t, of, "branch", "box/feature")
			fixtureGit(t, of, "branch", "box/m")
			want := wantOf(t, of, "feature", "m")
			tip := ofRev(t, of, "main")
			fixtureGit(t, of, "pack-refs", "--all")
			// Loose files again, then the link in place of the folder.
			fixtureGit(t, of, "update-ref", "refs/heads/feature", tip)
			link := filepath.Join(of, ".git", filepath.FromSlash(tc.link))
			if tc.name == "heads" || tc.name == "logs heads" {
				// git still works through this one: the folder moved, a link in its place.
				if err := os.Rename(link, filepath.Join(filepath.Dir(link), tc.target)); err != nil {
					t.Fatal(err)
				}
			} else if err := os.RemoveAll(link); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.target, link); err != nil {
				t.Fatal(err)
			}
			if tc.name == "subfolder" {
				want = append(want, BoxBranch{Name: "team/x", Tip: tip})
			}
			before := false
			res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", tip, want, func([]BoxBranch) error { before = true; return nil })
			if !errors.Is(err, ErrBoxRefsLinked) || before || len(res.Deleted) != 0 {
				t.Fatalf("res=%+v err=%v before=%v", res, err, before)
			}
			if !refExists(t, of, "refs/heads/feature") {
				t.Fatal("refs/heads/feature was removed through the link")
			}
		})
	}
}

// recordsCtx remembers the deadline of the read-only calls that follow a
// failed transaction; it fails the transaction without running it.
type recordsCtx struct {
	*recGit
	txDeadline time.Time
	reread     []time.Time
	failBase   bool
}

func (r *recordsCtx) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	r.txDeadline, _ = ctx.Deadline()
	return nil, errors.New("git update-ref: cannot lock")
}

func (r *recordsCtx) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if !r.txDeadline.IsZero() {
		dl, _ := ctx.Deadline()
		r.reread = append(r.reread, dl)
		if r.failBase && slices.Contains(args, "rev-parse") {
			return nil, errors.New("git rev-parse: injected")
		}
	}
	return r.recGit.Run(ctx, dir, env, args...)
}

// The read after a failed transaction has its own bound, not what is left of
// the transaction's 10 s.
func TestDeleteMergedRereadHasItsOwnBound(t *testing.T) {
	of := deleteRepo(t)
	g := &recordsCtx{recGit: newRec(t)}
	_, _ = DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), wantOf(t, of, "m"), func([]BoxBranch) error { return nil })
	if len(g.reread) == 0 {
		t.Fatal("no read after the failed transaction")
	}
	for _, dl := range g.reread {
		if dl.IsZero() || dl.Equal(g.txDeadline) || time.Until(dl) > deleteRereadTimeout || time.Until(dl) < deleteRereadTimeout-4*time.Second {
			t.Fatalf("re-read deadline %v (transaction's %v): want about %v from now, its own", dl, g.txDeadline, deleteRereadTimeout)
		}
	}
}

// A base that cannot be read again after the failure is a failure, not "moved".
func TestDeleteMergedUnreadableBaseAfterFailureIsNotMoved(t *testing.T) {
	t.Parallel()
	of := deleteRepo(t)
	g := &recordsCtx{recGit: newRec(t), failBase: true}
	_, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), wantOf(t, of, "m"), func([]BoxBranch) error { return nil })
	if err == nil || errors.Is(err, ErrBranchesMoved) || errors.Is(err, ErrDeleteUnconfirmed) {
		t.Fatalf("err = %v; want a plain failure", err)
	}
}

// info/grafts (which GIT_NO_REPLACE_OBJECTS does not turn off) giving main's tip
// the unmerged box tip as a parent must not make the branch read as merged.
func TestDeleteMergedIgnoresGrafts(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := deleteRepo(t)
	w := wantOf(t, of, "w")
	base := baseOf(t, of)
	parent := ofRev(t, of, "main^")
	graft := filepath.Join(of, ".git", "info", "grafts")
	if err := os.MkdirAll(filepath.Dir(graft), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(graft, []byte(base+" "+parent+" "+w[0].Tip+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Control: git's own merged filter is fooled by the graft.
	eg, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	out, err := eg.Run(context.Background(), of, CleanEnv(), "for-each-ref", "--merged="+base, "--format=%(refname)", "refs/heads/box/w")
	if err != nil || !strings.Contains(string(out), "refs/heads/box/w") {
		t.Skipf("this git does not honour info/grafts (%q, %v); nothing to defend", out, err)
	}
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", base, w, func([]BoxBranch) error {
		t.Fatal("before ran: the branch was taken for merged")
		return nil
	})
	if err != nil || len(res.Deleted) != 0 || keptMap(res)["w"] != "not merged into main" || !refExists(t, of, "refs/heads/box/w") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// A planted commit-graph with a false parent reads like a graft: the delete
// path, like every host call since #422, reads commits without it.
func TestDeleteHardenedTurnsOffCommitGraph(t *testing.T) {
	t.Parallel()
	a := hardened("for-each-ref")
	if !slices.Equal(a[:len(hardenFlags)], hardenFlags) || !strings.Contains(strings.Join(hardenFlags, " "), "-c core.commitGraph=false") {
		t.Fatalf("args = %v", a)
	}
	if !slices.Contains(CleanEnv(), "GIT_GRAFT_FILE=/nonexistent/grafts") || !slices.Contains(CleanEnv(), "GIT_NO_REPLACE_OBJECTS=1") {
		t.Fatalf("env = %v", CleanEnv())
	}
}

// The reftable backend keeps refs/heads as a regular file: lstat of
// refs/heads/box is ENOTDIR, which is not a link and not an error. A link
// to refs (a git-new-workdir checkout) is not a refusal either.
func TestRefsFoldersLinkedReftableAndSharedRefs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "refs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "refs", "heads"), []byte("ref: refs/heads/.invalid\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	list := []BoxBranch{{Name: "a/b", Tip: strings.Repeat("a", 40)}}
	if err := refsFoldersLinked(dir, list); err != nil {
		t.Fatalf("refs/heads as a file: %v", err)
	}
	shared := t.TempDir()
	if err := os.MkdirAll(filepath.Join(shared, "refs", "heads"), 0o755); err != nil {
		t.Fatal(err)
	}
	wd := t.TempDir()
	if err := os.Symlink(filepath.Join(shared, "refs"), filepath.Join(wd, "refs")); err != nil {
		t.Fatal(err)
	}
	if err := refsFoldersLinked(wd, list); err != nil {
		t.Fatalf("a linked refs: %v", err)
	}
}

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

// discard runs DiscardBoxBranch for box/<name> at its tip now and says how often
// the audit hook ran.
func discard(t *testing.T, g StdinGit, dd, of, name string) (kept string, err error, audited int) {
	t.Helper()
	kept, err = DiscardBoxBranch(context.Background(), g, dd, of, "main", baseOf(t, of), wantOf(t, of, name)[0],
		func() error { audited++; return nil })
	return kept, err, audited
}

func TestDiscardDeletesAnUnmergedBranchAndRemembersIt(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of, dd := deleteRepo(t), t.TempDir()
	w := wantOf(t, of, "w")[0]
	// The bulk delete still says no to the very same branch.
	res, err := DeleteMergedBoxBranches(context.Background(), g, of, "main", baseOf(t, of), []BoxBranch{w}, func([]BoxBranch) error {
		t.Fatal("before ran")
		return nil
	})
	if err != nil || len(res.Deleted) != 0 || keptMap(res)["w"] != "not merged into main" {
		t.Fatalf("bulk: %+v %v", res, err)
	}
	if list, _ := ReadDeleted(dd, of); list != nil {
		t.Fatalf("the bulk delete wrote the list: %+v", list)
	}
	g.reset()
	start := time.Now()
	kept, err := DiscardBoxBranch(context.Background(), g, dd, of, "main", baseOf(t, of), w, func() error {
		if list, _ := ReadDeleted(dd, of); list != nil {
			t.Errorf("the entry was written before the audit row: %+v", list)
		}
		if !refExists(t, of, "refs/heads/box/w") {
			t.Error("the branch went before the audit row")
		}
		if _, ok, err := ReadImportRecord(dd, of); err != nil || !ok {
			t.Errorf("no import record at the audit row: %v %v", ok, err)
		}
		return nil
	})
	if kept != "" || err != nil || refExists(t, of, "refs/heads/box/w") {
		t.Fatalf("kept=%q err=%v", kept, err)
	}
	for _, ref := range []string{"main", "box/m", "box/s"} {
		if !refExists(t, of, "refs/heads/"+ref) {
			t.Errorf("%s went too", ref)
		}
	}
	list, err := ReadDeleted(dd, of)
	if err != nil || len(list) != 1 || list[0].Branch != "w" || list[0].Tip != w.Tip || list[0].At.Before(start) || len(list[0].Gone) != 0 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	// D4: the discarded commits are on record as the box's own.
	if rec, _, err := ReadImportRecord(dd, of); err != nil || !rec[w.Tip] {
		t.Errorf("the discarded tip is not in the import record (%v)", err)
	}
	for _, c := range g.calls {
		if c.dir != of || !slices.Equal(c.env, CleanEnv()) || !slices.Equal(c.args[:len(hardenFlags)], hardenFlags) {
			t.Fatalf("a call not hardened: %+v", c)
		}
	}
}

// The entry is on disk, with the list's lock held, when the ref goes.
type looksAtTxn struct {
	*recGit
	look func()
}

func (l looksAtTxn) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	if slices.Contains(args, "update-ref") {
		l.look()
	}
	return l.recGit.RunStdin(ctx, dir, env, stdin, args...)
}

func TestDiscardHoldsTheListOverTheDelete(t *testing.T) {
	t.Parallel()
	of, dd := deleteRepo(t), t.TempDir()
	looked := false
	g := looksAtTxn{newRec(t), func() {
		looked = true
		if got := deletedNames(t, dd, of); len(got) != 1 || !strings.HasPrefix(got[0], "w@") {
			t.Errorf("list at the transaction = %q", got)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancel()
		if l, err := lockDeleted(ctx, dd, of); err == nil {
			l.unlock()
			t.Error("the list's lock is free while the ref is deleted")
		}
	}}
	if kept, err, _ := discard(t, g, dd, of, "w"); kept != "" || err != nil || !looked {
		t.Fatalf("kept=%q err=%v looked=%v", kept, err, looked)
	}
	// And free afterwards.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	l, err := lockDeleted(ctx, dd, of)
	if err != nil {
		t.Fatal(err)
	}
	l.unlock()
}

// Every guard says no on its own: nothing is audited, listed or deleted.
func TestDiscardGuards(t *testing.T) {
	t.Parallel()
	linked := func(rel, target string) func(t *testing.T, of string, b *BoxBranch) {
		return func(t *testing.T, of string, b *BoxBranch) {
			fixtureGit(t, of, "pack-refs", "--all")
			link := filepath.Join(of, ".git", filepath.FromSlash(rel))
			if err := os.RemoveAll(link); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, of string, b *BoxBranch)
		kept  string
		is    error // the error, when it is a known one
		fails bool
		noGit bool // refused before any git ran
	}{
		{name: "moved", kept: "moved", setup: func(t *testing.T, of string, b *BoxBranch) {
			fixtureGit(t, of, "checkout", "-q", "box/w")
			commitIn(t, of, "more")
			fixtureGit(t, of, "checkout", "-q", "main")
		}},
		{name: "gone", kept: "moved", setup: func(t *testing.T, of string, b *BoxBranch) { fixtureGit(t, of, "branch", "-D", "box/w") }},
		{name: "checked out here", kept: "checked out", setup: func(t *testing.T, of string, b *BoxBranch) { fixtureGit(t, of, "checkout", "-q", "box/w") }},
		{name: "checked out in a worktree", kept: "checked out", setup: func(t *testing.T, of string, b *BoxBranch) {
			fixtureGit(t, of, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "box/w")
		}},
		// On a file system that ignores case HEAD can name the branch in
		// another spelling; the branch in use must still be kept.
		{name: "checked out under another case", kept: "checked out", setup: func(t *testing.T, of string, b *BoxBranch) {
			wt := filepath.Join(t.TempDir(), "wt")
			fixtureGit(t, of, "worktree", "add", "-q", "--detach", wt)
			fixtureGit(t, wt, "symbolic-ref", "HEAD", "refs/heads/box/W")
		}},
		{name: "symbolic ref", kept: "not a plain branch", setup: func(t *testing.T, of string, b *BoxBranch) {
			fixtureGit(t, of, "branch", "feature", "box/w")
			fixtureGit(t, of, "branch", "-D", "box/w")
			fixtureGit(t, of, "symbolic-ref", "refs/heads/box/w", "refs/heads/feature")
		}},
		{name: "linked refs folder", is: ErrBoxRefsLinked, fails: true, setup: linked("refs/heads/box", ".")},
		{name: "linked logs folder", is: ErrBoxRefsLinked, fails: true, setup: linked("logs/refs/heads/box", ".")},
		{name: "bad name", fails: true, noGit: true, setup: func(t *testing.T, of string, b *BoxBranch) { b.Name = "../main" }},
		{name: "option name", fails: true, noGit: true, setup: func(t *testing.T, of string, b *BoxBranch) { b.Name = "-d" }},
		{name: "no name", fails: true, noGit: true, setup: func(t *testing.T, of string, b *BoxBranch) { b.Name = "" }},
		{name: "bad tip", fails: true, noGit: true, setup: func(t *testing.T, of string, b *BoxBranch) { b.Tip = "HEAD" }},
		{name: "no tip", fails: true, noGit: true, setup: func(t *testing.T, of string, b *BoxBranch) { b.Tip = "" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			g := newRec(t)
			of, dd := deleteRepo(t), t.TempDir()
			b := wantOf(t, of, "w")[0]
			c.setup(t, of, &b)
			before := gitIn(t, of, "", "for-each-ref", "--format=%(refname) %(objectname)")
			kept, err := DiscardBoxBranch(context.Background(), g, dd, of, "main", baseOf(t, of), b, func() error {
				t.Error("audited")
				return nil
			})
			if kept != c.kept || (err != nil) != c.fails || (c.is != nil && !errors.Is(err, c.is)) {
				t.Fatalf("kept=%q err=%v", kept, err)
			}
			if after := gitIn(t, of, "", "for-each-ref", "--format=%(refname) %(objectname)"); after != before {
				t.Errorf("refs changed:\n%s\n->\n%s", before, after)
			}
			if list, err := ReadDeleted(dd, of); list != nil || err != nil {
				t.Errorf("list = %+v, %v; want none", list, err)
			}
			if c.noGit && len(g.calls) != 0 {
				t.Errorf("git ran for it: %+v", g.calls)
			}
		})
	}
	t.Run("bad base", func(t *testing.T) {
		g := newRec(t)
		of, dd := deleteRepo(t), t.TempDir()
		b := wantOf(t, of, "w")[0]
		for _, base := range [][2]string{{"../x", baseOf(t, of)}, {"main", "refs/heads/main"}} {
			if _, err := DiscardBoxBranch(context.Background(), g, dd, of, base[0], base[1], b, func() error { t.Error("audited"); return nil }); err == nil || len(g.calls) != 0 {
				t.Errorf("base %q: err=%v, %d git calls", base, err, len(g.calls))
			}
		}
	})
}

// A tip that moves while the delete waits for the list's lock is seen: the
// checks run with the lock held.
func TestDiscardChecksAfterItHasTheLock(t *testing.T) {
	t.Parallel()
	of, dd := deleteRepo(t), t.TempDir()
	b := wantOf(t, of, "w")[0]
	base := baseOf(t, of)
	held, err := lockDeleted(context.Background(), dd, of)
	if err != nil {
		t.Fatal(err)
	}
	type out struct {
		kept string
		err  error
	}
	done := make(chan out, 1)
	g := newRec(t)
	go func() {
		k, err := DiscardBoxBranch(context.Background(), g, dd, of, "main", base, b, func() error { return nil })
		done <- out{k, err}
	}()
	time.Sleep(80 * time.Millisecond)
	fixtureGit(t, of, "checkout", "-q", "box/w")
	held.unlock()
	if o := <-done; o.kept != "checked out" || o.err != nil || !refExists(t, of, "refs/heads/box/w") {
		t.Fatalf("kept=%q err=%v", o.kept, o.err)
	}
}

func TestDiscardAuditErrorLeavesEverything(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of, dd := deleteRepo(t), t.TempDir()
	boom := errors.New("no audit")
	kept, err := DiscardBoxBranch(context.Background(), g, dd, of, "main", baseOf(t, of), wantOf(t, of, "w")[0], func() error { return boom })
	if kept != "" || !errors.Is(err, boom) || !refExists(t, of, "refs/heads/box/w") {
		t.Fatalf("kept=%q err=%v", kept, err)
	}
	if list, _ := ReadDeleted(dd, of); list != nil {
		t.Fatalf("list = %+v", list)
	}
	// No hook at all is no audit.
	if _, err := DiscardBoxBranch(context.Background(), g, dd, of, "main", baseOf(t, of), wantOf(t, of, "w")[0], nil); err == nil || !refExists(t, of, "refs/heads/box/w") {
		t.Fatalf("deleted without an audit hook: %v", err)
	}
}

func TestDiscardUnreadableRecordsDeleteNothing(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(t *testing.T, dd, of string){
		"list": func(t *testing.T, dd, of string) {
			putDeleted(t, dd, of, DeletedBranch{Branch: "z", Tip: shaN(1)})
			if err := os.WriteFile(deletedPath(t, dd, of), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"import record": func(t *testing.T, dd, of string) {
			if err := AppendImported(dd, of, []string{shaN(1)}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(importPath(t, dd, of), []byte("junk\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			of, dd := deleteRepo(t), t.TempDir()
			spoil(t, dd, of)
			kept, err, audited := discard(t, newRec(t), dd, of, "w")
			if err == nil || kept != "" || audited != 0 || !refExists(t, of, "refs/heads/box/w") {
				t.Fatalf("kept=%q err=%v audited=%d", kept, err, audited)
			}
		})
	}
}

// The entry cannot be written (its folder is read-only by then): nothing is deleted.
func TestDiscardEntryWriteErrorDeletesNothing(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	of, dd := deleteRepo(t), t.TempDir()
	dir := filepath.Join(dd, deletedListDir)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	kept, err := DiscardBoxBranch(context.Background(), newRec(t), dd, of, "main", baseOf(t, of), wantOf(t, of, "w")[0],
		func() error { return os.Chmod(dir, 0o500) })
	if err == nil || kept != "" || !refExists(t, of, "refs/heads/box/w") {
		t.Fatalf("kept=%q err=%v", kept, err)
	}
	if list, err := ReadDeleted(dd, of); list != nil || err != nil {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

// The transaction refused or failed and the ref is still there: the list is as
// it was, also the entry the cap had pushed out to make room.
func TestDiscardFailedTransactionTakesTheEntryBack(t *testing.T) {
	t.Parallel()
	t.Run("failed", func(t *testing.T) {
		of, dd := deleteRepo(t), t.TempDir()
		g := &failsTxnOnly{recGit: newRec(t)}
		kept, err, audited := discard(t, g, dd, of, "w")
		if err == nil || errors.Is(err, ErrDeleteUnconfirmed) || errors.Is(err, ErrBranchesMoved) || kept != "" || audited != 1 || !refExists(t, of, "refs/heads/box/w") {
			t.Fatalf("kept=%q err=%v audited=%d", kept, err, audited)
		}
		if list, err := ReadDeleted(dd, of); list != nil || err != nil {
			t.Fatalf("list = %+v, %v", list, err)
		}
	})
	t.Run("full list", func(t *testing.T) {
		of, dd := deleteRepo(t), t.TempDir()
		var es []DeletedBranch
		for i := 0; i < maxDeletedBranches; i++ {
			es = append(es, DeletedBranch{Branch: "old", Tip: shaN(i)})
		}
		putDeleted(t, dd, of, es...)
		if _, err, _ := discard(t, &failsTxnOnly{recGit: newRec(t)}, dd, of, "w"); err == nil {
			t.Fatal("no error")
		}
		list, err := ReadDeleted(dd, of)
		if err != nil || len(list) != maxDeletedBranches || list[0].Tip != shaN(0) {
			t.Fatalf("%d entries, %v; want the list as it was", len(list), err)
		}
	})
	t.Run("the branch moved", func(t *testing.T) {
		of, dd := deleteRepo(t), t.TempDir()
		tree := ofRev(t, of, "main^{tree}")
		newTip := gitIn(t, of, "", "-c", "user.name=F", "-c", "user.email=f@x", "commit-tree", "-m", "late", tree)
		g := looksAtTxn{newRec(t), func() { fixtureGit(t, of, "update-ref", "refs/heads/box/w", newTip) }}
		_, err, _ := discard(t, g, dd, of, "w")
		if !errors.Is(err, ErrBranchesMoved) || ofRev(t, of, "box/w") != newTip {
			t.Fatalf("err=%v", err)
		}
		if list, err := ReadDeleted(dd, of); list != nil || err != nil {
			t.Fatalf("list = %+v, %v", list, err)
		}
	})
	t.Run("the base moved", func(t *testing.T) {
		of, dd := deleteRepo(t), t.TempDir()
		first := ofRev(t, of, "main~1")
		g := &movesBase{recGit: newRec(t), t: t, of: of, to: first}
		_, err, _ := discard(t, g, dd, of, "w")
		if !errors.Is(err, ErrBranchesMoved) || !refExists(t, of, "refs/heads/box/w") {
			t.Fatalf("err=%v", err)
		}
		if list, err := ReadDeleted(dd, of); list != nil || err != nil {
			t.Fatalf("list = %+v, %v", list, err)
		}
	})
}

// failsTxnOnly fails the transaction without running it, and nothing else.
type failsTxnOnly struct{ *recGit }

func (f *failsTxnOnly) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	if slices.Contains(args, "update-ref") {
		return nil, errors.New("git update-ref: cannot lock")
	}
	return f.recGit.RunStdin(ctx, dir, env, stdin, args...)
}

// Nobody knows whether the ref went: the entry stays, or the work could come back
// from the box after a delete that did happen.
func TestDiscardUnconfirmedKeepsTheEntry(t *testing.T) {
	t.Parallel()
	of, dd := deleteRepo(t), t.TempDir()
	_, err, _ := discard(t, failsAfterTxn{newRec(t)}, dd, of, "w")
	if !errors.Is(err, ErrDeleteUnconfirmed) {
		t.Fatalf("err=%v", err)
	}
	if got := deletedNames(t, dd, of); len(got) != 1 || !strings.HasPrefix(got[0], "w@") {
		t.Fatalf("list = %q, want w kept", got)
	}
}

// A closed page (its context ends at the audit row) does not cut the delete short.
func TestDiscardFinishesWhenTheRequestIsCancelled(t *testing.T) {
	t.Parallel()
	of, dd := deleteRepo(t), t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	kept, err := DiscardBoxBranch(ctx, newRec(t), dd, of, "main", baseOf(t, of), wantOf(t, of, "w")[0], func() error { cancel(); return nil })
	if kept != "" || err != nil || refExists(t, of, "refs/heads/box/w") || len(deletedNames(t, dd, of)) != 1 {
		t.Fatalf("kept=%q err=%v", kept, err)
	}
}

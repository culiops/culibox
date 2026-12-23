package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/handback"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

// moveBeforeTxn runs move right before the delete's update-ref transaction.
type moveBeforeTxn struct {
	clone.ExecGit
	move func()
}

func (m moveBeforeTxn) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	if slices.Contains(args, "update-ref") {
		m.move()
	}
	return m.ExecGit.RunStdin(ctx, dir, env, stdin, args...)
}

// discardFix is newDeleteFix with a data dir: box/w holds the one commit no
// other branch has.
func discardFix(t *testing.T) *deleteFix {
	t.Helper()
	d := newDeleteFix(t)
	d.c.hooks.dataDir = t.TempDir()
	return d
}

func (d *deleteFix) w(t *testing.T) web.CameHomeDelete {
	return web.CameHomeDelete{Branch: "w", Tip: d.tip(t, "w")}
}

func (d *deleteFix) listed(t *testing.T) []clone.DeletedBranch {
	t.Helper()
	l, err := clone.ReadDeleted(d.c.hooks.dataDir, d.repo)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (d *deleteFix) discard(t *testing.T, b web.CameHomeDelete) error {
	t.Helper()
	return d.c.DiscardBranch(context.Background(), "cl", "web", b)
}

func refusedCode(err error) string {
	var r *web.CameHomeRefused
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

func TestCameHomeDiscardAuditsFirstAndRemembers(t *testing.T) {
	d := discardFix(t)
	w := d.w(t)
	d.c.hooks.audit = func(e broker.CredEvent) error {
		if !d.has(t, "w") || len(d.listed(t)) != 0 {
			t.Error("the row is written before anything changes")
		}
		d.audits = append(d.audits, e)
		return nil
	}
	if err := d.discard(t, w); err != nil {
		t.Fatal(err)
	}
	if d.has(t, "w") {
		t.Fatal("box/w is still there")
	}
	if l := d.listed(t); len(l) != 1 || l[0].Branch != "w" || l[0].Tip != w.Tip {
		t.Fatalf("list %+v", l)
	}
	want := []broker.CredEvent{{Action: "clone_discard_box_branch", Kind: "clone", Name: "cl", Actor: "web", Detail: w.Tip + " box/w " + d.repo}}
	if !slices.Equal(d.audits, want) {
		t.Fatalf("audits %+v", d.audits)
	}
}

func TestCameHomeDiscardNoAuditNothingDeleted(t *testing.T) {
	for name, sink := range map[string]func(broker.CredEvent) error{
		"no sink":    nil,
		"write fail": func(broker.CredEvent) error { return errors.New("disk full") },
	} {
		d := discardFix(t)
		d.c.hooks.audit = sink
		err := d.discard(t, d.w(t))
		if !errors.Is(err, web.ErrCameHomeAudit) || !d.has(t, "w") || len(d.listed(t)) != 0 {
			t.Errorf("%s: err %v, has %v, list %v", name, err, d.has(t, "w"), d.listed(t))
		}
	}
}

func TestCameHomeDiscardRefusals(t *testing.T) {
	for _, c := range []struct {
		name, code string
		set        func(t *testing.T, d *deleteFix, w *web.CameHomeDelete)
	}{
		{"moved", "moved", func(_ *testing.T, _ *deleteFix, w *web.CameHomeDelete) { w.Tip = tipA }},
		{"checked out", "checked-out", func(t *testing.T, d *deleteFix, _ *web.CameHomeDelete) { d.git(t, "checkout", "-q", "box/w") }},
		{"symref", "not-plain", func(t *testing.T, d *deleteFix, w *web.CameHomeDelete) {
			d.git(t, "symbolic-ref", "refs/heads/box/s", "refs/heads/box/w")
			w.Branch = "s"
		}},
		{"flagged, repo spelled through a link", "flagged", func(t *testing.T, d *deleteFix, _ *web.CameHomeDelete) {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(d.repo, link); err != nil {
				t.Fatal(err)
			}
			if _, err := d.c.flagged.store.Merge(handback.CloneKey(link, "w"),
				handback.Record{Kind: handback.KindClone, CloneOf: link, Branch: "box/w"}, time.Unix(1, 0),
				handback.Report{Flags: []handback.Flag{{Path: "a"}}}); err != nil {
				t.Fatal(err)
			}
		}},
		{"busy", "busy", func(_ *testing.T, d *deleteFix, _ *web.CameHomeDelete) { d.c.returning["cl"] = true }},
		{"busy with another copy", "busy", func(t *testing.T, d *deleteFix, _ *web.CameHomeDelete) {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(d.repo, link); err != nil {
				t.Fatal(err)
			}
			other := config.Clone{Of: link, Dir: t.TempDir(), Profile: "two"}
			d.c.hooks.clones = func() []config.Clone { return []config.Clone{d.cl, other} }
			d.c.returning["two"] = true
		}},
		{"clone lock held", "busy", func(t *testing.T, d *deleteFix, _ *web.CameHomeDelete) {
			release, ok := d.c.hooks.lockClone(context.Background(), cloneKey(d.cl.Dir))
			if !ok {
				t.Fatal("no lock")
			}
			t.Cleanup(release)
		}},
	} {
		d := discardFix(t)
		w := d.w(t)
		c.set(t, d, &w)
		err := d.discard(t, w)
		if refusedCode(err) != c.code || !strings.Contains(err.Error(), " ") {
			t.Errorf("%s: err = %v, want code %q", c.name, err, c.code)
		}
		if !d.has(t, "w") || len(d.listed(t)) != 0 || len(d.audits) != 0 {
			t.Errorf("%s: has %v, list %v, audits %v", c.name, d.has(t, "w"), d.listed(t), d.audits)
		}
	}
}

func TestCameHomeDiscardCannotRun(t *testing.T) {
	for name, set := range map[string]func(t *testing.T, d *deleteFix){
		"unreadable records": func(t *testing.T, d *deleteFix) {
			dir := d.c.flagged.store.Dir
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, strings.Repeat("a", 32)+".json"), []byte("{nope"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"no base": func(t *testing.T, d *deleteFix) { d.git(t, "branch", "-m", "main", "trunk") },
		"linked refs folder": func(t *testing.T, d *deleteFix) {
			box := filepath.Join(d.repo, ".git", "refs", "heads", "box")
			if err := os.Rename(box, box+"-real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("box-real", box); err != nil {
				t.Fatal(err)
			}
		},
		"box-owned": func(t *testing.T, d *deleteFix) {
			other := config.Clone{Of: t.TempDir(), Dir: d.repo, Profile: "other"}
			d.c.hooks.clones = func() []config.Clone { return []config.Clone{d.cl, other} }
		},
	} {
		d := discardFix(t)
		w := d.w(t)
		set(t, d)
		err := d.discard(t, w)
		var un *web.CameHomeUnavailable
		if !errors.As(err, &un) || len(d.audits) != 0 || len(d.listed(t)) != 0 {
			t.Errorf("%s: err %v, audits %v", name, err, d.audits)
		}
	}
}

func TestCameHomeDiscardUnreadableListDeletesNothing(t *testing.T) {
	d := discardFix(t)
	key, _ := clone.CopyKey(d.repo)
	dir := filepath.Join(d.c.hooks.dataDir, "clone-deleted")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, key+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.discard(t, d.w(t)); err == nil || !d.has(t, "w") || len(d.audits) != 0 {
		t.Fatalf("err %v, has %v, audits %v", err, d.has(t, "w"), d.audits)
	}
}

func TestCameHomeDiscardFailedRows(t *testing.T) {
	d := discardFix(t)
	w := d.w(t)
	d.c.hooks.env.Git = moveBeforeTxn{ExecGit: clone.ExecGit{Bin: d.bin}, move: func() {
		d.git(t, "update-ref", "refs/heads/box/w", "refs/heads/main")
	}}
	err := d.discard(t, w)
	if refusedCode(err) != "moved" || len(d.listed(t)) != 0 {
		t.Fatalf("err %v, list %v", err, d.listed(t))
	}
	if len(d.audits) != 2 || d.audits[1].Action != "clone_discard_box_branch_failed" || d.audits[1].Detail != "nothing deleted: box/w: moved" {
		t.Fatalf("audits %+v", d.audits)
	}

	d = discardFix(t)
	d.c.hooks.env.Git = diesAfterTxn{clone.ExecGit{Bin: d.bin}}
	err = d.discard(t, d.w(t))
	var un *web.CameHomeUnavailable
	if !errors.As(err, &un) || un.Reason != clone.ErrDeleteUnconfirmed.Error() {
		t.Fatalf("err %v", err)
	}
	if len(d.audits) != 2 || d.audits[1].Detail != "not confirmed: box/w: check the repo" || len(d.listed(t)) != 1 {
		t.Fatalf("audits %+v, list %v", d.audits, d.listed(t))
	}
}

// bringFix is a deleteFix whose box/w was discarded.
func bringFix(t *testing.T) (*deleteFix, web.CameHomeDelete) {
	t.Helper()
	d := discardFix(t)
	w := d.w(t)
	if err := d.discard(t, w); err != nil {
		t.Fatal(err)
	}
	d.audits, d.order = nil, nil
	return d, w
}

func TestCameHomeBringBackOrder(t *testing.T) {
	d, w := bringFix(t)
	d.c.hooks.audit = func(e broker.CredEvent) error {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.audits = append(d.audits, e)
		return nil
	}
	got := make(chan session.ReturnOpts, 1)
	d.c.ret = func(_ context.Context, cl config.Clone, o session.ReturnOpts) session.ReturnSummary {
		// The entry stays: it goes only once the host has the work.
		if len(d.listed(t)) != 1 || cl.Profile != "cl" {
			t.Errorf("the run: list %v, copy %q", d.listed(t), cl.Profile)
		}
		got <- o
		return session.ReturnSummary{}
	}
	if err := d.c.BringBack("cl", "web", w); err != nil {
		t.Fatal(err)
	}
	o := <-got
	if o.Trigger != session.ReturnNowFastForward || !slices.Equal(o.BringBack, []clone.Asked{{Branch: "w", Tip: w.Tip}}) || o.Overwrite != nil || o.AllowOldHistory != nil || o.Actor != "web" {
		t.Fatalf("opts %+v", o)
	}
	want := []broker.CredEvent{{Action: "clone_bring_home", Kind: "clone", Name: "cl", Actor: "web", Detail: "back " + w.Tip[:12] + " box/w"}}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Equal(d.audits, want) {
		t.Fatalf("audits %+v", d.audits)
	}
}

func TestCameHomeBringBackChangesNothingWhenRefused(t *testing.T) {
	d, w := bringFix(t)
	var stale *web.CameHomeStale
	for _, b := range []web.CameHomeDelete{{Branch: "w", Tip: tipA}, {Branch: "x", Tip: w.Tip}} {
		err := d.c.BringBack("cl", "web", b)
		if !errors.As(err, &stale) || !strings.Contains(err.Error(), "deleted branches") {
			t.Fatalf("%+v: %v", b, err)
		}
	}
	if len(d.audits) != 0 || d.retCount() != 0 || len(d.listed(t)) != 1 || d.c.returning["cl"] {
		t.Fatalf("audits %v rets %d list %v", d.audits, d.retCount(), d.listed(t))
	}

	d.c.hooks.audit = func(broker.CredEvent) error { return errors.New("disk full") }
	if err := d.c.BringBack("cl", "web", w); err == nil || len(d.listed(t)) != 1 || d.retCount() != 0 || d.c.returning["cl"] {
		t.Fatalf("audit failure: %v", err)
	}
	d.c.hooks.audit = nil
	if err := d.c.BringBack("cl", "web", w); err == nil || len(d.listed(t)) != 1 || d.retCount() != 0 {
		t.Fatalf("no sink: %v", err)
	}
}

func TestCameHomeBringBackPicksACopyThatStillHoldsIt(t *testing.T) {
	d, w := bringFix(t)
	// Sorted by name the copies are: cl (the page's), nodir, two, zed.
	mk := func(name, dir string) config.Clone { return config.Clone{Of: d.repo, Dir: dir, Profile: name} }
	cls := []config.Clone{mk("zed", t.TempDir()), d.cl, mk("two", t.TempDir()), mk("nodir", filepath.Join(t.TempDir(), "no"))}
	d.c.hooks.clones = func() []config.Clone { return cls }
	gone := func() {
		e := clone.DeletedBranch{Branch: "w", Tip: w.Tip, At: time.Now()}
		k, _ := clone.CopyKey(d.cl.Dir)
		e.Gone = []string{k}
		writeDeletedList(t, d.c.hooks.dataDir, d.repo, e)
	}
	ran := make(chan string, 1)
	d.c.ret = func(_ context.Context, cl config.Clone, _ session.ReturnOpts) session.ReturnSummary {
		ran <- cl.Profile
		return session.ReturnSummary{}
	}
	wait := func(want string) {
		t.Helper()
		if got := <-ran; got != want {
			t.Fatalf("ran in %q, want %q", got, want)
		}
		waitFor(t, "the run to end", func() bool {
			d.c.mu.Lock()
			defer d.c.mu.Unlock()
			return len(d.c.returning) == 0
		})
	}
	// The page's copy has no folder: another copy of the repo is used.
	missing := d.cl
	missing.Dir = filepath.Join(t.TempDir(), "never made")
	cls[1] = missing
	if err := d.c.BringBack("cl", "web", w); err != nil {
		t.Fatal(err)
	}
	wait("two")
	cls[1] = mk("cl", missing.Dir)
	d.c.hooks.clones = func() []config.Clone { return []config.Clone{missing} }
	if err := d.c.BringBack("cl", "web", w); !errors.Is(err, web.ErrCameHomeNoCopy) || d.c.returning["cl"] {
		t.Fatalf("no copy anywhere: %v", err)
	}
	cls[1] = d.cl
	d.c.hooks.clones = func() []config.Clone { return cls }
	d.audits = nil
	// That press failed in two, which alone would send the next one elsewhere.
	clear(d.c.tried)

	gone()
	if err := d.c.BringBack("cl", "web", w); err != nil {
		t.Fatal(err)
	}
	wait("two")
	if d.audits[0].Name != "two" {
		t.Fatalf("audit names %q", d.audits[0].Name)
	}

	gone()
	d.c.returning["two"] = true
	if err := d.c.BringBack("cl", "web", w); err != nil {
		t.Fatal(err)
	}
	if got := <-ran; got != "zed" {
		t.Fatalf("with two busy ran in %q", got)
	}
	waitFor(t, "zed to end", func() bool {
		d.c.mu.Lock()
		defer d.c.mu.Unlock()
		return !d.c.returning["zed"] && !d.c.returning["cl"]
	})

	gone()
	d.c.mu.Lock()
	d.c.returning["zed"] = true
	d.c.mu.Unlock()
	if err := d.c.BringBack("cl", "web", w); !errors.Is(err, web.ErrCameHomeBusy) || len(d.listed(t)) != 1 {
		t.Fatalf("every holder busy: %v", err)
	}
	if d.c.returning["cl"] {
		t.Fatal("the page's copy stays marked busy")
	}
}

// The branch a person asked to have back reaches the clone package, and the
// request names every copy of the repo.
func TestCameHomeReturnRequestCarriesBringBackAndCopies(t *testing.T) {
	f := newCameHomeFix(t, "")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(f.of, link); err != nil {
		t.Fatal(err)
	}
	other := config.Clone{Of: link, Dir: "/copies/two", Profile: "two"}
	elsewhere := config.Clone{Of: t.TempDir(), Dir: "/copies/else", Profile: "e"}
	f.c.hooks.clones = func() []config.Clone { return []config.Clone{f.cl, other, elsewhere} }
	o := session.ReturnOpts{Trigger: session.ReturnNowFastForward, BringBack: []clone.Asked{{Branch: "w", Tip: tipA}}, Actor: "web"}
	r := f.c.hooks.returnRequest(f.cl, returnModeFor(f.cl, o), overridesOf(o))
	if !slices.Equal(r.BringBack, o.BringBack) || !slices.Equal(r.Copies, []string{f.cl.Dir, "/copies/two"}) {
		t.Fatalf("BringBack %v Copies %v", r.BringBack, r.Copies)
	}
	if r.Mode != clone.ReturnAuto {
		t.Fatalf("bring back is no override: mode %v", r.Mode)
	}
	o.Trigger = session.ReturnNow
	if r := f.c.hooks.returnRequest(f.cl, clone.ReturnForced, overridesOf(o)); r.BringBack != nil {
		t.Fatalf("only the page's press asks for a branch back: %v", r.BringBack)
	}
}

// bringBackRun presses Bring it back in profile with a return that does run,
// waits for it to end and gives the page's view.
func (d *deleteFix) bringBackRun(t *testing.T, profile string, w web.CameHomeDelete, run func() session.ReturnSummary) web.CameHomeView {
	t.Helper()
	d.c.ret = func(context.Context, config.Clone, session.ReturnOpts) session.ReturnSummary { return run() }
	if err := d.c.BringBack(profile, "web", w); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run to end", func() bool {
		d.c.mu.Lock()
		defer d.c.mu.Unlock()
		return len(d.c.returning) == 0
	})
	v, err := d.c.Branches(context.Background(), profile)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCameHomeBringBackThatDidNotComeSaysWhy(t *testing.T) {
	d, w := bringFix(t)
	for _, c := range []struct {
		name, skipped, says string
		sum                 session.ReturnSummary
	}{
		{"skipped", "in-use", "", session.ReturnSummary{Skipped: "in-use"}},
		{"failed", "", "docker is down", session.ReturnSummary{Error: "docker is down"}},
		{"refused", "", "box/w did not come home: unverified history", session.ReturnSummary{NotHome: []session.NotHomeBranch{
			{Branch: "other", Reason: clone.ReasonFailed}, {Branch: "w", Reason: clone.ReasonRefused, Detail: "unverified history"}}}},
		{"no detail", "", "box/w did not come home: the run ran out of time", session.ReturnSummary{NotHome: []session.NotHomeBranch{{Branch: "w", Reason: clone.ReasonDeferred}}}},
		// Not marked Gone: the copy may still have the work, so nothing says
		// it is lost.
		{"empty run", "", "box/w did not come home from cl's copy.", session.ReturnSummary{}},
		{"only others home", "", "box/w did not come home from cl's copy.", session.ReturnSummary{Home: []string{"box/m1"}}},
	} {
		v := d.bringBackRun(t, "cl", w, func() session.ReturnSummary { return c.sum })
		if len(d.listed(t)) != 1 || len(v.Deleted) != 1 {
			t.Fatalf("%s: the entry went: %v", c.name, d.listed(t))
		}
		if strings.Contains(c.says, ".") && v.Last != nil && v.Last.Error != c.says {
			t.Fatalf("%s: %q", c.name, v.Last.Error)
		}
		if v.Last == nil || v.Last.Back != "w" || v.Last.Skipped != c.skipped || !strings.HasPrefix(v.Last.Error, c.says) || (c.says == "") != (v.Last.Error == "") {
			t.Fatalf("%s: last %+v", c.name, v.Last)
		}
	}
	// It came: in the run's Home, or the host has the tip again.
	for name, run := range map[string]func() session.ReturnSummary{
		"in Home": func() session.ReturnSummary {
			d.git(t, "branch", "-f", "box/w", w.Tip)
			return session.ReturnSummary{Home: []string{"box/w"}}
		},
		"the host has the tip": func() session.ReturnSummary {
			d.git(t, "branch", "-f", "box/w", w.Tip)
			return session.ReturnSummary{}
		},
	} {
		d.c.last["cl"] = &web.CameHomeLast{Error: "old", Back: "w"}
		entry := d.listed(t)
		if v := d.bringBackRun(t, "cl", w, run); v.Last != nil {
			t.Fatalf("%s: last %+v", name, v.Last)
		}
		// The return's tidy does not always run (a cut listing, a lock it
		// could not get), so the press that saw the commit drops the entry.
		if l := d.listed(t); len(l) != 0 {
			t.Fatalf("%s: the entry stayed: %v", name, l)
		}
		writeDeletedList(t, d.c.hooks.dataDir, d.repo, entry...)
	}
}

// Inside another deleted branch: a failed run leaves its own entry, so the row
// and its button stay.
func TestCameHomeBringBackOfACoveredBranchKeepsItsEntry(t *testing.T) {
	d := discardFix(t)
	d.git(t, "branch", "box/part", "box/w")
	d.git(t, "checkout", "-q", "box/w")
	d.git(t, "commit", "-q", "--allow-empty", "-m", "more")
	d.git(t, "checkout", "-q", "main")
	part := web.CameHomeDelete{Branch: "part", Tip: d.tip(t, "part")}
	for _, b := range []web.CameHomeDelete{part, d.w(t)} {
		if err := d.discard(t, b); err != nil {
			t.Fatal(err)
		}
	}
	v := d.bringBackRun(t, "cl", part, func() session.ReturnSummary {
		return session.ReturnSummary{NotHome: []session.NotHomeBranch{{Branch: "part", Reason: clone.ReasonFailed}}}
	})
	if len(d.listed(t)) != 2 || v.Last == nil {
		t.Fatalf("list %v, last %+v", d.listed(t), v.Last)
	}
}

// The return marks a copy that does not have the work, so a second press picks
// the next one, and the first press's sentence goes. "Not in any copy" waits
// until every copy is marked.
func TestCameHomeBringBackSendsASecondPressToTheOtherCopy(t *testing.T) {
	d, w := bringFix(t)
	two := config.Clone{Of: d.repo, Dir: t.TempDir(), Profile: "two"}
	d.c.hooks.clones = func() []config.Clone { return []config.Clone{d.cl, two} }
	mark := func(dirs ...string) func() session.ReturnSummary {
		return func() session.ReturnSummary {
			e := d.listed(t)[0]
			for _, dir := range dirs {
				k, _ := clone.CopyKey(dir)
				e.Gone = append(e.Gone, k)
			}
			writeDeletedList(t, d.c.hooks.dataDir, d.repo, e)
			return session.ReturnSummary{}
		}
	}
	v := d.bringBackRun(t, "cl", w, mark(d.cl.Dir))
	want := "box/w is not in cl's copy any more. Press Bring it back again to try the other copy."
	if v.Last == nil || v.Last.Error != want {
		t.Fatalf("first: %+v", v.Last)
	}

	// The second press runs in two, which does not have it either.
	v = d.bringBackRun(t, "cl", w, mark(two.Dir))
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	if d.c.last["cl"] != nil || d.c.last["two"] == nil || d.c.last["two"].Error != "box/w is not in two's copy any more. The work is not in any copy." {
		t.Fatalf("second: cl %+v two %+v", d.c.last["cl"], d.c.last["two"])
	}
}

// A copy that did not bring it and is not marked (it holds a smaller branch of
// the work, or its listing was cut) still keeps the entry. The next presses go
// to the copies not tried yet, then start over.
func TestCameHomeBringBackTriesEveryCopyInTurn(t *testing.T) {
	d, w := bringFix(t)
	two := config.Clone{Of: d.repo, Dir: t.TempDir(), Profile: "two"}
	three := config.Clone{Of: d.repo, Dir: t.TempDir(), Profile: "three"}
	d.c.hooks.clones = func() []config.Clone { return []config.Clone{d.cl, two, three} }
	var ran []string
	d.c.ret = func(_ context.Context, cl config.Clone, _ session.ReturnOpts) session.ReturnSummary {
		ran = append(ran, cl.Profile)
		return session.ReturnSummary{}
	}
	says := []string{}
	for range 4 {
		pressAndWait(t, d, w.Tip)
		d.c.mu.Lock()
		last := d.c.last[ran[len(ran)-1]]
		d.c.mu.Unlock()
		says = append(says, last.Error)
	}
	// From cl's page: cl, then the others by name, then cl again.
	if want := []string{"cl", "three", "two", "cl"}; !slices.Equal(ran, want) {
		t.Fatalf("ran in %v, want %v", ran, want)
	}
	another := " Press Bring it back again to try another copy."
	want := []string{
		"box/w did not come home from cl's copy." + another,
		"box/w did not come home from three's copy." + another,
		"box/w did not come home from two's copy.",
		"box/w did not come home from cl's copy." + another,
	}
	if !slices.Equal(says, want) {
		t.Fatalf("said %q", says)
	}
}

// Only the listed commit counts. A copy that has the branch at an older commit
// brings that one home, or has already: the page says so, and does not keep
// silent over a row that stays.
func TestCameHomeBringBackOfAnOlderCommitSaysSo(t *testing.T) {
	d, w := bringFix(t)
	older := d.git(t, "rev-parse", "main")
	two := config.Clone{Of: d.repo, Dir: t.TempDir(), Profile: "two"}
	short := w.Tip[:7]
	last := func(v web.CameHomeView) string {
		if v.Last == nil {
			return ""
		}
		return v.Last.Error
	}
	came := func() session.ReturnSummary {
		d.git(t, "branch", "-f", "box/w", older)
		return session.ReturnSummary{Home: []string{"box/w"}}
	}
	already := func() session.ReturnSummary { return session.ReturnSummary{} }
	for name, run := range map[string]func() session.ReturnSummary{"came": came, "already": already} {
		if name == "already" {
			d.git(t, "branch", "-f", "box/w", older)
		}
		v := d.bringBackRun(t, "cl", w, run)
		if want := "box/w came home at another commit."; last(v) != want || v.Last.Back != "w" {
			t.Fatalf("%s: %q", name, last(v))
		}
		if len(d.listed(t)) != 1 {
			t.Fatalf("%s: the entry went", name)
		}
	}
	// The return marked the only copy: the deleted commit is nowhere.
	mark := func() session.ReturnSummary {
		e := d.listed(t)[0]
		k, _ := clone.CopyKey(d.cl.Dir)
		e.Gone = []string{k}
		writeDeletedList(t, d.c.hooks.dataDir, d.repo, e)
		return came()
	}
	marked := d.bringBackRun(t, "cl", w, mark)
	if want := "box/w came home at another commit. The deleted one (" + short + ") is not in any copy."; last(marked) != want {
		t.Fatalf("marked: %q", last(marked))
	}
	// Another copy may still have it.
	e := d.listed(t)[0]
	e.Gone = nil
	writeDeletedList(t, d.c.hooks.dataDir, d.repo, e)
	clear(d.c.tried)
	d.c.hooks.clones = func() []config.Clone { return []config.Clone{d.cl, two} }
	v := d.bringBackRun(t, "cl", w, mark)
	if want := "box/w came home at another commit. Press Bring it back again to try the other copy."; last(v) != want {
		t.Fatalf("other copy: %q", last(v))
	}
}

// What a bring-back said is about one deleted commit: the page drops it once
// that entry is gone or the host has the commit, so a later delete of the same
// branch does not inherit it.
func TestCameHomeBringBackNoteGoesWithItsEntry(t *testing.T) {
	d, w := bringFix(t)
	failed := func() session.ReturnSummary { return session.ReturnSummary{Error: "boom"} }
	view := func() web.CameHomeView {
		t.Helper()
		v, err := d.c.Branches(context.Background(), "cl")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := d.bringBackRun(t, "cl", w, failed); v.Last == nil {
		t.Fatal("no note")
	}
	entry := d.listed(t)[0]
	// The list cannot be read: the note stays.
	key, _ := clone.CopyKey(d.repo)
	file := filepath.Join(d.c.hooks.dataDir, "clone-deleted", key+".json")
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v := view(); v.Last == nil {
		t.Fatal("unreadable list: the note went")
	}
	// The entry went (a clone fetch), and the branch was deleted again at
	// another commit.
	other := entry
	other.Tip = tipA
	writeDeletedList(t, d.c.hooks.dataDir, d.repo, other)
	if v := view(); v.Last != nil {
		t.Fatalf("another entry's note: %+v", v.Last)
	}
	writeDeletedList(t, d.c.hooks.dataDir, d.repo, entry)
	if v := view(); v.Last == nil {
		t.Fatal("its own entry is back")
	}
	d.git(t, "branch", "-f", "box/w", w.Tip)
	if v := view(); v.Last != nil {
		t.Fatalf("the host has the commit: %+v", v.Last)
	}
}

// The run itself can drop the entry (no copy has the work). The row then goes,
// so the sentence has to stay to say why, until the branch is deleted again.
func TestCameHomeBringBackNoteOfARunThatDroppedTheEntry(t *testing.T) {
	d, w := bringFix(t)
	entry := d.listed(t)[0]
	v := d.bringBackRun(t, "cl", w, func() session.ReturnSummary {
		writeDeletedList(t, d.c.hooks.dataDir, d.repo)
		return session.ReturnSummary{}
	})
	if len(v.Deleted) != 0 || v.Last == nil || !strings.Contains(v.Last.Error, "not in any copy") {
		t.Fatalf("deleted %v, last %+v", v.Deleted, v.Last)
	}
	raw, _ := json.Marshal(v.Last)
	if strings.Contains(string(raw), w.Tip) {
		t.Errorf("the tip is on the wire: %s", raw)
	}
	entry.Tip = tipA
	writeDeletedList(t, d.c.hooks.dataDir, d.repo, entry)
	if v, _ := d.c.Branches(context.Background(), "cl"); v.Last != nil {
		t.Fatalf("after another delete: %+v", v.Last)
	}
}

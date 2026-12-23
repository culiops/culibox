package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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
		if len(d.listed(t)) != 1 {
			t.Error("the row is written before the entry goes")
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.audits = append(d.audits, e)
		return nil
	}
	got := make(chan session.ReturnOpts, 1)
	d.c.ret = func(_ context.Context, cl config.Clone, o session.ReturnOpts) session.ReturnSummary {
		if len(d.listed(t)) != 0 || cl.Profile != "cl" {
			t.Errorf("the run: list %v, copy %q", d.listed(t), cl.Profile)
		}
		got <- o
		return session.ReturnSummary{}
	}
	if err := d.c.BringBack("cl", "web", w); err != nil {
		t.Fatal(err)
	}
	o := <-got
	if o.Trigger != session.ReturnNowFastForward || !slices.Equal(o.BringBack, []string{"w"}) || o.Overwrite != nil || o.AllowOldHistory != nil || o.Actor != "web" {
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

func TestCameHomeBringBackDoesNotRunWhenTheEntryStays(t *testing.T) {
	d, w := bringFix(t)
	key, _ := clone.CopyKey(d.repo)
	lock, err := os.OpenFile(filepath.Join(d.c.hooks.dataDir, "clone-deleted", key+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	err = d.c.BringBack("cl", "web", w)
	var un *web.CameHomeUnavailable
	if !errors.As(err, &un) || d.retCount() != 0 || d.c.returning["cl"] {
		t.Fatalf("err %v, rets %d", err, d.retCount())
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
	o := session.ReturnOpts{Trigger: session.ReturnNowFastForward, BringBack: []string{"w"}, Actor: "web"}
	r := f.c.hooks.returnRequest(f.cl, returnModeFor(f.cl, o), overridesOf(o))
	if !slices.Equal(r.BringBack, []string{"w"}) || !slices.Equal(r.Copies, []string{f.cl.Dir, "/copies/two"}) {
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

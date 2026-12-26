package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/handback"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

// nopGit stands in for the host git: the stubbed list never runs it.
type nopGit struct{}

func (nopGit) Run(context.Context, string, []string, ...string) ([]byte, error) { return nil, nil }

// cameHomeFix is a cameHome over one clone profile "cl" whose repo and copy
// exist, with the list and the return stubbed.
type cameHomeFix struct {
	c       *cameHome
	cl      config.Clone
	of, dir string

	mu     sync.Mutex
	audits []broker.CredEvent
	order  []string // "audit" and "ret", in the order they happened
	listed int
	rets   []session.ReturnOpts
}

func newCameHomeFix(t *testing.T, of string) *cameHomeFix {
	t.Helper()
	f := &cameHomeFix{of: of, dir: t.TempDir()}
	if f.of == "" {
		f.of = gitRepo(t, filepath.Join(t.TempDir(), "repo"))
	}
	f.cl = config.Clone{Of: f.of, Dir: f.dir, Profile: "cl"}
	h := testHooks(t, func() []config.Clone { return []config.Clone{f.cl} })
	h.env.Git = nopGit{}
	h.audit = func(e broker.CredEvent) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.audits = append(f.audits, e)
		f.order = append(f.order, "audit")
		return nil
	}
	f.c = newCameHome(h, newFlaggedView(handback.Store{Dir: filepath.Join(t.TempDir(), "handback")}, nil))
	// No test here runs the real on-base check unless it says so: every branch
	// is decided "waiting" at once.
	f.c.jobs.check = func(context.Context, string, string, string) (clone.OnBase, error) { return clone.OnBaseWaiting, nil }
	f.c.verdictWait = 200 * time.Millisecond
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.listed++
		return clone.BoxBranchList{Base: "main"}, nil
	}
	f.c.ret = func(_ context.Context, _ config.Clone, o session.ReturnOpts) session.ReturnSummary {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.rets = append(f.rets, o)
		f.order = append(f.order, "ret")
		return session.ReturnSummary{}
	}
	return f
}

func (f *cameHomeFix) retCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rets)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

const (
	tipA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tipB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	tipC = "cccccccccccccccccccccccccccccccccccccccc"
	tipD = "dddddddddddddddddddddddddddddddddddddddd"
	tipM = "1111111111111111111111111111111111111111"
)

func TestCameHomeReviewCommandIsShellQuoted(t *testing.T) {
	f := newCameHomeFix(t, "/home/u/my repo")
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{
			Base:      "main",
			Ahead:     []clone.BoxBranch{{Name: "feat", Ahead: 2}},
			Merged:    []clone.BoxBranch{{Name: "old", Tip: tipM}},
			Skipped:   1,
			CutMerged: true,
		}, nil
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if len(v.Branches) != 1 || v.Branches[0].Branch != "feat" || v.Branches[0].Ahead != 2 {
		t.Fatalf("branches %+v", v.Branches)
	}
	if want := "git -C '/home/u/my repo' log -p main..box/feat"; v.Branches[0].Review != want {
		t.Errorf("Review = %q, want %q", v.Branches[0].Review, want)
	}
	if v.Repo != "/home/u/my repo" || v.Base != "main" ||
		!reflect.DeepEqual(v.OnBase, []web.CameHomeOnBase{{Branch: "old", Tip: tipM, How: "merged"}}) {
		t.Errorf("view %+v", v)
	}
	if v.Cut || !v.OnBaseCut || v.Skipped != 1 {
		t.Errorf("Cut/OnBaseCut/Skipped not passed on: %+v", v)
	}
}

func TestCameHomeJoinsPendingFlagsPerBranch(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{Base: "main", Ahead: []clone.BoxBranch{{Name: "feat", Ahead: 1}, {Name: "plain", Ahead: 1}}}, nil
	}
	at := time.Unix(100, 0).UTC()
	store := f.c.flagged.store
	two := handback.Report{Flags: []handback.Flag{{Path: "a"}, {Path: "b"}}}
	feat, err := store.Merge(handback.CloneKey(f.of, "feat"),
		handback.Record{Kind: handback.KindClone, CloneOf: f.of, Branch: "box/feat"}, at, two)
	if err != nil {
		t.Fatal(err)
	}
	// The same branch name in another repo, and an in-place record: neither joins.
	if _, err := store.Merge(handback.CloneKey("/other/repo", "plain"),
		handback.Record{Kind: handback.KindClone, CloneOf: "/other/repo", Branch: "box/plain"}, at, two); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Merge(handback.InPlaceKey(f.of),
		handback.Record{Kind: handback.KindInPlace, Workspace: f.of}, at, two); err != nil {
		t.Fatal(err)
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if len(v.Branches) != 2 {
		t.Fatalf("branches %+v", v.Branches)
	}
	if b := v.Branches[0]; b.Branch != "feat" || b.Flagged != 2 || b.Record != feat.ID || b.Record == "" {
		t.Errorf("feat = %+v, want Flagged 2 and record %s", b, feat.ID)
	}
	if b := v.Branches[1]; b.Branch != "plain" || b.Flagged != 0 || b.Record != "" {
		t.Errorf("plain = %+v, want no flags (the other repo's record is not this one's)", b)
	}
}

func TestCameHomeBoxOwnedCloneOfIsAStateNotAGitCall(t *testing.T) {
	owned := t.TempDir() // another profile's clone dir
	f := newCameHomeFix(t, filepath.Join(owned, "sub"))
	other := config.Clone{Of: gitRepo(t, filepath.Join(t.TempDir(), "r2")), Dir: owned, Profile: "other"}
	f.c.hooks.clones = func() []config.Clone { return []config.Clone{f.cl, other} }
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil {
		t.Fatalf("a refused clone_of is a state to show, not an error: %v", err)
	}
	if v.Error == "" || v.Repo != f.of || v.Branches == nil || v.OnBase == nil {
		t.Fatalf("view %+v", v)
	}
	if f.listed != 0 {
		t.Fatalf("list ran %d times against a box-owned clone_of", f.listed)
	}
	// Bring home refuses the same repo before anything is audited or started.
	err = f.c.BringHome("cl", "web")
	var un *web.CameHomeUnavailable
	if !errors.As(err, &un) || len(f.audits) != 0 || f.retCount() != 0 {
		t.Fatalf("BringHome = %v, audits %d, rets %d", err, len(f.audits), f.retCount())
	}
	// A profile with no clone is not a private copy.
	if _, err := f.c.Branches(context.Background(), "nope"); !errors.Is(err, web.ErrCameHomeNotClone) {
		t.Fatalf("Branches of a non-clone = %v", err)
	}
}

func TestCameHomeListFailureAndNoBaseAreStates(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{}, errors.New("boom\x1b[31m")
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || !strings.HasPrefix(v.Error, "could not list the box/* branches: ") {
		t.Fatalf("%v %+v", err, v)
	}
	if want := clone.Sanitize("boom\x1b[31m"); v.Error != "could not list the box/* branches: "+want {
		t.Errorf("Error = %q, not sanitized", v.Error)
	}
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{}, nil
	}
	v, err = f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "no main or master branch in "+f.of {
		t.Fatalf("%v %+v", err, v)
	}
}

func TestCameHomeBringHomeAuditsFirstAndRefusesWithoutAudit(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.c.hooks.audit = nil
	if err := f.c.BringHome("cl", "web"); err == nil {
		t.Fatal("no audit sink: BringHome started anyway")
	}
	if f.retCount() != 0 {
		t.Fatal("the return ran without an audit")
	}
	// A refused attempt does not leave the profile busy.
	f.c.hooks.audit = func(broker.CredEvent) error { return errors.New("db locked") }
	if err := f.c.BringHome("cl", "web"); err == nil || f.retCount() != 0 {
		t.Fatalf("audit error: %v, rets %d", err, f.retCount())
	}

	f.c.hooks.audit = func(e broker.CredEvent) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.audits = append(f.audits, e)
		f.order = append(f.order, "audit")
		return nil
	}
	if err := f.c.BringHome("cl", "web"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the return", func() bool { return f.retCount() == 1 })
	want := broker.CredEvent{Action: "clone_bring_home", Kind: "clone", Name: "cl", Actor: "web", Detail: "now"}
	if len(f.audits) != 1 || f.audits[0] != want {
		t.Fatalf("audits %+v, want [%+v]", f.audits, want)
	}
	if !reflect.DeepEqual(f.order, []string{"audit", "ret"}) {
		t.Fatalf("order %v: the audit must come before the return", f.order)
	}
	// Fast-forward only: the page cannot tell which branches are diverged, and
	// a forced return would overwrite a box/<b> the user committed on.
	if f.rets[0].Trigger != session.ReturnNowFastForward {
		t.Fatalf("trigger %q, want %q", f.rets[0].Trigger, session.ReturnNowFastForward)
	}
	if got := returnModeOf(f.cl, f.rets[0].Trigger); got != clone.ReturnAuto {
		t.Fatalf("the service's trigger resolves to mode %v, want fast-forward only (%v)", got, clone.ReturnAuto)
	}
}

func TestCameHomeBringHomeOneAtATime(t *testing.T) {
	f := newCameHomeFix(t, "")
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	f.c.ret = func(ctx context.Context, _ config.Clone, _ session.ReturnOpts) session.ReturnSummary {
		started <- struct{}{}
		<-release
		return session.ReturnSummary{}
	}
	if err := f.c.BringHome("cl", "web"); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := f.c.BringHome("cl", "web"); !errors.Is(err, web.ErrCameHomeBusy) {
		t.Fatalf("second call = %v, want busy", err)
	}
	if len(f.audits) != 1 {
		t.Fatalf("a refused second call was audited: %d events", len(f.audits))
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || !v.Returning {
		t.Fatalf("Returning = %v (%v) while the return runs", v.Returning, err)
	}
	close(release)
	waitFor(t, "the return to end", func() bool {
		v, _ := f.c.Branches(context.Background(), "cl")
		return !v.Returning
	})
	if err := f.c.BringHome("cl", "web"); err != nil {
		t.Fatalf("a new call after the return ended: %v", err)
	}
	<-started
}

func TestCameHomeBringHomeNeedsTheCopy(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.c.hooks.clones = func() []config.Clone {
		c := f.cl
		c.Dir = filepath.Join(f.dir, "not-made-yet")
		return []config.Clone{c}
	}
	if err := f.c.BringHome("cl", "web"); !errors.Is(err, web.ErrCameHomeNoCopy) {
		t.Fatalf("missing dir = %v", err)
	}
	// A file where the copy should be is not a copy either.
	file := filepath.Join(f.dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.c.hooks.clones = func() []config.Clone { c := f.cl; c.Dir = file; return []config.Clone{c} }
	if err := f.c.BringHome("cl", "web"); !errors.Is(err, web.ErrCameHomeNoCopy) {
		t.Fatalf("file for dir = %v", err)
	}
	f.c.hooks.clones = func() []config.Clone { return []config.Clone{f.cl} }
	f.c.hooks.unavailable = "no containment layer"
	var un *web.CameHomeUnavailable
	if err := f.c.BringHome("cl", "web"); !errors.As(err, &un) || un.Reason != "no containment layer" {
		t.Fatalf("unavailable = %v", err)
	}
	if err := f.c.BringHome("other", "web"); !errors.Is(err, web.ErrCameHomeNotClone) {
		t.Fatalf("not a clone = %v", err)
	}
	if len(f.audits) != 0 || f.retCount() != 0 {
		t.Fatalf("a refused call audited %d / ran %d", len(f.audits), f.retCount())
	}
}

// The default list is clone.ListBoxBranches with commit counts, run through the
// real host git (the profile page shows how far ahead each branch is).
func TestCameHomeDefaultListCountsAheadWithRealGit(t *testing.T) {
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	git("branch", "box/feat")
	git("checkout", "-q", "box/feat")
	git("commit", "-q", "--allow-empty", "-m", "one")
	git("commit", "-q", "--allow-empty", "-m", "two")
	git("checkout", "-q", "main")
	git("branch", "box/old")

	f := newCameHomeFix(t, repo)
	f.c = newCameHome(f.c.hooks, f.c.flagged)
	f.c.hooks.env.Git = clone.ExecGit{Bin: bin}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if len(v.Branches) != 1 || v.Branches[0].Branch != "feat" || v.Branches[0].Ahead != 2 {
		t.Fatalf("branches %+v", v.Branches)
	}
	if len(v.OnBase) != 1 || v.OnBase[0].Branch != "old" || v.OnBase[0].How != "merged" || v.Base != "main" {
		t.Fatalf("view %+v", v)
	}
}

// A return the click started but that was skipped or failed says why in the
// next list, and in the log; a later one that did its job clears the note.
func TestCameHomeLastOutcomeOfASkippedReturn(t *testing.T) {
	var logged strings.Builder
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	f := newCameHomeFix(t, "")
	outcome := session.ReturnSummary{Skipped: clone.SkipInUse}
	f.c.ret = func(context.Context, config.Clone, session.ReturnOpts) session.ReturnSummary { return outcome }
	idle := func() web.CameHomeView {
		t.Helper()
		var v web.CameHomeView
		waitFor(t, "the return to end", func() bool {
			var err error
			if v, err = f.c.Branches(context.Background(), "cl"); err != nil {
				t.Fatal(err)
			}
			return !v.Returning
		})
		return v
	}

	if v := idle(); v.Last != nil {
		t.Fatalf("Last = %+v before any return", v.Last)
	}
	before := time.Now().UTC().Add(-2 * time.Second)
	if err := f.c.BringHome("cl", "web"); err != nil {
		t.Fatal(err)
	}
	v := idle()
	if v.Last == nil || v.Last.Skipped != clone.SkipInUse || v.Last.Error != "" {
		t.Fatalf("Last = %+v, want skipped %q", v.Last, clone.SkipInUse)
	}
	if at, err := time.Parse(time.RFC3339, v.Last.At); err != nil || at.Before(before) || at.Location() != time.UTC {
		t.Fatalf("At = %q (%v), want a recent UTC RFC3339 time", v.Last.At, err)
	}
	if out := logged.String(); !strings.Contains(out, `"cl"`) || !strings.Contains(out, clone.SkipInUse) {
		t.Fatalf("no log line naming the profile and the reason: %q", out)
	}

	// A failure: the text is sanitized and bounded, never raw.
	outcome = session.ReturnSummary{Error: "docker said \x1b[31m" + strings.Repeat("x", 5000)}
	if err := f.c.BringHome("cl", "web"); err != nil {
		t.Fatal(err)
	}
	v = idle()
	if v.Last == nil || v.Last.Skipped != "" || v.Last.Error == "" || strings.ContainsRune(v.Last.Error, '\x1b') || len([]rune(v.Last.Error)) > 200 {
		t.Fatalf("Last = %+v, want a sanitized error of at most 200 runes", v.Last)
	}

	// One that did its job clears it.
	outcome = session.ReturnSummary{Home: []string{"feat"}}
	if err := f.c.BringHome("cl", "web"); err != nil {
		t.Fatal(err)
	}
	if v := idle(); v.Last != nil {
		t.Fatalf("Last = %+v after a return that worked", v.Last)
	}
}

// The waiting list keeps what is not decided "same changes"; the on-base list
// takes merged and same-changes branches, and the counts say what was not
// checked.
func TestCameHomeSplitsWaitingSameAndMerged(t *testing.T) {
	f := newCameHomeFix(t, "")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{
			Base: "main", BaseSha: strings.Repeat("9", 40),
			Ahead:  []clone.BoxBranch{{Name: "a", Tip: tipA, Ahead: 1}, {Name: "b", Tip: tipB, Ahead: 2}, {Name: "c", Tip: tipC, Ahead: 3}, {Name: "d", Tip: tipD, Ahead: 4}},
			Merged: []clone.BoxBranch{{Name: "m", Tip: tipM}},
		}, nil
	}
	f.c.jobs.check = func(ctx context.Context, _, _, tip string) (clone.OnBase, error) {
		switch tip {
		case tipA:
			return clone.OnBaseWaiting, nil
		case tipB:
			return clone.OnBaseSame, nil
		case tipD:
			return clone.OnBaseTooLarge, nil
		}
		select { // c: not decided within the wait
		case <-release:
		case <-ctx.Done():
		}
		return clone.OnBaseWaiting, errors.New("not decided")
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	var waiting []string
	for _, b := range v.Branches {
		waiting = append(waiting, b.Branch)
	}
	if !reflect.DeepEqual(waiting, []string{"a", "c", "d"}) {
		t.Errorf("branches = %v, want a c d", waiting)
	}
	want := []web.CameHomeOnBase{{Branch: "b", Tip: tipB, How: "same-changes"}, {Branch: "m", Tip: tipM, How: "merged"}}
	if !reflect.DeepEqual(v.OnBase, want) {
		t.Errorf("on_base = %+v, want %+v", v.OnBase, want)
	}
	if v.Unchecked != 1 || v.TooLarge != 1 {
		t.Errorf("unchecked %d too_large %d, want 1 and 1", v.Unchecked, v.TooLarge)
	}
	if v.Cut || v.OnBaseCut {
		t.Errorf("cut flags set: %+v", v)
	}
}

func TestCameHomeCutFlagsAreKeptApart(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{Base: "main", BaseSha: strings.Repeat("9", 40), CutAhead: true}, nil
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || !v.Cut || v.OnBaseCut {
		t.Fatalf("%v %+v", err, v)
	}
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{Base: "main", BaseSha: strings.Repeat("9", 40), CutMerged: true}, nil
	}
	v, err = f.c.Branches(context.Background(), "cl")
	if err != nil || v.Cut || !v.OnBaseCut {
		t.Fatalf("%v %+v", err, v)
	}
}

// The wait for verdicts never outlasts the request's own deadline. It guards
// the overall bound (Verdicts also returns on ctx.Done); the time kept for the
// host-run list is pinned by TestCameHomeSlowVerdictKeepsWorktreesAndHostRunList.
func TestCameHomeVerdictWaitIsBoundedByTheRequest(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.c.verdictWait = time.Minute
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{Base: "main", BaseSha: strings.Repeat("9", 40), Ahead: []clone.BoxBranch{{Name: "a", Tip: tipA, Ahead: 1}}}, nil
	}
	f.c.jobs.check = func(ctx context.Context, _, _, _ string) (clone.OnBase, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return clone.OnBaseWaiting, errors.New("not decided")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	v, err := f.c.Branches(ctx, "cl")
	if err != nil || len(v.Branches) != 1 || v.Unchecked != 1 {
		t.Fatalf("%v %+v", err, v)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("took %v with a 150ms request", time.Since(start))
	}
}

// failWorktreeGit fails `worktree list` and nothing else is asked of it.
type failWorktreeGit struct{ nopGit }

func (failWorktreeGit) Run(_ context.Context, _ string, _ []string, args ...string) ([]byte, error) {
	if slices.Contains(args, "worktree") {
		return nil, errors.New("worktree list failed")
	}
	return nil, nil
}

// With the worktree list unreadable no branch may be offered for delete.
func TestCameHomeWorktreeListFailsMarksAllCheckedOut(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.c.hooks.env.Git = failWorktreeGit{}
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{Base: "main", BaseSha: strings.Repeat("9", 40),
			Merged: []clone.BoxBranch{{Name: "m1", Tip: tipM}, {Name: "m2", Tip: tipM}}}, nil
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" || len(v.OnBase) != 2 {
		t.Fatalf("%v %+v", err, v)
	}
	for _, e := range v.OnBase {
		if !e.CheckedOut {
			t.Errorf("%+v not marked checked out after the worktree list failed", e)
		}
	}
	// The page must not state "checked out" as a fact it did not read.
	if !v.WorktreesUnknown {
		t.Error("worktrees_unknown not set after the worktree list failed")
	}
}

// With the list readable the flag stays off (and is absent on the wire).
func TestCameHomeWorktreesKnownLeavesFlagOff(t *testing.T) {
	b := newBranchesFix(t)
	f := newCameHomeFix(t, b.repo)
	f.c.hooks.env.Git = clone.ExecGit{Bin: mustGit(t)}
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{Base: "main", BaseSha: strings.Repeat("9", 40), Merged: []clone.BoxBranch{{Name: "old", Tip: tipM}}}, nil
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.WorktreesUnknown {
		t.Fatalf("%v %+v", err, v)
	}
}

// The on-base checks run on the git the hooks hold (a StreamGit), not on one
// looked up per check.
func TestOnBaseChecksUseTheHooksGit(t *testing.T) {
	b := newBranchesFix(t)
	f := newCameHomeFix(t, b.repo)
	f.c = newCameHome(f.c.hooks, f.c.flagged)
	lg := &argLog{ExecGit: clone.ExecGit{Bin: mustGit(t)}}
	f.c.hooks.env.Git = lg
	out := func(ref string) string {
		o, err := exec.Command("git", "-C", b.repo, "rev-parse", ref).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(o))
	}
	if _, err := f.c.jobs.check(context.Background(), b.repo, out("main"), out("refs/heads/box/feat")); err != nil {
		t.Fatal(err)
	}
	if len(lg.calls) == 0 {
		t.Fatal("the on-base check did not run on the hooks' git")
	}
	// A git that cannot stream falls back to the host's own, kept for later checks.
	f.c.hooks.env.Git = nopGit{}
	if _, err := f.c.jobs.check(context.Background(), b.repo, out("main"), out("refs/heads/box/feat")); err != nil {
		t.Fatal(err)
	}
}

// Real git: a merged branch a linked worktree has checked out says so; one with a
// pending hand-back record carries its flagged count; a third carries neither.
func TestCameHomeOnBaseCarriesCheckedOutAndFlagged(t *testing.T) {
	b := newBranchesFix(t)
	b.git("branch", "box/m")
	b.git("branch", "box/n")
	b.git("branch", "box/p")
	wt := filepath.Join(t.TempDir(), "wt")
	b.git("worktree", "add", "-q", wt, "box/m")

	f := newCameHomeFix(t, b.repo)
	f.c = newCameHome(f.c.hooks, f.c.flagged)
	f.c.jobs.check = func(context.Context, string, string, string) (clone.OnBase, error) { return clone.OnBaseWaiting, nil }
	f.c.hooks.env.Git = clone.ExecGit{Bin: mustGit(t)}
	two := handback.Report{Flags: []handback.Flag{{Path: "a"}, {Path: "b"}}}
	if _, err := f.c.flagged.store.Merge(handback.CloneKey(b.repo, "n"),
		handback.Record{Kind: handback.KindClone, CloneOf: b.repo, Branch: "box/n"}, time.Unix(100, 0).UTC(), two); err != nil {
		t.Fatal(err)
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	got := map[string]web.CameHomeOnBase{}
	for _, e := range v.OnBase {
		got[e.Branch] = e
	}
	if len(got) != 4 { // old, m, n, p
		t.Fatalf("on_base = %+v", v.OnBase)
	}
	if e := got["m"]; !e.CheckedOut || e.Flagged != 0 || e.How != "merged" || len(e.Tip) != 40 {
		t.Errorf("m = %+v", e)
	}
	if e := got["n"]; e.CheckedOut || e.Flagged != 2 {
		t.Errorf("n = %+v", e)
	}
	if e := got["p"]; e.CheckedOut || e.Flagged != 0 {
		t.Errorf("p = %+v", e)
	}
	if len(v.Branches) != 1 || v.Branches[0].Branch != "feat" {
		t.Errorf("branches = %+v", v.Branches)
	}
}

func mustGit(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	return bin
}

// recordGit records the args of every host git call.
type recordGit struct {
	g    clone.Git
	mu   sync.Mutex
	args [][]string
}

func (r *recordGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	r.mu.Lock()
	r.args = append(r.args, slices.Clone(args))
	r.mu.Unlock()
	return r.g.Run(ctx, dir, env, args...)
}

func (r *recordGit) touched(ref string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.args {
		if slices.ContainsFunc(a, func(x string) bool { return strings.Contains(x, ref) }) && !slices.Contains(a, "for-each-ref") && !slices.Contains(a, "rev-list") { // the list itself counts every ahead branch
			return true
		}
	}
	return false
}

// The host-run files are listed for the waiting rows only: a branch already on
// the base is never read for them.
func TestCameHomeHostFilesOnlyForWaitingRows(t *testing.T) {
	b := newBranchesFix(t) // box/old merged, box/feat ahead
	b.git("checkout", "-q", "-b", "box/same", "main")
	b.git("commit", "-q", "--allow-empty", "-m", "s")
	b.git("checkout", "-q", "main")
	f := newCameHomeFix(t, b.repo)
	f.c = newCameHome(f.c.hooks, f.c.flagged)
	rec := &recordGit{g: clone.ExecGit{Bin: mustGit(t)}}
	f.c.hooks.env.Git = rec
	f.c.jobs.check = func(_ context.Context, _, _, tip string) (clone.OnBase, error) {
		out, err := exec.Command("git", "-C", b.repo, "rev-parse", "refs/heads/box/same").Output()
		if err != nil {
			return clone.OnBaseWaiting, err
		}
		if strings.TrimSpace(string(out)) == tip {
			return clone.OnBaseSame, nil
		}
		return clone.OnBaseWaiting, nil
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if len(v.Branches) != 1 || v.Branches[0].Branch != "feat" || v.Branches[0].HostFiles == nil {
		t.Fatalf("branches = %+v", v.Branches)
	}
	if len(v.OnBase) != 2 {
		t.Fatalf("on_base = %+v", v.OnBase)
	}
	// The lists are made from the commit ids the row was listed at, not ref names.
	tipOf := func(ref string) string {
		out, err := exec.Command("git", "-C", b.repo, "rev-parse", ref).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if !rec.touched(tipOf("refs/heads/box/feat")) {
		t.Error("the waiting row's branch was not read for host files")
	}
	for _, n := range []string{"box/same", "box/old"} {
		if rec.touched(n) {
			t.Errorf("%s is on the base but was read for host files", n)
		}
	}
	if rec.touched(tipOf("refs/heads/box/same")) {
		t.Error("box/same is on the base but its commits were read for host files")
	}
}

// A request with little time left reads the worktrees before the verdict wait
// and keeps time for the host-run list: checked_out is the real one and the
// waiting row never says the base branch could not be read.
func TestCameHomeSlowVerdictKeepsWorktreesAndHostRunList(t *testing.T) {
	b := newBranchesFix(t) // box/old merged, box/feat ahead
	b.git("branch", "box/free")
	wt := filepath.Join(t.TempDir(), "wt")
	b.git("worktree", "add", "-q", wt, "box/old")
	f := newCameHomeFix(t, b.repo)
	f.c = newCameHome(f.c.hooks, f.c.flagged)
	f.c.hooks.env.Git = clone.ExecGit{Bin: mustGit(t)}
	f.c.verdictWait = time.Minute
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.c.jobs.check = func(ctx context.Context, _, _, _ string) (clone.OnBase, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return clone.OnBaseWaiting, errors.New("not decided")
	}
	// The 2 s reserve is fixed, so the request needs real time on a loaded box.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, err := f.c.Branches(ctx, "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	got := map[string]bool{}
	for _, e := range v.OnBase {
		got[e.Branch] = e.CheckedOut
	}
	if !reflect.DeepEqual(got, map[string]bool{"old": true, "free": false}) {
		t.Errorf("checked_out = %v, want old true and free false", got)
	}
	if len(v.Branches) != 1 || v.Unchecked != 1 {
		t.Fatalf("branches %+v unchecked %d", v.Branches, v.Unchecked)
	}
	if hf := v.Branches[0].HostFiles; hf == nil || hf.Error != "" {
		t.Errorf("host files = %+v, want a list made with the time that was kept", hf)
	}
}

// Once the request's time is spent the host-run list says so, not that the base
// branch could not be read.
func TestCameHomeForBranchesOutOfTimeSaysSo(t *testing.T) {
	f := newCameHomeFix(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := f.c.review.forBranches(ctx, nopGit{}, f.of, tipA, map[string]string{"a": tipA, "b": tipB})
	for _, n := range []string{"a", "b"} {
		if hf := out[n]; hf == nil || hf.Error != "the check did not finish in time; open the page again to continue" {
			t.Errorf("%s = %+v", n, hf)
		}
	}
}

// deleteFix is a cameHome over a real repo on main with box/m1 and box/m2
// merged and box/w one commit ahead, host git the real one.
type deleteFix struct {
	*cameHomeFix
	bin  string
	repo string
}

func (d *deleteFix) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command(d.bin, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = d.repo
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (d *deleteFix) has(t *testing.T, branch string) bool {
	t.Helper()
	cmd := exec.Command(d.bin, "rev-parse", "--verify", "--quiet", "refs/heads/box/"+branch)
	cmd.Dir = d.repo
	return cmd.Run() == nil
}

func (d *deleteFix) tip(t *testing.T, branch string) string {
	return d.git(t, "rev-parse", "refs/heads/box/"+branch)
}

func newDeleteFix(t *testing.T) *deleteFix {
	t.Helper()
	bin := mustGit(t)
	d := &deleteFix{bin: bin, repo: t.TempDir()}
	d.git(t, "init", "-q", "-b", "main")
	d.git(t, "commit", "-q", "--allow-empty", "-m", "base")
	d.git(t, "branch", "box/m1")
	d.git(t, "branch", "box/m2")
	d.git(t, "checkout", "-q", "-b", "box/w")
	d.git(t, "commit", "-q", "--allow-empty", "-m", "work")
	d.git(t, "checkout", "-q", "main")
	d.cameHomeFix = newCameHomeFix(t, d.repo)
	d.c.hooks.env.Git = clone.ExecGit{Bin: bin}
	d.c.hooks.dataDir = t.TempDir()
	d.c.lockWait = 100 * time.Millisecond
	return d
}

func (d *deleteFix) ask(t *testing.T, names ...string) []web.CameHomeDelete {
	var w []web.CameHomeDelete
	for _, n := range names {
		w = append(w, web.CameHomeDelete{Branch: n, Tip: d.tip(t, n)})
	}
	return w
}

func TestCameHomeDeleteAuditsEachTipFirst(t *testing.T) {
	d := newDeleteFix(t)
	m1, m2 := d.tip(t, "m1"), d.tip(t, "m2")
	var stillThere []bool
	d.c.hooks.audit = func(e broker.CredEvent) error {
		// The row is written while the ref still exists.
		stillThere = append(stillThere, d.has(t, "m1") && d.has(t, "m2"))
		d.audits = append(d.audits, e)
		return nil
	}
	res, err := d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1", "m2", "w"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Deleted, []string{"m1", "m2"}) || len(res.Kept) != 1 || res.Kept[0] != (web.CameHomeKept{Branch: "w", Why: "not merged into main"}) {
		t.Fatalf("res = %+v", res)
	}
	if d.has(t, "m1") || d.has(t, "m2") || !d.has(t, "w") {
		t.Fatal("wrong branches left")
	}
	want := []broker.CredEvent{
		{Action: "clone_delete_box_branch", Kind: "clone", Name: "cl", Actor: "web", Detail: m1 + " box/m1 " + d.repo},
		{Action: "clone_delete_box_branch", Kind: "clone", Name: "cl", Actor: "web", Detail: m2 + " box/m2 " + d.repo},
	}
	if !reflect.DeepEqual(d.audits, want) {
		t.Fatalf("audits = %+v\nwant %+v", d.audits, want)
	}
	if !slices.Equal(stillThere, []bool{true, true}) {
		t.Fatalf("an audit row was written after the delete: %v", stillThere)
	}
	if len(d.audits) != 2 {
		t.Fatal("a kept branch was audited")
	}
}

func TestCameHomeDeleteNoAuditNothingDeleted(t *testing.T) {
	d := newDeleteFix(t)
	d.c.hooks.audit = nil
	res, err := d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1", "m2"))
	if !errors.Is(err, web.ErrCameHomeAudit) || len(res.Deleted) != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if !d.has(t, "m1") || !d.has(t, "m2") {
		t.Fatal("deleted without an audit sink")
	}
	// A row that fails to write, the second one: nothing is deleted either, and
	// the first row's promise is withdrawn by a failed row.
	n := 0
	d.c.hooks.audit = func(e broker.CredEvent) error {
		n++
		if n == 2 {
			return errors.New("disk full")
		}
		d.audits = append(d.audits, e)
		return nil
	}
	res, err = d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1", "m2"))
	if !errors.Is(err, web.ErrCameHomeAudit) || len(res.Deleted) != 0 || !d.has(t, "m1") || !d.has(t, "m2") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := d.audits[len(d.audits)-1]; got.Action != "clone_delete_box_branch_failed" {
		t.Fatalf("last row = %+v, want the failed row", got)
	}
}

func TestCameHomeDeleteKeepsFlagged(t *testing.T) {
	d := newDeleteFix(t)
	two := handback.Report{Flags: []handback.Flag{{Path: "a"}}}
	if _, err := d.c.flagged.store.Merge(handback.CloneKey(d.repo, "m1"),
		handback.Record{Kind: handback.KindClone, CloneOf: d.repo, Branch: "box/m1"}, time.Unix(100, 0).UTC(), two); err != nil {
		t.Fatal(err)
	}
	res, err := d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1", "m2"))
	if err != nil || !slices.Equal(res.Deleted, []string{"m2"}) ||
		len(res.Kept) != 1 || res.Kept[0] != (web.CameHomeKept{Branch: "m1", Why: "has files flagged for review"}) {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if !d.has(t, "m1") || d.has(t, "m2") {
		t.Fatal("wrong branches left")
	}
	for _, a := range d.audits {
		if strings.Contains(a.Detail, "box/m1") {
			t.Fatalf("a kept branch was audited: %+v", a)
		}
	}
}

func TestCameHomeDeleteBusyWhileReturning(t *testing.T) {
	d := newDeleteFix(t)
	// A return holds the clone's lock (ReturnWork's).
	release, ok := d.c.hooks.lockClone(context.Background(), cloneKey(d.cl.Dir))
	if !ok {
		t.Fatal("could not take the lock")
	}
	start := time.Now()
	res, err := d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1"))
	if !errors.Is(err, web.ErrCameHomeBusy) || len(res.Deleted) != 0 || !d.has(t, "m1") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the lock wait was not bounded")
	}
	release()
	// A bring-home from the page that is still running.
	d.c.mu.Lock()
	d.c.returning["cl"] = true
	d.c.mu.Unlock()
	if _, err := d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1")); !errors.Is(err, web.ErrCameHomeBusy) || !d.has(t, "m1") {
		t.Fatalf("err=%v", err)
	}
	if len(d.audits) != 0 {
		t.Fatalf("a busy refusal wrote audit rows: %+v", d.audits)
	}
	d.c.mu.Lock()
	delete(d.c.returning, "cl")
	d.c.mu.Unlock()
	if res, err := d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1")); err != nil || len(res.Deleted) != 1 {
		t.Fatalf("after: res=%+v err=%v", res, err)
	}
	if _, err := d.c.DeleteBranches(context.Background(), "nope", "web", nil); !errors.Is(err, web.ErrCameHomeNotClone) {
		t.Fatalf("not a clone: %v", err)
	}
}

// movingStdinGit moves box/m2 right before the first update-ref transaction.
type movingStdinGit struct {
	clone.ExecGit
	t     *testing.T
	d     *deleteFix
	moved bool
}

func (m *movingStdinGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return m.ExecGit.Run(ctx, dir, env, args...)
}

func (m *movingStdinGit) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	if !m.moved && slices.Contains(args, "update-ref") {
		m.moved = true
		m.d.git(m.t, "checkout", "-q", "box/m2")
		m.d.git(m.t, "commit", "-q", "--allow-empty", "-m", "late")
		m.d.git(m.t, "checkout", "-q", "main")
	}
	return m.ExecGit.RunStdin(ctx, dir, env, stdin, args...)
}

func TestCameHomeDeleteMovedWritesFailedRow(t *testing.T) {
	d := newDeleteFix(t)
	mg := &movingStdinGit{ExecGit: clone.ExecGit{Bin: d.bin}, t: t, d: d}
	d.c.hooks.env.Git = mg
	res, err := d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1", "m2"))
	if !errors.Is(err, web.ErrCameHomeMoved) || len(res.Deleted) != 0 || !mg.moved {
		t.Fatalf("res=%+v err=%v moved=%v", res, err, mg.moved)
	}
	if !d.has(t, "m1") || !d.has(t, "m2") {
		t.Fatal("a branch was deleted although the transaction refused")
	}
	if len(d.audits) != 3 {
		t.Fatalf("audits = %+v, want two rows and the failed row", d.audits)
	}
	if f := d.audits[2]; f != (broker.CredEvent{Action: "clone_delete_box_branch_failed", Kind: "clone", Name: "cl", Actor: "web", Detail: "nothing deleted: 2 branches: moved"}) {
		t.Fatalf("failed row = %+v", f)
	}
}

func TestCameHomeDeleteKeepsCheckedOutAndNeverTouchesOtherRefs(t *testing.T) {
	d := newDeleteFix(t)
	d.git(t, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "box/m1")
	main := d.git(t, "rev-parse", "main")
	// Only box/<name> can be asked for: a name that climbs out is refused.
	if _, err := d.c.DeleteBranches(context.Background(), "cl", "web", []web.CameHomeDelete{{Branch: "../main", Tip: main}}); err == nil {
		t.Fatal("../main accepted")
	}
	res, err := d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1", "m2"))
	if err != nil || !slices.Equal(res.Deleted, []string{"m2"}) || len(res.Kept) != 1 || res.Kept[0].Why != "checked out" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if !d.has(t, "m1") || d.git(t, "rev-parse", "main") != main {
		t.Fatal("a checked-out branch or main was touched")
	}
}

// editedBranchFix adds a script to main and a box/ed branch that only edits it
// (#420), and returns the fixture with the host git set to the real one.
func editedBranchFix(t *testing.T) (*branchesFix, *cameHomeFix) {
	t.Helper()
	b := newBranchesFix(t) // box/old merged, box/feat ahead (no script)
	put := func(body string) {
		t.Helper()
		p := filepath.Join(b.repo, "scripts", "x.sh")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		b.git("add", "-f", "--", "scripts/x.sh")
		b.git("commit", "-q", "-m", "script")
	}
	put("#!/bin/sh\necho one\n")
	b.git("checkout", "-q", "-b", "box/ed", "main")
	put("#!/bin/sh\necho two\n")
	b.git("checkout", "-q", "main")
	f := newCameHomeFix(t, b.repo)
	f.c = newCameHome(f.c.hooks, f.c.flagged)
	f.c.hooks.env.Git = clone.ExecGit{Bin: mustGit(t)}
	f.c.verdictWait = 200 * time.Millisecond
	f.c.jobs.check = func(context.Context, string, string, string) (clone.OnBase, error) { return clone.OnBaseWaiting, nil }
	return b, f
}

func rowOf(t *testing.T, v web.CameHomeView, name string) web.CameHomeBranch {
	t.Helper()
	for _, r := range v.Branches {
		if r.Branch == name {
			return r
		}
	}
	t.Fatalf("no row %q in %+v", name, v.Branches)
	return web.CameHomeBranch{}
}

// A waiting row carries how many scripts its box only edited; a row with none
// carries nothing.
func TestCameHomeRowCarriesEditedCount(t *testing.T) {
	_, f := editedBranchFix(t)
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if e := rowOf(t, v, "ed").Edited; e == nil || e.Count != 1 || e.Error != "" {
		t.Errorf("ed edited = %+v, want count 1", e)
	}
	if e := rowOf(t, v, "feat").Edited; e != nil {
		t.Errorf("feat edited = %+v, want none", e)
	}
	// The wire form leaves the field out when there is nothing to say.
	raw, _ := json.Marshal(rowOf(t, v, "feat"))
	if strings.Contains(string(raw), "edited") {
		t.Errorf("feat row json = %s, want no edited", raw)
	}
	// A failed list says so, never zero.
	f.c.review.editedCache = newTTLCache[clone.EditedScripts](hostFilesCacheMax, hostFilesCacheTTL)
	f.c.review.listEdited = func(context.Context, clone.Git, string, string, string) clone.EditedScripts {
		return clone.EditedScripts{Paths: []string{}, Error: "could not list the edited scripts: boom"}
	}
	v, _ = f.c.Branches(context.Background(), "cl")
	if e := rowOf(t, v, "ed").Edited; e == nil || e.Error == "" || e.Count != 0 {
		t.Errorf("failed list edited = %+v, want the sentence", e)
	}
}

// A request that runs out of time after the host-run list says so on the
// edited line and keeps the host-run result.
func TestCameHomeEditedOutOfTimeSaysSo(t *testing.T) {
	b, f := editedBranchFix(t)
	b.git("branch", "-D", "box/feat")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.c.review.list = func(context.Context, clone.Git, string, string, string, string, clone.HostFileLimits) clone.HostFiles {
		cancel()
		return clone.HostFiles{Rows: []clone.HostFile{{Path: ".envrc"}}}
	}
	f.c.review.listEdited = func(context.Context, clone.Git, string, string, string) clone.EditedScripts {
		t.Error("the edited list ran with no time left")
		return clone.EditedScripts{}
	}
	v, err := f.c.Branches(ctx, "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	row := rowOf(t, v, "ed")
	if row.Edited == nil || row.Edited.Error != "not checked in time; open the tab again" || row.Edited.Count != 0 {
		t.Errorf("edited = %+v, want the out-of-time sentence", row.Edited)
	}
	if hf := row.HostFiles; hf == nil || hf.Error != "" || hf.Count != 1 {
		t.Errorf("host files = %+v, want the list that was made", hf)
	}
}

// The edited scripts are listed for the waiting rows only.
func TestCameHomeEditedOnlyForWaitingRows(t *testing.T) {
	b, f := editedBranchFix(t)
	b.git("checkout", "-q", "-b", "box/same", "main")
	b.git("commit", "-q", "--allow-empty", "-m", "s")
	b.git("checkout", "-q", "main")
	rec := &recordGit{g: clone.ExecGit{Bin: mustGit(t)}}
	f.c.hooks.env.Git = rec
	f.c.jobs.check = func(_ context.Context, _, _, tip string) (clone.OnBase, error) {
		out, err := exec.Command("git", "-C", b.repo, "rev-parse", "refs/heads/box/same").Output()
		if err == nil && strings.TrimSpace(string(out)) == tip {
			return clone.OnBaseSame, nil
		}
		return clone.OnBaseWaiting, nil
	}
	var mu sync.Mutex
	var tips []string
	inner := f.c.review.listEdited
	f.c.review.listEdited = func(ctx context.Context, g clone.Git, of, base, tip string) clone.EditedScripts {
		mu.Lock()
		tips = append(tips, tip)
		mu.Unlock()
		return inner(ctx, g, of, base, tip)
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if len(v.Branches) != 2 || len(v.OnBase) != 2 {
		t.Fatalf("branches %+v on_base %+v", v.Branches, v.OnBase)
	}
	if len(tips) != 2 {
		t.Errorf("edited lists ran for %d branches, want the 2 waiting ones", len(tips))
	}
	for _, n := range []string{"box/same", "box/old"} {
		if rec.touched(n) {
			t.Errorf("%s is on the base but was read", n)
		}
	}
}

func TestCameHomeDeleteFinishesAfterAuditWhenTheRequestIsCancelled(t *testing.T) {
	d := newDeleteFix(t)
	ctx, cancel := context.WithCancel(context.Background())
	d.c.hooks.audit = func(e broker.CredEvent) error { d.audits = append(d.audits, e); cancel(); return nil }
	res, err := d.c.DeleteBranches(ctx, "cl", "web", d.ask(t, "m1", "m2"))
	if err != nil || !slices.Equal(res.Deleted, []string{"m1", "m2"}) || d.has(t, "m1") || d.has(t, "m2") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// diesAfterTxn runs the transaction and then reports git failing.
type diesAfterTxn struct{ clone.ExecGit }

func (g diesAfterTxn) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	out, err := g.ExecGit.RunStdin(ctx, dir, env, stdin, args...)
	if err == nil && slices.Contains(args, "update-ref") {
		err = errors.New("git died")
	}
	return out, err
}

// A failure that may have deleted something does not claim "nothing deleted".
func TestCameHomeDeleteUnconfirmedFailureIsNotNothingDeleted(t *testing.T) {
	d := newDeleteFix(t)
	d.c.hooks.env.Git = diesAfterTxn{clone.ExecGit{Bin: d.bin}}
	_, err := d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1"))
	var un *web.CameHomeUnavailable
	if !errors.As(err, &un) || !strings.Contains(un.Reason, "check the repo") {
		t.Fatalf("err = %v", err)
	}
	if n := len(d.audits); n != 2 {
		t.Fatalf("audits = %+v", d.audits)
	}
	if f := d.audits[1]; f.Action != "clone_delete_box_branch_failed" || strings.Contains(f.Detail, "nothing deleted") || !strings.Contains(f.Detail, "check the repo") {
		t.Fatalf("failed row = %+v", f)
	}
}

// Records that cannot be read: a readable refusal, nothing deleted, no rows.
func TestCameHomeDeleteUnreadableRecordsIsARefusal(t *testing.T) {
	d := newDeleteFix(t)
	dir := d.c.flagged.store.Dir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strings.Repeat("a", 32)+".json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.c.flagged.Pending(); err == nil {
		t.Skip("the store reads this file; the fixture does not make an unreadable record")
	}
	_, err := d.c.DeleteBranches(context.Background(), "cl", "web", d.ask(t, "m1"))
	var un *web.CameHomeUnavailable
	if !errors.As(err, &un) || !strings.Contains(un.Reason, "nothing was deleted") || !d.has(t, "m1") || len(d.audits) != 0 {
		t.Fatalf("err=%v audits=%+v", err, d.audits)
	}
}

func TestCameHomeDeleteKeepsASymref(t *testing.T) {
	d := newDeleteFix(t)
	d.git(t, "branch", "feature")
	d.git(t, "symbolic-ref", "refs/heads/box/alias", "refs/heads/feature")
	res, err := d.c.DeleteBranches(context.Background(), "cl", "web",
		[]web.CameHomeDelete{{Branch: "alias", Tip: d.git(t, "rev-parse", "feature")}, {Branch: "m1", Tip: d.tip(t, "m1")}})
	if err != nil || !slices.Equal(res.Deleted, []string{"m1"}) || len(res.Kept) != 1 || res.Kept[0].Why != "not a plain branch" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if d.git(t, "rev-parse", "--verify", "refs/heads/feature") == "" || !d.has(t, "alias") {
		t.Fatal("the symref or its target is gone")
	}
	for _, a := range d.audits {
		if strings.Contains(a.Detail, "box/alias") {
			t.Fatalf("a symref was audited as deleted: %+v", a)
		}
	}
}

// A request whose time runs out between two rows keeps the count of the row
// already made and says so on the later ones.
func TestCameHomeEditedMidLoopExpiry(t *testing.T) {
	_, f := editedBranchFix(t) // waiting: ed (one edited script), feat
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls []string
	f.c.review.listEdited = func(_ context.Context, _ clone.Git, _, _, tip string) clone.EditedScripts {
		calls = append(calls, tip)
		cancel() // the first list finishes, then the time is gone
		return clone.EditedScripts{Paths: []string{"scripts/x.sh"}, Count: 1}
	}
	v, err := f.c.Branches(ctx, "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if len(calls) != 1 {
		t.Errorf("edited lists ran %d times, want 1 (the second row had no time)", len(calls))
	}
	if e := rowOf(t, v, "ed").Edited; e == nil || e.Count != 1 || e.Error != "" {
		t.Errorf("first row edited = %+v, want its count kept", e)
	}
	if e := rowOf(t, v, "feat").Edited; e == nil || e.Error != "not checked in time; open the tab again" || e.Count != 0 {
		t.Errorf("later row edited = %+v, want the out-of-time sentence", e)
	}
}

// A refs/heads/box that is a link makes a delete of box/<name> remove another
// ref: the whole request is refused with a readable reason, no audit row is
// written and nothing is deleted.
func TestCameHomeDeleteRefusesALinkedBoxFolder(t *testing.T) {
	d := newDeleteFix(t)
	d.git(t, "branch", "feature")
	d.git(t, "pack-refs", "--all")
	ask := d.ask(t, "m1")
	box := filepath.Join(d.repo, ".git", "refs", "heads", "box")
	if err := os.RemoveAll(box); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", box); err != nil {
		t.Fatal(err)
	}
	_, err := d.c.DeleteBranches(context.Background(), "cl", "web", ask)
	var un *web.CameHomeUnavailable
	if !errors.As(err, &un) || un.Reason != ".git/refs/heads/box is a link, so git could write outside this repository; make it a real file or folder; nothing was deleted" {
		t.Fatalf("err = %v; want a readable refusal", err)
	}
	if len(d.audits) != 0 {
		t.Fatalf("audit rows written: %+v", d.audits)
	}
	if d.git(t, "rev-parse", "--verify", "refs/heads/feature") == "" || !d.has(t, "m1") {
		t.Fatal("a ref was deleted")
	}
}

// overrideState writes the clone's return state with the given not-home rows,
// so the profile page's override is checked against it.
func (f *cameHomeFix) overrideState(t *testing.T, nh ...clone.NotHome) {
	t.Helper()
	if f.c.hooks.dataDir == "" {
		f.c.hooks.dataDir = t.TempDir()
	}
	if err := clone.WriteReturnState(f.c.hooks.dataDir, f.cl.Dir, clone.ReturnState{At: time.Now(), Base: "main", NotHome: nh}); err != nil {
		t.Fatal(err)
	}
}

// The override runs only while the return state still lists the branch the
// way the page drew it: not-ff for overwrite, refused and overridable for old
// history. Anything else is stale: nothing is audited, nothing runs, and the
// profile is not left busy.
func TestCameHomeBringHomeOverrideStale(t *testing.T) {
	notFF := clone.NotHome{Branch: "feat", Reason: clone.ReasonNotFF, Detail: "d"}
	refusedO := clone.NotHome{Branch: "feat", Reason: clone.ReasonRefused, Detail: "d", Overridable: true}
	refused := clone.NotHome{Branch: "feat", Reason: clone.ReasonRefused, Detail: "shares no history"}
	for _, c := range []struct {
		name  string
		state []clone.NotHome // nil: no state file at all
		none  bool
		word  string
	}{
		{"no state", nil, true, web.CameHomeOverwrite},
		{"not listed", []clone.NotHome{{Branch: "other", Reason: clone.ReasonNotFF}}, false, web.CameHomeOverwrite},
		{"listed with nothing", []clone.NotHome{}, false, web.CameHomeOldHistory},
		{"overwrite of a refused", []clone.NotHome{refusedO}, false, web.CameHomeOverwrite},
		{"overwrite of a checked-out", []clone.NotHome{{Branch: "feat", Reason: clone.ReasonCheckedOut}}, false, web.CameHomeOverwrite},
		{"old history of a not-ff", []clone.NotHome{notFF}, false, web.CameHomeOldHistory},
		{"old history the flag cannot override", []clone.NotHome{refused}, false, web.CameHomeOldHistory},
		{"old history of a failed", []clone.NotHome{{Branch: "feat", Reason: clone.ReasonFailed, Overridable: true}}, false, web.CameHomeOldHistory},
		{"another branch's row", []clone.NotHome{{Branch: "feat-2", Reason: clone.ReasonNotFF}, {Branch: "fea", Reason: clone.ReasonNotFF}}, false, web.CameHomeOverwrite},
		{"a word the service does not know", []clone.NotHome{notFF, refusedO}, false, "force"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newCameHomeFix(t, "")
			if c.none {
				f.c.hooks.dataDir = t.TempDir()
			} else {
				f.overrideState(t, c.state...)
			}
			err := f.c.BringHomeOverride("cl", "web", web.CameHomeOverride{Branch: "feat", Override: c.word})
			var stale *web.CameHomeStale
			if !errors.As(err, &stale) || stale.Branch != "feat" || stale.Override != c.word {
				t.Fatalf("err = %v, want stale for feat/%s", err, c.word)
			}
			if len(f.audits) != 0 || f.retCount() != 0 {
				t.Fatalf("a stale override audited %d / ran %d", len(f.audits), f.retCount())
			}
			// Not left busy: a plain bring-home starts.
			if err := f.c.BringHome("cl", "web"); err != nil {
				t.Fatalf("after a stale answer: %v", err)
			}
			waitFor(t, "the return", func() bool { return f.retCount() == 1 })
		})
	}

	// A name ValidBranch refuses is never matched, even against a row that
	// holds it (a "name" row keeps the sanitized name).
	f0 := newCameHomeFix(t, "")
	f0.overrideState(t, clone.NotHome{Branch: "-x", Reason: clone.ReasonNotFF})
	if err := f0.c.BringHomeOverride("cl", "web", web.CameHomeOverride{Branch: "-x", Override: web.CameHomeOverwrite}); err == nil || f0.retCount() != 0 {
		t.Fatalf("invalid name: %v, rets %d", err, f0.retCount())
	}

	// No data dir (no state can be read) is stale too, never a forced run.
	f := newCameHomeFix(t, "")
	err := f.c.BringHomeOverride("cl", "web", web.CameHomeOverride{Branch: "feat", Override: web.CameHomeOverwrite})
	var stale *web.CameHomeStale
	if !errors.As(err, &stale) || f.retCount() != 0 || len(f.audits) != 0 {
		t.Fatalf("no data dir: %v, rets %d audits %d", err, f.retCount(), len(f.audits))
	}

	// A state that cannot be read refuses; nothing runs.
	f = newCameHomeFix(t, "")
	f.overrideState(t, notFF)
	matches, _ := filepath.Glob(filepath.Join(f.c.hooks.dataDir, "*", "*.json"))
	if len(matches) != 1 {
		t.Fatalf("state files %v, want one", matches)
	}
	if err := os.WriteFile(matches[0], []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = f.c.BringHomeOverride("cl", "web", web.CameHomeOverride{Branch: "feat", Override: web.CameHomeOverwrite})
	var un *web.CameHomeUnavailable
	if !errors.As(err, &un) || f.retCount() != 0 || len(f.audits) != 0 {
		t.Fatalf("unreadable state: %v, rets %d audits %d", err, f.retCount(), len(f.audits))
	}
}

// A matching override is today's bring-home with the one override: the
// clone_bring_home row first, then a run that names only that branch, forced
// (so it does not merge home in this run), in the asker's name.
func TestCameHomeBringHomeOverrideRuns(t *testing.T) {
	for _, c := range []struct {
		word  string
		state clone.NotHome
		want  session.ReturnOpts
	}{
		{web.CameHomeOverwrite, clone.NotHome{Branch: "feat", Reason: clone.ReasonNotFF},
			session.ReturnOpts{Trigger: session.ReturnNowFastForward, Overwrite: []string{"feat"}, Actor: "web"}},
		{web.CameHomeOldHistory, clone.NotHome{Branch: "feat", Reason: clone.ReasonRefused, Overridable: true},
			session.ReturnOpts{Trigger: session.ReturnNowFastForward, AllowOldHistory: []string{"feat"}, Actor: "web"}},
	} {
		t.Run(c.word, func(t *testing.T) {
			f := newCameHomeFix(t, "")
			f.overrideState(t, clone.NotHome{Branch: "other", Reason: clone.ReasonNotFF}, c.state)
			if err := f.c.BringHomeOverride("cl", "web", web.CameHomeOverride{Branch: "feat", Override: c.word}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the return", func() bool { return f.retCount() == 1 })
			want := broker.CredEvent{Action: "clone_bring_home", Kind: "clone", Name: "cl", Actor: "web", Detail: "now"}
			if len(f.audits) != 1 || f.audits[0] != want {
				t.Fatalf("audits %+v, want [%+v]", f.audits, want)
			}
			if !reflect.DeepEqual(f.order, []string{"audit", "ret"}) {
				t.Fatalf("order %v: the audit must come before the return", f.order)
			}
			if !reflect.DeepEqual(f.rets[0], c.want) {
				t.Fatalf("opts %+v, want %+v", f.rets[0], c.want)
			}
			if got := returnModeFor(f.cl, f.rets[0]); got != clone.ReturnForced {
				t.Fatalf("mode %v, want forced: only the named branch overrides and nothing merges home in this run", got)
			}
		})
	}
}

func TestCameHomeBringHomeOverrideAuditsFirstAndRefusesWithoutAudit(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.overrideState(t, clone.NotHome{Branch: "feat", Reason: clone.ReasonNotFF})
	o := web.CameHomeOverride{Branch: "feat", Override: web.CameHomeOverwrite}
	f.c.hooks.audit = nil
	if err := f.c.BringHomeOverride("cl", "web", o); err == nil {
		t.Fatal("no audit sink: the override started anyway")
	}
	f.c.hooks.audit = func(broker.CredEvent) error { return errors.New("db locked") }
	if err := f.c.BringHomeOverride("cl", "web", o); err == nil {
		t.Fatal("audit error: the override started anyway")
	}
	if f.retCount() != 0 {
		t.Fatalf("the return ran without an audit: %d", f.retCount())
	}
	// Neither left the profile busy.
	f.c.hooks.audit = func(broker.CredEvent) error { return nil }
	if err := f.c.BringHomeOverride("cl", "web", o); err != nil {
		t.Fatalf("after refused attempts: %v", err)
	}
	waitFor(t, "the return", func() bool { return f.retCount() == 1 })
}

// Two clicks on the button: the second is refused while the first runs, with
// no second row; the plain bring-home and the override share the one flag.
func TestCameHomeBringHomeOverrideOneAtATime(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.overrideState(t, clone.NotHome{Branch: "feat", Reason: clone.ReasonNotFF})
	o := web.CameHomeOverride{Branch: "feat", Override: web.CameHomeOverwrite}
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	f.c.ret = func(context.Context, config.Clone, session.ReturnOpts) session.ReturnSummary {
		started <- struct{}{}
		<-release
		return session.ReturnSummary{}
	}
	if err := f.c.BringHomeOverride("cl", "web", o); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := f.c.BringHomeOverride("cl", "web", o); !errors.Is(err, web.ErrCameHomeBusy) {
		t.Fatalf("second click = %v, want busy", err)
	}
	if err := f.c.BringHome("cl", "web"); !errors.Is(err, web.ErrCameHomeBusy) {
		t.Fatalf("a plain bring-home beside it = %v, want busy", err)
	}
	if len(f.audits) != 1 {
		t.Fatalf("a refused click was audited: %d rows", len(f.audits))
	}
	close(release)
	waitFor(t, "the return to end", func() bool {
		v, _ := f.c.Branches(context.Background(), "cl")
		return !v.Returning
	})
	select {
	case <-started:
		t.Fatal("a second run started")
	default:
	}
}

// Through the real ReturnWork: the run the page starts reaches the clone layer
// forced, with only the named branch to override and a BeforeOverride that
// writes clone_override in the asker's name before anything moves.
func TestCameHomeBringHomeOverrideRowThroughReturnWork(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.overrideState(t, clone.NotHome{Branch: "feat", Reason: clone.ReasonNotFF})
	h := f.c.hooks
	h.listBoxes = func(context.Context) ([]box.BoxInfo, error) { return nil, nil }
	h.image = "img:1"
	var reqs []clone.ReturnRequest
	var hookErr error
	h.ret = func(_ context.Context, _ clone.Git, _ clone.Docker, r clone.ReturnRequest) clone.ReturnResult {
		f.mu.Lock()
		reqs = append(reqs, r)
		f.mu.Unlock()
		if r.BeforeOverride != nil {
			hookErr = r.BeforeOverride(clone.Override{Branch: "feat", Old: tipA, New: tipB, What: clone.OverrideOverwrite})
		}
		return clone.ReturnResult{}
	}
	f.c.ret = h.ReturnWork
	if err := f.c.BringHomeOverride("cl", "web", web.CameHomeOverride{Branch: "feat", Override: web.CameHomeOverwrite}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the return", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(reqs) == 1
	})
	waitFor(t, "the return to end", func() bool {
		v, _ := f.c.Branches(context.Background(), "cl")
		return !v.Returning
	})
	r := reqs[0]
	if r.Mode != clone.ReturnForced || !slices.Equal(r.Overwrite, []string{"feat"}) || len(r.AllowOldHistory) != 0 || r.BeforeOverride == nil {
		t.Fatalf("request mode %v overwrite %q allow %q hook %v", r.Mode, r.Overwrite, r.AllowOldHistory, r.BeforeOverride != nil)
	}
	if hookErr != nil {
		t.Fatalf("BeforeOverride = %v", hookErr)
	}
	want := []broker.CredEvent{
		{Action: "clone_bring_home", Kind: "clone", Name: "cl", Actor: "web", Detail: "now"},
		{Action: "clone_override", Kind: "clone", Name: "cl", Actor: "web", Detail: "aaaaaaaaaaaa..bbbbbbbbbbbb overwrite box/feat"},
	}
	if !reflect.DeepEqual(f.audits, want) {
		t.Fatalf("audits\n%+v\nwant\n%+v", f.audits, want)
	}
}

// #424: Came home and `clone fetch` print the same review command, built by
// one helper: the repo path and the base..ref range each quoted once.
func TestReviewCommandOneFormat(t *testing.T) {
	got := reviewCommand("/r it", "main", "box/x")
	want := "git -C " + shellQuote("/r it") + " log -p " + shellQuote("main..box/x")
	if got != want {
		t.Errorf("reviewCommand = %q, want %q", got, want)
	}
	if !strings.HasPrefix(got, "git -C ") {
		t.Errorf("reviewCommand = %q, want a git -C command", got)
	}
	// A ref with a shell metacharacter is quoted in the range, not left bare.
	if g := reviewCommand("/r", "main", "box/a b"); g != "git -C /r log -p "+shellQuote("main..box/a b") {
		t.Errorf("reviewCommand with a space = %q", g)
	}
	// A repo path with a single quote and a dollar sign: the quote is closed, escaped and reopened, and the $ stays inside quotes
	// (no expansion). Written out literally so the test does not lean on shellQuote itself.
	if g, w := reviewCommand("/r/it's $HOME", "main", "box/x"), `git -C '/r/it'\''s $HOME' log -p main..box/x`; g != w {
		t.Errorf("reviewCommand with ' and $ = %q, want %q", g, w)
	}
}

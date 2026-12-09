package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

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
	f.c.list = func(context.Context, clone.Git, string, int) (clone.BoxBranchList, error) {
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

func TestCameHomeReviewCommandIsShellQuoted(t *testing.T) {
	f := newCameHomeFix(t, "/home/u/my repo")
	f.c.list = func(context.Context, clone.Git, string, int) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{
			Base:    "main",
			Ahead:   []clone.BoxBranch{{Name: "feat", Ahead: 2}},
			Merged:  []string{"old"},
			Skipped: 1,
			Cut:     true,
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
	if want := "git -C '/home/u/my repo' branch -d box/old"; v.Prune != want {
		t.Errorf("Prune = %q, want %q", v.Prune, want)
	}
	if v.Repo != "/home/u/my repo" || v.Base != "main" || !reflect.DeepEqual(v.Merged, []string{"old"}) {
		t.Errorf("view %+v", v)
	}
	if !v.Cut || v.Skipped != 1 {
		t.Errorf("Cut/Skipped not passed on: %+v", v)
	}
}

func TestCameHomeJoinsPendingFlagsPerBranch(t *testing.T) {
	f := newCameHomeFix(t, "")
	f.c.list = func(context.Context, clone.Git, string, int) (clone.BoxBranchList, error) {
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
	if v.Error == "" || v.Repo != f.of || v.Branches == nil || v.Merged == nil {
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
	f.c.list = func(context.Context, clone.Git, string, int) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{}, errors.New("boom\x1b[31m")
	}
	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || !strings.HasPrefix(v.Error, "could not list the box/* branches: ") {
		t.Fatalf("%v %+v", err, v)
	}
	if want := clone.Sanitize("boom\x1b[31m"); v.Error != "could not list the box/* branches: "+want {
		t.Errorf("Error = %q, not sanitized", v.Error)
	}
	f.c.list = func(context.Context, clone.Git, string, int) (clone.BoxBranchList, error) {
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
	if !reflect.DeepEqual(v.Merged, []string{"old"}) || v.Base != "main" {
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

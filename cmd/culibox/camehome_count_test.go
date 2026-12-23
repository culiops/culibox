package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/web"
)

// countFix is a cameHome over profiles of the given repos, with the listing
// stubbed per resolved repo.
func countFix(t *testing.T, list func(ctx context.Context, of string) (clone.BoxBranchList, error), clones ...config.Clone) *cameHome {
	t.Helper()
	f := newCameHomeFix(t, "")
	f.c.hooks.clones = func() []config.Clone { return clones }
	f.c.countList = func(ctx context.Context, _ clone.Git, of string) (clone.BoxBranchList, error) { return list(ctx, of) }
	f.c.jobs.check = func(context.Context, string, string, string) (clone.OnBase, error) {
		t.Error("the count starts no check")
		return clone.OnBaseWaiting, nil
	}
	return f.c
}

func TestCameHomeCountOneEntryPerRepo(t *testing.T) {
	repo := gitRepo(t, filepath.Join(t.TempDir(), "repo"))
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	other := gitRepo(t, filepath.Join(t.TempDir(), "other"))
	l := clone.BoxBranchList{Base: "main", BaseSha: tipM, CutAhead: true, Ahead: []clone.BoxBranch{
		{Name: "a", Tip: tipA, When: 50}, {Name: "b", Tip: tipB, When: 70}, {Name: "c", Tip: tipC, When: 60}, {Name: "d", Tip: tipD, When: 10},
	}}
	var mu sync.Mutex
	listed := 0
	c := countFix(t, func(_ context.Context, of string) (clone.BoxBranchList, error) {
		mu.Lock()
		defer mu.Unlock()
		listed++
		if of == other {
			return clone.BoxBranchList{Base: "master"}, nil
		}
		return l, nil
	},
		config.Clone{Of: link, Dir: t.TempDir(), Profile: "zed"},
		config.Clone{Of: other, Dir: t.TempDir(), Profile: "mid"},
		config.Clone{Of: repo, Dir: t.TempDir(), Profile: "alpha"},
		config.Clone{Of: repo, Dir: t.TempDir()}, // no profile: not counted as one
	)
	// Cached answers of either spelling count: the page of each project stores
	// them under its own.
	c.jobs.mu.Lock()
	c.jobs.store(onBaseKey{repo, tipM, tipB}, clone.OnBaseSame)
	c.jobs.store(onBaseKey{link, tipM, tipD}, clone.OnBaseSame)
	c.jobs.store(onBaseKey{repo, tipM, tipC}, clone.OnBaseTooLarge) // still waiting
	c.jobs.mu.Unlock()

	got, err := c.Counts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []web.CameHomeRepoCount{
		{Repo: repo, Profiles: []string{"alpha", "zed"}, Base: "main", Waiting: 2, Cut: true, Newest: 60},
		{Repo: other, Profiles: []string{"mid"}, Base: "master"},
	}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) || listed != 2 {
		t.Fatalf("listed %d, got %+v", listed, got)
	}
	c.jobs.mu.Lock()
	defer c.jobs.mu.Unlock()
	if len(c.jobs.jobs) != 0 {
		t.Error("a job runs")
	}
}

func TestCameHomeCountRealGitStartsNothing(t *testing.T) {
	d := newDeleteFix(t)
	d.c.countList = newCameHome(d.c.hooks, d.c.flagged).countList
	got, err := d.c.Counts(context.Background())
	if err != nil || len(got) != 1 || got[0].Waiting != 1 || got[0].Base != "main" || got[0].Newest == 0 || got[0].Error != "" || got[0].Cut {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestCameHomeCountRepoFailuresAreTheirOwn(t *testing.T) {
	mk := func(name string) string { return gitRepo(t, filepath.Join(t.TempDir(), name)) }
	owned := t.TempDir()
	dead, broken, nobase, fine := mk("dead"), mk("broken"), mk("nobase"), mk("fine")
	cl := func(p, of, dir string) config.Clone { return config.Clone{Of: of, Dir: dir, Profile: p} }
	var mu sync.Mutex
	listed := map[string]bool{}
	c := countFix(t, func(ctx context.Context, of string) (clone.BoxBranchList, error) {
		mu.Lock()
		listed[of] = true
		mu.Unlock()
		switch of {
		case dead:
			<-ctx.Done()
			return clone.BoxBranchList{}, ctx.Err()
		case broken:
			return clone.BoxBranchList{}, errors.New("bad\x1b[31m repo")
		case nobase:
			return clone.BoxBranchList{}, nil
		}
		return clone.BoxBranchList{Base: "main", Ahead: []clone.BoxBranch{{Name: "a", Tip: tipA}}}, ctx.Err()
	},
		cl("a-dead", dead, t.TempDir()), cl("b-dead2", dead, t.TempDir()), cl("c-broken", broken, t.TempDir()),
		cl("d-nobase", nobase, t.TempDir()), cl("e-owned", filepath.Join(owned, "x"), t.TempDir()), cl("f-fine", fine, owned),
	)
	c.countBound = 400 * time.Millisecond
	got, err := c.Counts(context.Background())
	if err != nil || len(got) != 5 {
		t.Fatalf("%v %+v", err, got)
	}
	by := map[string]web.CameHomeRepoCount{}
	for _, r := range got {
		by[r.Profiles[0]] = r
	}
	if r := by["f-fine"]; r.Waiting != 1 || r.Error != "" {
		t.Errorf("the dead repo used up the others' time: %+v", r)
	}
	for _, p := range []string{"a-dead", "c-broken", "d-nobase", "e-owned"} {
		if r := by[p]; r.Error == "" || r.Waiting != 0 || strings.Contains(r.Error, "\x1b") {
			t.Errorf("%s: %+v", p, r)
		}
	}
	if listed[filepath.Join(owned, "x")] {
		t.Error("git ran in a box-owned repo")
	}
}

func TestCameHomeCountNoProjectsIsAnEmptyList(t *testing.T) {
	c := countFix(t, nil)
	got, err := c.Counts(context.Background())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("%v %#v", err, got)
	}
}

// One count reads at a time. A request never gets an answer whose reads began
// before it came: those who arrive meanwhile share the next one.
func TestCameHomeCountJoinersShareTheNextFlight(t *testing.T) {
	repo := gitRepo(t, filepath.Join(t.TempDir(), "repo"))
	gate, started := make(chan struct{}), make(chan struct{}, 8)
	var mu sync.Mutex
	runs := 0
	c := countFix(t, func(context.Context, string) (clone.BoxBranchList, error) {
		mu.Lock()
		runs++
		n := int64(runs)
		mu.Unlock()
		started <- struct{}{}
		<-gate
		return clone.BoxBranchList{Base: "main", Ahead: []clone.BoxBranch{{Name: "a", Tip: tipA, When: n}}}, nil
	}, config.Clone{Of: repo, Dir: t.TempDir(), Profile: "p"})

	// The first asker goes away; its flight goes on.
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := c.Counts(ctx)
		first <- err
	}()
	<-started
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first: %v", err)
	}
	var wg sync.WaitGroup
	res := make([][]web.CameHomeRepoCount, 3)
	for i := range res {
		wg.Go(func() { res[i], _ = c.Counts(context.Background()) })
	}
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if runs != 2 {
		t.Errorf("%d listings, want the running one and one more for all who came meanwhile", runs)
	}
	for _, r := range res {
		if len(r) != 1 || r[0].Newest != 2 || !slices.Equal(r[0].Profiles, []string{"p"}) {
			t.Errorf("got %+v", r)
		}
	}
}

// Every spelling of the repo passes the guard before git runs in it.
func TestCameHomeCountChecksEverySpelling(t *testing.T) {
	repo := gitRepo(t, filepath.Join(t.TempDir(), "repo"))
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	listed := false
	c := countFix(t, func(context.Context, string) (clone.BoxBranchList, error) {
		listed = true
		return clone.BoxBranchList{Base: "main"}, nil
	}, config.Clone{Of: repo, Dir: t.TempDir(), Profile: "a"}, config.Clone{Of: link, Dir: t.TempDir(), Profile: "b"})
	c.countCheck = func(of string) error {
		if of == link {
			return errors.New("refused spelling")
		}
		return nil
	}
	got, err := c.Counts(context.Background())
	if err != nil || len(got) != 1 || got[0].Error != "refused spelling" || listed {
		t.Fatalf("%v %+v listed %v", err, got, listed)
	}
}

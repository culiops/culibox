package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/web"
)

func ghApp(owner, app string, repos ...string) config.GitHubOwner {
	return config.GitHubOwner{Owner: owner, App: app, Repos: repos}
}

func ghToken(owner string, repos ...string) config.GitHubOwner {
	return config.GitHubOwner{Owner: owner, Token: "pat", Repos: repos}
}

// ghProject is a project with these owners whose apps may read what the fixture
// app of githubFixture asks for, and reach its website.
func ghProject(name string, owners ...config.GitHubOwner) config.AgentConfig {
	return config.AgentConfig{Name: name, Runtime: config.RuntimeBox, EgressAllow: []string{"feeds.example.com"}, GitHub: &config.GitHubBinding{Owners: owners,
		AppPermissions: map[string]string{"vulnerability_alerts": "read"}}}
}

func ghProjects(list ...config.AgentConfig) *fakeAppsProjects {
	pj := &fakeAppsProjects{projects: map[string]config.AgentConfig{}, clients: map[string]string{"main": "Iv1.abc", "other": "Iv1.def"}}
	for _, p := range list {
		pj.projects[p.Name] = p
	}
	return pj
}

// githubFixture is the fixture app with a GitHub source in place of its AWS one,
// and a website that only its last step reads.
func githubFixture(t *testing.T) *catalog.Catalog {
	t.Helper()
	src, root := os.DirFS("../../internal/apps/catalog/testdata"), fstest.MapFS{}
	if err := fs.WalkDir(src, "fixture", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(src, p)
		root[p] = &fstest.MapFile{Data: b}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	y := string(root["fixture/app.yaml"].Data)
	from, to := strings.Index(y, "  demo:\n"), strings.Index(y, "steps:\n")
	if from < 0 || to < from || !strings.Contains(y, "sources: demo") {
		t.Fatal("the fixture has no demo source")
	}
	y = y[:from] + "  code:\n    label: GitHub\n    github: {permissions: {contents: read, vulnerability_alerts: read}}\n    egress: [api.github.com]\n" +
		"  feed:\n    label: A list\n    egress: [feeds.example.com]\n" + y[to:]
	y = strings.Replace(y, "sources: demo", "sources: code", 1)
	last := strings.LastIndex(y, "sources: none")
	root["fixture/app.yaml"].Data = []byte(y[:last] + "sources: feed" + y[last+len("sources: none"):])
	c := catalog.New(root)
	if errs := c.Errors(); len(errs) != 0 {
		t.Fatalf("catalog: %v", errs)
	}
	return c
}

func TestAppsProjectGitHub(t *testing.T) {
	shop := ghProject("shop", ghApp("acme", "main", "shop-web", "docs-site"), ghApp("acme-labs", "removed", "old-tool"), ghToken("acme-old", "old-tool"))
	pj := ghProjects(shop, config.AgentConfig{Name: "plain"})
	p, err := appsProject(pj, "", nil)("shop")
	if err != nil {
		t.Fatal(err)
	}
	want := []needs.GitHubOwner{
		{Owner: "acme", App: "main", ClientID: "Iv1.abc", Repos: []string{"shop-web", "docs-site"}},
		{Owner: "acme-labs", App: "removed", Repos: []string{"old-tool"}}, // no longer defined: no client id
		{Owner: "acme-old", Token: true, Repos: []string{"old-tool"}},
	}
	if !reflect.DeepEqual(p.GitHub.Owners, want) {
		t.Fatalf("owners:\n got %+v\nwant %+v", p.GitHub.Owners, want)
	}
	if ceiling := shop.GitHub.AppCeiling(); !reflect.DeepEqual(p.GitHub.Ceiling, ceiling) || ceiling["vulnerability_alerts"] != "read" {
		t.Errorf("ceiling %v, want %v", p.GitHub.Ceiling, ceiling)
	}
	if !p.EffectiveEgress.Covers("api.github.com") || p.EffectiveEgress.Covers("www.cisa.gov") {
		t.Errorf("a GitHub connection reaches %+v; want api.github.com and not www.cisa.gov", p.EffectiveEgress)
	}
	// The project's own lists are not handed out.
	p.GitHub.Owners[0].Repos[0] = "changed"
	if shop.GitHub.Owners[0].Repos[0] != "shop-web" {
		t.Error("the project's repositories were handed out, not a copy")
	}
	// The way every other reader gets the project, too: what an owner whose App is
	// gone means is said by needs.
	app, _ := githubFixture(t).Get("fixture")
	p, _ = appsProject(pj, "", nil)("shop")
	res, err := needs.Resolve(app.Manifest, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Unmet, func(u needs.Unmet) bool { return u.Kind == needs.UnmetGitHub && strings.Contains(u.Text, "removed") }) {
		t.Errorf("unmet %+v; want the App that is gone", res.Unmet)
	}
	if p, err := appsProject(pj, "", nil)("plain"); err != nil || p.GitHub.Owners != nil || p.GitHub.Ceiling != nil {
		t.Errorf("a project without GitHub: %+v, %v", p.GitHub, err)
	}
}

// noStore is an apps store with no instance.
type noStore struct{}

func (noStore) ListInstances() ([]store.Instance, error)         { return nil, nil }
func (noStore) ListStartedRuns(string, int) ([]store.Run, error) { return nil, nil }

func listFor(t *testing.T, pj appsProjects, project string) runner.GitHubRepos {
	t.Helper()
	got, err := appsGitHubRepos(pj, noStore{}, nil, t.Logf)(project, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReposElsewhere(t *testing.T) {
	pj := ghProjects(
		ghProject("shop", ghApp("acme", "main", "shop-web", "docs-site"), ghToken("acme-old", "old-tool", "Shop-Api")),
		ghProject("platform", ghApp("Acme", "main", "Shop-Web", "shop-api", "Shop-API"), ghApp("acme-old", "main", "shop-api")),
		ghProject("lab", ghApp("acme", "other", "old-tool"), ghToken("acme-labs", "old-tool")),
		ghProject("museum", ghToken("ACME", "Old-Tool"), ghToken("Acme-Labs", "old-tool")),
		config.AgentConfig{Name: "plain"},
	)
	want := runner.GitHubRepos{
		Covered: []runner.CoveredRepo{{Repo: "acme/docs-site"}, {Repo: "acme/shop-web"}},
		Elsewhere: []runner.ElsewhereRepo{
			// Only on personal tokens.
			{Repo: "acme-labs/old-tool", Projects: []string{"lab", "museum"}, Why: runner.RepoOnToken},
			// This project's own; another project's App does not change that.
			{Repo: "acme-old/old-tool", Projects: []string{"shop"}, Why: runner.RepoOnToken},
			{Repo: "acme-old/shop-api", Projects: []string{"shop"}, Why: runner.RepoOnToken},
			// A project reaches it with an App, so it can be watched once it is listed.
			{Repo: "acme/old-tool", Projects: []string{"lab", "museum"}, Why: runner.RepoNotListed},
			{Repo: "Acme/Shop-API", Projects: []string{"platform"}, Why: runner.RepoNotListed},
		},
	}
	for range 20 { // the projects come in another order each time
		if got := listFor(t, pj, "shop"); !reflect.DeepEqual(got, want) {
			t.Fatalf("shop:\n got %+v\nwant %+v", got, want)
		}
	}
	if got := listFor(t, ghProjects(ghProject("shop", ghApp("acme", "main", "shop-web"))), "shop"); len(got.Covered) != 1 || len(got.Elsewhere) != 0 {
		t.Errorf("one project alone: %+v", got)
	}
}

func TestReposElsewhereIsBounded(t *testing.T) {
	list := []config.AgentConfig{ghProject("shop", ghApp("acme", "main", "shop-web"))}
	for i := range 21 {
		var repos []string
		for j := range 100 {
			repos = append(repos, fmt.Sprintf("r-%02d-%02d", i, j))
		}
		list = append(list, ghProject(fmt.Sprintf("p-%02d", i), ghApp("acme", "main", repos...)))
	}
	said := ""
	repos, err := appsGitHubRepos(ghProjects(list...), noStore{}, nil, func(f string, a ...any) { said += fmt.Sprintf(f, a...) + "\n" })("shop", "fixture")
	got := repos.Elsewhere
	if err != nil || len(got) == 0 {
		t.Fatalf("%d repositories, %v", len(got), err)
	}
	if len(got) != 2000 || got[0].Repo != "acme/r-00-00" || got[1999].Repo != "acme/r-19-99" {
		t.Fatalf("%d repositories, %+v to %+v; want the first 2000 by name", len(got), got[0], got[len(got)-1])
	}
	if strings.Count(said, "\n") != 1 || !strings.Contains(said, "shop") || !strings.Contains(said, " 100 ") {
		t.Errorf("said %q; want one line with the 100 left out", said)
	}
	// A list that just fits is not cut.
	said = ""
	if _, err := appsGitHubRepos(ghProjects(list[:21]...), noStore{}, nil, func(f string, a ...any) { said += f })("shop", "fixture"); err != nil || said != "" {
		t.Errorf("2000 repositories: %v, said %q", err, said)
	}
}

// What cannot be read is an error, never "nothing elsewhere".
func TestReposUnreadIsAnError(t *testing.T) {
	pj := ghProjects(ghProject("shop", ghApp("acme", "main", "shop-web")))
	if _, err := appsGitHubRepos(pj, noStore{}, nil, t.Logf)("gone", "fixture"); !errors.Is(err, apps.ErrNoProject) {
		t.Errorf("a project that is gone: %v", err)
	}
	pj.damaged = errors.New("line 3")
	if got, err := appsGitHubRepos(pj, noStore{}, nil, t.Logf)("shop", "fixture"); err == nil || !strings.Contains(err.Error(), "line 3") || got.Covered != nil {
		t.Errorf("a damaged projects file: %+v, %v", got, err)
	}
}

// watchRig is an engine whose clock the test moves, with the GitHub fixture app
// on and approved in each of its projects, in their order, a minute apart.
type watchRig struct {
	t    *testing.T
	pj   *fakeAppsProjects
	eng  *appsEngine
	from time.Time
	past atomic.Int64 // how far the clock was moved since
	in   map[string]store.Instance
	runs int
}

// now stands still between two waits, so two projects can be made at one time.
func (g *watchRig) now() time.Time { return g.from.Add(time.Duration(g.past.Load())) }

func (g *watchRig) wait(d time.Duration) { g.past.Add(int64(d)) }

func newWatchRig(t *testing.T, apart time.Duration, projects ...config.AgentConfig) *watchRig {
	t.Helper()
	d, _, _ := appsTestDeps(t)
	g := &watchRig{t: t, pj: ghProjects(projects...), in: map[string]store.Instance{},
		from: time.Now().Add(time.Minute)} // approveFixture approves by the real clock: never after this one
	d.projects, d.catalog, d.now = g.pj, githubFixture(t), g.now
	g.eng = startApps(d)
	t.Cleanup(func() { g.eng.Begin(); g.eng.Wait(5 * time.Second) })
	g.eng.Sched.Stop() // the tests write the runs
	g.eng.Store.SetClock(g.now)
	for _, p := range projects {
		g.in[p.Name] = approveFixture(t, g.eng, enableFixtureIn(t, g.eng.Svc, p.Name))
		g.wait(apart)
	}
	return g
}

// ran writes a run of the app in project that ended ago.
func (g *watchRig) ran(project, trigger, state string, ago time.Duration) {
	g.t.Helper()
	g.runs++
	end := g.now().Add(-ago)
	r := store.Run{ID: fmt.Sprintf("%016x", g.runs), InstanceID: g.in[project].ID, Trigger: trigger, State: state,
		NeedsHash: g.in[project].NeedsHash, CreatedAt: end.Add(-time.Minute), StartedAt: end.Add(-time.Minute), EndedAt: end}
	if state == store.StateRunning {
		r.EndedAt = time.Time{}
	}
	g.must(g.eng.Store.InsertRun(r))
}

func (g *watchRig) handled(project string) map[string]string {
	g.t.Helper()
	got, err := appsGitHubRepos(g.pj, g.eng.Store, g.eng.Svc.Live, g.t.Logf)(project, "fixture")
	if err != nil {
		g.t.Fatal(err)
	}
	out := map[string]string{}
	for _, c := range got.Covered {
		out[c.Repo] = c.HandledBy
	}
	return out
}

func (g *watchRig) must(err error) {
	g.t.Helper()
	if err != nil {
		g.t.Fatal(err)
	}
}

func TestCoveredTwice(t *testing.T) {
	const ok, failed, hour = store.StateSucceeded, store.StateFailed, time.Hour
	first := ghProject("first", ghApp("Acme", "main", "Shop-Web", "shop-api"))
	second := ghProject("second", ghApp("acme", "main", "shop-web", "docs-site"))
	good := func(g *watchRig) { g.ran("first", "schedule", ok, hour) }
	for name, c := range map[string]struct {
		first   config.AgentConfig // zero: first
		change  func(g *watchRig)
		handled bool // the first one's shop-web is left to it
	}{
		"it works": {change: good, handled: true},
		"a run is going on now": {handled: true, change: func(g *watchRig) {
			good(g)
			g.ran("first", "schedule", store.StateRunning, 0)
		}},
		"slots were skipped since": {handled: true, change: func(g *watchRig) {
			good(g)
			g.ran("first", "schedule", store.StateSkipped, 0)
		}},
		"a run the person asked for": {handled: true, change: func(g *watchRig) { g.ran("first", "now", ok, hour) }},
		"off": {change: func(g *watchRig) {
			good(g)
			g.must(g.eng.Svc.Disable("first", "fixture", "web"))
		}},
		"paused": {change: func(g *watchRig) {
			good(g)
			g.must(g.eng.Store.SetPaused(g.in["first"].ID, apps.PausedBudgetCeiling, "the month's limit"))
		}},
		"in trial": {change: func(g *watchRig) {
			good(g)
			g.must(g.eng.Svc.Disable("first", "fixture", "web"))
			g.must(g.eng.Store.ClearApproval(g.in["first"].ID))
			g.in["first"] = enableFixtureIn(g.t, g.eng.Svc, "first")
			if r, err := g.eng.Svc.Request(g.in["first"].ID); err != nil || r.State != permission.Trial {
				g.t.Fatalf("not in trial: %+v, %v", r, err)
			}
		}},
		"ended": {change: func(g *watchRig) {
			g.wait(91 * 24 * hour)
			good(g)
		}},
		"stopped": {change: func(g *watchRig) {
			good(g)
			r, err := g.eng.Svc.Request(g.in["first"].ID)
			g.must(err)
			if done, err := g.eng.Store.MoveRequest(r.ID, permission.Approved, permission.Stopped, g.now()); err != nil || !done {
				g.t.Fatalf("MoveRequest: %v, %v", done, err)
			}
		}},
		"always failing": {change: func(g *watchRig) {
			g.ran("first", "schedule", ok, 5*hour)
			g.ran("first", "schedule", failed, hour)
		}},
		"only a trial worked since": {change: func(g *watchRig) {
			g.ran("first", "schedule", failed, 5*hour)
			g.ran("first", store.TriggerTrial, ok, hour)
		}},
		"never run":            {change: func(g *watchRig) {}},
		"no run for a day":     {change: func(g *watchRig) { g.ran("first", "schedule", ok, handledWithin+time.Minute) }},
		"the clock went back":  {change: func(g *watchRig) { g.ran("first", "schedule", ok, -hour) }},
		"another App":          {change: good, first: ghProject("first", ghApp("acme", "other", "shop-web", "shop-api"))},
		"a personal token":     {change: good, first: ghProject("first", ghToken("acme", "shop-web"), ghApp("acme-labs", "main", "old-tool"))},
		"another repository":   {change: good, first: ghProject("first", ghApp("acme", "main", "shop-api"))},
		"another owner's":      {change: good, first: ghProject("first", ghApp("acme-labs", "main", "shop-web"))},
		"the App was replaced": {change: func(g *watchRig) { good(g); g.pj.clients["main"] = "Iv1.new" }},
		"a repository waits for a confirm": {change: func(g *watchRig) {
			good(g)
			g.pj.set(ghProject("first", ghApp("acme", "main", "shop-web", "shop-api", "old-tool")))
		}},
		// An upgrade that failed leaves it on, and every run of it is refused.
		"left at another version": {change: func(g *watchRig) {
			good(g)
			in := g.in["first"]
			in.Version = "0.9.0"
			g.must(g.eng.Store.UpdateInstance(in))
		}},
		// Neither of these two changes what was approved: only the run fails.
		"its project no longer lets apps read it": {change: func(g *watchRig) {
			good(g)
			p := first
			p.GitHub = &config.GitHubBinding{Owners: first.GitHub.Owners}
			g.pj.set(p)
		}},
		"a website of another step is no longer allowed": {change: func(g *watchRig) {
			good(g)
			p := first
			p.EgressAllow = nil
			g.pj.set(p)
		}},
		"its choices cannot be read": {change: func(g *watchRig) {
			good(g)
			in := g.in["first"]
			in.Picks = `{"code":`
			g.must(g.eng.Store.UpdateInstance(in))
		}},
		"its project is gone": {change: func(g *watchRig) {
			good(g)
			g.pj.mu.Lock()
			delete(g.pj.projects, "first")
			g.pj.mu.Unlock()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := c.first
			if f.Name == "" {
				f = first
			}
			g := newWatchRig(t, time.Minute, f, second)
			g.ran("second", "schedule", ok, hour) // that the later one works says nothing
			c.change(g)
			want := map[string]string{"acme/shop-web": "", "acme/docs-site": ""}
			if c.handled {
				want["acme/shop-web"] = "first"
			}
			if got := g.handled("second"); !reflect.DeepEqual(got, want) {
				t.Errorf("second: %v, want %v", got, want)
			}
			if _, there := g.pj.projects["first"]; there {
				for repo, by := range g.handled("first") {
					if by != "" {
						t.Errorf("first leaves %s to %s; want nothing left to a later one", repo, by)
					}
				}
			}
		})
	}
}

// Of several, the first one made that works watches it; made at the same time,
// the smaller id. One of them always does.
func TestCoveredByMany(t *testing.T) {
	project := func(name string) config.AgentConfig { return ghProject(name, ghApp("acme", "main", "shop-web")) }
	by := func(g *watchRig) map[string]string {
		out := map[string]string{}
		for name := range g.in {
			out[name] = g.handled(name)["acme/shop-web"]
		}
		return out
	}
	t.Run("the first that works", func(t *testing.T) {
		g := newWatchRig(t, time.Minute, project("z"), project("m"), project("a"))
		for _, p := range []string{"z", "m", "a"} {
			g.ran(p, "schedule", store.StateSucceeded, 2*time.Hour)
		}
		if got := by(g); !reflect.DeepEqual(got, map[string]string{"z": "", "m": "z", "a": "z"}) {
			t.Errorf("handled by %v", got)
		}
		g.ran("z", "schedule", store.StateFailed, time.Hour)
		if got := by(g); !reflect.DeepEqual(got, map[string]string{"z": "", "m": "", "a": "m"}) {
			t.Errorf("after z failed: handled by %v", got)
		}
	})
	t.Run("made at the same time", func(t *testing.T) {
		g := newWatchRig(t, 0, project("a"), project("b"))
		if a, b := g.in["a"].CreatedAt, g.in["b"].CreatedAt; !a.Equal(b) {
			t.Fatalf("made at %s and %s; want one time", a, b)
		}
		lo, hi := "a", "b"
		if g.in["b"].ID < g.in["a"].ID {
			lo, hi = hi, lo
		}
		for _, p := range []string{"a", "b"} {
			g.ran(p, "schedule", store.StateSucceeded, time.Hour)
		}
		if got := by(g); !reflect.DeepEqual(got, map[string]string{lo: "", hi: lo}) {
			t.Errorf("handled by %v, ids %s %s", got, g.in["a"].ID, g.in["b"].ID)
		}
	})
}

// failingStore is the apps store with reads that fail.
type failingStore struct {
	*store.Store
	list, runs error
}

func (s failingStore) ListInstances() ([]store.Instance, error) {
	if s.list != nil {
		return nil, s.list
	}
	return s.Store.ListInstances()
}

func (s failingStore) ListStartedRuns(id string, limit int) ([]store.Run, error) {
	if s.runs != nil {
		return nil, s.runs
	}
	return s.Store.ListStartedRuns(id, limit)
}

// What is not known of the other projects never leaves a repository to them.
func TestCoveredWhenTheStoreFails(t *testing.T) {
	g := newWatchRig(t, time.Minute, ghProject("first", ghApp("acme", "main", "shop-web")), ghProject("second", ghApp("acme", "main", "shop-web")))
	g.ran("first", "schedule", store.StateSucceeded, time.Hour)
	for name, st := range map[string]failingStore{
		"works":     {Store: g.eng.Store},
		"instances": {Store: g.eng.Store, list: errors.New("disk I/O error")},
		"runs":      {Store: g.eng.Store, runs: errors.New("disk I/O error")},
	} {
		said := ""
		got, err := appsGitHubRepos(g.pj, st, g.eng.Svc.Live, func(f string, a ...any) { said += fmt.Sprintf(f, a...) })("second", "fixture")
		want := []runner.CoveredRepo{{Repo: "acme/shop-web"}}
		if name == "works" {
			want[0].HandledBy = "first"
		}
		if err != nil || !slices.Equal(got.Covered, want) || strings.Contains(said, "disk I/O error") != (name != "works") {
			t.Errorf("%s: %+v, %v, said %q; want %+v", name, got.Covered, err, said, want)
		}
	}
}

// An app that reads the same repositories for something else watches nothing for
// this one.
func TestCoveredByTheSameAppOnly(t *testing.T) {
	g := newWatchRig(t, time.Minute, ghProject("first", ghApp("acme", "main", "shop-web")), ghProject("second", ghApp("acme", "main", "shop-web")))
	g.ran("first", "schedule", store.StateSucceeded, time.Hour)
	later := g.in["second"]
	later.ID, later.App, later.CreatedAt = "00000000000000ff", "other", g.now()
	g.must(g.eng.Store.InsertInstance(later))
	for app, want := range map[string]string{"fixture": "first", "other": ""} {
		got, err := appsGitHubRepos(g.pj, g.eng.Store, g.eng.Svc.Live, t.Logf)("second", app)
		if err != nil || len(got.Covered) != 1 || got.Covered[0].HandledBy != want {
			t.Errorf("%s: %+v, %v; want handled by %q", app, got.Covered, err, want)
		}
	}
}

// The gate stays open when what the app needs cannot be worked out: that is no
// answer either, whatever else is known of it.
func TestCoveredWhenTheNeedsAreUnknown(t *testing.T) {
	g := newWatchRig(t, time.Minute, ghProject("first", ghApp("acme", "main", "shop-web")), ghProject("second", ghApp("acme", "main", "shop-web")))
	g.ran("first", "schedule", store.StateSucceeded, time.Hour)
	for want, change := range map[string]func(*apps.Live){
		"first": func(*apps.Live) {},
		"":      func(lv *apps.Live) { lv.Hash = "" },
	} {
		live := func(in store.Instance) apps.Live {
			lv := g.eng.Svc.Live(in)
			change(&lv)
			return lv
		}
		got, err := appsGitHubRepos(g.pj, g.eng.Store, live, t.Logf)("second", "fixture")
		if err != nil || len(got.Covered) != 1 || got.Covered[0].HandledBy != want {
			t.Errorf("%+v, %v; want handled by %q", got.Covered, err, want)
		}
	}
}

// No lock of the projects is held while the store or an approval is read: a save
// must not wait for a store that waits.
func TestReposHoldNoProjectLock(t *testing.T) {
	g := newWatchRig(t, time.Minute, ghProject("first", ghApp("acme", "main", "shop-web")), ghProject("second", ghApp("acme", "main", "shop-web")))
	g.ran("first", "schedule", store.StateSucceeded, time.Hour)
	asked := 0
	free := func() {
		asked++
		if !g.pj.mu.TryLock() {
			t.Error("the lock of the projects is held")
			return
		}
		g.pj.mu.Unlock()
	}
	_, err := appsGitHubRepos(g.pj, lockStore{g.eng.Store, free}, func(in store.Instance) apps.Live { free(); return g.eng.Svc.Live(in) }, t.Logf)("second", "fixture")
	if err != nil || asked != 3 {
		t.Fatalf("asked %d times, %v; want the instances, the runs and the approval of the first", asked, err)
	}
}

type lockStore struct {
	*store.Store
	free func()
}

func (s lockStore) ListInstances() ([]store.Instance, error) {
	s.free()
	return s.Store.ListInstances()
}

func (s lockStore) ListStartedRuns(id string, limit int) ([]store.Run, error) {
	s.free()
	return s.Store.ListStartedRuns(id, limit)
}

// The engine as serve wires it: the step box of a GitHub step finds the file.
func TestStepBoxFindsTheListOfRepositories(t *testing.T) {
	r := newApprovalRigWith(t, func(d *appsDeps, pj *fakeAppsProjects) {
		d.catalog = githubFixture(t)
		pj.clients = map[string]string{"main": "Iv1.abc"}
		pj.projects["proj"] = ghProject("proj", ghApp("acme", "main", "shop-web"))
		pj.projects["lab"] = ghProject("lab", ghApp("acme", "main", "old-tool"))
	})
	_, ended := r.start()
	files, err := filepath.Glob(filepath.Join(r.eng.deps.layer.stateRoot, "boxstate", ".appsteps", "*", "collect", "in", "_github", "repos.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("%v, %v; want one repos.json", files, err)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var got runner.GitHubRepos
	want := runner.GitHubRepos{Version: 1, Covered: []runner.CoveredRepo{{Repo: "acme/shop-web"}},
		Elsewhere: []runner.ElsewhereRepo{{Repo: "acme/old-tool", Projects: []string{"lab"}, Why: runner.RepoNotListed}}}
	if err := json.Unmarshal(b, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the box found %s (%v)\nwant %+v", b, err, want)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "step.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-ended
}

// What the page may offer to add: only what another project has, with who has it and
// through which App. A repository of this project's token alone is no other project's.
func TestAppsWebReposElsewhere(t *testing.T) {
	all := []config.AgentConfig{
		ghProject("proj", ghApp("acme", "main", "shop-web"), ghToken("acme-ops", "old-tool", "docs-site")),
		ghProject("shop", ghApp("Acme", "main", "Shop-Web", "Shop-Api"), ghApp("acme-ops", "other", "docs-site")),
		ghProject("docs", ghApp("acme", "other", "shop-api"), ghToken("acme", "docs-site")),
	}
	want := []web.AppRepoElsewhere{
		{Repo: "acme-ops/docs-site", Projects: []string{"shop"}, OnToken: true, Apps: []string{"other"}},
		{Repo: "acme/docs-site", Projects: []string{"docs"}, OnToken: true},
		{Repo: "acme/shop-api", Projects: []string{"docs", "shop"}, Apps: []string{"other", "main"}},
	}
	if got := webReposElsewhere(all, "proj"); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v; want %+v", got, want)
	}
}

//go:build appsfixture

package main

// The "github" mode of the apps fixture: the shipped app that reads GitHub, in
// projects of a made-up owner. The projects are real ones of the throwaway data
// folder, made here when they are not there yet, so every press that changes a
// project (Allow for apps, Allow it, Add them) and both editors really work.
//
// The kit's config.json names a GitHub App "main" and a GitHub token "pat". The key
// file of the App need not be there: then nothing can ask GitHub, and "GitHub could
// not be asked now" is what every check says.
//
// The report is what the app's own scripts wrote about a made-up state
// (testdata/appsfixture-github).

import (
	"embed"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/web"
)

//go:embed testdata/appsfixture-github
var fxGitHubFiles embed.FS

const fxOwner = "acme"

var fxAllRepos = []string{"docs-site", "old-tool", "shop-api", "shop-web"}

// fxGitHubProject is one project of the "github" world.
type fxGitHubProject struct {
	name  string
	repos []string
	token bool // reached with the personal access token, not with the App
	ready bool // apps may read the alerts, and the website the app reaches is allowed
	seed  string
	// late changes the project after the app was approved in it.
	late func(p *config.AgentConfig)
}

func fxGitHubList() []fxGitHubProject {
	return []fxGitHubProject{
		// The Turn on dialog: what is missing, all well, and a token only.
		{name: "fx-gh-new", repos: []string{"shop-api", "shop-web"}},
		{name: "fx-gh-ready", repos: fxAllRepos, ready: true},
		{name: "fx-gh-token", repos: []string{"shop-web"}, token: true, ready: true},
		// The card.
		{name: "fx-gh-trial", repos: fxAllRepos, ready: true, seed: "trial"},
		{name: "fx-gh-needs", repos: fxAllRepos, ready: true, seed: "needs"},
		{name: "fx-gh-added", repos: []string{"old-tool", "shop-api", "shop-web"}, ready: true, seed: "quiet",
			late: func(p *config.AgentConfig) { p.GitHub.Owners[0].Repos = fxAllRepos }},
		{name: "fx-gh-lost", repos: fxAllRepos, ready: true, seed: "quiet",
			late: func(p *config.AgentConfig) { p.GitHub.AppPermissions = nil }},
		{name: "fx-gh-failed", repos: fxAllRepos, ready: true, seed: "failed"},
	}
}

func (p fxGitHubProject) config() config.AgentConfig {
	o := config.GitHubOwner{Owner: fxOwner, App: "main", Repos: p.repos}
	if p.token {
		o.App, o.Token = "", "pat"
	}
	c := config.AgentConfig{Name: p.name, Bin: "claude", Runtime: config.RuntimeBox, GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{o}}}
	if p.ready {
		c.GitHub.AppPermissions = map[string]string{"vulnerability_alerts": "read"}
		c.EgressAllow = []string{"www.cisa.gov"}
	}
	return c
}

// fxGitHubStore is what the seed needs of the real projects (*web.ProfileManager).
type fxGitHubStore interface {
	appsProjects
	Save(config.AgentConfig) error
}

// newGitHubFixture builds the hooks of the "github" mode.
func newGitHubFixture() *appsFixtureHooks {
	engaged := false
	return &appsFixtureHooks{
		Deps: func(d *appsDeps) {
			if !fxIsHome(d.dataDir) {
				log.Printf("apps fixture: refused: %s has no %s file, so it is not a fixture home; running as normal", d.dataDir, fxHomeMarker)
				return
			}
			engaged = true
			d.catalog, d.now = catalog.Default(), fxNow
		},
		Sched: func(c *schedule.Config) {
			if engaged {
				c.Clock, c.Location = fxClock{}, time.Local
			}
		},
		Web: func(w *web.AppsEngine) {
			if engaged {
				w.Now, w.Location, w.StepMints = fxNow, time.Local, fxGitHubMints
			}
		},
		Seed: func(e *appsEngine) (bool, error) {
			if !engaged {
				return false, nil
			}
			e.Store.SetClock(fxNow)
			return true, fxSeedGitHub(e)
		},
	}
}

// fxGitHubApp is the name of the app of the catalog that reads GitHub.
func fxGitHubApp(c *catalog.Catalog) (string, error) {
	list, err := c.List()
	if err != nil {
		return "", err
	}
	for _, a := range list {
		for _, s := range a.Manifest.Sources {
			if s.GitHub != nil {
				return a.Name, nil
			}
		}
	}
	return "", errors.New("no app of the catalog reads GitHub")
}

func fxSeedGitHub(e *appsEngine) error {
	if e.Svc == nil || e.Store == nil {
		return errors.New("the apps store is not open")
	}
	projects, ok := e.deps.projects.(fxGitHubStore)
	if !ok {
		return errors.New("these projects cannot be saved")
	}
	app, err := fxGitHubApp(e.Svc.Catalog())
	if err != nil {
		return err
	}
	f := &fx{e: e, svc: e.Svc, st: e.Store, dir: e.deps.dataDir}
	list := fxGitHubList()
	for _, p := range list {
		if _, _, have := projects.GetWithBindings(p.name); have {
			continue
		}
		if err := projects.Save(p.config()); err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
	}
	for _, p := range list {
		if p.seed == "" {
			continue
		}
		if _, err := f.st.FindInstance(p.name, app); err == nil {
			continue // seeded by an earlier start
		}
		if err := f.seedGitHub(p, app); err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
		if p.late == nil {
			continue
		}
		c := p.config()
		p.late(&c)
		if err := projects.Save(c); err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
		in, err := f.st.FindInstance(p.name, app)
		if err == nil {
			err = f.svc.BeforeTrial(in) // it pauses an app that was not allowed all of what the project has now
		}
		if err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
	}
	return nil
}

func (f *fx) seedGitHub(p fxGitHubProject, app string) error {
	res, pw, err := f.svc.PreviewPower(p.name, app, nil, nil)
	if err != nil {
		return err
	}
	in, err := f.svc.EnableTerm(p.name, app, nil, nil, nil, apps.Shown{NeedsHash: res.NeedsHash, PowerDigest: pw.Digest()}, permission.Term90Days, "fixture")
	if err != nil {
		return err
	}
	trial := f.gitHubRun(in, store.TriggerTrial, fxBase.Add(-32*time.Hour), "step-fxgithub")
	if p.seed == "trial" {
		return f.err
	}
	if err := f.approve(in, trial); err != nil {
		return err
	}
	last := f.gitHubRun(in, "schedule", fxBase.Add(-43*time.Minute), "step-fxgithub-some")
	if p.seed == "failed" {
		at := fxBase.Add(-23 * time.Minute)
		r := f.run(in, fxRun{trigger: "now", state: store.StateFailed, class: "crash", reason: "the findings of this run cannot be read", at: at, dur: 2 * time.Minute,
			tunnels: fxGitHubTunnels(), steps: fxGitHubSteps("step-fxgithub")})
		f.files(in, r, map[string]map[string][]byte{"report": {"report.md": []byte("# Security alerts\n"), "report.json": []byte("{}")}})
	}
	if p.seed == "quiet" {
		// Its last list is answered: nothing waits for the person but what the card says.
		f.files(in, last, map[string]map[string][]byte{"report": {"report.md": []byte("# Security alerts\n\nNothing needs you.\n"), "report.json": []byte(`{"findings": []}`)}})
	}
	return f.err
}

func fxGitHubTunnels() map[string]int {
	return map[string]int{"api.github.com": 11, "www.cisa.gov": 1}
}

func fxGitHubSteps(principal string) []fxStep {
	return []fxStep{
		{id: "collect", state: store.StateSucceeded, class: "ok", principal: principal},
		{id: "rank", state: store.StateSucceeded, class: "ok"},
		{id: "report", state: store.StateSucceeded, class: "ok"},
	}
}

// gitHubRun is a finished run with the report of testdata.
func (f *fx) gitHubRun(in store.Instance, trigger string, at time.Time, principal string) store.Run {
	r := f.run(in, fxRun{trigger: trigger, state: store.StateSucceeded, at: at, dur: 3 * time.Minute, tunnels: fxGitHubTunnels(), steps: fxGitHubSteps(principal)})
	kept := map[string][]byte{}
	for _, name := range []string{"report.md", "report.json"} {
		b, err := fxGitHubFiles.ReadFile("testdata/appsfixture-github/" + name)
		if err != nil {
			f.fail(err)
		}
		kept[name] = b
	}
	f.files(in, r, map[string]map[string][]byte{"report": kept})
	return r
}

// fxGitHubMints are the tokens of the step principals the seed names: some that were
// minted and ended with their step, and for one run also some that were refused.
func fxGitHubMints(_ string, sessions []string, limit int) ([]broker.Row, error) {
	var out []broker.Row
	add := func(outcome broker.Outcome, n int) {
		out = append(out, slices.Repeat([]broker.Row{{Time: fxBase, Provider: broker.ProviderGitHub, Subject: fxOwner, Repos: len(fxAllRepos), Outcome: outcome}}, n)...)
	}
	for _, s := range sessions {
		switch s {
		case "step-fxgithub":
			add(broker.OutcomeMinted, 2)
			add(broker.OutcomeRevoked, 2)
		case "step-fxgithub-some":
			add(broker.OutcomeMinted, 3)
			add(broker.OutcomeRevoked, 3)
			add(broker.OutcomeGitHubError, 1)
		}
	}
	return out[:min(len(out), max(limit, 0))], nil
}

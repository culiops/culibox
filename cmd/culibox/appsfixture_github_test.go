//go:build appsfixture

package main

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/findings"
	"github.com/culiops/culibox/internal/apps/needs"
	appstore "github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/store"
	"github.com/culiops/culibox/internal/web"
)

// The "github" mode shows what its projects are for, on real projects of the data folder, and a second start adds nothing.
func TestAppsFixtureGitHubMode(t *testing.T) {
	prev := appsFixture
	defer func() { appsFixture = prev }()
	d, _, _ := appsTestDeps(t)
	markFixtureHome(t, d.dataDir)
	start := func() (*appsEngine, *web.ProfileManager) {
		t.Helper()
		appsFixture = newGitHubFixture()
		profiles, err := store.Open(filepath.Join(d.dataDir, "profiles.json"))
		if err != nil {
			t.Fatal(err)
		}
		pm := web.NewProfileManager(nil, nil, config.RuntimeBox, nil, profiles, func([]config.AgentConfig) {})
		pm.SetGitHubApps([]config.GitHubApp{{Name: "main", ClientID: "Iv1.fixture"}})
		pm.SetStaticTokens([]config.StaticToken{{Name: "pat", Provider: "github"}})
		dd := d
		dd.projects = pm
		return startApps(dd), pm
	}
	eng, pm := start()
	app, err := fxGitHubApp(eng.Svc.Catalog())
	if err != nil {
		t.Fatal(err)
	}
	missing := func(project string) (out []string) {
		t.Helper()
		res, err := eng.Svc.PreviewAcked(project, app, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", project, err)
		}
		for _, u := range res.Unmet {
			out = append(out, u.Kind)
		}
		return out
	}
	for project, want := range map[string][]string{
		"fx-gh-new": {needs.UnmetEgress, needs.UnmetGitHubPermission}, "fx-gh-ready": nil, "fx-gh-token": {needs.UnmetGitHubToken},
		"fx-gh-lost": {needs.UnmetGitHubPermission}, "fx-gh-added": nil,
	} {
		got := missing(project)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s misses %v, want %v", project, got, want)
		}
	}
	instance := func(project string) appstore.Instance {
		t.Helper()
		in, err := eng.Store.FindInstance(project, app)
		if err != nil {
			t.Fatalf("%s: %v", project, err)
		}
		return in
	}
	for project, want := range map[string]permission.State{"fx-gh-trial": permission.Trial, "fx-gh-needs": permission.Approved, "fx-gh-failed": permission.Approved, "fx-gh-added": permission.Approved} {
		if q, err := eng.Store.LatestRequest(instance(project).ID); err != nil || q.State != want {
			t.Errorf("%s: %v %v, want %s", project, q.State, err, want)
		}
	}
	if in := instance("fx-gh-added"); in.Paused != apps.PausedNeedReconfirm {
		t.Errorf("fx-gh-added is paused %q (%s)", in.Paused, in.PauseReason)
	}
	runs, err := eng.Store.ListRuns(instance("fx-gh-failed").ID, 10)
	if err != nil || len(runs) != 3 || runs[0].State != appstore.StateFailed || runs[0].Class != "crash" {
		t.Fatalf("fx-gh-failed: %v %+v", err, runs)
	}
	steps, err := eng.Store.ListSteps(runs[0].ID)
	if err != nil || slices.ContainsFunc(steps, func(s appstore.Step) bool { return s.State != appstore.StateSucceeded }) {
		t.Errorf("fx-gh-failed: %v, a step failed in %+v", err, steps)
	}
	f, err := fxGitHubFiles.Open("testdata/appsfixture-github/report.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if list, err := findings.Parse(f); err != nil || len(findings.NeedsYou(list)) != 3 {
		t.Errorf("the report: %v, %d need the person", err, len(findings.NeedsYou(list)))
	}
	rows, _ := fxGitHubMints("", []string{"step-fxgithub-some"}, 100)
	if n := len(rows); n != 7 || rows[0].Provider != broker.ProviderGitHub {
		t.Errorf("%d rows: %+v", n, rows)
	}

	before := len(pm.All())
	eng.Begin()
	eng.Wait(5 * time.Second)
	eng, pm = start()
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	if again, err := eng.Store.ListInstances(); err != nil || len(again) != 5 || len(pm.All()) != before {
		t.Errorf("a second start: %v, %d instances and %d projects, had 5 and %d", err, len(again), len(pm.All()), before)
	}
}

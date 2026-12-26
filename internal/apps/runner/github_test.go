package runner

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/ghapp"
)

// A code step whose source reads GitHub gets the project's owners, each with its
// repositories and what the source asks for, from the needs the run was let start
// with; no other step does, and the step itself holds no GitHub token.

const hubToken = "ghs_test"

func acmeOwner() needs.GitHubOwner {
	return needs.GitHubOwner{Owner: "acme", App: "main", ClientID: "Iv1.abc", Repos: []string{"shop-web", "docs-site", "shop-api"}}
}

func labsOwner() needs.GitHubOwner {
	return needs.GitHubOwner{Owner: "acme-labs", App: "labs", ClientID: "Iv1.def", Repos: []string{"old-tool"}}
}

// acmeGitHub is what a step may read of acmeOwner.
func acmeGitHub() StepGitHub {
	return StepGitHub{Owner: "acme", App: "main", ClientID: "Iv1.abc", Repos: []string{"docs-site", "shop-api", "shop-web"},
		Permissions: []string{"contents:read", "vulnerability_alerts:read"}}
}

// newGitHubRig is a run rig whose app has the source "code", which reads GitHub,
// for the named steps, in a project with these owners. Its check reads a public list
// (the source "lists": a website and nothing else) unless it is named. The app is
// confirmed and approved.
func newGitHubRig(t *testing.T, owners []needs.GitHubOwner, steps ...string) *runRig {
	t.Helper()
	r := newRunRig(t)
	m := *r.app.Manifest
	m.Sources = maps.Clone(m.Sources)
	m.Sources["code"] = manifest.Source{Label: "GitHub", Egress: slices.Clone(manifest.GitHubHosts),
		GitHub: &manifest.GitHubNeed{Permissions: map[string]string{"contents": "read", "vulnerability_alerts": "read"}}}
	m.Sources["lists"] = manifest.Source{Label: "Public list", Egress: []string{"www.cisa.gov"}}
	m.Steps = slices.Clone(m.Steps)
	for i, st := range m.Steps {
		if slices.Contains(steps, st.ID) {
			m.Steps[i].Sources = "code"
		} else if st.ID == "check" {
			m.Steps[i].Sources = "lists"
		}
	}
	app := *r.app
	app.Manifest = &m
	r.app = &app
	r.runner.cfg.App = func(string) (*catalog.App, bool) { return &app, true }
	r.setProject(func(p *needs.Project) {
		p.GitHub = needs.GitHubAccess{Owners: owners, Ceiling: map[string]string{"contents": "write", "vulnerability_alerts": "read"}}
	})
	r.sourcesOn(`["code","demo","lists"]`)
	if slices.Contains(steps, "collect") {
		r.play["collect"] = r.collectWith(`{"count":3}`) // no paid source of its own then
	}
	r.confirm()
	return r
}

func (r *runRig) sourcesOn(list string) {
	r.t.Helper()
	in := r.instance()
	in.SourcesOn = list
	if err := r.st.UpdateInstance(in); err != nil {
		r.t.Fatal(err)
	}
}

// grantOf is what the broker principal of this step row may mint; false: it had none.
func (r *runRig) grantOf(st store.Step) (BrokerGrant, bool) {
	i := slices.IndexFunc(r.br.grantList(), func(g BrokerGrant) bool { return g.ID == st.Principal })
	if i < 0 {
		return BrokerGrant{}, false
	}
	return r.br.grantList()[i], true
}

func TestGitHubGrant(t *testing.T) {
	r := newGitHubRig(t, []needs.GitHubOwner{labsOwner(), acmeOwner(), {Owner: "acme-old", Token: true, Repos: []string{"old-tool"}}}, "report")
	if err := r.st.SetStateVersion(testInst, "0.9.0"); err != nil { // so the migration runs too
		t.Fatal(err)
	}
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)

	labs := StepGitHub{Owner: "acme-labs", App: "labs", ClientID: "Iv1.def", Repos: []string{"old-tool"}, Permissions: acmeGitHub().Permissions}
	steps := r.steps(row.ID)
	if len(steps) != 5 {
		t.Fatalf("steps %v, want the migration and four", slices.Collect(maps.Keys(steps)))
	}
	hosts := map[string][]string{"collect": {"ce.us-east-1.amazonaws.com", "sts.us-east-1.amazonaws.com"},
		"check": {"www.cisa.gov"}, "report": {"api.github.com"}} // the row of an agent step names no principal
	for id, rows := range steps {
		g, has := r.grantOf(rows[0])
		switch id {
		case "collect":
			if len(g.AWS) != 1 || len(g.GitHub) != 0 {
				t.Errorf("%s: %+v, want its AWS connection and no GitHub", id, g)
			}
		case "report":
			if len(g.AWS) != 0 || !reflect.DeepEqual(g.GitHub, []StepGitHub{acmeGitHub(), labs}) || g.Instance != testInst || g.Project != "demo" ||
				g.Approval.RequestID != r.record().ID {
				t.Errorf("%s: %+v, want the two owners on an App, under the approval of the run", id, g)
			}
			if rows[0].NotNarrowed {
				t.Errorf("%s: a GitHub token is always limited: %+v", id, rows[0])
			}
		default:
			if has { // check has a source, with a website only
				t.Errorf("%s: a broker principal %+v for a step that needs no credential", id, g)
			}
		}
		// GitHub and its host come together, or not at all.
		var reaches []string
		if at := slices.IndexFunc(r.eg.grantList(), func(e egress.StepGrant) bool { return e.ID == rows[0].Principal }); at >= 0 {
			reaches = r.eg.grantList()[at].Hosts
		}
		if !slices.Equal(reaches, hosts[id]) {
			t.Errorf("%s: reaches %v, want %v", id, reaches, hosts[id])
		}
	}
	for _, s := range r.box.steps {
		if id := principalID(s.Name); (s.Broker != nil) != slices.ContainsFunc(r.br.grantList(), func(g BrokerGrant) bool { return g.ID == id }) {
			t.Errorf("the box %s has a way to the broker: %v", s.Name, s.Broker != nil)
		}
	}
	if r.br.liveCount() != 0 {
		t.Error("a broker principal outlived the run")
	}
}

// A source that the app has and the person did not turn on is not the step's.
func TestGitHubGrantNeedsTheSourceOn(t *testing.T) {
	r := newGitHubRig(t, []needs.GitHubOwner{acmeOwner()}, "report")
	res, _, err := apps.LiveNeeds(r.app.Manifest, r.project, r.instance())
	if err != nil {
		t.Fatal(err)
	}
	st := r.app.Manifest.Steps[3]
	if got := stepGitHub(res, stepSources(st, []string{"code"})); !reflect.DeepEqual(got, []StepGitHub{acmeGitHub()}) {
		t.Fatalf("turned on: %+v", got)
	}
	if got := stepGitHub(res, stepSources(st, []string{"demo"})); got != nil {
		t.Errorf("not turned on: %+v", got)
	}
}

// A repository taken out of the connection stops nothing: the step gets the rest.
func TestGitHubGrantFollowsTheProject(t *testing.T) {
	r := newGitHubRig(t, []needs.GitHubOwner{acmeOwner()}, "report")
	r.setProject(func(p *needs.Project) { p.GitHub.Owners[0].Repos = []string{"shop-web"} })
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	g, _ := r.grantOf(r.steps(row.ID)["report"][0])
	if len(g.GitHub) != 1 || !slices.Equal(g.GitHub[0].Repos, []string{"shop-web"}) {
		t.Fatalf("grant %+v, want the one that is left", g.GitHub)
	}
}

// What a GitHub source needs is looked at before each step: no box starts for a step
// that would read as another App, or with less or more than was confirmed.
func TestGitHubGoneSinceTheConfirm(t *testing.T) {
	const alerts = "this project does not let apps read Dependabot alerts yet"
	owner := func(i int, edit func(o *needs.GitHubOwner)) func(p *needs.Project) {
		return func(p *needs.Project) { edit(&p.GitHub.Owners[i]) }
	}
	for name, tc := range map[string]struct {
		change func(p *needs.Project)
		reason string // how it starts
		pauses bool
	}{
		"another App":             {owner(0, func(o *needs.GitHubOwner) { o.App = "second" }), apps.ReasonProjectChanged, true},
		"the App is defined anew": {owner(0, func(o *needs.GitHubOwner) { o.ClientID = "Iv1.new" }), apps.ReasonProjectChanged, true},
		"an owner was added": {func(p *needs.Project) {
			p.GitHub.Owners = append(p.GitHub.Owners, needs.GitHubOwner{Owner: "acme-new", App: "main", ClientID: "Iv1.abc", Repos: []string{"old-tool"}})
		}, apps.ReasonProjectChanged, true},
		"an owner uses a token":    {owner(1, func(o *needs.GitHubOwner) { *o = needs.GitHubOwner{Owner: o.Owner, Token: true, Repos: o.Repos} }), apps.ReasonProjectChanged, true},
		"a repository was added":   {owner(1, func(o *needs.GitHubOwner) { o.Repos = []string{"old-tool", "docs-site"} }), apps.ReasonReposAdded, true},
		"the permission was taken": {func(p *needs.Project) { delete(p.GitHub.Ceiling, "vulnerability_alerts") }, alerts, false},
		"the App is not defined any more": {owner(0, func(o *needs.GitHubOwner) { o.ClientID = "" }),
			"the GitHub App main, used for acme, is no longer set up in CuliBox", false},
		"nor is any other": {func(p *needs.Project) { p.GitHub.Owners[0].ClientID, p.GitHub.Owners[1].ClientID = "", "" },
			"the GitHub App main, used for acme, is no longer set up in CuliBox", false},
		"only personal tokens are left": {func(p *needs.Project) {
			for i, o := range p.GitHub.Owners {
				p.GitHub.Owners[i] = needs.GitHubOwner{Owner: o.Owner, Token: true, Repos: o.Repos}
			}
		}, "CuliBox cannot limit the personal access tokens of acme and acme-labs to this app", false},
		"the connection is gone": {func(p *needs.Project) { p.GitHub.Owners = nil }, "this project has no GitHub connection", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGitHubRig(t, []needs.GitHubOwner{acmeOwner(), labsOwner()}, "collect")
			before := r.project.GitHub
			before.Owners, before.Ceiling = slices.Clone(before.Owners), maps.Clone(before.Ceiling)
			r.setProject(tc.change)
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassNeedUnmet)
			collect := r.steps(row.ID)["collect"]
			wantStep(t, collect, store.StateFailed, ClassNeedUnmet, tc.reason)
			if !strings.HasPrefix(collect[0].Reason, tc.reason) {
				t.Errorf("reason %q", collect[0].Reason)
			}
			if len(r.calls) != 0 || len(r.br.callList()) != 0 || len(r.eg.grantList()) != 0 {
				t.Errorf("boxes %v, broker %v, egress %v; want none", r.calls, r.br.callList(), r.eg.grantList())
			}
			if in := r.instance(); (in.Paused == apps.PausedNeedReconfirm) != tc.pauses || !tc.pauses && in.Paused != "" {
				t.Errorf("paused %q (%s), want a pause %v", in.Paused, in.PauseReason, tc.pauses)
			}
			if tc.pauses {
				return
			}
			// With it back as it was, the app goes on, and nobody has to confirm.
			r.setProject(func(p *needs.Project) { p.GitHub = before })
			wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
		})
	}
	// Only the steps that read GitHub wait for it.
	t.Run("the other steps go on", func(t *testing.T) {
		r := newGitHubRig(t, []needs.GitHubOwner{acmeOwner()}, "report")
		r.setProject(func(p *needs.Project) { delete(p.GitHub.Ceiling, "vulnerability_alerts") })
		row := r.runNow()
		wantRun(t, row, store.StateFailed, ClassNeedUnmet)
		wantStep(t, r.steps(row.ID)["report"], store.StateFailed, ClassNeedUnmet, alerts)
		if !slices.Equal(r.calls, []string{"collect", "think", "check"}) {
			t.Errorf("boxes %v", r.calls)
		}
	})
}

// A checker that asks for another answer runs again minutes after the project was
// read for it. What was taken away in between is gone for its second run too.
func TestGitHubGrantOfACheckersSecondRun(t *testing.T) {
	const alerts = "this project does not let apps read Dependabot alerts yet"
	all, left := acmeGitHub(), acmeGitHub()
	left.Repos = []string{"shop-web"}
	fewer := func(p *needs.Project) { p.GitHub.Owners[0].Repos = []string{"shop-web"} }
	for name, tc := range map[string]struct {
		change func(p *needs.Project)
		reason string // "": it runs
		want   []StepGitHub
	}{
		"nothing changed":            {func(*needs.Project) {}, "", []StepGitHub{all, all}},
		"a repository was taken out": {fewer, "", []StepGitHub{all, left}},
		"the permission was taken, and repositories": {func(p *needs.Project) {
			fewer(p)
			delete(p.GitHub.Ceiling, "vulnerability_alerts")
		}, alerts, []StepGitHub{all}},
		"the App is not defined any more": {func(p *needs.Project) { p.GitHub.Owners[0].ClientID = "" },
			"the GitHub App main, used for acme, is no longer set up in CuliBox", []StepGitHub{all}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGitHubRig(t, []needs.GitHubOwner{acmeOwner()}, "check")
			r.play["check"] = r.verdicts(`{"check":"retry","message":"again"}`, `{"check":"pass","message":""}`)
			think := r.play["think"]
			r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				if r.callsOf("think") == 2 {
					r.setProject(tc.change)
				}
				return think(f, s)
			}
			row := r.runNow()
			check := r.steps(row.ID)["check"]
			if len(check) != 2 || r.callsOf("think") != 2 {
				t.Fatalf("check %+v, think ran %d times; want two rows and two answers", check, r.callsOf("think"))
			}
			wantStep(t, check[:1], store.StateSucceeded, ClassOK, "")
			if tc.reason == "" {
				wantRun(t, row, store.StateSucceeded, ClassOK)
				wantStep(t, check, store.StateSucceeded, ClassOK, "")
			} else {
				wantRun(t, row, store.StateFailed, ClassNeedUnmet)
				wantStep(t, check, store.StateFailed, ClassNeedUnmet, tc.reason)
				if check[1].Principal != "" || !strings.HasPrefix(row.Reason, "step check: "+tc.reason) {
					t.Errorf("row %+v, run %q", check[1], row.Reason)
				}
			}
			var got []StepGitHub
			for _, g := range r.br.grantList() {
				got = append(got, g.GitHub...)
			}
			if !reflect.DeepEqual(got, tc.want) || r.callsOf("check") != len(tc.want) {
				t.Errorf("the check boxes (%d) got %+v, want %+v", r.callsOf("check"), got, tc.want)
			}
		})
	}
}

// hub plays GitHub for a real broker.
type hub struct {
	mu      sync.Mutex
	err     error // what a mint fails with
	asked   []ghapp.MintInput
	revoked []string
}

func (h *hub) Check(string) error { return nil }

func (h *hub) Mint(_ context.Context, in ghapp.MintInput) (ghapp.Minted, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, in)
	if h.err != nil {
		return ghapp.Minted{}, h.err
	}
	return ghapp.Minted{Token: ghapp.Token{Value: hubToken, ExpiresAt: time.Now().Add(time.Hour)}, InstallationID: 7}, nil
}

func (h *hub) Revoke(_ context.Context, tok string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.revoked = append(h.revoked, tok)
	return nil
}

func (h *hub) gone() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.revoked)
}

// gitHubBroker gives the rig a real broker with h behind it, and returns what a
// step's box gets when it asks for a token for acme.
func (r *runRig) gitHubBroker(h *hub) (ask func(s stepbox.Step) *httptest.ResponseRecorder) {
	r.t.Helper()
	var b *broker.Broker
	r.realBrokerOn(config.AWSBinding{SourceProfile: "host-main", RoleARN: testRole, Region: "us-east-1"}, false, func(made *broker.Broker) {
		b = made
		b.SetGitHub(h)
	})
	return func(s stepbox.Step) *httptest.ResponseRecorder {
		if s.Broker == nil {
			r.t.Fatal("the step has no way to the broker")
		}
		tok, _ := envValue(s.Broker.Env, broker.TokenEnv)
		req := httptest.NewRequest(http.MethodPost, "/v1/github/token", strings.NewReader(`{"owner":"acme"}`))
		req.RemoteAddr = "100.64.0.9:4000"
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		b.Handler().ServeHTTP(w, req)
		return w
	}
}

func TestGitHubRefusalWords(t *testing.T) {
	const notGranted = "GitHub did not give this app the access it needs to acme: allow it on the GitHub App and accept it for acme, " +
		"or take a repository the App is not installed on out of this project"
	for name, tc := range map[string]struct {
		err   error
		exit  int
		class Class
		words string // "": any
	}{
		"not granted":               {&ghapp.ScopeError{Msg: "The permissions requested are not granted"}, 1, ClassNeedUnmet, notGranted},
		"not installed":             {&ghapp.NotInstalledError{Owner: "acme", InstallURL: "https://github.com/apps/acme-app/installations/new"}, 1, ClassNeedUnmet, "The GitHub App of this project is not installed on acme"},
		"GitHub is down":            {&ghapp.APIError{Status: 502, Msg: "bad gateway"}, 1, ClassCrash, ""},
		"the step did without it":   {&ghapp.ScopeError{Msg: "The permissions requested are not granted"}, 0, ClassOK, ""},
		"it was given what it asks": {nil, 1, ClassCrash, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGitHubRig(t, []needs.GitHubOwner{acmeOwner()}, "collect")
			h := &hub{err: tc.err}
			ask, collect := r.gitHubBroker(h), r.play["collect"]
			r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				if w := ask(s); (w.Code == http.StatusOK) != (tc.err == nil) {
					t.Errorf("the box got %d %s", w.Code, w.Body)
				}
				res, err := collect(f, s)
				res.ExitCode = tc.exit
				return res, err
			}
			row := r.runNow()
			got := r.steps(row.ID)["collect"]
			if len(got) != 1 || r.callsOf("collect") != 1 || got[0].Class != string(tc.class) || !strings.HasPrefix(got[0].Reason, tc.words) ||
				tc.words == notGranted && got[0].Reason != notGranted {
				t.Fatalf("collect %+v; want one row, %s, %q", got, tc.class, tc.words)
			}
			if strings.Contains(got[0].Reason, "http") || strings.Contains(row.Reason, "http") {
				t.Errorf("the reason has a link: %q", got[0].Reason)
			}
			// The mark is for AWS: an app that lost its limit there is offered to go on without.
			if got[0].NoLimit != (store.NoLimit{}) || got[0].NotNarrowed {
				t.Errorf("the row says that a credential was not limited: %+v", got[0])
			}
			if tc.class == ClassOK {
				wantRun(t, row, store.StateSucceeded, ClassOK)
			} else {
				wantRun(t, row, store.StateFailed, tc.class)
			}
		})
	}
}

// The log says who refused, and holds GitHub's words as one quoted text.
func TestGitHubRefusalInTheLog(t *testing.T) {
	r := newGitHubRig(t, []needs.GitHubOwner{acmeOwner()}, "collect")
	ask := r.gitHubBroker(&hub{err: &ghapp.ScopeError{Msg: "not granted\nanother line \x1b[31m"}})
	r.play["collect"] = func(_ *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		ask(s)
		return stepbox.Result{ExitCode: 1}, nil
	}
	var logged bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logged)
	wantRun(t, r.runNow(), store.StateFailed, ClassNeedUnmet)
	var line string
	for _, l := range strings.Split(logged.String(), "\n") {
		if strings.Contains(l, "GitHub gave the app no token for acme") {
			line = l
		}
	}
	if line == "" || strings.Contains(line, "approval") || !strings.Contains(line, `not granted\nanother line \x1b[31m`) || strings.Contains(logged.String(), "\x1b") {
		t.Errorf("log %q", logged.String())
	}
}

// The step asks for its token when it needs one. Nothing CuliBox gives the box, or
// keeps of the run, has it, and it is revoked before the next step starts.
func TestStepEnvHasNoToken(t *testing.T) {
	r := newGitHubRig(t, []needs.GitHubOwner{acmeOwner()}, "collect")
	h := &hub{}
	ask, collect, think := r.gitHubBroker(h), r.play["collect"], r.play["think"]
	var logged bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logged)
	r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if w := ask(s); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), hubToken) {
			t.Errorf("the step got %d %s; want the token", w.Code, w.Body)
		}
		if len(s.Broker.Mounts) != 0 {
			t.Errorf("mounts %+v; want none for GitHub alone", s.Broker.Mounts)
		}
		return collect(f, s)
	}
	r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if got := h.gone(); !slices.Equal(got, []string{hubToken}) {
			t.Errorf("revoked %v when the next step starts", got)
		}
		return think(f, s)
	}
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)

	want := ghapp.MintInput{App: "main", Owner: "acme", ClientID: "Iv1.abc", AppStep: true, Repos: []string{"docs-site", "shop-api", "shop-web"},
		Permissions: map[string]string{"contents": "read", "vulnerability_alerts": "read"}}
	if len(h.asked) != 1 || !reflect.DeepEqual(h.asked[0], want) {
		t.Errorf("GitHub was asked for %+v, want %+v", h.asked, want)
	}

	given := 0
	for _, s := range r.box.steps {
		all := slices.Concat(s.Env, s.Egress, s.Argv)
		if s.Broker != nil {
			given++
			all = append(all, s.Broker.Env...)
		}
		for _, v := range all {
			if name, _, _ := strings.Cut(v, "="); name == "GH_TOKEN" || name == "GITHUB_TOKEN" || strings.Contains(v, "ghs_") {
				t.Errorf("the box %s is given %q", s.Name, v)
			}
		}
	}
	if given != 1 {
		t.Errorf("%d boxes have a way to the broker, want one", given)
	}
	if kept := fmt.Sprintf("%+v %+v %s", r.stored(row.ID), r.steps(row.ID), logged.String()); strings.Contains(kept, "ghs_") {
		t.Errorf("the token is in the rows or the log: %s", kept)
	}
	files := 0
	for _, root := range []string{r.data, r.runner.cfg.Broker.(*serviceBroker).h.StateRoot} {
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			files++
			b, err := os.ReadFile(path)
			if bytes.Contains(b, []byte("ghs_")) {
				t.Errorf("the token is in %s", path)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if files == 0 {
		t.Error("no file was looked at")
	}
}

// A list that cannot be handed over as it is hands over nothing: never fewer
// permissions or owners than were asked for.
func TestGitHubGrantIsNeverSmaller(t *testing.T) {
	with := func(edit func(g *StepGitHub)) []StepGitHub {
		g := acmeGitHub()
		edit(&g)
		return []StepGitHub{g}
	}
	perms := func(p ...string) []StepGitHub { return with(func(g *StepGitHub) { g.Permissions = p }) }
	for name, tc := range map[string]struct {
		owners []StepGitHub
		ok     bool
	}{
		"as approved":         {with(func(*StepGitHub) {}), true},
		"a write":             {perms("vulnerability_alerts:read", "contents:write"), false},
		"no level":            {perms("vulnerability_alerts:read", "contents"), false},
		"more than a level":   {perms("vulnerability_alerts:read", "contents:read:write"), false},
		"no name":             {perms("vulnerability_alerts:read", ":read"), false},
		"not a permission":    {perms("vulnerability_alerts:read", "administration:read"), false},
		"no permission":       {perms(), false},
		"no client id":        {with(func(g *StepGitHub) { g.ClientID = "" }), false},
		"no App":              {with(func(g *StepGitHub) { g.App = "" }), false},
		"no repository":       {with(func(g *StepGitHub) { g.Repos = nil }), false},
		"an owner twice":      {append(with(func(*StepGitHub) {}), with(func(g *StepGitHub) { g.Owner = "Acme" })...), false},
		"a bad one beside it": {append(with(func(*StepGitHub) {}), with(func(g *StepGitHub) { g.Owner, g.ClientID = "acme-labs", "" })...), false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			ran := false
			r.box.run = func(*stepbox.Folder, stepbox.Step) (stepbox.Result, error) { ran = true; return stepbox.Result{}, nil }
			b := broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, nil, nopRec{})
			b.SetApprovals(allowAll{})
			r.exec.broker = NewServiceBroker(broker.Hooks{B: b, StateRoot: t.TempDir(), EP: broker.Endpoint{BoxURL: "http://172.29.72.1:9999"}},
				func(string) ([]config.AWSConnection, error) {
					t.Error("the AWS connections were read for a step that has none")
					return nil, nil
				}, false)
			cs := r.cs("report")
			cs.Hosts, cs.GitHub, cs.Approval = []string{"api.github.com"}, tc.owners, broker.StepApproval{RequestID: "q", NeedsHash: "h"}
			res := r.runCS(cs)
			if ran != tc.ok {
				t.Fatalf("the box ran: %v; outcome %+v", ran, res.Outcome)
			}
			if !tc.ok && (res.Outcome.Class != ClassCrash || res.Outcome.Reason != "the step's GitHub access could not be set up") {
				t.Errorf("outcome %+v", res.Outcome)
			}
			if r.eg.liveCount() != 0 {
				t.Error("the egress principal is still live")
			}
		})
	}
	// Without a broker the step does not start.
	r := newRig(t)
	r.exec.broker = nil
	cs := r.cs("report")
	cs.GitHub = []StepGitHub{acmeGitHub()}
	if res := r.runCS(cs); res.Outcome.Class != ClassNeedUnmet || res.Outcome.Reason != reasonNoBroker || len(r.box.steps) != 0 {
		t.Errorf("no broker: %+v", res.Outcome)
	}
}

// The end of a step's principal, which revokes its GitHub tokens, comes once and on
// every way out, with no lock of the instance held: it can take seconds.
func TestBrokerPrincipalEndsOnce(t *testing.T) {
	r, attempt := newRig(t), 0
	r.br.onEnd = func() {
		free := make(chan struct{})
		go func() { r.exec.locks.lock(testInst)(); close(free) }()
		select {
		case <-free:
		case <-time.After(5 * time.Second):
			t.Error("the lock of the instance is held while the principal ends")
		}
	}
	for name, play := range map[string]func(*stepbox.Folder, stepbox.Step) (stepbox.Result, error){
		"it finishes": func(*stepbox.Folder, stepbox.Step) (stepbox.Result, error) { return stepbox.Result{}, nil },
		"it is refused": func(*stepbox.Folder, stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{}, stepbox.ErrNoNetwork
		},
		"it panics": func(*stepbox.Folder, stepbox.Step) (stepbox.Result, error) { panic("the box runner broke") },
	} {
		r.box.run, r.br.calls = play, nil
		cs := r.cs("report")
		cs.GitHub = []StepGitHub{acmeGitHub()}
		attempt++
		cs.Attempt = attempt
		func() {
			defer func() {
				if p := recover(); (p != nil) != (name == "it panics") {
					t.Errorf("%s: panic %v", name, p)
				}
			}()
			r.runCS(cs)
		}()
		g := r.br.grantList()
		id := g[len(g)-1].ID
		if calls := r.br.callList(); !slices.Equal(calls, []string{"access " + id, "end " + id}) {
			t.Errorf("%s: broker calls %q, want one end", name, calls)
		}
	}
}

// The same with the real broker: a panic leaves no token that works.
func TestGitHubTokenIsRevokedAfterAPanic(t *testing.T) {
	r := newGitHubRig(t, []needs.GitHubOwner{acmeOwner()}, "collect")
	h := &hub{}
	ask := r.gitHubBroker(h)
	r.play["collect"] = func(_ *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		if w := ask(s); w.Code != http.StatusOK {
			t.Errorf("the step got %d %s", w.Code, w.Body)
		}
		panic("the box runner broke")
	}
	func() {
		defer func() { recover() }()
		r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "now"})
		t.Error("no panic")
	}()
	if got := h.gone(); !slices.Equal(got, []string{hubToken}) {
		t.Errorf("revoked %v, want the token of the step", got)
	}
}

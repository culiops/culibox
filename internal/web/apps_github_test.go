package web

import (
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/ghapp"
	"github.com/culiops/culibox/internal/permission"
	profilestore "github.com/culiops/culibox/internal/store"
)

const githubSource = `  code:
    label: GitHub
    github:
      permissions: {contents: read, metadata: read, vulnerability_alerts: read}
    egress: [api.github.com]
`

// githubFixture is the fixture app with a GitHub source beside its AWS one, or in
// place of it.
func githubFixture(t *testing.T, aws bool) *catalog.Catalog {
	return appsFixtureWith(t, func(y string) string {
		if aws {
			return strings.Replace(strings.Replace(y, "steps:\n", githubSource+"steps:\n", 1),
				"inputs: [collect, think, check]\n    sources: none", "inputs: [collect, think, check]\n    sources: code", 1)
		}
		from, to := strings.Index(y, "  demo:\n"), strings.Index(y, "steps:\n")
		return strings.ReplaceAll(y[:from]+githubSource+y[to:], "sources: demo", "sources: code")
	})
}

// ghRig is the apps rig over real projects: what the pages save is what the app
// reads. Its GitHub Apps are main and labs.
type ghRig struct {
	*appsRig
	pm *ProfileManager
	fs *fakeStore
	gh *fakeGHApps
}

func onApp(owner, app string, repos ...string) config.GitHubOwner {
	return config.GitHubOwner{Owner: owner, App: app, Repos: repos}
}

func onToken(owner string, repos ...string) config.GitHubOwner {
	return config.GitHubOwner{Owner: owner, Token: "my-pat", Repos: repos}
}

func newGHRig(t *testing.T, aws bool, owners ...config.GitHubOwner) *ghRig {
	t.Helper()
	g := &ghRig{appsRig: newAppsRigOf(t, githubFixture(t, aws)), fs: newFakeStore(), gh: &fakeGHApps{}}
	g.pm = NewProfileManager(nil, nil, "", nil, g.fs, func([]config.AgentConfig) {})
	g.pm.SetGitHubApps([]config.GitHubApp{{Name: "main", ClientID: "Iv1.abc"}, {Name: "labs", ClientID: "Iv1.def"}})
	g.pm.SetStaticTokens([]config.StaticToken{{Name: "my-pat"}})
	g.save("proj", owners...)
	g.pm.SetAudit(g.rec)
	g.appsRig.github = func(project string) needs.GitHubAccess {
		p, _ := g.pm.Get(project)
		if p.GitHub == nil {
			return needs.GitHubAccess{}
		}
		out, ids := needs.GitHubAccess{Ceiling: p.GitHub.AppCeiling()}, g.pm.GitHubAppClientIDs()
		for _, o := range p.GitHub.Owners {
			out.Owners = append(out.Owners, needs.GitHubOwner{Owner: o.Owner, App: o.App, ClientID: ids[o.App], Token: o.Token != "", Repos: o.Repos})
		}
		return out
	}
	g.e.Projects = g.pm
	g.elsewhereIs()
	g.s.Profiles, g.s.CredGitHub = g.pm, g.gh
	return g
}

// save stores a project with these owners; none is no GitHub connection.
func (g *ghRig) save(name string, owners ...config.GitHubOwner) {
	g.t.Helper()
	g.edit(name, func(p *config.AgentConfig) {
		p.Bin, p.Runtime, p.GitHub = "claude", "box", nil
		if len(owners) > 0 {
			p.GitHub = &config.GitHubBinding{Owners: owners, AppPermissions: map[string]string{"vulnerability_alerts": "read"}}
		}
	})
}

// edit changes a project as another page would. It leaves no row: the tests count
// those of the presses.
func (g *ghRig) edit(name string, change func(*config.AgentConfig)) {
	g.t.Helper()
	p, _ := g.pm.Get(name)
	p.Name = name
	if p.GitHub != nil {
		p.GitHub = p.GitHub.Clone()
	}
	change(&p)
	g.pm.SetAudit(nil)
	defer g.pm.SetAudit(g.rec)
	if err := g.pm.Save(p); err != nil {
		g.t.Fatalf("save %s: %v", name, err)
	}
}

func (g *ghRig) proj(name string) config.AgentConfig {
	g.t.Helper()
	p, ok := g.pm.Get(name)
	if !ok {
		g.t.Fatalf("no project %s", name)
	}
	return p
}

// press posts one of the presses and answers its status and body.
func (g *ghRig) press(op string, body map[string]any) (int, map[string]any) {
	g.t.Helper()
	b, _ := json.Marshal(body)
	w := g.call("POST", fixtureAPI+"/"+op, string(b))
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		g.t.Fatalf("%s: %d %s", op, w.Code, w.Body)
	}
	return w.Code, v
}

// rows are the details of the rows of a changed project.
func (g *ghRig) rows() []string {
	g.rec.mu.Lock()
	defer g.rec.mu.Unlock()
	var out []string
	for _, e := range g.rec.events {
		if e.Kind == profileKind {
			out = append(out, e.Action+" "+e.Name+" "+e.Detail)
		}
	}
	return out
}

// elsewhereIs has the server list these repositories, whatever the projects have.
func (g *ghRig) elsewhereIs(list ...AppRepoElsewhere) {
	g.e.ReposElsewhere = func(_ []config.AgentConfig, project string) []AppRepoElsewhere {
		if project != "proj" {
			g.t.Errorf("the list was asked for %q", project)
		}
		return list
	}
}

// ifOtherHas lists repo of acme while the project other has it.
func ifOtherHas(repo string) func([]config.AgentConfig, string) []AppRepoElsewhere {
	return func(all []config.AgentConfig, _ string) []AppRepoElsewhere {
		for _, p := range all {
			if p.Name == "other" && slices.Contains(p.GitHub.Owners[0].Repos, repo) {
				return []AppRepoElsewhere{inOther("acme/"+repo, "main")}
			}
		}
		return nil
	}
}

// inOther is a repository that the project other has with these GitHub Apps; none is
// a personal access token.
func inOther(repo string, ghApps ...string) AppRepoElsewhere {
	return AppRepoElsewhere{Repo: repo, Projects: []string{"other"}, OnToken: len(ghApps) == 0, Apps: ghApps}
}

// allowOf is the entry of a card or a preview that has the "Allow for apps" button.
func (g *ghRig) allowOf(list []AppsProblem) AppsProblem {
	g.t.Helper()
	for _, p := range list {
		if p.Fix == needs.FixAllowGitHub {
			return p
		}
	}
	g.t.Fatalf("nothing to allow: %+v", list)
	return AppsProblem{}
}

// bodyOf is the body of a press as its page would send it now: allow-github has the
// rev of the entry with the button, add-repos the project's.
func (g *ghRig) bodyOf(op string, repos ...string) map[string]any {
	g.t.Helper()
	if v := g.preview("proj"); op == "allow-github" {
		return map[string]any{"rev": g.allowOf(v.Unmet).Rev}
	} else {
		return map[string]any{"rev": v.Rev, "repos": repos}
	}
}

func strs(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// ---- preview ----

func TestPreviewSaysWhatTheAppReadsOnGitHub(t *testing.T) {
	g := newGHRig(t, true, onApp("acme", "main", "Shop-Web", "shop-api"), onToken("acme-labs", "old-tool"))
	g.elsewhereIs(inOther("acme-labs/old-tool"), inOther("acme/docs-site", "main"))
	var v map[string]any
	g.decode(g.call("POST", fixtureAPI+"/preview", `{}`), &v)
	if v["rev"] != profileRev(g.proj("proj")) {
		t.Fatalf("rev %v", v["rev"])
	}
	want := map[string]any{
		"owners": []any{map[string]any{"owner": "acme", "app": "main", "repos": []any{"shop-api", "Shop-Web"}}},
		"permissions": []any{map[string]any{"key": "vulnerability_alerts", "words": "Dependabot alerts"},
			map[string]any{"key": "contents", "words": "code"}, map[string]any{"key": "metadata", "words": "metadata"}},
		"skipped": []any{"acme-labs"},
		"elsewhere": []any{map[string]any{"repo": "acme-labs/old-tool", "projects": []any{"other"}, "can_add": false, "why": whyOnToken},
			map[string]any{"repo": "acme/docs-site", "projects": []any{"other"}, "can_add": true}},
		"sessions": "read",
	}
	if !reflect.DeepEqual(v["github"], want) {
		b, _ := json.MarshalIndent(v["github"], "", " ")
		t.Fatalf("github %s", b)
	}
	// The targets say the repositories and the App; the AWS one has neither.
	ts := v["targets"].([]any)
	aws, gh := ts[0].(map[string]any), ts[1].(map[string]any)
	if gh["connection"] != "github:acme" || gh["app"] != "main" || !slices.Equal(strs(gh["repos"]), []string{"shop-api", "shop-web"}) {
		t.Fatalf("target %v", gh)
	}
	if _, repos := aws["repos"]; repos || aws["app"] != nil {
		t.Fatalf("AWS target %v", aws)
	}

	// A permission the project lacks has its name.
	g.edit("proj", func(p *config.AgentConfig) { p.GitHub.AppPermissions = nil })
	var un appPreview
	g.decode(g.call("POST", fixtureAPI+"/preview", `{}`), &un)
	if len(un.Unmet) != 1 || un.Unmet[0].Kind != needs.UnmetGitHubPermission || un.Unmet[0].Fix != needs.FixAllowGitHub ||
		!slices.Equal(un.Unmet[0].Permissions, []string{"vulnerability_alerts"}) || un.Unmet[0].Rev == "" || un.Unmet[0].Rev == un.Rev {
		t.Fatalf("unmet %+v", un.Unmet)
	}

	// An app that reads no GitHub has no such part, and the project's rev all the same.
	r := newAppsRig(t)
	r.e.Projects, r.e.ReposElsewhere = g.pm, g.e.ReposElsewhere
	v = nil
	r.decode(r.call("POST", fixtureAPI+"/preview", `{}`), &v)
	if _, ok := v["github"]; ok || v["rev"] == "" {
		t.Fatalf("an app with AWS only: github %v, rev %v", v["github"], v["rev"])
	}
}

func TestPreviewSaysWhatSessionsGet(t *testing.T) {
	for name, tc := range map[string]struct {
		perms  map[string]string
		owners []config.GitHubOwner
		want   string
	}{
		"the default":         {nil, []config.GitHubOwner{onApp("acme", "main", "shop-web")}, "read"},
		"the code":            {map[string]string{"contents": "write", "metadata": "read"}, []config.GitHubOwner{onApp("acme", "main", "shop-web")}, "write"},
		"the code and issues": {map[string]string{"contents": "write", "issues": "write"}, []config.GitHubOwner{onApp("acme", "main", "shop-web")}, "write"},
		"issues only":         {map[string]string{"contents": "read", "issues": "write"}, []config.GitHubOwner{onApp("acme", "main", "shop-web")}, "issues"},
		"pull requests only":  {map[string]string{"contents": "read", "pull_requests": "write"}, []config.GitHubOwner{onApp("acme", "main", "shop-web")}, "issues"},
		"two owners":          {map[string]string{"contents": "write"}, []config.GitHubOwner{onApp("acme", "main", "shop-web"), onApp("acme-labs", "labs", "old-tool")}, "write"},
		"a token besides":     {nil, []config.GitHubOwner{onApp("acme", "main", "shop-web"), onToken("acme-labs", "old-tool")}, "read"},
		// A token can push, but nothing is ever added under it.
		"a token only": {map[string]string{"contents": "write"}, []config.GitHubOwner{onToken("acme", "shop-web")}, "read"},
		"no owner":     {nil, nil, "read"},
	} {
		g := newGHRig(t, false, tc.owners...)
		g.edit("proj", func(p *config.AgentConfig) {
			if p.GitHub != nil {
				p.GitHub.Permissions = tc.perms
			}
		})
		if v := g.preview("proj"); v.GitHub == nil || v.GitHub.Sessions != tc.want {
			t.Errorf("%s: %+v; want %s", name, v.GitHub, tc.want)
		}
	}
}

// ---- turn on ----

func TestTokenOwnerIsRefused(t *testing.T) {
	g := newGHRig(t, false, onToken("acme", "shop-web"))
	const words = "CuliBox cannot limit the personal access token of acme to this app: use a GitHub App connection"
	v := g.preview("proj")
	if len(v.Unmet) != 1 || v.Unmet[0].Text != words || !slices.Equal(v.GitHub.Skipped, []string{"acme"}) || len(v.GitHub.Owners) != 0 {
		t.Fatalf("preview %+v %+v", v.Unmet, v.GitHub)
	}
	code, body := g.press("enable", map[string]any{"needs_hash": v.NeedsHash, "power_digest": v.PowerDigest, "term": "90d", "run_trial": true})
	if code != 409 || body["code"] != "github_needed" || body["error"] != words {
		t.Fatalf("turn on: %d %v", code, body)
	}
	if _, err := g.st.FindInstance("proj", "fixture"); !errors.Is(err, store.ErrNotFound) || g.details("started") != 0 {
		t.Fatalf("something was turned on: %v", err)
	}

	// The same for a confirm.
	g.save("proj", onApp("acme", "main", "shop-web"))
	in := g.enable("proj")
	if err := g.st.SetPaused(in.ID, apps.PausedNeedReconfirm, apps.ReasonProjectChanged); err != nil {
		t.Fatal(err)
	}
	g.save("proj", onToken("acme", "shop-web"))
	v = g.preview("proj")
	if code, body := g.press("reconfirm", map[string]any{"needs_hash": v.NeedsHash, "power_digest": v.PowerDigest}); code != 409 || body["code"] != "github_needed" || body["error"] != words {
		t.Fatalf("confirm: %d %v", code, body)
	}
}

// ---- allow-github ----

func TestAllowGitHub(t *testing.T) {
	newRig := func(t *testing.T) *ghRig {
		g := newGHRig(t, false, onApp("acme", "main", "shop-web"), onApp("acme-labs", "labs", "old-tool"))
		g.edit("proj", func(p *config.AgentConfig) {
			p.GitHub.AppPermissions = nil
			p.GitHub.Permissions = map[string]string{"contents": "read", "issues": "write"}
			p.GitHub.EgressAllow = []string{"cdn.example.com"}
			p.EgressAllow, p.Env = []string{"www.example.com"}, map[string]string{"SHOP": "web"}
		})
		return g
	}

	t.Run("the missing reads, and nothing else", func(t *testing.T) {
		g := newRig(t)
		before, rev := g.proj("proj"), g.bodyOf("allow-github")["rev"]
		code, v := g.press("allow-github", g.bodyOf("allow-github"))
		if code != 200 || !reflect.DeepEqual(v["added"], []any{map[string]any{"key": "vulnerability_alerts", "words": "Dependabot alerts"},
			map[string]any{"key": "metadata", "words": "metadata"}}) {
			t.Fatalf("%d %v", code, v)
		}
		after := g.proj("proj")
		if !reflect.DeepEqual(after.GitHub.AppPermissions, map[string]string{"metadata": "read", "vulnerability_alerts": "read"}) {
			t.Fatalf("app permissions %v", after.GitHub.AppPermissions)
		}
		if v["rev"] != profileRev(after) || v["rev"] != g.preview("proj").Rev {
			t.Fatalf("rev %v", v["rev"])
		}
		after.GitHub = after.GitHub.Clone()
		after.GitHub.AppPermissions = nil
		if profileRev(after) != profileRev(before) || !reflect.DeepEqual(after.GitHub.Permissions, before.GitHub.Permissions) {
			t.Fatalf("something else changed: %+v, was %+v", after, before)
		}
		if got := g.rows(); !slices.Equal(got, []string{"updated proj app_permissions for the app fixture: metadata:read, vulnerability_alerts:read"}) {
			t.Fatalf("rows %q", got)
		}
		if v := g.preview("proj"); len(v.Unmet) != 0 {
			t.Fatalf("still in the way: %+v", v.Unmet)
		}

		// Twice is once: the second press is of a project that is no more.
		for _, again := range []any{rev, v["rev"]} {
			if code, w := g.press("allow-github", map[string]any{"rev": again}); code != 409 || w["code"] != "project_changed" || len(g.rows()) != 1 {
				t.Fatalf("again: %d %v, rows %q", code, w, g.rows())
			}
		}
	})

	t.Run("a project that changed", func(t *testing.T) {
		for name, change := range map[string]func(*config.AgentConfig){
			"what sessions may do": func(p *config.AgentConfig) { p.GitHub.Permissions = map[string]string{"contents": "write"} },
			"a repository":         func(p *config.AgentConfig) { p.GitHub.Owners[0].Repos = []string{"shop-web", "shop-api"} },
			"an App":               func(p *config.AgentConfig) { p.GitHub.Owners[0].App = "labs" },
			"an owner":             func(p *config.AgentConfig) { p.GitHub.Owners = p.GitHub.Owners[:1] },
			"another field":        func(p *config.AgentConfig) { p.EgressAllow = nil },
		} {
			g := newRig(t)
			rev := g.bodyOf("allow-github")["rev"]
			g.edit("proj", change)
			now := profileRev(g.proj("proj"))
			// The project's own rev, which says nothing of a permission, is none either.
			for _, r := range []any{rev, now, "", nil} {
				if code, v := g.press("allow-github", fieldsOf("rev", r)); code != 409 || v["code"] != "project_changed" {
					t.Errorf("%s, rev %v: %d %v", name, r, code, v)
				}
			}
			if profileRev(g.proj("proj")) != now || len(g.rows()) != 0 {
				t.Errorf("%s: it was changed, or a row was written: %q", name, g.rows())
			}
		}
	})

	t.Run("nothing on GitHub to allow it on", func(t *testing.T) {
		for words, owners := range map[string][]config.GitHubOwner{
			"this project has no GitHub connection: add a GitHub App connection":                              nil,
			"CuliBox cannot limit the personal access token of acme to this app: use a GitHub App connection": {onToken("acme", "shop-web")},
		} {
			g := newGHRig(t, false, owners...)
			before := profileRev(g.proj("proj"))
			code, v := g.press("allow-github", map[string]any{"rev": before})
			if code != 409 || v["code"] != "github_needed" || v["error"] != words || profileRev(g.proj("proj")) != before {
				t.Errorf("%d %v; want %q", code, v, words)
			}
		}
	})

	t.Run("all of what was shown, or nothing", func(t *testing.T) {
		g := newRig(t)
		real := g.appsRig.github
		g.appsRig.github = func(project string) needs.GitHubAccess {
			a := real(project)
			delete(a.Ceiling, "contents") // the screen says it is missing, and the project has it
			return a
		}
		code, v := g.press("allow-github", g.bodyOf("allow-github"))
		if code != 409 || v["code"] != "project_changed" || g.proj("proj").GitHub.AppPermissions != nil || len(g.rows()) != 0 {
			t.Fatalf("%d %v, rows %q", code, v, g.rows())
		}
	})

	// A profiles file edited by hand is loaded as it is. A level that is none counts as
	// missing on the screen, so the press puts the right one in its place.
	t.Run("a level that is none", func(t *testing.T) {
		g := newRig(t)
		p := g.proj("proj")
		p.GitHub = p.GitHub.Clone()
		p.GitHub.AppPermissions = map[string]string{"metadata": "read", "vulnerability_alerts": "none"}
		path := filepath.Join(t.TempDir(), "profiles.json")
		b, err := json.Marshal([]config.AgentConfig{p})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := profilestore.Open(path)
		if err != nil {
			t.Fatalf("the file is refused: %v", err)
		}
		pm := NewProfileManager(nil, nil, "", nil, st, func([]config.AgentConfig) {})
		pm.SetGitHubApps([]config.GitHubApp{{Name: "main", ClientID: "Iv1.abc"}, {Name: "labs", ClientID: "Iv1.def"}})
		g.pm, g.e.Projects, g.s.Profiles = pm, pm, pm
		if code, v := g.press("allow-github", g.bodyOf("allow-github")); code != 200 {
			t.Fatalf("%d %v", code, v)
		}
		if got := g.proj("proj").GitHub.AppPermissions; !reflect.DeepEqual(got, map[string]string{"metadata": "read", "vulnerability_alerts": "read"}) {
			t.Fatalf("app permissions %v", got)
		}
		if v := g.preview("proj"); len(v.Unmet) != 0 {
			t.Fatalf("still in the way: %+v", v.Unmet)
		}
	})

	t.Run("a project that changes during the press", func(t *testing.T) {
		g := newRig(t)
		body, real := g.bodyOf("allow-github"), g.appsRig.github
		g.appsRig.github = func(project string) needs.GitHubAccess {
			g.appsRig.github = real
			g.edit("proj", func(p *config.AgentConfig) { p.EgressAllow = nil })
			return real(project)
		}
		code, v := g.press("allow-github", body)
		if code != 409 || v["code"] != "project_changed" || g.proj("proj").GitHub.AppPermissions != nil || len(g.rows()) != 0 {
			t.Fatalf("%d %v, rows %q", code, v, g.rows())
		}
	})

	t.Run("the body names no permission", func(t *testing.T) {
		g := newRig(t)
		if code, v := g.press("allow-github", map[string]any{"rev": g.bodyOf("allow-github")["rev"], "permissions": []string{"contents"}}); code != 400 {
			t.Fatalf("%d %v", code, v)
		}
	})

	t.Run("a device token", func(t *testing.T) { refusedToADevice(t, newRig(t), "allow-github") })

	t.Run("no row, no change", func(t *testing.T) { noRowNoChange(t, newRig(t), "allow-github") })
}

// githubFixtureAt is another version of githubFixture without AWS, which reads the
// commit statuses too.
func githubFixtureAt(t *testing.T, version string) *catalog.Catalog {
	return appsFixtureWith(t, func(y string) string {
		src := strings.Replace(githubSource, "metadata: read", "metadata: read, statuses: read", 1)
		y = strings.Replace(y, "version: 1.0.0", "version: "+version, 1)
		from, to := strings.Index(y, "  demo:\n"), strings.Index(y, "steps:\n")
		return strings.ReplaceAll(y[:from]+src+y[to:], "sources: demo", "sources: code")
	})
}

// A press allows what was on the screen it came from: the card names what the confirmed
// version lacks, the dialog what the newest one does, and while an upgrade waits for its
// confirm these are two lists.
func TestAllowGitHubAllowsWhatWasShown(t *testing.T) {
	alerts, both := []string{"vulnerability_alerts"}, []string{"statuses", "vulnerability_alerts"}
	reads := func(keys []string) map[string]string {
		out := map[string]string{}
		for _, k := range keys {
			out[k] = "read"
		}
		return out
	}
	upgrade := func(g *ghRig, to *catalog.Catalog) {
		g.e.Svc.SetCatalog(to)
		if err := g.e.Svc.OnCatalogLoad(); err != nil {
			t.Fatal(err)
		}
	}
	// waiting is the app confirmed at 1.0.0 with a version that waits for a confirm, in
	// a project that lets apps read nothing more.
	waiting := func(t *testing.T, to *catalog.Catalog) *ghRig {
		g := newGHRig(t, false, onApp("acme", "main", "shop-web"))
		in := g.enable("proj")
		g.edit("proj", func(p *config.AgentConfig) { p.GitHub.AppPermissions = nil })
		upgrade(g, to)
		if now, err := g.st.GetInstance(in.ID); err != nil || now.Version != "1.0.0" {
			t.Fatalf("the upgrade did not wait: %+v, %v", now, err)
		}
		return g
	}
	allows := func(t *testing.T, g *ghRig, p AppsProblem, want []string) {
		t.Helper()
		if !slices.Equal(p.Permissions, want) {
			t.Fatalf("the screen names %q; want %q", p.Permissions, want)
		}
		code, v := g.press("allow-github", map[string]any{"rev": p.Rev})
		if code != 200 || !reflect.DeepEqual(g.proj("proj").GitHub.AppPermissions, reads(want)) || len(v["added"].([]any)) != len(want) {
			t.Fatalf("%d %v; the project has %v, the screen named %q", code, v, g.proj("proj").GitHub.AppPermissions, want)
		}
		if rows := g.rows(); len(rows) != 1 || !strings.HasSuffix(rows[0], ": "+strings.Join(want, ":read, ")+":read") {
			t.Fatalf("rows %q", rows)
		}
	}

	t.Run("from the card", func(t *testing.T) {
		g := waiting(t, githubFixtureAt(t, "1.1.0"))
		allows(t, g, g.allowOf(g.card("proj").Problems), alerts)
		// What the new version asks for besides is still to be allowed, in its dialog.
		if p := g.allowOf(g.preview("proj").Unmet); !slices.Equal(p.Permissions, []string{"statuses"}) {
			t.Fatalf("the dialog names %q", p.Permissions)
		}
	})

	t.Run("from the dialog", func(t *testing.T) {
		g := waiting(t, githubFixtureAt(t, "1.1.0"))
		allows(t, g, g.allowOf(g.preview("proj").Unmet), both)
	})

	t.Run("from the card, of a version that reads no GitHub", func(t *testing.T) {
		g := waiting(t, appsFixtureWith(t, func(y string) string { return strings.Replace(y, "version: 1.0.0", "version: 1.1.0", 1) }))
		allows(t, g, g.allowOf(g.card("proj").Problems), alerts)
	})

	t.Run("a dialog left open across an upgrade", func(t *testing.T) {
		g := newGHRig(t, false, onApp("acme", "main", "shop-web"))
		g.edit("proj", func(p *config.AgentConfig) { p.GitHub.AppPermissions = nil })
		open := g.allowOf(g.preview("proj").Unmet)
		upgrade(g, githubFixtureAt(t, "1.1.0"))
		code, v := g.press("allow-github", map[string]any{"rev": open.Rev})
		if code != 409 || v["code"] != "project_changed" || g.proj("proj").GitHub.AppPermissions != nil || len(g.rows()) != 0 {
			t.Fatalf("%d %v; the project has %v, rows %q", code, v, g.proj("proj").GitHub.AppPermissions, g.rows())
		}
		allows(t, g, g.allowOf(g.preview("proj").Unmet), both)
	})

	t.Run("the same dialog, of an app that is on", func(t *testing.T) {
		g := newGHRig(t, false, onApp("acme", "main", "shop-web"))
		g.enable("proj")
		g.edit("proj", func(p *config.AgentConfig) { p.GitHub.AppPermissions = nil })
		open := g.allowOf(g.preview("proj").Unmet)
		upgrade(g, githubFixtureAt(t, "1.1.0"))
		allows(t, g, open, alerts)
	})
}

func fieldsOf(k string, v any) map[string]any {
	if v == nil {
		return map[string]any{}
	}
	return map[string]any{k: v}
}

// refusedToADevice says that a device token gets the fixed refusal and nothing
// about the project, that this leaves one row, and that nothing changes.
func refusedToADevice(t *testing.T, g *ghRig, op string, repos ...string) {
	t.Helper()
	before := profileRev(g.proj("proj"))
	b, _ := json.Marshal(g.bodyOf(op, repos...))
	w := g.callAs("POST", fixtureAPI+"/"+op, string(b), credBearer, "http://"+host)
	if code, msg := errCode(t, w); w.Code != 403 || code != "" || msg != appsBrowserOnlyMsg {
		t.Fatalf("a device token: %d %s", w.Code, w.Body)
	}
	if got := g.rec.events; len(got) != 1 || got[0].Action != "app_refused" || got[0].Actor != "bearer" || got[0].Name != "proj/fixture" ||
		!strings.HasPrefix(got[0].Detail, appsPostOps[op]) {
		t.Fatalf("rows %+v", got)
	}
	if profileRev(g.proj("proj")) != before || len(g.gh.calls) != 0 {
		t.Fatal("a device token changed the project, or asked GitHub")
	}
}

// noRowNoChange says that a press whose audit row cannot be written changes
// nothing, and keeps the reason (a path of this machine) to the log.
func noRowNoChange(t *testing.T, g *ghRig, op string, repos ...string) {
	t.Helper()
	before, body := profileRev(g.proj("proj")), g.bodyOf(op, repos...)
	g.rec.err = errors.New("disk full: /srv/audit.db")
	if code, v := g.press(op, body); code != 500 || v["code"] != "save_failed" || strings.Contains(fmt.Sprint(v), "/srv") {
		t.Fatalf("%d %v", code, v)
	}
	if profileRev(g.proj("proj")) != before {
		t.Fatal("the project was changed with no row")
	}
	g.rec.err = nil
	if code, v := g.press(op, body); code != 200 {
		t.Fatalf("after that: %d %v", code, v)
	}
}

// ---- add-repos ----

func TestAddRepos(t *testing.T) {
	newRig := func(t *testing.T) *ghRig {
		g := newGHRig(t, false, onApp("Acme", "main", "shop-web"))
		g.edit("proj", func(p *config.AgentConfig) {
			p.GitHub.Permissions, p.Env = map[string]string{"contents": "write"}, map[string]string{"SHOP": "web"}
		})
		g.elsewhereIs(inOther("acme/Docs-Site", "main"), inOther("acme/shop-api", "main"))
		return g
	}
	can := func(v appPreview) []string {
		var out []string
		for _, e := range v.GitHub.Elsewhere {
			if e.CanAdd {
				out = append(out, e.Repo)
			}
		}
		return out
	}

	t.Run("what the server lists, and nothing else", func(t *testing.T) {
		g := newRig(t)
		before, v := g.proj("proj"), g.preview("proj")
		if !slices.Equal(can(v), []string{"acme/Docs-Site", "acme/shop-api"}) || v.GitHub.Sessions != "write" {
			t.Fatalf("offered %+v", v.GitHub)
		}
		// In another letter case and twice, it is still that one.
		code, got := g.press("add-repos", map[string]any{"rev": v.Rev, "repos": []string{"ACME/docs-site", "acme/Docs-Site"}})
		if code != 200 || !slices.Equal(strs(got["added"]), []string{"acme/Docs-Site"}) {
			t.Fatalf("%d %v", code, got)
		}
		after := g.proj("proj")
		if got["rev"] != profileRev(after) || !slices.Equal(after.GitHub.Owners[0].Repos, []string{"shop-web", "Docs-Site"}) {
			t.Fatalf("owners %+v, rev %v", after.GitHub.Owners, got["rev"])
		}
		after.GitHub = after.GitHub.Clone()
		after.GitHub.Owners[0].Repos = []string{"shop-web"}
		if profileRev(after) != profileRev(before) {
			t.Fatalf("something else changed: %+v, was %+v", after.GitHub, before.GitHub)
		}
		if rows := g.rows(); !slices.Equal(rows, []string{"updated proj 1 repository added for the app fixture: acme/Docs-Site"}) {
			t.Fatalf("rows %q", rows)
		}
	})

	t.Run("each refusal has its reason", func(t *testing.T) {
		g := newRig(t)
		full := make([]string, config.MaxGitHubRepos)
		for i := range full {
			full[i] = fmt.Sprintf("part-%03d", i)
		}
		g.save("proj", onApp("acme", "main", "shop-web"), onApp("acme-full", "main", full[1:]...), onToken("acme-pat", "shop-web"))
		here := inOther("acme-pat/shop-web", "main")
		here.OnToken = true // of this project
		g.elsewhereIs(inOther("acme-full/more-1", "main"), inOther("acme-full/more-2", "main"), inOther("acme-full/old-tool"), inOther("acme-labs/old-tool", "main"),
			inOther("acme-pat/docs-site", "main"), here, inOther("acme/docs-site", "main"), inOther("acme/shop-api", "labs"))
		v := g.preview("proj")
		if !slices.Equal(can(v), []string{"acme-full/more-1", "acme/docs-site"}) {
			t.Fatalf("offered %+v", v.GitHub.Elsewhere)
		}
		rev := profileRev(g.proj("proj"))
		for name, tc := range map[string]struct {
			repo, why string
			listed    bool
		}{
			"no other project has it":           {"acme/secret-plan", whyNotElsewhere, false},
			"covered here":                      {"acme/shop-web", whyNotElsewhere, false},
			"no owner":                          {"docs-site", whyNotElsewhere, false},
			"on a personal token":               {"acme-full/old-tool", whyOnToken, true},
			"on a personal token here":          {"acme-pat/shop-web", whyOnToken, true},
			"the owner is on a token here":      {"acme-pat/docs-site", "this project reaches acme-pat with a personal access token: apps need a GitHub App connection", true},
			"an owner this project lacks":       {"acme-labs/old-tool", "this project has no GitHub connection for acme-labs: add one in its settings first", true},
			"the owner is on another App here":  {"acme/shop-api", "this project reaches acme with another GitHub App, main", true},
			"one more than an owner's 100 here": {"acme-full/more-2", "a project can have 100 repositories of one owner, the most for acme-full", true},
		} {
			for _, repos := range [][]string{{tc.repo}, {"acme/docs-site", tc.repo}} {
				code, got := g.press("add-repos", map[string]any{"rev": rev, "repos": repos})
				want := []any{map[string]any{"repo": tc.repo, "why": tc.why}}
				if code != 409 || got["code"] != "repo_refused" || !reflect.DeepEqual(got["refused"], want) {
					t.Errorf("%s: %d %v; want %v", name, code, got, want)
				}
			}
			at := slices.IndexFunc(v.GitHub.Elsewhere, func(e appElsewhere) bool { return e.Repo == tc.repo })
			if tc.listed != (at >= 0) || at >= 0 && (v.GitHub.Elsewhere[at].Why != tc.why || v.GitHub.Elsewhere[at].CanAdd) {
				t.Errorf("%s: the list says %+v", name, v.GitHub.Elsewhere)
			}
		}
		if profileRev(g.proj("proj")) != rev || len(g.rows()) != 0 {
			t.Fatalf("a refused press changed something: %q", g.rows())
		}
		// Up to the hundredth it goes.
		if code, got := g.press("add-repos", map[string]any{"rev": rev, "repos": []string{"acme-full/more-1"}}); code != 200 {
			t.Fatalf("the hundredth: %d %v", code, got)
		}
		if o, _ := g.proj("proj").GitHub.OwnerEntry("acme-full"); len(o.Repos) != config.MaxGitHubRepos {
			t.Fatalf("%d repositories", len(o.Repos))
		}
	})

	t.Run("an App that is gone", func(t *testing.T) {
		g := newRig(t)
		g.pm.SetGitHubApps([]config.GitHubApp{{Name: "labs", ClientID: "Iv1.def"}})
		code, got := g.press("add-repos", map[string]any{"rev": profileRev(g.proj("proj")), "repos": []string{"acme/docs-site"}})
		if code != 409 || got["code"] != "repo_refused" || !strings.Contains(fmt.Sprint(got["refused"]), "the GitHub App main, used for Acme, is no longer set up in CuliBox") {
			t.Fatalf("%d %v", code, got)
		}
	})

	t.Run("none", func(t *testing.T) {
		g := newRig(t)
		for _, repos := range []any{nil, []string{}} {
			body := fieldsOf("repos", repos)
			body["rev"] = profileRev(g.proj("proj"))
			if code, got := g.press("add-repos", body); code != 400 {
				t.Errorf("%v: %d %v", repos, code, got)
			}
		}
	})

	t.Run("another project gave it up since", func(t *testing.T) {
		g := newRig(t)
		g.save("other", onApp("acme", "main", "docs-site", "shop-api"))
		g.e.ReposElsewhere = ifOtherHas("docs-site")
		v := g.preview("proj")
		if !slices.Equal(can(v), []string{"acme/docs-site"}) {
			t.Fatalf("offered %+v", v.GitHub.Elsewhere)
		}
		g.save("other", onApp("acme", "main", "shop-api"))
		if code, got := g.press("add-repos", map[string]any{"rev": v.Rev, "repos": can(v)}); code != 409 || got["code"] != "repo_refused" {
			t.Fatalf("%d %v", code, got)
		}
	})

	t.Run("a project that changed", func(t *testing.T) {
		g := newRig(t)
		v := g.preview("proj")
		g.edit("proj", func(p *config.AgentConfig) { p.GitHub.Permissions = nil })
		for _, rev := range []any{v.Rev, "", nil} {
			body := fieldsOf("rev", rev)
			body["repos"] = can(v)
			if code, got := g.press("add-repos", body); code != 409 || got["code"] != "project_changed" {
				t.Fatalf("rev %v: %d %v", rev, code, got)
			}
		}
	})

	t.Run("two at once are one write", func(t *testing.T) {
		g := newRig(t)
		v := g.preview("proj")
		var wg sync.WaitGroup
		codes := make([]int, 8)
		for i := range codes {
			wg.Go(func() {
				b, _ := json.Marshal(map[string]any{"rev": v.Rev, "repos": can(v)[i%2 : i%2+1]})
				codes[i] = g.call("POST", fixtureAPI+"/add-repos", string(b)).Code
			})
		}
		wg.Wait()
		slices.Sort(codes)
		if codes[0] != 200 || codes[1] != 409 || len(g.rows()) != 1 || len(g.proj("proj").GitHub.Owners[0].Repos) != 2 {
			t.Fatalf("answers %v, rows %q, %v", codes, g.rows(), g.proj("proj").GitHub.Owners)
		}
	})

	t.Run("the row starts with the count", func(t *testing.T) {
		g := newRig(t)
		var list []AppRepoElsewhere
		var asked []string
		for i := range 40 {
			asked = append(asked, fmt.Sprintf("acme/part-%03d", i))
			list = append(list, inOther(asked[i], "main"))
		}
		g.elsewhereIs(list...)
		if code, got := g.press("add-repos", map[string]any{"rev": profileRev(g.proj("proj")), "repos": asked}); code != 200 || !slices.Equal(strs(got["added"]), asked) {
			t.Fatalf("%d %v", code, got)
		}
		row, ok := strings.CutPrefix(g.rows()[0], "updated proj ")
		if !ok || !strings.HasPrefix(row, "40 repositories added for the app fixture: acme/part-000, acme/part-001, ") || len(row) > maxProfileDetail ||
			len(row) < maxProfileDetail-30 || !strings.HasSuffix(row, " more") {
			t.Fatalf("row %q", row)
		}
	})

	t.Run("a device token", func(t *testing.T) { refusedToADevice(t, newRig(t), "add-repos", "acme/docs-site") })

	t.Run("no row, no change", func(t *testing.T) { noRowNoChange(t, newRig(t), "add-repos", "acme/docs-site") })
}

// Whatever a stored app asks for, it is given no more than an app may have.
func TestMissingReads(t *testing.T) {
	b := &config.GitHubBinding{Permissions: map[string]string{"contents": "write"}, AppPermissions: map[string]string{"metadata": "read"}}
	if got := missingReads(b, []string{"actions", "administration", "contents", "metadata", "statuses"}); !slices.Equal(got, []string{"actions", "statuses"}) {
		t.Fatalf("%q", got)
	}
}

// A project of config.json is read only on every page. A press would store a copy of
// it, and what config.json says of it would count no more.
func TestGitHubPressesLeaveConfigProjectsAlone(t *testing.T) {
	g := newGHRig(t, false, onApp("acme", "main", "shop-web"))
	seed := g.proj("proj")
	seed.GitHub = seed.GitHub.Clone()
	seed.GitHub.AppPermissions = nil
	fs := newFakeStore()
	pm := NewProfileManager([]config.AgentConfig{seed}, nil, "", nil, fs, func([]config.AgentConfig) {})
	pm.SetGitHubApps([]config.GitHubApp{{Name: "main", ClientID: "Iv1.abc"}})
	g.pm, g.e.Projects, g.s.Profiles = pm, pm, pm
	g.elsewhereIs(inOther("acme/docs-site", "main"))
	v := g.preview("proj")
	const words = "this project is read only: change it in config.json, or duplicate it and use the copy"
	if e := v.GitHub.Elsewhere; len(e) != 1 || e[0].CanAdd || e[0].Why != words {
		t.Fatalf("elsewhere %+v", e)
	}
	for _, op := range []string{"allow-github", "add-repos"} {
		if code, got := g.press(op, g.bodyOf(op, "acme/docs-site")); code != 409 || got["code"] != "project_read_only" || got["error"] != words {
			t.Errorf("%s: %d %v", op, code, got)
		}
	}
	if _, stored := fs.Get("proj"); stored || len(g.rows()) != 0 {
		t.Fatalf("it was stored, or a row was written: %q", g.rows())
	}
	// A locked built-in is no template: what is not fixed of it can be changed.
	pm.SetLocked("proj", func(p config.AgentConfig) config.AgentConfig { return p })
	if code, got := g.press("allow-github", g.bodyOf("allow-github")); code != 200 {
		t.Fatalf("a locked built-in: %d %v", code, got)
	}
}

// A press is one step with the saves of projects: what another page saves between
// the look and the write is never overwritten.
func TestGitHubPressIsOneStep(t *testing.T) {
	// meanwhile runs change once, after the press looked at the project and before
	// it writes: a save has this check then, and holds no lock.
	meanwhile := func(g *ghRig, change func()) {
		g.edit("proj", func(p *config.AgentConfig) { p.ContextPaths = []string{"/srv/notes"} })
		g.pm.SetContextCheck(func(string) error {
			g.pm.SetContextCheck(nil)
			change()
			return nil
		})
	}
	for _, op := range []string{"allow-github", "add-repos"} {
		g := newGHRig(t, false, onApp("acme", "main", "shop-web"))
		g.edit("proj", func(p *config.AgentConfig) { p.GitHub.AppPermissions = nil })
		g.elsewhereIs(inOther("acme/docs-site", "main"))
		meanwhile(g, func() { g.edit("proj", func(p *config.AgentConfig) { p.EgressAllow = []string{"www.example.com"} }) })
		code, v := g.press(op, g.bodyOf(op, "acme/docs-site"))
		if code != 409 || v["code"] != "project_changed" || len(g.rows()) != 0 {
			t.Fatalf("%s: %d %v, rows %q", op, code, v, g.rows())
		}
		if p := g.proj("proj"); !slices.Equal(p.EgressAllow, []string{"www.example.com"}) || p.GitHub.AppPermissions != nil || len(p.GitHub.Owners[0].Repos) != 1 {
			t.Fatalf("%s: the other save was lost: %+v", op, p)
		}
	}
	// The same for a repository that another project gives up meanwhile.
	g := newGHRig(t, false, onApp("acme", "main", "shop-web"))
	g.save("other", onApp("acme", "main", "docs-site"))
	g.e.ReposElsewhere = ifOtherHas("docs-site")
	meanwhile(g, func() { g.save("other", onApp("acme", "main", "old-tool")) })
	code, v := g.press("add-repos", map[string]any{"rev": profileRev(g.proj("proj")), "repos": []string{"acme/docs-site"}})
	if code != 409 || v["code"] != "repo_refused" || len(g.rows()) != 0 || len(g.proj("proj").GitHub.Owners[0].Repos) != 1 {
		t.Fatalf("%d %v, rows %q", code, v, g.rows())
	}
}

// Whatever is missing, a press answers in words.
func TestGitHubPressesNotWired(t *testing.T) {
	g := newGHRig(t, false, onApp("acme", "main", "shop-web"))
	rev := profileRev(g.proj("proj"))
	bodies := map[string]map[string]any{"allow-github": {"rev": rev}, "add-repos": {"rev": rev, "repos": []string{"acme/docs-site"}}, "github-check": {}}
	for op, body := range bodies {
		// No such app, no such project.
		w := g.call("POST", "/api/projects/proj/apps/nothing/"+op, fields(body))
		if code, _ := errCode(t, w); w.Code != 404 || code != "no_such_app" {
			t.Errorf("%s of no app: %d %s", op, w.Code, w.Body)
		}
		w = g.call("POST", "/api/projects/gone/apps/fixture/"+op, fields(body))
		if code, _ := errCode(t, w); w.Code != 404 || code != "project_missing" {
			t.Errorf("%s of no project: %d %s", op, w.Code, w.Body)
		}
	}
	g.e.Projects, g.e.ReposElsewhere = nil, nil
	for _, op := range []string{"allow-github", "add-repos"} {
		if code, v := g.press(op, bodies[op]); code != 503 || v["error"] == "" {
			t.Errorf("%s with no projects: %d %v", op, code, v)
		}
	}
	if v := g.preview("proj"); v.Rev != "" || v.GitHub == nil || v.GitHub.Elsewhere != nil || v.GitHub.Sessions != "" || len(v.GitHub.Owners) != 1 {
		t.Errorf("preview with no projects: %q %+v", v.Rev, v.GitHub)
	}
	// An app that reads no GitHub.
	r := newAppsRig(t)
	g.elsewhereIs()
	r.e.Projects, r.e.ReposElsewhere = g.pm, g.e.ReposElsewhere
	for _, op := range []string{"allow-github", "add-repos"} {
		w := r.call("POST", fixtureAPI+"/"+op, fields(bodies[op]))
		if code, _ := errCode(t, w); w.Code != 409 || code != "no_github" {
			t.Errorf("%s of an app with AWS only: %d %s", op, w.Code, w.Body)
		}
	}
	if w := r.call("POST", fixtureAPI+"/github-check", `{}`); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"owners":[]}` {
		t.Errorf("check of an app with AWS only: %d %s", w.Code, w.Body)
	}
}

// ---- github-check ----

type checked struct {
	Owners []struct {
		Owner, State, URL, Text string
		Missing                 []string
	}
}

func (g *ghRig) check() (out checked) {
	g.t.Helper()
	g.decode(g.call("POST", fixtureAPI+"/github-check", `{}`), &out)
	return out
}

func TestGitHubCheck(t *testing.T) {
	const page = "https://github.com/organizations/acme/settings/installations/7"
	const secret = "ghs_test from GitHub"
	for name, tc := range map[string]struct {
		access  ghapp.AppAccess
		err     error
		state   string
		missing []string
		url     string
		text    string
	}{
		"all there": {access: ghapp.AppAccess{AppAsks: true}, state: "ok"},
		"the App does not ask": {access: ghapp.AppAccess{Missing: []string{"contents", "vulnerability_alerts"}, SettingsURL: page},
			state: "app_lacks", missing: []string{"Dependabot alerts", "code"}, url: page},
		"not accepted": {access: ghapp.AppAccess{Missing: []string{"vulnerability_alerts"}, AppAsks: true, AcceptURL: page},
			state: "not_accepted", missing: []string{"Dependabot alerts"}, url: page},
		"no address": {access: ghapp.AppAccess{Missing: []string{"vulnerability_alerts"}, AppAsks: true}, state: "not_accepted", missing: []string{"Dependabot alerts"}},
		"an address elsewhere": {access: ghapp.AppAccess{Missing: []string{"contents"}, SettingsURL: "https://github.com.evil.example/x"},
			state: "app_lacks", missing: []string{"code"}},
		"not installed": {err: fmt.Errorf("wrapped: %w", &ghapp.NotInstalledError{Owner: "acme", InstallURL: "https://github.com/apps/culibox-main/installations/new"}),
			state: "not_installed", url: "https://github.com/apps/culibox-main/installations/new"},
		"not installed, an odd address": {err: &ghapp.NotInstalledError{Owner: "acme", InstallURL: "https://github.com/" + secret}, state: "not_installed"},
		"suspended":                     {err: ghapp.ErrSuspended, state: "unknown", text: "the GitHub App main is suspended for acme: unsuspend it on GitHub"},
		"the store is locked":           {err: fmt.Errorf("x: %w", credref.ErrLocked), state: "unknown", text: "the credential store is locked"},
		"GitHub says no":                {err: &ghapp.APIError{Status: 500, Msg: secret}, state: "unknown", text: "GitHub could not be asked now"},
		"an answer and an error":        {access: ghapp.AppAccess{AppAsks: true}, err: errors.New(secret), state: "unknown", text: "GitHub could not be asked now"},
	} {
		g := newGHRig(t, false, onApp("acme", "main", "shop-web"), onToken("acme-labs", "old-tool"))
		g.gh.access, g.gh.err = tc.access, tc.err
		w := g.call("POST", fixtureAPI+"/github-check", `{}`)
		var got checked
		g.decode(w, &got)
		if len(got.Owners) != 1 {
			t.Fatalf("%s: %s", name, w.Body)
		}
		o := got.Owners[0]
		if o.Owner != "acme" || o.State != tc.state || !slices.Equal(o.Missing, tc.missing) || o.URL != tc.url || o.Text != tc.text {
			t.Errorf("%s: %s", name, w.Body)
		}
		if strings.Contains(w.Body.String(), secret) || !strings.Contains(w.Body.String(), `"missing":[`) {
			t.Errorf("%s: %s", name, w.Body)
		}
		if !slices.Equal(g.gh.calls, []string{"access main acme contents:read metadata:read vulnerability_alerts:read"}) {
			t.Errorf("%s: asked %q", name, g.gh.calls)
		}
	}
}

func TestGitHubCheckAsksNoMoreThanItMay(t *testing.T) {
	var owners []config.GitHubOwner
	for i := range 12 {
		owners = append(owners, onApp(fmt.Sprintf("acme-%02d", i), "main", "shop-web"))
	}
	g := newGHRig(t, false, owners...)
	g.gh.access.AppAsks = true
	got := g.check()
	ok, unknown := 0, 0
	for _, o := range got.Owners {
		switch {
		case o.State == "ok":
			ok++
		case o.State == "unknown" && o.Text == "too many GitHub calls just now":
			unknown++
		}
	}
	if ok != 10 || unknown != 2 || len(g.gh.calls) != 10 {
		t.Fatalf("%d ok, %d not asked, %d calls", ok, unknown, len(g.gh.calls))
	}
	if got.Owners[0].Owner != "acme-00" || got.Owners[11].Owner != "acme-11" {
		t.Fatalf("order %+v", got.Owners)
	}
}

// One deadline for all the owners: what is not asked by then costs no call, and
// the answer comes.
func TestGitHubCheckHasOneDeadline(t *testing.T) {
	defer func(d time.Duration) { ghCheckTimeout = d }(ghCheckTimeout)
	if ghCheckTimeout != 20*time.Second {
		t.Fatalf("the deadline is %v", ghCheckTimeout)
	}
	ghCheckTimeout = 500 * time.Millisecond // the first owner is asked before it, on a busy machine too
	g := newGHRig(t, false, onApp("acme", "main", "shop-web"), onApp("acme-labs", "labs", "old-tool"), onApp("acme-ops", "labs", "old-tool"))
	g.gh.wait = true
	start := time.Now()
	got := g.check()
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("it took %v", took)
	}
	for _, o := range got.Owners {
		if o.State != "unknown" || o.Text != "GitHub could not be asked now" {
			t.Errorf("%+v", o)
		}
	}
	if len(got.Owners) != 3 || len(g.gh.calls) != 1 || g.s.ghLimit.n != 1 {
		t.Fatalf("%d owners, asked %q, budget %d", len(got.Owners), g.gh.calls, g.s.ghLimit.n)
	}
}

func TestGitHubCheckNeverBlocksTurnOn(t *testing.T) {
	g := newGHRig(t, false, onApp("acme", "main", "shop-web"), onApp("acme-labs", "labs", "old-tool"))
	g.gh.err = errors.New("no route")
	for _, o := range g.check().Owners {
		if o.State != "unknown" {
			t.Fatalf("%+v", o)
		}
	}
	// Nothing wired: said in words, and nobody is asked.
	g.s.CredGitHub = nil
	for _, o := range g.check().Owners {
		if o.State != "unknown" || o.Text != "GitHub Apps are off on this machine, so GitHub was not asked" || o.URL != "" {
			t.Fatalf("not wired: %+v", o)
		}
	}
	g.enable("proj")

	// An App that is no longer set up is not asked about.
	g = newGHRig(t, false, onApp("acme", "main", "shop-web"))
	g.pm.SetGitHubApps(nil)
	if o := g.check().Owners[0]; o.State != "unknown" || o.Text != "the GitHub App main, used for acme, is no longer set up in CuliBox: add it again" || len(g.gh.calls) != 0 {
		t.Fatalf("%+v, asked %q", o, g.gh.calls)
	}
}

// ---- the card ----

// A pause for repositories names those that are missing now, on the card and in the
// problem, whatever the reason stored when it paused.
func TestCardNamesTheRepositoriesOfAPause(t *testing.T) {
	g := newGHRig(t, false, onApp("acme", "main", "shop-web"))
	in := g.approved()
	g.save("proj", onApp("acme", "main", "shop-web", "shop-api"))
	if err := g.e.Svc.Tick(g.now); err != nil {
		t.Fatal(err)
	}
	if got, _ := g.st.GetInstance(in.ID); got.PauseReason != apps.ReasonReposAdded+" (acme/shop-api)" {
		t.Fatalf("stored %q", got.PauseReason)
	}
	g.save("proj", onApp("acme", "main", "shop-web", "docs-site", "old-tool"))
	const words = apps.ReasonReposAdded + " (2 repositories: acme/docs-site, acme/old-tool)"
	c := g.card("proj")
	at := slices.IndexFunc(c.Problems, func(p AppsProblem) bool { return p.Kind == apps.PausedNeedReconfirm })
	if at < 0 || c.StateText != "Paused: "+words || c.PauseReason != words || c.Problems[at].Text != "Paused: "+words || c.Problems[at].Fix != "reconfirm" ||
		!slices.Equal(c.Problems[at].Repos, []string{"acme/docs-site", "acme/old-tool"}) {
		t.Fatalf("card %q %q %+v", c.StateText, c.PauseReason, c.Problems)
	}
	// Both lists are there: what is approved, and what the app may do now.
	if a := c.Approval; !slices.Equal(a.Targets[0].Repos, []string{"shop-web"}) || !slices.Equal(a.LiveTargets[0].Repos, []string{"docs-site", "old-tool", "shop-web"}) ||
		a.LiveTargets[0].App != "main" {
		t.Fatalf("approval %+v", a)
	}

	g.save("proj", onApp("acme", "main", "shop-web"))
	if c := g.card("proj"); c.StateText != "Paused: confirm what this app asks for now" || c.PauseReason != "" || len(c.Problems[0].Repos) != 0 {
		t.Fatalf("taken out again: %q %q %+v", c.StateText, c.PauseReason, c.Problems)
	}
}

// In trial and for Renew the live list is what the press approves.
func TestCardShowsTheLiveTargets(t *testing.T) {
	g := newGHRig(t, true, onApp("acme", "main", "shop-web"))
	g.enable("proj")
	g.save("proj", onApp("acme", "main", "shop-api", "shop-web"))
	a := g.card("proj").Approval
	if a.State != string(permission.Trial) || len(a.LiveTargets) != 2 || !slices.Equal(a.LiveTargets[1].Repos, []string{"shop-api", "shop-web"}) {
		t.Fatalf("in trial: %+v", a)
	}
	in, _ := g.st.FindInstance("proj", "fixture")
	if a.PowerDigest != g.e.Svc.Live(in).Power.Digest() {
		t.Fatal("the digest is not of the targets that are shown")
	}
	// Not known: null, never an empty list that reads as "nothing".
	g.pmu.Lock()
	delete(g.projs, "proj")
	g.pmu.Unlock()
	if a := approvalView(in, g.e.Svc.Live(in)); a.LiveTargets != nil || a.PowerDigest != "" || len(a.Targets) != 2 {
		t.Fatalf("not known: %+v", a)
	}
}

// The card's button posts the rev of the entry it is in.
func TestCardAllowsGitHub(t *testing.T) {
	g := newGHRig(t, false, onApp("acme", "main", "shop-web"))
	g.enable("proj")
	g.edit("proj", func(p *config.AgentConfig) { p.GitHub.AppPermissions = nil })
	find := func() *AppsProblem {
		for _, p := range g.card("proj").Problems {
			if p.Fix == needs.FixAllowGitHub {
				return &p
			}
		}
		return nil
	}
	p := find()
	if p == nil || !slices.Equal(p.Permissions, []string{"vulnerability_alerts"}) || p.Text != "this project does not let apps read Dependabot alerts yet" {
		t.Fatalf("problem %+v", p)
	}
	if code, v := g.press("allow-github", map[string]any{"rev": p.Rev}); code != 200 {
		t.Fatalf("%d %v", code, v)
	}
	if p := find(); p != nil {
		t.Fatalf("still there: %+v", p)
	}
	// The card a press answers with has it too.
	g.edit("proj", func(p *config.AgentConfig) { p.GitHub.AppPermissions = nil })
	var v struct{ App appCard }
	g.decode(g.call("POST", fixtureAPI+"/schedule", `{"hhmm":"08:30"}`), &v)
	if i := slices.IndexFunc(v.App.Problems, func(p AppsProblem) bool { return p.Fix == needs.FixAllowGitHub }); i < 0 || v.App.Problems[i].Rev != p.Rev {
		t.Fatalf("problems %+v", v.App.Problems)
	}
}

func TestCardCountsWhatNeedsYou(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	if c := g.card("proj"); c.NeedsYou == nil || *c.NeedsYou != 0 {
		t.Fatalf("no report: %v", c.NeedsYou)
	}
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	finding := func(id string, collapsed, needsYou bool) map[string]any {
		return map[string]any{"id": id, "group": "g", "title": "t " + id, "collapsed": collapsed, "needs_you": needsYou,
			"options": []any{map[string]any{"id": "real", "label": "Real"}}}
	}
	b, _ := json.Marshal(map[string]any{"findings": []any{finding("a", false, true), finding("b", false, true), finding("c", false, false), finding("d", true, true)}})
	g.keep(in, run.ID, "report", "report.json", string(b))
	want := func(open, needsYou int) {
		t.Helper()
		if c := g.card("proj"); c.OpenFindings == nil || *c.OpenFindings != open || c.NeedsYou == nil || *c.NeedsYou != needsYou {
			t.Fatalf("open %v, needs you %v; want %d and %d", c.OpenFindings, c.NeedsYou, open, needsYou)
		}
	}
	want(3, 2)
	want(3, 2) // the parsed report is remembered
	w := g.call("POST", fixtureAPI+"/runs/"+run.ID+"/feedback", `{"finding_id":"a","answer":"real"}`)
	if w.Code/100 != 2 {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	want(3, 1)
	// The report's own list says which.
	var list struct {
		Findings []map[string]any `json:"findings"`
	}
	g.decode(g.call("GET", fixtureAPI+"/runs/"+run.ID+"/findings", ""), &list)
	if len(list.Findings) != 4 || list.Findings[1]["needs_you"] != true || list.Findings[2]["needs_you"] == true {
		t.Fatalf("findings %v", list.Findings)
	}
	// A report that cannot be read counts nothing: null, not 0.
	g.keep(in, g.trialRun(in, store.StateSucceeded, "ok", nil).ID, "report", "report.json", `{"findings":[{"id":""}]}`)
	if c := g.card("proj"); c.OpenFindings != nil || c.NeedsYou != nil {
		t.Fatalf("a broken report: open %v, needs you %v", c.OpenFindings, c.NeedsYou)
	}
}

// ---- a run ----

func TestMintsNameTheOwner(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	steps, err := g.st.ListSteps(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	row := func(r broker.Row) broker.Row {
		r.Profile, r.SessionID = broker.StepActor(in.ID), steps[0].Principal
		return r
	}
	gh := func(owner string, repos int, o broker.Outcome) broker.Row {
		return row(broker.Row{Provider: broker.ProviderGitHub, Subject: owner, Repos: repos, Outcome: o})
	}
	g.mints = []broker.Row{row(broker.Row{Entry: "prod", AccountID: "123456789012", Outcome: broker.OutcomeMinted}),
		gh("acme", 3, broker.OutcomeMinted), gh("acme-labs", 1, broker.OutcomeMinted), gh("acme", 3, broker.OutcomeMinted), gh("acme", 2, broker.OutcomeMinted),
		gh("acme", 3, broker.OutcomeRevoked)}
	var v struct {
		Measured struct{ Mints []map[string]any }
	}
	g.decode(g.call("GET", fixtureAPI+"/runs/"+run.ID, ""), &v)
	want := []map[string]any{
		{"provider": "aws", "connection": "prod", "outcome": "minted", "account_id": "123456789012", "full_access": false, "count": 1.0},
		{"provider": "github", "connection": "", "owner": "acme", "repos": 3.0, "outcome": "minted", "full_access": false, "count": 2.0},
		{"provider": "github", "connection": "", "owner": "acme-labs", "repos": 1.0, "outcome": "minted", "full_access": false, "count": 1.0},
		{"provider": "github", "connection": "", "owner": "acme", "repos": 2.0, "outcome": "minted", "full_access": false, "count": 1.0},
		{"provider": "github", "connection": "", "owner": "acme", "repos": 3.0, "outcome": "revoked", "full_access": false, "count": 1.0},
	}
	if !reflect.DeepEqual(v.Measured.Mints, want) {
		b, _ := json.MarshalIndent(v.Measured.Mints, "", " ")
		t.Fatalf("mints %s", b)
	}
}

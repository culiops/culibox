package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/ghapp"
	"github.com/culiops/culibox/internal/secretstore"
)

func TestSaveChecksGitHubApps(t *testing.T) {
	pm := NewProfileManager(nil, nil, config.RuntimeBox, nil, newFakeStore(), func([]config.AgentConfig) {})
	p := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox,
		GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "culiops", App: "main", Repos: []string{"agent-box"}}}}}

	if err := pm.Save(p); err == nil || !strings.Contains(err.Error(), `"main"`) {
		t.Fatalf("an unknown App must be refused naming it, got %v", err)
	}
	pm.SetGitHubApps([]config.GitHubApp{{Name: "main", ClientID: "x", PrivateKey: config.KeyRef{Type: "file", Path: "/k"}}})
	if err := pm.Save(p); err != nil {
		t.Fatalf("a defined App should save: %v", err)
	}
}

// ChangeGitHub writes the binding and nothing else, only on the revision that was
// shown, and not at all when there is nothing to do or a profile is read only.
func TestChangeGitHub(t *testing.T) {
	fs := newFakeStore()
	binding := &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "acme", App: "main", Repos: []string{"shop-web"}}}}
	pm := NewProfileManager([]config.AgentConfig{{Name: "seed", Bin: "claude", Runtime: config.RuntimeBox, GitHub: binding}},
		nil, "", nil, fs, func([]config.AgentConfig) {})
	pm.SetGitHubApps([]config.GitHubApp{{Name: "main", ClientID: "Iv1.abc"}})
	if err := pm.Save(config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, EgressAllow: []string{"www.example.com"}, GitHub: binding}); err != nil {
		t.Fatal(err)
	}
	add := func(detail string, err error) func(*config.GitHubBinding, []config.AgentConfig) (string, error) {
		return func(b *config.GitHubBinding, _ []config.AgentConfig) (string, error) {
			b.Owners[0].Repos = append(b.Owners[0].Repos, "docs-site")
			return detail, err
		}
	}
	repos := func(name string) []string {
		p, _ := pm.Get(name)
		return p.GitHub.Owners[0].Repos
	}
	before, _ := pm.Get("p")
	rev := profileRev(before)
	refused := errors.New("no")
	for _, c := range []struct {
		name, project, rev string
		change             func(*config.GitHubBinding, []config.AgentConfig) (string, error)
		want               error
	}{
		{"nothing to do", "p", rev, add("", nil), nil},
		{"refused", "p", rev, add("x", refused), refused},
		{"no revision", "p", "", add("x", nil), ErrProfileChanged},
		{"another revision", "p", "0123", add("x", nil), ErrProfileChanged},
		{"no such profile", "gone", rev, add("x", nil), ErrProfileGone},
		{"of config.json", "seed", profileRev(config.AgentConfig{}), add("x", nil), errProfileReadOnly},
	} {
		if got, err := pm.ChangeGitHub(c.project, c.rev, c.change); !errors.Is(err, c.want) || got != c.rev {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
	if got := repos("p"); len(got) != 1 || len(repos("seed")) != 1 {
		t.Fatalf("it was changed: %v", got)
	}
	after, err := pm.ChangeGitHub("p", rev, add("one repository", nil))
	p, _ := pm.Get("p")
	if err != nil || after == rev || after != profileRev(p) || !slices.Equal(repos("p"), []string{"shop-web", "docs-site"}) {
		t.Fatalf("%q, %v, %v", after, err, repos("p"))
	}
	p.GitHub = before.GitHub
	if profileRev(p) != rev {
		t.Fatal("more than the binding changed")
	}
	if pm.ReadOnly("p") || !pm.ReadOnly("seed") {
		t.Fatal("only the one of config.json is read only")
	}
}

func TestProfileViewGitHubWriteFlags(t *testing.T) {
	seeds := []config.AgentConfig{
		{Name: "pat", Bin: "claude", Runtime: config.RuntimeBox,
			GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "culiops", Token: "gh-pat", Repos: []string{"agent-box"}}}}},
		{Name: "app-default", Bin: "claude", Runtime: config.RuntimeBox,
			GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "culiops", App: "main", Repos: []string{"agent-box"}}}}},
		{Name: "app-write", Bin: "claude", Runtime: config.RuntimeBox,
			GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "culiops", App: "main", Repos: []string{"agent-box"}}},
				Permissions: map[string]string{"contents": "write", "metadata": "read"}}},
		{Name: "none", Bin: "claude", Runtime: config.RuntimeBox},
	}
	pm := NewProfileManager(seeds, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	got := map[string]ProfileView{}
	for _, v := range pm.Views() {
		got[v.Name] = v
	}
	for name, want := range map[string][2]bool{
		"pat": {true, true}, "app-default": {false, false}, "app-write": {true, false}, "none": {false, false},
	} {
		if v := got[name]; v.GitHubWrite != want[0] || v.GitHubPAT != want[1] {
			t.Errorf("%s: github_write=%v github_pat=%v, want %v", name, v.GitHubWrite, v.GitHubPAT, want)
		}
	}
	// Both flags are omitted when false, so an App-default profile's JSON is unchanged.
	b, err := json.Marshal(got["app-default"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "github_write") || strings.Contains(string(b), "github_pat") {
		t.Errorf("app-default view carries a write flag: %s", b)
	}
	b, _ = json.Marshal(got["pat"])
	if !strings.Contains(string(b), `"github_write":true`) || !strings.Contains(string(b), `"github_pat":true`) {
		t.Errorf("pat view = %s", b)
	}
}

// ghSaveServer is a Server with an editable profile store, one defined App
// "main" and a fake GitHub App service.
func ghSaveServer(t *testing.T) (*Server, *fakeGHApps) {
	t.Helper()
	pm := NewProfileManager(nil, nil, config.RuntimeBox, nil, newFakeStore(), func([]config.AgentConfig) {})
	pm.SetGitHubApps([]config.GitHubApp{{Name: "main", ClientID: "x", PrivateKey: config.KeyRef{Type: "file", Path: "/k"}}})
	gh := &fakeGHApps{}
	return &Server{Profiles: pm, CredGitHub: gh}, gh
}

// ghProfileBody is a Box profile body with the given github.owners JSON.
func ghProfileBody(name, desc, owners string) string {
	return `{"name":"` + name + `","bin":"claude","runtime":"box","description":"` + desc + `","github":{"owners":` + owners + `}}`
}

const ghOwnerCuliops = `[{"owner":"culiops","app":"main","repos":["agent-box"]}]`

func TestProfileSaveRefusesUninstalledApp(t *testing.T) {
	const url = "https://github.com/apps/culibox-main/installations/new"
	s, gh := ghSaveServer(t)
	gh.err = &ghapp.NotInstalledError{Owner: "culiops", InstallURL: url}

	rec := postProfile(s, ghProfileBody("p", "", ghOwnerCuliops))
	if rec.Code != 400 {
		t.Fatalf("code %d body %s", rec.Code, rec.Body)
	}
	m := apiBody(t, rec)
	if m["code"] != "github_not_installed" || m["field"] != "github.owners[0].owner" || m["owner"] != "culiops" || m["install_url"] != url {
		t.Fatalf("body: %s", rec.Body)
	}
	if want := `the GitHub App "main" is not installed on culiops; install it at ` + url + `, then save again`; m["error"] != want {
		t.Errorf("error = %v", m["error"])
	}
	if _, ok := s.Profiles.Get("p"); ok {
		t.Error("a refused save stored the profile")
	}
	// The same through the editor's PUT of an existing profile, on its second owner.
	gh.err = nil
	if rec := postProfile(s, ghProfileBody("q", "", ghOwnerCuliops)); rec.Code != 201 {
		t.Fatalf("seed: %d %s", rec.Code, rec.Body)
	}
	gh.err = &ghapp.NotInstalledError{Owner: "acme", InstallURL: url}
	two := `[{"owner":"culiops","app":"main","repos":["agent-box"]},{"owner":"acme","app":"main","repos":["x"]}]`
	rec = putProfile(t, s, "q", ghProfileBody("q", "", two))
	if rec.Code != 400 || apiBody(t, rec)["field"] != "github.owners[1].owner" || apiBody(t, rec)["owner"] != "acme" {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
}

// A link that is not the App install page's shape is dropped, and the sentence
// does not carry it either.
func TestProfileSaveRefusalDropsAnInvalidInstallURL(t *testing.T) {
	s, gh := ghSaveServer(t)
	gh.err = &ghapp.NotInstalledError{Owner: "culiops", InstallURL: "javascript:x"}
	rec := postProfile(s, ghProfileBody("p", "", ghOwnerCuliops))
	if rec.Code != 400 {
		t.Fatalf("code %d body %s", rec.Code, rec.Body)
	}
	m := apiBody(t, rec)
	if _, has := m["install_url"]; has {
		t.Errorf("install_url sent: %s", rec.Body)
	}
	if want := `the GitHub App "main" is not installed on culiops; install it from the App's page on GitHub, then save again`; m["error"] != want {
		t.Errorf("error = %v", m["error"])
	}
	if strings.Contains(rec.Body.String(), "javascript") {
		t.Errorf("body carries the bad link: %s", rec.Body)
	}
}

func TestProfileSaveChecksOnlyNewOwners(t *testing.T) {
	s, gh := ghSaveServer(t)
	if rec := postProfile(s, ghProfileBody("p", "", ghOwnerCuliops)); rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if want := []string{"installation main culiops"}; !slices.Equal(gh.calls, want) {
		t.Fatalf("create calls = %v, want %v", gh.calls, want)
	}
	gh.calls = nil

	if rec := putProfile(t, s, "p", ghProfileBody("p", "changed", ghOwnerCuliops)); rec.Code != 200 {
		t.Fatalf("description: %d %s", rec.Code, rec.Body)
	}
	upper := `[{"owner":"Culiops","app":"main","repos":["agent-box"]}]`
	if rec := putProfile(t, s, "p", ghProfileBody("p", "changed", upper)); rec.Code != 200 {
		t.Fatalf("case: %d %s", rec.Code, rec.Body)
	}
	if len(gh.calls) != 0 {
		t.Fatalf("unchanged owners were checked: %v", gh.calls)
	}
	two := `[{"owner":"Culiops","app":"main","repos":["agent-box"]},{"owner":"acme","app":"main","repos":["x"]}]`
	if rec := putProfile(t, s, "p", ghProfileBody("p", "changed", two)); rec.Code != 200 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	if want := []string{"installation main acme"}; !slices.Equal(gh.calls, want) {
		t.Fatalf("calls = %v, want %v", gh.calls, want)
	}
}

func TestProfileSaveInstallCheckUnavailableWarns(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("x: %w", credref.ErrLocked), "was not checked for culiops (the credential store is locked); if it is not installed there, sessions get no GitHub token"},
		{&ghapp.APIError{Status: 502, Msg: "secret /home/x"}, "was not checked for culiops (GitHub could not be reached)"},
		{&secretstore.UnavailableError{Kind: secretstore.KindStoreUnreadable, Reason: "/home/x/store"}, "was not checked for culiops (the credential store could not be read)"},
		{&secretstore.UnavailableError{Kind: secretstore.KindAccess, Reason: "denied"}, "was not checked for culiops (the Keychain could not be read)"},
	} {
		s, gh := ghSaveServer(t)
		gh.err = tc.err
		rec := postProfile(s, ghProfileBody("p", "", ghOwnerCuliops))
		if rec.Code != 201 {
			t.Fatalf("%v: code %d body %s", tc.err, rec.Code, rec.Body)
		}
		if !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%v: warnings missing %q: %s", tc.err, tc.want, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "/home/x") || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%v: the warning carries raw text: %s", tc.err, rec.Body)
		}
		if _, ok := s.Profiles.Get("p"); !ok {
			t.Errorf("%v: the save did not stand", tc.err)
		}
	}

	// The 11th check in a minute is not made: the save stands with a warning.
	s, gh := ghSaveServer(t)
	for i := 0; i < 10; i++ {
		if rec := postProfile(s, ghProfileBody(fmt.Sprintf("p%d", i), "", ghOwnerCuliops)); rec.Code != 201 || strings.Contains(rec.Body.String(), "warnings") {
			t.Fatalf("check %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	rec := postProfile(s, ghProfileBody("p10", "", ghOwnerCuliops))
	if rec.Code != 201 || !strings.Contains(rec.Body.String(), "was not checked for culiops (too many GitHub calls just now)") {
		t.Fatalf("11th: %d %s", rec.Code, rec.Body)
	}
	if len(gh.calls) != 10 {
		t.Errorf("calls = %d, want 10", len(gh.calls))
	}
}

func TestProfileSaveSkipsPATOwnersAndNoService(t *testing.T) {
	s, gh := ghSaveServer(t)
	pat := config.AgentConfig{Name: "pat", GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "culiops", Token: "gh-pat"}}}}
	if w, err := s.githubInstallCheck(context.Background(), pat, nil); err != nil || len(w) != 0 || len(gh.calls) != 0 {
		t.Fatalf("PAT owner: warnings %v err %v calls %v", w, err, gh.calls)
	}
	s.CredGitHub = nil
	rec := postProfile(s, ghProfileBody("p", "", ghOwnerCuliops))
	if rec.Code != 201 || strings.Contains(rec.Body.String(), "GitHub App") {
		t.Fatalf("no service: %d %s", rec.Code, rec.Body)
	}
}

// An invalid save is refused on its own error before any GitHub call, even when
// the App would also be refused.
func TestProfileSaveValidatesBeforeTheInstallCheck(t *testing.T) {
	s, gh := ghSaveServer(t)
	gh.err = &ghapp.NotInstalledError{Owner: "culiops"}
	rec := postProfile(s, ghProfileBody("", "", ghOwnerCuliops))
	if rec.Code != 400 || apiBody(t, rec)["code"] != nil || apiBody(t, rec)["field"] != "name" || len(gh.calls) != 0 || s.ghLimit.n != 0 {
		t.Fatalf("post: %d %s calls %v budget %d", rec.Code, rec.Body, gh.calls, s.ghLimit.n)
	}
	gh.err = nil
	if rec := postProfile(s, ghProfileBody("p", "", ghOwnerCuliops)); rec.Code != 201 {
		t.Fatalf("seed: %d %s", rec.Code, rec.Body)
	}
	gh.calls, gh.err = nil, &ghapp.NotInstalledError{Owner: "acme"}
	bad := strings.Replace(ghProfileBody("p", "", `[{"owner":"culiops","app":"main","repos":["x"]},{"owner":"acme","app":"main","repos":["x"]}]`), `"bin":"claude"`, `"bin":""`, 1)
	rec = putProfile(t, s, "p", bad)
	if rec.Code != 400 || apiBody(t, rec)["code"] != nil || apiBody(t, rec)["field"] != "bin" || len(gh.calls) != 0 {
		t.Fatalf("put: %d %s calls %v", rec.Code, rec.Body, gh.calls)
	}
}

// Once the context is done, an owner is not checked and takes no budget.
func TestGitHubInstallCheckDoneContextSpendsNoBudget(t *testing.T) {
	s, gh := ghSaveServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := config.AgentConfig{Name: "p", GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{
		{Owner: "culiops", App: "main"}, {Owner: "acme", App: "main"}}}}
	w, err := s.githubInstallCheck(ctx, p, nil)
	if err != nil || len(w) != 2 || len(gh.calls) != 0 || s.ghLimit.n != 0 {
		t.Fatalf("warnings %v err %v calls %v budget %d", w, err, gh.calls, s.ghLimit.n)
	}
	if !strings.Contains(w[0], "was not checked for culiops (GitHub could not be reached)") {
		t.Errorf("warning = %q", w[0])
	}
}

// An invalid owner is not asked about, and one (App, owner) pair is checked once
// however often or in whatever case it is repeated.
func TestGitHubInstallCheckSkipsInvalidOwnerAndDedupes(t *testing.T) {
	s, gh := ghSaveServer(t)
	p := config.AgentConfig{Name: "p", GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{
		{Owner: "-bad", App: "main"}, {Owner: "culiops", App: "main"}, {Owner: "Culiops", App: "main"}, {Owner: "culiops", App: "other"}}}}
	if w, err := s.githubInstallCheck(context.Background(), p, nil); err != nil || len(w) != 0 {
		t.Fatalf("warnings %v err %v", w, err)
	}
	if want := []string{"installation main culiops", "installation other culiops"}; !slices.Equal(gh.calls, want) {
		t.Fatalf("calls = %v, want %v", gh.calls, want)
	}
}

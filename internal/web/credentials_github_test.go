package web

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/ghapp"
	"github.com/culiops/culibox/internal/secretstore"
)

// fakeGHApps is a GitHubAppService with a recorded call list and canned answers.
type fakeGHApps struct {
	mu    sync.Mutex
	calls []string
	list  ghapp.RepoList
	err   error
	// access answers AppAccess; with wait it answers when its context is done.
	access ghapp.AppAccess
	wait   bool
}

func (f *fakeGHApps) AppAccess(ctx context.Context, app, owner string, want map[string]string) (ghapp.AppAccess, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := "access " + app + " " + owner
	for _, k := range slices.Sorted(maps.Keys(want)) {
		call += " " + k + ":" + want[k]
	}
	f.calls = append(f.calls, call)
	if f.wait {
		<-ctx.Done()
		return ghapp.AppAccess{}, ctx.Err()
	}
	return f.access, f.err
}

func (f *fakeGHApps) Installation(_ context.Context, app, owner string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "installation "+app+" "+owner)
	return 1, f.err
}

func (f *fakeGHApps) Repos(_ context.Context, app, owner string) (ghapp.RepoList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "repos "+app+" "+owner)
	return f.list, f.err
}

func (f *fakeGHApps) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type ghRoutes struct {
	*tokenRoutes
	gh *fakeGHApps
}

// newGHRoutes is the token routes with one defined App, "bot", and a fake service.
func newGHRoutes(t *testing.T) *ghRoutes {
	t.Helper()
	fx := newCredFixture(t, config.Config{GitHubApps: []config.GitHubApp{
		{Name: "bot", ClientID: "Iv1.abc", PrivateKey: config.KeyRef{Type: "file", Path: "/k.pem"}},
	}}, nil)
	a := newTokenRoutes(t)
	a.fx, a.srv.Creds, a.srv.CredAudit = fx, fx.cm, fx.rec
	gh := &fakeGHApps{list: ghapp.RepoList{Names: []string{"api", "web"}}}
	a.srv.CredGitHub = gh
	return &ghRoutes{tokenRoutes: a, gh: gh}
}

const reposPath = pathApps + "/bot/repos"

func TestAppReposListsAndAudits(t *testing.T) {
	a := newGHRoutes(t)
	code, m, raw := a.call("POST", reposPath, `{"owner":"culiops"}`)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	repos, _ := m["repos"].([]any)
	if len(repos) != 2 || repos[0] != "api" || repos[1] != "web" || m["truncated"] != false {
		t.Fatalf("body: %s", raw)
	}
	want := broker.CredEvent{Action: "github_repos_listed", Kind: credfile.KindGitHubApp, Actor: storeActor, Detail: "bot culiops"}
	if len(a.fx.rec.events) != 1 || a.fx.rec.events[0] != want {
		t.Fatalf("audit: %+v", a.fx.rec.events)
	}
	if len(a.gh.calls) != 1 || a.gh.calls[0] != "repos bot culiops" {
		t.Fatalf("calls: %v", a.gh.calls)
	}
}

func TestAppReposNoneIsEmptyListAndTruncatedPasses(t *testing.T) {
	a := newGHRoutes(t)
	a.gh.list = ghapp.RepoList{Truncated: true}
	code, _, raw := a.call("POST", reposPath, `{"owner":"culiops"}`)
	if code != 200 || !strings.Contains(raw, `"repos":[]`) || !strings.Contains(raw, `"truncated":true`) {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestAppReposNotInstalled(t *testing.T) {
	a := newGHRoutes(t)
	const link = "https://github.com/apps/culibox-bot/installations/new"
	a.gh.err = fmt.Errorf("wrapped: %w", &ghapp.NotInstalledError{Owner: "culiops", InstallURL: link})
	code, m, raw := a.call("POST", reposPath, `{"owner":"culiops"}`)
	if code != 404 || m["code"] != "not_installed" || m["install_url"] != link ||
		m["error"] != `the GitHub App "bot" is not installed on culiops` {
		t.Fatalf("%d %s", code, raw)
	}
	a.gh.err = &ghapp.NotInstalledError{Owner: "culiops", InstallURL: "javascript:x"}
	code, m, raw = a.call("POST", reposPath, `{"owner":"culiops"}`)
	if code != 404 || m["code"] != "not_installed" {
		t.Fatalf("%d %s", code, raw)
	}
	if _, has := m["install_url"]; has {
		t.Fatalf("an invalid link reached the browser: %s", raw)
	}
}

func TestAppReposRefusals(t *testing.T) {
	a := newGHRoutes(t)
	if code, _, _ := a.call("POST", pathApps+"/nope/repos", `{"owner":"culiops"}`); code != 404 {
		t.Fatalf("unknown app: %d", code)
	}
	for _, body := range []string{`{"owner":"a/b"}`, `{"owner":""}`, `{}`, `{"owner":"culiops","x":1}`} {
		if code, _, _ := a.call("POST", reposPath, body); code != 400 {
			t.Errorf("%s: %d", body, code)
		}
	}
	if a.gh.n() != 0 || len(a.fx.rec.events) != 0 {
		t.Fatalf("a refused request reached the service or the audit: %v %v", a.gh.calls, a.fx.rec.events)
	}

	a.srv.CredGitHub = nil
	if code, m, _ := a.call("POST", reposPath, `{"owner":"culiops"}`); code != 409 || m["code"] != "no_broker" {
		t.Fatalf("no broker: %d %v", code, m)
	}
	a.srv.CredGitHub = a.gh

	a.fx.rec.err = errors.New("open /home/someone/audit.db: disk full")
	code, _, raw := a.call("POST", reposPath, `{"owner":"culiops"}`)
	if code != 500 || strings.Contains(raw, "someone") || a.gh.n() != 0 {
		t.Fatalf("audit failure: %d %s calls=%d", code, raw, a.gh.n())
	}
	a.fx.rec.err = nil
}

func TestAppReposRateLimit(t *testing.T) {
	a := newGHRoutes(t)
	for i := 0; i < 10; i++ {
		if code, _, raw := a.call("POST", reposPath, `{"owner":"culiops"}`); code != 200 {
			t.Fatalf("call %d: %d %s", i+1, code, raw)
		}
	}
	code, m, _ := a.call("POST", reposPath, `{"owner":"culiops"}`)
	if code != 429 || a.srv.credLimit.n != 0 || !strings.Contains(fmt.Sprint(m["error"]), "GitHub") {
		t.Fatalf("11th: %d %v", code, m)
	}
	if a.gh.n() != 10 {
		t.Fatalf("calls %d", a.gh.n())
	}
}

func TestAppReposStoreLocked(t *testing.T) {
	a := newGHRoutes(t)
	a.gh.err = fmt.Errorf("GitHub App %q: %w", "bot", credref.ErrLocked)
	code, m, raw := a.call("POST", reposPath, `{"owner":"culiops"}`)
	if code != 423 || m["code"] != "store_locked" || m["error"] != "the credential store is locked; unlock it and try again" {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestAppReposUpstreamErrorIsGeneric(t *testing.T) {
	a := newGHRoutes(t)
	a.gh.err = &ghapp.APIError{Status: 500, Msg: "detail-xyz"}
	code, m, raw := a.call("POST", reposPath, `{"owner":"culiops"}`)
	if code != http.StatusBadGateway || strings.Contains(raw, "detail-xyz") || m["error"] != "could not list the repositories on GitHub; try again" {
		t.Fatalf("%d %s", code, raw)
	}
}

// A failure on this machine (the Keychain or the store directory) is not
// reported as GitHub's: the fixed local sentence, never the raw text.
func TestAppReposLocalFailureSaysSo(t *testing.T) {
	a := newGHRoutes(t)
	a.gh.err = fmt.Errorf("GitHub App \"bot\": %w", &secretstore.UnavailableError{Kind: secretstore.KindStoreUnreadable, Reason: "open /home/x/store: denied"})
	code, m, raw := a.call("POST", reposPath, `{"owner":"culiops"}`)
	if code != http.StatusBadGateway || strings.Contains(raw, "/home/x") || m["error"] != "could not list the repositories (the credential store could not be read); fix that and try again" {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestGHReason(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("x: %w", credref.ErrLocked), "the credential store is locked"},
		{&secretstore.UnavailableError{Kind: secretstore.KindStoreUnreadable, Reason: "/home/x"}, "the credential store could not be read"},
		{&secretstore.UnavailableError{Kind: secretstore.KindAccess}, "the Keychain could not be read"},
		{&secretstore.UnavailableError{Kind: secretstore.KindKeyLost}, "the Keychain could not be read"},
		{errors.New("boom /home/x"), "GitHub could not be reached"},
	} {
		if got := ghReason(tc.err); got != tc.want {
			t.Errorf("%v: %q", tc.err, got)
		}
	}
}

func TestAppReposPathMatching(t *testing.T) {
	for rest, want := range map[string]bool{"/bot/repos": true, "/repos": false, "/bot": false, "/bot/repos/x": false, "bot/repos": false, "//repos": false, "/a/b/repos": false} {
		if got := isAppReposPath(rest); got != want {
			t.Errorf("%q: %v", rest, got)
		}
	}
}

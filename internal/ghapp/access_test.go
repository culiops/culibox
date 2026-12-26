package ghapp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/secretstore"
)

const (
	orgApp    = `{"slug":"cb-dev","owner":{"login":"Acme","type":"Organization"},"html_url":"https://evil.example/app",`
	personApp = `{"slug":"cb-dev","owner":{"login":"acme","type":"User"},`
	asksBoth  = `"permissions":{"metadata":"read","vulnerability_alerts":"read"}}`
	asksMeta  = `"permissions":{"metadata":"read"}}`
)

// installed is the /app/installations answer with one installation, id 9.
func installed(login, typ, perms string) string {
	return `[{"id":9,"account":{"login":"` + login + `","type":"` + typ + `"},` +
		`"html_url":"https://evil.example/installation","permissions":` + perms + `}]`
}

func wantAlerts() map[string]string {
	return map[string]string{"metadata": "read", "vulnerability_alerts": "read"}
}

func accessCheck(t *testing.T, appBody, installs string) (AppAccess, error, *ghFake, *Minter) {
	t.Helper()
	f, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app":               serve(200, appBody),
		"GET /app/installations": serve(200, installs),
	})
	m := oneAppMinter(t, c)
	got, err := m.AppAccess(context.Background(), "app", "acme", wantAlerts())
	return got, err, f, m
}

func TestAppAccess(t *testing.T) {
	const (
		had    = `{"metadata":"read","vulnerability_alerts":"read"}`
		hadNot = `{"metadata":"read"}`
		alerts = "vulnerability_alerts"
	)
	cases := []struct {
		name          string
		app, installs string
		want          AppAccess
	}{
		{"all granted", orgApp + asksBoth, installed("acme", "Organization", had), AppAccess{AppAsks: true}},
		{"write satisfies read", orgApp + asksBoth,
			installed("acme", "Organization", `{"metadata":"read","vulnerability_alerts":"write"}`), AppAccess{AppAsks: true}},
		// What the owner accepted is what a token can hold, whatever the App asks now.
		{"accepted and no longer asked", orgApp + asksMeta, installed("acme", "Organization", had), AppAccess{AppAsks: true}},
		{"the App does not ask, of an organization", orgApp + asksMeta, installed("acme", "Organization", hadNot),
			AppAccess{Missing: []string{alerts}, SettingsURL: "https://github.com/organizations/Acme/settings/apps/cb-dev/permissions"}},
		{"the App does not ask, of a person", personApp + asksMeta, installed("acme", "Organization", hadNot),
			AppAccess{Missing: []string{alerts}, SettingsURL: "https://github.com/settings/apps/cb-dev/permissions"}},
		{"not accepted by an organization", personApp + asksBoth, installed("Acme", "Organization", hadNot),
			AppAccess{Missing: []string{alerts}, AppAsks: true, AcceptURL: "https://github.com/organizations/Acme/settings/installations/9"}},
		{"not accepted by a person", orgApp + asksBoth, installed("acme", "User", hadNot),
			AppAccess{Missing: []string{alerts}, AppAsks: true, AcceptURL: "https://github.com/settings/installations/9"}},
		{"one asked and one not", orgApp + asksMeta, installed("acme", "Organization", `{}`),
			AppAccess{Missing: []string{"metadata", alerts}, SettingsURL: "https://github.com/organizations/Acme/settings/apps/cb-dev/permissions"}},
		{"a level nobody knows", orgApp + asksBoth, installed("acme", "User", `{"metadata":"read","vulnerability_alerts":"none"}`),
			AppAccess{Missing: []string{alerts}, AppAsks: true, AcceptURL: "https://github.com/settings/installations/9"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err, f, m := accessCheck(t, tc.app, tc.installs)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("AppAccess = %+v, want %+v", got, tc.want)
			}
			want := []string{"GET /app", "GET /app/installations"}
			if reqs := f.requests(); !reflect.DeepEqual(reqs, want) {
				t.Errorf("requests = %v, want %v", reqs, want)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			if len(m.insts) != 0 || len(m.slugs) != 0 {
				t.Errorf("the check filled a cache: insts=%v slugs=%v", m.insts, m.slugs)
			}
		})
	}
}

// A part that does not pass the checks gives no link; what is missing is still told.
func TestAppAccessBuildsNoLinkFromABadPart(t *testing.T) {
	const hadNot = `{"metadata":"read"}`
	app := func(slug, login, typ, perms string) string {
		return `{"slug":"` + slug + `","owner":{"login":"` + login + `","type":"` + typ + `"},` + perms
	}
	ok := installed("acme", "Organization", hadNot)
	cases := []struct{ name, app, installs string }{
		{"slug with a slash", app("a/b", "acme", "Organization", asksMeta), ok},
		{"slug in capitals", app("CB", "acme", "User", asksMeta), ok},
		{"no slug", app("", "acme", "Organization", asksMeta), ok},
		{"owner login with a slash", app("cb-dev", "acme/x", "Organization", asksMeta), ok},
		{"owner login with a query", app("cb-dev", "acme?x=1", "User", asksMeta), ok},
		{"owner of another type", app("cb-dev", "acme", "Enterprise", asksMeta), ok},
		{"account of another type", orgApp + asksBoth, installed("acme", "Enterprise", hadNot)},
		{"account with no type", orgApp + asksBoth, installed("acme", "", hadNot)},
		{"account type that is no string", orgApp + asksBoth, strings.Replace(ok, `"type":"Organization"`, `"type":7`, 1)},
		{"negative id", orgApp + asksBoth, strings.Replace(ok, `"id":9`, `"id":-9`, 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err, _, _ := accessCheck(t, tc.app, tc.installs)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Missing) != 1 || got.SettingsURL != "" || got.AcceptURL != "" {
				t.Errorf("AppAccess = %+v, want one missing and no link", got)
			}
		})
	}
}

// Case folding takes a long s for an s: the login that is matched is not the one
// that was asked for, and must still pass the check before it is in an address.
func TestAppAccessChecksTheAccountLogin(t *testing.T) {
	_, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app":               serve(200, orgApp+asksBoth),
		"GET /app/installations": serve(200, installed("\u017fhop", "Organization", `{}`)),
	})
	got, err := oneAppMinter(t, c).AppAccess(context.Background(), "app", "shop", wantAlerts())
	if err != nil {
		t.Fatal(err)
	}
	if !got.AppAsks || got.AcceptURL != "" {
		t.Fatalf("AppAccess = %+v, want no link", got)
	}
}

func TestAppAccessNotInstalled(t *testing.T) {
	for slug, link := range map[string]string{"cb-dev": "https://github.com/apps/cb-dev/installations/new", "Bad/Slug": ""} {
		got, err, f, _ := accessCheck(t, `{"slug":"`+slug+`",`+asksBoth, `[]`)
		var ni *NotInstalledError
		if !errors.As(err, &ni) || !errors.Is(err, ErrNotInstalled) || ni.Owner != "acme" || ni.InstallURL != link {
			t.Fatalf("slug %q: err = %v (%+v)", slug, err, ni)
		}
		if !reflect.DeepEqual(got, AppAccess{}) || f.total() != 2 {
			t.Fatalf("slug %q: got %+v, requests %v", slug, got, f.requests())
		}
	}
}

// What could not be read is an error, never "all missing" and never "not
// installed", and the error holds no JWT.
func TestAppAccessThatCannotCheckIsAnError(t *testing.T) {
	ok := serve(200, installed("acme", "Organization", `{}`))
	app := serve(200, orgApp+asksBoth)
	cases := []struct {
		name          string
		app, installs http.HandlerFunc
	}{
		{"app refused", serve(401, `{"message":"Bad credentials"}`), ok},
		{"app redirect", serve(301, `{"message":"Moved"}`), ok},
		{"app not JSON", serve(200, `<html>`), ok},
		{"app without permissions", serve(200, `{"slug":"cb-dev"}`), ok},
		{"rate limit", app, serve(403, `{"message":"API rate limit exceeded"}`)},
		{"installations null", app, serve(200, `null`)},
		{"installation without permissions", app, serve(200, `[{"id":9,"account":{"login":"acme"}}]`)},
		{"installation with null permissions", app, serve(200, installed("acme", "User", `null`))},
		{"permissions of another shape", app, serve(200, installed("acme", "User", `["metadata"]`))},
		{"connection cut", app, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newGHFake(t, map[string]http.HandlerFunc{"GET /app": tc.app, "GET /app/installations": tc.installs})
			got, err := oneAppMinter(t, c).AppAccess(context.Background(), "app", "acme", wantAlerts())
			var ae *APIError
			if !errors.As(err, &ae) || errors.Is(err, ErrNotInstalled) || !reflect.DeepEqual(got, AppAccess{}) {
				t.Fatalf("got %+v, err = %v", got, err)
			}
			jwt := strings.TrimPrefix(f.bearer("GET /app"), "Bearer ")
			if jwt == "" || strings.Contains(err.Error(), jwt) {
				t.Fatalf("the error holds the JWT, or none was sent: %v", err)
			}
		})
	}
}

// Another owner's installation must not fail the search, whatever it holds.
func TestAppAccessSkipsOtherInstallations(t *testing.T) {
	got, err, _, _ := accessCheck(t, orgApp+asksBoth,
		`[{"id":1,"account":{"login":"other"},"permissions":["odd"]},`+
			strings.TrimPrefix(installed("acme", "User", `{"metadata":"read","vulnerability_alerts":"read"}`), "["))
	if err != nil || len(got.Missing) != 0 {
		t.Fatalf("got %+v, err = %v", got, err)
	}
}

func TestAppAccessNoAppAndLockedStore(t *testing.T) {
	f, c := newGHFake(t, nil)
	m := NewMinter([]config.GitHubApp{{Name: "app", ClientID: "cid", PrivateKey: config.KeyRef{Type: "store", ID: "gh-key"}}}, c)
	m.SetStore(&fakeKeyStore{err: secretstore.ErrLocked})
	if _, err := m.AppAccess(context.Background(), "app", "acme", wantAlerts()); !errors.Is(err, credref.ErrLocked) {
		t.Errorf("locked store: %v", err)
	}
	got, err := m.AppAccess(context.Background(), "nope", "acme", wantAlerts())
	if err == nil || errors.Is(err, ErrNotInstalled) || !reflect.DeepEqual(got, AppAccess{}) {
		t.Errorf("unknown App: got %+v, err = %v", got, err)
	}
	if n := f.total(); n != 0 {
		t.Fatalf("requests = %d, want 0", n)
	}
}

func TestAppAccessRefusesTheCallersMistake(t *testing.T) {
	f, c := newGHFake(t, nil)
	// The key file is missing: the refusal comes before the key is read.
	missing := filepath.Join(t.TempDir(), "missing.pem")
	m := NewMinter([]config.GitHubApp{{Name: "app", ClientID: "cid", PrivateKey: config.KeyRef{Type: "file", Path: missing}}}, c)
	for _, want := range []map[string]string{
		nil,
		{},
		{"vulnerability_alerts": "write"},
		{"contents": "write"},
		{"metadata": "read", "administration": "read"},
	} {
		_, err := m.AppAccess(context.Background(), "app", "acme", want)
		if err == nil || !strings.Contains(err.Error(), "permission") || strings.Contains(err.Error(), "missing.pem") {
			t.Errorf("want %v: err = %v", want, err)
		}
	}
	if _, err := m.AppAccess(context.Background(), "app", "a/b", wantAlerts()); err == nil || !strings.Contains(err.Error(), "not a valid GitHub owner name") {
		t.Errorf("bad owner: %v", err)
	}
	if n := f.total(); n != 0 {
		t.Fatalf("requests = %d, want 0", n)
	}
}

func TestAppAccessStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app": func(w http.ResponseWriter, r *http.Request) {
			cancel()
			<-r.Context().Done()
			io.WriteString(w, `{}`)
		},
	})
	if _, err := oneAppMinter(t, c).AppAccess(ctx, "app", "acme", wantAlerts()); err == nil {
		t.Fatal("a cancelled check must be an error")
	}
	if n := f.total(); n != 1 {
		t.Fatalf("requests = %v", f.requests())
	}
}

// Another owner's entry, however strange, fails neither a mint nor a check: only
// the entry that is wanted is read past its login.
func TestAStrangeEntryOfAnotherOwnerFailsNothing(t *testing.T) {
	const held = `{"metadata":"read","vulnerability_alerts":"read"}`
	installs := `[{"id":1,"account":{"login":"other","type":7},"suspended_at":"2026-12-01T00:00:00Z","permissions":7},` +
		strings.TrimPrefix(installed("acme", "User", held), "[")
	_, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app":               serve(200, orgApp+asksBoth),
		"GET /app/installations": serve(200, installs),
		"POST /app/installations/9/access_tokens": serve(201, `{"token":"ghs_test","expires_at":"2026-10-19T12:00:00Z"}`),
	})
	m := oneAppMinter(t, c)
	if _, err := m.Mint(context.Background(), MintInput{App: "app", Owner: "acme", Repos: []string{"shop-web"},
		AppStep: true, ClientID: "cid", Permissions: map[string]string{"vulnerability_alerts": "read"}}); err != nil {
		t.Fatalf("mint: %v", err)
	}
	got, err := m.AppAccess(context.Background(), "app", "acme", wantAlerts())
	if err != nil || len(got.Missing) != 0 {
		t.Fatalf("check: got %+v, err = %v", got, err)
	}
}

func TestAppAccessSuspendedInstallation(t *testing.T) {
	const held = `{"metadata":"read","vulnerability_alerts":"read"}`
	with := func(field string) string {
		return strings.Replace(installed("acme", "User", held), `"id":9,`, `"id":9,`+field, 1)
	}
	for name, installs := range map[string]string{"absent": with(""), "null": with(`"suspended_at":null,`)} {
		got, err, _, _ := accessCheck(t, orgApp+asksBoth, installs)
		if err != nil || !reflect.DeepEqual(got, AppAccess{AppAsks: true}) {
			t.Errorf("%s: got %+v, err = %v", name, got, err)
		}
	}
	suspended := with(`"suspended_at":"2026-12-01T00:00:00Z",`)
	// Suspended comes before what is held or missing.
	for name, installs := range map[string]string{
		"all held":       suspended,
		"some missing":   strings.Replace(suspended, held, `{}`, 1),
		"no permissions": strings.Replace(suspended, held, `null`, 1),
	} {
		got, err, _, _ := accessCheck(t, orgApp+asksBoth, installs)
		if !errors.Is(err, ErrSuspended) || errors.Is(err, ErrNotInstalled) || !reflect.DeepEqual(got, AppAccess{}) {
			t.Errorf("%s: got %+v, err = %v", name, got, err)
		}
	}
}

// A mint is not changed by it: GitHub refuses the token itself.
func TestMintOnASuspendedInstallationStillAsksForTheToken(t *testing.T) {
	f, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app/installations":                  serve(200, `[{"id":9,"account":{"login":"acme"},"suspended_at":"2026-12-01T00:00:00Z"}]`),
		"POST /app/installations/9/access_tokens": serve(403, `{"message":"This installation has been suspended"}`),
	})
	_, err := oneAppMinter(t, c).Mint(context.Background(), MintInput{App: "app", Owner: "acme", Repos: []string{"shop-web"},
		AppStep: true, ClientID: "cid", Permissions: map[string]string{"vulnerability_alerts": "read"}})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 403 || f.count("POST /app/installations/9/access_tokens") != 1 {
		t.Fatalf("err = %v, requests = %v", err, f.requests())
	}
}

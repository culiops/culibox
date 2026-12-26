package ghapp

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/secretstore"
)

func TestMinterCachesInstallationID(t *testing.T) {
	dir := t.TempDir()
	p := writeKey(t, dir, "k.pem", 0o600, false, genKey(t))
	var instCalls, tokCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/installation") && r.Method == "GET":
			instCalls.Add(1)
			if r.URL.Path != "/repos/Acme/a/installation" && r.URL.Path != "/repos/acme/a/installation" {
				t.Errorf("path = %s", r.URL.Path)
			}
			io.WriteString(w, `{"id":9}`)
		case r.URL.Path == "/app/installations/9/access_tokens":
			tokCalls.Add(1)
			w.WriteHeader(201)
			io.WriteString(w, `{"token":"ghs_1","expires_at":"2026-10-19T12:00:00Z"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	m := NewMinter([]config.GitHubApp{{Name: "app", ClientID: "cid", PrivateKey: config.KeyRef{Type: "file", Path: p}}}, Client{BaseURL: srv.URL})
	if err := m.Check("app"); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"Acme", "acme"} {
		got, err := m.Mint(context.Background(), MintInput{App: "app", Owner: owner, Repos: []string{"a", "b"}, Permissions: map[string]string{"contents": "read"}})
		if err != nil {
			t.Fatal(err)
		}
		if got.Value != "ghs_1" || got.InstallationID != 9 {
			t.Fatalf("minted = %+v", got)
		}
	}
	if instCalls.Load() != 1 || tokCalls.Load() != 2 {
		t.Fatalf("installation calls=%d token calls=%d", instCalls.Load(), tokCalls.Load())
	}
}

func TestMinterUnknownApp(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer srv.Close()
	m := NewMinter(nil, Client{BaseURL: srv.URL})
	if err := m.Check("nope"); err == nil {
		t.Fatal("Check: want error")
	}
	if _, err := m.Mint(context.Background(), MintInput{App: "nope", Owner: "o", Repos: []string{"r"}}); err == nil {
		t.Fatal("Mint: want error")
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("unexpected http calls: %d", n)
	}
}

func TestMinterRefusesEmptyOrIllegalPermissions(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer srv.Close()
	p := writeKey(t, t.TempDir(), "k.pem", 0o600, false, genKey(t))
	m := NewMinter([]config.GitHubApp{{Name: "app", ClientID: "cid", PrivateKey: config.KeyRef{Type: "file", Path: p}}}, Client{BaseURL: srv.URL})
	cases := []struct {
		name  string
		perms map[string]string
		want  string
	}{
		{"nil", nil, ""},
		{"empty", map[string]string{}, ""},
		{"metadata write", map[string]string{"metadata": "write"}, "metadata"},
		{"mixed", map[string]string{"metadata": "read", "issues": "admin"}, "issues"},
	}
	for _, tc := range cases {
		_, err := m.Mint(context.Background(), MintInput{App: "app", Owner: "o", Repos: []string{"r"}, Permissions: tc.perms})
		if err == nil {
			t.Fatalf("%s: want error", tc.name)
		}
		if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error %q does not name %q", tc.name, err, tc.want)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("http calls = %d, want 0", n)
	}
}

func TestMinterPassesWritePermissions(t *testing.T) {
	p := writeKey(t, t.TempDir(), "k.pem", 0o600, false, genKey(t))
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/installation"):
			io.WriteString(w, `{"id":9}`)
		case r.URL.Path == "/app/installations/9/access_tokens":
			b, _ := io.ReadAll(r.Body)
			body.Store(strings.TrimSpace(string(b)))
			w.WriteHeader(201)
			io.WriteString(w, `{"token":"ghs_w","expires_at":"2026-10-19T12:00:00Z"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	m := NewMinter([]config.GitHubApp{{Name: "app", ClientID: "cid", PrivateKey: config.KeyRef{Type: "file", Path: p}}}, Client{BaseURL: srv.URL})
	_, err := m.Mint(context.Background(), MintInput{App: "app", Owner: "o", Repos: []string{"r"}, Permissions: map[string]string{"contents": "write", "metadata": "read"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"repositories":["r"],"permissions":{"contents":"write","metadata":"read"}}`
	if got, _ := body.Load().(string); got != want {
		t.Fatalf("CreateToken body = %s, want %s", got, want)
	}
}

func TestMinterMintNeedsRepos(t *testing.T) {
	m := NewMinter([]config.GitHubApp{{Name: "app"}}, Client{})
	if _, err := m.Mint(context.Background(), MintInput{App: "app", Owner: "o"}); err == nil {
		t.Fatal("want error for no repos")
	}
}

type fakeKeyStore struct {
	raw   []byte
	err   error
	calls int
}

func (f *fakeKeyStore) Get(id string) ([]byte, error) { f.calls++; return f.raw, f.err }

func pemOf(k *rsa.PrivateKey) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
}

func storeMinter(fs *fakeKeyStore) *Minter {
	m := NewMinter([]config.GitHubApp{{Name: "app", ClientID: "cid", PrivateKey: config.KeyRef{Type: "store", ID: "gh-key"}}}, Client{})
	m.SetStore(fs)
	return m
}

// A PEM key has newlines; credref.Value would refuse it. The store path must
// hand the raw bytes to the PEM parser.
func TestMinterStoreKeyPEMNotValueFiltered(t *testing.T) {
	fs := &fakeKeyStore{raw: pemOf(genKey(t))}
	if err := storeMinter(fs).Check("app"); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestMinterStoreKeyNotCached(t *testing.T) {
	fs := &fakeKeyStore{raw: pemOf(genKey(t))}
	m := storeMinter(fs)
	for i := 0; i < 2; i++ {
		if err := m.Check("app"); err != nil {
			t.Fatal(err)
		}
	}
	if fs.calls != 2 {
		t.Fatalf("getter calls = %d, want 2", fs.calls)
	}
	fs.err = secretstore.ErrLocked
	err := m.Check("app")
	if !errors.Is(err, credref.ErrLocked) {
		t.Fatalf("after lock: %v", err)
	}
}

func TestMinterStoreKeyNoStore(t *testing.T) {
	m := NewMinter([]config.GitHubApp{{Name: "app", ClientID: "cid", PrivateKey: config.KeyRef{Type: "store", ID: "gh-key"}}}, Client{})
	err := m.Check("app")
	if err == nil || !strings.Contains(err.Error(), "store references need the CuliBox store (not configured)") {
		t.Fatalf("no store: %v", err)
	}
}

func TestMinterStoreKeyBadPEMNamesNoBytes(t *testing.T) {
	fs := &fakeKeyStore{raw: []byte("SECRET-NOT-PEM")}
	err := storeMinter(fs).Check("app")
	if err == nil || strings.Contains(err.Error(), "SECRET-NOT-PEM") || !strings.Contains(err.Error(), "store gh-key") {
		t.Fatalf("bad pem: %v", err)
	}
}

func TestLoadKeyStillFileOnly(t *testing.T) {
	if _, err := LoadKey(config.KeyRef{Type: "store", ID: "x"}); err == nil {
		t.Fatal("LoadKey must refuse store refs")
	}
}

func TestSetAppsLive(t *testing.T) {
	dir := t.TempDir()
	p := writeKey(t, dir, "k.pem", 0o600, false, genKey(t))
	m := NewMinter(nil, Client{})
	if m.Configured() {
		t.Fatal("no App defined: not configured")
	}
	if err := m.Check("x"); err == nil {
		t.Fatal("Check(x) must fail before the App exists")
	}
	m.SetApps([]config.GitHubApp{{Name: "x", ClientID: "Iv1.x", PrivateKey: config.KeyRef{Type: "file", Path: p}}})
	if err := m.Check("x"); err != nil {
		t.Fatalf("after SetApps the App must pass Check: %v", err)
	}
	if !m.Configured() {
		t.Fatal("an App is defined: configured")
	}
	m.SetApps(nil)
	if err := m.Check("x"); err == nil {
		t.Fatal("a removed App must be unknown again")
	}
}

// A key cached for an App must not outlive a redefinition of that App.
func TestSetAppsDropsCachedKeyOfChangedApp(t *testing.T) {
	dir := t.TempDir()
	p1 := writeKey(t, dir, "k1.pem", 0o600, false, genKey(t))
	p2 := filepath.Join(dir, "missing.pem")
	m := NewMinter([]config.GitHubApp{{Name: "x", ClientID: "Iv1.x", PrivateKey: config.KeyRef{Type: "file", Path: p1}}}, Client{})
	if err := m.Check("x"); err != nil {
		t.Fatal(err)
	}
	m.SetApps([]config.GitHubApp{{Name: "x", ClientID: "Iv1.x", PrivateKey: config.KeyRef{Type: "file", Path: p2}}})
	if err := m.Check("x"); err == nil {
		t.Fatal("the old cached key was served for the redefined App")
	}
}

// ghFake serves the GitHub paths the minter's installation and repository
// list use and records every request as "METHOD path" plus the bearer token.
type ghFake struct {
	mu       sync.Mutex
	reqs     []string
	bearers  map[string]string // "METHOD path" -> Authorization header value
	bodies   map[string]string
	handlers map[string]http.HandlerFunc // "METHOD path" -> handler
}

func newGHFake(t *testing.T, handlers map[string]http.HandlerFunc) (*ghFake, Client) {
	t.Helper()
	f := &ghFake{bearers: map[string]string{}, bodies: map[string]string{}, handlers: handlers}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, key)
		f.bearers[key] = r.Header.Get("Authorization")
		f.bodies[key] = strings.TrimSpace(string(b))
		h := f.handlers[key]
		f.mu.Unlock()
		if h == nil {
			t.Errorf("unexpected %s", key)
			w.WriteHeader(500)
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, Client{BaseURL: srv.URL}
}

func (f *ghFake) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.reqs {
		if r == key {
			n++
		}
	}
	return n
}

func (f *ghFake) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

// The fake's server goroutines write its maps: a test reads and changes them
// through these, under the lock. A request whose connection was cut can still be
// writing when the client returns.
func (f *ghFake) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

func (f *ghFake) bearer(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bearers[key]
}

func (f *ghFake) body(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[key]
}

func (f *ghFake) handle(key string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[key] = h
}

func serve(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func oneAppMinter(t *testing.T, c Client) *Minter {
	t.Helper()
	p := writeKey(t, t.TempDir(), "k.pem", 0o600, false, genKey(t))
	return NewMinter([]config.GitHubApp{{Name: "app", ClientID: "cid", PrivateKey: config.KeyRef{Type: "file", Path: p}}}, c)
}

func TestMinterInstallationReadsButNeverFillsMintCache(t *testing.T) {
	f, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app/installations":                  serve(200, `[{"id":9,"account":{"login":"acme"}}]`),
		"GET /repos/acme/a/installation":          serve(200, `{"id":9}`),
		"POST /app/installations/9/access_tokens": serve(201, `{"token":"ghs_1","expires_at":"2026-10-19T12:00:00Z"}`),
	})
	m := oneAppMinter(t, c)
	id, err := m.Installation(context.Background(), "app", "Acme")
	if err != nil || id != 9 {
		t.Fatalf("Installation = %d, %v", id, err)
	}
	if _, err := m.Mint(context.Background(), MintInput{App: "app", Owner: "acme", Repos: []string{"a"}, Permissions: map[string]string{"contents": "read"}}); err != nil {
		t.Fatal(err)
	}
	if n := f.count("GET /app/installations"); n != 1 {
		t.Fatalf("/app/installations calls = %d, want 1", n)
	}
	if n := f.count("GET /repos/acme/a/installation"); n != 1 {
		t.Fatalf("Mint's own lookup calls = %d, want 1 (Installation must not fill the cache)", n)
	}
}

func TestMinterInstallationReadsMintCache(t *testing.T) {
	f, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /repos/acme/a/installation":          serve(200, `{"id":9}`),
		"POST /app/installations/9/access_tokens": serve(201, `{"token":"ghs_1","expires_at":"2026-10-19T12:00:00Z"}`),
	})
	m := oneAppMinter(t, c)
	if _, err := m.Mint(context.Background(), MintInput{App: "app", Owner: "acme", Repos: []string{"a"}, Permissions: map[string]string{"contents": "read"}}); err != nil {
		t.Fatal(err)
	}
	id, err := m.Installation(context.Background(), "app", "ACME")
	if err != nil || id != 9 {
		t.Fatalf("Installation = %d, %v", id, err)
	}
	if n := f.count("GET /app/installations"); n != 0 {
		t.Fatalf("a cached id must not search installations, calls = %d", n)
	}
}

func TestMinterInstallationNotInstalledCarriesInstallURL(t *testing.T) {
	f, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app/installations": serve(200, `[]`),
		"GET /app":               serve(200, `{"slug":"cb-dev"}`),
	})
	m := oneAppMinter(t, c)
	for i := 0; i < 2; i++ {
		_, err := m.Installation(context.Background(), "app", "acme")
		var ni *NotInstalledError
		if !errors.As(err, &ni) {
			t.Fatalf("err = %v, want *NotInstalledError", err)
		}
		if ni.Owner != "acme" || ni.InstallURL != "https://github.com/apps/cb-dev/installations/new" {
			t.Fatalf("NotInstalledError = %+v", ni)
		}
		if !errors.Is(err, ErrNotInstalled) {
			t.Fatal("must unwrap to ErrNotInstalled")
		}
		if err.Error() != "the GitHub App is not installed on acme" {
			t.Fatalf("Error() = %q", err.Error())
		}
	}
	if n := f.count("GET /app"); n != 1 {
		t.Fatalf("/app calls = %d, want 1 (slug cached)", n)
	}
}

func TestMinterInstallURLEmptyWhenAppLookupFails(t *testing.T) {
	_, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app/installations": serve(200, `[]`),
		"GET /app":               serve(500, `{"message":"boom"}`),
	})
	m := oneAppMinter(t, c)
	_, err := m.Installation(context.Background(), "app", "acme")
	var ni *NotInstalledError
	if !errors.As(err, &ni) || ni.InstallURL != "" || !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("err = %v (%+v), want NotInstalledError with an empty InstallURL", err, ni)
	}
}

func TestMinterMintNotInstalledCarriesInstallURL(t *testing.T) {
	_, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /repos/acme/a/installation": serve(404, `{"message":"Not Found"}`),
		"GET /app":                       serve(200, `{"slug":"cb-dev"}`),
	})
	m := oneAppMinter(t, c)
	_, err := m.Mint(context.Background(), MintInput{App: "app", Owner: "acme", Repos: []string{"a"}, Permissions: map[string]string{"contents": "read"}})
	var ni *NotInstalledError
	if !errors.As(err, &ni) || ni.Owner != "acme" || ni.InstallURL != "https://github.com/apps/cb-dev/installations/new" {
		t.Fatalf("err = %v (%+v)", err, ni)
	}
	if !errors.Is(err, ErrNotInstalled) {
		t.Fatal("must unwrap to ErrNotInstalled")
	}
}

func reposHandlers(list http.HandlerFunc) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET /app/installations":                  serve(200, `[{"id":9,"account":{"login":"acme"}}]`),
		"POST /app/installations/9/access_tokens": serve(201, `{"token":"ghs_list","expires_at":"2026-10-19T12:00:00Z"}`),
		"GET /installation/repositories":          list,
		"DELETE /installation/token":              serve(204, ``),
	}
}

func TestMinterReposMintsMetadataTokenAndRevokes(t *testing.T) {
	f, c := newGHFake(t, reposHandlers(serve(200, `{"repositories":[{"name":"b"},{"name":"A"}]}`)))
	m := oneAppMinter(t, c)
	got, err := m.Repos(context.Background(), "app", "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Names) != 2 || got.Names[0] != "A" || got.Names[1] != "b" || got.Truncated {
		t.Fatalf("RepoList = %+v", got)
	}
	want := []string{"GET /app/installations", "POST /app/installations/9/access_tokens", "GET /installation/repositories", "DELETE /installation/token"}
	if reqs := f.requests(); strings.Join(reqs, "|") != strings.Join(want, "|") {
		t.Fatalf("requests = %v, want %v", reqs, want)
	}
	if b := f.body("POST /app/installations/9/access_tokens"); b != `{"permissions":{"metadata":"read"}}` {
		t.Fatalf("token body = %s", b)
	}
	if h := f.bearer("GET /installation/repositories"); h != "Bearer ghs_list" {
		t.Fatalf("list auth = %q", h)
	}
	if h := f.bearer("DELETE /installation/token"); h != "Bearer ghs_list" {
		t.Fatalf("revoke auth = %q", h)
	}
}

func TestMinterReposRevokesOnListFailure(t *testing.T) {
	f, c := newGHFake(t, reposHandlers(serve(500, `{"message":"boom"}`)))
	m := oneAppMinter(t, c)
	if _, err := m.Repos(context.Background(), "app", "acme"); err == nil {
		t.Fatal("a failed listing must be an error")
	}
	if n := f.count("DELETE /installation/token"); n != 1 {
		t.Fatalf("revokes = %d, want 1", n)
	}
}

func TestMinterReposRevokesAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f, c := newGHFake(t, reposHandlers(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		time.Sleep(50 * time.Millisecond)
		io.WriteString(w, `{"repositories":[{"name":"a"}]}`)
	}))
	m := oneAppMinter(t, c)
	if _, err := m.Repos(ctx, "app", "acme"); err == nil {
		t.Fatal("a cancelled listing must be an error")
	}
	if n := f.count("DELETE /installation/token"); n != 1 {
		t.Fatalf("revokes = %d, want 1 even after cancel", n)
	}
}

func TestMinterReposDropsStaleCachedInstallation(t *testing.T) {
	h := map[string]http.HandlerFunc{
		"GET /repos/acme/a/installation":          serve(200, `{"id":9}`),
		"POST /app/installations/9/access_tokens": serve(201, `{"token":"ghs_1","expires_at":"2026-10-19T12:00:00Z"}`),
	}
	f, c := newGHFake(t, h)
	m := oneAppMinter(t, c)
	if _, err := m.Mint(context.Background(), MintInput{App: "app", Owner: "acme", Repos: []string{"a"}, Permissions: map[string]string{"contents": "read"}}); err != nil {
		t.Fatal(err)
	}
	f.handle("POST /app/installations/9/access_tokens", serve(404, `{"message":"Not Found"}`))
	if _, err := m.Repos(context.Background(), "app", "acme"); err == nil {
		t.Fatal("want an error")
	}
	m.mu.Lock()
	n := len(m.insts)
	m.mu.Unlock()
	if n != 0 {
		t.Fatalf("stale cached installation kept (%d entries)", n)
	}
	if f.count("DELETE /installation/token") != 0 {
		t.Fatal("no token was minted, nothing to revoke")
	}
}

func TestMinterInstallationRefusesBadOwner(t *testing.T) {
	f, c := newGHFake(t, map[string]http.HandlerFunc{})
	m := oneAppMinter(t, c)
	for _, o := range []string{"a/b", "", "-x", "a b"} {
		if _, err := m.Installation(context.Background(), "app", o); err == nil {
			t.Fatalf("owner %q must be refused", o)
		}
		if _, err := m.Repos(context.Background(), "app", o); err == nil {
			t.Fatalf("Repos owner %q must be refused", o)
		}
	}
	if n := f.total(); n != 0 {
		t.Fatalf("requests = %d, want 0", n)
	}
}

// The owner check runs before the key is loaded: an App whose key file is
// missing, and an unknown App, both answer with the owner refusal.
func TestMinterInstallationChecksOwnerBeforeKey(t *testing.T) {
	_, c := newGHFake(t, map[string]http.HandlerFunc{})
	missing := filepath.Join(t.TempDir(), "missing.pem")
	m := NewMinter([]config.GitHubApp{{Name: "app", ClientID: "cid", PrivateKey: config.KeyRef{Type: "file", Path: missing}}}, c)
	for _, app := range []string{"app", "nope"} {
		_, err := m.Installation(context.Background(), app, "a/b")
		if err == nil || !strings.Contains(err.Error(), "not a valid GitHub owner name") {
			t.Fatalf("Installation(%q, a/b) err = %v, want the owner refusal", app, err)
		}
		_, err = m.Repos(context.Background(), app, "a/b")
		if err == nil || !strings.Contains(err.Error(), "not a valid GitHub owner name") {
			t.Fatalf("Repos(%q, a/b) err = %v, want the owner refusal", app, err)
		}
	}
}

func TestSetAppsDropsCachedSlug(t *testing.T) {
	f, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app/installations": serve(200, `[]`),
		"GET /app":               serve(200, `{"slug":"cb-dev"}`),
	})
	p := writeKey(t, t.TempDir(), "k.pem", 0o600, false, genKey(t))
	app := func(cid string) []config.GitHubApp {
		return []config.GitHubApp{{Name: "app", ClientID: cid, PrivateKey: config.KeyRef{Type: "file", Path: p}}}
	}
	m := NewMinter(app("cid"), c)
	m.Installation(context.Background(), "app", "acme")
	m.SetApps(app("cid"))
	m.Installation(context.Background(), "app", "acme")
	if n := f.count("GET /app"); n != 1 {
		t.Fatalf("an unchanged App keeps its slug, /app calls = %d", n)
	}
	m.SetApps(app("cid2"))
	m.Installation(context.Background(), "app", "acme")
	if n := f.count("GET /app"); n != 2 {
		t.Fatalf("a redefined App must drop its slug, /app calls = %d, want 2", n)
	}
}

// A SetApps that redefines the App while its slug is being read must not leave
// the old App's slug cached for the new App.
func TestInstallURLDoesNotCacheSlugOfRedefinedApp(t *testing.T) {
	var m *Minter
	p := writeKey(t, t.TempDir(), "k.pem", 0o600, false, genKey(t))
	app := func(cid string) []config.GitHubApp {
		return []config.GitHubApp{{Name: "app", ClientID: cid, PrivateKey: config.KeyRef{Type: "file", Path: p}}}
	}
	slug := "old-app"
	f, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app/installations": serve(200, `[]`),
	})
	f.handle("GET /app", func(w http.ResponseWriter, r *http.Request) {
		m.SetApps(app("cid2")) // redefined while this lookup is in flight
		io.WriteString(w, `{"slug":"`+slug+`"}`)
	})
	m = NewMinter(app("cid"), c)
	_, err := m.Installation(context.Background(), "app", "acme")
	var ni *NotInstalledError
	if !errors.As(err, &ni) {
		t.Fatalf("err = %v", err)
	}
	m.mu.Lock()
	_, cached := m.slugs["app"]
	m.mu.Unlock()
	if cached {
		t.Fatal("the old App's slug was cached for the redefined App")
	}
	// The new App's own answer carries its own link.
	slug = "new-app"
	f.handle("GET /app", serve(200, `{"slug":"new-app"}`))
	_, err = m.Installation(context.Background(), "app", "acme")
	if !errors.As(err, &ni) || ni.InstallURL != "https://github.com/apps/new-app/installations/new" {
		t.Fatalf("err = %v (%+v)", err, ni)
	}
}

func TestMintForASessionRefusesAnAppPermission(t *testing.T) {
	f, c := newGHFake(t, map[string]http.HandlerFunc{
		"GET /app/installations":                  serve(200, `[{"id":9,"account":{"login":"acme"}}]`),
		"POST /app/installations/9/access_tokens": serve(201, `{"token":"ghs_test","expires_at":"2026-10-19T12:00:00Z"}`),
	})
	m := oneAppMinter(t, c)
	in := MintInput{App: "app", Owner: "acme", Repos: []string{"shop-web"}, ClientID: "cid",
		Permissions: map[string]string{"vulnerability_alerts": "read", "metadata": "read"}}
	if _, err := m.Mint(context.Background(), in); err == nil || !strings.Contains(err.Error(), "vulnerability_alerts") {
		t.Fatalf("a session mint: %v, want a refusal", err)
	}
	if n := f.total(); n != 0 {
		t.Fatalf("http calls = %d, want 0", n)
	}

	in.AppStep = true
	if _, err := m.Mint(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	want := `{"repositories":["shop-web"],"permissions":{"metadata":"read","vulnerability_alerts":"read"}}`
	if got := f.body("POST /app/installations/9/access_tokens"); got != want {
		t.Fatalf("CreateToken body = %s, want %s", got, want)
	}

	calls := f.total()
	for _, perms := range []map[string]string{{"contents": "write"}, {"vulnerability_alerts": "write"}, {"administration": "read"}, nil} {
		in.Permissions = perms
		if _, err := m.Mint(context.Background(), in); err == nil {
			t.Errorf("an app step minted %v", perms)
		}
	}
	if n := f.total(); n != calls {
		t.Fatalf("a refused app step made %d http calls", n-calls)
	}
}

func TestMintForAStepChecksTheApp(t *testing.T) {
	f, c := newGHFake(t, nil)
	p := writeKey(t, t.TempDir(), "k.pem", 0o600, false, genKey(t))
	app := config.GitHubApp{Name: "app", ClientID: "cid", PrivateKey: config.KeyRef{Type: "file", Path: p}}
	m := NewMinter([]config.GitHubApp{app}, c)
	in := MintInput{App: "app", Owner: "acme", Repos: []string{"shop-web"}, AppStep: true,
		Permissions: map[string]string{"vulnerability_alerts": "read"}}
	if _, err := m.Mint(context.Background(), in); err == nil {
		t.Error("minted with no client id")
	}
	app.ClientID = "other"
	m.SetApps([]config.GitHubApp{app})
	in.ClientID = "cid"
	if _, err := m.Mint(context.Background(), in); err == nil {
		t.Error("minted for an App that was defined again with another client id")
	}
	if n := f.total(); n != 0 {
		t.Fatalf("http calls = %d, want 0", n)
	}
}

// A repository that is gone or renamed must read as a refused repository, not as
// an App that is not installed: the step is found by its owner.
func TestMintForAStepFindsTheOwner(t *testing.T) {
	for _, status := range []int{404, 301} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f, c := newGHFake(t, map[string]http.HandlerFunc{
				"GET /repos/acme/old-tool/installation":   serve(status, `{"message":"no"}`),
				"GET /app/installations":                  serve(200, `[{"id":9,"account":{"login":"Acme"}}]`),
				"GET /app":                                serve(200, `{"slug":"cb-dev"}`),
				"POST /app/installations/9/access_tokens": serve(422, `{"message":"There is at least one repository that does not exist"}`),
			})
			m := oneAppMinter(t, c)
			_, err := m.Mint(context.Background(), MintInput{App: "app", Owner: "acme", Repos: []string{"old-tool", "shop-web"},
				AppStep: true, ClientID: "cid", Permissions: map[string]string{"vulnerability_alerts": "read"}})
			var se *ScopeError
			if !errors.As(err, &se) || errors.Is(err, ErrNotInstalled) {
				t.Fatalf("err = %v, want the refusal of the token", err)
			}
			if n := f.count("GET /app/installations"); n != 1 {
				t.Fatalf("looked for the owner's installation %d times", n)
			}
		})
	}
}

// A SetApps that redefines the App while a session mint looks the installation
// up must not leave the old App's id cached for the new one.
func TestMintDoesNotCacheInstallationOfRedefinedApp(t *testing.T) {
	var m *Minter
	p := writeKey(t, t.TempDir(), "k.pem", 0o600, false, genKey(t))
	app := func(cid string) []config.GitHubApp {
		return []config.GitHubApp{{Name: "app", ClientID: cid, PrivateKey: config.KeyRef{Type: "file", Path: p}}}
	}
	f, c := newGHFake(t, map[string]http.HandlerFunc{
		"POST /app/installations/9/access_tokens": serve(201, `{"token":"ghs_test","expires_at":"2026-10-19T12:00:00Z"}`),
	})
	f.handle("GET /repos/acme/shop-web/installation", func(w http.ResponseWriter, r *http.Request) {
		m.SetApps(app("cid2")) // redefined while this lookup is in flight
		io.WriteString(w, `{"id":9}`)
	})
	m = NewMinter(app("cid"), c)
	if _, err := m.Mint(context.Background(), MintInput{App: "app", Owner: "acme", Repos: []string{"shop-web"}, Permissions: map[string]string{"contents": "read"}}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	n := len(m.insts)
	m.mu.Unlock()
	if n != 0 {
		t.Fatalf("the old App's installation id was cached for the redefined App (%d entries)", n)
	}
}

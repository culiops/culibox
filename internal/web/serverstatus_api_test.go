package web

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/session"
)

// statusRig is a whole Server (its real handler, host guard included) that has
// an access-token store and a status-key store.
type statusRig struct {
	s    *Server
	svc  *mockSvc
	rec  *fakeCredRec
	path string // the status-key file
}

func newStatusRig(t *testing.T, list ...session.Info) *statusRig {
	t.Helper()
	dir := t.TempDir()
	tokens, err := auth.OpenTokenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "status-tokens.json")
	keys, err := auth.OpenTokenStoreWith(path, auth.TokenOptions{Prefix: "cbs_", SaveEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	g := &statusRig{svc: &mockSvc{list: list}, rec: &fakeCredRec{}, path: path}
	g.s = &Server{AllowedHosts: []string{host}, API: &API{Sessions: g.svc}, Terminal: http.NotFoundHandler(),
		Tokens: tokens, StatusKeys: keys, StatusAudit: g.rec, HostName: "pc-1"}
	return g
}

func (g *statusRig) key(t *testing.T) string {
	t.Helper()
	k, _, err := g.s.StatusKeys.Create("link")
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// ask sends one request through the whole handler; an empty key sends none.
func (g *statusRig) ask(method, path, key string, opts ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Host = host
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	for _, o := range opts {
		o(r)
	}
	w := httptest.NewRecorder()
	g.s.Handler().ServeHTTP(w, r)
	return w
}

const statusPath = "/api/server-status"

func TestCountAgentsTable(t *testing.T) {
	raw, err := os.ReadFile("testdata/server-counts.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string
		Sessions []session.Info
		Want     struct{ Working, Waiting, Finished int }
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 10 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, c := range cases {
		if got := countAgents(c.Sessions); got != serverCounts(c.Want) {
			t.Errorf("%s: got %+v, want %+v", c.Name, got, c.Want)
		}
	}
}

func TestServerStatusKeyOnly(t *testing.T) {
	g := newStatusRig(t)
	ck := issueCookie(t, g.s)
	key := g.key(t)
	device, _, err := g.s.Tokens.Create("cli")
	if err != nil {
		t.Fatal(err)
	}
	if w := g.ask("GET", statusPath, key); w.Code != 200 {
		t.Fatalf("a status key: %d %s", w.Code, w.Body)
	}
	cookie := func(r *http.Request) { r.AddCookie(ck) }
	for name, w := range map[string]*httptest.ResponseRecorder{
		"no key":             g.ask("GET", statusPath, ""),
		"a wrong key":        g.ask("GET", statusPath, "cbs_"+"nope"),
		"a device token":     g.ask("GET", statusPath, device),
		"a cookie":           g.ask("GET", statusPath, "", cookie),
		"the key as a query": g.ask("GET", statusPath+"?key="+key, ""),
	} {
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", name, w.Code)
		}
	}
	// The same device token does open the rest, so the 401 above is this route's.
	if w := g.ask("GET", "/api/sessions", device); w.Code != 200 {
		t.Fatalf("the device token is dead: %d", w.Code)
	}
}

func TestStatusKeyOpensNothingElse(t *testing.T) {
	g := newStatusRig(t)
	issueCookie(t, g.s)
	key := g.key(t)
	for _, p := range []string{"/api/sessions", "/api/meta", "/api/status-links", "/api/servers", "/ws/x", "/"} {
		if w := g.ask("GET", p, key); w.Code != http.StatusUnauthorized {
			t.Errorf("GET %s with a status key: %d, want 401", p, w.Code)
		}
	}
	for _, p := range []string{"/api/sessions", "/api/status-links"} {
		if w := g.ask("POST", p, key); w.Code != http.StatusUnauthorized {
			t.Errorf("POST %s with a status key: %d, want 401", p, w.Code)
		}
	}
}

func TestServerStatusFields(t *testing.T) {
	g := newStatusRig(t, session.Info{ID: "s1", Name: "secret-name", Activity: "working"}, session.Info{ID: "s2", Attention: "block"})
	key := g.key(t)
	get := func() map[string]any {
		t.Helper()
		w := g.ask("GET", statusPath, key)
		var m map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatalf("%d %s: %v", w.Code, w.Body, err)
		}
		return m
	}
	m := get()
	want := []string{"color", "finished", "name", "v", "waiting", "working"}
	if got := slices.Sorted(maps.Keys(m)); !slices.Equal(got, want) {
		t.Fatalf("fields %v, want %v", got, want)
	}
	if m["v"] != 1.0 || m["working"] != 1.0 || m["waiting"] != 1.0 || m["finished"] != 0.0 {
		t.Errorf("counts: %v", m)
	}
	if m["name"] != "pc-1" || m["color"] != "" {
		t.Errorf("no label: name %q color %q", m["name"], m["color"])
	}
	g.s.EnvLabel, g.s.EnvColor = "PROD", "#B45309"
	if m = get(); m["name"] != "PROD" || m["color"] != "#B45309" {
		t.Errorf("with a label: name %q color %q", m["name"], m["color"])
	}
	for _, bad := range []string{"red", "#b45", "#b45309;x", "var(--x)", "#b4530g", "\n#b45309", "#b45309\n"} {
		g.s.EnvColor = bad
		if m = get(); m["color"] != "" {
			t.Errorf("color %q was sent as %q", bad, m["color"])
		}
	}
}

func TestServerStatusCORS(t *testing.T) {
	g := newStatusRig(t)
	issueCookie(t, g.s)
	key := g.key(t)
	foreign := func(r *http.Request) { r.Header.Set("Origin", "https://a.example.com") }
	pre := g.ask("OPTIONS", statusPath, "", foreign)
	if pre.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS: %d", pre.Code)
	}
	for k, v := range map[string]string{"Access-Control-Allow-Origin": "*", "Access-Control-Allow-Methods": "GET",
		"Access-Control-Allow-Headers": "Authorization", "Access-Control-Max-Age": "600"} {
		if got := pre.Header().Get(k); got != v {
			t.Errorf("OPTIONS %s = %q, want %q", k, got, v)
		}
	}
	good, bad := g.ask("GET", statusPath, key, foreign), g.ask("GET", statusPath, "", foreign)
	if good.Code != 200 || bad.Code != 401 {
		t.Fatalf("codes %d and %d", good.Code, bad.Code)
	}
	for name, w := range map[string]*httptest.ResponseRecorder{"OPTIONS": pre, "200": good, "401": bad} {
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("%s: Allow-Origin %q", name, got)
		}
		if got := w.Header().Values("Access-Control-Allow-Credentials"); len(got) != 0 {
			t.Errorf("%s: Allow-Credentials %q", name, got)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control %q", name, got)
		}
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "HEAD"} {
		if w := g.ask(m, statusPath, key); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d, want 405", m, w.Code)
		}
	}
	device, _, _ := g.s.Tokens.Create("cli")
	if w := g.ask("GET", "/api/meta", device, foreign); w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("/api/meta: %d, Allow-Origin %q", w.Code, w.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestServerStatusHostGuard(t *testing.T) {
	g := newStatusRig(t)
	key := g.key(t)
	if w := g.ask("GET", statusPath, key, func(r *http.Request) { r.Host = "evil.example.com" }); w.Code != http.StatusForbidden {
		t.Fatalf("a foreign Host: %d, want 403", w.Code)
	}
}

func TestServerStatusDoesNotMarkSeen(t *testing.T) {
	g := newStatusRig(t)
	if w := g.ask("GET", statusPath, g.key(t)); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if g.svc.markSeenCalls != 0 {
		t.Fatal("a poll from another machine counted as a person looking at the list")
	}
}

// Without a key store there is no open route: the path is behind the guard like
// any other.
func TestServerStatusNoStore(t *testing.T) {
	g := newStatusRig(t)
	issueCookie(t, g.s)
	key := g.key(t)
	g.s.StatusKeys = nil
	if w := g.ask("GET", statusPath, key); w.Code != http.StatusUnauthorized {
		t.Fatalf("no store: %d, want 401", w.Code)
	}
}

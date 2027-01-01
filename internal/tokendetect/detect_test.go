package tokendetect_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/tokendetect"
)

const (
	secret   = "s3cr3t-XYZ"
	certName = "example.com" // the name the httptest certificate is for
	siteHost = "acme.example.org"
	apiHost  = "api.example.net"
	cloudID  = "0123abcd"
)

// req is one request that reached the test server.
type req struct {
	Host, Path, Auth string
}

func (r req) String() string { return r.Host + r.Path }

// env is a TLS server plus a Detector whose every pinned client dials it.
type env struct {
	t        *testing.T
	mu       sync.Mutex
	reqs     []req
	rows     []tokendetect.Row
	clients  []string
	wire     atomic.Int64
	dials    atomic.Int64
	handler  func(w http.ResponseWriter, r *http.Request)
	resolveA netip.Addr
	timeout  time.Duration
	recErr   error

	detectorFn func() tokendetect.Detector
}

type countConn struct {
	net.Conn
	n *atomic.Int64
}

func (c countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func newEnv(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) *env {
	t.Helper()
	e := &env{t: t, handler: h, resolveA: netip.MustParseAddr("93.184.216.34"), timeout: 5 * time.Second}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.reqs = append(e.reqs, req{Host: r.Host, Path: r.URL.RequestURI(), Auth: r.Header.Get("Authorization")})
		e.mu.Unlock()
		e.handler(w, r)
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	d := egress.PinnedDialer{
		Resolve:   func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{e.resolveA}, nil },
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			e.dials.Add(1)
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
			if err != nil {
				return nil, err
			}
			return countConn{c, &e.wire}, nil
		},
	}
	return e.with(d, pool)
}

func (e *env) with(d egress.PinnedDialer, pool *x509.CertPool) *env {
	e.t.Helper()
	e.detectorFn = func() tokendetect.Detector {
		return tokendetect.Detector{
			Client: func(host string) *http.Client {
				e.mu.Lock()
				e.clients = append(e.clients, host)
				e.mu.Unlock()
				c := egress.PinnedClient(host, d, e.timeout)
				tr := c.Transport.(*http.Transport)
				tr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: certName}
				e.t.Cleanup(tr.CloseIdleConnections)
				return c
			},
			Record: func(r tokendetect.Row) error {
				e.mu.Lock()
				defer e.mu.Unlock()
				e.rows = append(e.rows, r)
				return e.recErr
			},
		}
	}
	return e
}

func (e *env) detector() tokendetect.Detector { return e.detectorFn() }

func (e *env) paths() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, r := range e.reqs {
		out = append(out, r.String())
	}
	return out
}

// testRecipe has three kinds: "alpha" (the site's own host, two probes),
// "beta" and "gamma" (a fixed host, the lookup's value in the path).
func testRecipe() config.TokenRecipe {
	return config.TokenRecipe{
		Value: config.RecipeValue{Label: "API token", Env: []string{"TOKEN_A", "TOKEN_B"}},
		Fields: []config.RecipeField{
			{Key: "url", Label: "Site", Name: "site", Kind: config.RecipeURL},
			{Key: "email", Label: "Email", Name: "email", Kind: config.RecipeEmail},
		},
		Lookups: []config.RecipeLookup{{Key: "cid", Label: "Cloud ID", Field: "url", Path: "/tenant", JSON: "id",
			Match: "[0-9a-f]{8}", HostSuffixes: []string{".example.org"}}},
		Kinds: []config.RecipeKind{
			{ID: "alpha", Label: "Alpha", FieldHosts: []string{"url"},
				Probes: []config.RecipeProbe{
					{URL: []config.RecipePart{{Field: "url"}, {Text: "/a/one"}}, User: "email"},
					{URL: []config.RecipePart{{Field: "url"}, {Text: "/a/two"}}, User: "email"},
				}},
			{ID: "beta", Label: "Beta", Hosts: []string{apiHost}, Scopes: "read:b",
				Config: []config.RecipeKindConfig{{Env: "B_URL", Parts: []config.RecipePart{{Text: "https://" + apiHost + "/b/"}, {Lookup: "cid"}}}},
				Probes: []config.RecipeProbe{
					{URL: []config.RecipePart{{Text: "https://" + apiHost + "/b/"}, {Lookup: "cid"}, {Text: "/me"}}, User: "email"},
				}},
			{ID: "gamma", Label: "Gamma", Hosts: []string{apiHost}, Scopes: "read:g, read:h",
				Probes: []config.RecipeProbe{
					{URL: []config.RecipePart{{Text: "https://" + apiHost + "/g/"}, {Lookup: "cid"}, {Text: "/pages?limit=1"}}, User: "email"},
				}},
		},
	}
}

func testFields() map[string]string {
	return map[string]string{"url": "https://" + siteHost, "email": "me@example.com"}
}

// router answers by "host+path" key: the status a path gets (200 if absent).
func router(status map[string]int, tenant string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tenant" {
			if tenant == "" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, tenant)
			return
		}
		code, ok := status[r.Host+r.URL.Path]
		if !ok {
			code = 401
		}
		w.WriteHeader(code)
		// A hostile body that echoes what it was sent.
		fmt.Fprintf(w, "body echo: %s %s", r.Header.Get("Authorization"), secret)
	}
}

const tenantOK = `{"id":"` + cloudID + `"}`

func TestDetectEachKindWins(t *testing.T) {
	cases := []struct {
		name   string
		status map[string]int
		kind   string
		paths  []string
	}{
		{"alpha first probe", map[string]int{siteHost + "/a/one": 200}, "alpha",
			[]string{siteHost + "/tenant", siteHost + "/a/one"}},
		{"alpha second probe", map[string]int{siteHost + "/a/two": 200}, "alpha",
			[]string{siteHost + "/tenant", siteHost + "/a/one", siteHost + "/a/two"}},
		{"beta after alpha 401", map[string]int{apiHost + "/b/" + cloudID + "/me": 200}, "beta",
			[]string{siteHost + "/tenant", siteHost + "/a/one", siteHost + "/a/two", apiHost + "/b/" + cloudID + "/me"}},
		{"gamma after beta 401", map[string]int{apiHost + "/g/" + cloudID + "/pages": 204}, "gamma",
			[]string{siteHost + "/tenant", siteHost + "/a/one", siteHost + "/a/two", apiHost + "/b/" + cloudID + "/me", apiHost + "/g/" + cloudID + "/pages?limit=1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, router(c.status, tenantOK))
			res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
			if err != nil {
				t.Fatal(err)
			}
			if res.Kind != c.kind {
				t.Fatalf("kind = %q, want %q (outcomes %+v)", res.Kind, c.kind, res.Outcomes)
			}
			if res.Values["cid"] != cloudID {
				t.Fatalf("values = %v", res.Values)
			}
			if got := e.paths(); !slices.Equal(got, c.paths) {
				t.Fatalf("requests = %v, want %v", got, c.paths)
			}
			if len(e.rows) != len(c.paths) {
				t.Fatalf("%d audit rows for %d requests", len(e.rows), len(c.paths))
			}
		})
	}
}

func TestDetectAll401(t *testing.T) {
	e := newEnv(t, router(nil, tenantOK))
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != "" {
		t.Fatalf("kind = %q", res.Kind)
	}
	want := "Prov refused this email and token on " + siteHost + " and " + apiHost + ", or the token lacks a read scope (Beta: read:b; Gamma: read:g, read:h)"
	if got := lines(res); !slices.Contains(got, want) || len(got) != 1 {
		t.Fatalf("lines = %q, want exactly %q", got, want)
	}
}

func lines(r tokendetect.Result) []string {
	var out []string
	for _, o := range r.Outcomes {
		if o.Line != "" {
			out = append(out, o.Line)
		}
	}
	return out
}

func TestDetect403NamesScopes(t *testing.T) {
	e := newEnv(t, router(map[string]int{apiHost + "/b/" + cloudID + "/me": 403}, tenantOK))
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	got := lines(res)
	if !slices.Contains(got, "the token is valid but lacks a read scope: add read:b") {
		t.Fatalf("lines = %q", got)
	}
	if !slices.Contains(got, "Prov refused this email and token on "+siteHost+" and "+apiHost+", or the token lacks a read scope (Gamma: read:g, read:h)") {
		t.Fatalf("lines = %q: the 401 probes should still be named", got)
	}
}

func TestDetect403WithoutScopes(t *testing.T) {
	e := newEnv(t, router(map[string]int{siteHost + "/a/one": 403}, tenantOK))
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	got := lines(res)
	if !slices.Contains(got, "the token is valid but cannot read "+siteHost) {
		t.Fatalf("lines = %q", got)
	}
	for _, l := range got {
		if strings.HasSuffix(strings.TrimSpace(l), "add") || strings.Contains(l, "add :") || strings.HasSuffix(l, ": ") {
			t.Fatalf("empty scope line %q", l)
		}
	}
}

func TestDetectTimeout(t *testing.T) {
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tenant" {
			fmt.Fprint(w, tenantOK)
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
		// Never answer: a handler that returns would send an implicit 200,
		// and its request context can end before the client's timeout.
		panic(http.ErrAbortHandler)
	})
	e.timeout = 200 * time.Millisecond
	start := time.Now()
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if res.Kind != "" {
		t.Fatalf("kind = %q", res.Kind)
	}
	for _, w := range []string{"could not reach " + siteHost + "; choose the kind yourself", "could not reach " + apiHost + "; choose the kind yourself"} {
		if !slices.Contains(lines(res), w) {
			t.Fatalf("lines = %q, missing %q", lines(res), w)
		}
	}
	for _, r := range e.rows[1:] {
		if r.ErrClass != "timeout" || r.Status != 0 {
			t.Fatalf("row %+v", r)
		}
	}
}

func TestDetectNoRedirect(t *testing.T) {
	var followed atomic.Int64
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tenant":
			fmt.Fprint(w, tenantOK)
		case "/elsewhere":
			followed.Add(1)
		default:
			http.Redirect(w, r, "https://"+apiHost+"/elsewhere", http.StatusFound)
		}
	})
	rec := testRecipe()
	rec.Kinds = rec.Kinds[:1]
	rec.Kinds[0].Probes = rec.Kinds[0].Probes[:1]
	res, err := e.detector().Detect(context.Background(), rec, "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if followed.Load() != 0 {
		t.Fatal("the redirect was followed")
	}
	if got := e.paths(); !slices.Equal(got, []string{siteHost + "/tenant", siteHost + "/a/one"}) {
		t.Fatalf("requests = %v: exactly one probe request expected", got)
	}
	if res.Kind != "" || !slices.Contains(lines(res), "could not check on "+siteHost+" (HTTP 302)") {
		t.Fatalf("kind %q lines %q", res.Kind, lines(res))
	}
	if last := e.rows[len(e.rows)-1]; last.Status != 302 || last.ErrClass != "" {
		t.Fatalf("row %+v", last)
	}
}

func TestDetectPrivateAddressRefused(t *testing.T) {
	e := newEnv(t, router(nil, tenantOK))
	e.resolveA = netip.MustParseAddr("10.0.0.1")
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(e.paths()); n != 0 || e.dials.Load() != 0 {
		t.Fatalf("%d requests and %d dials reached the server", n, e.dials.Load())
	}
	if res.Kind != "" {
		t.Fatalf("kind %q", res.Kind)
	}
	if len(e.rows) == 0 {
		t.Fatal("no audit row")
	}
	for _, r := range e.rows {
		if r.ErrClass != "refused-address" {
			t.Fatalf("row %+v", r)
		}
	}
	if !slices.Contains(lines(res), "could not reach "+siteHost+"; choose the kind yourself") {
		t.Fatalf("lines = %q", lines(res))
	}
}

func TestDetectHostOutsideKindRefused(t *testing.T) {
	cases := map[string]config.RecipeProbe{
		"other host":  {URL: []config.RecipePart{{Text: "https://evil.example.com/x"}}, User: "email"},
		"http":        {URL: []config.RecipePart{{Text: "http://" + apiHost + "/x"}}, User: "email"},
		"port":        {URL: []config.RecipePart{{Text: "https://" + apiHost + ":8443/x"}}, User: "email"},
		"userinfo":    {URL: []config.RecipePart{{Text: "https://u:p@" + apiHost + "/x"}}, User: "email"},
		"sibling sub": {URL: []config.RecipePart{{Text: "https://x." + apiHost + "/x"}}, User: "email"},
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, router(nil, ""))
			rec := testRecipe()
			rec.Lookups = nil
			rec.Kinds = []config.RecipeKind{{ID: "k", Label: "K", Hosts: []string{apiHost}, Probes: []config.RecipeProbe{p}}}
			res, err := e.detector().Detect(context.Background(), rec, "Prov", testFields(), []byte(secret))
			if err != nil {
				t.Fatal(err)
			}
			if n := len(e.paths()); n != 0 || len(e.clients) != 0 {
				t.Fatalf("%d requests, clients for %v", n, e.clients)
			}
			if res.Kind != "" || len(e.rows) != 1 || e.rows[0].ErrClass != "bad-host" || e.rows[0].Kind != "k" {
				t.Fatalf("kind %q rows %+v", res.Kind, e.rows)
			}
		})
	}
}

func TestDetectSiteTypedLoosely(t *testing.T) {
	e := newEnv(t, router(map[string]int{siteHost + "/a/one": 200}, tenantOK))
	f := testFields()
	f["url"] = "  HTTPS://" + strings.ToUpper(siteHost) + "/  "
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", f, []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != "alpha" || res.Values["cid"] != cloudID {
		t.Fatalf("kind %q values %v lines %q", res.Kind, res.Values, lines(res))
	}
	if got := e.paths(); !slices.Equal(got, []string{siteHost + "/tenant", siteHost + "/a/one"}) {
		t.Fatalf("requests = %v", got)
	}
}

func TestDetectSecretNeverLeaks(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	e := newEnv(t, router(map[string]int{apiHost + "/b/" + cloudID + "/me": 403, apiHost + "/g/" + cloudID + "/pages": 500}, tenantOK))
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	var seen []string
	seen = append(seen, fmt.Sprintf("%+v", res), fmt.Sprintf("%+v", e.rows), logs.String())
	if err != nil {
		seen = append(seen, err.Error())
	}
	// Also the failure paths: a refused address, an audit failure.
	e2 := newEnv(t, router(nil, tenantOK))
	e2.resolveA = netip.MustParseAddr("10.0.0.1")
	res2, err2 := e2.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	seen = append(seen, fmt.Sprintf("%+v", res2), fmt.Sprintf("%+v", e2.rows))
	if err2 != nil {
		seen = append(seen, err2.Error())
	}
	e3 := newEnv(t, router(nil, tenantOK))
	e3.recErr = errors.New("disk full")
	_, err3 := e3.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if err3 != nil {
		seen = append(seen, err3.Error())
	}
	for i, s := range seen {
		if strings.Contains(s, secret) {
			t.Fatalf("output %d contains the secret: %s", i, s)
		}
		if strings.Contains(s, "body echo") {
			t.Fatalf("output %d contains a response body: %s", i, s)
		}
	}
	// The secret went out, in the Basic header only.
	var withAuth int
	for _, r := range e.reqs {
		if strings.Contains(r.Path, secret) || strings.Contains(r.Host, secret) {
			t.Fatalf("secret in a URL: %+v", r)
		}
		if r.Auth != "" {
			withAuth++
			if !strings.HasPrefix(r.Auth, "Basic ") {
				t.Fatalf("auth = %q", r.Auth)
			}
		}
	}
	if withAuth == 0 {
		t.Fatal("no probe carried the header")
	}
}

func TestLookupSendsNoAuth(t *testing.T) {
	e := newEnv(t, router(nil, tenantOK))
	vals, ask, out, err := e.detector().Lookups(context.Background(), testRecipe(), testFields())
	if err != nil {
		t.Fatal(err)
	}
	if vals["cid"] != cloudID || len(ask) != 0 {
		t.Fatalf("vals %v ask %v", vals, ask)
	}
	if len(e.reqs) != 1 || e.reqs[0].Auth != "" || e.reqs[0].Path != "/tenant" || e.reqs[0].Host != siteHost {
		t.Fatalf("requests %+v", e.reqs)
	}
	if len(e.rows) != 1 || e.rows[0] != (tokendetect.Row{Step: "lookup", Host: siteHost, Status: 200}) {
		t.Fatalf("rows %+v", e.rows)
	}
	if len(out) != 1 || out[0].Row != e.rows[0] {
		t.Fatalf("out %+v", out)
	}
}

// A Cloud ID typed by the user that does not fit the lookup's pattern is asked
// for again, with a line that says so (the user would otherwise read only that
// the provider refused the token). The line never echoes the typed value.
func TestTypedLookupValueThatDoesNotFitSaysSo(t *testing.T) {
	const typed = "TYPED-bad-value-123"
	e := newEnv(t, router(nil, tenantOK))
	f := testFields()
	f["url"] = "https://wiki.corp.example.com"
	f["cid"] = typed
	vals, ask, out, err := e.detector().Lookups(context.Background(), testRecipe(), f)
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) != 0 || !slices.Equal(ask, []string{"cid"}) {
		t.Fatalf("vals %v ask %v", vals, ask)
	}
	if len(out) != 1 || out[0].Line != "the Cloud ID you entered does not look right" || out[0].Row != (tokendetect.Row{}) {
		t.Fatalf("out %+v", out)
	}
	e = newEnv(t, router(map[string]int{"wiki.corp.example.com/a/one": 401, "wiki.corp.example.com/a/two": 401}, tenantOK))
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", f, []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	got := lines(res)
	if !slices.Contains(got, "the Cloud ID you entered does not look right") {
		t.Fatalf("lines %q", got)
	}
	for _, l := range got {
		if strings.Contains(l, typed) {
			t.Fatalf("a line echoes the typed value: %q", l)
		}
	}
	if len(e.rows) != 2 || len(e.reqs) != 2 {
		// the two alpha probes only: the typed value made no lookup request
		t.Fatalf("rows %+v reqs %v", e.rows, e.reqs)
	}
}

func TestLookupSuffixMismatchAsks(t *testing.T) {
	e := newEnv(t, router(nil, tenantOK))
	for _, site := range []string{"https://wiki.corp.example.com", "https://example.org", "https://evilexample.org", "https://acme.example.org.evil.com", "https://acme.example.org:8443"} {
		f := testFields()
		f["url"] = site
		vals, ask, _, err := e.detector().Lookups(context.Background(), testRecipe(), f)
		if err != nil {
			t.Fatal(err)
		}
		if len(vals) != 0 || !slices.Equal(ask, []string{"cid"}) {
			t.Fatalf("%s: vals %v ask %v", site, vals, ask)
		}
	}
	if len(e.reqs) != 0 || len(e.rows) != 0 {
		t.Fatalf("requests %v rows %v", e.reqs, e.rows)
	}
}

func TestLookupBadValueAsks(t *testing.T) {
	for _, bad := range []string{`../../x`, `0123abcd/../x`, "0123abcd?x=1", "0123ABCD", ""} {
		t.Run(bad, func(t *testing.T) {
			// The provider answers with a bad value.
			e := newEnv(t, router(nil, fmt.Sprintf(`{"id":%q}`, bad)))
			vals, ask, _, err := e.detector().Lookups(context.Background(), testRecipe(), testFields())
			if err != nil {
				t.Fatal(err)
			}
			if len(vals) != 0 || !slices.Equal(ask, []string{"cid"}) {
				t.Fatalf("vals %v ask %v", vals, ask)
			}
		})
	}
	t.Run("typed bad value", func(t *testing.T) {
		e := newEnv(t, router(nil, tenantOK))
		f := testFields()
		f["cid"] = "../../x"
		res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", f, []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		if res.Kind != "" || !slices.Equal(res.Ask, []string{"cid"}) {
			t.Fatalf("kind %q ask %v", res.Kind, res.Ask)
		}
		for _, p := range e.paths() {
			if strings.Contains(p, "..") {
				t.Fatalf("request %s", p)
			}
		}
	})
	t.Run("non-string and non-object", func(t *testing.T) {
		for _, body := range []string{`{"id":12345678}`, `[1]`, `not json`, `{"other":"0123abcd"}`} {
			e := newEnv(t, router(nil, body))
			vals, ask, _, err := e.detector().Lookups(context.Background(), testRecipe(), testFields())
			if err != nil || len(vals) != 0 || !slices.Equal(ask, []string{"cid"}) {
				t.Fatalf("%s: vals %v ask %v err %v", body, vals, ask, err)
			}
		}
	})
}

func TestLookupTypedValueIsTrimmedAndUsed(t *testing.T) {
	e := newEnv(t, router(map[string]int{apiHost + "/b/" + cloudID + "/me": 200}, ""))
	f := testFields()
	f["cid"] = "  " + cloudID + "\n"
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", f, []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != "beta" || res.Values["cid"] != cloudID {
		t.Fatalf("kind %q values %v", res.Kind, res.Values)
	}
	for _, p := range e.paths() {
		if p == siteHost+"/tenant" {
			t.Fatal("looked up a value that was already typed")
		}
	}
}

func TestLookupFailureAsksAndSkipsScopedKinds(t *testing.T) {
	e := newEnv(t, router(nil, "")) // /tenant is 404
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != "" || !slices.Equal(res.Ask, []string{"cid"}) {
		t.Fatalf("kind %q ask %v", res.Kind, res.Ask)
	}
	for _, p := range e.paths() {
		if strings.HasPrefix(p, apiHost) {
			t.Fatalf("a kind that needs the missing value was probed: %s", p)
		}
	}
}

func TestBodyCap(t *testing.T) {
	big := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"` + cloudID + `","pad":"`))
		chunk := bytes.Repeat([]byte("x"), 32<<10)
		for i := 0; i < 160; i++ { // 5 MiB
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}
	capped := func(t *testing.T, e *env) {
		t.Helper()
		time.Sleep(100 * time.Millisecond) // a response only closed is read on for up to 50 ms
		if w := e.wire.Load(); w > 192<<10 {
			t.Fatalf("read %d bytes of a 5 MiB body", w)
		}
	}
	t.Run("lookup", func(t *testing.T) {
		e := newEnv(t, big)
		vals, ask, _, err := e.detector().Lookups(context.Background(), testRecipe(), testFields())
		if err != nil {
			t.Fatal(err)
		}
		// 64 KiB of an unfinished object is not JSON: nothing is taken from it.
		if len(vals) != 0 || !slices.Equal(ask, []string{"cid"}) {
			t.Fatalf("vals %v ask %v", vals, ask)
		}
		capped(t, e)
	})
	t.Run("probe", func(t *testing.T) {
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) { big(w, r) })
		rec := testRecipe()
		rec.Lookups = nil
		rec.Kinds = rec.Kinds[:1]
		res, err := e.detector().Detect(context.Background(), rec, "Prov", testFields(), []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		if res.Kind != "alpha" {
			t.Fatalf("kind %q", res.Kind)
		}
		capped(t, e)
	})
}

func TestAuditErrorAborts(t *testing.T) {
	e := newEnv(t, router(nil, tenantOK))
	e.recErr = errors.New("disk full")
	_, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if !errors.Is(err, tokendetect.ErrAudit) {
		t.Fatalf("err = %v", err)
	}
	if n := len(e.paths()); n != 1 {
		t.Fatalf("%d requests after the audit failed, want the one that failed", n)
	}
}

func TestNoRecorderFailsClosed(t *testing.T) {
	e := newEnv(t, router(nil, tenantOK))
	d := e.detector()
	d.Record = nil
	_, err := d.Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if !errors.Is(err, tokendetect.ErrAudit) || len(e.paths()) != 0 {
		t.Fatalf("err %v, %d requests", err, len(e.paths()))
	}
}

func TestDetect429And503Lines(t *testing.T) {
	e := newEnv(t, router(map[string]int{siteHost + "/a/one": 429, siteHost + "/a/two": 503, apiHost + "/b/" + cloudID + "/me": 429}, tenantOK))
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	got := lines(res)
	for _, w := range []string{"could not check on " + siteHost + " (HTTP 429)", "could not check on " + siteHost + " (HTTP 503)", "could not check on " + apiHost + " (HTTP 429)"} {
		if !slices.Contains(got, w) {
			t.Fatalf("lines = %q, missing %q", got, w)
		}
	}
	if res.Kind != "" {
		t.Fatalf("kind %q", res.Kind)
	}
}

func TestPrefixWarnings(t *testing.T) {
	r := config.TokenRecipe{Warnings: []config.RecipeWarning{
		{Prefix: "sntrys_", Warning: "org token"},
		{Prefix: "glc_", Warning: "access policy"},
		{Prefix: "sntrys_x", Warning: "more specific"},
	}}
	if got := tokendetect.PrefixWarnings(r, []byte("  sntrys_abc\n")); !slices.Equal(got, []string{"org token"}) {
		t.Fatalf("got %q", got)
	}
	if got := tokendetect.PrefixWarnings(r, []byte("sntrys_xyz")); !slices.Equal(got, []string{"org token", "more specific"}) {
		t.Fatalf("got %q", got)
	}
	if got := tokendetect.PrefixWarnings(r, []byte("other")); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
	if got := tokendetect.PrefixWarnings(config.TokenRecipe{}, []byte("sntrys_")); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

// The shipped recipe, end to end: the exact requests each kind's probes make.
func TestDetectShippedRecipe(t *testing.T) {
	sr, ok := library.ShippedRecipes()["atlassian"]
	if !ok {
		t.Fatal("no shipped recipe")
	}
	const site, gw = "acme.atlassian.net", "api.atlassian.com"
	const id = "3f2a8c1e-0b7d-4c55-9a1e-2d6f7b8c9d10"
	ok200 := func(paths ...string) map[string]int {
		m := map[string]int{}
		for _, p := range paths {
			m[p] = 200
		}
		return m
	}
	handler := func(win map[string]int) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/_edge/tenant_info" {
				fmt.Fprintf(w, `{"cloudId":%q}`, id)
				return
			}
			code, found := win[r.Host+r.URL.Path]
			if !found {
				code = 401
			}
			w.WriteHeader(code)
		}
	}
	cases := []struct {
		name  string
		win   map[string]int
		kind  string
		paths []string
	}{
		{"classic", ok200(site + "/wiki/rest/api/user/current"), "classic",
			[]string{site + "/_edge/tenant_info", site + "/rest/api/2/myself", site + "/wiki/rest/api/user/current"}},
		{"jira-scoped", ok200(gw + "/ex/jira/" + id + "/rest/api/2/myself"), "jira-scoped",
			[]string{site + "/_edge/tenant_info", site + "/rest/api/2/myself", site + "/wiki/rest/api/user/current", gw + "/ex/jira/" + id + "/rest/api/2/myself"}},
		{"confluence-scoped", ok200(gw + "/ex/confluence/" + id + "/wiki/api/v2/pages"), "confluence-scoped",
			[]string{site + "/_edge/tenant_info", site + "/rest/api/2/myself", site + "/wiki/rest/api/user/current", gw + "/ex/jira/" + id + "/rest/api/2/myself", gw + "/ex/confluence/" + id + "/wiki/api/v2/pages?limit=1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, handler(c.win))
			f := map[string]string{"url": "https://" + site, "email": "me@example.com"}
			res, err := e.detector().Detect(context.Background(), sr.Recipe, sr.Label, f, []byte(secret))
			if err != nil {
				t.Fatal(err)
			}
			if res.Kind != c.kind || res.Values["cloud_id"] != id {
				t.Fatalf("kind %q values %v lines %q", res.Kind, res.Values, lines(res))
			}
			if got := e.paths(); !slices.Equal(got, c.paths) {
				t.Fatalf("requests\n got %v\nwant %v", got, c.paths)
			}
			if e.reqs[0].Auth != "" {
				t.Fatal("the lookup carried an Authorization header")
			}
			for _, r := range e.reqs[1:] {
				if !strings.HasPrefix(r.Auth, "Basic ") {
					t.Fatalf("probe %v: auth %q", r, r.Auth)
				}
			}
		})
	}
	t.Run("custom domain skips the lookup and scoped kinds", func(t *testing.T) {
		e := newEnv(t, handler(nil))
		f := map[string]string{"url": "https://jira.corp.example.com", "email": "me@example.com"}
		res, err := e.detector().Detect(context.Background(), sr.Recipe, sr.Label, f, []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"jira.corp.example.com/rest/api/2/myself", "jira.corp.example.com/wiki/rest/api/user/current"}
		if got := e.paths(); !slices.Equal(got, want) {
			t.Fatalf("requests %v", got)
		}
		if res.Kind != "" || !slices.Equal(res.Ask, []string{"cloud_id"}) {
			t.Fatalf("kind %q ask %v", res.Kind, res.Ask)
		}
	})
}

// plainClient is what a mis-wired Detector.Client could be: it follows
// redirects, has no timeout, and counts CloseIdleConnections.
type plainClient struct {
	rt     http.RoundTripper
	closed *atomic.Int64
}

func (p plainClient) RoundTrip(r *http.Request) (*http.Response, error) { return p.rt.RoundTrip(r) }
func (p plainClient) CloseIdleConnections()                             { p.closed.Add(1) }

func misWired(t *testing.T, h http.HandlerFunc, closed *atomic.Int64) tokendetect.Detector {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: certName},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return tokendetect.Detector{
		Client: func(string) *http.Client { return &http.Client{Transport: plainClient{tr, closed}} },
		Record: func(tokendetect.Row) error { return nil },
	}
}

func TestDetectClosesIdleConnections(t *testing.T) {
	var closed atomic.Int64
	d := misWired(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tenantOK) }, &closed)
	rec := testRecipe()
	rec.Kinds = rec.Kinds[:1]
	rec.Kinds[0].Probes = rec.Kinds[0].Probes[:1]
	if _, err := d.Detect(context.Background(), rec, "Prov", testFields(), []byte(secret)); err != nil {
		t.Fatal(err)
	}
	// One lookup and one probe: each closed its client.
	if closed.Load() != 2 {
		t.Fatalf("CloseIdleConnections called %d times, want 2", closed.Load())
	}
}

func TestDetectNeverFollowsRedirectWhateverTheClient(t *testing.T) {
	var followed atomic.Int64
	var closed atomic.Int64
	d := misWired(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tenant":
			fmt.Fprint(w, tenantOK)
		case "/elsewhere":
			followed.Add(1)
		default:
			http.Redirect(w, r, "https://"+apiHost+"/elsewhere", http.StatusFound)
		}
	}, &closed)
	rec := testRecipe()
	rec.Kinds = rec.Kinds[:1]
	rec.Kinds[0].Probes = rec.Kinds[0].Probes[:1]
	res, err := d.Detect(context.Background(), rec, "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if followed.Load() != 0 {
		t.Fatal("the redirect was followed by a client that follows redirects")
	}
	if res.Kind != "" || !slices.Contains(lines(res), "could not check on "+siteHost+" (HTTP 302)") {
		t.Fatalf("kind %q lines %q", res.Kind, lines(res))
	}
}

func TestDetectBoundsAClientWithoutATimeout(t *testing.T) {
	defer tokendetect.SetRequestTimeout(150 * time.Millisecond)()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var closed atomic.Int64
	d := misWired(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		panic(http.ErrAbortHandler) // never answer (see TestDetectTimeout)
	}, &closed)
	rec := testRecipe()
	rec.Kinds = rec.Kinds[:1]
	rec.Kinds[0].Probes = rec.Kinds[0].Probes[:1]
	f := testFields()
	f["cid"] = cloudID // typed: no lookup, the probe is the only request
	start := time.Now()
	res, err := d.Detect(context.Background(), rec, "Prov", f, []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("a request ran without a limit")
	}
	if res.Kind != "" || !slices.Contains(lines(res), "could not reach "+siteHost+"; choose the kind yourself") {
		t.Fatalf("kind %q lines %q", res.Kind, lines(res))
	}
}

func TestDetectWinnerDropsLookupFailureAndAsk(t *testing.T) {
	// /tenant is 404 (lookup fails; beta and gamma are skipped, asking for
	// cid), then alpha's probe is answered 200: nothing to show, nothing to ask.
	e := newEnv(t, router(map[string]int{siteHost + "/a/one": 200}, ""))
	rec := testRecipe()
	rec.Kinds = []config.RecipeKind{rec.Kinds[1], rec.Kinds[2], rec.Kinds[0]} // alpha last
	res, err := e.detector().Detect(context.Background(), rec, "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != "alpha" {
		t.Fatalf("kind %q", res.Kind)
	}
	if len(res.Outcomes) != 0 || len(res.Ask) != 0 {
		t.Fatalf("outcomes %v ask %v, want none", lines(res), res.Ask)
	}
}

// Answered lists the kinds with a probe the provider answered about the token
// (401 or 403); a timeout, a refused address, a bad host, a 404 or a 5xx says
// nothing about it.
func TestDetectAnsweredCounts401And403Only(t *testing.T) {
	e := newEnv(t, router(map[string]int{
		siteHost + "/a/one": 404, siteHost + "/a/two": 503, // alpha: no answer about the token
		apiHost + "/b/" + cloudID + "/me":    403, // beta: answered
		apiHost + "/g/" + cloudID + "/pages": 401, // gamma: answered (path has a query, see below)
	}, tenantOK))
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != "" {
		t.Fatalf("kind %q", res.Kind)
	}
	if want := []string{"beta", "gamma"}; !slices.Equal(res.Answered, want) {
		t.Fatalf("Answered = %v, want %v", res.Answered, want)
	}
}

func TestDetectAnsweredCountsA401OnTheKindsOwnProbe(t *testing.T) {
	// The default router answers 401 everywhere: every kind answered.
	e := newEnv(t, router(nil, tenantOK))
	res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"alpha", "beta", "gamma"}; !slices.Equal(res.Answered, want) {
		t.Fatalf("Answered = %v, want %v", res.Answered, want)
	}
}

func TestDetectAnsweredEmptyWhenNothingAnswers(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/tenant" {
				fmt.Fprint(w, tenantOK)
				return
			}
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
			// Never answer: a handler that returns would send an implicit 200,
			// and its request context can end before the client's timeout.
			panic(http.ErrAbortHandler)
		})
		e.timeout = 200 * time.Millisecond
		res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Answered) != 0 {
			t.Fatalf("Answered = %v", res.Answered)
		}
	})
	t.Run("refused address", func(t *testing.T) {
		e := newEnv(t, router(nil, tenantOK))
		e.resolveA = netip.MustParseAddr("10.0.0.1")
		res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Answered) != 0 {
			t.Fatalf("Answered = %v", res.Answered)
		}
	})
	t.Run("429 and 503", func(t *testing.T) {
		e := newEnv(t, router(map[string]int{siteHost + "/a/one": 429, siteHost + "/a/two": 503, apiHost + "/b/" + cloudID + "/me": 429, apiHost + "/g/" + cloudID + "/pages": 503}, tenantOK))
		res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Answered) != 0 {
			t.Fatalf("Answered = %v", res.Answered)
		}
	})
	t.Run("bad host", func(t *testing.T) {
		e := newEnv(t, router(nil, ""))
		rec := testRecipe()
		rec.Lookups = nil
		rec.Kinds = []config.RecipeKind{{ID: "k", Label: "K", Hosts: []string{apiHost},
			Probes: []config.RecipeProbe{{URL: []config.RecipePart{{Text: "https://evil.example.com/x"}}, User: "email"}}}}
		res, err := e.detector().Detect(context.Background(), rec, "Prov", testFields(), []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Answered) != 0 {
			t.Fatalf("Answered = %v", res.Answered)
		}
	})
}

// A 401 from a kind that has read scopes may be a scope mismatch (the gateway
// answers 401 for it), so the refused line names the scopes too.
func TestDetect401LineNamesScopesOfScopedKinds(t *testing.T) {
	// Only beta (read:b) and gamma (read:g, read:h) are scoped; alpha is classic.
	t.Run("classic only is unchanged", func(t *testing.T) {
		rec := testRecipe()
		rec.Kinds = rec.Kinds[:1]
		e := newEnv(t, router(nil, tenantOK))
		res, err := e.detector().Detect(context.Background(), rec, "Prov", testFields(), []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := lines(res), []string{"Prov refused this email and token on " + siteHost}; !slices.Equal(got, want) {
			t.Fatalf("lines = %q, want %q", got, want)
		}
	})
	t.Run("one scoped kind", func(t *testing.T) {
		rec := testRecipe()
		rec.Kinds = []config.RecipeKind{rec.Kinds[0], rec.Kinds[1]}
		e := newEnv(t, router(nil, tenantOK))
		res, err := e.detector().Detect(context.Background(), rec, "Prov", testFields(), []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		want := "Prov refused this email and token on " + siteHost + " and " + apiHost + ", or the token lacks a read scope (Beta: read:b)"
		if got := lines(res); !slices.Equal(got, []string{want}) {
			t.Fatalf("lines = %q, want %q", got, want)
		}
	})
	t.Run("two scoped kinds", func(t *testing.T) {
		e := newEnv(t, router(nil, tenantOK))
		res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		want := "Prov refused this email and token on " + siteHost + " and " + apiHost + ", or the token lacks a read scope (Beta: read:b; Gamma: read:g, read:h)"
		if got := lines(res); !slices.Equal(got, []string{want}) {
			t.Fatalf("lines = %q, want %q", got, want)
		}
	})
	t.Run("a scoped kind that was not refused is not named", func(t *testing.T) {
		e := newEnv(t, router(map[string]int{apiHost + "/b/" + cloudID + "/me": 403}, tenantOK))
		res, err := e.detector().Detect(context.Background(), testRecipe(), "Prov", testFields(), []byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range lines(res) {
			if strings.Contains(l, "refused") && strings.Contains(l, "Beta: read:b") {
				t.Fatalf("line %q names a kind whose probe was 403", l)
			}
		}
	})
}

func TestDetectShippedAtlassian401NamesGatewayScopes(t *testing.T) {
	sr := library.ShippedRecipes()["atlassian"]
	const site, gw = "acme.atlassian.net", "api.atlassian.com"
	const id = "3f2a8c1e-0b7d-4c55-9a1e-2d6f7b8c9d10"
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_edge/tenant_info" {
			fmt.Fprintf(w, `{"cloudId":%q}`, id)
			return
		}
		w.WriteHeader(401)
	})
	f := map[string]string{"url": "https://" + site, "email": "me@example.com"}
	res, err := e.detector().Detect(context.Background(), sr.Recipe, sr.Label, f, []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	want := sr.Label + " refused this email and token on " + site + " and " + gw +
		", or the token lacks a read scope (Scoped API token for Jira: read:jira-work, read:jira-user; Scoped API token for Confluence: search:confluence, read:page:confluence)"
	if got := lines(res); !slices.Equal(got, []string{want}) {
		t.Fatalf("lines = %q\nwant %q", got, want)
	}
}

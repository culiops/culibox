package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/broker"
)

const codesPath = "/api/login-codes"

// noThrottle makes a failed login in this test wait the least it can.
func noThrottle(t *testing.T) {
	t.Helper()
	logins.reset()
	t.Cleanup(logins.reset)
}

// signInCode makes a code as the signed-in Settings page does.
func (g *statusRig) signInCode(t *testing.T) string {
	t.Helper()
	w := g.browser(t, "POST", codesPath)
	var v struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 {
		t.Fatalf("make a code: %d %v", w.Code, err)
	}
	return v.Code
}

// signIn posts what login.html posts for /login#token=<secret>, through the whole
// handler, and returns where it ends and whether a session cookie came back.
func (g *statusRig) signIn(secret string, opts ...func(*http.Request)) (to string, in bool, w *httptest.ResponseRecorder) {
	r := postForm("/login", url.Values{"password": {secret}})
	r.Host = host
	r.Header.Set("Origin", "http://"+host)
	r.Header.Set("Accept", "text/html")
	for _, o := range opts {
		o(r)
	}
	w = httptest.NewRecorder()
	g.s.Handler().ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		in = in || c.Name == auth.CookieName && c.Value != ""
	}
	return w.Header().Get("Location"), in, w
}

func TestLoginCodeSignsInOnce(t *testing.T) {
	noThrottle(t)
	g := newStatusRig(t)
	g.s.Password = "s3cret"
	w := g.browser(t, "POST", codesPath)
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("the reply with the code has Cache-Control %q", got)
	}
	code := g.signInCode(t)
	// The page of the other machine takes exactly this shape (serversmodel.js).
	if !regexp.MustCompile(`^cbl_[0-9A-Z]{26}$`).MatchString(code) {
		t.Fatal("the code has another shape")
	}
	if to, in, w := g.signIn(code); w.Code != 303 || to != "/" || !in {
		t.Fatalf("first use: %d to %q, cookie %v", w.Code, to, in)
	}
	if to, in, _ := g.signIn(code); to != "/login?e=link" || in {
		t.Fatalf("second use: to %q, cookie %v", to, in)
	}
	if to, in, _ := g.signIn("s3cret"); to != "/" || !in {
		t.Fatalf("the password: to %q, cookie %v", to, in)
	}
	want := []broker.CredEvent{
		{Action: "added", Kind: "login_code", Name: "server link", Actor: storeActor},
		{Action: "added", Kind: "login_code", Name: "server link", Actor: storeActor},
		{Action: "used", Kind: "login_code", Name: "server link", Actor: storeActor},
	}
	if len(g.rec.events) != 3 || g.rec.events[0] != want[0] || g.rec.events[1] != want[1] || g.rec.events[2] != want[2] {
		t.Errorf("audit = %+v", g.rec.events)
	}
	if b, _ := json.Marshal(g.rec.events); strings.Contains(string(b), code) {
		t.Error("an audit row holds the code")
	}
}

// A code opens /login and nothing else: it is no bearer token and no status key.
func TestLoginCodeOpensOnlyLogin(t *testing.T) {
	g := newStatusRig(t)
	issueCookie(t, g.s)
	code := g.signInCode(t)
	for _, p := range []string{"/api/sessions", "/api/meta", linksPath, statusPath} {
		if w := g.ask("GET", p, code); w.Code != 401 {
			t.Errorf("%s with a code: %d, want 401", p, w.Code)
		}
	}
}

func TestLoginCodeEnds(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(*testing.T, *statusRig)
	}{
		{"after ten minutes", func(_ *testing.T, g *statusRig) { g.s.loginCode.made = time.Now().Add(-loginCodeTTL) }},
		// The monotonic clock stands still while the machine sleeps, the one on the wall does not.
		{"after a night asleep", func(_ *testing.T, g *statusRig) { g.s.loginCode.wall = g.s.loginCode.wall.Add(-loginCodeTTL) }},
		{"when the clock was set back", func(_ *testing.T, g *statusRig) { g.s.loginCode.wall = g.s.loginCode.wall.Add(time.Hour) }},
		{"when a newer one is made", func(t *testing.T, g *statusRig) { g.signInCode(t) }},
		{"when a link is removed", func(t *testing.T, g *statusRig) {
			_, info, err := g.s.StatusKeys.Create("link")
			if err != nil {
				t.Fatal(err)
			}
			if w := g.browser(t, "DELETE", linksPath+"/"+info.ID); w.Code != 204 {
				t.Fatalf("remove: %d", w.Code)
			}
		}},
		{"when a link is removed that is gone already", func(t *testing.T, g *statusRig) {
			if w := g.browser(t, "DELETE", linksPath+"/nope"); w.Code != 404 {
				t.Fatalf("remove: %d", w.Code)
			}
		}},
		{"when a link is removed, also when that fails", func(t *testing.T, g *statusRig) {
			_, info, err := g.s.StatusKeys.Create("link")
			if err != nil {
				t.Fatal(err)
			}
			g.rec.err = errors.New("disk full")
			if w := g.browser(t, "DELETE", linksPath+"/"+info.ID); w.Code != 500 {
				t.Fatalf("remove: %d", w.Code)
			}
			g.rec.err = nil
		}},
	} {
		noThrottle(t)
		g := newStatusRig(t)
		code := g.signInCode(t)
		if !g.s.loginCode.live() || loginCodeTTL != 10*time.Minute {
			t.Fatalf("%s: a new code is dead, or lives %v", c.name, loginCodeTTL)
		}
		c.end(t, g)
		if to, in, _ := g.signIn(code); to != "/login?e=link" || in {
			t.Errorf("%s: to %q, cookie %v", c.name, to, in)
		}
	}
}

// Two tabs, or a stranger with the same link, at the same moment: one gets in.
func TestLoginCodeUsedAtOnce(t *testing.T) {
	noThrottle(t)
	g := newStatusRig(t)
	code := g.signInCode(t)
	const n = 4
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := 0
	for range n {
		wg.Go(func() {
			if g.s.useLoginCode(code) {
				mu.Lock()
				got++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if got != 1 {
		t.Fatalf("%d of %d got in", got, n)
	}
}

// A second click while the first one signed this browser in is no error.
func TestLoginCodeDeadInASignedInBrowser(t *testing.T) {
	noThrottle(t)
	g := newStatusRig(t)
	ck := issueCookie(t, g.s)
	if to, _, _ := g.signIn("cbl_"+strings.Repeat("A", 26), func(r *http.Request) { r.AddCookie(ck) }); to != "/" {
		t.Errorf("a dead code with a session: to %q", to)
	}
	// A cookie this server did not sign is no session: the browser is told, and the guess counts.
	bad := *ck
	bad.Value += "x"
	if to, in, _ := g.signIn("cbl_"+strings.Repeat("A", 26), func(r *http.Request) { r.AddCookie(&bad) }); to != "/login?e=link" || in {
		t.Errorf("a dead code with a forged session: to %q, cookie %v", to, in)
	}
	if logins.failures != 1 {
		t.Errorf("a dead code without a session counts %d failures, want 1", logins.failures)
	}
	// Only a code: a wrong password is still a wrong password.
	if to, _, _ := g.signIn("nope", func(r *http.Request) { r.AddCookie(ck) }); to != "/login?e=1" {
		t.Errorf("a wrong password with a session: to %q", to)
	}
}

// No code is live at first, so nothing matches the zero value.
func TestLoginCodeNoneMade(t *testing.T) {
	noThrottle(t)
	g := newStatusRig(t)
	issueCookie(t, g.s)
	for _, s := range []string{"cbl_", "cbl_" + strings.Repeat("A", 26)} {
		if to, in, _ := g.signIn(s); to != "/login?e=link" || in {
			t.Errorf("%q: to %q, cookie %v", s, to, in)
		}
	}
}

func TestLoginCodeBrowserOnly(t *testing.T) {
	g := newStatusRig(t)
	ck := issueCookie(t, g.s)
	device, _, _ := g.s.Tokens.Create("cli")
	for name, w := range map[string]*httptest.ResponseRecorder{
		"a device token":    g.ask("POST", codesPath, device),
		"another origin":    g.ask("POST", codesPath, "", func(r *http.Request) { r.AddCookie(ck); r.Header.Set("Origin", "https://a.example.com") }),
		"without an Origin": g.ask("POST", codesPath, "", func(r *http.Request) { r.AddCookie(ck) }),
	} {
		if w.Code != 403 {
			t.Errorf("%s: %d, want 403", name, w.Code)
		}
	}
	if w := g.ask("POST", codesPath, ""); w.Code != 401 {
		t.Errorf("not signed in: %d", w.Code)
	}
	if w := g.browser(t, "GET", codesPath); w.Code != 405 {
		t.Errorf("GET: %d", w.Code)
	}
	if len(g.rec.events) != 0 || !g.s.loginCode.made.IsZero() {
		t.Error("a refused request made a code")
	}
	code := g.signInCode(t)
	if _, in, w := g.signIn(code, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }); w.Code != 403 || in {
		t.Errorf("a login posted by another site: %d, cookie %v", w.Code, in)
	}
}

// Without its audit row a code is not made, and a sign-in does not happen.
func TestLoginCodeNeedsItsAuditRow(t *testing.T) {
	noThrottle(t)
	g := newStatusRig(t)
	code := g.signInCode(t)
	g.rec.err = errors.New("disk full: /srv/audit.db")
	if to, in, _ := g.signIn(code); to != "/login?e=link" || in {
		t.Errorf("use: to %q, cookie %v", to, in)
	}
	w := g.browser(t, "POST", codesPath)
	if w.Code != 500 || strings.Contains(w.Body.String(), "cbl_") || strings.Contains(w.Body.String(), "/srv") {
		t.Errorf("make: %d %s", w.Code, w.Body)
	}
}

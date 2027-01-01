package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// Every answer says that no page may show it in a frame: with and without a
// login, pages, files, API answers and refusals alike. These are samples through
// the whole handler: they catch the wrapper gone or moved inside the Host check,
// not a later handler that takes the headers off again.
func TestNoAnswerCanBeFramed(t *testing.T) {
	s, _ := routedServer(t)
	s.Home = t.TempDir()
	pdf, svg := filepath.Join(s.Home, "a.pdf"), filepath.Join(s.Home, "a.svg")
	for _, p := range []string{pdf, svg} {
		if err := os.WriteFile(p, []byte("<svg/>"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ck := issueCookie(t, s)
	h := s.Handler()
	const page = "frame-ancestors 'none'"
	for _, c := range []struct {
		name, method, target, host string
		signedIn                   bool
		code                       int
		csp                        string
	}{
		{"login page", "GET", "/login", "", false, 200, page},
		{"page without a login", "GET", "/", "", false, 303, page},
		{"API without a login", "GET", "/api/sessions", "", false, 401, page},
		{"the page", "GET", "/", "", true, 200, page},
		{"a script", "GET", "/app.js", "", true, 200, page},
		{"the manifest", "GET", "/manifest.webmanifest", "", false, 200, page},
		{"no such page", "GET", "/no-such-page", "", true, 404, page},
		{"a write from another site", "POST", "/api/sessions", "", true, 403, page},
		{"an unknown Host", "GET", "/login", "evil.example", false, 403, page},
		// These two set a policy of their own, which replaces the page's: the other
		// header still holds for them.
		{"a PDF", "GET", "/api/fs/read?raw=1&path=" + url.QueryEscape(pdf), "", true, 200, "sandbox"},
		{"an image", "GET", "/api/fs/read?path=" + url.QueryEscape(svg), "", true, 200, "sandbox"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, c.target, nil)
			if c.host != "" {
				r.Host = c.host
			}
			if c.signedIn {
				r.AddCookie(ck)
			}
			if c.code == http.StatusSeeOther {
				r.Header.Set("Accept", "text/html") // a browser opening the page
			}
			if c.method != "GET" {
				r.Header.Set("Origin", "http://other.example")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.code {
				t.Fatalf("code = %d, want %d (%s)", w.Code, c.code, w.Body)
			}
			if got := w.Header().Values("X-Frame-Options"); len(got) != 1 || got[0] != "DENY" {
				t.Errorf("X-Frame-Options = %q, want DENY once", got)
			}
			if got := w.Header().Values("Content-Security-Policy"); len(got) != 1 || got[0] != c.csp {
				t.Errorf("Content-Security-Policy = %q, want %q once", got, c.csp)
			}
		})
	}
}

// A handler that fails half way still has the headers: they are set before it runs.
func TestNoFramingIsSetBeforeTheHandlerRuns(t *testing.T) {
	seen := ""
	h := noFraming(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { seen = w.Header().Get("X-Frame-Options") }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if seen != "DENY" {
		t.Fatalf("the handler saw X-Frame-Options = %q, want DENY", seen)
	}
}

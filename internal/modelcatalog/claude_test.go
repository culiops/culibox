package modelcatalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "tok-TEST"

func okToken() (string, string) { return testToken, "" }

func modelsChecker(base string, client *http.Client) Checker {
	return Checker{Client: client, ModelsBaseURL: base, Token: okToken, Now: func() time.Time { return t0 }}
}

// prevModels is a last good list: it must survive every failure unchanged.
func prevModels() Models {
	return Models{
		CheckedAt: t0.Add(-30 * time.Hour), State: ClassOK,
		Models: []Model{{ID: "claude-prev-1", Label: "Prev", Created: t0.Add(-100 * time.Hour)}},
	}
}

func sameModels(a, b []Model) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func page(models string, more bool, last string) string {
	return fmt.Sprintf(`{"data":[%s],"has_more":%t,"first_id":"x","last_id":%q}`, models, more, last)
}

func TestCheckModelsOK(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	srv := newPageServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("after_id") == "" {
			fmt.Fprint(w, page(`{"id":"claude-old-1","display_name":"Old One","created_at":"2026-01-01T00:00:00Z","max_tokens":9,"capabilities":{"x":1}},
				{"id":"Bad Id","display_name":"Bad","created_at":"2026-12-01T00:00:00Z"}`, true, "Bad Id"))
			return
		}
		fmt.Fprint(w, page(`{"id":"claude-new-2","display_name":"New Two","created_at":"2026-11-01T00:00:00Z"},
			{"id":"claude-mid-3","display_name":"Mid Three","created_at":"2026-06-01T00:00:00Z"}`, false, "claude-mid-3"))
	})
	got := modelsChecker(srv.URL, srv.Client()).CheckModels(context.Background(), Models{})
	if got.State != ClassOK || !got.CheckedAt.Equal(t0) {
		t.Fatalf("state %q at %v", got.State, got.CheckedAt)
	}
	var ids []string
	for _, m := range got.Models {
		ids = append(ids, m.ID)
	}
	if want := "claude-new-2,claude-mid-3,claude-old-1"; strings.Join(ids, ",") != want {
		t.Fatalf("ids %v, want newest first without the bad id: %s", ids, want)
	}
	if m := got.Models[0]; m.Label != "New Two" || !m.Created.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("first model %+v", m)
	}
	if n := srv.count.Load(); n != 2 {
		t.Fatalf("%d requests, want 2 pages", n)
	}
	for _, h := range srv.headers {
		if h.Get("Authorization") != "Bearer "+testToken || h.Get("anthropic-version") != "2023-06-01" {
			t.Errorf("headers %v", h)
		}
		if h.Get("Cookie") != "" {
			t.Errorf("cookie sent")
		}
	}
	if queries[0] != "limit=100" || queries[1] != "after_id=Bad+Id&limit=100" {
		t.Errorf("queries %q", queries)
	}
	// Only id, display_name and created_at are kept.
	b, _ := json.Marshal(got)
	for _, banned := range []string{"max_tokens", "capabilities", "first_id", "last_id"} {
		if strings.Contains(string(b), banned) {
			t.Errorf("the stored section carries %q: %s", banned, b)
		}
	}
}

// A client with a jar never sends a cookie with the token.
func TestCheckModelsIgnoresClientJar(t *testing.T) {
	srv := newPageServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, page(`{"id":"claude-a","display_name":"A","created_at":"2026-01-01T00:00:00Z"}`, false, "claude-a"))
	})
	cl := srv.Client()
	cl.Jar = cookieJarOf(t, srv.URL)
	if got := modelsChecker(srv.URL, cl).CheckModels(context.Background(), Models{}); got.State != ClassOK {
		t.Fatalf("state %q", got.State)
	}
	if v := srv.headers[0].Get("Cookie"); v != "" {
		t.Errorf("cookie %q", v)
	}
}

// leakProbe is every failure shape; each must give the stated class, keep prev's
// list, and carry the token nowhere.
func failureCases(t *testing.T) []struct {
	name, want string
	k          Checker
	extra      func(t *testing.T)
} {
	t.Helper()
	status := func(code int, body string) Checker {
		srv := newPageServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code); fmt.Fprint(w, body) })
		return modelsChecker(srv.URL, srv.Client())
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()

	// A redirect target that must see nothing.
	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { targetHits++ }))
	t.Cleanup(target.Close)
	redirSrv := newPageServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/models", http.StatusFound)
	})

	// Always more pages: the sixth is never asked.
	endless := newPageServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, page(`{"id":"claude-x","display_name":"X","created_at":"2026-01-01T00:00:00Z"}`, true, fmt.Sprintf("claude-x%d", time.Now().UnixNano())))
	})

	// A transport whose error text repeats the token and an address.
	leaky := &http.Client{Transport: roundTripFn(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("dial " + r.URL.Host + " with " + r.Header.Get("Authorization"))
	})}

	huge := newPageServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"claude-a","display_name":"`+strings.Repeat("a", maxModelsBody)+`"}],"has_more":false}`)
	})

	return []struct {
		name, want string
		k          Checker
		extra      func(t *testing.T)
	}{
		{"401", ClassRefused, status(401, "nope "+testToken), nil},
		{"403", ClassRefused, status(403, "nope"), nil},
		{"500", ClassBadAnswer, status(500, "boom"), nil},
		{"429", ClassBadAnswer, status(429, "slow down"), nil},
		{"not json", ClassBadAnswer, status(200, "<html>captive portal</html>"), nil},
		{"empty body", ClassBadAnswer, status(200, ""), nil},
		{"json but no list", ClassBadAnswer, status(200, `{"data":[],"has_more":false}`), nil},
		{"only bad ids", ClassBadAnswer, status(200, page(`{"id":"-flag"},{"id":"A B"}`, false, "")), nil},
		{"has_more without last_id", ClassBadAnswer, status(200, page(`{"id":"claude-a"}`, true, "")), nil},
		{"over the body cap", ClassBadAnswer, modelsChecker(huge.URL, huge.Client()), nil},
		{"refused connection", ClassUnreachable, modelsChecker(closedURL, nil), nil},
		{"error text repeats the token", ClassUnreachable, modelsChecker("http://models.invalid", leaky), nil},
		{"redirect", ClassBadAnswer, modelsChecker(redirSrv.URL, redirSrv.Client()), func(t *testing.T) {
			if targetHits != 0 {
				t.Errorf("the redirect target got %d request(s)", targetHits)
			}
		}},
		{"sixth page", ClassBadAnswer, modelsChecker(endless.URL, endless.Client()), func(t *testing.T) {
			if n := endless.count.Load(); n != 5 {
				t.Errorf("%d requests, want 5 (a sixth is never asked)", n)
			}
		}},
	}
}

type roundTripFn func(*http.Request) (*http.Response, error)

func (f roundTripFn) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckModelsFailures(t *testing.T) {
	prev := prevModels()
	for _, tc := range failureCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.k.CheckModels(context.Background(), prev)
			if got.State != tc.want {
				t.Fatalf("state %q, want %q", got.State, tc.want)
			}
			if !sameModels(got.Models, prev.Models) {
				t.Errorf("the last good list changed: %+v", got.Models)
			}
			if !got.CheckedAt.Equal(t0) {
				t.Errorf("CheckedAt %v", got.CheckedAt)
			}
			if tc.extra != nil {
				tc.extra(t)
			}
		})
	}
}

func TestCheckModelsNoToken(t *testing.T) {
	srv := newPageServer(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, page(`{"id":"claude-a"}`, false, "")) })
	prev := prevModels()
	for _, class := range []string{ClassNoAccountToken, ClassStoreLocked} {
		k := modelsChecker(srv.URL, srv.Client())
		k.Token = func() (string, string) { return "", class }
		got := k.CheckModels(context.Background(), prev)
		if got.State != class || !sameModels(got.Models, prev.Models) {
			t.Errorf("%s: %+v", class, got)
		}
	}
	// A nil Token, an empty token with no class, and a class we do not know.
	for name, tok := range map[string]func() (string, string){
		"nil":       nil,
		"empty":     func() (string, string) { return "", "" },
		"odd class": func() (string, string) { return "", "weird" },
	} {
		k := modelsChecker(srv.URL, srv.Client())
		k.Token = tok
		if got := k.CheckModels(context.Background(), prev); got.State != ClassNoAccountToken {
			t.Errorf("%s: state %q", name, got.State)
		}
	}
	if n := srv.count.Load(); n != 0 {
		t.Fatalf("%d requests with no token", n)
	}
}

func TestCheckModelsTimeout(t *testing.T) {
	srv := newPageServer(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	k := modelsChecker(srv.URL, srv.Client())
	k.timeout = 50 * time.Millisecond
	if got := k.CheckModels(context.Background(), Models{}); got.State != ClassUnreachable {
		t.Fatalf("state %q", got.State)
	}
}

// The token is in no returned value, no saved cache file and no log line, after
// every failure case.
func TestTokenNeverLeaks(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()

	cases := failureCases(t)
	cases = append(cases, struct {
		name, want string
		k          Checker
		extra      func(t *testing.T)
	}{"ok", ClassOK, func() Checker {
		srv := newPageServer(t, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, page(`{"id":"claude-a","display_name":"A","created_at":"2026-01-01T00:00:00Z"}`, false, "claude-a"))
		})
		return modelsChecker(srv.URL, srv.Client())
	}(), nil})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			got := tc.k.CheckModels(context.Background(), prevModels())
			if b, _ := json.Marshal(got); strings.Contains(string(b), testToken) {
				t.Fatalf("the returned section carries the token: %s", b)
			}
			if strings.Contains(fmt.Sprintf("%+v %#v", got, got), testToken) {
				t.Fatal("the token is in a formatted value")
			}
			if err := SaveCache(dir, &Cache{Version: cacheVersion, Models: got}); err != nil {
				t.Fatal(err)
			}
			for _, f := range readAll(t, dir) {
				if strings.Contains(f, testToken) {
					t.Fatalf("the cache file carries the token: %s", f)
				}
			}
			// And through the whole run, with the switch on.
			k := tc.k
			k.PricePageURL = closedURL // unreachable: prices fail too, quietly
			dir2 := t.TempDir()
			if _, _, err := RunIfDue(context.Background(), k, dir2, true); err != nil {
				t.Fatal(err)
			}
			for _, f := range readAll(t, dir2) {
				if strings.Contains(f, testToken) {
					t.Fatalf("the cache file from a run carries the token: %s", f)
				}
			}
		})
	}
	if strings.Contains(logs.String(), testToken) {
		t.Fatalf("a log line carries the token: %s", logs.String())
	}
}

func readAll(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

type fakeCameHome struct {
	mu       sync.Mutex
	view     CameHomeView
	err      error
	listed   []string
	brought  [][2]string
	bringErr error
}

func (f *fakeCameHome) Branches(_ context.Context, profile string) (CameHomeView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed = append(f.listed, profile)
	return f.view, f.err
}

func (f *fakeCameHome) BringHome(profile, actor string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.brought = append(f.brought, [2]string{profile, actor})
	return f.bringErr
}

func cameHomeSrv(svc CameHomeService) *Server {
	pm := NewProfileManager([]config.AgentConfig{{Name: "cl", Bin: "claude"}, {Name: "branches", Bin: "claude"}},
		nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	s := &Server{Profiles: pm}
	if svc != nil {
		s.CameHome = svc
	}
	return s
}

func TestCameHomeBranchesNeedsTheBrowserSession(t *testing.T) {
	f := &fakeCameHome{view: CameHomeView{Repo: "/r", Base: "main"}}
	s := cameHomeSrv(f)
	path := "/api/profiles/cl/branches"

	// A bearer token never reaches host git through this route.
	if w := do(s.handleProfile, storeReq("GET", path, "", "", credBearer)); w.Code != 403 {
		t.Fatalf("bearer: %d %s", w.Code, w.Body)
	}
	// A cookie from another site is refused too.
	if w := do(s.handleProfile, storeReq("GET", path, "", "https://evil.example", credCookie)); w.Code != 403 {
		t.Fatalf("cross-origin cookie: %d %s", w.Code, w.Body)
	}
	if len(f.listed) != 0 {
		t.Fatalf("a refused request still listed: %v", f.listed)
	}

	w := do(s.handleProfile, storeReq("GET", path, "", "http://"+host, credCookie))
	if w.Code != 200 {
		t.Fatalf("cookie: %d %s", w.Code, w.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["branches"]) != "[]" || string(raw["on_base"]) != "[]" {
		t.Fatalf("branches/on_base must be [] not null: %s", w.Body)
	}
	if string(raw["repo"]) != `"/r"` || string(raw["base"]) != `"main"` {
		t.Fatalf("view not passed through: %s", w.Body)
	}
	if len(f.listed) != 1 || f.listed[0] != "cl" {
		t.Fatalf("listed %v", f.listed)
	}

	// Cut and Skipped reach the page, so it can say the list is incomplete.
	f.view = CameHomeView{Repo: "/r", Base: "main", Cut: true, Skipped: 2,
		Branches: []CameHomeBranch{{Branch: "feat", Ahead: 3, Review: "git log"}}}
	w = do(s.handleProfile, storeReq("GET", path, "", "", credCookie))
	var got CameHomeView
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatalf("%d %v %s", w.Code, err, w.Body)
	}
	if !got.Cut || got.Skipped != 2 || len(got.Branches) != 1 || got.Branches[0].Ahead != 3 {
		t.Fatalf("got %+v", got)
	}
}

func TestCameHomeBringHomeIsBrowserOnlyAndPostOnly(t *testing.T) {
	f := &fakeCameHome{}
	s := cameHomeSrv(f)
	path := "/api/profiles/cl/bring-home"

	w := do(s.handleProfile, storeReq("GET", path, "", "http://"+host, credCookie))
	if w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Fatalf("GET: %d allow %q", w.Code, w.Header().Get("Allow"))
	}
	// The strict check: a cookie without an Origin is not enough for a POST.
	if w := do(s.handleProfile, storeReq("POST", path, "", "", credCookie)); w.Code != 403 {
		t.Fatalf("cookie without Origin: %d %s", w.Code, w.Body)
	}
	if w := do(s.handleProfile, storeReq("POST", path, "", "http://"+host, credBearer)); w.Code != 403 {
		t.Fatalf("bearer: %d %s", w.Code, w.Body)
	}
	if len(f.brought) != 0 {
		t.Fatalf("a refused request started a return: %v", f.brought)
	}

	w = do(s.handleProfile, storeReq("POST", path, "", "http://"+host, credCookie))
	if w.Code != 202 || strings.TrimSpace(w.Body.String()) != `{"started":true}` {
		t.Fatalf("POST: %d %s", w.Code, w.Body)
	}
	if len(f.brought) != 1 || f.brought[0] != [2]string{"cl", "web"} {
		t.Fatalf("service saw %v, want [cl web]", f.brought)
	}
}

func TestCameHomeErrorsMapToStatuses(t *testing.T) {
	origin := "http://" + host
	for _, c := range []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{"not a clone", ErrCameHomeNotClone, 409, ErrCameHomeNotClone.Error()},
		{"no copy", ErrCameHomeNoCopy, 409, ErrCameHomeNoCopy.Error()},
		{"busy", fmt.Errorf("wrapped: %w", ErrCameHomeBusy), 409, ErrCameHomeBusy.Error()},
		{"unavailable", &CameHomeUnavailable{Reason: "no containment layer"}, 503, "no containment layer"},
		{"other", errors.New("secret detail /home/u/x"), 500, ""},
	} {
		f := &fakeCameHome{err: c.err, bringErr: c.err}
		s := cameHomeSrv(f)
		for _, req := range []*http.Request{
			storeReq("GET", "/api/profiles/cl/branches", "", origin, credCookie),
			storeReq("POST", "/api/profiles/cl/bring-home", "", origin, credCookie),
		} {
			w := do(s.handleProfile, req)
			if w.Code != c.code {
				t.Fatalf("%s %s: %d %s, want %d", c.name, req.URL.Path, w.Code, w.Body, c.code)
			}
			if c.msg != "" && !strings.Contains(w.Body.String(), c.msg) {
				t.Fatalf("%s %s: body %s lacks %q", c.name, req.URL.Path, w.Body, c.msg)
			}
			if c.code == 500 && strings.Contains(w.Body.String(), "secret detail") {
				t.Fatalf("%s: the error text leaked: %s", c.name, w.Body)
			}
		}
	}

	s := cameHomeSrv(&fakeCameHome{})
	for _, req := range []*http.Request{
		storeReq("GET", "/api/profiles/nope/branches", "", origin, credCookie),
		storeReq("POST", "/api/profiles/nope/bring-home", "", origin, credCookie),
	} {
		if w := do(s.handleProfile, req); w.Code != 404 || !strings.Contains(w.Body.String(), "no such profile") {
			t.Fatalf("unknown profile %s: %d %s", req.URL.Path, w.Code, w.Body)
		}
	}
	s = cameHomeSrv(nil)
	for _, req := range []*http.Request{
		storeReq("GET", "/api/profiles/cl/branches", "", origin, credCookie),
		storeReq("POST", "/api/profiles/cl/bring-home", "", origin, credCookie),
	} {
		if w := do(s.handleProfile, req); w.Code != 404 {
			t.Fatalf("nil service %s: %d %s", req.URL.Path, w.Code, w.Body)
		}
	}
}

func TestCameHomeRouteDoesNotShadowProfileNames(t *testing.T) {
	f := &fakeCameHome{}
	s := cameHomeSrv(f)
	// A profile that is itself called "branches" (or "bring-home") is still a profile.
	w := do(s.handleProfile, storeReq("GET", "/api/profiles/branches", "", "", credBearer))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"branches"`) {
		t.Fatalf("profile GET: %d %s", w.Code, w.Body)
	}
	if len(f.listed) != 0 {
		t.Fatalf("the profile GET reached the came-home service: %v", f.listed)
	}
	for _, p := range []string{"branches", "bring-home", "cl/branch", "cl/branches/x", "/branches"} {
		if _, _, ok := cameHomeRoute(p); ok {
			t.Errorf("cameHomeRoute(%q) matched", p)
		}
	}
	if b, sub, ok := cameHomeRoute("branches/bring-home"); !ok || b != "branches" || sub != "bring-home" {
		t.Errorf("a profile named branches has the route branches/bring-home, got %q %q %v", b, sub, ok)
	}
}

func TestCameHomeLastIsOnTheWireOnlyWhenThereIsOne(t *testing.T) {
	f := &fakeCameHome{view: CameHomeView{Repo: "/r", Base: "main"}}
	s := cameHomeSrv(f)
	get := func() map[string]json.RawMessage {
		t.Helper()
		w := do(s.handleProfile, storeReq("GET", "/api/profiles/cl/branches", "", "", credCookie))
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || w.Code != 200 {
			t.Fatalf("%d %v %s", w.Code, err, w.Body)
		}
		return raw
	}
	if _, ok := get()["last"]; ok {
		t.Fatal("last present with no failed return")
	}
	f.view.Last = &CameHomeLast{At: "2026-11-28T10:00:00Z", Skipped: "in-use"}
	if got := string(get()["last"]); got != `{"at":"2026-11-28T10:00:00Z","skipped":"in-use"}` {
		t.Fatalf("last = %s", got)
	}
}

func TestCameHomeViewOnBaseNeverNull(t *testing.T) {
	f := &fakeCameHome{view: CameHomeView{Repo: "/r", Base: "main"}}
	s := cameHomeSrv(f)
	get := func() map[string]json.RawMessage {
		t.Helper()
		w := do(s.handleProfile, storeReq("GET", "/api/profiles/cl/branches", "", "", credCookie))
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || w.Code != 200 {
			t.Fatalf("%d %v %s", w.Code, err, w.Body)
		}
		return raw
	}
	raw := get()
	if got := string(raw["on_base"]); got != "[]" {
		t.Fatalf("on_base = %s, want []", got)
	}
	if got := string(raw["branches"]); got != "[]" {
		t.Fatalf("branches = %s, want []", got)
	}
	for _, gone := range []string{"merged", "prune", "on_base_cut", "unchecked", "too_large"} {
		if _, ok := raw[gone]; ok {
			t.Errorf("%q is on the wire for an empty view", gone)
		}
	}
	f.view.OnBase = []CameHomeOnBase{{Branch: "m", Tip: "abc", How: "merged", CheckedOut: true, Flagged: 2}}
	if got := string(get()["on_base"]); got != `[{"branch":"m","tip":"abc","how":"merged","checked_out":true,"flagged":2}]` {
		t.Fatalf("on_base = %s", got)
	}
}

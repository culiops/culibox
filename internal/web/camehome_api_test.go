package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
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
	// overrides is every BringHomeOverride call: profile, actor and override.
	overrides []cameHomeOverrideCall
	deleted   []CameHomeDelete
	delActor  string
	delRes    CameHomeDeleted
	delErr    error
	// discarded and back are the one-branch calls; oneErr is what both answer.
	discarded, back []CameHomeDelete
	oneActor        string
	oneErr          error
	counts          []CameHomeRepoCount
	counted         int
}

func (f *fakeCameHome) Counts(context.Context) ([]CameHomeRepoCount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counted++
	return f.counts, f.err
}

func (f *fakeCameHome) DiscardBranch(_ context.Context, _, actor string, b CameHomeDelete) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.discarded, f.oneActor = append(f.discarded, b), actor
	return f.oneErr
}

func (f *fakeCameHome) BringBack(_, actor string, b CameHomeDelete) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.back, f.oneActor = append(f.back, b), actor
	return f.oneErr
}

func (f *fakeCameHome) DeleteBranches(_ context.Context, _, actor string, want []CameHomeDelete) (CameHomeDeleted, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted, f.delActor = want, actor
	return f.delRes, f.delErr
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

type cameHomeOverrideCall struct {
	profile, actor string
	o              CameHomeOverride
}

func (f *fakeCameHome) BringHomeOverride(profile, actor string, o CameHomeOverride) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.overrides = append(f.overrides, cameHomeOverrideCall{profile, actor, o})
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
	for _, p := range []string{"branches", "bring-home", "delete-branches", "cl/branch", "cl/branches/x", "/branches"} {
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

func TestCameHomeDeleteRoute(t *testing.T) {
	origin := "http://" + host
	tip := strings.Repeat("a", 40)
	one := `{"branches":[{"branch":"x","tip":"` + tip + `"}]}`
	many := func(n int) string {
		var parts []string
		for i := 0; i < n; i++ {
			parts = append(parts, fmt.Sprintf(`{"branch":"b%d","tip":"%s"}`, i, tip))
		}
		return `{"branches":[` + strings.Join(parts, ",") + `]}`
	}
	for _, c := range []struct {
		name   string
		method string
		body   string
		origin string
		kind   credKind
		err    error
		code   int
	}{
		{"GET", "GET", "", origin, credCookie, nil, 405},
		{"bearer", "POST", one, origin, credBearer, nil, 403},
		{"cross-origin cookie", "POST", one, "https://evil.example", credCookie, nil, 403},
		{"cookie without Origin", "POST", one, "", credCookie, nil, 403},
		{"empty object", "POST", `{}`, origin, credCookie, nil, 400},
		{"empty list", "POST", `{"branches":[]}`, origin, credCookie, nil, 400},
		{"not json", "POST", `nope`, origin, credCookie, nil, 400},
		{"501 entries", "POST", many(501), origin, credCookie, nil, 400},
		{"bad name", "POST", `{"branches":[{"branch":"../main","tip":"` + tip + `"}]}`, origin, credCookie, nil, 400},
		{"name starting with a dash", "POST", `{"branches":[{"branch":"-x","tip":"` + tip + `"}]}`, origin, credCookie, nil, 400},
		{"bad tip", "POST", `{"branches":[{"branch":"x","tip":"HEAD"}]}`, origin, credCookie, nil, 400},
		{"upper-case tip", "POST", `{"branches":[{"branch":"x","tip":"` + strings.Repeat("A", 40) + `"}]}`, origin, credCookie, nil, 400},
		{"short tip", "POST", `{"branches":[{"branch":"x","tip":"abc123"}]}`, origin, credCookie, nil, 400},
		{"unknown field", "POST", `{"branches":[{"branch":"x","tip":"` + tip + `","force":true}]}`, origin, credCookie, nil, 400},
		{"unknown top field", "POST", `{"branches":[{"branch":"x","tip":"` + tip + `"}],"all":true}`, origin, credCookie, nil, 400},
		{"trailing data", "POST", one + one, origin, credCookie, nil, 400},
		{"too large", "POST", `{"branches":` + strings.Repeat(" ", 300<<10) + `[{"branch":"x","tip":"` + tip + `"}]}`, origin, credCookie, nil, 400},
		{"big but under the limit", "POST", `{"branches":` + strings.Repeat(" ", 200<<10) + `[{"branch":"x","tip":"` + tip + `"}]}`, origin, credCookie, nil, 200},
		{"duplicate with another tip", "POST", `{"branches":[{"branch":"x","tip":"` + tip + `"},{"branch":"x","tip":"` + strings.Repeat("b", 40) + `"}]}`, origin, credCookie, nil, 400},
		{"duplicate with the same tip", "POST", `{"branches":[{"branch":"x","tip":"` + tip + `"},{"branch":"x","tip":"` + tip + `"}]}`, origin, credCookie, nil, 200},
		{"unreadable records", "POST", one, origin, credCookie, &CameHomeUnavailable{Reason: "could not read this project's review records; nothing was deleted"}, 503},
		{"ok", "POST", one, origin, credCookie, nil, 200},
		{"ok 500", "POST", many(500), origin, credCookie, nil, 200},
		{"ok sha-256", "POST", `{"branches":[{"branch":"x","tip":"` + strings.Repeat("b", 64) + `"}]}`, origin, credCookie, nil, 200},
		{"moved", "POST", one, origin, credCookie, ErrCameHomeMoved, 409},
		{"busy", "POST", one, origin, credCookie, fmt.Errorf("w: %w", ErrCameHomeBusy), 409},
		{"audit", "POST", one, origin, credCookie, fmt.Errorf("%w: disk full /secret", ErrCameHomeAudit), 500},
		{"other", "POST", one, origin, credCookie, errors.New("secret detail"), 500},
	} {
		f := &fakeCameHome{delErr: c.err, delRes: CameHomeDeleted{Deleted: []string{"x"}}}
		s := cameHomeSrv(f)
		w := do(s.handleProfile, storeReq(c.method, "/api/profiles/cl/delete-branches", c.body, c.origin, c.kind))
		if w.Code != c.code {
			t.Fatalf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.code)
		}
		if (c.code == 400 || c.code == 403 || c.code == 405) && f.deleted != nil {
			t.Fatalf("%s: a refused request reached the service: %v", c.name, f.deleted)
		}
		if strings.Contains(w.Body.String(), "secret") {
			t.Fatalf("%s: error text leaked: %s", c.name, w.Body)
		}
		if c.name == "GET" && w.Header().Get("Allow") != "POST" {
			t.Fatalf("Allow = %q", w.Header().Get("Allow"))
		}
		if c.name == "audit" && !strings.Contains(w.Body.String(), "nothing was deleted") {
			t.Fatalf("audit body %s", w.Body)
		}
		if c.name == "ok" {
			if strings.TrimSpace(w.Body.String()) != `{"deleted":["x"],"kept":[]}` {
				t.Fatalf("ok body %s", w.Body)
			}
			if len(f.deleted) != 1 || f.deleted[0] != (CameHomeDelete{Branch: "x", Tip: tip}) || f.delActor != "web" {
				t.Fatalf("service saw %+v actor %q", f.deleted, f.delActor)
			}
		}
		if c.name == "duplicate with the same tip" && len(f.deleted) != 1 {
			t.Fatalf("service saw %d entries for one name", len(f.deleted))
		}
		if c.name == "unreadable records" && !strings.Contains(w.Body.String(), "review records") {
			t.Fatalf("body %s", w.Body)
		}
		if c.name == "ok 500" && len(f.deleted) != 500 {
			t.Fatalf("service saw %d", len(f.deleted))
		}
	}
	// An empty answer is [] on the wire, never null.
	f := &fakeCameHome{}
	w := do(cameHomeSrv(f).handleProfile, storeReq("POST", "/api/profiles/cl/delete-branches", one, origin, credCookie))
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"deleted":[],"kept":[]}` {
		t.Fatalf("empty answer: %d %s", w.Code, w.Body)
	}
	// Unknown profile and no service.
	if w := do(cameHomeSrv(&fakeCameHome{}).handleProfile, storeReq("POST", "/api/profiles/nope/delete-branches", one, origin, credCookie)); w.Code != 404 {
		t.Fatalf("unknown profile: %d", w.Code)
	}
	if w := do(cameHomeSrv(nil).handleProfile, storeReq("POST", "/api/profiles/cl/delete-branches", one, origin, credCookie)); w.Code != 404 {
		t.Fatalf("nil service: %d", w.Code)
	}
}

// A bring-home body names one branch and one override word, and nothing else:
// anything another shape, a word not on the list, a name ValidBranch refuses or
// a body over 4 KiB is a 400 before the service runs. No body is today's
// fast-forward bring-home.
func TestCameHomeBringHomeOverrideBody(t *testing.T) {
	origin := "http://" + host
	path := "/api/profiles/cl/bring-home"
	for _, c := range []struct {
		body string
		want CameHomeOverride
	}{
		{`{"branch":"feat/x","override":"overwrite"}`, CameHomeOverride{Branch: "feat/x", Override: CameHomeOverwrite}},
		{`{"override":"old-history","branch":"fix-1"}`, CameHomeOverride{Branch: "fix-1", Override: CameHomeOldHistory}},
	} {
		f := &fakeCameHome{}
		w := do(cameHomeSrv(f).handleProfile, storeReq("POST", path, c.body, origin, credCookie))
		if w.Code != 202 || strings.TrimSpace(w.Body.String()) != `{"started":true}` {
			t.Fatalf("%s: %d %s", c.body, w.Code, w.Body)
		}
		if len(f.brought) != 0 || len(f.overrides) != 1 || f.overrides[0] != (cameHomeOverrideCall{"cl", "web", c.want}) {
			t.Fatalf("%s: plain %v, overrides %+v; want one override %+v", c.body, f.brought, f.overrides, c.want)
		}
	}
	for _, body := range []string{"", " \n"} {
		f := &fakeCameHome{}
		if w := do(cameHomeSrv(f).handleProfile, storeReq("POST", path, body, origin, credCookie)); w.Code != 202 {
			t.Fatalf("empty body %q: %d %s", body, w.Code, w.Body)
		}
		if len(f.brought) != 1 || len(f.overrides) != 0 {
			t.Fatalf("empty body %q: plain %v, overrides %+v; want the plain bring-home", body, f.brought, f.overrides)
		}
	}
	for _, body := range []string{
		`[`,
		`null`,
		`{}`,
		`[]`,
		`{"branch":"x"}`,
		`{"override":"overwrite"}`,
		`{"branch":"","override":"overwrite"}`,
		`{"branch":"x","override":""}`,
		`{"branch":"x","override":"force"}`,
		`{"branch":"x","override":"Overwrite"}`,
		`{"branch":"x","override":"overwrite,old-history"}`,
		`{"branch":"-x","override":"overwrite"}`,
		`{"branch":"a..b","override":"overwrite"}`,
		`{"branch":"x y","override":"overwrite"}`,
		`{"branch":"x\u0000","override":"overwrite"}`,
		`{"branch":"` + strings.Repeat("a", 201) + `","override":"overwrite"}`,
		`{"branch":["x"],"override":"overwrite"}`,
		`{"branch":"x","override":"overwrite","old":"` + strings.Repeat("0", 40) + `"}`,
		`{"branch":"x","override":"overwrite","tip":"abc"}`,
		`{"branch":"x","override":"overwrite"}{"branch":"y","override":"overwrite"}`,
		`{"branch":"x","override":"overwrite"} x`,
		`{"branch":"x","override":"overwrite","pad":"` + strings.Repeat("p", 5<<10) + `"}`,
		`{"branch":"x","override":"overwrite"}` + strings.Repeat(" ", 5<<10),
	} {
		f := &fakeCameHome{}
		w := do(cameHomeSrv(f).handleProfile, storeReq("POST", path, body, origin, credCookie))
		if w.Code != 400 {
			t.Errorf("%.60q: %d %s, want 400", body, w.Code, w.Body)
		}
		if len(f.brought) != 0 || len(f.overrides) != 0 {
			t.Errorf("%.60q: the service ran: plain %v, overrides %+v", body, f.brought, f.overrides)
		}
	}
	// The browser-session gate comes first, body or not.
	f := &fakeCameHome{}
	if w := do(cameHomeSrv(f).handleProfile, storeReq("POST", path, `{"branch":"x","override":"overwrite"}`, origin, credBearer)); w.Code != 403 {
		t.Fatalf("bearer: %d %s", w.Code, w.Body)
	}
	if len(f.overrides) != 0 {
		t.Fatalf("a bearer override reached the service: %+v", f.overrides)
	}
}

// The service says the row the page drew no longer holds: 409 with code
// "stale" and a sentence naming the branch, so the page reloads the profile.
// The other refusals answer as the plain bring-home's do.
func TestCameHomeBringHomeOverrideErrors(t *testing.T) {
	origin := "http://" + host
	path := "/api/profiles/cl/bring-home"
	for _, c := range []struct {
		name string
		err  error
		code int
		want map[string]string
	}{
		{"stale overwrite", &CameHomeStale{Branch: "feat/x", Override: CameHomeOverwrite}, 409,
			map[string]string{"code": "stale", "error": "box/feat/x is no longer diverged on the host; the list is up to date now"}},
		{"stale old history", &CameHomeStale{Branch: "fix", Override: CameHomeOldHistory}, 409,
			map[string]string{"code": "stale", "error": "box/fix is no longer a refused history that can be brought home anyway; the list is up to date now"}},
		{"busy", ErrCameHomeBusy, 409, map[string]string{"error": ErrCameHomeBusy.Error()}},
		{"unavailable", &CameHomeUnavailable{Reason: "no containment layer"}, 503, map[string]string{"error": "no containment layer"}},
		{"no audit store", errors.New("no audit store"), 500, map[string]string{"error": "bring home failed"}},
	} {
		f := &fakeCameHome{bringErr: c.err}
		body := `{"branch":"feat/x","override":"overwrite"}`
		w := do(cameHomeSrv(f).handleProfile, storeReq("POST", path, body, origin, credCookie))
		var got map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != c.code || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %d %s, want %d %v", c.name, w.Code, w.Body, c.code, c.want)
		}
	}
	// A stale answer from the plain bring-home is the same answer.
	f := &fakeCameHome{bringErr: &CameHomeStale{Branch: "x", Override: CameHomeOverwrite}}
	if w := do(cameHomeSrv(f).handleProfile, storeReq("POST", path, "", origin, credCookie)); w.Code != 409 || !strings.Contains(w.Body.String(), `"code":"stale"`) {
		t.Fatalf("plain: %d %s", w.Code, w.Body)
	}
}

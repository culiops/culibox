package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credtemplates"
	"github.com/culiops/culibox/internal/library"
)

// fakeLibrary is a LibraryService that records its calls. With st set, List
// and Remove go to that real store (so the audit hook runs); everything else
// answers from the fields.
type fakeLibrary struct {
	mu    sync.Mutex
	calls []string
	st    *library.Store

	entries []library.Entry
	loadErr error

	checkRes library.CheckResult
	checkErr error
	checkReq library.CheckRequest
	ctx      context.Context

	addRes   []library.Entry
	addErr   error
	addActor string
	addPick  library.AddPick
	addCtx   context.Context

	removeErr error
	// dropOnRemoveErr: Remove takes the entry out of entries and then answers
	// removeErr (the store's "index written, files not deleted").
	dropOnRemoveErr bool

	file       []byte
	fileErr    error
	filePath   string
	staged     []byte
	stagedErr  error
	stagedPath string
}

func (f *fakeLibrary) note(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeLibrary) List() []library.Entry {
	f.note("list")
	if f.st != nil {
		return f.st.List()
	}
	return f.entries
}

func (f *fakeLibrary) LoadErr() error {
	f.note("loaderr")
	if f.st != nil {
		return f.st.LoadErr()
	}
	return f.loadErr
}

func (f *fakeLibrary) Check(ctx context.Context, r library.CheckRequest) (library.CheckResult, error) {
	f.note("check " + r.Address)
	f.ctx, f.checkReq = ctx, r
	return f.checkRes, f.checkErr
}

func (f *fakeLibrary) Add(ctx context.Context, id string, p library.AddPick, actor string) ([]library.Entry, error) {
	f.note("add " + id)
	f.addCtx = ctx
	f.addActor, f.addPick = actor, p
	return f.addRes, f.addErr
}

func (f *fakeLibrary) Remove(k library.Kind, name, actor string) error {
	f.note("remove " + string(k) + "/" + name)
	if f.st != nil {
		return f.st.Remove(k, name, actor)
	}
	if f.dropOnRemoveErr {
		f.entries = slices.DeleteFunc(slices.Clone(f.entries), func(e library.Entry) bool { return e.Kind == k && e.Name == name })
	}
	return f.removeErr
}

func (f *fakeLibrary) File(k library.Kind, name, rel string) ([]byte, error) {
	f.note("file " + string(k) + "/" + name)
	f.filePath = rel
	return f.file, f.fileErr
}

func (f *fakeLibrary) StagedFile(ctx context.Context, id, rel string) ([]byte, error) {
	f.ctx = ctx
	f.note("staged " + id)
	f.stagedPath = rel
	return f.staged, f.stagedErr
}

func (f *fakeLibrary) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// libRig is a Server over a fake library, a real project manager and a
// recorder both the manager and the store's audit hook write to.
type libRig struct {
	s   *Server
	lib *fakeLibrary
	pm  *ProfileManager
	rec *fakeCredRec
	fs  *fakeStore
}

// quietLog keeps the server-side log lines of the error paths out of the test
// output.
func quietLog(t *testing.T) {
	t.Helper()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
}

func newLibRig(t *testing.T, seeds ...config.AgentConfig) *libRig {
	t.Helper()
	quietLog(t)
	fs := newFakeStore()
	pm := NewProfileManager(seeds, nil, config.RuntimeBox, nil, fs, func([]config.AgentConfig) {})
	rec := &fakeCredRec{}
	pm.SetAudit(rec)
	lib := &fakeLibrary{}
	return &libRig{s: &Server{Library: lib, Profiles: pm}, lib: lib, pm: pm, rec: rec, fs: fs}
}

// withStore backs the fake's List and Remove with a real store whose audit
// rows go to the rig's recorder, and adds one MCP entry per name.
func (g *libRig) withStore(t *testing.T, mcp ...string) {
	t.Helper()
	st, err := library.Open(t.TempDir(), LibraryAudit(g.rec), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range mcp {
		e := library.Entry{Name: n, Kind: library.KindMCP, Origin: library.OriginAdded,
			Source: library.Source{Type: "url", URL: "https://" + n + ".example.com/mcp"}, Needs: library.Needs{Hosts: []string{n + ".example.com"}}}
		if err := st.Add(e, "", "web"); err != nil {
			t.Fatal(err)
		}
	}
	g.lib.st = st
	g.rec.events = nil
}

func (g *libRig) project(t *testing.T, name string, picks ...config.LibraryPick) {
	t.Helper()
	if _, err := g.pm.Create(config.AgentConfig{Name: name, Bin: "claude", Runtime: config.RuntimeBox, Library: picks}); err != nil {
		t.Fatal(err)
	}
}

// call sends one request through the sub-route handler as the page's browser.
func (g *libRig) call(method, path, body string) *httptest.ResponseRecorder {
	return do(g.s.handleLibrarySub, storeReq(method, path, body, "http://"+host, credCookie))
}

func libErr(t *testing.T, w *httptest.ResponseRecorder) (code, msg string) {
	t.Helper()
	var e struct{ Error, Code string }
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("%d %q: %v", w.Code, w.Body, err)
	}
	return e.Code, e.Error
}

func TestLibraryAPIBrowserOnly(t *testing.T) {
	g := newLibRig(t)
	g.lib.entries = []library.Entry{{Name: "x", Kind: library.KindSkill, Origin: library.OriginAdded}}
	routes := []struct{ method, path, body string }{
		{"POST", "/api/library/check", `{"address":"https://example.com/x"}`},
		{"POST", "/api/library/add", `{"check":"c1","name":"docs-kb"}`},
		{"DELETE", "/api/library/entries/skill/x", ``},
		{"GET", "/api/library/check/c1/file?path=a/SKILL.md", ``},
	}
	for _, rt := range routes {
		reqs := map[string]*http.Request{
			"bearer":         storeReq(rt.method, rt.path, rt.body, "http://"+host, credBearer),
			"no credential":  storeReq(rt.method, rt.path, rt.body, "http://"+host, credNone),
			"foreign origin": storeReq(rt.method, rt.path, rt.body, "https://evil.example", credCookie),
		}
		if rt.method != "GET" {
			// A same-origin GET carries no Origin; a write must.
			reqs["no origin"] = storeReq(rt.method, rt.path, rt.body, "", credCookie)
		} else {
			cross := storeReq(rt.method, rt.path, rt.body, "", credCookie)
			cross.Header.Set("Sec-Fetch-Site", "cross-site")
			reqs["cross-site fetch"] = cross
		}
		for name, r := range reqs {
			w := do(g.s.handleLibrarySub, r)
			if w.Code != 403 {
				t.Errorf("%s %s (%s): %d %s", rt.method, rt.path, name, w.Code, w.Body)
				continue
			}
			if _, msg := libErr(t, w); msg != libBrowserOnlyMsg {
				t.Errorf("%s %s (%s): message %q", rt.method, rt.path, name, msg)
			}
		}
	}
	if c := g.lib.called(); len(c) != 0 {
		t.Fatalf("a refused request reached the service: %v", c)
	}
	if len(g.rec.events) != 0 {
		t.Fatalf("a refused request left audit rows: %+v", g.rec.events)
	}
	// The reads are open to any authenticated caller.
	for _, kind := range []credKind{credCookie, credBearer} {
		if w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", kind)); w.Code != 200 {
			t.Errorf("GET /api/library kind %v: %d", kind, w.Code)
		}
		if w := do(g.s.handleLibrarySub, storeReq("GET", "/api/library/entries/skill/x/file?path=SKILL.md", "", "", kind)); w.Code != 200 {
			t.Errorf("entry file kind %v: %d %s", kind, w.Code, w.Body)
		}
	}
}

func TestLibraryAPIMethodsAnswer405WithAllow(t *testing.T) {
	g := newLibRig(t)
	for _, c := range []struct{ path, allow string }{
		{"/api/library", "GET"},
		{"/api/library/check", "POST"},
		{"/api/library/add", "POST"},
		{"/api/library/entries/skill/x", "DELETE"},
		{"/api/library/entries/skill/x/file", "GET"},
		{"/api/library/check/c1/file", "GET"},
	} {
		for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			if m == c.allow {
				continue
			}
			h := g.s.handleLibrarySub
			if c.path == "/api/library" {
				h = g.s.handleLibrary
			}
			w := do(h, storeReq(m, c.path, "{}", "http://"+host, credCookie))
			if w.Code != 405 || w.Header().Get("Allow") != c.allow {
				t.Errorf("%s %s: %d Allow %q, want 405 %q", m, c.path, w.Code, w.Header().Get("Allow"), c.allow)
			}
		}
	}
	if c := g.lib.called(); len(c) != 0 {
		t.Fatalf("a wrong method reached the service: %v", c)
	}
	for _, path := range []string{"/api/library/", "/api/library/nope", "/api/library/entries/widget/x", "/api/library/entries/skill/Bad_Name",
		"/api/library/entries/skill", "/api/library/entries/skill/x/other", "/api/library/check//file", "/api/library/check/c1/other"} {
		if w := g.call("GET", path, ""); w.Code != 404 {
			t.Errorf("GET %s: %d, want 404", path, w.Code)
		}
	}
}

func TestLibraryAPIList(t *testing.T) {
	g := newLibRig(t,
		config.AgentConfig{Name: "from-config", Bin: "claude", Runtime: config.RuntimeBox,
			Library: []config.LibraryPick{{Kind: "mcp", Name: "grafana"}}})
	g.project(t, "zeta", config.LibraryPick{Kind: "mcp", Name: "grafana"}, config.LibraryPick{Kind: "skill", Name: "pre-flight"})
	g.project(t, "alpha", config.LibraryPick{Kind: "mcp", Name: "grafana", Tokens: []string{"g1"}})
	g.lib.entries = []library.Entry{
		{Name: "grafana", Kind: library.KindMCP, Origin: library.OriginShipped, Description: "Grafana",
			Source: library.Source{Type: "image"}, Version: library.Version{Label: "2.3.0"}, EveryBox: true,
			Needs: library.Needs{Provider: "grafana", ProviderLabel: "Grafana"}},
		{Name: "docs-kb", Kind: library.KindMCP, Origin: library.OriginAdded,
			Source: library.Source{Type: "url", URL: "https://docs.example.com/mcp"}, Needs: library.Needs{Hosts: []string{"docs.example.com"}}},
		{Name: "pre-flight", Kind: library.KindSkill, Origin: library.OriginAdded,
			Source:  library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "skills/pre-flight", Follows: &library.Follows{Kind: "tag", Name: "v1"}},
			Version: library.Version{Commit: strings.Repeat("a", 40), Tag: "v1", Inventory: &library.Inventory{Scripts: []string{"a.sh", "b.sh"}, Extra: []string{"allowed-tools"}}}},
	}
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credBearer))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// Library slice 2 Part B (R15): the list no longer says what the machine's own setup adds; boxes get none of it.
	if _, has := decodeAny(t, w)["host"]; has {
		t.Fatalf("host present: %s", w.Body)
	}
	// An added MCP entry has no stored version; the contract still says "version":{}.
	if !strings.Contains(w.Body.String(), `"name":"docs-kb","kind":"mcp","origin":"added","source":{"type":"url","url":"https://docs.example.com/mcp","host":"docs.example.com"},"version":{}`) {
		t.Fatalf("docs-kb row: %s", w.Body)
	}
	var got struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Entries) != 3 {
		t.Fatalf("%v %s", err, w.Body)
	}
	want := []map[string]any{
		{"name": "grafana", "kind": "mcp", "origin": "shipped", "description": "Grafana", "source": map[string]any{"type": "image"},
			"version": map[string]any{"label": "2.3.0"}, "provider": "grafana", "provider_label": "Grafana", "every_box": true,
			"scripts": float64(0), "extra": []any{}, "on_in": []any{"alpha", "from-config", "zeta"}},
		{"name": "docs-kb", "kind": "mcp", "origin": "added", "source": map[string]any{"type": "url", "url": "https://docs.example.com/mcp", "host": "docs.example.com"},
			"version": map[string]any{}, "scripts": float64(0), "extra": []any{}, "on_in": []any{}},
		{"name": "pre-flight", "kind": "skill", "origin": "added",
			"source":  map[string]any{"type": "git", "repo": "https://github.com/o/r", "path": "skills/pre-flight", "follows": map[string]any{"kind": "tag", "name": "v1"}},
			"version": map[string]any{"commit": strings.Repeat("a", 40), "tag": "v1"}, "scripts": float64(2), "extra": []any{"allowed-tools"}, "on_in": []any{"zeta"}},
	}
	for i := range want {
		if !reflect.DeepEqual(got.Entries[i], want[i]) {
			t.Errorf("entry %d:\n got %v\nwant %v", i, got.Entries[i], want[i])
		}
	}

}

// #460: an entry that leaves a token kind out says so on the wire, with its words; one that leaves none says nothing.
func TestLibraryViewCarriesLeaveOut(t *testing.T) {
	e := library.Entry{Name: "atlassian", Kind: library.KindMCP, Origin: library.OriginShipped, Source: library.Source{Type: "image"},
		Needs: library.Needs{Provider: "atlassian", ProviderLabel: "Atlassian",
			LeaveOut: []library.KindLeaveOut{{Kind: "confluence-scoped", Reason: "use the CLI: agentbox-env"}}}}
	b, err := json.Marshal(libraryView(e, nil))
	if err != nil || !strings.Contains(string(b), `"leave_out":[{"kind":"confluence-scoped","reason":"use the CLI: agentbox-env"}]`) {
		t.Fatalf("%v %s", err, b)
	}
	e.Needs.LeaveOut = nil
	if b, _ := json.Marshal(libraryView(e, nil)); strings.Contains(string(b), "leave_out") {
		t.Fatalf("%s", b)
	}
}

func decodeAny(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("%d %q: %v", w.Code, w.Body, err)
	}
	return m
}

func TestLibraryAPICheck(t *testing.T) {
	g := newLibRig(t)
	g.lib.checkRes = library.CheckResult{Check: "c1", Kind: library.KindMCP, URL: "https://docs.example.com/mcp", Host: "docs.example.com"}
	w := g.call("POST", "/api/library/check", `{"address":"https://docs.example.com/mcp"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"check":"c1"`) || !strings.Contains(w.Body.String(), `"name":""`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if c := g.lib.called(); !slices.Equal(c, []string{"check https://docs.example.com/mcp"}) {
		t.Fatalf("calls %v", c)
	}
	dl, ok := g.lib.ctx.Deadline()
	if !ok || time.Until(dl) > libraryCheckTimeout || time.Until(dl) < libraryCheckTimeout-10*time.Second {
		t.Fatalf("the check ran with deadline %v (ok %v), want about %v from now", dl, ok, libraryCheckTimeout)
	}
	// Body: the capped strict decoder.
	for _, b := range []string{``, `nope`, `{"address":"x","extra":1}`, `{"address":"x"} {}`, `{"address":"` + strings.Repeat("a", 65<<10) + `"}`} {
		if w := g.call("POST", "/api/library/check", b); w.Code != 400 {
			t.Errorf("body %.30q: %d", b, w.Code)
		}
	}
}

func TestLibraryAPICheckRefusalCodes(t *testing.T) {
	g := newLibRig(t)
	for _, code := range []string{"bad_address", "secret_in_address", "reach", "private_address", "not_found", "private_repo",
		"needs_sign_in", "too_large", "unsafe_content", "no_skill", "too_many"} {
		text := "words for " + code
		g.lib.checkErr = fmt.Errorf("wrapped: %w", &library.Refusal{Code: code, Text: text})
		w := g.call("POST", "/api/library/check", `{"address":"https://example.com"}`)
		if gotCode, msg := libErr(t, w); w.Code != 422 || gotCode != code || msg != text {
			t.Errorf("%s: %d code %q msg %q", code, w.Code, gotCode, msg)
		}
	}
	for _, code := range []string{"name_taken", "name_reserved", "bad_name"} {
		g.lib.checkErr = &library.Refusal{Code: code, Text: "x"}
		if w := g.call("POST", "/api/library/check", `{"address":"https://example.com"}`); w.Code != 409 {
			t.Errorf("%s: %d", code, w.Code)
		}
	}
	// Anything else: one fixed line, never the error's own text.
	for _, e := range []error{
		errors.New("open /home/agent/.local/share/culibox/library/staging/x: permission denied"),
		context.DeadlineExceeded, context.Canceled,
		library.ErrFetchOff, // a host without git: the same line, the cause only in the log
	} {
		g.lib.checkErr = e
		w := g.call("POST", "/api/library/check", `{"address":"https://example.com"}`)
		code, msg := libErr(t, w)
		if w.Code != 500 || code != "failed" || msg != libFailedMsg || strings.Contains(w.Body.String(), "/home") || strings.Contains(w.Body.String(), "deadline") {
			t.Errorf("%v: %d %s", e, w.Code, w.Body)
		}
	}
}

func TestLibraryAPIAdd(t *testing.T) {
	g := newLibRig(t)
	g.lib.addRes = []library.Entry{{Name: "a", Kind: library.KindSkill}, {Name: "b", Kind: library.KindSkill}}
	w := g.call("POST", "/api/library/add", `{"check":"c1","skills":["a","b"]}`)
	if w.Code != 201 || strings.TrimSpace(w.Body.String()) != `{"added":[{"kind":"skill","name":"a"},{"kind":"skill","name":"b"}]}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if g.lib.addActor != storeActor || !slices.Equal(g.lib.addPick.Skills, []string{"a", "b"}) {
		t.Fatalf("actor %q pick %+v", g.lib.addActor, g.lib.addPick)
	}
	g.lib.addRes = []library.Entry{{Name: "docs-kb", Kind: library.KindMCP}}
	w = g.call("POST", "/api/library/add", `{"check":"c2","name":"docs-kb"}`)
	if w.Code != 201 || g.lib.addPick.Name != "docs-kb" || !strings.Contains(w.Body.String(), `{"kind":"mcp","name":"docs-kb"}`) {
		t.Fatalf("%d %s pick %+v", w.Code, w.Body, g.lib.addPick)
	}
	for _, b := range []string{``, `{}`, `{"skills":["a"]}`, `{"check":"c","extra":1}`, `{"check":"c"} {}`} {
		if w := g.call("POST", "/api/library/add", b); w.Code != 400 {
			t.Errorf("body %.30q: %d", b, w.Code)
		}
	}
	g.lib.addRes = nil
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{&library.Refusal{Code: "name_taken", Text: "The library already has an entry named a."}, 409, "name_taken"},
		{&library.Refusal{Code: "name_reserved", Text: "grafana is a name CuliBox uses. Choose another."}, 409, "name_reserved"},
		{&library.Refusal{Code: "bad_name", Text: library.BadNameText}, 409, "bad_name"},
		{&library.Refusal{Code: "too_many", Text: "full"}, 422, "too_many"},
		{&library.Refusal{Code: "no_skill", Text: library.NothingPickedText}, 422, "no_skill"},
		{library.ErrCheckExpired, 410, "check_expired"},
		{fmt.Errorf("library: write /home/agent/x: %w", library.ErrNewerFile), 409, "library_newer"},
		{library.ErrCorrupt, 409, "library_damaged"},
		{library.ErrListNotRead, 409, "library_not_read"},
		{errors.New("audit: database is locked at /home/agent/.local/share/culibox/audit.db"), 500, "failed"},
	} {
		g.lib.addErr = c.err
		w := g.call("POST", "/api/library/add", `{"check":"c1","name":"x"}`)
		code, msg := libErr(t, w)
		if w.Code != c.status || code != c.code {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body)
		}
		var ref *library.Refusal
		if errors.As(c.err, &ref) && msg != ref.Text {
			t.Errorf("%v: message %q", c.err, msg)
		}
		if strings.Contains(w.Body.String(), "/home") || strings.Contains(w.Body.String(), "database") {
			t.Errorf("%v: error text in the body: %s", c.err, w.Body)
		}
		if _, has := decodeAny(t, w)["added"]; has {
			t.Errorf("%v: added reported with nothing added: %s", c.err, w.Body)
		}
	}
	// A partly done add: the error's status and code, plus what did go in.
	g.lib.addRes = []library.Entry{{Name: "a", Kind: library.KindSkill}}
	g.lib.addErr = &library.Refusal{Code: "name_taken", Text: "The library already has an entry named b."}
	w = g.call("POST", "/api/library/add", `{"check":"c1","skills":["a","b"]}`)
	if code, _ := libErr(t, w); w.Code != 409 || code != "name_taken" || !strings.Contains(w.Body.String(), `"added":[{"kind":"skill","name":"a"}]`) {
		t.Fatalf("partial add: %d %s", w.Code, w.Body)
	}
	g.lib.addErr = errors.New("disk full at /var/x")
	w = g.call("POST", "/api/library/add", `{"check":"c1","skills":["a","b"]}`)
	if w.Code != 500 || !strings.Contains(w.Body.String(), `"added":[{"kind":"skill","name":"a"}]`) || strings.Contains(w.Body.String(), "/var") {
		t.Fatalf("partial add, generic error: %d %s", w.Code, w.Body)
	}
}

func TestLibraryAPIRemoveTurnsOffInProjects(t *testing.T) {
	g := newLibRig(t)
	g.withStore(t, "docs-kb", "other-kb")
	g.project(t, "b-proj", config.LibraryPick{Kind: "mcp", Name: "other-kb"}, config.LibraryPick{Kind: "mcp", Name: "docs-kb"})
	g.project(t, "a-proj", config.LibraryPick{Kind: "mcp", Name: "docs-kb"})
	g.project(t, "c-proj", config.LibraryPick{Kind: "mcp", Name: "other-kb"})
	g.project(t, "d-proj")
	g.rec.events = nil

	w := g.call("DELETE", "/api/library/entries/mcp/docs-kb", "")
	if w.Code != 204 || w.Body.Len() != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if p, _ := g.pm.Get("a-proj"); len(p.Library) != 0 {
		t.Fatalf("a-proj = %+v", p.Library)
	}
	if p, _ := g.pm.Get("b-proj"); !reflect.DeepEqual(p.Library, []config.LibraryPick{{Kind: "mcp", Name: "other-kb"}}) {
		t.Fatalf("b-proj = %+v", p.Library)
	}
	if p, _ := g.pm.Get("c-proj"); len(p.Library) != 1 {
		t.Fatalf("c-proj lost a pick it did not have to: %+v", p.Library)
	}
	if _, ok := g.lib.st.Get(library.KindMCP, "docs-kb"); ok {
		t.Fatal("the entry is still in the library")
	}
	want := []broker.CredEvent{
		{Action: "updated", Kind: "profile", Name: "a-proj", Actor: "web", Detail: "library"},
		{Action: "library", Kind: "profile", Name: "a-proj", Actor: "web", Detail: "on: nothing"},
		{Action: "updated", Kind: "profile", Name: "b-proj", Actor: "web", Detail: "library"},
		{Action: "library", Kind: "profile", Name: "b-proj", Actor: "web", Detail: "on: mcp/other-kb"},
		{Action: "deleted", Kind: "library", Name: "mcp/docs-kb", Actor: "web", Detail: "docs-kb.example.com @ live service"},
	}
	if !reflect.DeepEqual(g.rec.events, want) {
		t.Fatalf("audit rows:\n got %+v\nwant %+v", g.rec.events, want)
	}
}

// A project saved from config.json with no stored override cannot be changed
// here: the removal refuses and nothing changes, not even a stored project.
func TestLibraryAPIRemoveRefusedByConfigProject(t *testing.T) {
	pick := config.LibraryPick{Kind: "mcp", Name: "docs-kb"}
	g := newLibRig(t,
		config.AgentConfig{Name: "cfg-b", Bin: "claude", Runtime: config.RuntimeBox, Library: []config.LibraryPick{pick}},
		config.AgentConfig{Name: "cfg-a", Bin: "claude", Runtime: config.RuntimeBox, Library: []config.LibraryPick{pick}},
		config.AgentConfig{Name: "cfg-overridden", Bin: "claude", Runtime: config.RuntimeBox, Library: []config.LibraryPick{pick}})
	g.withStore(t, "docs-kb")
	g.project(t, "stored", pick)
	// An override of a config project that no longer names it does not block.
	if _, err := g.pm.Create(config.AgentConfig{Name: "x", Bin: "claude", Runtime: config.RuntimeBox}); err != nil {
		t.Fatal(err)
	}
	over, _ := g.pm.Get("cfg-overridden")
	over.Library = nil
	if _, err := g.pm.Update(over, profileRev(mustGet(t, g.pm, "cfg-overridden"))); err != nil {
		t.Fatal(err)
	}
	g.rec.events = nil

	w := g.call("DELETE", "/api/library/entries/mcp/docs-kb", "")
	if w.Code != 409 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var body struct {
		Error    string   `json:"error"`
		Code     string   `json:"code"`
		Projects []string `json:"projects"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != "library_in_config" || !slices.Equal(body.Projects, []string{"cfg-a", "cfg-b"}) ||
		body.Error != "cfg-a, cfg-b are set in config.json and use this. Remove it there first." {
		t.Fatalf("body = %+v", body)
	}
	if p, _ := g.pm.Get("stored"); len(p.Library) != 1 {
		t.Fatalf("a refused removal changed a project: %+v", p.Library)
	}
	if _, ok := g.lib.st.Get(library.KindMCP, "docs-kb"); !ok {
		t.Fatal("a refused removal removed the entry")
	}
	if len(g.rec.events) != 0 {
		t.Fatalf("a refused removal left audit rows: %+v", g.rec.events)
	}

	// One project: the sentence of ruling R8, word for word.
	g2 := newLibRig(t, config.AgentConfig{Name: "infra-prod", Bin: "claude", Runtime: config.RuntimeBox, Library: []config.LibraryPick{pick}})
	g2.withStore(t, "docs-kb")
	w = g2.call("DELETE", "/api/library/entries/mcp/docs-kb", "")
	if _, msg := libErr(t, w); w.Code != 409 || msg != "infra-prod is set in config.json and uses this. Remove it there first." {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// A project that cannot be saved for a reason of its own (its context folder is
// gone, say) stops the removal and is named; nothing of the failed save's text
// reaches the body, and the entry stays.
func TestLibraryAPIRemoveNamesTheProjectItCouldNotSave(t *testing.T) {
	g := newLibRig(t)
	g.withStore(t, "docs-kb")
	pick := config.LibraryPick{Kind: "mcp", Name: "docs-kb"}
	g.project(t, "a-ok", pick)
	if _, err := g.pm.Create(config.AgentConfig{Name: "b-bad", Bin: "claude", Runtime: config.RuntimeBox,
		ContextPaths: []string{"/srv/gone-folder"}, Library: []config.LibraryPick{pick}}); err != nil {
		t.Fatal(err)
	}
	g.project(t, "c-later", pick)
	g.pm.SetContextCheck(func(path string) error { return fmt.Errorf("stat %s: no such file or directory", path) })
	g.rec.events = nil

	w := g.call("DELETE", "/api/library/entries/mcp/docs-kb", "")
	var body struct {
		Error    string   `json:"error"`
		Code     string   `json:"code"`
		Projects []string `json:"projects"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 409 || body.Code != "project_not_saved" || !slices.Equal(body.Projects, []string{"b-bad"}) ||
		body.Error != "CuliBox could not turn this off in b-bad. Open that project, fix what it shows and save it, then remove this again." {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "gone-folder") || strings.Contains(w.Body.String(), "no such file") {
		t.Fatalf("the failed save's text is in the body: %s", w.Body)
	}
	if _, ok := g.lib.st.Get(library.KindMCP, "docs-kb"); !ok {
		t.Fatal("the entry was removed although a project still uses it")
	}
	if p, _ := g.pm.Get("a-ok"); len(p.Library) != 0 {
		t.Fatalf("the project before it should be off: %+v", p.Library)
	}
	if p, _ := g.pm.Get("c-later"); len(p.Library) != 1 {
		t.Fatalf("the loop went on past the failure: %+v", p.Library)
	}
	if n := len(g.rec.events); n != 2 || g.rec.events[0].Name != "a-ok" || g.rec.events[1].Name != "a-ok" {
		t.Fatalf("rows: %+v", g.rec.events)
	}
	// Once the project can be saved, the removal goes through.
	g.pm.SetContextCheck(nil)
	if w := g.call("DELETE", "/api/library/entries/mcp/docs-kb", ""); w.Code != 204 {
		t.Fatalf("second try: %d %s", w.Code, w.Body)
	}
}

// An edit made to a project while TurnOffLibrary saves it is not overwritten:
// the save is guarded by the revision it read, tried again once from a fresh
// read, and then refused naming the project.
func TestTurnOffLibraryKeepsAConcurrentEdit(t *testing.T) {
	pick := config.LibraryPick{Kind: "skill", Name: "pre-flight"}
	setup := func(t *testing.T) (*libRig, func(edit func(p *config.AgentConfig))) {
		g := newLibRig(t)
		if _, err := g.pm.Create(config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox,
			ContextPaths: []string{"/x"}, Library: []config.LibraryPick{pick}}); err != nil {
			t.Fatal(err)
		}
		return g, func(edit func(p *config.AgentConfig)) {
			p := g.fs.m["p"]
			edit(&p)
			g.fs.m["p"] = p
		}
	}

	t.Run("one edit meanwhile: read again, keep both", func(t *testing.T) {
		g, edit := setup(t)
		n := 0
		g.pm.SetContextCheck(func(string) error { // runs inside the save, before its guard
			if n++; n == 1 {
				edit(func(p *config.AgentConfig) { p.Args = []string{"--edited-meanwhile"} })
			}
			return nil
		})
		if in, err := g.pm.TurnOffLibrary("skill", "pre-flight"); in != nil || err != nil {
			t.Fatalf("TurnOffLibrary = %v, %v", in, err)
		}
		p := mustGet(t, g.pm, "p")
		if len(p.Library) != 0 || !slices.Equal(p.Args, []string{"--edited-meanwhile"}) {
			t.Fatalf("lib %+v args %v: the edit was lost or the pick stayed", p.Library, p.Args)
		}
		if n != 2 {
			t.Fatalf("saved %d times, want 2 (one retry)", n)
		}
	})

	t.Run("edits keep coming: refused naming the project", func(t *testing.T) {
		g, edit := setup(t)
		i := 0
		g.pm.SetContextCheck(func(string) error {
			i++
			edit(func(p *config.AgentConfig) { p.Args = []string{fmt.Sprint("--edit-", i)} })
			return nil
		})
		in, err := g.pm.TurnOffLibrary("skill", "pre-flight")
		var ch *LibraryProjectChanged
		var pe *LibraryProjectError
		if in != nil || !errors.As(err, &ch) || ch.Project != "p" || errors.As(err, &pe) {
			t.Fatalf("TurnOffLibrary = %v, %v", in, err)
		}
		if p := mustGet(t, g.pm, "p"); len(p.Library) != 1 || !slices.Equal(p.Args, []string{"--edit-2"}) {
			t.Fatalf("the project was written over: %+v", p)
		}
		if i != 2 {
			t.Fatalf("tried %d times, want 2", i)
		}
	})
}

// A project that keeps changing under the removal is not one the user must fix:
// its own code and words, "try again".
func TestLibraryAPIRemoveProjectChangedPersistently(t *testing.T) {
	g := newLibRig(t)
	g.withStore(t, "docs-kb")
	pick := config.LibraryPick{Kind: "mcp", Name: "docs-kb"}
	if _, err := g.pm.Create(config.AgentConfig{Name: "busy", Bin: "claude", Runtime: config.RuntimeBox, ContextPaths: []string{"/x"}, Library: []config.LibraryPick{pick}}); err != nil {
		t.Fatal(err)
	}
	i := 0
	g.pm.SetContextCheck(func(string) error {
		i++
		p := g.fs.m["busy"]
		p.Args = []string{fmt.Sprint("--edit-", i)}
		g.fs.m["busy"] = p
		return nil
	})
	w := g.call("DELETE", "/api/library/entries/mcp/docs-kb", "")
	var body struct {
		Error    string   `json:"error"`
		Code     string   `json:"code"`
		Projects []string `json:"projects"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 409 || body.Code != "project_changed" || !slices.Equal(body.Projects, []string{"busy"}) ||
		body.Error != "busy changed while CuliBox was turning this off. Try again." {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if _, ok := g.lib.st.Get(library.KindMCP, "docs-kb"); !ok {
		t.Fatal("the entry was removed")
	}
}

// An entry that is not listed is never probed with the mutating Remove: a Add
// that lands between the list and the probe would lose its entry with no
// project turned off first. The answer comes from LoadErr, else 404.
func TestLibraryAPIRemoveOfAnUnlistedEntryNeverCallsRemove(t *testing.T) {
	quietLog(t)
	for _, c := range []struct {
		name    string
		loadErr error
		status  int
		code    string
	}{
		{"absent", nil, 404, "not_found"},
		{"newer", library.ErrNewerFile, 409, "library_newer"},
		{"damaged", library.ErrCorrupt, 409, "library_damaged"},
	} {
		f := &fakeLibrary{loadErr: c.loadErr}
		s := &Server{Library: f}
		w := do(s.handleLibrarySub, storeReq("DELETE", "/api/library/entries/skill/ghost", "", "http://"+host, credCookie))
		if code, _ := libErr(t, w); w.Code != c.status || code != c.code {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
		for _, call := range f.called() {
			if strings.HasPrefix(call, "remove ") {
				t.Errorf("%s: called %q for an entry that is not listed", c.name, call)
			}
		}
	}
}

// A library.json this build cannot read leaves no added entries to find; the
// removal answers the file's own code, never "not in the library".
func TestLibraryAPIRemoveWithAnUnreadableLibraryFile(t *testing.T) {
	quietLog(t)
	for _, c := range []struct{ name, file, code string }{
		{"newer", `{"version":99,"entries":[]}`, "library_newer"},
		{"damaged", `{not json`, "library_damaged"},
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(dir+"/library", 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/library/"+library.FileName, []byte(c.file), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := library.Open(dir, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		s := &Server{Library: realLibrary{st, library.NewService(st, library.Fetcher{}, nil, dir, nil)}}
		w := do(s.handleLibrarySub, storeReq("DELETE", "/api/library/entries/skill/anything", "", "http://"+host, credCookie))
		if code, _ := libErr(t, w); w.Code != 409 || code != c.code {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
		// A shipped entry is still the shipped answer.
		w = do(s.handleLibrarySub, storeReq("DELETE", "/api/library/entries/mcp/grafana", "", "http://"+host, credCookie))
		if code, _ := libErr(t, w); w.Code != 403 || code != "shipped" {
			t.Errorf("%s shipped: %d %s", c.name, w.Code, w.Body)
		}
	}
}

// A failed audit row stops the removal before the entry goes.
func TestLibraryAPIRemoveStopsWhenAProjectSaveFails(t *testing.T) {
	g := newLibRig(t)
	g.withStore(t, "docs-kb")
	g.project(t, "a-proj", config.LibraryPick{Kind: "mcp", Name: "docs-kb"})
	g.rec.err = errors.New("audit store: disk full at /var/lib/x")
	g.rec.events = nil
	w := g.call("DELETE", "/api/library/entries/mcp/docs-kb", "")
	// An audit failure is no fault of the project: the generic line, not "open
	// that project and fix it".
	if code, msg := libErr(t, w); w.Code != 500 || code != "failed" || msg != libFailedMsg || strings.Contains(w.Body.String(), "/var") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if _, ok := g.lib.st.Get(library.KindMCP, "docs-kb"); !ok {
		t.Fatal("the entry was removed after a failed project save")
	}
	if p, _ := g.pm.Get("a-proj"); len(p.Library) != 1 {
		t.Fatalf("a-proj = %+v", p.Library)
	}
}

func TestLibraryAPIRemoveShipped(t *testing.T) {
	g := newLibRig(t)
	g.withStore(t)
	g.project(t, "p", config.LibraryPick{Kind: "mcp", Name: "grafana"})
	g.rec.events = nil
	w := g.call("DELETE", "/api/library/entries/mcp/grafana", "")
	if code, msg := libErr(t, w); w.Code != 403 || code != "shipped" || msg != libShippedMsg {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if p, _ := g.pm.Get("p"); len(p.Library) != 1 || len(g.rec.events) != 0 {
		t.Fatalf("a shipped entry's removal changed a project: %+v, rows %+v", p.Library, g.rec.events)
	}
	w = g.call("DELETE", "/api/library/entries/skill/not-there", "")
	if code, _ := libErr(t, w); w.Code != 404 || code != "not_found" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// A store that cannot be written answers its own words, not Go's.
	g.lib.st = nil
	g.lib.entries = []library.Entry{{Name: "x", Kind: library.KindSkill, Origin: library.OriginAdded}}
	g.lib.removeErr = fmt.Errorf("%w: x", library.ErrShipped)
	if w := g.call("DELETE", "/api/library/entries/skill/x", ""); w.Code != 403 {
		t.Fatalf("ErrShipped from Remove: %d", w.Code)
	}
	g.lib.removeErr = errors.New("library: could not write the index: open /home/agent/y: busy")
	if w := g.call("DELETE", "/api/library/entries/skill/x", ""); w.Code != 500 || strings.Contains(w.Body.String(), "/home") {
		t.Fatalf("generic error from Remove: %d %s", w.Code, w.Body)
	}
	// The index was written (the entry is gone, its row audited) and only the
	// files could not be deleted: the removal happened, so 204.
	g.lib.removeErr = errors.New("library: removed skill x but could not delete its files: unlinkat /home/agent/y: busy")
	g.lib.dropOnRemoveErr = true
	if w := g.call("DELETE", "/api/library/entries/skill/x", ""); w.Code != 204 || w.Body.Len() != 0 {
		t.Fatalf("entry gone, files left: %d %s", w.Code, w.Body)
	}
}

func TestLibraryAPIFileCaps(t *testing.T) {
	g := newLibRig(t)
	g.lib.file = []byte("# Pre-flight\n<script>alert(1)</script>\n")
	w := do(g.s.handleLibrarySub, storeReq("GET", "/api/library/entries/skill/x/file?path=SKILL.md", "", "", credBearer))
	if w.Code != 200 || w.Body.String() != string(g.lib.file) || g.lib.filePath != "SKILL.md" {
		t.Fatalf("%d %q path %q", w.Code, w.Body, g.lib.filePath)
	}
	for _, h := range [][2]string{{"Content-Type", "text/plain; charset=utf-8"}, {"X-Content-Type-Options", "nosniff"},
		{"Content-Security-Policy", "sandbox"}, {"Cache-Control", "no-store"}} {
		if w.Header().Get(h[0]) != h[1] {
			t.Fatalf("%s = %q, want %q (headers %v)", h[0], w.Header().Get(h[0]), h[1], w.Header())
		}
	}
	// No query path at all goes to the service as "" (which refuses it).
	g.lib.fileErr = library.ErrBadPath
	if w := g.call("GET", "/api/library/entries/skill/x/file", ""); w.Code != 400 || g.lib.filePath != "" {
		t.Fatalf("%d %s path %q", w.Code, w.Body, g.lib.filePath)
	}
	for _, c := range []struct {
		err    error
		status int
		code   string
		msg    string
	}{
		{library.ErrBadPath, 400, "bad_path", libBadPathMsg},
		{library.ErrNotFound, 404, "not_found", libNotFoundMsg},
		{fmt.Errorf("%w: skill x", library.ErrNotFound), 404, "not_found", libNotFoundMsg},
		{library.ErrFileTooLarge, 413, "file_too_large", "This file is too large to show here."},
		{errors.New("open /home/agent/library/x: EIO"), 500, "failed", libFailedMsg},
	} {
		g.lib.fileErr, g.lib.stagedErr = c.err, c.err
		for _, path := range []string{"/api/library/entries/skill/x/file?path=a", "/api/library/check/c1/file?path=x/a"} {
			w := g.call("GET", path, "")
			code, msg := libErr(t, w)
			if w.Code != c.status || code != c.code || msg != c.msg {
				t.Errorf("%v %s: %d %s", c.err, path, w.Code, w.Body)
			}
		}
	}
	g.lib.stagedErr = library.ErrCheckExpired
	if w := g.call("GET", "/api/library/check/c1/file?path=x/a", ""); w.Code != 410 {
		t.Fatalf("expired check: %d", w.Code)
	}
	// A same-origin browser GET sends no Origin: the staged file still opens.
	g.lib.stagedErr, g.lib.staged = nil, []byte("hello")
	w = do(g.s.handleLibrarySub, storeReq("GET", "/api/library/check/c1/file?path=x/SKILL.md", "", "", credCookie))
	if w.Code != 200 || w.Body.String() != "hello" || g.lib.stagedPath != "x/SKILL.md" || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		w.Header().Get("Content-Security-Policy") != "sandbox" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q path %q headers %v", w.Code, w.Body, g.lib.stagedPath, w.Header())
	}
}

// realLibrary is the store and the service behind one LibraryService (the
// wiring in cmd/culibox does the same: both have an Add, so they cannot be
// embedded side by side).
type realLibrary struct {
	st  *library.Store
	svc *library.Service
}

func (r realLibrary) List() []library.Entry { return r.st.List() }
func (r realLibrary) LoadErr() error        { return r.st.LoadErr() }
func (r realLibrary) Check(ctx context.Context, req library.CheckRequest) (library.CheckResult, error) {
	return r.svc.Check(ctx, req)
}
func (r realLibrary) Add(ctx context.Context, id string, p library.AddPick, actor string) ([]library.Entry, error) {
	return r.svc.Add(ctx, id, p, actor)
}
func (r realLibrary) Remove(k library.Kind, n, actor string) error { return r.st.Remove(k, n, actor) }
func (r realLibrary) File(k library.Kind, n, rel string) ([]byte, error) {
	return r.svc.File(k, n, rel)
}
func (r realLibrary) StagedFile(ctx context.Context, id, rel string) ([]byte, error) {
	return r.svc.StagedFile(ctx, id, rel)
}

// Through the real service: the path rules are the service's, and a request
// that breaks them is a 400 before any entry is looked at.
func TestLibraryAPIFileRefusesBadPathsThroughTheService(t *testing.T) {
	quietLog(t)
	dir := t.TempDir()
	st, err := library.Open(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Library: realLibrary{st, library.NewService(st, library.Fetcher{}, nil, dir, nil)}}
	for _, p := range []string{"../etc/passwd", "/etc/passwd", "a/../../b", "a//b", ".", "a%5Cb", ""} {
		w := do(s.handleLibrarySub, storeReq("GET", "/api/library/entries/skill/x/file?path="+p, "", "", credCookie))
		if w.Code != 400 {
			t.Errorf("entry path %q: %d %s", p, w.Code, w.Body)
		}
	}
}

func TestLibraryNotWiredLeavesNoRoutes(t *testing.T) {
	s := &Server{AllowedHosts: []string{"example.com"}, API: &API{Sessions: &mockSvc{}}, Terminal: http.NotFoundHandler(),
		Profiles: NewProfileManager(nil, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})}
	ck := issueCookie(t, s)
	r := httptest.NewRequest("GET", "/api/library", nil)
	r.AddCookie(ck)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatalf("GET /api/library without a Library: %d", w.Code)
	}
}

func TestLibraryOnAndTurnOff(t *testing.T) {
	cfgPick := config.LibraryPick{Kind: "skill", Name: "pre-flight"}
	g := newLibRig(t,
		config.AgentConfig{Name: "cfg", Bin: "claude", Runtime: config.RuntimeBox, Library: []config.LibraryPick{cfgPick}})
	g.project(t, "zed", cfgPick, config.LibraryPick{Kind: "mcp", Name: "grafana", Tokens: []string{"t"}})
	g.project(t, "abe", cfgPick)
	want := map[string][]string{"skill/pre-flight": {"abe", "cfg", "zed"}, "mcp/grafana": {"zed"}}
	if got := g.pm.LibraryOn(); !reflect.DeepEqual(got, want) {
		t.Fatalf("LibraryOn = %v, want %v", got, want)
	}
	// The mcp entry is on only in a stored project: turning it off works.
	if in, err := g.pm.TurnOffLibrary("mcp", "grafana"); in != nil || err != nil {
		t.Fatalf("TurnOffLibrary = %v, %v", in, err)
	}
	if got := g.pm.LibraryOn(); !reflect.DeepEqual(got, map[string][]string{"skill/pre-flight": {"abe", "cfg", "zed"}}) {
		t.Fatalf("after: %v", got)
	}
	// The skill is named by config.json's "cfg": refused, with its name, nothing saved.
	g.rec.events = nil
	in, err := g.pm.TurnOffLibrary("skill", "pre-flight")
	if !errors.Is(err, ErrLibraryInConfig) || !slices.Equal(in, []string{"cfg"}) || len(g.rec.events) != 0 {
		t.Fatalf("TurnOffLibrary = %v, %v, rows %+v", in, err, g.rec.events)
	}
	if in, err := g.pm.TurnOffLibrary("skill", "nobody-has-this"); in != nil || err != nil || len(g.rec.events) != 0 {
		t.Fatalf("TurnOffLibrary of an unused entry = %v, %v, rows %+v", in, err, g.rec.events)
	}
}

// recorderFailingOn fails the row of one action and keeps the others.
type recorderFailingOn struct {
	action string
	events []broker.CredEvent
}

func (r *recorderFailingOn) RecordCred(e broker.CredEvent) error {
	if e.Action == r.action {
		return errors.New("disk full")
	}
	r.events = append(r.events, e)
	return nil
}

func TestProfileSaveLibraryAuditRow(t *testing.T) {
	fs := newFakeStore()
	pm := NewProfileManager(nil, nil, config.RuntimeBox, nil, fs, func([]config.AgentConfig) {})
	rec := &fakeCredRec{}
	pm.SetAudit(rec)
	base := config.AgentConfig{Name: "work", Bin: "claude", Runtime: config.RuntimeBox}
	save := func(p config.AgentConfig) {
		t.Helper()
		cur, _ := pm.Get("work")
		if _, err := pm.Update(p, profileRev(cur)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pm.Create(base); err != nil {
		t.Fatal(err)
	}
	p := base
	p.Library = []config.LibraryPick{{Kind: "skill", Name: "b-skill"}, {Kind: "mcp", Name: "grafana", Tokens: []string{"secret-looking-token-name"}}}
	save(p)
	save(p) // the list did not change: no library row
	p.Library = p.Library[:1]
	save(p)
	p.Library = nil
	save(p)
	want := []broker.CredEvent{
		{Action: "created", Kind: "profile", Name: "work", Actor: "web"},
		{Action: "updated", Kind: "profile", Name: "work", Actor: "web", Detail: "library"},
		{Action: "library", Kind: "profile", Name: "work", Actor: "web", Detail: "on: mcp/grafana (secret-looking-token-name), skill/b-skill"},
		{Action: "updated", Kind: "profile", Name: "work", Actor: "web", Detail: "no field changed"},
		{Action: "updated", Kind: "profile", Name: "work", Actor: "web", Detail: "library"},
		{Action: "library", Kind: "profile", Name: "work", Actor: "web", Detail: "on: skill/b-skill"},
		{Action: "updated", Kind: "profile", Name: "work", Actor: "web", Detail: "library"},
		{Action: "library", Kind: "profile", Name: "work", Actor: "web", Detail: "on: nothing"},
	}
	if !reflect.DeepEqual(rec.events, want) {
		t.Fatalf("rows:\n got %+v\nwant %+v", rec.events, want)
	}

	// A create with a list says so too.
	if _, err := pm.Create(config.AgentConfig{Name: "new", Bin: "claude", Runtime: config.RuntimeBox, Library: []config.LibraryPick{{Kind: "skill", Name: "s"}}}); err != nil {
		t.Fatal(err)
	}
	if n := len(rec.events); !reflect.DeepEqual(rec.events[n-2:], []broker.CredEvent{
		{Action: "created", Kind: "profile", Name: "new", Actor: "web"},
		{Action: "library", Kind: "profile", Name: "new", Actor: "web", Detail: "on: skill/s"},
	}) {
		t.Fatalf("create rows: %+v", rec.events[n-2:])
	}

	// A long list is bounded like the field list and keeps whole names.
	long := base
	for i := range 40 {
		long.Library = append(long.Library, config.LibraryPick{Kind: "skill", Name: fmt.Sprintf("a-long-skill-name-%02d", i)})
	}
	save(long)
	last := rec.events[len(rec.events)-1]
	if last.Action != "library" || len(last.Detail) > 200 || !strings.HasPrefix(last.Detail, "on: skill/a-long-skill-name-00, ") || !strings.Contains(last.Detail, ", and ") || !strings.HasSuffix(last.Detail, " more") {
		t.Fatalf("long detail (%d bytes): %q", len(last.Detail), last.Detail)
	}

	// A library row that cannot be written stops the save.
	fr := &recorderFailingOn{action: "library"}
	pm.SetAudit(fr)
	cur, _ := pm.Get("work")
	again := cur
	again.Library = []config.LibraryPick{{Kind: "skill", Name: "other"}}
	if _, err := pm.Update(again, profileRev(cur)); err == nil {
		t.Fatal("a save went through with its library row failing")
	}
	if after, _ := pm.Get("work"); !reflect.DeepEqual(after.Library, cur.Library) {
		t.Fatalf("the project changed: %+v", after.Library)
	}
}

func TestLibraryAuditRows(t *testing.T) {
	rec := &fakeCredRec{}
	f := LibraryAudit(rec)
	commit := strings.Repeat("a1b2c3d4", 5)
	for _, c := range []struct {
		action string
		e      library.Entry
		want   broker.CredEvent
	}{
		{"created", library.Entry{Name: "pre-flight", Kind: library.KindSkill, Source: library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "skills/pre-flight"}, Version: library.Version{Commit: commit}},
			broker.CredEvent{Action: "created", Kind: "library", Name: "skill/pre-flight", Actor: "web", Detail: "github.com/o/r skills/pre-flight @ a1b2c3d"}},
		{"created", library.Entry{Name: "tagged", Kind: library.KindSkill, Source: library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "t"}, Version: library.Version{Commit: commit, Tag: "v1.2.0"}},
			broker.CredEvent{Action: "created", Kind: "library", Name: "skill/tagged", Actor: "web", Detail: "github.com/o/r t @ a1b2c3d (v1.2.0)"}},
		{"created", library.Entry{Name: "docs-kb", Kind: library.KindMCP, Source: library.Source{Type: "url", URL: "https://docs.example.com/mcp?x=1"}},
			broker.CredEvent{Action: "created", Kind: "library", Name: "mcp/docs-kb", Actor: "web", Detail: "docs.example.com @ live service"}},
		{"deleted", library.Entry{Name: "docs-kb", Kind: library.KindMCP, Source: library.Source{Type: "url", URL: "https://docs.example.com/mcp"}},
			broker.CredEvent{Action: "deleted", Kind: "library", Name: "mcp/docs-kb", Actor: "web", Detail: "docs.example.com @ live service"}},
		{"created", library.Entry{Name: "srv", Kind: library.KindMCP, Source: library.Source{Type: library.SourceTool, Tool: "tofu", Command: "tofu-ls", Args: []string{"serve"}}},
			broker.CredEvent{Action: "created", Kind: "library", Name: "mcp/srv", Actor: "web", Detail: "tool/tofu tofu-ls"}},
	} {
		rec.events = nil
		if err := f(c.action, c.e, "web"); err != nil {
			t.Fatal(err)
		}
		if len(rec.events) != 1 || rec.events[0] != c.want {
			t.Errorf("%s %s: %+v, want %+v", c.action, c.e.Name, rec.events, c.want)
		}
	}
	// Too long: the source is cut, the version stays, 200 bytes at most.
	rec.events = nil
	long := library.Entry{Name: "x", Kind: library.KindSkill, Source: library.Source{Type: "git", Repo: "https://github.com/o/" + strings.Repeat("r", 150), Path: strings.Repeat("p", 150)},
		Version: library.Version{Commit: commit, Tag: "v9"}}
	if err := f("created", long, "web"); err != nil {
		t.Fatal(err)
	}
	if d := rec.events[0].Detail; len(d) != 200 || !strings.HasSuffix(d, " @ a1b2c3d (v9)") {
		t.Fatalf("detail (%d bytes) %q", len(d), d)
	}
	// A recorder that fails fails the hook (the store then stops the change).
	rec.err = errors.New("disk full")
	if err := f("created", long, "web"); err == nil {
		t.Fatal("the hook swallowed the recorder's error")
	}
}

// A check refused as busy is a 429 that keeps its code and its words.
func TestLibraryAPICheckBusyIs429(t *testing.T) {
	g := newLibRig(t)
	g.lib.checkErr = fmt.Errorf("wrapped: %w", &library.Refusal{Code: "busy", Text: library.BusyText})
	w := g.call("POST", "/api/library/check", `{"address":"https://example.com"}`)
	code, msg := libErr(t, w)
	if w.Code != http.StatusTooManyRequests || code != "busy" || msg != "CuliBox is already checking other addresses. Try again in a minute." {
		t.Fatalf("%d code %q msg %q", w.Code, code, msg)
	}
}

func TestLibraryAPIListShowsAuthAndToken(t *testing.T) {
	g := newLibRig(t)
	g.lib.entries = []library.Entry{
		{Name: "docs-kb", Kind: library.KindMCP, Origin: library.OriginAdded,
			Source: library.Source{Type: "url", URL: "https://docs.example.com/mcp"}, Needs: library.Needs{Hosts: []string{"docs.example.com"}}},
		{Name: "api-kb", Kind: library.KindMCP, Origin: library.OriginAdded,
			Source: library.Source{Type: "url", URL: "https://api.example.com/mcp"},
			Needs:  library.Needs{Hosts: []string{"api.example.com"}, Auth: library.AuthBearer, Token: "api-token"}},
	}
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credBearer))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Entries) != 2 {
		t.Fatalf("%v %s", err, w.Body)
	}
	byName := map[string]map[string]any{}
	for _, e := range got.Entries {
		byName[e["name"].(string)] = e
	}
	if e := byName["api-kb"]; e["auth"] != "bearer" || e["token"] != "api-token" {
		t.Errorf("api-kb: auth = %v, token = %v", e["auth"], e["token"])
	}
	for _, k := range []string{"auth", "token"} {
		if v, has := byName["docs-kb"][k]; has {
			t.Errorf("docs-kb has %s = %v, want it absent", k, v)
		}
	}
}

// The add body's token reaches the service, with the request's context and the
// same 90 s bound as a check; the refusals of the token step have their codes.
func TestLibraryAPIAddBearerCodes(t *testing.T) {
	g := newLibRig(t)
	g.lib.addRes = []library.Entry{{Name: "kb", Kind: library.KindMCP}}
	w := g.call("POST", "/api/library/add", `{"check":"c1","name":"kb","token":"docs"}`)
	if w.Code != 201 || g.lib.addPick.Token != "docs" || g.lib.addPick.Name != "kb" {
		t.Fatalf("%d %s pick %+v", w.Code, w.Body, g.lib.addPick)
	}
	dl, ok := g.lib.addCtx.Deadline()
	if !ok || time.Until(dl) > libraryCheckTimeout || time.Until(dl) < libraryCheckTimeout-10*time.Second {
		t.Fatalf("the add ran with deadline %v (ok %v), want about %v from now", dl, ok, libraryCheckTimeout)
	}
	g.lib.addRes = nil
	for _, c := range []struct {
		code   string
		status int
	}{
		{"auth_form", 422}, {"token_refused", 422}, {"token_check_failed", 422}, {"token_choice", 422},
		{"store_locked", 423}, {"busy", 429},
	} {
		text := "words for " + c.code
		g.lib.addErr = fmt.Errorf("wrapped: %w", &library.Refusal{Code: c.code, Text: text})
		w := g.call("POST", "/api/library/add", `{"check":"c1","name":"kb","token":"docs"}`)
		if code, msg := libErr(t, w); w.Code != c.status || code != c.code || msg != text {
			t.Errorf("%s: %d code %q msg %q", c.code, w.Code, code, msg)
		}
	}
}

// A check that asks for a token is answered like any other check: 200 with
// auth "bearer" and the token entries that may be sent to the host. A
// bearer check with no candidate sends "tokens": [] (the page draws its
// "Add a token" line from it).
func TestLibraryCheckBearerAnswersTokens(t *testing.T) {
	g := newLibRig(t)
	g.lib.checkRes = library.CheckResult{Check: "c1", Kind: library.KindMCP, URL: "https://docs.example.com/mcp",
		Host: "docs.example.com", Auth: library.AuthBearer, Tokens: []library.TokenChoice{{Name: "docs", Label: "Docs"}}}
	w := g.call("POST", "/api/library/check", `{"address":"https://docs.example.com/mcp"}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got struct {
		Check  string `json:"check"`
		Kind   string `json:"kind"`
		Host   string `json:"host"`
		Auth   string `json:"auth"`
		Tokens []struct {
			Name  string `json:"name"`
			Label string `json:"label"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Check != "c1" || got.Kind != "mcp" || got.Host != "docs.example.com" || got.Auth != "bearer" ||
		len(got.Tokens) != 1 || got.Tokens[0].Name != "docs" || got.Tokens[0].Label != "Docs" {
		t.Errorf("reply %+v", got)
	}
	// No token lists the host: the list is there and empty.
	g.lib.checkRes = library.CheckResult{Check: "c3", Kind: library.KindMCP, URL: "https://docs.example.com/mcp",
		Host: "docs.example.com", Auth: library.AuthBearer, Tokens: []library.TokenChoice{}}
	w = g.call("POST", "/api/library/check", `{"address":"https://docs.example.com/mcp"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"tokens":[]`) || !strings.Contains(w.Body.String(), `"auth":"bearer"`) {
		t.Errorf("no candidate: %d %s", w.Code, w.Body)
	}
	// A plain MCP check is unchanged: no auth, no tokens.
	g.lib.checkRes = library.CheckResult{Check: "c2", Kind: library.KindMCP, URL: "https://docs.example.com/mcp", Host: "docs.example.com"}
	w = g.call("POST", "/api/library/check", `{"address":"https://docs.example.com/mcp"}`)
	if w.Code != 200 || strings.Contains(w.Body.String(), "auth") || strings.Contains(w.Body.String(), "tokens") {
		t.Fatalf("a plain check: %d %s", w.Code, w.Body)
	}
}

func TestLibraryAuditRowBearer(t *testing.T) {
	rec := &fakeCredRec{}
	f := LibraryAudit(rec)
	e := library.Entry{Name: "kb", Kind: library.KindMCP, Source: library.Source{Type: "url", URL: "https://docs.example.com/mcp?x=1"},
		Needs: library.Needs{Hosts: []string{"docs.example.com"}, Auth: library.AuthBearer, Token: "docs-token"}}
	if err := f("created", e, "web"); err != nil {
		t.Fatal(err)
	}
	want := broker.CredEvent{Action: "created", Kind: "library", Name: "mcp/kb", Actor: "web", Detail: "docs.example.com @ live service \u00b7 token docs-token"}
	if len(rec.events) != 1 || rec.events[0] != want {
		t.Fatalf("%+v, want %+v", rec.events, want)
	}
	// Capped as today: the host is cut, the token name stays; 200 bytes at most.
	rec.events = nil
	e.Source.URL = "https://" + strings.Repeat("h", 150) + ".example.com/mcp"
	e.Needs.Token = strings.Repeat("t", 63)
	if err := f("created", e, "web"); err != nil {
		t.Fatal(err)
	}
	if d := rec.events[0].Detail; len(d) > 200 || !strings.HasSuffix(d, " @ live service \u00b7 token "+strings.Repeat("t", 63)) {
		t.Fatalf("detail (%d bytes) %q", len(d), d)
	}
}

func TestLibraryEntryViewTokenForm(t *testing.T) {
	var sentry library.Entry
	for _, e := range library.Shipped() {
		if e.Name == "sentry" {
			sentry = e
		}
	}
	v := libraryView(sentry, nil)
	if v.TokenForm == nil {
		t.Fatal("shipped sentry has no token_form")
	}
	var tile credtemplates.Template
	for _, c := range credtemplates.All() {
		if c.ID == "sentry" {
			tile = c
		}
	}
	if !reflect.DeepEqual(v.TokenForm.Fields, tile.Fields) || !reflect.DeepEqual(v.TokenForm.Values, tile.Values) {
		t.Fatalf("token_form differs from the tile:\n got %+v\nwant %+v", v.TokenForm, tile)
	}
	b, _ := json.Marshal(v)
	if !strings.Contains(string(b), `"token_form":{`) {
		t.Fatalf("not on the wire: %s", b)
	}

	url := library.Entry{Name: "docs-kb", Kind: library.KindMCP, Origin: library.OriginAdded,
		Source: library.Source{Type: "url", URL: "https://docs.example.com/mcp"}}
	b, _ = json.Marshal(libraryView(url, nil))
	if strings.Contains(string(b), "token_form") {
		t.Fatalf("a url entry has a token_form: %s", b)
	}
}

func TestLibraryCheckBodyPlugin(t *testing.T) {
	g := newLibRig(t)
	g.lib.checkRes = library.CheckResult{Kind: library.KindPlugin, Check: "c1"}
	for _, c := range []struct {
		body string
		want library.CheckRequest
	}{
		{`{"address":"https://github.com/o/r"}`, library.CheckRequest{Address: "https://github.com/o/r"}},
		{`{"address":"https://github.com/o/r","plugin":"fmt-tools"}`, library.CheckRequest{Address: "https://github.com/o/r", Plugin: "fmt-tools"}},
		{`{"address":"https://github.com/o/r","skills":true}`, library.CheckRequest{Address: "https://github.com/o/r", Skills: true}},
		{`{"address":"https://github.com/o/r","plugin":"p","skills":true}`, library.CheckRequest{Address: "https://github.com/o/r", Plugin: "p", Skills: true}},
	} {
		c.want.Actor = storeActor
		g.lib.checkReq = library.CheckRequest{}
		if w := g.call("POST", "/api/library/check", c.body); w.Code != 200 {
			t.Fatalf("%s: %d %s", c.body, w.Code, w.Body)
		}
		if g.lib.checkReq != c.want {
			t.Errorf("%s: request %+v, want %+v", c.body, g.lib.checkReq, c.want)
		}
	}
	// The strict decoder still refuses what the contract does not name.
	for _, b := range []string{`{"address":"x","plugin":1}`, `{"address":"x","skills":"yes"}`, `{"address":"x","plugins":"a"}`} {
		if w := g.call("POST", "/api/library/check", b); w.Code != 400 {
			t.Errorf("body %s: %d", b, w.Code)
		}
	}
	// The answers the plugin path adds: no_plugin and plugin_elsewhere are 422
	// with their own words, a name clash is not among them.
	for _, code := range []string{"plugin_elsewhere", "no_plugin", "too_large", "unsafe_content"} {
		g.lib.checkErr = &library.Refusal{Code: code, Text: "words for " + code}
		w := g.call("POST", "/api/library/check", `{"address":"https://example.com","plugin":"p"}`)
		if gotCode, msg := libErr(t, w); w.Code != 422 || gotCode != code || msg != "words for "+code {
			t.Errorf("%s: %d code %q msg %q", code, w.Code, gotCode, msg)
		}
	}
	// A marketplace answer goes out as the service made it.
	g.lib.checkErr = nil
	g.lib.checkRes = library.CheckResult{Kind: "marketplace", Marketplace: "acme", SkillCount: 2,
		Plugins: []library.MarketRow{{Name: "a", OK: true}}}
	w := g.call("POST", "/api/library/check", `{"address":"https://github.com/o/r"}`)
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got["kind"] != "marketplace" || got["skills"] != float64(2) || got["check"] != "" {
		t.Errorf("%d %s (%v)", w.Code, w.Body, err)
	}
}

func TestLibraryAddPluginBrowserOnly(t *testing.T) {
	g := newLibRig(t)
	body := `{"check":"c1","plugin":"fmt-tools"}`
	for name, r := range map[string]*http.Request{
		"bearer":         storeReq("POST", "/api/library/add", body, "http://"+host, credBearer),
		"no credential":  storeReq("POST", "/api/library/add", body, "http://"+host, credNone),
		"foreign origin": storeReq("POST", "/api/library/add", body, "https://evil.example", credCookie),
		"no origin":      storeReq("POST", "/api/library/add", body, "", credCookie),
	} {
		if w := do(g.s.handleLibrarySub, r); w.Code != 403 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if c := g.lib.called(); len(c) != 0 {
		t.Fatalf("a refused request reached the service: %v", c)
	}
	g.lib.addRes = []library.Entry{{Name: "fmt-tools", Kind: library.KindPlugin}}
	w := g.call("POST", "/api/library/add", body)
	if w.Code != 201 || strings.TrimSpace(w.Body.String()) != `{"added":[{"kind":"plugin","name":"fmt-tools"}]}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if g.lib.addPick.Plugin != "fmt-tools" || g.lib.addActor != storeActor {
		t.Errorf("pick %+v actor %q", g.lib.addPick, g.lib.addActor)
	}
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{&library.Refusal{Code: "name_taken", Text: "x"}, 409, "name_taken"},
		{&library.Refusal{Code: "too_many", Text: "x"}, 422, "too_many"},
		{&library.Refusal{Code: "no_plugin", Text: "x"}, 422, "no_plugin"},
		{library.ErrCheckExpired, 410, "check_expired"},
		{library.ErrNewerFile, 409, "library_newer"},
		{library.ErrCorrupt, 409, "library_damaged"},
	} {
		g.lib.addErr = c.err
		w := g.call("POST", "/api/library/add", body)
		if code, _ := libErr(t, w); w.Code != c.status || code != c.code {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body)
		}
	}
}

func TestLibraryEntryRefPlugin(t *testing.T) {
	if !libraryEntryRef("plugin", "fmt-tools") || libraryEntryRef("plugin", "Bad Name") || libraryEntryRef("plugins", "fmt-tools") || libraryEntryRef("marketplace", "x") {
		t.Error("libraryEntryRef(plugin, ...) is wrong")
	}
	g := newLibRig(t)
	g.lib.file = []byte("# hooks\n")
	w := do(g.s.handleLibrarySub, storeReq("GET", "/api/library/entries/plugin/fmt-tools/file?path=hooks/hooks.json", "", "", credBearer))
	if w.Code != 200 || w.Body.String() != string(g.lib.file) || g.lib.filePath != "hooks/hooks.json" {
		t.Fatalf("%d %q path %q", w.Code, w.Body, g.lib.filePath)
	}
	if c := g.lib.called(); !slices.Equal(c, []string{"file plugin/fmt-tools"}) {
		t.Errorf("calls %v", c)
	}
	// The staged file of a plugin check goes through the same route as a skill's.
	g.lib.staged = []byte("{}")
	w = do(g.s.handleLibrarySub, storeReq("GET", "/api/library/check/c1/file?path=fmt-tools/hooks/hooks.json", "", "", credCookie))
	if w.Code != 200 || g.lib.stagedPath != "fmt-tools/hooks/hooks.json" {
		t.Errorf("%d %s path %q", w.Code, w.Body, g.lib.stagedPath)
	}
	// An unlisted plugin is not in the library: removing it is a 404 without a store call.
	w = g.call("DELETE", "/api/library/entries/plugin/nope", "")
	if w.Code != 404 {
		t.Errorf("remove of an unknown plugin: %d %s", w.Code, w.Body)
	}
}

// pluginTestEntry is a plugin of the library with every part kind, for the
// list view tests.
func pluginTestEntry() library.Entry {
	commit := strings.Repeat("c", 40)
	return library.Entry{Name: "fmt-tools", Kind: library.KindPlugin, Origin: library.OriginAdded, Description: "Formatters",
		Source: library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "plugins/fmt-tools"},
		Version: library.Version{Commit: commit, Inventory: &library.Inventory{
			Files:   []library.FileRec{{Path: ".claude-plugin/plugin.json"}, {Path: "bin/fmt.sh"}},
			Scripts: []string{"bin/fmt.sh"},
			Plugin: &library.PluginParts{
				Manifest: []string{"name"},
				Skills:   []library.PartRec{{Name: "a", Path: "skills/a/SKILL.md", Extra: []string{"allowed-tools"}}},
				Commands: []library.PartRec{{Name: "c1", Path: "commands/c1.md", Extra: []string{"allowed-tools", "model"}}, {Name: "c2", Path: "commands/c2.md", Extra: []string{}}},
				Agents:   []library.PartRec{},
				Hooks: []library.HookRec{
					{Event: "PreToolUse", Type: "command", Command: "x", Path: "hooks/hooks.json", Approves: true},
					{Event: "SessionStart", Type: "command", Command: "y", Path: "hooks/hooks.json"}},
				MCP: []library.ServerRec{
					{Name: "docs", Type: "http", Host: "docs.example.com", Config: json.RawMessage(`{}`)},
					{Name: "local", Type: "stdio", Command: "node", Config: json.RawMessage(`{}`), LeftOut: "its command is not in the image"}},
				LSP:      []library.ServerRec{{Name: "go", Command: "gopls", Config: json.RawMessage(`{}`)}},
				Programs: []library.ProgramRec{{Kind: "bin", Path: "bin/fmt"}, {Kind: "monitor", Path: "monitors/m.json", Command: "tail -f x"}},
				Asks:     []string{"token"},
				Other:    []string{"themes", "settings.env"},
			}}}}
}

func TestLibraryListShowsPlugin(t *testing.T) {
	g := newLibRig(t)
	g.project(t, "alpha", config.LibraryPick{Kind: "plugin", Name: "fmt-tools"})
	g.lib.entries = []library.Entry{pluginTestEntry()}
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credBearer))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Entries) != 1 {
		t.Fatalf("%v %s", err, w.Body)
	}
	want := map[string]any{"name": "fmt-tools", "kind": "plugin", "origin": "added", "description": "Formatters",
		"source":  map[string]any{"type": "git", "repo": "https://github.com/o/r", "path": "plugins/fmt-tools"},
		"version": map[string]any{"commit": strings.Repeat("c", 40)},
		"scripts": float64(1),
		// Manifest Other plus every part's header keys, de-duplicated and sorted.
		"extra": []any{"allowed-tools", "model", "settings.env", "themes"},
		"on_in": []any{"alpha"},
		"plugin": map[string]any{
			"skills": float64(1), "commands": float64(2), "agents": float64(0),
			"hooks":    []any{"PreToolUse", "SessionStart"},
			"approves": true,
			"mcp": []any{
				map[string]any{"name": "docs", "host": "docs.example.com"},
				map[string]any{"name": "local", "left_out": "its command is not in the image"}},
			"lsp": float64(1),
			"programs": []any{
				map[string]any{"kind": "bin", "path": "bin/fmt"},
				map[string]any{"kind": "monitor", "path": "monitors/m.json", "command": "tail -f x"}},
			"runs": true, "manifest": true,
		}}
	if !reflect.DeepEqual(got.Entries[0], want) {
		t.Errorf("plugin row:\n got %v\nwant %v", got.Entries[0], want)
	}
}

func TestLibraryListPluginEmptyListsAreNotNull(t *testing.T) {
	g := newLibRig(t)
	g.lib.entries = []library.Entry{{Name: "bare", Kind: library.KindPlugin, Origin: library.OriginAdded,
		Source:  library.Source{Type: "git", Repo: "https://github.com/o/r"},
		Version: library.Version{Commit: strings.Repeat("d", 40), Inventory: &library.Inventory{Plugin: &library.PluginParts{}}}}}
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credBearer))
	if !strings.Contains(w.Body.String(), `"plugin":{"skills":0,"commands":0,"agents":0,"hooks":[],"approves":false,"mcp":[],"lsp":0,"programs":[],"runs":false,"manifest":false}`) {
		t.Fatalf("%s", w.Body)
	}
}

// TestLibraryListPluginManifestFollowsTheFile: the list says whether the stored plugin has its own plugin.json (the file is optional), so
// the page offers View only when it is there.
func TestLibraryListPluginManifestFollowsTheFile(t *testing.T) {
	g := newLibRig(t)
	with := pluginTestEntry()
	without := pluginTestEntry()
	without.Name = "no-manifest"
	without.Version.Inventory = &library.Inventory{Files: []library.FileRec{{Path: "skills/a/SKILL.md"}, {Path: "plugin.json"}}, Plugin: &library.PluginParts{}}
	g.lib.entries = []library.Entry{with, without}
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credBearer))
	var got struct {
		Entries []struct {
			Name   string `json:"name"`
			Plugin struct {
				Manifest *bool `json:"manifest"`
			} `json:"plugin"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Entries) != 2 {
		t.Fatalf("%v %s", err, w.Body)
	}
	for _, e := range got.Entries {
		if e.Plugin.Manifest == nil {
			t.Fatalf("%s: no manifest field in %s", e.Name, w.Body)
		}
		if want := e.Name == "fmt-tools"; *e.Plugin.Manifest != want {
			t.Errorf("%s: manifest = %v, want %v", e.Name, *e.Plugin.Manifest, want)
		}
	}
}

func TestLibraryListPluginApprovesBySetting(t *testing.T) {
	g := newLibRig(t)
	e := pluginTestEntry()
	e.Version.Inventory.Plugin.Hooks = nil
	e.Version.Inventory.Plugin.Other = []string{"settings.permissions"}
	g.lib.entries = []library.Entry{e}
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credBearer))
	if !strings.Contains(w.Body.String(), `"hooks":[],"approves":true`) {
		t.Fatalf("%s", w.Body)
	}
}

// A skill row is byte for byte what the base sent: no plugin key, no new field.
func TestLibraryListSkillUnchanged(t *testing.T) {
	g := newLibRig(t)
	g.lib.entries = []library.Entry{{Name: "pre-flight", Kind: library.KindSkill, Origin: library.OriginAdded,
		Source:  library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "skills/pre-flight"},
		Version: library.Version{Commit: strings.Repeat("a", 40), Inventory: &library.Inventory{Scripts: []string{"a.sh"}, Extra: []string{"allowed-tools"}}}}}
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credBearer))
	want := `{"entries":[{"name":"pre-flight","kind":"skill","origin":"added","source":{"type":"git","repo":"https://github.com/o/r","path":"skills/pre-flight"},` +
		`"version":{"commit":"` + strings.Repeat("a", 40) + `"},"scripts":1,"extra":["allowed-tools"],"on_in":[]}]}`
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Fatalf("skill row\n%s\nwant\n%s", got, want)
	}
}

func TestLibraryAuditPluginDetail(t *testing.T) {
	rec := &fakeCredRec{}
	f := LibraryAudit(rec)
	commit := strings.Repeat("a1b2c3d4", 5)
	e := library.Entry{Name: "fmt-tools", Kind: library.KindPlugin, Source: library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "plugins/fmt-tools"}, Version: library.Version{Commit: commit}}
	if err := f("created", e, "web"); err != nil {
		t.Fatal(err)
	}
	want := broker.CredEvent{Action: "created", Kind: "library", Name: "plugin/fmt-tools", Actor: "web", Detail: "github.com/o/r plugins/fmt-tools @ a1b2c3d"}
	if len(rec.events) != 1 || rec.events[0] != want {
		t.Fatalf("%+v, want %+v", rec.events, want)
	}
}

// Final review item 6: the row's hook events are named once each, however
// many hooks of one event the plugin has (header hooks included).
func TestLibraryListPluginHookEventsOnce(t *testing.T) {
	g := newLibRig(t)
	e := pluginTestEntry()
	e.Version.Inventory.Plugin.Hooks = []library.HookRec{
		{Event: "PreToolUse", Type: "command", Command: "a", Path: "hooks/hooks.json", Approves: true},
		{Event: "PreToolUse", Type: "command", Command: "b", Path: "hooks/hooks.json", Approves: true},
		{Event: "SessionStart", Type: "command", Command: "c", Path: "hooks/hooks.json"},
		{Event: "header", Type: "header", Path: "commands/c1.md", Approves: true},
		{Event: "header", Type: "header", Path: "skills/a/SKILL.md", Approves: true},
	}
	g.lib.entries = []library.Entry{e}
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credBearer))
	if !strings.Contains(w.Body.String(), `"hooks":["PreToolUse","SessionStart","header"],"approves":true`) {
		t.Fatalf("%s", w.Body)
	}
}

// Task A4: an app of the catalog is listed as a read-only entry (kind app,
// source builtin, origin shipped); the page cannot remove it, and no route
// offers an update of it (Service.File and VersionDir refuse the kind in internal/library).
func TestLibraryAPIListsACatalogAppReadOnly(t *testing.T) {
	g := newLibRig(t)
	g.withStore(t)
	g.lib.st.SetCatalog(func() []library.CatalogApp {
		return []library.CatalogApp{{Name: "weekly", Summary: "A weekly report", Version: "1.0.0"}}
	})
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credBearer))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), `"name":"weekly","kind":"app","origin":"shipped","description":"A weekly report","source":{"type":"builtin"},"version":{"label":"1.0.0"}`) {
		t.Fatalf("the app row: %s", w.Body)
	}
	w = g.call("DELETE", "/api/library/entries/app/weekly", "")
	if code, msg := libErr(t, w); w.Code != 403 || code != "shipped" || msg != libShippedMsg {
		t.Fatalf("remove an app: %d %s", w.Code, w.Body)
	}
	if w = g.call("GET", "/api/library/entries/app/weekly/update", ""); w.Code != 404 {
		t.Errorf("an app has no update: %d %s", w.Code, w.Body)
	}
}

// The Library token step and the Credentials tile are one form, so a recipe
// with kinds shows the kind select, the cloud ID field and the hints in both
// (#460).
func TestLibraryEntryViewTokenFormHasKinds(t *testing.T) {
	var atl library.Entry
	for _, e := range library.Shipped() {
		if e.Name == "atlassian" {
			atl = e
		}
	}
	v := libraryView(atl, nil)
	if v.TokenForm == nil {
		t.Fatal("shipped atlassian has no token_form")
	}
	var tile credtemplates.Template
	for _, c := range credtemplates.All() {
		if c.ID == "atlassian" {
			tile = c
		}
	}
	if !reflect.DeepEqual(*v.TokenForm, tile) {
		t.Fatalf("token_form differs from the tile:\n got %+v\nwant %+v", v.TokenForm, tile)
	}
	b, _ := json.Marshal(v)
	for _, want := range []string{`"key":"kind"`, `"value":"detect"`, `"key":"cloud_id"`, `"when":{"key":"kind","values":["jira-scoped","confluence-scoped"]}`, `"value_hint":`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("token_form lacks %s: %s", want, b)
		}
	}
}

// A tool row says what it pins. Its state on this computer is not filled yet.
func TestLibraryAPIListShowsTool(t *testing.T) {
	g := newLibRig(t)
	g.project(t, "zeta", config.LibraryPick{Kind: "tool", Name: "opentofu"})
	published := time.Now().Add(-13 * 24 * time.Hour).UTC().Truncate(time.Second)
	tool := library.ToolSpec{
		Version: "1.2.3",
		Files: []library.ToolFile{{Arch: "amd64", URL: "https://downloads.example.com/v1.2.3/tofu_amd64.tar.gz",
			SHA256: strings.Repeat("a", 64), Size: 10, Format: "tar.gz"}},
		Programs:  []library.ToolProgram{{Name: "tofu", Path: "tofu"}},
		Published: published,
		Hosts:     []string{"registry.example.com"},
		Notice:    "no_signin",
	}
	old := tool
	old.Published, old.Hosts, old.Notice = time.Now().Add(-15*24*time.Hour), nil, ""
	g.lib.entries = []library.Entry{
		{Name: "opentofu", Kind: library.KindTool, Origin: library.OriginShipped, Description: "Plan and apply infrastructure from code",
			Source: library.Source{Type: library.SourceRelease}, Tool: &tool},
		{Name: "older", Kind: library.KindTool, Origin: library.OriginAdded, Source: library.Source{Type: library.SourceRelease}, Tool: &old},
	}
	w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credBearer))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Entries) != 2 {
		t.Fatalf("%v %s", err, w.Body)
	}
	want := map[string]any{"name": "opentofu", "kind": "tool", "origin": "shipped", "description": "Plan and apply infrastructure from code",
		"source": map[string]any{"type": "release"}, "version": map[string]any{}, "scripts": float64(0), "extra": []any{}, "on_in": []any{"zeta"},
		"tool": map[string]any{"version": "1.2.3", "installer": "release", "host": "downloads.example.com", "programs": []any{"tofu"},
			"hosts": []any{"registry.example.com"}, "notice": "no_signin", "published": published.Format(time.RFC3339), "recent": true}}
	if !reflect.DeepEqual(got.Entries[0], want) {
		t.Errorf("opentofu:\n got %v\nwant %v", got.Entries[0], want)
	}
	older, _ := got.Entries[1]["tool"].(map[string]any)
	if older["recent"] != false || !reflect.DeepEqual(older["hosts"], []any{}) {
		t.Errorf("older: %v", older)
	}
}

// A tool's audit row names where it is downloaded from and its exact version,
// never "live service".
func TestLibraryAuditSourceTool(t *testing.T) {
	e := library.Entry{Name: "opentofu", Kind: library.KindTool, Source: library.Source{Type: library.SourceRelease},
		Tool: &library.ToolSpec{Version: "1.2.3", Files: []library.ToolFile{{Arch: "amd64", URL: "https://downloads.example.com/v1.2.3/tofu.tar.gz"}}}}
	rec := &fakeCredRec{}
	if err := LibraryAudit(rec)("created", e, "web"); err != nil {
		t.Fatal(err)
	}
	want := broker.CredEvent{Action: "created", Kind: "library", Name: "tool/opentofu", Actor: "web", Detail: "downloads.example.com @ 1.2.3"}
	if len(rec.events) != 1 || rec.events[0] != want {
		t.Errorf("%+v, want %+v", rec.events, want)
	}
}

func libFolder(name, path string) library.Entry {
	return library.Entry{Name: name, Kind: library.KindFolder, Origin: library.OriginAdded,
		Source: library.Source{Type: library.SourceFolder, Path: path}}
}

func TestLibraryListFolderView(t *testing.T) {
	g := newLibRig(t)
	base := t.TempDir()
	tools, empty := base+"/tools", base+"/empty"
	for _, d := range []string{tools, empty} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(tools+"/deploy.sh", []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	g.lib.entries = []library.Entry{libFolder("tools", tools), libFolder("empty", empty), libFolder("gone", base+"/gone"),
		{Name: "docs", Kind: library.KindMCP, Origin: library.OriginAdded, Source: library.Source{Type: "url", URL: "https://docs.example.com/mcp"}}}
	g.project(t, "ops", config.LibraryPick{Kind: "folder", Name: "tools"})

	rows := func() map[string]map[string]any {
		t.Helper()
		w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credCookie))
		out := map[string]map[string]any{}
		for _, e := range decodeAny(t, w)["entries"].([]any) {
			m := e.(map[string]any)
			out[m["name"].(string)] = m
		}
		return out
	}
	got := rows()
	for name, want := range map[string]struct {
		path     string
		programs float64
	}{"tools": {tools, 1}, "empty": {empty, 0}, "gone": {base + "/gone", -1}} {
		if e := got[name]; e["kind"] != "folder" || e["path"] != want.path || e["programs"] != want.programs {
			t.Errorf("%s = %v, want %+v", name, e, want)
		}
	}
	if on := got["tools"]["on_in"]; !reflect.DeepEqual(on, []any{"ops"}) {
		t.Errorf("on_in = %v", on)
	}
	for _, k := range []string{"path", "programs"} {
		if v, ok := got["docs"][k]; ok {
			t.Errorf("an MCP server has %s = %v", k, v)
		}
	}

	// Live: read at every list.
	if err := os.WriteFile(empty+"/new", nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if n := rows()["empty"]["programs"]; n != 1.0 {
		t.Errorf("programs after one was added = %v", n)
	}
	// Not known: sent, and neither a number nor "gone".
	b, err := json.Marshal(libraryFolderView(libFolder("tools", tools), nil, nil))
	if err != nil || !strings.Contains(string(b), `"programs":null`) {
		t.Errorf("a folder that did not answer = %s, %v", b, err)
	}
}

func TestAuditFolderSource(t *testing.T) {
	rec := &fakeCredRec{}
	f := LibraryAudit(rec)
	long := "/srv/" + strings.Repeat("é", 200)
	exact := "/srv/" + strings.Repeat("x", 195)
	for _, c := range []struct{ action, path, want string }{
		{"created", "/srv/my tools", "/srv/my tools"},
		{"deleted", "/srv/my tools", "/srv/my tools"},
		// What would turn or hide the text is written out.
		{"created", "/srv/a\u202egnp.sh", `/srv/a\xe2\x80\xaegnp.sh`},
		{"deleted", "/srv/a\u200bb", `/srv/a\xe2\x80\x8bb`},
		// 200 bytes at most, the mark included, never a part of a letter or of
		// what stands for one.
		{"created", exact, exact},
		{"created", exact + "x", exact[:197] + "…"},
		{"created", long, long[:197] + "…"},
		{"created", exact[:190] + "\u202e" + exact, exact[:190] + "…"},
	} {
		rec.events = nil
		if err := f(c.action, libFolder("tools", c.path), "web"); err != nil {
			t.Fatal(err)
		}
		want := broker.CredEvent{Action: c.action, Kind: "library", Name: "folder/tools", Actor: "web", Detail: c.want}
		if len(rec.events) != 1 || rec.events[0] != want {
			t.Errorf("%s %s: %+v, want %+v", c.action, c.path, rec.events, want)
		}
	}
}

// What the page keeps its dialog open for: a 409 for the name, a 422 for the
// folder, both with the words to show.
func TestLibraryAPIFolderRefusals(t *testing.T) {
	g := newLibRig(t)
	for code, status := range map[string]int{
		"folder_path": 422, "folder_file": 422, "folder_unsafe": 422, "folder_writable": 422, "folder_same": 422,
		"folder_overlap": 422, "folder_not_checked": 422, "name_taken": 409, "bad_name": 409,
	} {
		ref := &library.Refusal{Code: code, Text: "words for " + code}
		g.lib.checkErr, g.lib.addErr = ref, ref
		for path, body := range map[string]string{"/api/library/check": `{"address":"/srv/tools"}`, "/api/library/add": `{"check":"c1","name":"tools"}`} {
			w := g.call("POST", path, body)
			if c, msg := libErr(t, w); w.Code != status || c != code || msg != ref.Text {
				t.Errorf("%s %s = %d %s %q", path, code, w.Code, c, msg)
			}
		}
	}
}

// A view reads the user's live folder, which can be on a disk that hangs.
func TestLibraryStagedFileHasATimeLimit(t *testing.T) {
	g := newLibRig(t)
	g.call("GET", "/api/library/check/c1/file?path=x", "")
	at, ok := g.lib.ctx.Deadline()
	if left := time.Until(at); !ok || left > libraryViewTimeout {
		t.Errorf("deadline in %v, %v; want at most %v", left, ok, libraryViewTimeout)
	}
}

func TestFolderIsNotUpdatable(t *testing.T) {
	if libraryUpdatable(library.KindFolder) {
		t.Error("a folder has updates")
	}
}

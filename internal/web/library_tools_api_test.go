package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/toolstore"
)

type fakeLibraryTools struct {
	calls   []string
	err     error
	res     library.CheckResult
	running *library.RunningCheck
	log     []string
	states  map[string]library.ToolState
	mcp     library.ToolMCPPick

	onRemove func()
	removed  bool // before returned nil
}

func (f *fakeLibraryTools) RemoveTool(n, actor string, before func() error) error {
	if err := f.call("remove", n, actor); err != nil {
		return err
	}
	if f.onRemove != nil {
		f.onRemove()
	}
	if err := before(); err != nil {
		return err
	}
	f.removed = true
	return nil
}

func (f *fakeLibraryTools) call(s ...string) error {
	f.calls = append(f.calls, strings.Join(s, " "))
	return f.err
}
func (f *fakeLibraryTools) CheckState(id string) (library.CheckResult, error) {
	return f.res, f.call("state", id)
}
func (f *fakeLibraryTools) CancelCheck(id string) error { return f.call("cancel check", id) }
func (f *fakeLibraryTools) RunningCheck() (library.RunningCheck, bool) {
	if f.running == nil {
		return library.RunningCheck{}, false
	}
	return *f.running, true
}
func (f *fakeLibraryTools) InstallTool(n, actor string) error   { return f.call("install", n, actor) }
func (f *fakeLibraryTools) CancelTool(n string) error           { return f.call("cancel", n) }
func (f *fakeLibraryTools) UninstallTool(n, actor string) error { return f.call("uninstall", n, actor) }
func (f *fakeLibraryTools) ToolLog(n string) ([]string, error)  { return f.log, f.call("log", n) }
func (f *fakeLibraryTools) AddToolMCP(tool string, p library.ToolMCPPick, actor string) (library.Entry, error) {
	f.mcp = p
	return library.Entry{Name: p.Name, Kind: library.KindMCP}, f.call("mcp", tool, actor)
}
func (f *fakeLibraryTools) ToolStates() map[string]library.ToolState {
	return f.states
}

var toolRoutes = []struct{ method, path, call string }{
	{"POST", "/api/library/entries/tool/tofu/install", "install tofu web"},
	{"POST", "/api/library/entries/tool/tofu/uninstall", "uninstall tofu web"},
	{"POST", "/api/library/entries/tool/tofu/cancel", "cancel tofu"},
	{"GET", "/api/library/entries/tool/tofu/log", "log tofu"},
	{"GET", "/api/library/check/abc", "state abc"},
	{"DELETE", "/api/library/check/abc", "cancel check abc"},
}

// toolReq is a request as the page's own browser sends it.
func toolReq(method, path string) *http.Request {
	origin := "http://" + host
	if method == "GET" {
		origin = ""
	}
	return storeReq(method, path, "", origin, credCookie)
}

func TestToolRoutesBrowserOnly(t *testing.T) {
	f := &fakeLibraryTools{log: []string{"a line"}}
	s := &Server{Library: &fakeLibrary{}, LibraryTools: f}
	for _, rt := range toolRoutes {
		reqs := map[string]*http.Request{
			"API token":      storeReq(rt.method, rt.path, "", "http://"+host, credBearer),
			"no credential":  storeReq(rt.method, rt.path, "", "http://"+host, credNone),
			"foreign origin": storeReq(rt.method, rt.path, "", "https://evil.example", credCookie),
		}
		cross := storeReq(rt.method, rt.path, "", "", credCookie)
		cross.Header.Set("Sec-Fetch-Site", "cross-site")
		reqs["cross-site"] = cross
		for name, r := range reqs {
			if w := do(s.handleLibrarySub, r); w.Code != 403 || !strings.Contains(w.Body.String(), libBrowserOnlyMsg) {
				t.Errorf("%s %s as %s: %d %s", rt.method, rt.path, name, w.Code, w.Body)
			}
		}
		if len(f.calls) != 0 {
			t.Fatalf("%s %s: a refused request did %q", rt.method, rt.path, f.calls)
		}
		if w := do(s.handleLibrarySub, toolReq(rt.method, rt.path)); w.Code >= 300 || !slices.Equal(f.calls, []string{rt.call}) {
			t.Errorf("%s %s: %d %s, calls %q", rt.method, rt.path, w.Code, w.Body, f.calls)
		}
		f.calls = nil
		// Another method, and no tool store.
		if w := do(s.handleLibrarySub, toolReq("PUT", rt.path)); w.Code != 405 || !strings.Contains(w.Header().Get("Allow"), rt.method) {
			t.Errorf("PUT %s: %d %v", rt.path, w.Code, w.Header())
		}
		if w := do((&Server{Library: &fakeLibrary{}}).handleLibrarySub, toolReq(rt.method, rt.path)); w.Code != 404 {
			t.Errorf("%s %s without tools: %d", rt.method, rt.path, w.Code)
		}
	}
	for _, p := range []string{"/api/library/check/", "/api/library/entries/tool/tofu/other", "/api/library/entries/tool/Bad_Name/install",
		"/api/library/entries/skill/tofu/install"} {
		if w := do(s.handleLibrarySub, toolReq("POST", p)); w.Code != 404 || len(f.calls) != 0 {
			t.Errorf("%s: %d, calls %q", p, w.Code, f.calls)
		}
	}
}

// The dialog of "Use as an MCP server" (librarytools.js, libtMcp) posts exactly these
// five fields.
func TestToolMCPAddRoutesBrowserOnly(t *testing.T) {
	const path = "/api/library/entries/tool/tofu/mcp"
	const body = `{"tool":"tofu","name":"tofu-mcp","command":"tofu","args":["serve","--stdio"],"provider":"grafana"}`
	origin := "http://" + host
	f := &fakeLibraryTools{}
	s := &Server{Library: &fakeLibrary{}, LibraryTools: f}
	cross := storeReq("POST", path, body, "", credCookie)
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	for name, r := range map[string]*http.Request{"API token": storeReq("POST", path, body, origin, credBearer), "no credential": storeReq("POST", path, body, origin, credNone),
		"foreign origin": storeReq("POST", path, body, "https://evil.example", credCookie), "cross-site": cross} {
		if w := do(s.handleLibrarySub, r); w.Code != 403 || !strings.Contains(w.Body.String(), libBrowserOnlyMsg) || len(f.calls) != 0 {
			t.Errorf("%s: %d %s, calls %q", name, w.Code, w.Body, f.calls)
		}
	}
	if w := do(s.handleLibrarySub, storeReq("GET", path, "", "", credCookie)); w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Errorf("GET: %d %v", w.Code, w.Header())
	}
	if w := do((&Server{Library: &fakeLibrary{}}).handleLibrarySub, storeReq("POST", path, body, origin, credCookie)); w.Code != 404 {
		t.Errorf("without tools: %d", w.Code)
	}
	post := func(body string) *httptest.ResponseRecorder {
		f.calls, f.mcp = nil, library.ToolMCPPick{}
		return do(s.handleLibrarySub, storeReq("POST", path, body, origin, credCookie))
	}
	w := post(body)
	want := library.ToolMCPPick{Name: "tofu-mcp", Command: "tofu", Args: []string{"serve", "--stdio"}, Provider: "grafana", ProviderLabel: "Grafana"}
	if w.Code != 201 || !slices.Equal(f.calls, []string{"mcp tofu web"}) || !reflect.DeepEqual(f.mcp, want) || strings.TrimSpace(w.Body.String()) != `{"added":[{"kind":"mcp","name":"tofu-mcp"}]}` {
		t.Errorf("%d %s, calls %q, pick %+v", w.Code, w.Body, f.calls, f.mcp)
	}
	// "none" in the dialog is an empty provider.
	if w := post(`{"tool":"tofu","name":"x","command":"tofu","args":[],"provider":""}`); w.Code != 201 || f.mcp.Provider != "" || f.mcp.ProviderLabel != "" {
		t.Errorf("no provider: %d, %+v", w.Code, f.mcp)
	}
	if post(`{"tool":"tofu","name":"x","command":"tofu","args":[],"provider":"github"}`); f.mcp.ProviderLabel != "GitHub" {
		t.Errorf("GitHub: %+v", f.mcp)
	}
	for body, code := range map[string]int{
		`{"tool":"k9s","name":"x","command":"tofu","args":[],"provider":""}`:             400,
		`{"tool":"tofu","name":"x","command":"tofu","args":[],"provider":"other"}`:       422,
		`{"tool":"tofu","name":"x","command":"tofu","args":[],"provider":"<b>nope"}`:     422,
		`{"tool":"tofu","name":"x","command":"tofu","args":"serve","provider":""}`:       400,
		`{"tool":"tofu","name":"` + strings.Repeat("x", libraryBodyMax) + `","args":[]}`: 400,
	} {
		if w := post(body); w.Code != code || len(f.calls) != 0 {
			t.Errorf("%.80s: %d %s, calls %q", body, w.Code, w.Body, f.calls)
		}
	}
	// The dialog stays open, with these words, for a 409 or a 422 only.
	f.err = &library.Refusal{Code: "name_taken", Text: "words"}
	if w := post(body); w.Code != 409 || !strings.Contains(w.Body.String(), `"error":"words"`) {
		t.Errorf("a taken name: %d %s", w.Code, w.Body)
	}
	f.err = &library.Refusal{Code: "secret_arg", Text: "words"}
	if w := post(body); w.Code != 422 {
		t.Errorf("a secret: %d", w.Code)
	}
}

func TestToolRouteErrors(t *testing.T) {
	f := &fakeLibraryTools{}
	s := &Server{Library: &fakeLibrary{}, LibraryTools: f}
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{&library.Refusal{Code: "installing", Text: "words"}, 409, "installing"},
		{&library.Refusal{Code: "busy", Text: "words"}, 429, "busy"},
		{&library.Refusal{Code: "no_arch", Text: "words"}, 422, "no_arch"},
		{fmt.Errorf("%w: tool tofu", library.ErrNotFound), 404, "not_found"},
		{errors.New("/a/path"), 500, "failed"},
	} {
		f.err = c.err
		quietLog(t)
		w := do(s.handleLibrarySub, toolReq("POST", "/api/library/entries/tool/tofu/uninstall"))
		var got struct{ Error, Code string }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != c.status || got.Code != c.code || strings.Contains(got.Error, "/a/") {
			t.Errorf("%v: %d %+v %v", c.err, w.Code, got, err)
		}
	}
	f.err = library.ErrCheckExpired
	if w := do(s.handleLibrarySub, toolReq("GET", "/api/library/check/abc")); w.Code != 410 || !strings.Contains(w.Body.String(), "check_expired") {
		t.Errorf("an expired check: %d %s", w.Code, w.Body)
	}
	f.err = library.ErrNotFound
	if w := do(s.handleLibrarySub, toolReq("GET", "/api/library/entries/tool/tofu/log")); w.Code != 404 || !strings.Contains(w.Body.String(), libToolNoLogMsg) {
		t.Errorf("no log: %d %s", w.Code, w.Body)
	}
}

func TestToolLogIsText(t *testing.T) {
	s := &Server{Library: &fakeLibrary{}, LibraryTools: &fakeLibraryTools{log: []string{"<b>one", "two"}}}
	w := do(s.handleLibrarySub, toolReq("GET", "/api/library/entries/tool/tofu/log"))
	if w.Body.String() != "<b>one\ntwo\n" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("%q %v", w.Body, w.Header())
	}
}

func TestToolCheckAndAddBodies(t *testing.T) {
	l := &fakeLibrary{checkRes: library.CheckResult{Check: "abc", Kind: library.KindTool, Tool: &library.CheckTool{State: "working"}}}
	s := &Server{Library: l, LibraryTools: &fakeLibraryTools{res: library.CheckResult{Check: "abc", Kind: library.KindTool,
		Tool: &library.CheckTool{State: "refused", Code: "checksum", Text: "words"}}}}
	post := func(path, body string) *httptest.ResponseRecorder {
		return do(s.handleLibrarySub, storeReq("POST", path, body, "http://"+host, credCookie))
	}
	w := post("/api/library/check", `{"address":"https://example.com/t.zip","fingerprint":"abcd"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"tool":{"state":"working"`) || l.checkReq.Fingerprint != "abcd" || l.checkReq.Actor != storeActor {
		t.Errorf("%d %s, asked %+v", w.Code, w.Body, l.checkReq)
	}
	// The end of a check that was refused is an answer like any other.
	w = do(s.handleLibrarySub, toolReq("GET", "/api/library/check/abc"))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"code":"checksum","text":"words"`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	w = post("/api/library/add", `{"check":"abc","name":"tofu","version":"1.2.3","programs":["tofu","x"]}`)
	if want := (library.AddPick{Name: "tofu", Version: "1.2.3", Programs: []string{"tofu", "x"}}); w.Code != 201 || !reflect.DeepEqual(l.addPick, want) {
		t.Errorf("%d %s, picked %+v", w.Code, w.Body, l.addPick)
	}
}

func TestLibraryListNamesTheRunningCheck(t *testing.T) {
	f := &fakeLibraryTools{states: map[string]library.ToolState{
		"tofu": {State: "failed", FailedCode: "checksum", FailedText: "words"}, "k9s": {State: "ready", Installed: "0.50", NotShared: true}}}
	tool := func(name string) library.Entry {
		return library.Entry{Name: name, Kind: library.KindTool, Source: library.Source{Type: library.SourceRelease}, Tool: &library.ToolSpec{Version: "1"}}
	}
	mcp := library.Entry{Name: "tofu", Kind: library.KindMCP, Source: library.Source{Type: "url", URL: "https://mcp.example.com"}}
	s := &Server{Library: &fakeLibrary{entries: []library.Entry{tool("tofu"), tool("k9s"), mcp}}}
	list := func() string {
		t.Helper()
		w := do(s.handleLibrary, storeReq("GET", "/api/library", "", "", credCookie))
		if w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	if b := list(); strings.Contains(b, `"state"`) || strings.Contains(b, `"checking"`) {
		t.Errorf("without a tool store: %s", b)
	}
	s.LibraryTools = f
	if b := list(); strings.Contains(b, `"checking"`) || !strings.Contains(b, `"state":"failed","failed_code":"checksum","failed_text":"words"`) ||
		!strings.Contains(b, `"state":"ready","installed":"0.50","not_shared":true`) || strings.Count(b, "not_shared") != 1 {
		t.Errorf("%s", b)
	}
	f.running = &library.RunningCheck{ID: "abc", Address: "https://example.com/t.zip"}
	if b := list(); !strings.Contains(b, `"checking":{"id":"abc","address":"https://example.com/t.zip"}`) {
		t.Errorf("%s", b)
	}
}

func TestLibraryToolAudit(t *testing.T) {
	rec := &fakeCredRec{}
	audit := LibraryToolAudit(rec)
	for _, e := range []toolstore.AuditEvent{
		{Action: "install_failed", Job: "j", Entry: "tofu", Vid: "1.2.3-2", Arch: toolstore.ArchAMD64, Code: "checksum", Actor: "web"},
		{Action: "check_started", Job: "j", Arch: toolstore.ArchARM64, Actor: "web", Check: true},
	} {
		if err := audit(e); err != nil {
			t.Fatal(err)
		}
	}
	want := []broker.CredEvent{
		{Action: "install_failed", Kind: "library", Name: "tool/tofu", Actor: "web", Detail: "1.2.3-2 · amd64 · checksum"},
		{Action: "check_started", Kind: "library", Name: "tool", Actor: "web", Detail: "arm64"},
	}
	if !reflect.DeepEqual(rec.events, want) {
		t.Errorf("rows %+v", rec.events)
	}
	rec.err = errors.New("no row")
	if audit(toolstore.AuditEvent{}) == nil {
		t.Error("an error of the audit is lost")
	}
}

// A project that ticks a tool installs nothing when it is saved, and keeps its tick
// when the tool is uninstalled: only a removal from the library takes it out.
func TestUninstallKeepsProjectPicks(t *testing.T) {
	g := newLibRig(t)
	f := &fakeLibraryTools{}
	g.s.LibraryTools = f
	pick := config.LibraryPick{Kind: "tool", Name: "tofu"}
	g.project(t, "p", pick)
	if len(f.calls) != 0 {
		t.Errorf("saving the project did %q", f.calls)
	}
	g.rec.events = nil
	if w := g.call("POST", "/api/library/entries/tool/tofu/uninstall", ""); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if p, _ := g.pm.Get("p"); !reflect.DeepEqual(p.Library, []config.LibraryPick{pick}) || len(g.rec.events) != 0 {
		t.Errorf("picks %+v, rows %+v", p.Library, g.rec.events)
	}
}

// A tool that cannot be removed now stays on in the projects: its install is stopped
// before any project is saved.
func TestRemoveToolStopsItBeforeTheProjects(t *testing.T) {
	g := newLibRig(t)
	pick := config.LibraryPick{Kind: "tool", Name: "tofu"}
	g.project(t, "p", pick)
	tofu := library.Entry{Name: "tofu", Kind: library.KindTool, Origin: library.OriginAdded, Source: library.Source{Type: library.SourceRelease}, Tool: &library.ToolSpec{Version: "1"}}
	g.lib.entries = []library.Entry{tofu, {Name: "kb", Kind: library.KindMCP, Origin: library.OriginAdded}}
	f := &fakeLibraryTools{err: &library.Refusal{Code: "installing", Text: "words"}}
	g.s.LibraryTools = f
	has := func() bool { p, _ := g.pm.Get("p"); return len(p.Library) == 1 }

	w := g.call("DELETE", "/api/library/entries/tool/tofu", "")
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"installing"`) || !has() {
		t.Errorf("%d %s, still in the project: %v", w.Code, w.Body, has())
	}
	f.err, f.calls = nil, nil
	f.onRemove = func() {
		if !has() {
			t.Error("the project lost the tool before it was claimed")
		}
	}
	if w := g.call("DELETE", "/api/library/entries/tool/tofu", ""); w.Code != 204 || has() || !slices.Equal(f.calls, []string{"remove tofu web"}) {
		t.Errorf("%d %s, still in the project: %v, calls %q", w.Code, w.Body, has(), f.calls)
	}
	// Any other kind goes to the store, as before.
	f.calls, g.lib.calls = nil, nil
	if w := g.call("DELETE", "/api/library/entries/mcp/kb", ""); w.Code != 204 || len(f.calls) != 0 || len(g.lib.calls) == 0 {
		t.Errorf("%d %s, calls %q %q", w.Code, w.Body, f.calls, g.lib.calls)
	}
}

// A project of config.json keeps the tool: its answer comes back once and nothing
// is removed.
func TestRemoveToolThatConfigNames(t *testing.T) {
	g := newLibRig(t, config.AgentConfig{Name: "cfg", Bin: "claude", Runtime: config.RuntimeBox, Library: []config.LibraryPick{{Kind: "tool", Name: "tofu"}}})
	g.lib.entries = []library.Entry{{Name: "tofu", Kind: library.KindTool, Origin: library.OriginAdded, Tool: &library.ToolSpec{Version: "1"}}}
	f := &fakeLibraryTools{}
	g.s.LibraryTools = f
	w := g.call("DELETE", "/api/library/entries/tool/tofu", "")
	var got struct{ Code string }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 409 || got.Code != "library_in_config" {
		t.Errorf("%d %s, %v", w.Code, w.Body, err)
	}
	if f.removed || slices.ContainsFunc(g.lib.calls, func(c string) bool { return c != "list" }) {
		t.Errorf("removed: %v, calls %q", f.removed, g.lib.calls)
	}
}

// noDocker is the box image's processor, without docker to ask.
type noDocker struct{}

func (noDocker) Arch() (toolstore.Arch, error)         { return toolstore.ArchAMD64, nil }
func (noDocker) Has([]string) (map[string]bool, error) { return nil, errors.New("not asked here") }

// Through the real service and tool store: a tool that works at an older
// version, and whose newer one did not install, is sent as ready with why.
func TestLibraryListTellsAFailedNewerVersion(t *testing.T) {
	dir := t.TempDir()
	st, err := library.Open(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts, err := toolstore.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts.Limits.FreeBytes = 0
	store := filepath.Join(dir, toolstore.DirName)
	t.Cleanup(func() { // the store seals its folders
		_ = filepath.WalkDir(store, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	install := func(vid string) {
		t.Helper()
		tmp, err := ts.NewTmp("job-" + strings.ReplaceAll(vid, ".", "-"))
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range []string{"files", "bin"} {
			if err := os.Mkdir(filepath.Join(store, tmp, d), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := ts.Place("amd64", "opentofu", vid, tmp, toolstore.Record{Version: vid, Shipped: true, SHA256: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
	}
	install("1.0.0")
	if err := ts.SetFailure("amd64", "opentofu", toolstore.Failure{Vid: "1.13.11", Code: toolstore.CodeDownload, Shipped: true}); err != nil {
		t.Fatal(err)
	}
	svc := library.NewService(st, library.Fetcher{}, nil, dir, nil)
	svc.SetTools(&library.Tools{Store: ts, Image: noDocker{}, Runner: &toolstore.Runner{}})
	s := &Server{Library: realLibrary{st, svc}, LibraryTools: svc}
	row := func() string {
		t.Helper()
		w := do(s.handleLibrary, storeReq("GET", "/api/library", "", "", credCookie))
		var v struct {
			Entries []struct {
				Name string
				Tool json.RawMessage
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &v); w.Code != 200 || err != nil {
			t.Fatalf("%d %v", w.Code, err)
		}
		for _, e := range v.Entries {
			if e.Name == "opentofu" {
				return string(e.Tool)
			}
		}
		t.Fatalf("no opentofu in %s", w.Body)
		return ""
	}
	want := `"state":"ready","failed_code":"download","failed_text":"` + library.ToolDownloadText + `","installed":"1.0.0"`
	if got := row(); !strings.Contains(got, want) {
		t.Errorf("row %s, want %s", got, want)
	}
	// An install that works ends it.
	install("1.13.11")
	if got := row(); !strings.Contains(got, `"state":"ready","installed":"1.13.11"`) || strings.Contains(got, "failed") {
		t.Errorf("after an install: %s", got)
	}
}

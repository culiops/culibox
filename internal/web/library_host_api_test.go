package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/library"
)

// hostRig is a Server over the real store and service, with a fake home beside
// them: what the page's "Add from this machine" talks to.
type hostRig struct {
	s     *Server
	svc   *library.Service
	st    *library.Store
	rec   *fakeCredRec
	home  string
	clock *time.Time
}

func newHostRig(t *testing.T) *hostRig {
	t.Helper()
	quietLog(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	source := filepath.Join(home, ".claude")
	data := filepath.Join(home, ".local", "share", "culibox")
	for _, d := range []string{filepath.Join(source, "skills"), data, filepath.Join(base, "lib")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	m, err := bundle.New(bundle.Options{Source: source, Root: filepath.Join(base, "bundles"), MCPFile: filepath.Join(home, ".claude.json"),
		HostHome: home, ImportDeny: []string{data}})
	if err != nil {
		t.Fatal(err)
	}
	rec := &fakeCredRec{}
	clock := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	st, err := library.Open(filepath.Join(base, "lib"), LibraryAudit(rec), func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	svc := library.NewService(st, library.Fetcher{}, nil, filepath.Join(base, "lib"), func() time.Time { return clock })
	svc.SetHost(m.HostSetup)
	g := &hostRig{svc: svc, st: st, rec: rec, home: home, clock: &clock}
	g.s = &Server{Library: realLibrary{st, svc}, LibraryFromHost: svc}
	return g
}

func (g *hostRig) write(t *testing.T, rel, body string) {
	t.Helper()
	p := filepath.Join(g.home, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (g *hostRig) call(method, path, body string) *httptest.ResponseRecorder {
	return do(g.s.handleLibrarySub, storeReq(method, path, body, "http://"+host, credCookie))
}

func (g *hostRig) getList(t *testing.T) map[string]any {
	t.Helper()
	w := do(g.s.handleLibrarySub, storeReq("GET", "/api/library/host", "", "", credCookie))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

const hostWebSkill = "---\nname: foo\ndescription: d\n---\nbody\n"

func TestLibraryHostRoutesAreBrowserOnly(t *testing.T) {
	g := newHostRig(t)
	g.write(t, ".claude/skills/foo/SKILL.md", hostWebSkill)
	routes := []struct{ method, path, body string }{
		{"GET", "/api/library/host", ``},
		{"POST", "/api/library/host/check", `{"kind":"skill","name":"foo"}`},
	}
	for _, rt := range routes {
		reqs := map[string]*http.Request{
			"bearer":         storeReq(rt.method, rt.path, rt.body, "http://"+host, credBearer),
			"no credential":  storeReq(rt.method, rt.path, rt.body, "http://"+host, credNone),
			"foreign origin": storeReq(rt.method, rt.path, rt.body, "https://evil.example", credCookie),
		}
		if rt.method != "GET" {
			reqs["no origin"] = storeReq(rt.method, rt.path, rt.body, "", credCookie)
		} else {
			cross := storeReq(rt.method, rt.path, rt.body, "", credCookie)
			cross.Header.Set("Sec-Fetch-Site", "cross-site")
			reqs["cross-site fetch"] = cross
		}
		for name, r := range reqs {
			w := do(g.s.handleLibrarySub, r)
			if w.Code != 403 || !strings.Contains(w.Body.String(), libBrowserOnlyMsg) || strings.Contains(w.Body.String(), "foo") {
				t.Errorf("%s %s as %s: %d %s", rt.method, rt.path, name, w.Code, w.Body)
			}
		}
	}
	// Nothing was staged by the refused requests.
	if ents, _ := os.ReadDir(filepath.Join(g.home, "..", "lib", "library", "staging")); len(ents) != 0 {
		t.Fatalf("staging holds %d", len(ents))
	}
	// Methods.
	if w := g.call("POST", "/api/library/host", ``); w.Code != 405 || w.Header().Get("Allow") != "GET" {
		t.Errorf("POST host: %d %v", w.Code, w.Header())
	}
	if w := g.call("GET", "/api/library/host/check", ``); w.Code != 405 || w.Header().Get("Allow") != "POST" {
		t.Errorf("GET host/check: %d %v", w.Code, w.Header())
	}
}

// TestLibraryListSaysWhetherHostCopyIsWired: GET /api/library carries from_host exactly when the host-copy routes exist, so the page draws
// the "Add from this machine…" button only where it works.
func TestLibraryListSaysWhetherHostCopyIsWired(t *testing.T) {
	g := newHostRig(t)
	read := func() map[string]any {
		w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credCookie))
		if w.Code != 200 {
			t.Fatalf("GET /api/library: %d %s", w.Code, w.Body)
		}
		var m map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if v, ok := read()["from_host"]; !ok || v != true {
		t.Errorf("host copy wired: from_host = %v, %v", v, ok)
	}
	g.s.LibraryFromHost = nil
	if v, ok := read()["from_host"]; ok {
		t.Errorf("host copy not wired: from_host = %v, want absent", v)
	}
}

func TestLibraryHostRoutesNeedAHostSetup(t *testing.T) {
	g := newHostRig(t)
	g.s.LibraryFromHost = nil
	for _, rt := range []struct{ method, path string }{{"GET", "/api/library/host"}, {"POST", "/api/library/host/check"}} {
		if w := g.call(rt.method, rt.path, `{"kind":"skill","name":"foo"}`); w.Code != 404 {
			t.Errorf("%s %s with no host setup: %d", rt.method, rt.path, w.Code)
		}
	}
	// The routes next to them are not shadowed.
	if w := g.call("POST", "/api/library/check/x", ``); w.Code != 404 {
		t.Errorf("check/x: %d", w.Code)
	}
}

func TestLibraryHostListShape(t *testing.T) {
	g := newHostRig(t)
	g.write(t, ".claude/skills/foo/SKILL.md", hostWebSkill)
	g.write(t, ".claude.json", `{"mcpServers":{"web":{"url":"https://mcp.example.com/mcp"},"local":{"command":"npx"}}}`)
	got := g.getList(t)
	for _, k := range []string{"skills", "mcp", "plugins"} {
		if _, ok := got[k].([]any); !ok {
			t.Errorf("%q is %T, want an array (empty ones too)", k, got[k])
		}
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "npx") || strings.Contains(string(b), "mcp.example.com") || strings.Contains(string(b), g.home) {
		t.Fatalf("the list holds a command, a url or a path: %s", b)
	}
	want := `{"mcp":[{"name":"local","program":true,"reason":"program","reason_text":"` + library.HostProgramText + `","taken":false},{"name":"web","program":false,"taken":false}],` +
		`"plugins":[],"skills":[{"name":"foo","taken":false}]}`
	if string(b) != want {
		t.Fatalf("list = %s\nwant   %s", b, want)
	}
}

func TestLibraryHostCheckAndAddThroughTheRoutes(t *testing.T) {
	g := newHostRig(t)
	g.write(t, ".claude/skills/foo/SKILL.md", hostWebSkill)
	g.write(t, ".claude/skills/foo/scripts/run.sh", "#!/bin/sh\n")

	w := g.call("POST", "/api/library/host/check", `{"kind":"skill","name":"foo"}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var res struct {
		Check, Source, Path, Where, Commit string
		Skills                             []struct {
			Name    string
			Files   int
			Scripts []string
		}
		Secrets []string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Check == "" || res.Source != "host" || res.Path != "~/.claude/skills/foo" || len(res.Commit) != 64 ||
		res.Where != "this machine · ~/.claude/skills/foo · "+res.Commit[:7] || len(res.Skills) != 1 || res.Skills[0].Files != 2 {
		t.Fatalf("result = %+v", res)
	}
	// A git check's step 2 has no source member.
	if strings.Contains(w.Body.String(), `"tag"`) || strings.Contains(w.Body.String(), `"follows"`) {
		t.Fatalf("a host check carries git members: %s", w.Body)
	}
	// The staged copy opens through the check's file route.
	if fw := do(g.s.handleLibrarySub, storeReq("GET", "/api/library/check/"+res.Check+"/file?path=foo/SKILL.md", "", "", credCookie)); fw.Code != 200 || fw.Body.String() != hostWebSkill {
		t.Fatalf("staged file: %d %s", fw.Code, fw.Body)
	}

	*g.clock = g.clock.Add(5 * time.Minute)
	aw := g.call("POST", "/api/library/add", `{"check":"`+res.Check+`","skills":["foo"]}`)
	if aw.Code != 201 || strings.TrimSpace(aw.Body.String()) != `{"added":[{"kind":"skill","name":"foo"}]}` {
		t.Fatalf("%d %s", aw.Code, aw.Body)
	}
	// The audit row: this machine, the path and the short digest.
	if len(g.rec.events) != 1 || g.rec.events[0] != (broker.CredEvent{Action: "created", Kind: "library", Name: "skill/foo", Actor: "web",
		Detail: "this machine ~/.claude/skills/foo @ " + res.Commit[:7]}) {
		t.Fatalf("audit rows %+v", g.rec.events)
	}
	// The row of the list: a host source with its path, and the copy date.
	lw := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "", credCookie))
	var list struct {
		Entries []struct {
			Name    string
			Source  struct{ Type, Path, Repo string }
			Version struct{ Commit, Seen, Since, Label string }
		}
	}
	if err := json.Unmarshal(lw.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var row *struct {
		Name    string
		Source  struct{ Type, Path, Repo string }
		Version struct{ Commit, Seen, Since, Label string }
	}
	for i := range list.Entries {
		if list.Entries[i].Name == "foo" {
			row = &list.Entries[i]
		}
	}
	if row == nil || row.Source.Type != "host" || row.Source.Path != "~/.claude/skills/foo" || row.Source.Repo != "" ||
		row.Version.Commit != res.Commit || row.Version.Seen != "2026-12-15T08:05:00Z" || row.Version.Since != "" || row.Version.Label != "" {
		t.Fatalf("row = %+v", row)
	}
	// It is taken now.
	if l := g.getList(t); !strings.Contains(string(hostJSON(l["skills"])), `"taken":true`) {
		t.Fatalf("list after add: %v", l)
	}
	// Removing it audits as a host entry too.
	g.rec.events = nil
	if rw := g.call("DELETE", "/api/library/entries/skill/foo", ``); rw.Code != 204 {
		t.Fatalf("remove: %d %s", rw.Code, rw.Body)
	}
	if len(g.rec.events) != 1 || g.rec.events[0].Detail != "this machine ~/.claude/skills/foo @ "+res.Commit[:7] {
		t.Fatalf("remove audit %+v", g.rec.events)
	}
}

func hostJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func TestLibraryHostCheckRefusals(t *testing.T) {
	g := newHostRig(t)
	g.write(t, ".claude/skills/foo/SKILL.md", hostWebSkill)
	g.write(t, ".aws/x/SKILL.md", hostWebSkill)
	if err := os.Symlink(filepath.Join(g.home, ".aws", "x"), filepath.Join(g.home, ".claude", "skills", "awslink")); err != nil {
		t.Fatal(err)
	}
	g.write(t, ".claude.json", `{"mcpServers":{"local":{"command":"npx"},"hdr":{"url":"https://h.example.com/","headers":{"A":"b"}},"sse":{"type":"sse","url":"https://s.example.com/"}}}`)

	bad := []string{``, `nope`, `{"kind":"skill"}`, `{"name":"foo"}`, `{"kind":"marketplace","name":"foo"}`, `{"kind":"skill","name":"foo","path":"/etc"}`,
		`{"kind":"skill","name":"` + strings.Repeat("a", 65) + `"}`, `{"kind":"","name":"foo"}`}
	for _, b := range bad {
		if w := g.call("POST", "/api/library/host/check", b); w.Code != 400 {
			t.Errorf("body %.40q: %d", b, w.Code)
		}
	}
	for _, c := range []struct {
		body, code string
		status     int
		text       string
	}{
		{`{"kind":"skill","name":"awslink"}`, "host_refused_place", 422, ""},
		{`{"kind":"skill","name":"nothing"}`, "host_changed", 422, library.HostChangedText},
		{`{"kind":"mcp","name":"hdr"}`, "host_headers", 422, library.HostHeadersText},
		{`{"kind":"mcp","name":"sse"}`, "host_other_type", 422, library.HostOtherTypeText},
		{`{"kind":"mcp","name":"local"}`, "host_program", 422, library.HostProgramText},
		{`{"kind":"plugin","name":"nothing"}`, "host_changed", 422, library.HostChangedText},
	} {
		w := g.call("POST", "/api/library/host/check", c.body)
		code, msg := libErr(t, w)
		if w.Code != c.status || code != c.code || msg == "" || (c.text != "" && msg != c.text) || strings.Contains(w.Body.String(), g.home) {
			t.Errorf("%s: %d code %q msg %q", c.body, w.Code, code, msg)
		}
	}
	// A skill the Library has already: the existing name_taken words, a 409.
	w := g.call("POST", "/api/library/host/check", `{"kind":"skill","name":"foo"}`)
	var res struct{ Check string }
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if aw := g.call("POST", "/api/library/add", `{"check":"`+res.Check+`","skills":["foo"]}`); aw.Code != 201 {
		t.Fatalf("add: %d %s", aw.Code, aw.Body)
	}
	tw := g.call("POST", "/api/library/host/check", `{"kind":"skill","name":"foo"}`)
	if code, _ := libErr(t, tw); tw.Code != 409 || code != "name_taken" {
		t.Errorf("taken: %d %s", tw.Code, tw.Body)
	}
	if ents, _ := os.ReadDir(filepath.Join(g.home, "..", "lib", "library", "staging")); len(ents) != 0 {
		t.Fatalf("staging holds %d folders after the refusals", len(ents))
	}
}

func TestLibraryAuditHostRows(t *testing.T) {
	rec := &fakeCredRec{}
	f := LibraryAudit(rec)
	digest := strings.Repeat("ab12cd34", 8)
	for _, c := range []struct {
		action string
		e      library.Entry
		detail string
	}{
		{"created", library.Entry{Name: "foo", Kind: library.KindSkill, Source: library.Source{Type: "host", Path: "~/.claude/skills/foo"}, Version: library.Version{Commit: digest}},
			"this machine ~/.claude/skills/foo @ ab12cd3"},
		{"created", library.Entry{Name: "p", Kind: library.KindPlugin, Source: library.Source{Type: "host", Path: "~/.claude/plugins/cache/mk/p/1.0"}, Version: library.Version{Commit: digest}},
			"this machine ~/.claude/plugins/cache/mk/p/1.0 @ ab12cd3"},
		{"deleted", library.Entry{Name: "foo", Kind: library.KindSkill, Source: library.Source{Type: "host", Path: "~/.claude/skills/foo"}, Version: library.Version{Commit: digest}},
			"this machine ~/.claude/skills/foo @ ab12cd3"},
		{"created", library.Entry{Name: "docs", Kind: library.KindMCP, FromHost: true, Source: library.Source{Type: "url", URL: "https://docs.example.com/mcp?x=1"}},
			"this machine docs.example.com @ live service"},
		{"created", library.Entry{Name: "docs", Kind: library.KindMCP, Source: library.Source{Type: "url", URL: "https://docs.example.com/mcp"}},
			"docs.example.com @ live service"},
	} {
		rec.events = nil
		if err := f(c.action, c.e, "web"); err != nil {
			t.Fatal(err)
		}
		if len(rec.events) != 1 || rec.events[0].Detail != c.detail {
			t.Errorf("%s %s: %+v, want %q", c.action, c.e.Name, rec.events, c.detail)
		}
	}
	// A long path is cut, the digest stays, 200 bytes at most.
	rec.events = nil
	long := library.Entry{Name: "x", Kind: library.KindSkill, Source: library.Source{Type: "host", Path: "~/" + strings.Repeat("p", 400)}, Version: library.Version{Commit: digest}}
	if err := f("created", long, "web"); err != nil {
		t.Fatal(err)
	}
	if d := rec.events[0].Detail; len(d) != 200 || !strings.HasSuffix(d, " @ ab12cd3") {
		t.Fatalf("detail (%d bytes) %q", len(d), d)
	}
}

package web

import (
	"bytes"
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

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/savedprompts"
)

// savedRig is a whole Server (its real login, token and same-origin checks)
// over a real saved list, with the projects "seed" (config.json) and "work".
type savedRig struct {
	s     *Server
	h     http.Handler
	file  string
	rec   *fakeCredRec
	token string
	logs  *bytes.Buffer
}

func newSavedRig(t *testing.T) *savedRig {
	t.Helper()
	s, token := routedServer(t)
	s.AllowedHosts = []string{host}
	pm, _, _ := auditedPM(t)
	if _, err := pm.Create(config.AgentConfig{Name: "work", Bin: "claude"}); err != nil {
		t.Fatal(err)
	}
	g := &savedRig{s: s, file: filepath.Join(t.TempDir(), savedprompts.FileName), rec: &fakeCredRec{}, token: token, logs: &bytes.Buffer{}}
	pm.SetAudit(g.rec)
	s.Profiles, s.CredAudit = pm, g.rec
	s.UseSaved(savedprompts.New(g.file))
	g.h = s.Handler()
	log.SetOutput(g.logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return g
}

// send makes a request as the signed-in page; edit changes it.
func (g *savedRig) send(method, path, body string, edit func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = host
	iw := httptest.NewRecorder()
	g.s.Session.Issue(iw, false)
	r.AddCookie(iw.Result().Cookies()[0])
	if method != "GET" {
		r.Header.Set("Origin", "http://"+host)
	}
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	return w
}

func (g *savedRig) byToken(r *http.Request) {
	r.Header.Del("Cookie")
	r.Header.Set("Authorization", "Bearer "+g.token)
}

func (g *savedRig) call(method, path string, body map[string]any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	return g.send(method, path, string(b), nil)
}

func savedBody(kind, name, project, text string) map[string]any {
	return map[string]any{"kind": kind, "name": name, "project": project, "text": text}
}

func (g *savedRig) add(t *testing.T, kind, name, project, text string) savedView {
	t.Helper()
	w := g.call("POST", "/api/saved", savedBody(kind, name, project, text))
	if w.Code != 201 {
		t.Fatalf("add %q: %d %s", name, w.Code, w.Body)
	}
	return decodeSaved(t, w)
}

func decodeSaved(t *testing.T, w *httptest.ResponseRecorder) savedView {
	t.Helper()
	var v savedView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func (g *savedRig) list(t *testing.T) []savedView {
	t.Helper()
	w := g.call("GET", "/api/saved", nil)
	var v struct{ Items []savedView }
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 || v.Items == nil {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	return v.Items
}

func (g *savedRig) bytes(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(g.file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

func wantCode(t *testing.T, what string, w *httptest.ResponseRecorder, status int, code, msg string) {
	t.Helper()
	c, m := errCode(t, w)
	if w.Code != status || c != code || (msg != "" && m != msg) {
		t.Errorf("%s: %d %s, want %d %s %q", what, w.Code, w.Body, status, code, msg)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("%s: Cache-Control %q", what, cc)
	}
}

func TestSavedRoundTrip(t *testing.T) {
	g := newSavedRig(t)
	if l := g.list(t); len(l) != 0 {
		t.Fatalf("a new list holds %+v", l)
	}
	a := g.add(t, "prompt", "Review", "work", "review my changes")
	if a.ID == "" || a.Rev != 1 || !a.Starts || a.Project != "work" || a.Kind != "prompt" {
		t.Fatalf("added = %+v", a)
	}
	w := g.call("PUT", "/api/saved/"+a.ID, map[string]any{"rev": 1, "name": "Look", "project": "", "text": "look at my changes"})
	if b := decodeSaved(t, w); w.Code != 200 || b.Rev != 2 || b.Name != "Look" || b.Project != "" || b.Kind != "prompt" || b.Text != "look at my changes" {
		t.Fatalf("changed = %d %+v", w.Code, b)
	}
	if !strings.Contains(w.Body.String(), `"project":""`) {
		t.Errorf("no project in the answer: %s", w.Body)
	}
	if w := g.call("DELETE", "/api/saved/"+a.ID+"?rev=2", nil); w.Code != 204 || w.Body.Len() != 0 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if l := g.list(t); len(l) != 0 {
		t.Fatalf("after delete: %+v", l)
	}
	want := []broker.CredEvent{
		{Action: "created", Kind: "saved", Name: "Review", Actor: "web", Detail: "prompt · work"},
		{Action: "updated", Kind: "saved", Name: "Look", Actor: "web", Detail: "prompt · all projects"},
		{Action: "deleted", Kind: "saved", Name: "Look", Actor: "web", Detail: "prompt · all projects"},
	}
	if fmt.Sprint(g.rec.events) != fmt.Sprint(want) {
		t.Errorf("audit = %+v\nwant %+v", g.rec.events, want)
	}
}

func TestSavedNeedsBrowser(t *testing.T) {
	g := newSavedRig(t)
	it := g.add(t, "prompt", "keep", "", "marker text here")
	before, rows := g.bytes(t), len(g.rec.events)
	add, _ := json.Marshal(savedBody("command", "x", "", "ls -l"))
	reqs := []struct{ method, path, body string }{
		{"GET", "/api/saved", ""},
		{"HEAD", "/api/saved", ""},
		{"POST", "/api/saved", string(add)},
		{"PUT", "/api/saved/" + it.ID, `{"rev":1,"name":"x","project":"","text":"ls -l"}`},
		{"DELETE", "/api/saved/" + it.ID + "?rev=1", ""},
		{"PATCH", "/api/saved/" + it.ID, "{}"},
	}
	who := map[string]struct {
		status int
		edit   func(*http.Request)
	}{
		"device token":                {403, g.byToken},
		"device token and the cookie": {403, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+g.token) }},
		"no login":                    {401, func(r *http.Request) { r.Header.Del("Cookie") }},
		"cross-site":                  {403, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }},
		"other origin": {403, func(r *http.Request) {
			r.Header.Del("Sec-Fetch-Site")
			r.Header.Set("Origin", "https://evil.example")
		}},
	}
	for _, q := range reqs {
		for name, c := range who {
			w := g.send(q.method, q.path, q.body, c.edit)
			if w.Code != c.status || strings.Contains(w.Body.String(), "marker") {
				t.Errorf("%s by %s: %d %s, want %d", q.method, name, w.Code, w.Body, c.status)
			}
		}
		if q.method != "GET" {
			w := g.send(q.method, q.path, q.body, func(r *http.Request) { r.Header.Del("Origin") })
			if w.Code != 403 {
				t.Errorf("%s with no Origin: %d", q.method, w.Code)
			}
		}
	}
	// A GET changes nothing, whatever it carries.
	for _, p := range []string{"/api/saved/" + it.ID, "/api/saved?name=x&text=ls&project="} {
		g.send("GET", p, string(add), nil)
	}
	if g.bytes(t) != before || len(g.rec.events) != rows {
		t.Error("a refused request changed the list or the audit")
	}
}

func TestSavedCodes(t *testing.T) {
	g := newSavedRig(t)
	it := g.add(t, "command", "status", "work", "git status")
	one := "/api/saved/" + it.ID
	put := func(rev int, name, project, text string) map[string]any {
		return map[string]any{"rev": rev, "name": name, "project": project, "text": text}
	}
	before, rows := g.bytes(t), len(g.rec.events)
	for _, c := range []struct {
		what, method, path string
		body               map[string]any
		status             int
		code, msg          string
	}{
		{"two lines", "POST", "/api/saved", savedBody("command", "n", "", "ls\nrm x"), 400, "bad_saved", "A command is one line."},
		{"a kind of its own", "POST", "/api/saved", savedBody("script", "n", "", "ls"), 400, "bad_saved", ""},
		{"a bidi name", "POST", "/api/saved", savedBody("prompt", "a\u202eb", "", "do it now"), 400, "bad_saved", ""},
		{"a name of two lines", "POST", "/api/saved", savedBody("prompt", "a\nb", "", "do it now"), 400, "bad_saved", ""},
		{"no such project", "POST", "/api/saved", savedBody("prompt", "n", "gone", "do it now"), 404, "no_such_project", savedNoProjectMsg},
		{"moved to no project", "PUT", one, put(1, "n", "gone", "ls"), 404, "no_such_project", savedNoProjectMsg},
		{"delete with an old rev", "DELETE", one + "?rev=7", nil, 409, "saved_changed", savedChangedMsg},
		{"old rev", "PUT", one, put(7, "n", "work", "ls"), 409, "saved_changed", savedChangedMsg},
		{"bad text", "PUT", one, put(1, "n", "work", "a\x1bb"), 400, "bad_saved", ""},
		{"no such item", "PUT", "/api/saved/000000000000", put(1, "n", "", "ls"), 404, "not_found", ""},
		{"delete of no item", "DELETE", "/api/saved/000000000000?rev=1", nil, 404, "not_found", ""},
		{"delete of no id", "DELETE", "/api/saved/?rev=1", nil, 404, "not_found", ""},
	} {
		wantCode(t, c.what, g.call(c.method, c.path, c.body), c.status, c.code, c.msg)
	}
	for _, b := range []string{"", "nope", "[]", `{"kind":"prompt","name":"n","text":"do it now"}`, // no project
		`{"kind":"prompt","name":"n","project":"","text":"do it now","id":"000000000000"}`,
		`{"kind":"prompt","name":"n","project":"","text":"do it now"} {}`,
		`{"kind":"prompt","name":"n","project":"","text":"` + strings.Repeat("a", 64<<10) + `"}`,
	} {
		if w := g.send("POST", "/api/saved", b, nil); w.Code != 400 {
			t.Errorf("POST %.60s: %d", b, w.Code)
		}
	}
	for _, b := range []string{`{"name":"n","project":"","text":"ls"}`, `{"rev":1,"name":"n","text":"ls"}`,
		`{"rev":1,"name":"n","project":"","text":"ls","kind":"command"}`} {
		if w := g.send("PUT", one, b, nil); w.Code != 400 {
			t.Errorf("PUT %s: %d", b, w.Code)
		}
	}
	for _, q := range []string{"", "?rev=", "?rev=0", "?rev=-1", "?rev=x", "?rev=1.0"} {
		if w := g.send("DELETE", one+q, "", nil); w.Code != 400 {
			t.Errorf("DELETE %q: %d", q, w.Code)
		}
	}
	for _, m := range [][2]string{{"PUT", "/api/saved"}, {"DELETE", "/api/saved"}, {"POST", one}, {"GET", one}} {
		if w := g.send(m[0], m[1], "{}", nil); w.Code != 405 {
			t.Errorf("%s %s: %d", m[0], m[1], w.Code)
		}
	}
	if g.bytes(t) != before || len(g.rec.events) != rows {
		t.Error("a refused request changed the list or the audit")
	}
	// The longest prompt fits, however the page escapes it.
	long := `{"kind":"prompt","name":"long","project":"","text":"` + strings.Repeat(`\u0061`, 8<<10) + `"}`
	if w := g.send("POST", "/api/saved", long, nil); w.Code != 201 {
		t.Errorf("8 KiB, escaped: %d %s", w.Code, w.Body)
	}
}

func TestSavedFull(t *testing.T) {
	for project, msg := range map[string]string{"work": savedFullMsg, "": savedFullAllMsg} {
		g := newSavedRig(t)
		for i := range 100 {
			g.add(t, "command", fmt.Sprint(i), project, "ls -l")
		}
		wantCode(t, "101st in "+project, g.call("POST", "/api/saved", savedBody("command", "n", project, "ls")), 409, "saved_full", msg)
	}
	// Past the size of the whole list the project is not what is full.
	g := newSavedRig(t)
	var items []string
	text := strings.Repeat("a b ", 2<<10)
	for i := range 512 {
		items = append(items, fmt.Sprintf(`{"id":"%012x","kind":"prompt","name":"n","project":"p%d","text":"%s","rev":1,"updated":"2026-01-01T00:00:00Z"}`, i, i, text[:8<<10-1]+"a"))
	}
	if err := os.WriteFile(g.file, []byte(`{"version":1,"items":[`+strings.Join(items, ",")+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "past the size", g.call("POST", "/api/saved", savedBody("command", "n", "work", "ls")), 409, "saved_full", savedFullTextMsg)
}

func TestSavedUnreadable(t *testing.T) {
	g := newSavedRig(t)
	const broken = `{"version":1,"items":[{"id":"000000000001","kind":"command","name":"n","text":"marker\nx","rev":1}]}`
	if err := os.WriteFile(g.file, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	one := "/api/saved/000000000001"
	for what, w := range map[string]*httptest.ResponseRecorder{
		"GET":    g.call("GET", "/api/saved", nil),
		"POST":   g.call("POST", "/api/saved", savedBody("command", "n", "", "ls")),
		"PUT":    g.call("PUT", one, map[string]any{"rev": 1, "name": "n", "project": "", "text": "ls"}),
		"DELETE": g.call("DELETE", one+"?rev=1", nil),
	} {
		wantCode(t, what, w, 409, "saved_unreadable", savedUnreadableMsg)
	}
	if g.bytes(t) != broken || len(g.rec.events) != 0 {
		t.Error("an unreadable list was changed")
	}
	if l := g.logs.String(); !strings.Contains(l, g.file) || strings.Contains(l, "marker") {
		t.Errorf("log = %q, want the path and no text", l)
	}
}

// savedSecrets are shapes of secrets, put together here so that no scanner
// takes this file for a leak.
func savedSecrets() map[string]string {
	return map[string]string{
		"anthropic key": "sk-" + "ant-" + strings.Repeat("x1", 15),
		"aws key id":    "AK" + "IA" + strings.Repeat("Q2", 8),
		"password":      "pass" + "word=x",
		"private key":   "-----BEGIN RSA " + "PRIVATE KEY-----\nabc",
	}
}

func TestSavedSecret(t *testing.T) {
	for what, secret := range savedSecrets() {
		g := newSavedRig(t)
		body := savedBody("prompt", "deploy", "work", "use this: "+secret)
		w := g.call("POST", "/api/saved", body)
		wantCode(t, what, w, 409, "looks_like_secret", savedSecretMsg)
		if g.bytes(t) != "" || len(g.rec.events) != 0 {
			t.Errorf("%s: saved without the answer", what)
		}
		body["secret_ok"] = true
		w2 := g.call("POST", "/api/saved", body)
		it := decodeSaved(t, w2)
		if w2.Code != 201 {
			t.Fatalf("%s: with secret_ok: %d %s", what, w2.Code, w2.Body)
		}
		// Another name or project asks nothing; another secret text does.
		put := map[string]any{"rev": 1, "name": "deploy 2", "project": "", "text": it.Text}
		if w := g.call("PUT", "/api/saved/"+it.ID, put); w.Code != 200 {
			t.Errorf("%s: rename: %d %s", what, w.Code, w.Body)
		}
		put["rev"], put["text"] = 2, it.Text+" and more"
		w3 := g.call("PUT", "/api/saved/"+it.ID, put)
		wantCode(t, what+" changed", w3, 409, "looks_like_secret", savedSecretMsg)
		put["secret_ok"] = true
		if w := g.call("PUT", "/api/saved/"+it.ID, put); w.Code != 200 {
			t.Errorf("%s: change with secret_ok: %d %s", what, w.Code, w.Body)
		}
		var details []string
		for _, e := range g.rec.events {
			details = append(details, e.Detail)
		}
		if got, want := strings.Join(details, "|"), "prompt · secret warning accepted · work|prompt · all projects|prompt · secret warning accepted · all projects"; got != want {
			t.Errorf("%s: details %q, want %q", what, got, want)
		}
		if said := w.Body.String() + w3.Body.String() + g.logs.String() + fmt.Sprint(g.rec.events); strings.Contains(said, secret) || strings.Contains(said, "use this") {
			t.Errorf("%s: the text is in an answer, the log or the audit: %s", what, said)
		}
	}
}

func TestSecretNameRefused(t *testing.T) {
	g := newSavedRig(t)
	it := g.add(t, "command", "list", "", "ls -l")
	rows := len(g.rec.events)
	for what, secret := range savedSecrets() {
		name := strings.ReplaceAll(secret, "\n", " ")
		body := savedBody("command", name, "", "ls -l")
		body["secret_ok"] = true // answers for the text only
		w := g.call("POST", "/api/saved", body)
		wantCode(t, what, w, 400, "bad_saved", savedSecretNameMsg)
		w2 := g.call("PUT", "/api/saved/"+it.ID, map[string]any{"rev": 1, "name": name, "project": "", "text": "ls -l", "secret_ok": true})
		wantCode(t, what, w2, 400, "bad_saved", savedSecretNameMsg)
		if strings.Contains(w.Body.String()+w2.Body.String()+g.logs.String(), name) {
			t.Errorf("%s: the name was repeated", what)
		}
	}
	if len(g.rec.events) != rows || len(g.list(t)) != 1 {
		t.Error("a refused name was audited or saved")
	}
}

// A name typed into the file by hand passed no check: its delete is recorded
// without it.
func TestSecretNameInTheFileIsNotAudited(t *testing.T) {
	g := newSavedRig(t)
	secret := savedSecrets()["aws key id"]
	doc := fmt.Sprintf(`{"version":1,"items":[{"id":"000000000001","kind":"command","name":%q,"text":"ls","rev":1},{"id":"000000000002","kind":"command","name":%q,"project":"work","text":"ls","rev":1}]}`, secret, secret)
	if err := os.WriteFile(g.file, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := g.call("DELETE", "/api/saved/000000000001?rev=1", nil); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	g.deleteProject(t, "work", nil)
	if s := fmt.Sprint(g.rec.events); strings.Contains(s, secret) || strings.Count(s, savedHiddenName) != 2 {
		t.Errorf("audit = %s", s)
	}
}

// The text of an item is in no audit row, log line or refusal, whatever happens
// to it.
func TestAuditHasNameNotText(t *testing.T) {
	g := newSavedRig(t)
	const marker = "zebra-marker"
	it := g.add(t, "prompt", "Review", "work", "please "+marker)
	for _, b := range []map[string]any{
		{"rev": 1, "name": "Review 2", "project": "work", "text": marker + " again"},
		{"rev": 1, "name": "old rev", "project": "work", "text": marker + " again"},
		{"rev": 2, "name": "bad", "project": "work", "text": marker + "\x1b"},
		{"rev": 2, "name": "no project", "project": "gone", "text": marker + " x"},
	} {
		if w := g.call("PUT", "/api/saved/"+it.ID, b); w.Code != 200 && strings.Contains(w.Body.String(), marker) {
			t.Errorf("a refusal repeats the text: %s", w.Body)
		}
	}
	g.rec.err = errors.New("disk full")
	if w := g.call("PUT", "/api/saved/"+it.ID, map[string]any{"rev": 2, "name": "n", "project": "", "text": marker + " y"}); w.Code != 500 || strings.Contains(w.Body.String(), "disk") {
		t.Errorf("audit down: %d %s", w.Code, w.Body)
	}
	g.rec.err = nil
	g.deleteProject(t, "work", nil)
	all := fmt.Sprintf("%+v", g.rec.events) + g.logs.String()
	if strings.Contains(all, marker) || !strings.Contains(all, "Review 2") {
		t.Errorf("audit and log = %s", all)
	}
}

func TestAuditFailureSavesNothing(t *testing.T) {
	g := newSavedRig(t)
	it := g.add(t, "command", "keep", "", "ls -l")
	before := g.bytes(t)
	calls := func(what string) {
		for name, w := range map[string]*httptest.ResponseRecorder{
			"POST":   g.call("POST", "/api/saved", savedBody("command", "n", "", "ls")),
			"PUT":    g.call("PUT", "/api/saved/"+it.ID, map[string]any{"rev": 1, "name": "n", "project": "", "text": "ls"}),
			"DELETE": g.call("DELETE", "/api/saved/"+it.ID+"?rev=1", nil),
		} {
			wantCode(t, what+" "+name, w, 500, "failed", savedFailedMsg)
		}
		if g.bytes(t) != before {
			t.Fatal(what + ": changed without a row")
		}
	}
	g.rec.err = errors.New("disk full")
	calls("audit fails")
	g.s.CredAudit = nil
	calls("no audit")
}

func (g *savedRig) deleteProject(t *testing.T, name string, edit func(*http.Request)) {
	t.Helper()
	p, ok := g.s.Profiles.Get(name)
	if !ok {
		t.Fatalf("no project %q", name)
	}
	if w := g.send("DELETE", "/api/profiles/"+name+"?rev="+profileRev(p), "", edit); w.Code != 204 {
		t.Fatalf("delete project %q: %d %s", name, w.Code, w.Body)
	}
}

func TestDeleteProjectByTokenTakesItems(t *testing.T) {
	g := newSavedRig(t)
	g.add(t, "prompt", "Review", "work", "review my changes")
	g.add(t, "command", "Status", "work", "git status")
	g.add(t, "command", "Everywhere", "", "ls -l")
	g.add(t, "command", "Seed", "seed", "ls -l")
	g.rec.events = nil
	g.deleteProject(t, "work", g.byToken)
	if l := g.list(t); len(l) != 2 || l[0].Name != "Everywhere" || l[1].Name != "Seed" {
		t.Errorf("left = %+v", l)
	}
	var rows []broker.CredEvent
	for _, e := range g.rec.events {
		if e.Kind == "saved" {
			rows = append(rows, e)
		}
	}
	want := broker.CredEvent{Action: "project_deleted", Kind: "saved", Name: "work", Actor: broker.CredBearer, Detail: "Review, Status"}
	if len(rows) != 1 || rows[0] != want {
		t.Errorf("rows = %+v, want one %+v", rows, want)
	}
}

// Dropping the changes to a project from config.json does not delete it.
func TestDeleteSeedOverrideKeepsItems(t *testing.T) {
	g := newSavedRig(t)
	g.add(t, "command", "Seed", "seed", "ls -l")
	p, _ := g.s.Profiles.Get("seed")
	rev := profileRev(p)
	p.Args = []string{"--x"}
	if _, err := g.s.Profiles.Update(p, rev); err != nil {
		t.Fatal(err)
	}
	g.deleteProject(t, "seed", nil)
	if l := g.list(t); len(l) != 1 {
		t.Errorf("the items went: %+v", l)
	}
}

// The project's delete stands when its items cannot be removed, and the log
// says so. A refused delete touches no item.
func TestDeleteProjectItemsFail(t *testing.T) {
	g := newSavedRig(t)
	g.add(t, "command", "Mine", "work", "ls -l")
	before := g.bytes(t)
	if w := g.send("DELETE", "/api/profiles/work?rev=old", "", nil); w.Code != 409 || g.bytes(t) != before {
		t.Fatalf("a refused delete: %d", w.Code)
	}
	if err := os.WriteFile(g.file, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _ := g.s.Profiles.Get("work")
	w := g.send("DELETE", "/api/profiles/work?rev="+profileRev(p), "", nil)
	var said struct{ Warning string }
	if err := json.Unmarshal(w.Body.Bytes(), &said); err != nil || w.Code != 200 || said.Warning != savedLeftMsg {
		t.Errorf("the answer = %d %s", w.Code, w.Body)
	}
	if _, ok := g.s.Profiles.Get("work"); ok {
		t.Error("the project is still there")
	}
	if g.bytes(t) != "broken" || !strings.Contains(g.logs.String(), `deleted project "work"`) {
		t.Errorf("file %q, log %q", g.bytes(t), g.logs)
	}
}

func TestAddDuringProjectDelete(t *testing.T) {
	g := newSavedRig(t)
	other := g.add(t, "command", "moves", "", "ls -l")
	for i := range 40 {
		name := fmt.Sprintf("p%d", i)
		if _, err := g.s.Profiles.Create(config.AgentConfig{Name: name, Bin: "claude"}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				w := g.call("POST", "/api/saved", savedBody("command", "n", name, "ls"))
				if w.Code != 201 && w.Code != 404 {
					t.Errorf("add: %d %s", w.Code, w.Body)
				}
			})
		}
		wg.Go(func() { // a move into it, too
			g.call("PUT", "/api/saved/"+other.ID, map[string]any{"rev": other.Rev, "name": "moves", "project": name, "text": "ls -l"})
		})
		wg.Go(func() { g.deleteProject(t, name, nil) })
		wg.Wait()
		l := g.list(t)
		if len(l) == 0 { // it was moved and went with the project
			other = g.add(t, "command", "moves", "", "ls -l")
			continue
		}
		if len(l) != 1 || l[0].ID != other.ID || l[0].Project != "" {
			t.Fatalf("round %d: items of a deleted project are left: %+v", i, l)
		}
	}
}

func TestStartsField(t *testing.T) {
	g := newSavedRig(t)
	for _, c := range []struct {
		kind, text string
		starts     bool
	}{
		{"prompt", "continue", false}, // one word can be a subcommand
		{"prompt", "/review now", true},
		{"prompt", "fix it\nand test", true},
		{"command", "git status -s", false},
	} {
		if it := g.add(t, c.kind, "n", "", c.text); it.Starts != c.starts {
			t.Errorf("%s %q: starts %v", c.kind, c.text, it.Starts)
		}
	}
	if l := g.list(t); l[0].Starts || !l[1].Starts || l[3].Starts {
		t.Errorf("list = %+v", l)
	}
}

// The delete of a project waits for what WithProject runs, so an item cannot be
// added between the lookup and the delete, whichever way the requests fall.
func TestWithProjectHoldsTheDelete(t *testing.T) {
	g := newSavedRig(t)
	done := make(chan error, 1)
	err := g.s.Profiles.WithProject("work", func() error {
		go func() { done <- g.s.Profiles.Delete("work") }()
		select {
		case <-done:
			return errors.New("deleted meanwhile")
		case <-time.After(100 * time.Millisecond):
			return nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := g.s.Profiles.WithProject("work", func() error { t.Error("ran for a deleted project"); return nil }); !errors.Is(err, ErrNoProject) {
		t.Errorf("after the delete: %v", err)
	}
}

// An item whose project is gone is listed and marked, and can be deleted or
// moved. Every other one is not marked.
func TestSavedOfAGoneProject(t *testing.T) {
	g := newSavedRig(t)
	const doc = `{"version":1,"items":[{"id":"000000000001","kind":"command","name":"left","project":"gone","text":"ls","rev":1}]}`
	if err := os.WriteFile(g.file, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	g.add(t, "command", "all", "", "ls")
	g.add(t, "command", "mine", "work", "ls")
	g.add(t, "command", "config", "seed", "ls")
	var got []string
	for _, it := range g.list(t) {
		got = append(got, fmt.Sprint(it.Name, it.Gone))
	}
	if s := strings.Join(got, " "); s != "lefttrue allfalse minefalse configfalse" {
		t.Errorf("list = %s", s)
	}
	if w := g.call("DELETE", "/api/saved/000000000001?rev=1", nil); w.Code != 204 {
		t.Errorf("delete: %d %s", w.Code, w.Body)
	}
}

// hookRec is a recorder that runs hook before each row of a saved item.
type hookRec struct {
	*fakeCredRec
	hook func()
}

func (h *hookRec) RecordCred(e broker.CredEvent) error {
	if e.Kind == savedKind && e.Action != "project_deleted" && h.hook != nil {
		h.hook()
	}
	return h.fakeCredRec.RecordCred(e)
}

// While an add or a move into a project is being written, the project cannot be
// deleted: the handlers run the store under WithProject.
func TestAddAndMoveHoldTheProjectDelete(t *testing.T) {
	for _, method := range []string{"POST", "PUT"} {
		g := newSavedRig(t)
		it := g.add(t, "command", "n", "", "ls -l")
		rec := &hookRec{fakeCredRec: g.rec}
		g.s.CredAudit = rec
		projectGone := func() bool {
			g.rec.mu.Lock()
			defer g.rec.mu.Unlock()
			for _, e := range g.rec.events {
				if e.Kind == profileKind && e.Action == "deleted" {
					return true
				}
			}
			return false
		}
		done := make(chan error, 1)
		rec.hook = func() {
			go func() { done <- g.s.Profiles.Delete("work") }()
			for range 20 {
				if projectGone() {
					t.Errorf("%s: the project was deleted while the item was being written", method)
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		var w *httptest.ResponseRecorder
		if method == "POST" {
			w = g.call(method, "/api/saved", savedBody("command", "new", "work", "ls"))
		} else {
			w = g.call(method, "/api/saved/"+it.ID, map[string]any{"rev": 1, "name": "moved", "project": "work", "text": "ls -l"})
		}
		if w.Code >= 300 {
			t.Fatalf("%s: %d %s", method, w.Code, w.Body)
		}
		rec.hook = nil
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		for _, l := range g.list(t) {
			if l.Project == "work" {
				t.Errorf("%s: an item of the deleted project is left", method)
			}
		}
	}
}

// The row says the warning was accepted, however long the project's name is.
func TestSecretAcceptedSurvivesTheCut(t *testing.T) {
	g := newSavedRig(t)
	long := strings.Repeat("p", 250)
	if _, err := g.s.Profiles.Create(config.AgentConfig{Name: long, Bin: "claude"}); err != nil {
		t.Fatal(err)
	}
	g.rec.events = nil
	body := savedBody("prompt", "n", long, "use "+savedSecrets()["anthropic key"])
	body["secret_ok"] = true
	if w := g.call("POST", "/api/saved", body); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if d := g.rec.events[0].Detail; !strings.HasPrefix(d, "prompt · secret warning accepted · ppp") {
		t.Errorf("detail = %q", d)
	}
}

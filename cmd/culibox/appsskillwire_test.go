package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/web"
)

// The web layer's FindSkill is the collector of past runs' finder, over the project's folder as the config has it, with
// the errors the page words for itself.
func TestAppsFindSkill(t *testing.T) {
	d, pj, _ := appsTestDeps(t)
	d.home = t.TempDir()
	folder := t.TempDir()
	pj.set(config.AgentConfig{Name: "proj", DefaultCwd: folder})
	const text = "---\nname: release-notes\n---\n- Write it short.\n"
	file := func(root string) string { return filepath.Join(root, ".claude", "skills", "release-notes", "SKILL.md") }
	put := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(file(folder), text)
	sum := sha256.Sum256([]byte(text))
	sha := hex.EncodeToString(sum[:])
	find := appsWeb(&appsEngine{deps: d}, nil).FindSkill
	if find == nil {
		t.Fatal("the web layer is given no FindSkill")
	}
	ask := func(project, whose, digest string) (web.SkillFile, error) {
		f, err := find(context.Background(), project, "release-notes", whose, []string{digest})
		if (f == nil) == (err == nil) {
			t.Fatalf("file %v and error %v", f, err)
		}
		return f, err
	}

	f, err := ask("proj", "project", sha)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Text() != text || f.SHA() != sha || f.Place() == "" {
		t.Fatalf("found %q %s %q", f.Text(), f.SHA(), f.Place())
	}
	next := text + "- More.\n"
	// Asked without writing.
	if err := f.Writes(next); err != nil {
		t.Errorf("Writes: %v", err)
	}
	if err := f.Writes(strings.Repeat("y", 256<<10+1)); !errors.Is(err, web.ErrSkillTooLong) {
		t.Errorf("Writes of a long one: %v", err)
	}
	if err := f.Writes("\r\n"); !errors.Is(err, web.ErrSkillCopyOnly) || errors.Is(err, web.ErrSkillTooLong) {
		t.Errorf("Writes with CRLF: %v", err)
	}
	got, err := f.Replace(next)
	if b, _ := os.ReadFile(file(folder)); err != nil || string(b) != next || got == sha || len(got) != 64 {
		t.Fatalf("Replace = %q, %v; file %q", got, err, b)
	}
	// What was found is the old file: a second Replace is of another one, and a new text that could not be found again
	// is none that is written.
	if _, err := f.Replace(text); !errors.Is(err, web.ErrSkillChanged) {
		t.Errorf("Replace again: %v", err)
	}
	if _, err := f.Replace("\r\n"); !errors.Is(err, web.ErrSkillCopyOnly) {
		t.Errorf("Replace with CRLF: %v", err)
	}
	if _, err := ask("proj", "project", sha); !errors.Is(err, web.ErrSkillChanged) {
		t.Errorf("the old digest: %v", err)
	}
	if _, err := ask("proj", "linked", sha); !errors.Is(err, web.ErrSkillCopyOnly) {
		t.Errorf("another owner: %v", err)
	}
	if err := os.Chmod(file(folder), 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := ask("proj", "project", got); !errors.Is(err, web.ErrSkillReadOnly) || !errors.Is(err, web.ErrSkillCopyOnly) {
		t.Errorf("a read-only file: %v", err)
	}
	if err := os.Chmod(file(folder), 0o600); err != nil {
		t.Fatal(err)
	}
	put(file(d.home), next)
	if _, err := ask("proj", "project", got); !errors.Is(err, web.ErrSkillTwice) {
		t.Errorf("two files: %v", err)
	}
	// Whatever else fails says nothing of the skill.
	_, err = ask("gone", "project", got)
	for _, kind := range []error{web.ErrSkillChanged, web.ErrSkillTwice, web.ErrSkillCopyOnly} {
		if errors.Is(err, kind) {
			t.Errorf("a project that is not there: %v", err)
		}
	}
	if strings.Contains(err.Error(), folder) {
		t.Errorf("the error names a path: %v", err)
	}
}

// The whole way of a suggestion with the real pieces: the shipped app turned on in the page, the web layer as appsWeb
// wires it over the collector's finder, the server with its guards, a real skill file and a made-up run's report.
func TestAppsSkillUseWholeWay(t *testing.T) {
	d, pj, au := appsTestDeps(t)
	d.home, d.catalog = t.TempDir(), catalog.Default()
	folder := t.TempDir()
	pj.set(config.AgentConfig{Name: "proj", DefaultCwd: folder})
	const (
		text = "---\nname: release-notes\n---\n- Read the log.\n- Write it short.\n"
		want = "---\nname: release-notes\n---\n- Read the log.\n- Write five lines at most.\n"
		base = "/api/projects/proj/apps/1skill"
	)
	file := filepath.Join(folder, ".claude", "skills", "release-notes", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	eng := startApps(d)
	t.Cleanup(func() { eng.Begin(); eng.Wait(5 * time.Second) })

	sess := auth.NewSession([]byte("a cookie key for this test only!"), time.Hour)
	tokens, err := auth.OpenTokenStore(filepath.Join(t.TempDir(), "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &web.Server{API: &web.API{}, Session: sess, Tokens: tokens, Apps: appsWeb(eng, nil), Home: d.home}
	configureServer(s, config.Config{BindAddr: "127.0.0.1:8899"})
	h := s.Handler()
	issued := httptest.NewRecorder()
	sess.Issue(issued, false)
	bearer, _, err := tokens.Create("test")
	if err != nil {
		t.Fatal(err)
	}
	const own = "http://127.0.0.1:8899"
	send := func(method, path, body, origin string, sign func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Host = "127.0.0.1:8899"
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		sign(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	cookie := func(r *http.Request) {
		for _, c := range issued.Result().Cookies() {
			r.AddCookie(c)
		}
	}
	page := func(method, path, body string, into any) {
		t.Helper()
		w := send(method, path, body, own, cookie)
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}

	var shown struct {
		NeedsHash   string `json:"needs_hash"`
		PowerDigest string `json:"power_digest"`
	}
	page("POST", base+"/preview", `{}`, &shown)
	var ignored any
	page("POST", base+"/enable", `{"needs_hash":"`+shown.NeedsHash+`","power_digest":"`+shown.PowerDigest+
		`","params":{"skills":["release-notes"]}}`, &ignored)
	in, err := eng.Store.FindInstance("proj", "1skill")
	if err != nil {
		t.Fatal(err)
	}

	// The run that the app would have made, and its report.
	const run = "0123456789abcdef"
	at := time.Now().Add(-time.Hour)
	if err := eng.Store.InsertRun(store.Run{ID: run, InstanceID: in.ID, Trigger: store.TriggerTrial, State: store.StateSucceeded,
		AppVersion: in.Version, NeedsHash: in.NeedsHash, CreatedAt: at, StartedAt: at, EndedAt: at}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Store.InsertStep(store.Step{RunID: run, Step: "report", Attempt: 1, State: store.StateSucceeded, StartedAt: at,
		EndedAt: at}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(text))
	report := `{"findings":[{"id":"f1","group":"g","title":"Shorter notes","options":[{"id":"used","label":"Used it"}],` +
		`"edit":{"target":"release-notes","changes":[{"old":"- Write it short.","new":"- Write five lines at most."}],` +
		`"apply":{"skill":"release-notes","whose":"project","base":"` + hex.EncodeToString(sum[:]) + `"}}}]}`
	dir := filepath.Join(d.dataDir, "apps", in.ID, "runs", run, "report")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}

	type button struct {
		State    string `json:"state"`
		ChangeID string `json:"change_id"`
		CanUndo  *bool  `json:"can_undo"`
	}
	finding := func() button {
		t.Helper()
		var got struct {
			Findings []struct {
				Use button `json:"use"`
			} `json:"findings"`
		}
		page("GET", base+"/runs/"+run+"/findings", "", &got)
		if len(got.Findings) != 1 {
			t.Fatalf("findings %+v", got)
		}
		return got.Findings[0].Use
	}
	if got := finding(); got.State != "can" {
		t.Fatalf("before: %+v", got)
	}

	// Nothing but this page's signed-in browser writes.
	body := `{"finding_id":"f1"}`
	for name, c := range map[string]struct {
		method, origin string
		sign           func(*http.Request)
		status         int
	}{
		"a bearer token":   {"POST", own, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+bearer) }, 403},
		"a foreign Origin": {"POST", "https://evil.example", cookie, 403},
		"no cookie":        {"POST", own, func(*http.Request) {}, 401},
		"a GET":            {"GET", own, cookie, 404},
	} {
		for _, path := range []string{base + "/runs/" + run + "/use", base + "/undo"} {
			if w := send(c.method, path, body, c.origin, c.sign); w.Code != c.status {
				t.Errorf("%s %s: %d %s", name, path, w.Code, w.Body)
			}
		}
	}
	if read() != text {
		t.Fatalf("written by a refused press: %q", read())
	}

	var done struct {
		State string `json:"state"`
	}
	page("POST", base+"/runs/"+run+"/use", body, &done)
	if done.State != "used" || read() != want {
		t.Fatalf("use: %+v, %q", done, read())
	}
	used := finding()
	if used.State != "used" || used.ChangeID == "" || used.CanUndo == nil || !*used.CanUndo {
		t.Fatalf("after: %+v", used)
	}
	var list struct {
		Changes []struct {
			ID      string `json:"id"`
			CanUndo bool   `json:"can_undo"`
		} `json:"changes"`
	}
	page("GET", base+"/skill-changes", "", &list)
	if len(list.Changes) != 1 || list.Changes[0].ID != used.ChangeID || !list.Changes[0].CanUndo {
		t.Fatalf("the list: %+v", list)
	}
	page("POST", base+"/undo", `{"change_id":"`+used.ChangeID+`"}`, &done)
	if done.State != "can" || read() != text || finding().State != "can" {
		t.Fatalf("undo: %+v, %q", done, read())
	}
	if got := au.actions(); !slices.Contains(got, "app_skill_write") || !slices.Contains(got, "app_skill_undo") {
		t.Errorf("audit rows %v", got)
	}
}

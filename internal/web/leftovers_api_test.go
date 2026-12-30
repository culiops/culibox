package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

const leftoverValue = "sk-FAKE-leftover-value"

// leftoverRig is a whole Server over the projects "hosty" (saved as Host, two
// tokens), "boxy" (Box), "unset" (no saved tier, on an instance whose default
// is Host), "bare" (Host, no tokens) and "broken" (Host, whose tokens cannot be
// told), all but the last two in one folder.
type leftoverRig struct {
	s             *Server
	h             http.Handler
	token         string
	home, project string
	asked         []string // the projects whose tokens were asked for
}

func newLeftoverRig(t *testing.T) *leftoverRig {
	t.Helper()
	s, token := routedServer(t)
	s.AllowedHosts = []string{host}
	root := t.TempDir()
	g := &leftoverRig{s: s, token: token, home: filepath.Join(root, "home"), project: filepath.Join(root, "project")}
	for _, d := range []string{g.home, g.project} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(name, runtime, cwd string) config.AgentConfig {
		return config.AgentConfig{Name: name, Bin: "claude", Runtime: runtime, DefaultCwd: cwd}
	}
	s.Profiles = NewProfileManager([]config.AgentConfig{
		seed("hosty", config.RuntimeHost, " "+g.project+" "),
		seed("boxy", config.RuntimeBox, g.project),
		seed("unset", "", g.project),
		seed("bare", config.RuntimeHost, g.project),
		seed("broken", config.RuntimeHost, ""),
	}, nil, config.RuntimeHost, nil, newFakeStore(), func([]config.AgentConfig) {})
	s.Home = g.home
	s.Leftovers = &LeftoverSource{
		TokensFor: func(project string) (tokens, pats []config.StaticToken, err error) {
			g.asked = append(g.asked, project)
			switch project {
			case "bare":
				return nil, []config.StaticToken{{Name: "pat", Env: []string{"PAT_KEY"}}}, nil
			case "broken":
				return nil, nil, errors.New("names token entry \"gone\"")
			}
			return []config.StaticToken{
					{Name: "openai", Env: []string{"OPENAI_API_KEY", "OPENAI_KEY"}, ConfigEnv: map[string]string{"OPENAI_BASE_URL": "https://api.example"}},
					{Name: "telegram", Env: []string{"TELEGRAM_TOKEN"}},
				},
				[]config.StaticToken{{Name: "pat", Env: []string{"PAT_KEY"}}}, nil
		},
		Getenv: func(k string) string {
			if k == "TELEGRAM_TOKEN" {
				return leftoverValue
			}
			return ""
		},
	}
	g.h = s.Handler()
	return g
}

// send makes a request as the signed-in page; edit changes it.
func (g *leftoverRig) send(method, project string, edit func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/profiles/"+project+"/leftovers", nil)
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

func (g *leftoverRig) write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLeftoversOfAHostProject(t *testing.T) {
	g := newLeftoverRig(t)
	rc, env := filepath.Join(g.home, ".zshrc"), filepath.Join(g.project, ".env")
	g.write(t, rc, "export OPENAI_API_KEY="+leftoverValue+"\nPAT_KEY="+leftoverValue+"\nOPENAI_BASE_URL="+leftoverValue+"\n")
	g.write(t, env, "# old\nOPENAI_KEY="+leftoverValue+"\n")
	w := g.send("GET", "hosty", nil)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if strings.Contains(w.Body.String(), "FAKE") {
		t.Fatalf("the value is in the answer: %s", w.Body)
	}
	var got, want any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	wantJSON, _ := json.Marshal(map[string]any{
		"found": []any{
			map[string]any{"name": "OPENAI_API_KEY", "file": "~/.zshrc", "path": rc, "line": 1},
			map[string]any{"name": "OPENAI_KEY", "file": env, "path": env, "line": 2},
		},
		"server": []any{"TELEGRAM_TOKEN"},
		"unread": []any{},
		"capped": false,
	})
	json.Unmarshal(wantJSON, &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("body %s, want %s", w.Body, wantJSON)
	}
}

// A variable that a token reads its value from is that token's source: removing
// that "copy" would take a key away, whichever project binds the token.
func TestLeftoversLeaveOutWhatATokenReadsItsValueFrom(t *testing.T) {
	g := newLeftoverRig(t)
	env := func(v string) config.KeyRef { return config.KeyRef{Type: "env", Var: v} }
	stored := config.KeyRef{Type: "store"}
	bound := []config.StaticToken{
		{Name: "own", Value: env("OWN_KEY"), Env: []string{"OWN_KEY", "ALIAS_KEY"}},
		{Name: "renamed", Value: env("SOURCE_KEY"), Env: []string{"RENAMED_KEY"}},
		// Stored values for variables that other tokens read.
		{Name: "stored", Value: stored, Env: []string{"SOURCE_KEY", "UNBOUND_KEY", "PLAIN_KEY"}},
	}
	g.s.Leftovers.TokensFor = func(string) (tokens, pats []config.StaticToken, err error) { return bound, nil, nil }
	// What is defined: the bound ones, and one that no project here binds.
	g.s.Profiles.SetStaticTokens(append(slices.Clone(bound),
		config.StaticToken{Name: "unbound", Value: env("UNBOUND_KEY"), Env: []string{"ELSE_KEY"}}))
	g.s.Leftovers.Getenv = func(string) string { return leftoverValue }
	var rc strings.Builder
	for _, n := range []string{"OWN_KEY", "ALIAS_KEY", "RENAMED_KEY", "SOURCE_KEY", "UNBOUND_KEY", "PLAIN_KEY"} {
		rc.WriteString(n + "=" + leftoverValue + "\n")
	}
	g.write(t, filepath.Join(g.home, ".zshrc"), rc.String())
	w := g.send("GET", "hosty", nil)
	var got struct {
		Found  []struct{ Name string }
		Server []string
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	found := []string{}
	for _, f := range got.Found {
		found = append(found, f.Name)
	}
	want := []string{"ALIAS_KEY", "RENAMED_KEY", "PLAIN_KEY"}
	if !reflect.DeepEqual(found, want) || !reflect.DeepEqual(got.Server, want) {
		t.Errorf("found %q, server %q, want both %q", found, got.Server, want)
	}
}

// A pipe in the folder and in home is named for the Host project, and for no
// other one is anything opened.
func TestLeftoversLookOnlyForAHostProjectWithTokens(t *testing.T) {
	g := newLeftoverRig(t)
	for _, p := range []string{filepath.Join(g.project, ".env"), filepath.Join(g.home, ".zshrc")} {
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(project string) *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- g.send("GET", project, nil) }()
		select {
		case w := <-done:
			return w
		case <-time.After(time.Second):
			t.Fatalf("%s: no answer within 1 s", project)
			return nil
		}
	}
	const empty = `{"found":[],"server":[],"unread":[],"capped":false}`
	for _, project := range []string{"boxy", "unset", "bare"} {
		w := ask(project)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != empty {
			t.Errorf("%s: %d %s, want 200 %s", project, w.Code, w.Body, empty)
		}
	}
	// Box projects do not even resolve their tokens.
	if want := []string{"bare"}; !reflect.DeepEqual(g.asked, want) {
		t.Errorf("tokens asked for %q, want %q", g.asked, want)
	}
	w := ask("hosty")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"unread":["~/.zshrc",`) || !strings.Contains(w.Body.String(), "/.env") {
		t.Errorf("hosty: %d %s, want both pipes unread", w.Code, w.Body)
	}
}

// A project folder whose disk does not answer is not opened, not even through a
// line of a startup file, and it is named: silence would read as clean.
func TestLeftoversNameAProjectFolderThatDoesNotAnswer(t *testing.T) {
	g := newLeftoverRig(t)
	sourced := filepath.Join(g.project, "env.sh")
	g.write(t, filepath.Join(g.home, ".zshrc"), "export OPENAI_API_KEY="+leftoverValue+"\nsource "+sourced+"\n")
	g.write(t, filepath.Join(g.project, ".env"), "OPENAI_KEY="+leftoverValue+"\n")
	g.write(t, sourced, "export OPENAI_KEY="+leftoverValue+"\n")
	hungFolder(t, g.project)
	w := g.send("GET", "hosty", nil)
	var got struct {
		Found  []struct{ Name, File string }
		Server []string
		Unread []string
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// What does not lie in the folder is still looked at.
	if len(got.Found) != 1 || got.Found[0].File != "~/.zshrc" || !slices.Equal(got.Server, []string{"TELEGRAM_TOKEN"}) {
		t.Errorf("found %+v, server %q, want the line of ~/.zshrc alone", got.Found, got.Server)
	}
	if !slices.Equal(got.Unread, []string{g.project}) {
		t.Errorf("unread %q, want the project folder", got.Unread)
	}
}

func TestLeftoversNeedThisPagesBrowser(t *testing.T) {
	g := newLeftoverRig(t)
	for name, edit := range map[string]func(*http.Request){
		"a device token": func(r *http.Request) {
			r.Header.Del("Cookie")
			r.Header.Set("Authorization", "Bearer "+g.token)
		},
		"cross-site":     func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"another origin": func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") },
	} {
		w := g.send("GET", "hosty", edit)
		var body struct{ Error string }
		json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != 403 || body.Error != "checking for leftover keys needs this page's signed-in browser session" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q", name, got)
		}
	}
	if len(g.asked) != 0 {
		t.Errorf("a refused request asked for tokens: %q", g.asked)
	}
}

func TestLeftoversRefusals(t *testing.T) {
	g := newLeftoverRig(t)
	if w := g.send("POST", "hosty", nil); w.Code != 405 || w.Header().Get("Allow") != "GET" {
		t.Errorf("POST: %d, Allow %q", w.Code, w.Header().Get("Allow"))
	}
	if w := g.send("GET", "nope", nil); w.Code != 404 {
		t.Errorf("unknown project: %d %s", w.Code, w.Body)
	}
	// Not knowing the names is not "looked and found nothing".
	if w := g.send("GET", "broken", nil); w.Code != 500 || strings.Contains(w.Body.String(), "gone") {
		t.Errorf("tokens not told: %d %s", w.Code, w.Body)
	}
	g.s.Leftovers = nil
	if w := g.send("GET", "hosty", nil); w.Code != 404 {
		t.Errorf("not wired: %d %s", w.Code, w.Body)
	}
}

package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/unattended"
)

// fakeUnattended answers every press with err and notes it.
type fakeUnattended struct {
	calls []string
	err   error
	gone  bool // the connection was removed
	some  bool // the list of setups is not complete, and not empty
}

func (f *fakeUnattended) note(s ...string) error {
	f.calls = append(f.calls, strings.Join(s, " "))
	return f.err
}

func (f *fakeUnattended) View(c string) (unattended.View, error) {
	f.calls = append(f.calls, "view "+c)
	if f.gone || errors.Is(f.err, unattended.ErrNoConnection) {
		return unattended.View{}, unattended.ErrNoConnection
	}
	return unattended.View{Connection: c, Phase: unattended.PhaseOn}, nil
}

func (f *fakeUnattended) Start(c, actor string) (unattended.View, error) {
	return unattended.View{}, f.note("start", c, actor)
}

var apiApps = []unattended.AppView{{Project: "web", App: "1cost", Actions: []string{"ce:GetCostAndUsage"}, Covered: true}}

const apiAppsJSON = `"apps":[{"project":"web","app":"1cost","actions":["ce:GetCostAndUsage"],"covered":true}],"file":"the file"`

func (f *fakeUnattended) Check(_ context.Context, c, pasted string) (unattended.Report, error) {
	return unattended.Report{OK: true, Digest: "d", Changed: true, Apps: apiApps, File: "the file"}, f.note("check", c, pasted)
}

func (f *fakeUnattended) TurnOn(_ context.Context, c, digest string, accept []string, actor string) error {
	return f.note("on", c, digest, strings.Join(accept, ","), actor)
}

func (f *fakeUnattended) TurnOff(c, actor string) error { return f.note("off", c, actor) }

func (f *fakeUnattended) Setups() ([]unattended.SetupItem, error) {
	f.calls = append(f.calls, "setups")
	if f.err != nil && !f.some {
		return nil, f.err
	}
	return []unattended.SetupItem{{ID: "0a0a0a0a", Damaged: true, Text: "why"}}, f.err
}

func (f *fakeUnattended) TurnOffSetup(id, actor string) error { return f.note("off setup", id, actor) }

// Setups that no connection shows are listed and turned off by their id.
func TestUnattendedAPISetups(t *testing.T) {
	origin := "http://" + host
	f := &fakeUnattended{}
	srv := &Server{Unattended: f}
	w := do(srv.handleUnattendedList, storeReq("GET", unattendedListPath, "", "", credCookie))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `{"setups":[{"id":"0a0a0a0a","damaged":true,"text":"why"}]}`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	w = do(srv.handleUnattended, storeReq("POST", unattendedPath+"setups/0a0a0a0a/off", "", origin, credCookie))
	if w.Code != 200 || !slices.Contains(f.calls, "off setup 0a0a0a0a "+storeActor) || !strings.Contains(w.Body.String(), `"setups":[`) {
		t.Errorf("%d %s, calls %q", w.Code, w.Body, f.calls)
	}
	// A connection of that name keeps its own path.
	f.calls = nil
	if w = do(srv.handleUnattended, storeReq("POST", unattendedPath+"setups/off", "", origin, credCookie)); w.Code != 200 || f.calls[0] != "off setups "+storeActor {
		t.Errorf("%d, calls %q", w.Code, f.calls)
	}
	// What cannot be listed is said, not hidden behind an empty list.
	f.err = errors.New("the folder has mode 0755")
	if w = do(srv.handleUnattendedList, storeReq("GET", unattendedListPath, "", "", credCookie)); w.Code != 200 || !strings.Contains(w.Body.String(), `"error":"The folder has mode 0755."`) || !strings.Contains(w.Body.String(), `"setups":[]`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	f.some = true
	if w = do(srv.handleUnattendedList, storeReq("GET", unattendedListPath, "", "", credCookie)); !strings.Contains(w.Body.String(), `"error":"The folder has mode 0755."`) || !strings.Contains(w.Body.String(), `"id":"0a0a0a0a"`) {
		t.Errorf("those that are known are not there: %s", w.Body)
	}
	f.err = unattended.ErrNoSetup
	if w = do(srv.handleUnattended, storeReq("POST", unattendedPath+"setups/0b0b0b0b/off", "", origin, credCookie)); w.Code != 404 || !strings.Contains(w.Body.String(), "no_setup") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	for name, r := range map[string][2]any{"token": {origin, credBearer}, "other origin": {"http://evil.example", credCookie}} {
		f := &fakeUnattended{}
		srv := &Server{Unattended: f}
		get := do(srv.handleUnattendedList, storeReq("GET", unattendedListPath, "", r[0].(string), r[1].(credKind)))
		off := do(srv.handleUnattended, storeReq("POST", unattendedPath+"setups/0a0a0a0a/off", "", r[0].(string), r[1].(credKind)))
		if get.Code != 403 || off.Code != 403 || len(f.calls) != 0 {
			t.Errorf("%s: %d, %d, calls %q", name, get.Code, off.Code, f.calls)
		}
	}
}

// The old name of a connection that is gone turns its setup off, and the answer
// says so.
func TestUnattendedAPIOldName(t *testing.T) {
	f := &fakeUnattended{gone: true}
	w := do((&Server{Unattended: f}).handleUnattended, storeReq("POST", unattendedPath+"old/off", "", "http://"+host, credCookie))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"connection":"old"`) || !strings.Contains(w.Body.String(), `"phase":"off"`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestUnattendedAPI(t *testing.T) {
	for _, c := range []struct {
		method, path, body string
		call, answer       string
	}{
		{"GET", "sandbox", "", "view sandbox", `"phase":"on"`},
		{"POST", "sandbox/start", "", "start sandbox " + storeActor, `"phase":"on"`},
		{"POST", "sandbox/check", "", "check sandbox ", apiAppsJSON},
		{"POST", "sandbox/check", `{"output":"x"}`, "check sandbox x", `"digest":"d","changed":true`},
		{"POST", "a%20b/on", `{"digest":"d","accept_unpinned":["r1","r2"]}`, "on a b d r1,r2 " + storeActor, `"phase":"on"`},
		{"POST", "sandbox/off", "{}", "off sandbox " + storeActor, `"phase":"on"`},
	} {
		f := &fakeUnattended{}
		srv := &Server{Unattended: f}
		origin := ""
		if c.method == "POST" {
			origin = "http://" + host
		}
		w := do(srv.handleUnattended, storeReq(c.method, unattendedPath+c.path, c.body, origin, credCookie))
		if w.Code != 200 || len(f.calls) == 0 || f.calls[0] != c.call || !strings.Contains(w.Body.String(), c.answer) {
			t.Errorf("%s %s: %d %s, calls %q", c.method, c.path, w.Code, w.Body, f.calls)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: kept by the browser", c.path)
		}
	}
}

// A token, another page or no origin does nothing, not even a look.
func TestUnattendedAPIBrowserOnly(t *testing.T) {
	for _, path := range []string{"sandbox", "sandbox/start", "sandbox/check", "sandbox/on", "sandbox/off"} {
		for name, r := range map[string]struct {
			origin string
			kind   credKind
		}{
			"token":        {"http://" + host, credBearer},
			"other origin": {"http://evil.example", credCookie},
			"no origin":    {"", credCookie},
		} {
			f := &fakeUnattended{}
			method := "POST"
			if path == "sandbox" {
				if method = "GET"; name == "no origin" {
					continue // what a GET of the page looks like
				}
			}
			w := do((&Server{Unattended: f}).handleUnattended, storeReq(method, unattendedPath+path, "{}", r.origin, r.kind))
			if w.Code != 403 || len(f.calls) != 0 {
				t.Errorf("%s, %s: %d, calls %q", path, name, w.Code, f.calls)
			}
		}
	}
}

func TestUnattendedAPIErrors(t *testing.T) {
	not := &unattended.NotReadyError{Report: unattended.Report{OK: true, Digest: "new", Apps: apiApps, File: "the file"}, Why: "the list changed"}
	for _, c := range []struct {
		act    string
		err    error
		status int
		want   []string
	}{
		{"start", unattended.ErrSettingOff, 404, []string{"setting_off", "apps_unattended"}},
		{"check", unattended.ErrSettingOff, 404, []string{"setting_off"}},
		{"on", unattended.ErrSettingOff, 404, []string{"setting_off"}},
		{"start", unattended.ErrNoConnection, 404, []string{"no_connection"}},
		{"off", unattended.ErrNoConnection, 404, []string{"no_connection"}},
		{"on", not, 409, []string{"not_ready", `"digest":"new"`, apiAppsJSON, "The list changed."}},
		{"on", unattended.ErrWindowOpen, 409, []string{"window_open", "A write window is open in this account: wait until it ends, or end it, then turn this on."}},
		{"check", unattended.ErrNoApps, 409, []string{"refused"}},
		{"off", errors.Join(errors.New("no such key"), errors.New("Disable the trust anchor in AWS.")), 500,
			[]string{"No such key. Disable the trust anchor in AWS.", `"view":{"connection":"sandbox"`}},
		{"nothing", nil, 404, nil},
		{"on/more", nil, 404, nil},
	} {
		w := do((&Server{Unattended: &fakeUnattended{err: c.err}}).handleUnattended,
			storeReq("POST", unattendedPath+"sandbox/"+c.act, "{}", "http://"+host, credCookie))
		if w.Code != c.status || slices.ContainsFunc(c.want, func(s string) bool { return !strings.Contains(w.Body.String(), s) }) {
			t.Errorf("%s with %v: %d %s", c.act, c.err, w.Code, w.Body)
		}
	}
	for _, body := range []string{"{", `{"digset":"d"}`, `{"output":"` + strings.Repeat("x", unattendedBodyMax) + `"}`} {
		f := &fakeUnattended{}
		w := do((&Server{Unattended: f}).handleUnattended, storeReq("POST", unattendedPath+"sandbox/on", body, "http://"+host, credCookie))
		if w.Code/100 != 4 || len(f.calls) != 0 {
			t.Errorf("%.20q: %d, calls %q", body, w.Code, f.calls)
		}
	}
}

// The answers of a real setup hold the file, and never the key.
func TestUnattendedAPIHoldsNoKey(t *testing.T) {
	dir := t.TempDir()
	conn := config.AWSConnection{Name: "sandbox", AWSBinding: config.AWSBinding{SourceProfile: "sso", RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent", Region: "eu-west-1"}}
	real := unattended.New(unattended.Deps{Keys: unattended.NewFileKeys(dir), Dir: dir, Enabled: func() bool { return true },
		Conns: func() []config.AWSConnection { return []config.AWSConnection{conn} },
		Apps: func(string) ([]unattended.AppsOn, error) {
			return []unattended.AppsOn{{Project: "web", App: "1cost", Actions: []string{"ce:GetCostAndUsage"}}}, nil
		},
		Resign: func(string, string, string) error { return nil },
		Account: func(context.Context, config.AWSConnection) (unattended.AccountReader, error) {
			return nil, errors.New("not signed in")
		},
		Audit: func(string, string, string, string) error { return nil }})
	srv := &Server{Unattended: real}
	key := ""
	for i, c := range [][2]string{{"POST", "/start"}, {"GET", ""}, {"POST", "/check"}, {"POST", "/on"}, {"POST", "/off"}} {
		origin := map[bool]string{true: "http://" + host}[c[0] == "POST"]
		w := do(srv.handleUnattended, storeReq(c[0], unattendedPath+"sandbox"+c[1], "", origin, credCookie))
		if i == 0 {
			files, _ := filepath.Glob(filepath.Join(dir, "unattended", "*", "ca.pem"))
			if len(files) != 1 {
				t.Fatalf("no key was made: %d %s", w.Code, w.Body)
			}
			b, err := os.ReadFile(files[0])
			_, rest, ok := strings.Cut(string(b), "PRIVATE KEY-----\n")
			if err != nil || !ok {
				t.Fatal("no key in the file", err)
			}
			key = rest[:40]
		}
		if i < 2 && !strings.Contains(w.Body.String(), "BEGIN CERTIFICATE") {
			t.Errorf("%s: no file: %d %s", c, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), key) || strings.Contains(w.Body.String(), "PRIVATE KEY") {
			t.Errorf("%s: the answer holds the key", c)
		}
	}
}

// The routes stand behind the login of the whole server.
func TestUnattendedAPIRoutes(t *testing.T) {
	s, _ := routedServer(t)
	s.AllowedHosts = []string{host}
	s.Unattended = &fakeUnattended{}
	r := httptest.NewRequest("GET", unattendedPath+"sandbox", nil)
	r.Host = host
	w := httptest.NewRecorder()
	h := s.Handler()
	h.ServeHTTP(w, r)
	if w.Code != 401 && w.Code != 302 && w.Code != 303 {
		t.Errorf("without a login: %d", w.Code)
	}
	r = httptest.NewRequest("GET", unattendedPath+"sandbox", nil)
	r.Host = host
	iw := httptest.NewRecorder()
	s.Session.Issue(iw, false)
	r.AddCookie(iw.Result().Cookies()[0])
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var v unattended.View
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 || v.Connection != "sandbox" {
		t.Errorf("signed in: %d %s", w.Code, w.Body)
	}
}

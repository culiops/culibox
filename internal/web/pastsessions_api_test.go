package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
	"github.com/culiops/culibox/internal/session"
)

type resumeCall struct {
	place pastsessions.Place
	id    string
	form  *session.PastChoice
	actor string
}

// fakePast is the list. Every call is counted, so a refused request can be seen to
// have read and started nothing.
type fakePast struct {
	calls   int
	q       session.PastQuery
	page    session.PastPage
	item    session.PastDetail
	info    session.Info
	err     error
	resumed []resumeCall
}

func (f *fakePast) PastSessions(_ context.Context, q session.PastQuery) (session.PastPage, error) {
	f.calls++
	f.q = q
	return f.page, f.err
}

func (f *fakePast) PastItem(p pastsessions.Place, id string) (session.PastDetail, error) {
	f.calls++
	f.resumed = append(f.resumed, resumeCall{place: p, id: id})
	return f.item, f.err
}

func (f *fakePast) ResumePast(p pastsessions.Place, id string, form *session.PastChoice, actor string) (session.Info, error) {
	f.calls++
	f.resumed = append(f.resumed, resumeCall{p, id, form, actor})
	return f.info, f.err
}

const (
	pastURL       = "/api/past-sessions"
	pastItemURL   = "/api/past-sessions/item?place=box:0123456789ab&id=aaaa-1"
	pastResumeURL = "/api/past-sessions/resume"
	pastBody      = `{"place":"box:0123456789ab","id":"aaaa-1"}`
)

func pastAPI(f *fakePast) *API { return &API{Sessions: &mockSvc{}, Past: f} }

// pastDo sends a request through the server's own routes and guards.
func pastDo(t *testing.T, a *API, r *http.Request, who string) *httptest.ResponseRecorder {
	t.Helper()
	s, token := testServerWithAuth(t)
	s.API = a
	switch who {
	case "browser":
		iw := httptest.NewRecorder()
		s.Session.Issue(iw, false)
		r.AddCookie(iw.Result().Cookies()[0])
	case "token":
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestPastSessionsGates(t *testing.T) {
	const here = "https://example.com"
	for _, e := range []struct{ method, url, body string }{{"GET", pastURL, ""}, {"GET", pastItemURL, ""}, {"POST", pastResumeURL, pastBody}} {
		for _, tc := range []struct {
			name, who, origin, site string
			want                    int
		}{
			{"the page", "browser", here, "same-origin", 0},
			{"no login", "", here, "same-origin", 401},
			{"a device token", "token", here, "same-origin", 403},
			{"another site", "browser", "https://evil.example", "cross-site", 403},
			{"another site, no origin", "browser", "", "cross-site", 403},
			{"a sibling of the host", "browser", here, "same-site", 403},
			{"no origin", "browser", "", "", -1},
		} {
			t.Run(e.method+" "+e.url+" "+tc.name, func(t *testing.T) {
				f := &fakePast{}
				r := httptest.NewRequest(e.method, e.url, strings.NewReader(e.body))
				if tc.origin != "" {
					r.Header.Set("Origin", tc.origin)
				}
				if tc.site != "" {
					r.Header.Set("Sec-Fetch-Site", tc.site)
				}
				w := pastDo(t, pastAPI(f), r, tc.who)
				want, calls := tc.want, 0
				if want == -1 { // a browser's own GET names none; a change must
					want = 403
					if e.method == "GET" {
						want = 0
					}
				}
				if want == 0 {
					want, calls = 200, 1
					if e.method == "POST" {
						want = 201
					}
				}
				if w.Code != want || f.calls != calls {
					t.Fatalf("%d %s, asked %d times; want %d and %d", w.Code, w.Body, f.calls, want, calls)
				}
				if (e.method == "GET" && tc.who != "" || w.Code < 300) && w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("Cache-Control %q", w.Header().Get("Cache-Control"))
				}
			})
		}
	}
}

func TestPastSessionsMethods(t *testing.T) {
	for url, allow := range map[string]string{pastURL: "GET", pastItemURL: "GET", pastResumeURL: "POST"} {
		for _, m := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"} {
			if m == allow {
				continue
			}
			f := &fakePast{}
			r := httptest.NewRequest(m, url, strings.NewReader(pastBody))
			r.Header.Set("Origin", "https://example.com")
			if w := pastDo(t, pastAPI(f), r, "browser"); w.Code != 405 || w.Header().Get("Allow") != allow || f.calls != 0 {
				t.Errorf("%s %s: %d, Allow %q, asked %d times", m, url, w.Code, w.Header().Get("Allow"), f.calls)
			}
		}
	}
}

func TestPastSessionsNotThere(t *testing.T) {
	a := &API{Sessions: &mockSvc{}}
	if w := do(a.handlePastSessions, storeReq("GET", pastURL, "", "", credCookie)); w.Code != 404 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestPastListBounds(t *testing.T) {
	long := strings.Repeat("a", 201)
	for _, tc := range []struct {
		query string
		want  int
		q     session.PastQuery
	}{
		{"", 200, session.PastQuery{Limit: 30}},
		{"?q=l%C3%B4gin+x&project=my+app&limit=100&offset=60", 200, session.PastQuery{Text: "lôgin x", Project: "my app", Limit: 100, Offset: 60}},
		{"?q=" + long[:200] + "&limit=1&offset=100000", 200, session.PastQuery{Text: long[:200], Limit: 1, Offset: 100000}},
		{"?project=../../etc", 200, session.PastQuery{Project: "../../etc", Limit: 30}}, // a name to compare, no path
		{"?limit=0", 400, session.PastQuery{}},
		{"?limit=-1", 400, session.PastQuery{}},
		{"?limit=101", 400, session.PastQuery{}},
		{"?limit=x", 400, session.PastQuery{}},
		{"?limit=99999999999999999999", 400, session.PastQuery{}},
		{"?offset=-1", 400, session.PastQuery{}},
		{"?offset=100001", 400, session.PastQuery{}},
		{"?offset=1.5", 400, session.PastQuery{}},
		{"?q=" + long, 400, session.PastQuery{}},
		{"?project=" + long, 400, session.PastQuery{}},
	} {
		f := &fakePast{}
		w := do(pastAPI(f).handlePastSessions, storeReq("GET", pastURL+tc.query, "", "", credCookie))
		if w.Code != tc.want || f.q != tc.q || (f.calls == 1) != (tc.want == 200) {
			t.Errorf("%.60s: %d %s, asked %+v", tc.query, w.Code, w.Body, f.q)
		}
	}
	f := &fakePast{err: errors.New("open /home/user/secret/place: denied")}
	if w := do(pastAPI(f).handlePastSessions, storeReq("GET", pastURL, "", "", credCookie)); w.Code != 503 || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// The page drops a search when the next letter is typed: no error, and none logged.
func TestPastListDropped(t *testing.T) {
	r := storeReq("GET", pastURL, "", "", credCookie)
	ctx, cancel := context.WithCancel(r.Context())
	cancel()
	f := &fakePast{err: context.Canceled}
	w := do(pastAPI(f).handlePastSessions, r.WithContext(ctx))
	if w.Body.Len() != 0 || f.calls != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestPastNamed(t *testing.T) {
	long := strings.Repeat("a", 201)
	for _, tc := range []struct{ place, id string }{{"", "a"}, {"box:1", ""}, {long, "a"}, {"box:1", long}} {
		f := &fakePast{}
		a := pastAPI(f)
		if w := do(a.handlePastItem, storeReq("GET", "/api/past-sessions/item?place="+tc.place+"&id="+tc.id, "", "", credCookie)); w.Code != 400 || f.calls != 0 {
			t.Errorf("item %.20q %.20q: %d", tc.place, tc.id, w.Code)
		}
		body := fmt.Sprintf(`{"place":%q,"id":%q}`, tc.place, tc.id)
		if w := do(a.handlePastResume, storeReq("POST", pastResumeURL, body, "http://"+host, credCookie)); w.Code != 400 || f.calls != 0 {
			t.Errorf("resume %.20q %.20q: %d", tc.place, tc.id, w.Code)
		}
	}
}

// Each refusal has its own answer, and none says where CuliBox looked.
func TestPastResumeRefusals(t *testing.T) {
	const secret = "/home/user/.local/share/culibox/boxstate/conversations/feedfacecafe"
	for _, tc := range []struct {
		err       error
		status    int
		code, msg string
	}{
		{&session.NeedsFormError{Reason: "Permission mode is now Bypass"}, 409, "needs_form", "Permission mode is now Bypass"},
		{&session.OpenError{SessionID: "claude-3"}, 409, "conversation_open", (&session.OpenError{SessionID: "x"}).Error()},
		{&session.OpenError{}, 409, "conversation_open", (&session.OpenError{}).Error()},
		{&session.OpenError{SessionID: "claude-3", Left: true}, 409, "agent_left", "The last session of this conversation has ended, but CuliBox cannot tell whether its agent still runs in the box. End that session, then resume it from Past sessions."},
		{&session.OpenError{Left: true}, 409, "agent_left", (&session.OpenError{Left: true}).Error()},
		{session.ErrConversationBusy, 409, "conversation_busy", session.ErrConversationBusy.Error()},
		{session.ErrEndedMeanwhile, 409, "", "This session was ended while it was being started, so it does not run."},
		{session.ErrResumeChanged, 409, "project_changed", "The project changed while the session started. Try again."},
		{&session.PastOffError{Reason: "The private copy is gone"}, 410, "resume_gone", "The private copy is gone"},
		{fmt.Errorf("%s: %w", secret, session.ErrResumeGone), 410, "resume_gone", session.ErrResumeGone.Error()},
		{fmt.Errorf("%s: %w", secret, session.ErrPastNotListed), 404, "not_listed", session.ErrPastNotListed.Error()},
		{fmt.Errorf("%s: %w", secret, session.ErrPastSlow), 503, "past_slow", session.ErrPastSlow.Error()},
		{session.ErrPastProject, 400, "", session.ErrPastProject.Error()},
		{session.ErrResumeAudit, 503, "audit_unavailable", session.ErrResumeAudit.Error()},
		{launcher.ErrStoreLocked, 423, "store_locked", launcher.ErrStoreLocked.Error()},
		{launcher.ErrUnknownAgent, 400, "", unknownAgentMsg},
		{fmt.Errorf("%w: no box can be used now", box.ErrBoxUnavailable), 400, "box_unavailable", box.ErrBoxUnavailable.Error() + ": no box can be used now"},
	} {
		f := &fakePast{err: tc.err}
		w := do(pastAPI(f).handlePastResume, storeReq("POST", pastResumeURL, pastBody, "http://"+host, credCookie))
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		code, _ := got["code"].(string)
		if w.Code != tc.status || code != tc.code || got["error"] != tc.msg {
			t.Errorf("%v: %d %s", tc.err, w.Code, w.Body)
		}
		var open *session.OpenError
		if sid, there := got["session_id"]; errors.As(tc.err, &open) && (open.SessionID != "") != there || there && sid != open.SessionID {
			t.Errorf("%v: %s", tc.err, w.Body)
		}
	}
	for err, status := range map[error]int{session.ErrPastNotListed: 404, session.ErrPastSlow: 503} {
		f := &fakePast{err: fmt.Errorf("%s: %w", secret, err)}
		if w := do(pastAPI(f).handlePastItem, storeReq("GET", pastItemURL, "", "", credCookie)); w.Code != status || strings.Contains(w.Body.String(), secret) {
			t.Errorf("item %v: %d %s", err, w.Code, w.Body)
		}
	}
}

// Where it ran is not a request's to say. Nothing is started for a body that tries.
func TestPastResumeBody(t *testing.T) {
	form := func(more string) string {
		return `{"place":"box:0123456789ab","id":"aaaa-1","form":{"name":"n","options":{}` + more + `}}`
	}
	for _, body := range []string{
		"", "null1", "[]", "{", pastBody + "{}", pastBody + "x",
		`{"place":"box:0123456789ab","id":"aaaa-1","expect":null}`,
		`{"place":"box:0123456789ab","id":"aaaa-1","cwd":"/"}`,
		form(`,"cwd":"/home/user/x"`), form(`,"runtime":"host"`), form(`,"clone":false`), form(`,"account":"work"`),
		form(`,"prompt":"hi"`), form(`,"login":true`), form(`,"add_root":true`), form(`,"agent_locked":false`),
		form(`,"host_own_login":["gitlab"]`), form(`,"replyable":"yes"`),
		form(`,"options":{"x":"` + strings.Repeat("a", 64<<10) + `"}`),
	} {
		f := &fakePast{}
		if w := do(pastAPI(f).handlePastResume, storeReq("POST", pastResumeURL, body, "http://"+host, credCookie)); w.Code != 400 || f.calls != 0 {
			t.Errorf("%.90s: %d %s, asked %d times", body, w.Code, w.Body, f.calls)
		}
	}
}

// What the page sends (testdata/past-resume.json, held to the page by
// jstest/past-contract.test.js) is what the session layer is asked for.
func TestPastResumeAsks(t *testing.T) {
	raw, err := os.ReadFile("testdata/past-resume.json")
	if err != nil {
		t.Fatal(err)
	}
	var bodies map[string]json.RawMessage
	if err := json.Unmarshal(raw, &bodies); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	want := map[string]resumeCall{
		"click": {"box:0123456789ab", "aaaa-1", nil, "web"},
		"locked": {"box:0123456789ab", "aaaa-1", &session.PastChoice{Name: "Fix the login", Replyable: &yes,
			Options: map[string]any{"model": "sonnet", "permission_mode": "plan"}}, "web"},
		"picked": {"host:default", "aaaa-2", &session.PastChoice{Project: "ops", Replyable: &no, HostDropsAck: true, HostOwnLogin: []string{"github"},
			Options: map[string]any{"model": "opus", "permission_mode": "manual"}}, "web"},
	}
	for name, call := range want {
		f := &fakePast{info: session.Info{ID: "web-1", Agent: "web", Runtime: "box"}}
		a := pastAPI(f)
		var asked launcher.SpawnSpec
		a.OptionsDropped = func(s launcher.SpawnSpec) []launcher.OptionDrop {
			asked = s
			return []launcher.OptionDrop{{Key: "model", Reason: "not offered"}}
		}
		w := do(a.handlePastResume, storeReq("POST", pastResumeURL, string(bodies[name]), "http://"+host, credCookie))
		if w.Code != 201 || len(f.resumed) != 1 || !reflect.DeepEqual(f.resumed[0], call) {
			t.Errorf("%s: %d %s, asked %+v", name, w.Code, w.Body, f.resumed)
			continue
		}
		var got struct {
			ID      string                `json:"id"`
			Dropped []launcher.OptionDrop `json:"options_dropped"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.ID != "web-1" || (len(got.Dropped) == 1) != (call.form != nil) {
			t.Errorf("%s: answered %s (%v)", name, w.Body, err)
		}
		if call.form != nil && (asked.Agent != "web" || !reflect.DeepEqual(asked.Options, call.form.Options)) {
			t.Errorf("%s: dropped options asked of %+v", name, asked)
		}
	}
}

func TestPastHostileTitle(t *testing.T) {
	const bad = `</script><img src=x onerror=alert(1)>"\u0000`
	f := &fakePast{page: session.PastPage{Rows: []session.PastRow{{Place: "box:1", ID: "a", Title: bad}}, Total: 1}, item: session.PastDetail{FirstMessage: bad}}
	for _, w := range []*httptest.ResponseRecorder{
		do(pastAPI(f).handlePastSessions, storeReq("GET", pastURL, "", "", credCookie)),
		do(pastAPI(f).handlePastItem, storeReq("GET", pastItemURL, "", "", credCookie)),
	} {
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" || strings.Contains(w.Body.String(), "<") {
			t.Fatalf("%d %q %s", w.Code, w.Header().Get("Content-Type"), w.Body)
		}
	}
}

var updatePast = flag.Bool("update-past", false, "rewrite testdata/past-sessions.json from the endpoints' answers")

// testdata/past-sessions.json is what the endpoints answer, and what
// jstest/past-contract.test.js gives the page: a field that is renamed, added or
// gone fails here, and one the page reads that is not in it fails there.
func TestPastSessionsGolden(t *testing.T) {
	at := time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)
	yes := true
	full := session.PastRow{Place: "box:0123456789ab", ID: "aaaa-1", Title: "Fix the login", Name: "api work", Project: "web", Tier: "copy", Cwd: "/home/user/web/api",
		LastActivity: at, State: session.PastForm, Reason: "Permission mode is now Bypass", SessionID: "web-7", CanNew: true}
	row := func(id, state string, f func(*session.PastRow)) session.PastRow {
		r := full
		r.ID, r.Title, r.Name, r.State, r.Reason, r.SessionID, r.CanNew = id, "Chat "+id, "", state, "", "", false
		f(&r)
		return r
	}
	rows := []session.PastRow{
		row("aaaa-1", session.PastForm, func(r *session.PastRow) { r.Reason = full.Reason }),
		row("aaaa-2", session.PastForm, func(r *session.PastRow) {
			r.Place, r.Project, r.Tier, r.Reason = "host:default", "", "host", "CuliBox has no record of how this was started, so check the settings first"
		}),
		row("aaaa-3", session.PastReady, func(r *session.PastRow) { r.Tier, r.LastActivity = "box", time.Time{} }),
		row("aaaa-4", session.PastOpen, func(r *session.PastRow) { r.SessionID = "web-7" }),
		row("aaaa-5", session.PastOff, func(r *session.PastRow) { r.Name, r.Reason, r.CanNew = full.Name, "The project web is gone", true }),
	}
	form := &session.PastStart{Agent: "web", AgentLocked: true, Cwd: full.Cwd, Runtime: "box", Clone: true, Account: "work",
		Options: map[string]any{"model": "sonnet", "permission_mode": "plan"}, Replyable: &yes, Name: "Fix the login", Reason: full.Reason}
	detail := session.PastDetail{PastRow: rows[0], FirstMessage: "please fix\nthe login", Branch: "fix/login", Model: "claude-sonnet-5", Permission: "plan",
		Account: "work", Started: at.Add(-time.Hour), Form: form}
	picked := session.PastDetail{PastRow: rows[1], FirstMessage: "look at this", Account: "default", Started: at,
		Form: &session.PastStart{Cwd: full.Cwd, Runtime: "host", Account: "default", Options: map[string]any{}, Reason: rows[1].Reason}}
	page := session.PastPage{Rows: rows, Total: 12, Projects: []string{"web", "ops"}, Unmatched: 2, Partial: true, Unreadable: true}
	filled(t, full, "Account", "Branch") // those two are not in a row's JSON
	filled(t, detail, "PastRow")
	filled(t, *form)
	filled(t, page)

	answer := func(url string, f *fakePast) json.RawMessage {
		w := pastDo(t, pastAPI(f), httptest.NewRequest("GET", url, nil), "browser")
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", url, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	got, err := json.MarshalIndent(map[string]json.RawMessage{
		"list": answer(pastURL, &fakePast{page: page}), "item": answer(pastItemURL, &fakePast{item: detail}), "picked": answer(pastItemURL, &fakePast{item: picked}),
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	const file = "testdata/past-sessions.json"
	if *updatePast {
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if want, err := os.ReadFile(file); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s is not what the endpoints answer (%v): run this test with -update-past, then jstest/past-contract.test.js", file, err)
	}
}

// filled checks that a sample has a value in each field, so that a new field
// cannot stay out of the golden.
func filled(t *testing.T, v any, except ...string) {
	t.Helper()
	rv := reflect.ValueOf(v)
	for i := range rv.NumField() {
		if name := rv.Type().Field(i).Name; rv.Field(i).IsZero() && !strings.Contains(strings.Join(except, " "), name) {
			t.Errorf("%T.%s has no value in the sample", v, name)
		}
	}
}

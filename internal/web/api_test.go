package web

import (
	"context"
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
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/abduco"
	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/secrets"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/session"
)

type mockSvc struct {
	list             []session.Info
	getOK            bool
	killed, killedBy string
	spawnInfo        session.Info
	spawnErr         error
	spawnedCwd       string
	spawnedOptions   map[string]any
	spawnedRuntime   string
	spawnedAccount   string
	spawnedLogin     bool
	renamedID        string
	renamedName      string
	renameErr        error
	usage            session.Usage
	usageOK          bool
	attr             session.Attribution
	attrOK           bool
	peek             session.Peek
	peekOK           bool
	setReplyableID   string
	setReplyableV    bool
	setReplyableErr  error
	sendMessageID    string
	sendMessageV     string
	sendMessageErr   error

	spawnedPrompt    string
	spawnedReplyable *bool
	spawnedParentID  string
	spawnedSpec      launcher.SpawnSpec
	interruptID      string
	reattachID       string
	reattachErr      error
	interruptErr     error
	answerID         string
	answerChoice     string
	answerSHA        string
	answerErr        error
	restartID        string
	restartActor     string
	savedTokenID     string
	updateAgentID    string
	getAgent         string // Get's Info.Agent
	restartInfo      session.Info
	restartErr       error
	bringHomeID      string
	bringHomeOver    []string
	bringHomeActor   string
	bringHomeErr     error
	boxOut           map[string]string // session id -> box output dir (boxed sessions only)
	markSeenCalls    int
	reopenN          int
	reopenErr        error
	reopenCalls      int
	reopenActor      string
	reopenState      session.ReopenStatus
}

func (m *mockSvc) List() []session.Info { return m.list }
func (m *mockSvc) MarkSeen()            { m.markSeenCalls++ }
func (m *mockSvc) Spawn(s launcher.SpawnSpec) (session.Info, error) {
	m.spawnedCwd = s.Cwd
	m.spawnedOptions = s.Options
	m.spawnedRuntime = s.Runtime
	m.spawnedAccount = s.Account
	m.spawnedLogin = s.Login
	m.spawnedPrompt = s.Prompt
	m.spawnedReplyable = s.Replyable
	m.spawnedParentID = s.ParentID
	m.spawnedSpec = s
	if m.spawnErr != nil {
		return session.Info{}, m.spawnErr
	}
	return m.spawnInfo, nil
}

func TestAPI_ForwardsOptions(t *testing.T) {
	svc := &mockSvc{spawnInfo: session.Info{ID: "x"}}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions",
		strings.NewReader(`{"agent":"claude","options":{"skip":true,"effort":"high"}}`)))
	if rec.Code != 201 {
		t.Fatalf("code %d", rec.Code)
	}
	if svc.spawnedOptions["skip"] != true || svc.spawnedOptions["effort"] != "high" {
		t.Fatalf("options not forwarded: %v", svc.spawnedOptions)
	}
}
func TestAPI_ForwardsAccount(t *testing.T) {
	svc := &mockSvc{spawnInfo: session.Info{ID: "x"}}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions",
		strings.NewReader(`{"agent":"claude","account":"work"}`)))
	if rec.Code != 201 {
		t.Fatalf("code %d", rec.Code)
	}
	if svc.spawnedAccount != "work" {
		t.Fatalf("account not forwarded: %q", svc.spawnedAccount)
	}
}

func TestAPI_ForwardsLogin(t *testing.T) {
	svc := &mockSvc{spawnInfo: session.Info{ID: "x"}}
	a := &API{Sessions: svc}
	for _, c := range []struct {
		body string
		want bool
	}{{`{"agent":"claude","account":"work","login":true}`, true}, {`{"agent":"claude","account":"work"}`, false}} {
		rec := httptest.NewRecorder()
		a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions", strings.NewReader(c.body)))
		if rec.Code != 201 {
			t.Fatalf("code %d", rec.Code)
		}
		if svc.spawnedLogin != c.want {
			t.Fatalf("%s: login = %v, want %v", c.body, svc.spawnedLogin, c.want)
		}
	}
}

func TestAPI_LoginTakesNoFolder(t *testing.T) {
	svc := &mockSvc{spawnInfo: session.Info{ID: "x"}}
	a := &API{Sessions: svc, DefaultCwd: "/home/u/work", ProfileCwd: func(string) string { return "/home/u/repo" }}
	post := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions", strings.NewReader(body)))
		return rec
	}
	if rec := post(`{"agent":"claude","account":"work","login":true,"cwd":""}`); rec.Code != 201 || svc.spawnedCwd != "" {
		t.Fatalf("login: code %d cwd %q, want 201 and no folder from the profile or the default", rec.Code, svc.spawnedCwd)
	}
	for _, body := range []string{
		`{"agent":"claude","account":"work","login":true,"cwd":"/home/u/repo"}`,
		`{"agent":"claude","account":"work","login":true,"add_root":true}`,
	} {
		svc.spawnedCwd, svc.spawnedLogin = "unset", false
		rec := post(body)
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "a login session runs in its account's own folder") || svc.spawnedLogin {
			t.Fatalf("%s: code %d body %s", body, rec.Code, rec.Body.String())
		}
	}
	if post(`{"agent":"claude"}`); svc.spawnedCwd != "/home/u/repo" {
		t.Fatalf("a normal spawn still gets the profile's folder: %q", svc.spawnedCwd)
	}
}

// Account refusals name only what the caller just chose, so they are shown
// instead of the generic "could not start session".
func TestAPI_SpawnAccountRefusalsAreShown(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{launcher.ErrCodexAccount, "codex accounts are not supported"},
		{fmt.Errorf("%w %q", account.ErrUnknown, "ghost"), `unknown account "ghost"`},
		{fmt.Errorf("%w: profile %q carries secret X", launcher.ErrAccountConflict, "p"), "account conflict: profile \"p\" carries secret X"},
	}
	for _, c := range cases {
		svc := &mockSvc{spawnErr: c.err}
		a := &API{Sessions: svc}
		rec := httptest.NewRecorder()
		a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions",
			strings.NewReader(`{"agent":"claude","account":"work"}`)))
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != 400 || body["error"] != c.err.Error() || !strings.Contains(body["error"], c.want) {
			t.Fatalf("err %v: got %d %s, want 400 with %q", c.err, rec.Code, rec.Body, c.want)
		}
	}
}

func (m *mockSvc) Kill(id, actor string) error { m.killed, m.killedBy = id, actor; return nil }
func (m *mockSvc) Get(id string) (session.Info, bool) {
	return session.Info{ID: id, Name: m.renamedName, Agent: m.getAgent}, m.getOK
}
func (m *mockSvc) Rename(id, name string) error {
	m.renamedID, m.renamedName = id, name
	return m.renameErr
}
func (m *mockSvc) TimelineFor(id string, beforeMS int64, limit int) (session.Timeline, bool) {
	return session.Timeline{}, false
}
func (m *mockSvc) UsageFor(id string) (session.Usage, bool) { return m.usage, m.usageOK }
func (m *mockSvc) AttributionFor(id string) (session.Attribution, bool) {
	return m.attr, m.attrOK
}
func (m *mockSvc) PeekFor(id string) (session.Peek, bool) { return m.peek, m.peekOK }
func (m *mockSvc) BoxOutputDir(id string) (string, bool) {
	d, ok := m.boxOut[id]
	return d, ok
}
func (m *mockSvc) SetReplyable(id string, v bool) error {
	m.setReplyableID, m.setReplyableV = id, v
	return m.setReplyableErr
}
func (m *mockSvc) SendMessage(id, text string) error {
	m.sendMessageID, m.sendMessageV = id, text
	return m.sendMessageErr
}
func (m *mockSvc) Interrupt(id string) error { m.interruptID = id; return m.interruptErr }
func (m *mockSvc) Reattach(id string) error  { m.reattachID = id; return m.reattachErr }
func (m *mockSvc) Answer(id, choice, sha string) error {
	m.answerID, m.answerChoice, m.answerSHA = id, choice, sha
	return m.answerErr
}
func (m *mockSvc) Restart(id, actor string) (session.Info, error) {
	m.restartID, m.restartActor = id, actor
	return m.restartInfo, m.restartErr
}
func (m *mockSvc) UpdateAgent(id, actor string) (session.Info, error) {
	m.updateAgentID, m.restartActor = id, actor
	return m.restartInfo, m.restartErr
}
func (m *mockSvc) UseSavedToken(id, actor string) (session.Info, error) {
	m.savedTokenID, m.restartActor = id, actor
	return m.restartInfo, m.restartErr
}
func (m *mockSvc) ReopenStopped(actor string) (int, error) {
	m.reopenCalls++
	m.reopenActor = actor
	return m.reopenN, m.reopenErr
}
func (m *mockSvc) SessionsInBox(string) []BoxSession { return nil }
func (m *mockSvc) ReopenState() session.ReopenStatus { return m.reopenState }
func (m *mockSvc) BringHome(id string, overwrite []string, actor string) error {
	m.bringHomeID, m.bringHomeOver, m.bringHomeActor = id, overwrite, actor
	return m.bringHomeErr
}

func TestAPI_Attribution(t *testing.T) {
	svc := &mockSvc{attrOK: true, attr: session.Attribution{
		Tools:        []session.ToolStat{{Name: "Read", Kind: "tool", Calls: 33, CtxBytes: 1614490}},
		OutputTokens: 41000,
	}}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/x-1/attribution", nil))
	if rec.Code != 200 {
		t.Fatalf("code %d want 200", rec.Code)
	}
	var at session.Attribution
	_ = json.NewDecoder(rec.Body).Decode(&at)
	if len(at.Tools) != 1 || at.Tools[0].Name != "Read" || at.Tools[0].CtxBytes != 1614490 || at.OutputTokens != 41000 {
		t.Fatalf("body %+v", at)
	}
}

func TestAPI_AttributionMiss(t *testing.T) {
	svc := &mockSvc{attrOK: false}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/x-1/attribution", nil))
	if rec.Code != 204 {
		t.Fatalf("code %d want 204", rec.Code)
	}
}

func TestAPI_Usage(t *testing.T) {
	svc := &mockSvc{usageOK: true, usage: session.Usage{Model: "claude-opus-4-8", ContextTokens: 597348}}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/x-1/usage", nil))
	if rec.Code != 200 {
		t.Fatalf("code %d want 200", rec.Code)
	}
	var u session.Usage
	_ = json.NewDecoder(rec.Body).Decode(&u)
	if u.ContextTokens != 597348 || u.Model != "claude-opus-4-8" {
		t.Fatalf("body %+v", u)
	}
}

func TestAPI_UsageMiss(t *testing.T) {
	svc := &mockSvc{usageOK: false} // non-claude / no transcript
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/x-1/usage", nil))
	if rec.Code != 204 {
		t.Fatalf("code %d want 204", rec.Code)
	}
}

func TestPeekEndpoint(t *testing.T) {
	// 200 with the payload when PeekFor hits.
	svc := &mockSvc{peekOK: true, peek: session.Peek{Text: "line one", Pending: true}}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/x-1/peek", nil))
	if rec.Code != 200 {
		t.Fatalf("code %d want 200", rec.Code)
	}
	var p session.Peek
	_ = json.NewDecoder(rec.Body).Decode(&p)
	if p.Text != "line one" || !p.Pending {
		t.Fatalf("body %+v", p)
	}

	// 204 when PeekFor misses.
	svc = &mockSvc{peekOK: false}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/x-1/peek", nil))
	if rec.Code != 204 {
		t.Fatalf("code %d want 204", rec.Code)
	}

	// 405 on a non-GET method.
	rec = httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("POST", "/api/sessions/x-1/peek", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("code %d want 405", rec.Code)
	}

	// The path-suffix routing must not collide with the existing /usage and
	// /attribution branches: a peek-only fake should still 204 (not error) on
	// those routes, and a usage/attribution-only fake should still 204 on peek.
	svc = &mockSvc{peekOK: true, peek: session.Peek{Text: "x"}}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/x-1/usage", nil))
	if rec.Code != 204 {
		t.Fatalf("usage route code %d want 204 (peek must not have intercepted it)", rec.Code)
	}
	rec = httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/x-1/attribution", nil))
	if rec.Code != 204 {
		t.Fatalf("attribution route code %d want 204 (peek must not have intercepted it)", rec.Code)
	}
}

// replyableReq builds a same-origin JSON POST the /replyable handler accepts.
func replyableReq(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/sessions/x-1/replyable", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	return r
}

func TestReplyableEndpoint(t *testing.T) {
	// 204 on success.
	svc := &mockSvc{}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSession(rec, replyableReq(`{"replyable":true}`))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("success: code %d want 204, body %s", rec.Code, rec.Body)
	}
	if svc.setReplyableID != "x-1" || svc.setReplyableV != true {
		t.Fatalf("not forwarded: id=%q v=%v", svc.setReplyableID, svc.setReplyableV)
	}

	// 404 for an unknown id.
	svc = &mockSvc{setReplyableErr: session.ErrNoSession}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, replyableReq(`{"replyable":true}`))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id: code %d want 404, body %s", rec.Code, rec.Body)
	}

	// 403 for a non-claude session: the opt-in is scoped by isClaudeBin in the
	// session layer, and "no such session" would be a lie about a session that
	// is right there in the list.
	svc = &mockSvc{setReplyableErr: session.ErrNotClaude}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, replyableReq(`{"replyable":true}`))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-claude: code %d want 403, body %s", rec.Code, rec.Body)
	}

	// 405 on GET.
	svc = &mockSvc{}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	getReq := httptest.NewRequest(http.MethodGet, "/api/sessions/x-1/replyable", nil)
	a.handleSession(rec, getReq)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: code %d want 405, body %s", rec.Code, rec.Body)
	}

	// 400 on a malformed body.
	rec = httptest.NewRecorder()
	a.handleSession(rec, replyableReq(`{not json`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body: code %d want 400, body %s", rec.Code, rec.Body)
	}

	// 403 on a cross-origin POST with cookie credentials. This must call
	// handleSession DIRECTLY — the same way the other four cases do, bypassing
	// authGuard/csrfGuard entirely — so the rejection is produced by the
	// handler's own checkMutationGuard(w, r) call (api.go), not by the outer
	// router middleware. Going through the full router (as an earlier version
	// of this test did) reaches csrfGuard first: it rejects a non-bearer,
	// non-same-origin POST before the request ever hits the mux entry for
	// /api/sessions/, so the inline guard would never execute and the test
	// would still pass even if it were deleted from the handler. A direct
	// handleSession call has no authGuard-set credential in its context, so
	// credKindOf(r) reads credNone (not credBearer) exactly like an
	// unauthenticated-context cookie request would — checkMutationGuard's
	// sameOrigin(r) branch is what has to reject the cross-site header.
	svc = &mockSvc{}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	cross := httptest.NewRequest(http.MethodPost, "/api/sessions/x-1/replyable", strings.NewReader(`{"replyable":true}`))
	cross.Header.Set("Content-Type", "application/json")
	cross.AddCookie(&http.Cookie{Name: "session", Value: "irrelevant-to-the-inline-guard"})
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	a.handleSession(rec, cross)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site cookie POST: code %d want 403, body %s", rec.Code, rec.Body)
	}
}

// messageReq builds a same-origin JSON POST the /message handler accepts.
func messageReq(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/sessions/x-1/message", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	return r
}

func TestMessageEndpoint(t *testing.T) {
	// 204 on success.
	svc := &mockSvc{}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSession(rec, messageReq(`{"text":"hello"}`))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("success: code %d want 204, body %s", rec.Code, rec.Body)
	}
	if svc.sendMessageID != "x-1" || svc.sendMessageV != "hello" {
		t.Fatalf("not forwarded: id=%q text=%q", svc.sendMessageID, svc.sendMessageV)
	}

	// 400: malformed JSON body.
	svc = &mockSvc{}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, messageReq(`{not json`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body: code %d want 400, body %s", rec.Code, rec.Body)
	}
	// The status alone would still pass if a refactor moved the guard BELOW the
	// dispatch — on the one endpoint in this daemon that writes into a live
	// agent's terminal. Assert the side effect never happened.
	if svc.sendMessageID != "" {
		t.Fatalf("malformed body reached the session layer: id=%q text=%q", svc.sendMessageID, svc.sendMessageV)
	}

	// 400: ErrBadText mapping.
	svc = &mockSvc{sendMessageErr: session.ErrBadText}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, messageReq(`{"text":"two\nlines"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("ErrBadText: code %d want 400, body %s", rec.Code, rec.Body)
	}

	// 403: ErrNotReplyable mapping.
	svc = &mockSvc{sendMessageErr: session.ErrNotReplyable}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, messageReq(`{"text":"hello"}`))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("ErrNotReplyable: code %d want 403, body %s", rec.Code, rec.Body)
	}

	// 404: ErrNoSession mapping.
	svc = &mockSvc{sendMessageErr: session.ErrNoSession}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, messageReq(`{"text":"hello"}`))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("ErrNoSession: code %d want 404, body %s", rec.Code, rec.Body)
	}

	// 409: ErrNotWaiting and ErrPending are two distinct reasons collapsing to
	// the same status — assert both separately so neither being dropped or
	// swapped for the other slips past.
	svc = &mockSvc{sendMessageErr: session.ErrNotWaiting}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, messageReq(`{"text":"hello"}`))
	if rec.Code != http.StatusConflict {
		t.Fatalf("ErrNotWaiting: code %d want 409, body %s", rec.Code, rec.Body)
	}

	svc = &mockSvc{sendMessageErr: session.ErrPending}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, messageReq(`{"text":"hello"}`))
	if rec.Code != http.StatusConflict {
		t.Fatalf("ErrPending: code %d want 409, body %s", rec.Code, rec.Body)
	}

	// The page shows the words of the refusal.
	svc = &mockSvc{sendMessageErr: session.ErrAnswerBusy}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, messageReq(`{"text":"hello"}`))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Another answer is being sent to this session. Try again in a moment.") {
		t.Fatalf("ErrAnswerBusy: code %d want 409, body %s", rec.Code, rec.Body)
	}

	// 410: any other error (e.g. the PTY write failed — the session died
	// between the guard check and the write).
	svc = &mockSvc{sendMessageErr: errors.New("write failed")}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	a.handleSession(rec, messageReq(`{"text":"hello"}`))
	if rec.Code != http.StatusGone {
		t.Fatalf("write failure: code %d want 410, body %s", rec.Code, rec.Body)
	}

	// 405 on GET.
	svc = &mockSvc{}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	getReq := httptest.NewRequest(http.MethodGet, "/api/sessions/x-1/message", nil)
	a.handleSession(rec, getReq)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: code %d want 405, body %s", rec.Code, rec.Body)
	}
	if svc.sendMessageID != "" {
		t.Fatalf("GET reached the session layer: id=%q text=%q", svc.sendMessageID, svc.sendMessageV)
	}

	// 403 on a cross-origin POST with cookie credentials — same constraint as
	// the /replyable cross-origin case: call handleSession directly so the
	// rejection comes from checkMutationGuard inside the handler, not from
	// the outer router's csrfGuard (which would reject the request before it
	// ever reaches this branch and mask a deleted inline guard).
	svc = &mockSvc{}
	a = &API{Sessions: svc}
	rec = httptest.NewRecorder()
	cross := httptest.NewRequest(http.MethodPost, "/api/sessions/x-1/message", strings.NewReader(`{"text":"hello"}`))
	cross.Header.Set("Content-Type", "application/json")
	cross.AddCookie(&http.Cookie{Name: "session", Value: "irrelevant-to-the-inline-guard"})
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	a.handleSession(rec, cross)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site cookie POST: code %d want 403, body %s", rec.Code, rec.Body)
	}
	if svc.sendMessageID != "" {
		t.Fatalf("cross-site POST reached the session layer: id=%q text=%q", svc.sendMessageID, svc.sendMessageV)
	}
}

func TestAPI_Rename(t *testing.T) {
	svc := &mockSvc{getOK: true}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("PATCH", "/api/sessions/x-1",
		strings.NewReader(`{"name":"new"}`)))
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	if svc.renamedID != "x-1" || svc.renamedName != "new" {
		t.Fatalf("rename not forwarded: id=%q name=%q", svc.renamedID, svc.renamedName)
	}
	var info session.Info
	_ = json.NewDecoder(rec.Body).Decode(&info)
	if info.Name != "new" {
		t.Fatalf("body name=%q want new", info.Name)
	}
}

func TestAPI_RenameUnknown(t *testing.T) {
	svc := &mockSvc{renameErr: session.ErrNotFound}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("PATCH", "/api/sessions/nope",
		strings.NewReader(`{"name":"x"}`)))
	if rec.Code != 404 {
		t.Fatalf("code %d want 404", rec.Code)
	}
}

func TestAPI_RenameEmpty(t *testing.T) {
	svc := &mockSvc{renameErr: session.ErrInvalidName}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("PATCH", "/api/sessions/x-1",
		strings.NewReader(`{"name":"  "}`)))
	if rec.Code != 400 {
		t.Fatalf("code %d want 400", rec.Code)
	}
}

func TestAPI_ListSpawnDelete(t *testing.T) {
	svc := &mockSvc{
		list:      []session.Info{{ID: "bash-1", Agent: "bash"}},
		getOK:     true,
		spawnInfo: session.Info{ID: "bash-2", Agent: "bash"},
	}
	a := &API{Sessions: svc}

	rec := httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("GET", "/api/sessions", nil))
	if rec.Code != 200 {
		t.Fatalf("GET code %d", rec.Code)
	}
	var got []session.Info
	json.Unmarshal(rec.Body.Bytes(), &got)
	if len(got) != 1 || got[0].ID != "bash-1" {
		t.Fatalf("list %+v", got)
	}

	rec = httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions", strings.NewReader(`{"agent":"bash"}`)))
	if rec.Code != 201 {
		t.Fatalf("POST code %d body %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("DELETE", "/api/sessions/bash-1", nil))
	if rec.Code != 204 {
		t.Fatalf("DELETE code %d", rec.Code)
	}
	if svc.killed != "bash-1" {
		t.Fatalf("killed %q", svc.killed)
	}
}

func TestAPI_DefaultsCwd(t *testing.T) {
	svc := &mockSvc{spawnInfo: session.Info{ID: "x"}}
	a := &API{Sessions: svc, DefaultCwd: "/home/me"}

	rec := httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions", strings.NewReader(`{"agent":"bash"}`)))
	if svc.spawnedCwd != "/home/me" {
		t.Fatalf("empty cwd should default to DefaultCwd, got %q", svc.spawnedCwd)
	}

	rec = httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions", strings.NewReader(`{"agent":"bash","cwd":"/tmp/x"}`)))
	if svc.spawnedCwd != "/tmp/x" {
		t.Fatalf("explicit cwd should win, got %q", svc.spawnedCwd)
	}
}

func TestAPI_DeleteUnknownIs404(t *testing.T) {
	a := &API{Sessions: &mockSvc{getOK: false}}
	rec := httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("DELETE", "/api/sessions/ghost", nil))
	if rec.Code != 404 {
		t.Fatalf("want 404 got %d", rec.Code)
	}
}

func TestAPI_SpawnErrorIsStructured(t *testing.T) {
	a := &API{Sessions: &mockSvc{spawnErr: errors.New("unknown agent")}}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions", strings.NewReader(`{"agent":"x"}`)))
	if rec.Code != 400 {
		t.Fatalf("want 400 got %d", rec.Code)
	}
	var body map[string]string
	if json.Unmarshal(rec.Body.Bytes(), &body); body["error"] == "" {
		t.Fatalf("expected structured error body, got %s", rec.Body)
	}
}

// An unrecognised tier must be rejected outright. Falling through to a default
// would let a typo silently de-contain a session.
func TestSpawnRejectsUnknownRuntime(t *testing.T) {
	a := &API{Sessions: &mockSvc{spawnInfo: session.Info{ID: "x"}}, DefaultCwd: "/tmp"}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions",
		strings.NewReader(`{"agent":"bash","runtime":"vm"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body)
	}
}

func TestSpawnAcceptsTheHostTierOverride(t *testing.T) {
	svc := &mockSvc{spawnInfo: session.Info{ID: "x"}}
	a := &API{Sessions: svc, DefaultCwd: "/tmp"}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions",
		strings.NewReader(`{"agent":"bash","runtime":"host"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body = %s", rec.Code, rec.Body)
	}
	if svc.spawnedRuntime != "host" {
		t.Fatalf("spec.Runtime = %q, want host", svc.spawnedRuntime)
	}
}

// spawnCwd POSTs body to a handler whose ProfileCwd is pc and returns the cwd
// the session service was asked to spawn in.
func spawnCwd(t *testing.T, pc func(string) string, body string) string {
	t.Helper()
	svc := &mockSvc{spawnInfo: session.Info{ID: "x"}}
	a := &API{Sessions: svc, DefaultCwd: "/tmp", ProfileCwd: pc}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions", strings.NewReader(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body = %s", rec.Code, rec.Body)
	}
	return svc.spawnedCwd
}

func TestSpawnOmittedCwdUsesProfileDefault(t *testing.T) {
	pc := func(agent string) string {
		if agent == "p" {
			return "/srv/clone"
		}
		return ""
	}
	if got := spawnCwd(t, pc, `{"agent":"p"}`); got != "/srv/clone" {
		t.Fatalf("cwd = %q, want the profile's default_cwd /srv/clone", got)
	}
}

func TestSpawnWhitespaceCwdUsesProfileDefault(t *testing.T) {
	pc := func(string) string { return "/srv/clone" }
	if got := spawnCwd(t, pc, `{"agent":"p","cwd":"   "}`); got != "/srv/clone" {
		t.Fatalf("cwd = %q, want /srv/clone", got)
	}
}

func TestSpawnOmittedCwdNoProfileDefault(t *testing.T) {
	for _, v := range []string{"", "  "} {
		pc := func(string) string { return v }
		if got := spawnCwd(t, pc, `{"agent":"p"}`); got != "/tmp" {
			t.Fatalf("ProfileCwd=%q: cwd = %q, want DefaultCwd /tmp", v, got)
		}
	}
}

func TestSpawnExplicitCwdNotRewritten(t *testing.T) {
	pc := func(string) string { return "/srv/clone" }
	if got := spawnCwd(t, pc, `{"agent":"p","cwd":"/elsewhere"}`); got != "/elsewhere" {
		t.Fatalf("cwd = %q, want the explicit /elsewhere", got)
	}
}

func TestSpawnNilProfileCwd(t *testing.T) {
	if got := spawnCwd(t, nil, `{"agent":"p"}`); got != "/tmp" {
		t.Fatalf("cwd = %q, want DefaultCwd /tmp", got)
	}
}

func TestAPI_ListCarriesNeedOnlyWhenSet(t *testing.T) {
	m := &mockSvc{list: []session.Info{
		{ID: "a", Activity: "waiting", Claude: true, Need: "ask", Ask: "Bash(x)"},
		{ID: "b", Activity: "idle"},
	}}
	a := &API{Sessions: m}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("GET", "/api/sessions", nil))
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got[0]["need"] != "ask" || got[0]["ask"] != "Bash(x)" {
		t.Errorf("waiting claude item = %v, want need=ask ask=Bash(x)", got[0])
	}
	for _, k := range []string{"need", "ask"} {
		if _, ok := got[1][k]; ok {
			t.Errorf("idle item carries %q; the key must be omitted", k)
		}
	}
	if got[1]["activity"] != "idle" {
		t.Errorf("activity=%v want idle on the wire", got[1]["activity"])
	}
}

// postReq builds a same-origin JSON POST to path.
func postReq(path, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	return r
}

func crossSiteReq(path, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	return r
}

func TestSpawnForwardsPromptAndReplyable(t *testing.T) {
	svc := &mockSvc{spawnInfo: session.Info{ID: "claude-1"}}
	a := &API{Sessions: svc}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/w","prompt":"fix the build","replyable":true}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("code %d body %s", rec.Code, rec.Body)
	}
	if svc.spawnedPrompt != "fix the build" || svc.spawnedReplyable == nil || !*svc.spawnedReplyable {
		t.Fatalf("prompt=%q replyable=%v", svc.spawnedPrompt, svc.spawnedReplyable)
	}
	svc = &mockSvc{}
	a = &API{Sessions: svc}
	a.handleSessions(httptest.NewRecorder(), postReq("/api/sessions", `{"agent":"claude","cwd":"/w"}`))
	if svc.spawnedReplyable != nil {
		t.Fatal("an absent replyable must reach the launcher as nil (profile default)")
	}
}

func TestSpawnPromptRefusalsAreShown(t *testing.T) {
	for _, e := range []error{
		fmt.Errorf("%w: it is empty", launcher.ErrBadPrompt),
		launcher.ErrPromptUnsupported,
	} {
		a := &API{Sessions: &mockSvc{spawnErr: e}}
		rec := httptest.NewRecorder()
		a.handleSessions(rec, postReq("/api/sessions", `{"agent":"bash","prompt":"x y"}`))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), e.Error()) {
			t.Errorf("%v: code %d body %s", e, rec.Code, rec.Body)
		}
	}
}

// assertGenericSpawnFailure pins the generic start failure's whole body (#425) against a literal: the code,
// the next step and the reason text. A listing row keeps the fixed sentence instead
// (TestSessionsListReopenErrorIsDisplaySafe).
func assertGenericSpawnFailure(t *testing.T, body, wantReason string) {
	t.Helper()
	want, _ := json.Marshal(map[string]any{
		"error": "could not start the session: " + wantReason, "code": "spawn_failed",
		"next": map[string]string{"kind": "report"}})
	if body != string(want)+"\n" {
		t.Fatalf("body = %q, want exactly %q", body, want)
	}
}

// leakyGeneric is an unclassified failure: Scrub does not touch it, so the answer shows it whole.
const leakyGeneric = `launcher: open /etc/agent-box/secrets/db: permission denied`

// TestSpawnErrGenericBody is writeSpawnErr's generic branch. Since #425 it answers the error's reason (Scrub'd,
// one line, bounded) with code spawn_failed and next report; the full error still goes to the log first.
func TestSpawnErrGenericBody(t *testing.T) {
	a := &API{Sessions: &mockSvc{spawnErr: errors.New(leakyGeneric)}}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/w"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code %d want 400", rec.Code)
	}
	assertGenericSpawnFailure(t, rec.Body.String(), leakyGeneric)
}

// TestSpawnErrShowsFixedReasons: four failure classes whose reason is safe to
// show get a fixed sentence. The wrapped detail (a binary path, a session id, a
// profile name) never reaches the body.
func TestSpawnErrShowsFixedReasons(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"unknown profile", fmt.Errorf("%w %q", launcher.ErrUnknownAgent, "gone"), unknownAgentMsg},
		{"program missing", fmt.Errorf("launcher: agent %q binary %q not found on its PATH: %w", "claude", "/opt/secret-dir/claude", launcher.ErrBinNotFound), launcher.ErrBinNotFound.Error()},
		{"no account token", fmt.Errorf("launcher: account %q: %w", "box", launcher.ErrAccountNoToken), launcher.ErrAccountNoToken.Error()},
		{"socket path", fmt.Errorf("abduco socket path for session %q is %d bytes, over the %d-byte limit on %s: %w", "claude-repo-1", 120, 103, "darwin", abduco.ErrSocketPathTooLong), abduco.ErrSocketPathTooLong.Error()},
	} {
		a := &API{Sessions: &mockSvc{spawnErr: tc.err}}
		rec := httptest.NewRecorder()
		a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/w"}`))
		var got struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(rec.Body).Decode(&got)
		if rec.Code != http.StatusBadRequest || got.Error != tc.want {
			t.Errorf("%s: %d %q, want 400 %q", tc.name, rec.Code, got.Error, tc.want)
		}
		for _, leak := range []string{"/opt/secret-dir", "gone", "claude-repo-1", `"box"`} {
			if strings.Contains(got.Error, leak) {
				t.Errorf("%s: body leaks %q: %q", tc.name, leak, got.Error)
			}
		}
	}
	if !strings.Contains(unknownAgentMsg, "no longer exists") {
		t.Errorf("unknownAgentMsg = %q", unknownAgentMsg)
	}
}

// plainRefusal mirrors session.refusal: its text is the whole message, and it
// unwraps to box.ErrUnboxableWorkspace (a profile-setting or Host-binding refusal).
type plainRefusal string

func (r plainRefusal) Error() string { return string(r) }
func (r plainRefusal) Unwrap() error { return box.ErrUnboxableWorkspace }

// TestSpawnErrCodesUserInputRefusals: the refusals that name the user's own
// input carry a code so the New session dialog can keep them; message and 400
// are unchanged. unboxable_workspace covers every refusal wrapped in that
// sentinel, profile settings included.
func TestSpawnErrCodesUserInputRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		err        error
		want       string // the message, unchanged
	}{
		{"box-owned", "box_owned", fmt.Errorf("box-owned directory: /w/box-clones/x is inside a copy: %w", box.ErrBoxOwned), "box-owned directory: /w/box-clones/x is inside a copy: " + box.ErrBoxOwned.Error()},
		{"unboxable", "unboxable_workspace", fmt.Errorf("/home/u (is $HOME): %w", box.ErrUnboxableWorkspace), "/home/u (is $HOME): " + box.ErrUnboxableWorkspace.Error()},
		{"profile setting", "unboxable_workspace", plainRefusal(`profile "claude": a setting the box cannot honour`), `profile "claude": a setting the box cannot honour`},
		{"no token", "account_no_token", fmt.Errorf("launcher: account %q: %w", "work", launcher.ErrAccountNoToken), launcher.ErrAccountNoToken.Error()},
		{"no program", "bin_not_found", fmt.Errorf("launcher: agent %q binary %q: %w", "claude", "/opt/x/claude", launcher.ErrBinNotFound), launcher.ErrBinNotFound.Error()},
	} {
		a := &API{Sessions: &mockSvc{spawnErr: tc.err}}
		rec := httptest.NewRecorder()
		a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/w"}`))
		var got struct{ Error, Code string }
		_ = json.NewDecoder(rec.Body).Decode(&got)
		if rec.Code != http.StatusBadRequest || got.Code != tc.code || got.Error != tc.want {
			t.Errorf("%s: %d code=%q error=%q", tc.name, rec.Code, got.Code, got.Error)
		}
	}
	// A held workspace keeps no code (the generic failure has spawn_failed since #425).
	for _, err := range []error{fmt.Errorf("x: %w", box.ErrWorkspaceHeld)} {
		a := &API{Sessions: &mockSvc{spawnErr: err}}
		rec := httptest.NewRecorder()
		a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/w"}`))
		if strings.Contains(rec.Body.String(), `"code"`) {
			t.Errorf("%v: unexpected code: %s", err, rec.Body.String())
		}
	}
}

// TestSpawnErrShowsUnboxableWorkspace is writeSpawnErr's one actionable
// exception: a wrapped box.ErrUnboxableWorkspace's own message (which names
// the cwd the caller just supplied) must reach the client.
func TestSpawnErrShowsUnboxableWorkspace(t *testing.T) {
	wrapped := fmt.Errorf("%w: /home/op (is $HOME). Pick a project folder, "+
		"or start it on Host (not contained) if you mean the agent to run as you.", box.ErrUnboxableWorkspace)
	a := &API{Sessions: &mockSvc{spawnErr: wrapped}}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/home/op"}`))
	var got struct {
		Error string `json:"error"`
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code %d want 400", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
	if got.Error != wrapped.Error() {
		t.Fatalf("error = %q, want the unboxable-workspace detail %q", got.Error, wrapped.Error())
	}
}

// A host spawn the profile forbids reaches the caller with its reason, as the
// 400 the New session dialog shows, never the generic "could not start session".
func TestAPI_HostBlockedSpawnShowsReason(t *testing.T) {
	wrapped := fmt.Errorf("%w: profile %q: %s", box.ErrUnboxableWorkspace, "p", "this project is set to never run on Host")
	m := &mockSvc{spawnErr: wrapped}
	a := &API{Sessions: m}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"p","runtime":"host"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code %d want 400", rec.Code)
	}
	var got struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
	if !strings.Contains(got.Error, "this project is set to never run on Host") || strings.Contains(got.Error, "could not start the session") {
		t.Fatalf("error = %q, want the reason and not the generic message", got.Error)
	}
	if m.spawnedRuntime != "host" {
		t.Fatalf("spawned runtime = %q, want host passed through", m.spawnedRuntime)
	}
}

// The acknowledgement that a host run drops the profile's bindings reaches
// Spawn as sent; absent means false, so an old client never acknowledges it.
func TestAPI_HostDropsAckPassedThrough(t *testing.T) {
	for _, c := range []struct {
		body string
		want bool
	}{
		{`{"agent":"p","runtime":"host","host_drops_bindings":true}`, true},
		{`{"agent":"p","runtime":"host","host_drops_bindings":false}`, false},
		{`{"agent":"p","runtime":"host"}`, false},
	} {
		m := &mockSvc{}
		a := &API{Sessions: m}
		rec := httptest.NewRecorder()
		a.handleSessions(rec, postReq("/api/sessions", c.body))
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: code %d want 201: %s", c.body, rec.Code, rec.Body)
		}
		if m.spawnedSpec.HostDropsAck != c.want {
			t.Errorf("%s: HostDropsAck = %v, want %v", c.body, m.spawnedSpec.HostDropsAck, c.want)
		}
	}
}

// clone:true on the host is a 400 the dialog can show, and Spawn never runs: a
// clone lives only in a box, whatever the profile says.
func TestAPI_CloneTrueOnHostIs400(t *testing.T) {
	m := &mockSvc{}
	a := &API{Sessions: m}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"p","runtime":"host","clone":true}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code %d want 400", rec.Code)
	}
	var got struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
	if got.Error != "a clone runs only in a box" {
		t.Fatalf("error = %q", got.Error)
	}
	if m.spawnedRuntime != "" || m.spawnedCwd != "" {
		t.Fatalf("Spawn was called: runtime=%q cwd=%q", m.spawnedRuntime, m.spawnedCwd)
	}
}

// The clone choice reaches Spawn as sent; an absent field stays nil so an old
// client keeps today's behaviour.
func TestAPI_ClonePassedThrough(t *testing.T) {
	for _, c := range []struct {
		body string
		want *bool
	}{
		{`{"agent":"p","clone":false}`, ptrBool(false)},
		{`{"agent":"p","clone":true}`, ptrBool(true)},
		{`{"agent":"p","runtime":"host","clone":false}`, ptrBool(false)},
		{`{"agent":"p"}`, nil},
	} {
		m := &mockSvc{}
		a := &API{Sessions: m}
		rec := httptest.NewRecorder()
		a.handleSessions(rec, postReq("/api/sessions", c.body))
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("%s: code %d", c.body, rec.Code)
		}
		got := m.spawnedSpec.Clone
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Fatalf("%s: Spawn got Clone=%v, want %v", c.body, got, c.want)
		}
	}
}

func ptrBool(b bool) *bool { return &b }

// A workspace refusal names the conflicting box and path; the user needs it
// to pick another folder, so it is shown rather than hidden.
func TestSpawnErrShowsWorkspaceHeld(t *testing.T) {
	wrapped := fmt.Errorf(`%w: /w is closed to other boxes while a session in it can write to AWS: session "deploy" (aws-1) has a write window open until 15:04. Wait for it to end (or drop the window in that session), or use a separate folder or worktree.`, box.ErrWorkspaceHeld)
	a := &API{Sessions: &mockSvc{spawnErr: wrapped}}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/w"}`))
	var got struct {
		Error string `json:"error"`
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code %d want 400", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
	if got.Error != wrapped.Error() {
		t.Fatalf("error = %q, want %q", got.Error, wrapped.Error())
	}
}

// TestRestartErrGenericBody: /restart's unrecognised-error branch
// also goes through writeSpawnErr (see the brief's "(restart <id>)" agent
// label) — the same generic body applies there too.
func TestRestartErrGenericBody(t *testing.T) {
	a := &API{Sessions: &mockSvc{restartErr: errors.New(leakyGeneric)}}
	rec := httptest.NewRecorder()
	a.handleSession(rec, postReq("/api/sessions/claude-3/restart", ""))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code %d want 400", rec.Code)
	}
	assertGenericSpawnFailure(t, rec.Body.String(), leakyGeneric)
}

// TestRestartErrShowsUnboxableWorkspace: the same actionable exception on the
// restart path (a restarted session can hit an unboxable cwd too, e.g. the
// workspace was replaced by a symlink since the original spawn).
func TestRestartErrShowsUnboxableWorkspace(t *testing.T) {
	wrapped := fmt.Errorf("%w: /home/op (is $HOME). Pick a project folder, "+
		"or start it on Host (not contained) if you mean the agent to run as you.", box.ErrUnboxableWorkspace)
	a := &API{Sessions: &mockSvc{restartErr: wrapped}}
	rec := httptest.NewRecorder()
	a.handleSession(rec, postReq("/api/sessions/claude-3/restart", ""))
	var got struct {
		Error string `json:"error"`
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code %d want 400", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
	if got.Error != wrapped.Error() {
		t.Fatalf("error = %q, want the unboxable-workspace detail %q", got.Error, wrapped.Error())
	}
}

func TestInterruptEndpoint(t *testing.T) {
	cases := []struct {
		err  error
		code int
	}{
		{nil, http.StatusNoContent},
		{session.ErrNoSession, http.StatusNotFound},
		{session.ErrNotLive, http.StatusConflict},
		{session.ErrBinUnresolved, http.StatusConflict},
		{session.ErrTooSoon, http.StatusTooManyRequests},
		{errors.New("write /dev/ptmx: input/output error"), http.StatusGone},
	}
	for _, c := range cases {
		svc := &mockSvc{interruptErr: c.err}
		rec := httptest.NewRecorder()
		(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/x-1/interrupt", ""))
		if rec.Code != c.code || svc.interruptID != "x-1" {
			t.Errorf("err %v: code %d want %d (id %q)", c.err, rec.Code, c.code, svc.interruptID)
		}
		// The 410 catch-all must not leak the raw write error (a PTY path, an
		// errno string) into the client-facing body.
		if c.code == http.StatusGone && strings.Contains(rec.Body.String(), "ptmx") {
			t.Errorf("err %v: 410 body leaked the raw write error: %s", c.err, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	(&API{Sessions: &mockSvc{}}).handleSession(rec, crossSiteReq("/api/sessions/x-1/interrupt", ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site: %d want 403", rec.Code)
	}
	rec = httptest.NewRecorder()
	(&API{Sessions: &mockSvc{}}).handleSession(rec, httptest.NewRequest(http.MethodGet, "/api/sessions/x-1/interrupt", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d want 405", rec.Code)
	}
}

// POST .../reattach (#484): the page tells its answers apart by the code.
func TestReattachEndpoint(t *testing.T) {
	cases := []struct {
		err  error
		code int
		word string
	}{
		{nil, http.StatusNoContent, ""},
		{session.ErrNoSession, http.StatusNotFound, ""},
		{session.ErrNotLive, http.StatusConflict, `"code":"ended"`},
		{session.ErrReattachFailed, http.StatusServiceUnavailable, `"code":"reattach_failed"`},
		{errors.New("abduco attach /run/x: no"), http.StatusServiceUnavailable, `"code":"reattach_failed"`},
	}
	for _, c := range cases {
		svc := &mockSvc{reattachErr: c.err}
		rec := httptest.NewRecorder()
		(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/x-1/reattach", ""))
		if rec.Code != c.code || svc.reattachID != "x-1" || !strings.Contains(rec.Body.String(), c.word) {
			t.Errorf("err %v: %d %s (id %q), want %d with %s", c.err, rec.Code, rec.Body, svc.reattachID, c.code, c.word)
		}
		if strings.Contains(rec.Body.String(), "/run/x") {
			t.Errorf("err %v: the raw error reaches the page: %s", c.err, rec.Body)
		}
	}
	for want, req := range map[int]*http.Request{
		http.StatusForbidden:        crossSiteReq("/api/sessions/x-1/reattach", ""),
		http.StatusMethodNotAllowed: httptest.NewRequest(http.MethodGet, "/api/sessions/x-1/reattach", nil),
	} {
		svc := &mockSvc{}
		rec := httptest.NewRecorder()
		(&API{Sessions: svc}).handleSession(rec, req)
		if rec.Code != want || svc.reattachID != "" {
			t.Errorf("%s %s: %d (id %q), want %d and no attempt", req.Method, req.Header.Get("Sec-Fetch-Site"), rec.Code, svc.reattachID, want)
		}
	}
}

func TestAnswerEndpoint(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	body := `{"choice":"yes","ask_sha256":"` + sha + `"}`
	cases := []struct {
		err  error
		code int
	}{
		{nil, http.StatusNoContent},
		{session.ErrBadChoice, http.StatusBadRequest},
		{session.ErrNoSession, http.StatusNotFound},
		{session.ErrNotClaude, http.StatusForbidden},
		{session.ErrNotReplyable, http.StatusForbidden},
		{session.ErrNotLive, http.StatusConflict},
		{session.ErrNotBlocked, http.StatusConflict},
		{session.ErrPromptChanged, http.StatusConflict},
		{session.ErrBoxedYes, http.StatusConflict},
		{session.ErrAnswerBusy, http.StatusConflict},
		{session.ErrTooSoon, http.StatusTooManyRequests},
		{errors.New("write: broken pipe"), http.StatusGone},
	}
	for _, c := range cases {
		svc := &mockSvc{answerErr: c.err}
		rec := httptest.NewRecorder()
		(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/x-1/answer", body))
		if rec.Code != c.code {
			t.Errorf("err %v: code %d want %d", c.err, rec.Code, c.code)
		}
		if svc.answerID != "x-1" || svc.answerChoice != "yes" || svc.answerSHA != sha {
			t.Errorf("not forwarded: %q %q %q", svc.answerID, svc.answerChoice, svc.answerSHA)
		}
		// The 410 catch-all must not leak the raw write error into the body.
		if c.code == http.StatusGone && strings.Contains(rec.Body.String(), "broken pipe") {
			t.Errorf("err %v: 410 body leaked the raw write error: %s", c.err, rec.Body)
		}
	}
	if !strings.Contains(func() string {
		rec := httptest.NewRecorder()
		(&API{Sessions: &mockSvc{answerErr: session.ErrPromptChanged}}).handleSession(rec, postReq("/api/sessions/x-1/answer", body))
		return rec.Body.String()
	}(), "prompt changed") {
		t.Error("the 409 body must name the prompt change (the client words its toast on it)")
	}
	for _, bad := range []string{
		`{"choice":"yes","ask_sha256":"` + strings.ToUpper(sha) + `"}`, // not lowercase
		`{"choice":"yes","ask_sha256":"abc"}`,
		`{"choice":"yes"}`,
		`{not json`,
		`{"choice":"yes","ask_sha256":"` + sha + `","pad":"` + strings.Repeat("x", 1100) + `"}`, // over the 1 KiB cap
	} {
		svc := &mockSvc{}
		rec := httptest.NewRecorder()
		(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/x-1/answer", bad))
		if rec.Code != http.StatusBadRequest || svc.answerID != "" {
			t.Errorf("%.40s: code %d (forwarded=%q), want 400 and not forwarded", bad, rec.Code, svc.answerID)
		}
	}
	rec := httptest.NewRecorder()
	(&API{Sessions: &mockSvc{}}).handleSession(rec, crossSiteReq("/api/sessions/x-1/answer", body))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site: %d want 403", rec.Code)
	}
}

func TestRestartEndpoint(t *testing.T) {
	svc := &mockSvc{restartInfo: session.Info{ID: "claude-9", Name: "api"}}
	rec := httptest.NewRecorder()
	(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/claude-3/restart", ""))
	if rec.Code != http.StatusCreated || svc.restartID != "claude-3" || !strings.Contains(rec.Body.String(), `"claude-9"`) {
		t.Fatalf("code %d id %q body %s", rec.Code, svc.restartID, rec.Body)
	}
	for _, c := range []struct {
		err  error
		code int
	}{
		{session.ErrNoSession, http.StatusNotFound},
		{session.ErrNotExited, http.StatusConflict},
		{session.ErrRestarting, http.StatusConflict},
		{errors.New("launcher: unknown agent"), http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		(&API{Sessions: &mockSvc{restartErr: c.err}}).handleSession(rec, postReq("/api/sessions/claude-3/restart", ""))
		if rec.Code != c.code {
			t.Errorf("err %v: code %d want %d", c.err, rec.Code, c.code)
		}
	}
	rec = httptest.NewRecorder()
	(&API{Sessions: &mockSvc{}}).handleSession(rec, crossSiteReq("/api/sessions/claude-3/restart", ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site: %d want 403", rec.Code)
	}
}

// A shell whose parent is stopped is refused with a coded 409, so the page can
// tell it from "not exited" and point at the parent.
func TestRestartParentStoppedIsCoded(t *testing.T) {
	rec := httptest.NewRecorder()
	(&API{Sessions: &mockSvc{restartErr: session.ErrParentStopped}}).handleSession(rec, postReq("/api/sessions/bash-1/restart", ""))
	if rec.Code != http.StatusConflict {
		t.Fatalf("code %d want 409", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "parent_stopped" || body["error"] != session.ErrParentStopped.Error() {
		t.Fatalf("body %v, want code parent_stopped and the refusal text", body)
	}
}

// POST /bring-home starts a "now" return and answers 202 at once; the
// refusals map to 404 (no session) and 409 (not a clone, or already returning).
func TestBringHomeEndpoint(t *testing.T) {
	svc := &mockSvc{}
	rec := httptest.NewRecorder()
	(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/claude-3/bring-home", ""))
	if rec.Code != http.StatusAccepted || svc.bringHomeID != "claude-3" || !strings.Contains(rec.Body.String(), `"started":true`) {
		t.Fatalf("code %d id %q body %s", rec.Code, svc.bringHomeID, rec.Body)
	}
	if svc.bringHomeOver != nil {
		t.Fatalf("no body: overwrite %q, want none (fast-forward only)", svc.bringHomeOver)
	}
	// Who asked reaches the session: an overwrite it confirms is audited in
	// their name (the page's cookie is "web", an API token "bearer").
	if svc.bringHomeActor != "web" {
		t.Fatalf("actor %q, want web", svc.bringHomeActor)
	}
	bearer := &mockSvc{}
	req := postReq("/api/sessions/claude-3/bring-home", `{"overwrite":["feat"]}`)
	rec = httptest.NewRecorder()
	(&API{Sessions: bearer}).handleSession(rec, req.WithContext(context.WithValue(req.Context(), credKindKey, credBearer)))
	if rec.Code != http.StatusAccepted || bearer.bringHomeActor != broker.CredBearer || !slices.Equal(bearer.bringHomeOver, []string{"feat"}) {
		t.Fatalf("bearer: code %d actor %q overwrite %q", rec.Code, bearer.bringHomeActor, bearer.bringHomeOver)
	}
	for _, c := range []struct {
		err  error
		code int
	}{
		{session.ErrNoSession, http.StatusNotFound},
		{session.ErrNotClone, http.StatusConflict},
		{session.ErrReturning, http.StatusConflict},
	} {
		rec := httptest.NewRecorder()
		(&API{Sessions: &mockSvc{bringHomeErr: c.err}}).handleSession(rec, postReq("/api/sessions/claude-3/bring-home", ""))
		if rec.Code != c.code {
			t.Errorf("err %v: code %d want %d", c.err, rec.Code, c.code)
		}
		if c.code == http.StatusConflict && !strings.Contains(rec.Body.String(), c.err.Error()) {
			t.Errorf("err %v: body %s must carry the message", c.err, rec.Body)
		}
	}
	rec = httptest.NewRecorder()
	(&API{Sessions: &mockSvc{}}).handleSession(rec, httptest.NewRequest(http.MethodGet, "/api/sessions/claude-3/bring-home", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d want 405", rec.Code)
	}
	rec = httptest.NewRecorder()
	(&API{Sessions: &mockSvc{}}).handleSession(rec, crossSiteReq("/api/sessions/claude-3/bring-home", ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site: %d want 403", rec.Code)
	}
}

// The branches the user confirmed overwriting come in the body and reach the
// session as given; an empty list or {} overwrites nothing. A body that is not
// that shape, or too large, starts nothing.
func TestBringHomeEndpointOverwrite(t *testing.T) {
	for _, c := range []struct {
		body string
		want []string
	}{
		{`{"overwrite":["feat-x","fix/y"]}`, []string{"feat-x", "fix/y"}},
		{`{"overwrite":[]}`, nil},
		{`{}`, nil},
	} {
		svc := &mockSvc{}
		rec := httptest.NewRecorder()
		(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/claude-3/bring-home", c.body))
		if rec.Code != http.StatusAccepted || svc.bringHomeID != "claude-3" || !slices.Equal(svc.bringHomeOver, c.want) {
			t.Errorf("%s: code %d id %q overwrite %q, want 202 with %q", c.body, rec.Code, svc.bringHomeID, svc.bringHomeOver, c.want)
		}
	}
	for _, body := range []string{
		`{"overwrite":"feat-x"}`,
		`[`,
		`{"overwrite":["` + strings.Repeat("a", 9<<10) + `"]}`,
		`{"overwrite":[""]}`,
	} {
		svc := &mockSvc{}
		rec := httptest.NewRecorder()
		(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/claude-3/bring-home", body))
		if rec.Code != http.StatusBadRequest || svc.bringHomeID != "" {
			t.Errorf("%.40s: code %d, session asked %q; want 400 and nothing started", body, rec.Code, svc.bringHomeID)
		}
	}
}

// ErrBoxUnavailable carries its remedy (a command, a path) and is shown as-is,
// like ErrUnboxableWorkspace, instead of the generic message.
func TestSpawnErrShowsBoxUnavailableMessage(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", fmt.Errorf("%w: run culibox box setup", box.ErrBoxUnavailable))
	if !strings.Contains(rec.Body.String(), "culibox box setup") {
		t.Fatalf("the remedy must reach the user: %s", rec.Body.String())
	}
}

// The containment refusal carries a stable code (#142), so the New session dialog keeps it on its own error
// line instead of a toast: the status stays 400 and the message stays the server's sentence. A refusal with a
// code of its own (a restarting VM) keeps that one, and one that is not about containment gets none.
func TestSpawnErrBoxUnavailableHasACode(t *testing.T) {
	msg := "boxes are not available: Docker was not found when CuliBox started. Install Docker Engine, run `culibox box setup`, then restart CuliBox: stop `culibox serve` (Ctrl+C) and start it again. To run this session without a box, start it on Host (not contained)."
	rec := httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", fmt.Errorf("%w: %s", box.ErrBoxUnavailable, msg))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["code"] != "box_unavailable" || got["error"] != "containment unavailable: "+msg {
		t.Fatalf("body = %v, want code box_unavailable and the unchanged text", got)
	}
	// Wrapped deeper (clone creation, SSO checks, the daemon probe): the same code.
	rec = httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", fmt.Errorf("spawn: %w", fmt.Errorf("%w: Docker is not running", box.ErrBoxUnavailable)))
	if !strings.Contains(rec.Body.String(), `"code":"box_unavailable"`) {
		t.Fatalf("a wrapped refusal lost its code: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", fmt.Errorf("%w: /c is inside the clone", box.ErrBoxOwned))
	if strings.Contains(rec.Body.String(), `"box_unavailable"`) || !strings.Contains(rec.Body.String(), `"code":"box_owned"`) {
		t.Fatalf("a box-owned refusal has its own code, not the containment one: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", box.ErrVMRestarting)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"vm_restarting"`) {
		t.Fatalf("vm restarting changed: %d %s", rec.Code, rec.Body.String())
	}
}

// ErrBoxOwned names the directory the caller just sent and the way out, so it
// is shown as a 400 with its message.
func TestWriteSpawnErrShowsBoxOwned(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", fmt.Errorf("%w: /c/clone is inside the clone /c/clone of a clone-mode profile", box.ErrBoxOwned))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "is inside the clone") {
		t.Fatalf("the reason must reach the user: %s", rec.Body.String())
	}
}

// #336: an unresolved profile secret names the secret and the fix (never a
// value), so it is shown as a 400 with its message, not "could not start session".
func TestWriteSpawnErrShowsUnresolvedSecret(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", fmt.Errorf("%w: \"MY_TOKEN\" is a Stored value", launcher.ErrSecretUnresolved))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "MY_TOKEN") {
		t.Fatalf("the reason must reach the user: %d %s", rec.Code, rec.Body.String())
	}
}

type fakeAWS map[string]any

func (f fakeAWS) AWSStatus(id string) (any, bool) { v, ok := f[id]; return v, ok }

func TestSessionAWSStatus(t *testing.T) {
	a := &API{Sessions: &mockSvc{}, AWS: fakeAWS{"claude-3": map[string]any{"label": "sandbox", "mints": 2}}}

	rec := httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/claude-3/aws", nil))
	if rec.Code != 200 {
		t.Fatalf("code %d want 200: %s", rec.Code, rec.Body)
	}
	var body map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["label"] != "sandbox" || body["mints"] != float64(2) {
		t.Fatalf("body %+v", body)
	}

	rec = httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/nope/aws", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("unknown session: code %d want 204", rec.Code)
	}

	rec = httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("POST", "/api/sessions/claude-3/aws", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: code %d want 405", rec.Code)
	}

	// No broker: the route is a 404, not a 204 that looks like "no binding".
	a = &API{Sessions: &mockSvc{}}
	rec = httptest.NewRecorder()
	a.handleSession(rec, httptest.NewRequest("GET", "/api/sessions/claude-3/aws", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("no broker: code %d want 404", rec.Code)
	}
}

// The kill-switch refusal is a 403 on every reply endpoint. /message and
// /answer would otherwise fall through to the 410 "session is gone" arm, which
// would tell the client a live session had died.
func TestRepliesDisabledEndpoints403(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	cases := []struct {
		name string
		svc  *mockSvc
		req  *http.Request
	}{
		{"replyable", &mockSvc{setReplyableErr: session.ErrRepliesDisabled}, replyableReq(`{"replyable":true}`)},
		{"message", &mockSvc{sendMessageErr: session.ErrRepliesDisabled}, messageReq(`{"text":"hello"}`)},
		{"answer", &mockSvc{answerErr: session.ErrRepliesDisabled},
			postReq("/api/sessions/x-1/answer", `{"choice":"yes","ask_sha256":"`+sha+`"}`)},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		(&API{Sessions: c.svc}).handleSession(rec, c.req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: code %d want 403, body %s", c.name, rec.Code, rec.Body)
		}
	}
}

// A spawn override the profile dropped is reported in the 201 body only: the
// session itself, its sidecar and the list never carry it.
func TestSpawnReportsDroppedOptions(t *testing.T) {
	svc := &mockSvc{spawnInfo: session.Info{ID: "claude-1", Agent: "claude", Cwd: "/w"}}
	var seen launcher.SpawnSpec
	a := &API{Sessions: svc, OptionsDropped: func(s launcher.SpawnSpec) []launcher.OptionDrop {
		seen = s
		return []launcher.OptionDrop{{Key: "model", Reason: "this profile does not expose this option"}}
	}}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/w","options":{"model":"claude-sonnet-5"}}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("code %d body %s", rec.Code, rec.Body)
	}
	if seen.Agent != "claude" || seen.Options["model"] != "claude-sonnet-5" {
		t.Fatalf("the hook saw %+v", seen)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	// Every field Info already marshals is still there.
	var want map[string]any
	b, _ := json.Marshal(svc.spawnInfo)
	_ = json.Unmarshal(b, &want)
	for k, v := range want {
		if !reflect.DeepEqual(got[k], v) {
			t.Errorf("field %q = %v, want %v", k, got[k], v)
		}
	}
	drops, ok := got["options_dropped"].([]any)
	if !ok || len(drops) != 1 {
		t.Fatalf("options_dropped = %v", got["options_dropped"])
	}
	d := drops[0].(map[string]any)
	if d["key"] != "model" || d["reason"] != "this profile does not expose this option" {
		t.Fatalf("drop = %v", d)
	}
	if strings.Contains(rec.Body.String(), "claude-sonnet-5") {
		t.Fatalf("the rejected value was echoed: %s", rec.Body)
	}
}

func TestSpawnOmitsOptionsDroppedWhenNothingDropped(t *testing.T) {
	svc := &mockSvc{spawnInfo: session.Info{ID: "claude-1"}}
	for name, hook := range map[string]func(launcher.SpawnSpec) []launcher.OptionDrop{
		"nil hook":   nil,
		"no drops":   func(launcher.SpawnSpec) []launcher.OptionDrop { return nil },
		"empty list": func(launcher.SpawnSpec) []launcher.OptionDrop { return []launcher.OptionDrop{} },
	} {
		a := &API{Sessions: svc, OptionsDropped: hook}
		rec := httptest.NewRecorder()
		a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/w","options":{"effort":"low"}}`))
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: code %d", name, rec.Code)
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if _, has := got["options_dropped"]; has {
			t.Fatalf("%s: options_dropped present: %s", name, rec.Body)
		}
		if got["id"] != "claude-1" {
			t.Fatalf("%s: id = %v", name, got["id"])
		}
	}
}

// A locked store refuses the spawn with 423 and a stable code the UI can act
// on. The body carries only the fixed text: the wrapped secret name goes to the
// server log, never the response.
func TestSpawnErrStoreLocked(t *testing.T) {
	wrapped := fmt.Errorf("%w (DB_PASSWORD)", launcher.ErrStoreLocked)
	a := &API{Sessions: &mockSvc{spawnErr: wrapped}}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/w"}`))
	if rec.Code != http.StatusLocked {
		t.Fatalf("code %d want 423", rec.Code)
	}
	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
	want := map[string]string{"error": launcher.ErrStoreLocked.Error(), "code": "store_locked"}
	if len(got) != 2 || got["error"] != want["error"] || got["code"] != want["code"] {
		t.Fatalf("body = %v, want %v", got, want)
	}
	if strings.Contains(rec.Body.String(), "DB_PASSWORD") {
		t.Fatal("the secret name leaked into the response")
	}
}

// parent_id is set only by the cookie-only shell endpoint. A spawn body that
// names one (an agent forging nesting through the PAT path) is ignored.
func TestSpawnBodyCannotSetParentID(t *testing.T) {
	svc := &mockSvc{spawnInfo: session.Info{ID: "x"}}
	a := &API{Sessions: svc, DefaultCwd: "/tmp"}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, httptest.NewRequest("POST", "/api/sessions",
		strings.NewReader(`{"agent":"bash","parent_id":"p1"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body = %s", rec.Code, rec.Body)
	}
	if svc.spawnedParentID != "" {
		t.Fatalf("spec.ParentID = %q, want empty", svc.spawnedParentID)
	}
}

// A Keychain failure is 503 store_unavailable with the fix, never 423: the
// spawn dialog must show the message, not the unlock form. The wrapped secret
// name stays in the server log.
func TestSpawnStoreUnavailableIs503(t *testing.T) {
	ue := &secretstore.UnavailableError{Kind: secretstore.KindAccess, Reason: "User interaction is not allowed"}
	wrapped := fmt.Errorf("%w: %w (DB_PASSWORD)", launcher.ErrStoreUnavailable, ue)
	a := &API{Sessions: &mockSvc{spawnErr: wrapped}}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"claude","cwd":"/w"}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code %d want 503", rec.Code)
	}
	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %s: %v", rec.Body, err)
	}
	if got["code"] != "store_unavailable" || got["error"] != ue.Error() || !strings.Contains(got["error"], ue.Fix()) {
		t.Fatalf("body = %v", got)
	}
	if strings.Contains(rec.Body.String(), "DB_PASSWORD") {
		t.Fatal("the secret name leaked into the response")
	}
}

func TestAPI_HostOwnLoginPassedThrough(t *testing.T) {
	m := &mockSvc{}
	a := &API{Sessions: m}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"p","runtime":"host","host_drops_bindings":true,"host_own_login":["aws","github","aws"]}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("code %d want 201: %s", rec.Code, rec.Body)
	}
	if want := []string{"github", "aws"}; !slices.Equal(m.spawnedSpec.HostOwnLogin, want) {
		t.Fatalf("HostOwnLogin = %v, want %v", m.spawnedSpec.HostOwnLogin, want)
	}

	m = &mockSvc{}
	a = &API{Sessions: m}
	rec = httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"p","runtime":"host"}`))
	if rec.Code != http.StatusCreated || m.spawnedSpec.HostOwnLogin != nil {
		t.Fatalf("code %d, HostOwnLogin = %#v, want 201 and nil", rec.Code, m.spawnedSpec.HostOwnLogin)
	}
}

// D8 (#414): a body without host_own_login asks the session layer for the
// server default; the list stays empty, so the default is the session layer's.
func TestAPI_HostOwnLoginAbsentAsksForTheDefault(t *testing.T) {
	m := &mockSvc{}
	a := &API{Sessions: m}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"p","runtime":"host","host_drops_bindings":true}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("code %d want 201: %s", rec.Code, rec.Body)
	}
	if !m.spawnedSpec.HostOwnLoginDefault || m.spawnedSpec.HostOwnLogin != nil {
		t.Fatalf("HostOwnLoginDefault = %v, HostOwnLogin = %#v, want true and nil", m.spawnedSpec.HostOwnLoginDefault, m.spawnedSpec.HostOwnLogin)
	}
}

// D8 (#414): a present list, [] included, is the caller's choice: [] means
// every binding, and must never read as "pick for me".
func TestAPI_HostOwnLoginEmptyListIsExplicit(t *testing.T) {
	for body, want := range map[string][]string{
		`{"agent":"p","runtime":"host","host_drops_bindings":true,"host_own_login":[]}`:         nil,
		`{"agent":"p","runtime":"host","host_drops_bindings":true,"host_own_login":["github"]}`: {"github"},
		`{"agent":"p","runtime":"host","host_drops_bindings":true,"host_own_login":["aws"]}`:    {"aws"},
	} {
		m := &mockSvc{}
		a := &API{Sessions: m}
		rec := httptest.NewRecorder()
		a.handleSessions(rec, postReq("/api/sessions", body))
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: code %d want 201: %s", body, rec.Code, rec.Body)
		}
		if m.spawnedSpec.HostOwnLoginDefault || !slices.Equal(m.spawnedSpec.HostOwnLogin, want) {
			t.Fatalf("%s: HostOwnLoginDefault = %v, HostOwnLogin = %#v, want false and %v", body, m.spawnedSpec.HostOwnLoginDefault, m.spawnedSpec.HostOwnLogin, want)
		}
	}
}

// D8 (#414): JSON null is no list at all, so it reads as absent.
func TestAPI_HostOwnLoginNullIsAbsent(t *testing.T) {
	m := &mockSvc{}
	a := &API{Sessions: m}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"p","runtime":"host","host_drops_bindings":true,"host_own_login":null}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("code %d want 201: %s", rec.Code, rec.Body)
	}
	if !m.spawnedSpec.HostOwnLoginDefault || m.spawnedSpec.HostOwnLogin != nil {
		t.Fatalf("HostOwnLoginDefault = %v, HostOwnLogin = %#v, want true and nil", m.spawnedSpec.HostOwnLoginDefault, m.spawnedSpec.HostOwnLogin)
	}
}

// S3a (#414 cleanup): the signed-in browser's own page always sends
// host_own_login on Host (R30), so an absent or null field from a browser
// session comes from a page loaded before that (a stale tab), whose screen
// showed the binding: it reads as [] (the bindings), never the default. A
// bearer caller keeps the D8 server default. A list, [] included, is used as
// given from either.
func TestAPI_HostOwnLoginAbsentFromTheBrowserIsTheBinding(t *testing.T) {
	as := func(kind credKind, body string) *http.Request {
		r := postReq("/api/sessions", body)
		return r.WithContext(context.WithValue(r.Context(), credKindKey, kind))
	}
	for _, body := range []string{
		`{"agent":"p","runtime":"host","host_drops_bindings":true}`,
		`{"agent":"p","runtime":"host","host_drops_bindings":true,"host_own_login":null}`,
	} {
		m := &mockSvc{}
		rec := httptest.NewRecorder()
		(&API{Sessions: m}).handleSessions(rec, as(credCookie, body))
		if rec.Code != http.StatusCreated {
			t.Fatalf("browser %s: code %d: %s", body, rec.Code, rec.Body)
		}
		if m.spawnedSpec.HostOwnLoginDefault || m.spawnedSpec.HostOwnLogin != nil {
			t.Fatalf("browser %s: HostOwnLoginDefault = %v, HostOwnLogin = %#v, want false and nil (the bindings)", body, m.spawnedSpec.HostOwnLoginDefault, m.spawnedSpec.HostOwnLogin)
		}
		m = &mockSvc{}
		rec = httptest.NewRecorder()
		(&API{Sessions: m}).handleSessions(rec, as(credBearer, body))
		if rec.Code != http.StatusCreated {
			t.Fatalf("bearer %s: code %d: %s", body, rec.Code, rec.Body)
		}
		if !m.spawnedSpec.HostOwnLoginDefault || m.spawnedSpec.HostOwnLogin != nil {
			t.Fatalf("bearer %s: HostOwnLoginDefault = %v, HostOwnLogin = %#v, want true and nil (the server default)", body, m.spawnedSpec.HostOwnLoginDefault, m.spawnedSpec.HostOwnLogin)
		}
	}
	for _, kind := range []credKind{credCookie, credBearer} {
		for body, want := range map[string][]string{
			`{"agent":"p","runtime":"host","host_drops_bindings":true,"host_own_login":[]}`:         nil,
			`{"agent":"p","runtime":"host","host_drops_bindings":true,"host_own_login":["github"]}`: {"github"},
			`{"agent":"p","runtime":"host","host_drops_bindings":true,"host_own_login":["aws"]}`:    {"aws"},
		} {
			m := &mockSvc{}
			rec := httptest.NewRecorder()
			(&API{Sessions: m}).handleSessions(rec, as(kind, body))
			if rec.Code != http.StatusCreated || m.spawnedSpec.HostOwnLoginDefault || !slices.Equal(m.spawnedSpec.HostOwnLogin, want) {
				t.Fatalf("kind %d %s: code %d, HostOwnLoginDefault = %v, HostOwnLogin = %#v, want 201, false and %v", kind, body, rec.Code, m.spawnedSpec.HostOwnLoginDefault, m.spawnedSpec.HostOwnLogin, want)
			}
		}
	}
	// Restart takes no body: the session layer re-sends what the session used, from either caller.
	for _, kind := range []credKind{credCookie, credBearer} {
		m := &mockSvc{}
		rec := httptest.NewRecorder()
		r := postReq("/api/sessions/claude-3/restart", "")
		(&API{Sessions: m}).handleSession(rec, r.WithContext(context.WithValue(r.Context(), credKindKey, kind)))
		if m.restartID != "claude-3" || m.spawnedSpec.Agent != "" {
			t.Fatalf("kind %d: restart %q, spawned %+v: want Restart(claude-3) and no spawn", kind, m.restartID, m.spawnedSpec)
		}
	}
}

func TestAPI_HostOwnLoginUnknownKindIs400(t *testing.T) {
	m := &mockSvc{}
	a := &API{Sessions: m}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"p","runtime":"host","host_own_login":["gitlab"]}`))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `\"gitlab\"`) {
		t.Fatalf("code %d body %s, want 400 naming gitlab", rec.Code, rec.Body)
	}
	if m.spawnedSpec.Agent != "" {
		t.Fatalf("Spawn ran: %+v", m.spawnedSpec)
	}
}

func TestAPI_HostOwnLoginKindTheProfileDoesNotBindIs400(t *testing.T) {
	refusal := fmt.Errorf("profile %q: host_own_login names github, which this profile does not bind: %w", "p", box.ErrUnboxableWorkspace)
	m := &mockSvc{spawnErr: refusal}
	a := &API{Sessions: m}
	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"p","runtime":"host","host_own_login":["github"]}`))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "does not bind") {
		t.Fatalf("code %d body %s, want 400 with the refusal", rec.Code, rec.Body)
	}
}

func TestAPI_SpawnActorFromCredential(t *testing.T) {
	for kind, want := range map[credKind]string{credBearer: "bearer", credCookie: "web"} {
		m := &mockSvc{}
		a := &API{Sessions: m}
		r := postReq("/api/sessions", `{"agent":"p"}`)
		r = r.WithContext(context.WithValue(r.Context(), credKindKey, kind))
		rec := httptest.NewRecorder()
		a.handleSessions(rec, r)
		if rec.Code != http.StatusCreated || m.spawnedSpec.Actor != want {
			t.Errorf("kind %v: code %d actor %q, want %q", kind, rec.Code, m.spawnedSpec.Actor, want)
		}
	}
}

// #427: the Host confirmation and login rows have their own sentences, the same 503.
func TestWriteSpawnErrHostAckAndLoginAuditHaveOwnWords(t *testing.T) {
	for _, want := range []error{session.ErrHostAckAudit, session.ErrHostLoginAudit, session.ErrResumeAudit} {
		rec := httptest.NewRecorder()
		writeSpawnErr(rec, cookieReq(), nil, "p", "", fmt.Errorf("x: %w", want))
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusServiceUnavailable || body["code"] != "audit_unavailable" || body["error"] != want.Error() ||
			body["error"] == session.ErrSpawnAudit.Error() {
			t.Fatalf("%v: got %d %v", want, rec.Code, body)
		}
	}
}

// #427: ending a session names who asked (the page's cookie is "web", an API token "bearer").
func TestDeleteSessionPassesTheActor(t *testing.T) {
	for _, tc := range []struct {
		kind credKind
		want string
	}{{credCookie, "web"}, {credBearer, broker.CredBearer}} {
		svc := &mockSvc{getOK: true}
		req := httptest.NewRequest("DELETE", "/api/sessions/bash-1", nil)
		rec := httptest.NewRecorder()
		(&API{Sessions: svc}).handleSession(rec, req.WithContext(context.WithValue(req.Context(), credKindKey, tc.kind)))
		if rec.Code != 204 || svc.killed != "bash-1" || svc.killedBy != tc.want {
			t.Errorf("kind %v: code %d killed %q by %q, want by %q", tc.kind, rec.Code, svc.killed, svc.killedBy, tc.want)
		}
	}
}

func TestWriteSpawnErrAuditUnavailableIs503(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "p", "", fmt.Errorf("x: %w", session.ErrSpawnAudit))
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || body["code"] != "audit_unavailable" || body["error"] != session.ErrSpawnAudit.Error() {
		t.Fatalf("got %d %v", rec.Code, body)
	}
}

// The Desk refusals of a spawn each have a status and a stable code the page acts on
// (#397): a Desk that is not CuliBox's is 409 desk_not_ready, a guides folder that
// cannot be made is 500 desk_guides, and a workspace inside the guides folder is 400
// desk_guides_workspace. The text is the error's own sentence, shown as it is.
func TestWriteSpawnErrDesk(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    error
		status int
		code   string
		text   string
	}{
		{"not ready", fmt.Errorf("spawn: %w", desk.ErrNotReady), http.StatusConflict, "desk_not_ready", "Desk is not ready"},
		{"guides", fmt.Errorf("spawn: %w", desk.ErrGuides), http.StatusInternalServerError, "desk_guides", "Desk's guides folder cannot be used"},
		{"guides workspace", desk.GuidesWorkspaceError("/h/culibox/guides/docs"), http.StatusBadRequest, "desk_guides_workspace",
			"/h/culibox/guides/docs is inside Desk's guides folder, which CuliBox replaces; choose another folder."},
		{"git in Desk", desk.GitInDeskError("/h/culibox", ".git"), http.StatusConflict, "desk_git",
			"/h/culibox holds a .git that CuliBox did not make. A boxed session can write one, and git on this machine would run what its config says, so CuliBox starts no session in Desk while it is there. Look at it and remove it yourself, then start again."},
		{"busy, host spawn", desk.DeskBusyError(true, `"Desk 1"`, false), http.StatusConflict, "desk_busy",
			`The session "Desk 1" runs boxed with write access to this folder or to a link in its path`},
		{"busy, box spawn", desk.DeskBusyError(false, `"Desk 1" and "Desk 2"`, true), http.StatusConflict, "desk_busy",
			`The sessions "Desk 1" and "Desk 2" run on the host in this folder, inside it, or through a link in it`},
		{"busy, a box over Desk", desk.BoxOverDeskError(), http.StatusConflict, "desk_busy",
			"A box over this folder or over a link in its path is still stopping"},
		{"busy, a box over Desk runs", desk.BoxRunningOverDeskError(), http.StatusConflict, "desk_busy",
			"A box over this folder or over a link in its path is still running"},
		{"busy, a box over Desk that is not ours", desk.BoxNotOursOverDeskError(), http.StatusConflict, "desk_busy",
			"no session of this CuliBox uses it"},
		{"busy, the check failed", desk.BoxCheckFailedError(), http.StatusConflict, "desk_busy",
			"Docker did not answer"},
		{"busy, a spawn in flight", desk.DeskBusyError(true, "", false), http.StatusConflict, "desk_busy",
			"Another session is starting in this folder"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeSpawnErr(rec, cookieReq(), nil, "desk", "", c.err)
			if rec.Code != c.status {
				t.Fatalf("status = %d, want %d", rec.Code, c.status)
			}
			var got map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got["code"] != c.code {
				t.Fatalf("code = %q, want %q (body %v)", got["code"], c.code, got)
			}
			if !strings.Contains(got["error"], c.text) {
				t.Fatalf("error = %q, want it to contain %q", got["error"], c.text)
			}
		})
	}
}

// What Prepare really returns is mapped, with its own reason as the message: a
// not-ready Desk keeps its reason, a refused guides folder keeps its sentence.
func TestWriteSpawnErrDeskUsesTheErrorText(t *testing.T) {
	d := desk.New(desk.Options{Home: t.TempDir(), DataDir: t.TempDir(), DefaultInstance: true})
	_, err := d.Prepare()
	if !errors.Is(err, desk.ErrNotReady) {
		t.Fatalf("Prepare = %v", err)
	}
	rec := httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "desk", "", err)
	var got map[string]string
	if jerr := json.Unmarshal(rec.Body.Bytes(), &got); jerr != nil {
		t.Fatal(jerr)
	}
	if rec.Code != http.StatusConflict || got["code"] != "desk_not_ready" || got["error"] != err.Error() {
		t.Fatalf("%d %v, want 409 desk_not_ready with %q", rec.Code, got, err)
	}
}

// TestSessionsListMarksSeenForBrowserOnly: only a signed-in browser (cookie)
// loading the list starts the retention clock of restored ended rows; a
// script holding a bearer token does not.
func TestSessionsListMarksSeenForBrowserOnly(t *testing.T) {
	for _, c := range []struct {
		kind credKind
		want int
	}{{credCookie, 1}, {credBearer, 0}, {credNone, 0}} {
		svc := &mockSvc{list: []session.Info{{ID: "bash-1"}}}
		a := &API{Sessions: svc}
		r := httptest.NewRequest("GET", "/api/sessions", nil)
		r = r.WithContext(context.WithValue(r.Context(), credKindKey, c.kind))
		rec := httptest.NewRecorder()
		a.handleSessions(rec, r)
		if rec.Code != 200 || svc.markSeenCalls != c.want {
			t.Fatalf("cred %v: code %d, MarkSeen called %d times, want %d", c.kind, rec.Code, svc.markSeenCalls, c.want)
		}
		if !strings.Contains(rec.Body.String(), "bash-1") {
			t.Fatalf("cred %v: the list was not served: %s", c.kind, rec.Body)
		}
	}
}

// A start refused because its spawn_env row could not be written says so in
// its own words, not the Host own-login text, with the same status and code.
func TestWriteSpawnErrSpawnEnvAuditIs503(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "p", "", fmt.Errorf("x: %w", session.ErrSpawnEnvAudit))
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || body["code"] != "audit_unavailable" || body["error"] != session.ErrSpawnEnvAudit.Error() {
		t.Fatalf("got %d %v", rec.Code, body)
	}
	if body["error"] == session.ErrSpawnAudit.Error() {
		t.Fatalf("the spawn_env refusal shows the Host own-login text: %q", body["error"])
	}
}

func TestUpdateAgent(t *testing.T) {
	svc := &mockSvc{restartInfo: session.Info{ID: "claude-9"}}
	rec := httptest.NewRecorder()
	(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/claude-3/update-agent", ""))
	if rec.Code != http.StatusCreated || svc.updateAgentID != "claude-3" || svc.restartID != "" || !strings.Contains(rec.Body.String(), `"claude-9"`) {
		t.Fatalf("code %d, asked for %q, body %s", rec.Code, svc.updateAgentID, rec.Body)
	}
	for _, err := range []error{session.ErrNoAgentUpdate, session.ErrAgentBusy, session.ErrAgentNotEnded, session.ErrNotLive, session.ErrRestarting} {
		rec := httptest.NewRecorder()
		(&API{Sessions: &mockSvc{restartErr: err}}).handleSession(rec, postReq("/api/sessions/claude-3/update-agent", ""))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), err.Error()) {
			t.Errorf("%v: %d %s", err, rec.Code, rec.Body)
		}
	}
	svc = &mockSvc{}
	req := postReq("/api/sessions/claude-3/update-agent", "")
	req.Header.Set("Origin", "https://elsewhere.example")
	rec = httptest.NewRecorder()
	(&API{Sessions: svc}).handleSession(rec, req)
	if rec.Code != http.StatusForbidden || svc.updateAgentID != "" {
		t.Fatalf("another origin: %d", rec.Code)
	}
}

func TestUseSavedToken(t *testing.T) {
	svc := &mockSvc{restartInfo: session.Info{ID: "claude-9"}}
	rec := httptest.NewRecorder()
	(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/claude-3/use-saved-token", ""))
	if rec.Code != http.StatusCreated || svc.savedTokenID != "claude-3" || svc.restartID != "" || !strings.Contains(rec.Body.String(), `"claude-9"`) {
		t.Fatalf("code %d, asked for %q, body %s", rec.Code, svc.savedTokenID, rec.Body)
	}
	for _, c := range []struct {
		err  error
		code int
		body string
	}{
		{session.ErrNoSession, http.StatusNotFound, "no such session"},
		{session.ErrNotLive, http.StatusConflict, "not running"},
		{session.ErrLoginNotRefused, http.StatusConflict, "not refused"},
		{session.ErrNotEnded, http.StatusConflict, "did not end"},
		{launcher.ErrLoginUnknown, http.StatusServiceUnavailable, "try again"},
		{session.ErrSavedTokenSlow, http.StatusServiceUnavailable, "try again"},
		{launcher.ErrOtherSignIn, http.StatusConflict, "another sign-in"},
		{session.ErrLoginAsideAudit, http.StatusServiceUnavailable, "audit_unavailable"},
		{fmt.Errorf("%w (ACCT_X)", launcher.ErrStoreLocked), http.StatusLocked, "store_locked"},
		{launcher.ErrAccountNoToken, http.StatusBadRequest, "account_no_token"},
	} {
		rec := httptest.NewRecorder()
		(&API{Sessions: &mockSvc{restartErr: c.err}}).handleSession(rec, postReq("/api/sessions/claude-3/use-saved-token", ""))
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.body) || strings.Contains(rec.Body.String(), "ACCT_X") {
			t.Errorf("%v: %d %s", c.err, rec.Code, rec.Body)
		}
	}
	svc = &mockSvc{}
	req := postReq("/api/sessions/claude-3/use-saved-token", "")
	req.Header.Set("Origin", "https://elsewhere.example")
	rec = httptest.NewRecorder()
	(&API{Sessions: svc}).handleSession(rec, req)
	if rec.Code != http.StatusForbidden || svc.savedTokenID != "" {
		t.Fatalf("another origin: %d", rec.Code)
	}
}

// ackBroker is what a Host start of a project with a token asks of the broker.
// Any other method would panic: it is not expected here.
type ackBroker struct {
	session.BrokerHooks
	dir string
}

func (ackBroker) NewNonce() string            { return "nonce" }
func (ackBroker) Token(string, string) string { return "session-token" }
func (b ackBroker) HostFor(string, config.Bindings, map[string]awsprobe.Result, string) ([]string, string, error) {
	return []string{"AGENTBOX_DIR=" + b.dir}, b.dir, nil
}
func (ackBroker) HostStripEnv(config.Bindings, bool) []string         { return nil }
func (ackBroker) ReleaseHost(string, bool)                            {}
func (ackBroker) SetBaseNotify(func(string, string, awsprobe.Result)) {}
func (ackBroker) Forget(string)                                       {}

// hostAckRows keeps the host_bindings_ack rows.
type hostAckRows struct {
	session.SpawnAudit
	mu   sync.Mutex
	rows []session.HostAckRecord
}

// The project sets a PATH, so a spawn_env row is written too.
func (*hostAckRows) RecordSpawnEnv(session.SpawnEnvRecord) error { return nil }

func (a *hostAckRows) RecordHostAck(r session.HostAckRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = append(a.rows, r)
	return nil
}

// H2 (changes #414): a project saved as Host with a token starts from a request
// that names no tier and carries no acknowledgement (an API client, one click),
// and is audited as saved.
func TestAPI_SpawnSavedHostProjectNeedsNoAck(t *testing.T) {
	// node on the session PATH: a Host session's helpers need it.
	tools := t.TempDir()
	if err := os.WriteFile(filepath.Join(tools, "node"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolver, err := secrets.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	l := launcher.New([]config.AgentConfig{{Name: "p", Bin: "/bin/sh", Args: []string{"-c", "sleep 30"}, Base: "clean",
		Env: map[string]string{"PATH": tools + ":/usr/bin:/bin"}, Runtime: config.RuntimeHost, Tokens: []string{"sentry"}}},
		resolver, nil)
	l.SetStaticTokens([]config.StaticToken{{Name: "sentry", Env: []string{"SENTRY_TOKEN"}}})
	mgr := session.NewManager(l, nil, 1<<16, time.Minute)
	mgr.SetBroker(ackBroker{dir: t.TempDir()})
	rows := &hostAckRows{}
	mgr.SetSpawnAudit(rows)
	a := &API{Sessions: ManagerService{M: mgr}, DefaultCwd: t.TempDir()}

	rec := httptest.NewRecorder()
	a.handleSessions(rec, postReq("/api/sessions", `{"agent":"p"}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("code %d want 201: %s", rec.Code, rec.Body)
	}
	var info session.Info
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Kill(info.ID) })
	if info.Runtime != config.RuntimeHost || len(info.Tokens) != 1 {
		t.Fatalf("runtime=%q tokens=%v, want a Host session with its token", info.Runtime, info.Tokens)
	}
	rows.mu.Lock()
	defer rows.mu.Unlock()
	if len(rows.rows) != 1 || !rows.rows[0].Saved || !slices.Equal(rows.rows[0].Keeps, []string{"token"}) {
		t.Fatalf("ack rows = %+v, want one saved row keeping token", rows.rows)
	}
}

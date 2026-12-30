package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/session"
)

func TestReopenStoppedEndpoint(t *testing.T) {
	svc := &mockSvc{reopenN: 3}
	rec := httptest.NewRecorder()
	(&API{Sessions: svc}).handleSession(rec, postReq("/api/sessions/reopen-stopped", ""))
	if rec.Code != http.StatusAccepted || svc.reopenCalls != 1 {
		t.Fatalf("code %d calls %d body %s", rec.Code, svc.reopenCalls, rec.Body)
	}
	var body map[string]int
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["queued"] != 3 {
		t.Fatalf("body %s (%v), want {\"queued\":3}", rec.Body, err)
	}
	// Nothing to reopen is still 202.
	rec = httptest.NewRecorder()
	(&API{Sessions: &mockSvc{}}).handleSession(rec, postReq("/api/sessions/reopen-stopped", ""))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"queued":0`) {
		t.Fatalf("empty: code %d body %s", rec.Code, rec.Body)
	}
}

func TestReopenStoppedEndpointConflict(t *testing.T) {
	rec := httptest.NewRecorder()
	(&API{Sessions: &mockSvc{reopenErr: session.ErrReopenRunning}}).handleSession(rec, postReq("/api/sessions/reopen-stopped", ""))
	if rec.Code != http.StatusConflict {
		t.Fatalf("code %d want 409", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "reopen_running" || body["error"] != session.ErrReopenRunning.Error() {
		t.Fatalf("body %v, want code reopen_running and the refusal text", body)
	}
}

func TestReopenStoppedEndpointLocked(t *testing.T) {
	rec := httptest.NewRecorder()
	err := fmt.Errorf("secret db-password: %w", launcher.ErrStoreLocked)
	(&API{Sessions: &mockSvc{reopenErr: err}}).handleSession(rec, postReq("/api/sessions/reopen-stopped", ""))
	if rec.Code != http.StatusLocked {
		t.Fatalf("code %d want 423", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "store_locked" || strings.Contains(rec.Body.String(), "db-password") {
		t.Fatalf("body %s, want code store_locked and no secret name", rec.Body)
	}
}

func TestReopenStoppedEndpointGuardsCrossSite(t *testing.T) {
	svc := &mockSvc{reopenN: 1}
	rec := httptest.NewRecorder()
	(&API{Sessions: svc}).handleSession(rec, crossSiteReq("/api/sessions/reopen-stopped", ""))
	if rec.Code != http.StatusForbidden || svc.reopenCalls != 0 {
		t.Fatalf("cross-site: code %d calls %d, want 403 and no call", rec.Code, svc.reopenCalls)
	}
}

func TestReopenStoppedStatusEndpoint(t *testing.T) {
	svc := &mockSvc{reopenState: session.ReopenStatus{Running: true, Total: 5, Reopened: 2, Failed: 1}}
	rec := httptest.NewRecorder()
	(&API{Sessions: svc}).handleSession(rec, httptest.NewRequest(http.MethodGet, "/api/sessions/reopen-stopped", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"running": true, "total": 5.0, "reopened": 2.0, "failed": 1.0}
	if len(body) != len(want) {
		t.Fatalf("body %v, want exactly %v", body, want)
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("%s = %v, want %v", k, body[k], v)
		}
	}
	rec = httptest.NewRecorder()
	(&API{Sessions: svc}).handleSession(rec, httptest.NewRequest(http.MethodDelete, "/api/sessions/reopen-stopped", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE: code %d want 405", rec.Code)
	}
}

// The sessions list shows a failed reopen as the display-safe sentence of
// writeSpawnErr's own mapping; the raw error (it can name a secret or a path)
// is never encoded.
func TestSessionsListReopenErrorIsDisplaySafe(t *testing.T) {
	secret := "db-password-7f3a"
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"store locked", fmt.Errorf("secret %s: %w", secret, launcher.ErrStoreLocked), launcher.ErrStoreLocked.Error()},
		{"unknown", fmt.Errorf("open /home/u/%s: boom", secret), spawnFailedMsg},
		{"bin", fmt.Errorf("%s: %w", secret, launcher.ErrBinNotFound), launcher.ErrBinNotFound.Error()},
	} {
		svc := &mockSvc{list: []session.Info{{ID: "claude-1", Stopped: true, ReopenErr: c.err}, {ID: "claude-2"}}}
		rec := httptest.NewRecorder()
		(&API{Sessions: svc}).handleSessions(rec, httptest.NewRequest(http.MethodGet, "/api/sessions", nil))
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("%s: the list exposes the secret: %s", c.name, rec.Body)
		}
		var rows []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if rows[0]["reopen_error"] != c.want {
			t.Errorf("%s: reopen_error = %v, want %q", c.name, rows[0]["reopen_error"], c.want)
		}
		if _, ok := rows[1]["reopen_error"]; ok {
			t.Errorf("%s: a row with no failure carries reopen_error", c.name)
		}
	}
}

// writeSpawnErr and the row text come from one mapping: for every classified error the text
// on a row is exactly the message the HTTP answer carries. (The generic failure is the exception: the
// answer shows the scrubbed reason, the row keeps the fixed sentence.)
func TestSpawnErrTextMatchesWriteSpawnErr(t *testing.T) {
	for _, err := range []error{
		launcher.ErrStoreLocked, launcher.ErrUnknownAgent, launcher.ErrBinNotFound, launcher.ErrProfilesNewer,
		launcher.ErrAccountNoToken, session.ErrSpawnAudit, &session.OpenError{}, session.ErrConversationBusy,
	} {
		rec := httptest.NewRecorder()
		writeSpawnErr(rec, cookieReq(), nil, "claude", "", fmt.Errorf("ctx: %w", err))
		var body map[string]string
		if e := json.Unmarshal(rec.Body.Bytes(), &body); e != nil {
			t.Fatal(e)
		}
		if got := spawnErrText(fmt.Errorf("ctx: %w", err)); got != body["error"] {
			t.Errorf("%v: row text %q, HTTP message %q", err, got, body["error"])
		}
	}
}

// A Restart of a conversation an agent is on already says so, and where when
// CuliBox knows.
func TestRestartOfAnOpenConversation(t *testing.T) {
	const (
		here     = "This conversation is open in another CuliBox session. End it there, then try again."
		other    = "This conversation is open in another window or terminal. End it there, then try again."
		busy     = "This conversation is being started already. Wait a moment, then try again."
		left     = "The last session of this conversation has ended, but CuliBox cannot tell whether its agent still runs in the box. End that session, then resume it from Past sessions."
		leftGone = "CuliBox cannot tell whether the last agent of this conversation still runs in its box. Try again in a moment. If this stays, end the other sessions in that box: it stops when it is not used."
	)
	for _, c := range []struct {
		err             error
		text, code, sid string
	}{
		{&session.OpenError{SessionID: "claude-7"}, here, "conversation_open", "claude-7"},
		{&session.OpenError{}, other, "conversation_open", ""},
		{&session.OpenError{SessionID: "claude-7", Left: true}, left, "agent_left", "claude-7"},
		{&session.OpenError{Left: true}, leftGone, "agent_left", ""},
		{session.ErrConversationBusy, busy, "conversation_busy", ""},
	} {
		rec := httptest.NewRecorder()
		writeSpawnErr(rec, cookieReq(), nil, "claude", "", c.err)
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		sid, _ := body["session_id"].(string)
		if rec.Code != http.StatusConflict || body["error"] != c.text || body["code"] != c.code || sid != c.sid || body["next"] != nil {
			t.Errorf("%v: %d %v", c.err, rec.Code, body)
		}
		// The row of a failed Reopen all says the same and names the session too.
		row := withReopenText(session.Info{ReopenErr: fmt.Errorf("ctx: %w", c.err)})
		if row.ReopenError != c.text || row.ReopenSessionID != map[bool]string{true: c.sid}[c.code == "conversation_open"] {
			t.Errorf("%v: row %q in %q", c.err, row.ReopenError, row.ReopenSessionID)
		}
	}
}

// #495: a Restart in a folder that is closed until write credentials expire says when
// the session opens by itself. A start that does not wait (New session) reads as before.
func TestRestartOfASessionThatOpensByItself(t *testing.T) {
	until := time.Now().Add(time.Hour)
	refusal := box.HeldUntil(fmt.Errorf("%w: closed.", box.ErrWorkspaceHeld), until)
	rec := httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", &session.ReopenWaitError{At: until, Err: refusal})
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	at, _ := time.Parse(time.RFC3339, fmt.Sprint(body["reopen_at"]))
	if rec.Code != http.StatusConflict || body["code"] != "workspace_held" || !at.Equal(until) || body["error"] != "workspace held: closed. This session opens by itself then." {
		t.Fatalf("%d %v", rec.Code, body)
	}
	row, _ := json.Marshal(withReopenText(session.Info{Stopped: true, ReopenErr: refusal, ReopenAt: until}))
	for _, want := range []string{`"reopen_error":"workspace held: closed."`, `"reopen_at":"` + until.Format("2006-01-02T15:04:05")} {
		if !strings.Contains(string(row), want) {
			t.Errorf("row %s, want %s", row, want)
		}
	}
	if row, _ := json.Marshal(session.Info{Stopped: true}); strings.Contains(string(row), "reopen_at") {
		t.Errorf("a row that does not wait: %s", row)
	}

	rec = httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", refusal)
	if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != `{"error":"workspace held: closed."}` {
		t.Fatalf("New session: %d %s", rec.Code, rec.Body)
	}
}

// #414 rework: a Restart and "Reopen all" pass their caller to the session
// layer, so the spawn_env row names a token's label or the browser's "web".
func TestRestartAndReopenPassTheCaller(t *testing.T) {
	for kind, want := range map[credKind]string{credBearer: "bearer", credCookie: "web"} {
		svc := &mockSvc{restartInfo: session.Info{ID: "claude-9"}, reopenN: 1}
		a := &API{Sessions: svc}
		withKind := func(r *http.Request) *http.Request {
			return r.WithContext(context.WithValue(r.Context(), credKindKey, kind))
		}
		rec := httptest.NewRecorder()
		a.handleSession(rec, withKind(postReq("/api/sessions/claude-3/restart", "")))
		if rec.Code != http.StatusCreated || svc.restartActor != want {
			t.Errorf("kind %v: restart code %d actor %q, want %q", kind, rec.Code, svc.restartActor, want)
		}
		rec = httptest.NewRecorder()
		a.handleSession(rec, withKind(postReq("/api/sessions/reopen-stopped", "")))
		if rec.Code != http.StatusAccepted || svc.reopenActor != want {
			t.Errorf("kind %v: reopen code %d actor %q, want %q", kind, rec.Code, svc.reopenActor, want)
		}
	}
}

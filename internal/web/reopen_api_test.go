package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

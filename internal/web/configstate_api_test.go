package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

func configStateServer(hook func() ConfigState) *Server {
	return &Server{AllowedHosts: []string{"example.com"}, API: &API{Sessions: &mockSvc{}}, Terminal: http.NotFoundHandler(),
		Profiles:    NewProfileManager(nil, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {}),
		ConfigState: hook}
}

func TestConfigStateAPI(t *testing.T) {
	calls := 0
	s := configStateServer(func() ConfigState {
		calls++
		return ConfigState{Changed: []string{"env_label", "port"}, Restart: "culibox service restart"}
	})
	ck := issueCookie(t, s)
	h := s.Handler()
	do := func(method string, withCookie bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/config-state", nil)
		if withCookie {
			r.AddCookie(ck)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	rec := do(http.MethodGet, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET code = %d, want 200 (%s)", rec.Code, rec.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if ch, _ := got["changed"].([]any); len(ch) != 2 || ch[0] != "env_label" || got["restart"] != "culibox service restart" {
		t.Fatalf("body = %s", rec.Body)
	}
	if _, has := got["error"]; has {
		t.Fatalf("an empty error must be omitted: %s", rec.Body)
	}

	if rec := do(http.MethodPost, true); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST code = %d, want 405", rec.Code)
	}
	before := calls
	if rec := do(http.MethodGet, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET without a session: code = %d, want 401", rec.Code)
	}
	if calls != before {
		t.Fatal("the hook ran for an unauthenticated request")
	}

	// A nil list is still a JSON list, never null.
	s2 := configStateServer(func() ConfigState { return ConfigState{} })
	r := httptest.NewRequest(http.MethodGet, "/api/config-state", nil)
	r.AddCookie(issueCookie(t, s2))
	rec = httptest.NewRecorder()
	s2.Handler().ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"changed\":[]}\n" {
		t.Fatalf("empty state = %d %q", rec.Code, rec.Body)
	}

	// No hook: 404.
	s3 := configStateServer(nil)
	r = httptest.NewRequest(http.MethodGet, "/api/config-state", nil)
	r.AddCookie(issueCookie(t, s3))
	rec = httptest.NewRecorder()
	s3.Handler().ServeHTTP(rec, r)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("nil hook code = %d, want 404", rec.Code)
	}
}

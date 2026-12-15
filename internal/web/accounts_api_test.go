package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/secretchain"
	"github.com/culiops/culibox/internal/session"
)

// resetRateLimitsMemory clears the daemon's in-process quota memory, which is
// global: account names repeat across tests, and a token change in one would
// otherwise leave a cutoff that hides another test's readings.
func resetRateLimitsMemory() {
	rlLastGood.mu.Lock()
	defer rlLastGood.mu.Unlock()
	rlLastGood.m = map[string]*rlEntry{}
	rlLastGood.cut = map[string]int64{}
}

func acctServer(t *testing.T) (*Server, *mockSvc, string) {
	t.Helper()
	resetRateLimitsMemory()
	t.Cleanup(resetRateLimitsMemory)
	data := t.TempDir()
	def := filepath.Join(t.TempDir(), ".claude")
	os.MkdirAll(def, 0o700)
	st, err := account.Open(filepath.Join(data, "accounts.json"), data, def)
	if err != nil {
		t.Fatal(err)
	}
	svc := &mockSvc{}
	pm := NewProfileManager(nil, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	pm.SetAccounts(st)
	s := &Server{Accounts: st, Profiles: pm, API: &API{Sessions: svc}, AccountTokenPresence: func(account.Account) (secretchain.Presence, error) { return secretchain.Absent, nil }}
	return s, svc, data
}

func doJSON(t *testing.T, h http.HandlerFunc, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestAccountsCRUD(t *testing.T) {
	s, _, data := acctServer(t)
	if rec := doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"work","provider":"claude"}`); rec.Code != 201 {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	if rec := doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"../x","provider":"claude"}`); rec.Code != 400 {
		t.Fatalf("traversal name accepted: %d", rec.Code)
	}
	if rec := doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"w2","provider":"claude","config_dir":"/etc"}`); rec.Code != 400 {
		t.Fatalf("config_dir from the request must be rejected (DisallowUnknownFields): %d", rec.Code)
	}
	rec := doJSON(t, s.handleAccounts, "GET", "/api/accounts", "")
	var list []map[string]any
	json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 2 || list[0]["name"] != "default" || list[1]["name"] != "work" || list[1]["login_state"] != "unknown" {
		t.Fatalf("list = %v", list)
	}
	if strings.Contains(rec.Body.String(), data) {
		t.Fatal("config_dir must be shown home-relative or relative, never leaking the absolute data dir")
	}
	if rec := doJSON(t, s.handleAccount, "PUT", "/api/accounts/work", `{"token_secret":"WORK_TOK","inherit_personal":true}`); rec.Code != 200 {
		t.Fatalf("update %d %s", rec.Code, rec.Body)
	}
	rec = doJSON(t, s.handleAccounts, "GET", "/api/accounts", "")
	list = nil
	json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 2 || list[1]["token_secret"] != "WORK_TOK" || list[1]["inherit_personal"] != true {
		t.Fatalf("PUT values not reflected by GET: %v", list)
	}
	if rec := doJSON(t, s.handleAccount, "PUT", "/api/accounts/work", `{"provider":"codex","token_secret":"","inherit_personal":false}`); rec.Code != 400 {
		t.Fatalf("PUT with an unknown field must be 400, got %d", rec.Code)
	}
	if rec := doJSON(t, s.handleAccount, "PUT", "/api/accounts/default", `{}`); rec.Code != 400 {
		t.Fatalf("default editable: %d", rec.Code)
	}
}

func TestAccountDeleteRefusedWhileReferenced(t *testing.T) {
	s, svc, data := acctServer(t)
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"work","provider":"claude"}`)
	if err := s.Profiles.Save(config.AgentConfig{Name: "p", Bin: "claude", Account: "work"}); err != nil {
		t.Fatal(err)
	}
	if rec := doJSON(t, s.handleAccount, "DELETE", "/api/accounts/work", ""); rec.Code != 409 {
		t.Fatalf("delete with a referencing profile = %d, want 409", rec.Code)
	}
	s.Profiles.Delete("p")
	svc.list = []session.Info{{ID: "x", Account: "work"}} // live session; use mockSvc's real list field name
	if rec := doJSON(t, s.handleAccount, "DELETE", "/api/accounts/work", ""); rec.Code != 409 {
		t.Fatalf("delete with a live session = %d, want 409", rec.Code)
	}
	svc.list = []session.Info{{ID: "x", Account: "work", Exited: true}}
	rec := doJSON(t, s.handleAccount, "DELETE", "/api/accounts/work", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "left_on_disk") {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(data, "accounts", "work")); err != nil {
		t.Fatal("dir must stay on disk")
	}
}

func TestMetaRateLimitsPerAccount(t *testing.T) {
	s, _, data := acctServer(t)
	defFile := filepath.Join(t.TempDir(), "abtop.json")
	os.WriteFile(defFile, []byte(`{"updated_at":1,"five_hour":{"used_percentage":10,"resets_at":2}}`), 0o600)
	s.RateLimitsFile = defFile
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"work","provider":"claude"}`)
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"idle","provider":"claude"}`)
	os.WriteFile(filepath.Join(data, "accounts", "work", "claude", account.RateLimitsName),
		[]byte(`{"updated_at":3,"seven_day":{"used_percentage":50,"resets_at":4}}`), 0o600)
	m := s.rateLimitsByAccount()
	if m["default"].FiveHour == nil || m["work"].SevenDay == nil {
		t.Fatalf("map = %+v", m)
	}
	if _, ok := m["idle"]; ok {
		t.Fatal("an account with no file must be absent, not zero")
	}
}

func TestAccountsLoginStateNeverLeaksSecretValue(t *testing.T) {
	s, _, _ := acctServer(t)
	state := secretchain.Present
	var asked account.Account
	s.AccountTokenPresence = func(a account.Account) (secretchain.Presence, error) { asked = a; return state, nil }
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"work","provider":"claude","token_secret":"WORK_TOK"}`)
	get := func() map[string]any {
		rec := doJSON(t, s.handleAccounts, "GET", "/api/accounts", "")
		var list []map[string]any
		json.Unmarshal(rec.Body.Bytes(), &list)
		return list[1]
	}
	if v := get(); v["login_state"] != "token" || v["token_secret"] != "WORK_TOK" {
		t.Fatalf("view = %v", v)
	}
	if asked.Name != "work" || asked.TokenSecret != "WORK_TOK" {
		t.Fatalf("the state check got %+v, want the whole account (name decides the store fallback)", asked)
	}
	for st, want := range map[secretchain.Presence]string{secretchain.StoredLocked: "token_locked", secretchain.StoredUnavailable: "token_unavailable", secretchain.Absent: "token_missing"} {
		state = st
		if v := get(); v["login_state"] != want {
			t.Fatalf("state %v: login_state = %v, want %s", st, v["login_state"], want)
		}
	}
}

// An account with no token never asks the token check and falls through to the
// login file.
func TestAccountsNoTokenSkipsTokenState(t *testing.T) {
	s, _, _ := acctServer(t)
	s.AccountTokenPresence = func(account.Account) (secretchain.Presence, error) {
		t.Fatal("asked for an account with no token")
		return secretchain.Absent, nil
	}
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"work","provider":"claude"}`)
	rec := doJSON(t, s.handleAccounts, "GET", "/api/accounts", "")
	var list []map[string]any
	json.Unmarshal(rec.Body.Bytes(), &list)
	if list[1]["login_state"] != "unknown" {
		t.Fatalf("view = %v", list[1])
	}
}

func TestAccountDuplicateIs409AndUnknownIs404(t *testing.T) {
	s, _, _ := acctServer(t)
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"work","provider":"claude"}`)
	if rec := doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"work","provider":"claude"}`); rec.Code != 409 {
		t.Fatalf("duplicate = %d", rec.Code)
	}
	if rec := doJSON(t, s.handleAccount, "DELETE", "/api/accounts/ghost", ""); rec.Code != 404 {
		t.Fatalf("delete unknown = %d", rec.Code)
	}
	if rec := doJSON(t, s.handleAccount, "PUT", "/api/accounts/ghost", `{}`); rec.Code != 404 {
		t.Fatalf("update unknown = %d", rec.Code)
	}
}

// Review Focus 4: an account created while the server runs shows its quota in
// /api/meta (through the real routes, behind auth) with no restart.
func TestAccountsRoutesAreGuardedAndMetaSeesNewAccount(t *testing.T) {
	s, _, data := acctServer(t)
	s.AllowedHosts = []string{"example.com"}
	h := s.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/accounts", nil))
	if rec.Code == 200 {
		t.Fatal("/api/accounts must not be reachable without auth")
	}

	ck := issueCookie(t, s)
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(ck)
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req)
		return r
	}
	if m := metaGet(t, s); m["rate_limits"] != nil {
		t.Fatalf("no data yet, rate_limits must be absent: %v", m["rate_limits"])
	}
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"late","provider":"claude"}`)
	os.WriteFile(filepath.Join(data, "accounts", "late", "claude", account.RateLimitsName),
		[]byte(`{"updated_at":3,"five_hour":{"used_percentage":7,"resets_at":4}}`), 0o600)
	var meta struct {
		RL map[string]RateLimits `json:"rate_limits"`
	}
	json.Unmarshal(get("/api/meta").Body.Bytes(), &meta)
	if meta.RL["late"].FiveHour == nil || meta.RL["late"].FiveHour.UsedPercentage != 7 {
		t.Fatalf("meta = %+v", meta)
	}
	if r := get("/api/accounts"); r.Code != 200 {
		t.Fatalf("authed list = %d", r.Code)
	}
}

// token_saved_at is the time the saved token was stored, from the wired lookup; it is left out
// when there is none (no token, a token from a source that is not the store, nothing wired).
func TestAccountsTokenSavedAt(t *testing.T) {
	s, _, _ := acctServer(t)
	saved := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	s.AccountTokenPresence = func(account.Account) (secretchain.Presence, error) { return secretchain.Present, nil }
	var asked []string
	s.AccountTokenSaved = func(a account.Account) (time.Time, bool) {
		asked = append(asked, a.Name)
		return saved, a.Name == "work"
	}
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"work","provider":"claude","token_secret":"ACCT_WORK_TOKEN"}`)
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"env","provider":"claude","token_secret":"FROM_ENV"}`)
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"plain","provider":"claude"}`)
	rec := doJSON(t, s.handleAccounts, "GET", "/api/accounts", "")
	var list []map[string]any
	json.Unmarshal(rec.Body.Bytes(), &list)
	by := map[string]map[string]any{}
	for _, v := range list {
		by[v["name"].(string)] = v
	}
	if got := by["work"]["token_saved_at"]; got != "2026-12-03T09:30:00Z" {
		t.Errorf("work token_saved_at = %v", got)
	}
	if _, has := by["env"]["token_saved_at"]; has {
		t.Error("a token from another source carries a saved time")
	}
	if _, has := by["plain"]["token_saved_at"]; has {
		t.Error("an account with no token carries a saved time")
	}
	if slices.Contains(asked, "plain") || slices.Contains(asked, "default") {
		t.Errorf("asked for an account with no token: %v", asked)
	}
	// Nothing wired (a daemon without the lookup): no key, no panic.
	s.AccountTokenSaved = nil
	rec = doJSON(t, s.handleAccounts, "GET", "/api/accounts", "")
	if strings.Contains(rec.Body.String(), "token_saved_at") {
		t.Errorf("unwired lookup: %s", rec.Body)
	}
}

// Library slice 2 (B5, R17): the default account has a tick like every other
// account. GET shows it (ON with no stored tick); PUT /api/accounts/default
// takes inherit_personal and nothing else, and never writes a "default" row
// into accounts.json.
func TestAccountDefaultTick(t *testing.T) {
	s, _, data := acctServer(t)
	defaultRow := func() map[string]any {
		t.Helper()
		rec := doJSON(t, s.handleAccounts, "GET", "/api/accounts", "")
		var list []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) == 0 || list[0]["name"] != "default" {
			t.Fatalf("list = %s", rec.Body)
		}
		return list[0]
	}
	if row := defaultRow(); row["inherit_personal"] != true || row["default"] != true {
		t.Fatalf("default row = %v, want the tick on", row)
	}
	for _, body := range []string{
		`{}`,
		`{"token_secret":"X"}`,
		`{"inherit_personal":false,"token_secret":""}`,
		`{"inherit_personal":"no"}`,
		`{"inherit_personal":false,"provider":"codex"}`,
	} {
		if rec := doJSON(t, s.handleAccount, "PUT", "/api/accounts/default", body); rec.Code != 400 {
			t.Fatalf("PUT default %s: %d %s, want 400", body, rec.Code, rec.Body)
		}
	}
	if row := defaultRow(); row["inherit_personal"] != true {
		t.Fatalf("a refused PUT changed the tick: %v", row)
	}
	rec := doJSON(t, s.handleAccount, "PUT", "/api/accounts/default", `{"inherit_personal":false}`)
	if rec.Code != 200 {
		t.Fatalf("PUT default: %d %s", rec.Code, rec.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["name"] != "default" || got["default"] != true || got["inherit_personal"] != nil {
		t.Fatalf("PUT default reply = %s", rec.Body)
	}
	if row := defaultRow(); row["inherit_personal"] != nil {
		t.Fatalf("default row = %v, want the tick off", row)
	}
	if _, err := os.Stat(filepath.Join(data, account.DefaultAccountFile)); err != nil {
		t.Fatalf("the tick was not stored: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(data, "accounts.json")); err == nil && strings.Contains(string(b), `"default"`) {
		t.Fatalf("accounts.json holds a default row: %s", b)
	}
	if rec := doJSON(t, s.handleAccount, "PUT", "/api/accounts/default", `{"inherit_personal":true}`); rec.Code != 200 {
		t.Fatalf("PUT default on: %d %s", rec.Code, rec.Body)
	}
	if row := defaultRow(); row["inherit_personal"] != true {
		t.Fatalf("default row = %v, want the tick on again", row)
	}
	if rec := doJSON(t, s.handleAccount, "DELETE", "/api/accounts/default", ""); rec.Code == 200 {
		t.Fatal("the default account was deleted")
	}
}

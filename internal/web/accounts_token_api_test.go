package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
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
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/secretchain"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/session"
)

const defTokenPath = "/api/accounts/default/token"

// defTokenValue is what the tests paste: a marker, not a token shape.
const defTokenValue = "pasted-value-marker"

type defTokenFixture struct {
	s     *Server
	st    *secretstore.Store
	audit *fakeSecretAudit
	rec   *fakeCredRec
	data  string
}

// newDefTokenFixture runs the route over the real account store, credential
// manager and encrypted store. base is the config.json the manager reads.
func newDefTokenFixture(t *testing.T, base config.Config) *defTokenFixture {
	t.Helper()
	s, _, data := acctServer(t)
	f := &defTokenFixture{s: s, audit: &fakeSecretAudit{}, rec: &fakeCredRec{}, data: data}
	f.st = secretstore.Open(data, secretstore.NewFakeKeeper(false), f.audit)
	if err := f.st.Init(nil, "web"); err != nil {
		t.Fatal(err)
	}
	s.Creds = NewCredentialManager(base, credfile.File{}, data, s.Profiles, f.st, f.rec, &fakeChecker{},
		func(config.Config) {}, AccountsOf(s.Accounts))
	return f
}

// req is the request of the page's own signed-in browser.
func (f *defTokenFixture) req(method, body string) *httptest.ResponseRecorder {
	return do(f.s.handleAccount, storeReq(method, defTokenPath, body, "http://"+host, credCookie))
}

func (f *defTokenFixture) put(value string) *httptest.ResponseRecorder {
	return f.req(http.MethodPut, `{"value":"`+value+`"}`)
}

// pointer is what the launcher reads: default's token through the store.
func (f *defTokenFixture) pointer(t *testing.T) string {
	t.Helper()
	r, err := f.s.Accounts.Resolve(account.Default)
	if err != nil {
		t.Fatal(err)
	}
	return r.TokenSecret
}

func (f *defTokenFixture) value(id string) string {
	v, err := f.st.Get(id)
	if err != nil {
		return ""
	}
	return string(v)
}

// blockPointerWrites makes every write of personal-account.json fail.
func (f *defTokenFixture) blockPointerWrites(t *testing.T) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(f.data, account.PersonalFile+".tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultTokenSaveReplaceRemove(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	id := account.TokenID(account.Default)
	if w := f.put(defTokenValue); w.Code != 204 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if f.pointer(t) != id || f.value(id) != defTokenValue {
		t.Fatalf("after save: pointer %q", f.pointer(t))
	}
	if w := f.put("second-marker"); w.Code != 204 || f.value(id) != "second-marker" || f.pointer(t) != id {
		t.Fatalf("replace: %d %s", w.Code, w.Body)
	}
	if w := f.req(http.MethodDelete, ""); w.Code != 204 {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if f.pointer(t) != "" || f.value(id) != "" {
		t.Fatalf("after remove: pointer %q, value still there: %v", f.pointer(t), f.value(id) != "")
	}
	if w := f.req(http.MethodDelete, ""); w.Code != 404 || !strings.Contains(w.Body.String(), "no such value in the store") {
		t.Fatalf("remove with no token: %d %s", w.Code, w.Body)
	}
}

// The route takes the page's own browser session only, with the stored-value
// routes' checks and error texts.
func TestDefaultTokenRefusals(t *testing.T) {
	same := "http://" + host
	body := `{"value":"` + defTokenValue + `"}`
	for _, c := range []struct {
		name, method, body, origin string
		kind                       credKind
		code                       int
		msg                        string
	}{
		{"bearer put", "PUT", body, same, credBearer, 403, "changing values in the store needs this page's signed-in browser session"},
		{"bearer delete", "DELETE", "", same, credBearer, 403, "signed-in browser session"},
		{"no origin", "PUT", body, "", credCookie, 403, ""},
		{"cross origin", "DELETE", "", "http://evil.example", credCookie, 403, ""},
		{"get", "GET", "", same, credCookie, 405, ""},
		{"post", "POST", body, same, credCookie, 405, ""},
		{"no value", "PUT", `{}`, same, credCookie, 400, "the value is empty"},
		{"empty value", "PUT", `{"value":""}`, same, credCookie, 400, "the value is empty"},
		{"unknown member", "PUT", `{"value":"x","id":"OTHER"}`, same, credCookie, 400, ""},
		{"too large", "PUT", `{"value":"` + strings.Repeat("a", secretstore.MaxValueBytes+1) + `"}`, same, credCookie, 413, ""},
	} {
		f := newDefTokenFixture(t, config.Config{})
		w := do(f.s.handleAccount, storeReq(c.method, defTokenPath, c.body, c.origin, c.kind))
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.msg) {
			t.Errorf("%s: %d %s, want %d %q", c.name, w.Code, w.Body, c.code, c.msg)
		}
		if f.pointer(t) != "" || f.value(account.TokenID(account.Default)) != "" {
			t.Errorf("%s: a refused request changed the token", c.name)
		}
	}
}

func TestDefaultTokenNoStore(t *testing.T) {
	s, _, data := acctServer(t)
	st := secretstore.Open(data, secretstore.NewFakeKeeper(false), nil) // never initialised
	s.Creds = NewCredentialManager(config.Config{}, credfile.File{}, data, s.Profiles, st, &fakeCredRec{}, &fakeChecker{},
		func(config.Config) {}, AccountsOf(s.Accounts))
	w := do(s.handleAccount, storeReq("PUT", defTokenPath, `{"value":"`+defTokenValue+`"}`, "http://"+host, credCookie))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "store_missing") || s.Accounts.Personal().TokenSecret != "" {
		t.Fatalf("no store: %d %s", w.Code, w.Body)
	}
	s.Creds = nil
	w = do(s.handleAccount, storeReq("PUT", defTokenPath, `{"value":"x"}`, "http://"+host, credCookie))
	if w.Code != 404 {
		t.Fatalf("no credential manager: %d", w.Code)
	}
}

// A removal that is refused leaves default on its token.
func TestDefaultTokenRemoveRefusedRestoresPointer(t *testing.T) {
	id := account.TokenID(account.Default)
	f := newDefTokenFixture(t, config.Config{StaticTokens: []config.StaticToken{
		{Name: "uses-it", Env: []string{"OTHER_TOKEN"}, Value: config.KeyRef{Type: "store", ID: id}}}})
	if w := f.put(defTokenValue); w.Code != 204 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	w := f.req(http.MethodDelete, "")
	if w.Code != 409 || !strings.Contains(w.Body.String(), "in_use") {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if f.pointer(t) != id || f.value(id) != defTokenValue {
		t.Fatalf("pointer %q after a refused removal", f.pointer(t))
	}
}

// A pointer at a value that is already gone can still be removed.
func TestDefaultTokenRemoveMissingValue(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	if _, err := f.s.Accounts.SetDefaultToken(account.TokenID(account.Default)); err != nil {
		t.Fatal(err)
	}
	if w := f.req(http.MethodDelete, ""); w.Code != 204 || f.pointer(t) != "" {
		t.Fatalf("remove: %d %s pointer %q", w.Code, w.Body, f.pointer(t))
	}
}

// The value is saved, the pointer is not: say so, and keep the value.
func TestDefaultTokenPointerWriteFails(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	id := account.TokenID(account.Default)
	if err := f.st.Set(id, []byte("earlier-marker"), "web"); err != nil {
		t.Fatal(err)
	}
	f.blockPointerWrites(t)
	w := f.put(defTokenValue)
	if w.Code != 500 || !strings.Contains(w.Body.String(), "saved in the store") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f.pointer(t) != "" || f.value(id) != defTokenValue {
		t.Fatalf("pointer %q, value kept: %v", f.pointer(t), f.value(id) != "")
	}
}

// A replace needs no pointer write, so it cannot half fail.
func TestDefaultTokenReplaceWritesNoPointer(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	if w := f.put(defTokenValue); w.Code != 204 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	f.blockPointerWrites(t)
	if w := f.put("second-marker"); w.Code != 204 {
		t.Fatalf("replace: %d %s", w.Code, w.Body)
	}
	if w := f.req(http.MethodDelete, ""); w.Code != 500 || f.value(account.TokenID(account.Default)) != "second-marker" {
		t.Fatalf("a removal that cannot clear the pointer: %d %s", w.Code, w.Body)
	}
}

// On a combined install the route works on the value default points at.
func TestDefaultTokenCombined(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	boxID := account.TokenID(account.BoxAccount)
	if _, err := f.s.Accounts.Create(account.Account{Name: account.BoxAccount, Provider: account.ProviderClaude, TokenSecret: boxID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Accounts.RecordCombined(boxID); err != nil {
		t.Fatal(err)
	}
	if w := f.put(defTokenValue); w.Code != 204 || f.pointer(t) != boxID || f.value(boxID) != defTokenValue {
		t.Fatalf("replace: %d %s pointer %q", w.Code, w.Body, f.pointer(t))
	}
	if w := f.req(http.MethodDelete, ""); w.Code != 204 || f.pointer(t) != "" || f.value(boxID) != "" {
		t.Fatalf("remove: %d %s pointer %q", w.Code, w.Body, f.pointer(t))
	}
}

// Saving and removing forget what boxes reported on the old token.
func TestDefaultTokenRouteForgetsPool(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	now := time.Now().Unix()
	f.s.BoxFiles = boxFilesOf(session.BoxFile{Box: "box-a", Account: account.Default, AccountToken: true,
		Data: boxRL(now-30, 70, 70, now+3600)})
	shown := func() bool { _, ok := f.s.rateLimitsByAccount()[account.Default]; return ok }
	if w := f.put(defTokenValue); w.Code != 204 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if shown() {
		t.Fatal("a reading from before the save is still shown")
	}
	resetRateLimitsMemory()
	if !shown() {
		t.Fatal("setup: the box reading does not show")
	}
	if w := f.req(http.MethodDelete, ""); w.Code != 204 {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if shown() {
		t.Fatal("a reading of the removed token is still shown")
	}
}

// The pasted value reaches the store and nowhere else.
func TestDefaultTokenValueNotLoggedOrAudited(t *testing.T) {
	logs := &bytes.Buffer{}
	prev := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	id := account.TokenID(account.Default)
	f := newDefTokenFixture(t, config.Config{StaticTokens: []config.StaticToken{
		{Name: "uses-it", Env: []string{"OTHER_TOKEN"}, Value: config.KeyRef{Type: "store", ID: id}}}})
	var answers []string
	keep := func(w *httptest.ResponseRecorder) { answers = append(answers, fmt.Sprint(w.Code, w.Body, w.Header())) }
	keep(f.put(defTokenValue))
	keep(f.put(defTokenValue))
	keep(f.req(http.MethodDelete, "")) // refused: in use
	keep(f.req(http.MethodPut, `{"value":"`+defTokenValue+`","extra":1}`))
	if _, err := f.s.Accounts.SetDefaultToken(""); err != nil {
		t.Fatal(err)
	}
	f.blockPointerWrites(t)
	keep(f.put(defTokenValue)) // pointer write fails
	keep(do(f.s.handleAccounts, storeReq("GET", "/api/accounts", "", "", credCookie)))
	if len(f.audit.events) == 0 {
		t.Fatal("setup: no store audit events")
	}
	for what, got := range map[string]string{
		"log": logs.String(), "store audit": fmt.Sprintf("%+v", f.audit.events),
		"credential audit": fmt.Sprintf("%+v", f.rec.events), "answers": strings.Join(answers, "\n"),
	} {
		if strings.Contains(got, defTokenValue) {
			t.Errorf("the value is in the %s", what)
		}
	}
}

// The audit rows are the stored-value routes' own.
func TestDefaultTokenAuditMatchesStoredValue(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	actions := func() (out []string) {
		for _, e := range f.audit.events {
			out = append(out, e.Action+"/"+e.Actor)
		}
		f.audit.events = nil
		return out
	}
	actions()
	f.put(defTokenValue)
	f.req(http.MethodDelete, "")
	got := actions()
	do(f.s.handleStoreValue, storeReq("PUT", storeValuesPath+"ACCT_WORK_TOKEN", `{"value":"x"}`, "http://"+host, credCookie))
	do(f.s.handleStoreValue, storeReq("DELETE", storeValuesPath+"ACCT_WORK_TOKEN", "", "http://"+host, credCookie))
	if want := actions(); len(want) == 0 || !slices.Equal(got, want) {
		t.Fatalf("audit = %v, want the stored-value routes' %v", got, want)
	}
}

func TestAccountsViewHostLogin(t *testing.T) {
	s, _, _ := acctServer(t)
	s.AccountTokenPresence = func(account.Account) (secretchain.Presence, error) { return secretchain.Present, nil }
	answer, asked := launcher.HostLoginEnded, 0
	var wait time.Duration
	s.HostLogin = func(ctx context.Context) launcher.HostLogin {
		asked++
		if d, ok := ctx.Deadline(); ok {
			wait = time.Until(d)
		}
		return answer
	}
	doJSON(t, s.handleAccounts, "POST", "/api/accounts", `{"name":"work","provider":"claude","token_secret":"ACCT_WORK_TOKEN"}`)
	rows := func() []map[string]any {
		rec := doJSON(t, s.handleAccounts, "GET", "/api/accounts", "")
		var list []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		return list
	}

	list := rows()
	if _, ok := list[0]["host_login"]; ok || asked != 0 {
		t.Fatalf("default without a token: %v, asked %d times", list[0], asked)
	}
	if _, err := s.Accounts.SetDefaultToken(account.TokenID(account.Default)); err != nil {
		t.Fatal(err)
	}
	for _, a := range []launcher.HostLogin{launcher.HostLoginEnded, launcher.HostLoginUsable, launcher.HostLoginUnknown} {
		answer = a
		list = rows()
		if list[0]["host_login"] != string(a) || list[0]["login_state"] != "token" {
			t.Fatalf("default = %v, want host_login %s", list[0], a)
		}
		if _, ok := list[1]["host_login"]; ok {
			t.Fatalf("a named account has host_login: %v", list[1])
		}
	}
	if wait <= 0 || wait > time.Second {
		t.Fatalf("the check was given %v, want a short deadline", wait)
	}

	// A check still running: the page gets its answer anyway.
	s.HostLogin = func(ctx context.Context) launcher.HostLogin {
		select {
		case <-ctx.Done():
			return launcher.HostLoginUnknown
		case <-time.After(10 * time.Second):
			return launcher.HostLoginUsable
		}
	}
	if list = rows(); list[0]["host_login"] != "unknown" {
		t.Fatalf("slow check: %v", list[0])
	}

	s.HostLogin = nil
	if _, ok := rows()[0]["host_login"]; ok {
		t.Fatal("no check wired: host_login must be left out")
	}
}

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/broker"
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

// claim rebuilds the credential manager over base, so definitions made there
// read store values from now on.
func (f *defTokenFixture) claim(base config.Config) {
	f.s.Creds = NewCredentialManager(base, credfile.File{}, f.data, f.s.Profiles, f.st, f.rec, &fakeChecker{},
		func(config.Config) {}, AccountsOf(f.s.Accounts))
}

// staticTokenOn is a config whose one static token reads the store value id.
func staticTokenOn(id string) config.Config {
	return config.Config{StaticTokens: []config.StaticToken{
		{Name: "uses-it", Env: []string{"OTHER_TOKEN"}, Value: config.KeyRef{Type: "store", ID: id}}}}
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
	f := newDefTokenFixture(t, config.Config{})
	if w := f.put(defTokenValue); w.Code != 204 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	f.claim(staticTokenOn(id))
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
	f := newDefTokenFixture(t, config.Config{})
	var answers []string
	keep := func(w *httptest.ResponseRecorder) { answers = append(answers, fmt.Sprint(w.Code, w.Body, w.Header())) }
	keep(f.put(defTokenValue))
	keep(f.put(defTokenValue))
	f.claim(staticTokenOn(id))
	keep(f.req(http.MethodDelete, "")) // refused: in use
	keep(f.put(defTokenValue))         // refused: in use
	f.claim(config.Config{})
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
	s.HostLogin = func(ctx context.Context) (launcher.HostLogin, bool) {
		asked++
		if d, ok := ctx.Deadline(); ok {
			wait = time.Until(d)
		}
		return answer, false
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
		if _, ok := list[0]["host_login_checking"]; ok {
			t.Fatalf("no check runs, yet the row says so: %v", list[0])
		}
		if _, ok := list[1]["host_login"]; ok {
			t.Fatalf("a named account has host_login: %v", list[1])
		}
	}
	if hostLoginWait != 300*time.Millisecond || wait > hostLoginWait || wait < hostLoginWait-100*time.Millisecond {
		t.Fatalf("hostLoginWait = %v, the check was given %v; want 300ms", hostLoginWait, wait)
	}

	// A check still running: the list does not wait for it, gives the last answer
	// and says that a check runs.
	s.HostLogin = func(ctx context.Context) (launcher.HostLogin, bool) {
		select {
		case <-ctx.Done():
			return launcher.HostLoginEnded, true
		case <-time.After(10 * time.Second):
			return launcher.HostLoginUsable, false
		}
	}
	if list = rows(); list[0]["host_login"] != "ended" || list[0]["host_login_checking"] != true {
		t.Fatalf("slow check: %v", list[0])
	}

	s.HostLogin = nil
	if _, ok := rows()[0]["host_login"]; ok {
		t.Fatal("no check wired: host_login must be left out")
	}
}

// Saving default's token over a value something else reads would hand the
// Claude token to that entry's host, so every save asks who reads the id.
func TestDefaultTokenPutRefusedWhileOthersReadTheID(t *testing.T) {
	id := account.TokenID(account.Default)
	for name, c := range map[string]struct {
		claim func(t *testing.T, f *defTokenFixture)
		by    string
	}{
		"static token": {func(_ *testing.T, f *defTokenFixture) { f.claim(staticTokenOn(id)) }, "static_tokens/uses-it"},
		"other letter case": {func(_ *testing.T, f *defTokenFixture) {
			f.claim(staticTokenOn(strings.ToLower(id)))
		}, "static_tokens/uses-it"},
		"github app": {func(_ *testing.T, f *defTokenFixture) {
			f.claim(config.Config{GitHubApps: []config.GitHubApp{{Name: "gh", PrivateKey: config.KeyRef{Type: "store", ID: id}}}})
		}, "github_apps/gh"},
		"profile secret": {func(t *testing.T, f *defTokenFixture) {
			if err := f.s.Profiles.Save(config.AgentConfig{Name: "p", Bin: "claude", Secrets: []string{id}}); err != nil {
				t.Fatal(err)
			}
		}, "agents/p.secrets"},
		"named account": {func(t *testing.T, f *defTokenFixture) {
			if _, err := f.s.Accounts.Create(account.Account{Name: "work", Provider: account.ProviderClaude, TokenSecret: id}); err != nil {
				t.Fatal(err)
			}
		}, "accounts/work.token_secret"},
	} {
		for _, when := range []string{"first save", "replace"} {
			t.Run(name+"/"+when, func(t *testing.T) {
				f := newDefTokenFixture(t, config.Config{})
				pointer := ""
				if err := f.st.Set(id, []byte("theirs-marker"), "web"); err != nil {
					t.Fatal(err)
				}
				if when == "replace" {
					pointer = id
					if _, err := f.s.Accounts.SetDefaultToken(id); err != nil {
						t.Fatal(err)
					}
				}
				c.claim(t, f)
				w := f.put(defTokenValue)
				if w.Code != 409 || !strings.Contains(w.Body.String(), "in_use") || !strings.Contains(w.Body.String(), c.by) {
					t.Fatalf("%d %s, want 409 naming %s", w.Code, w.Body, c.by)
				}
				if strings.Contains(w.Body.String(), "accounts/default") {
					t.Fatalf("default's own claim is named: %s", w.Body)
				}
				if f.pointer(t) != pointer || f.value(id) != "theirs-marker" {
					t.Fatalf("pointer %q, value unchanged: %v", f.pointer(t), f.value(id) == "theirs-marker")
				}
			})
		}
	}
}

// The check is on the id default's token really goes to: on a combined install
// that is claude-box's, whose own hidden row is not somebody else.
func TestDefaultTokenPutCombinedClaims(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	boxID := account.TokenID(account.BoxAccount)
	if _, err := f.s.Accounts.Create(account.Account{Name: account.BoxAccount, Provider: account.ProviderClaude, TokenSecret: boxID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Accounts.RecordCombined(boxID); err != nil {
		t.Fatal(err)
	}
	if w := f.put(defTokenValue); w.Code != 204 {
		t.Fatalf("own claim only: %d %s", w.Code, w.Body)
	}
	f.claim(staticTokenOn(boxID))
	if w := f.put("second-marker"); w.Code != 409 || f.value(boxID) != defTokenValue {
		t.Fatalf("claimed by a static token: %d %s", w.Code, w.Body)
	}
	// Another id read by something else is none of this save's business.
	f.claim(staticTokenOn("OTHER_ID"))
	if w := f.put("second-marker"); w.Code != 204 || f.value(boxID) != "second-marker" {
		t.Fatalf("replace beside an unrelated entry: %d %s", w.Code, w.Body)
	}
}

// stuckValues cannot remove a value, and runs then first, so a test can break
// the pointer file between the two writes of a removal.
type stuckValues struct {
	CredValues
	then func()
}

func (v stuckValues) Remove(string, string) error {
	v.then()
	return errors.New("no removal today")
}

// The value stays and the pointer cannot come back: the answer says exactly
// that, and the boxes' readings of a token default no longer uses are dropped.
func TestDefaultTokenRemoveAndRestoreBothFail(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	id := account.TokenID(account.Default)
	if w := f.put(defTokenValue); w.Code != 204 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	now := time.Now().Unix()
	f.s.BoxFiles = boxFilesOf(session.BoxFile{Box: "box-a", Account: account.Default, AccountToken: true,
		Data: boxRL(now-30, 70, 70, now+3600)})
	f.s.Creds = NewCredentialManager(config.Config{}, credfile.File{}, f.data, f.s.Profiles,
		stuckValues{CredValues: f.st, then: func() { f.blockPointerWrites(t) }}, f.rec, &fakeChecker{},
		func(config.Config) {}, AccountsOf(f.s.Accounts))

	w := f.req(http.MethodDelete, "")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "still in the store, but the default account no longer uses it") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f.pointer(t) != "" || f.value(id) != defTokenValue {
		t.Fatalf("pointer %q, value kept: %v: the answer is wrong", f.pointer(t), f.value(id) == defTokenValue)
	}
	if _, ok := f.s.rateLimitsByAccount()[account.Default]; ok {
		t.Fatal("a reading of the unused token is still shown")
	}
}

// Saves and removals at once leave a pointer and a value that agree.
func TestDefaultTokenConcurrentPutDelete(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	id := account.TokenID(account.Default)
	for round := range 20 {
		if w := f.put(defTokenValue); w.Code != 204 {
			t.Fatalf("round %d save: %d %s", round, w.Code, w.Body)
		}
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w, want := (*httptest.ResponseRecorder)(nil), []int{204}
				if i%2 == 0 {
					w = f.put(defTokenValue)
				} else {
					w, want = f.req(http.MethodDelete, ""), []int{204, 404}
				}
				if !slices.Contains(want, w.Code) {
					t.Errorf("round %d: %d %s", round, w.Code, w.Body)
				}
			}()
		}
		wg.Wait()
		switch p, v := f.pointer(t), f.value(id); {
		case p == "" && v == "", p == id && v == defTokenValue:
		default:
			t.Fatalf("round %d: pointer %q, value present: %v", round, p, v != "")
		}
	}
}

func TestUseOwnLoginAgain(t *testing.T) {
	s, _, _ := acctServer(t)
	rec := &credRows{}
	s.CredAudit = rec
	post := func() int { return doJSON(t, s.handleAccount, "POST", "/api/accounts/default/use-own-login", "").Code }
	if code := post(); code != 204 || len(rec.got) != 0 {
		t.Fatalf("nothing set aside: %d, rows %+v", code, rec.got)
	}
	if _, err := s.Accounts.SetDefaultToken(account.TokenID(account.Default)); err != nil {
		t.Fatal(err)
	}
	s.HostLogin = func(context.Context) (launcher.HostLogin, bool) { return launcher.HostLoginUsable, false }
	setAside := func() bool {
		var got []accountView
		if err := json.Unmarshal(doJSON(t, s.handleAccounts, "GET", "/api/accounts", "").Body.Bytes(), &got); err != nil || len(got) == 0 {
			t.Fatalf("%v, %+v", err, got)
		}
		return got[0].HostLoginSetAside
	}
	if setAside() {
		t.Fatal("listed as set aside before it was")
	}
	if err := s.Accounts.SetLoginAside("how", "m"); err != nil {
		t.Fatal(err)
	}
	if !setAside() {
		t.Fatal("not listed as set aside")
	}
	rec.err = errors.New("audit down")
	if code := post(); code != 503 || s.Accounts.Personal().LoginAside["how"] != "m" {
		t.Fatalf("no audit: %d, marks %v", code, s.Accounts.Personal().LoginAside)
	}
	rec.err = nil
	if code := post(); code != 204 || len(s.Accounts.Personal().LoginAside) != 0 || s.Accounts.Personal().TokenSecret == "" {
		t.Fatalf("%d, %+v", code, s.Accounts.Personal())
	}
	if len(rec.got) != 1 || rec.got[0].Action != "login_taken_back" || rec.got[0].Kind != "account" || rec.got[0].Name != "default" {
		t.Fatalf("rows %+v", rec.got)
	}
	if code := doJSON(t, s.handleAccount, "GET", "/api/accounts/default/use-own-login", "").Code; code != 405 {
		t.Fatalf("GET: %d", code)
	}
}

// Removing the token ends "set aside" too, and that is recorded; a removal that
// was refused leaves both as they were.
func TestDefaultTokenRemoveEndsLoginAside(t *testing.T) {
	f := newDefTokenFixture(t, config.Config{})
	rec := &credRows{}
	f.s.CredAudit = rec
	f.put(defTokenValue)
	if err := f.s.Accounts.SetLoginAside("how", "m"); err != nil {
		t.Fatal(err)
	}
	f.claim(staticTokenOn(account.TokenID(account.Default)))
	if code := f.req(http.MethodDelete, "").Code; code == 204 || f.s.Accounts.Personal().LoginAside["how"] != "m" || len(rec.got) != 0 {
		t.Fatalf("refused: %d, marks %v, rows %+v", code, f.s.Accounts.Personal().LoginAside, rec.got)
	}
	f.claim(config.Config{})
	if code := f.req(http.MethodDelete, "").Code; code != 204 || len(f.s.Accounts.Personal().LoginAside) != 0 {
		t.Fatalf("%d, marks %v", code, f.s.Accounts.Personal().LoginAside)
	}
	if want := (broker.CredEvent{Action: "login_taken_back", Kind: "account", Name: "default", Actor: "web", Detail: "token removed"}); len(rec.got) != 1 || rec.got[0] != want {
		t.Fatalf("rows %+v, want %+v", rec.got, want)
	}
	f.put(defTokenValue)
	if f.req(http.MethodDelete, ""); len(rec.got) != 1 {
		t.Fatalf("nothing was set aside, rows %+v", rec.got)
	}
}

// credRows keeps the audit rows, or refuses them.
type credRows struct {
	got []broker.CredEvent
	err error
}

func (c *credRows) RecordCred(e broker.CredEvent) error {
	if c.err != nil {
		return c.err
	}
	c.got = append(c.got, e)
	return nil
}

package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/credtemplates"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/tokendetect"
)

const (
	pathTokens = "/api/credentials/tokens"
	pathApps   = "/api/credentials/github-apps"
	pathValues = "/api/store/values/"
)

type tokenRoutes struct {
	srv   *Server
	fx    *credFixture
	store *fakeSecretStore
}

func newTokenRoutes(t *testing.T) *tokenRoutes {
	t.Helper()
	fx := newCredFixture(t, config.Config{}, nil)
	st := &fakeSecretStore{
		st:   secretstore.Status{Initialized: true, Locked: true, Platform: "linux", PassphraseMode: true},
		pass: "correct horse battery",
	}
	return &tokenRoutes{srv: &Server{Creds: fx.cm, CredAudit: fx.rec, Store: st, StoreUnlockTTL: 48 * time.Hour}, fx: fx, store: st}
}

func (a *tokenRoutes) handler(path string) http.HandlerFunc {
	switch {
	case path == "/api/credentials/templates":
		return a.srv.handleCredTemplates
	case strings.HasPrefix(path, pathTokens):
		return a.srv.handleCredTokens
	case strings.HasPrefix(path, pathApps):
		return a.srv.handleCredGitHubApps
	case strings.HasPrefix(path, pathValues):
		return a.srv.handleStoreValue
	case path == "/api/store/init":
		return a.srv.handleStoreInit
	}
	panic("no handler for " + path)
}

func (a *tokenRoutes) do(method, path, body string) *httptest.ResponseRecorder {
	return do(a.handler(path), storeReq(method, path, body, credOrigin, credCookie))
}

func (a *tokenRoutes) call(method, path, body string) (int, map[string]any, string) {
	w := a.do(method, path, body)
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m, w.Body.String()
}

func jsonBody(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func fromTpl(template, name string, fields map[string]string, values ...string) string {
	b, _ := json.Marshal(map[string]any{"template": template, "name": name, "fields": fields, "values": values})
	return string(b)
}

func TestTemplatesRoute(t *testing.T) {
	a := newTokenRoutes(t)
	code, m, _ := a.call("GET", "/api/credentials/templates", "")
	if code != 200 {
		t.Fatalf("got %d", code)
	}
	ts, _ := m["templates"].([]any)
	if len(ts) != len(credtemplates.All()) {
		t.Fatalf("templates: %v", m)
	}
	w := do(a.srv.handleCredTemplates, storeReq("GET", "/api/credentials/templates", "", "", credBearer))
	if w.Code != 403 {
		t.Fatalf("bearer: %d", w.Code)
	}
	if w := a.do("POST", "/api/credentials/templates", "{}"); w.Code != 405 {
		t.Fatalf("POST: %d", w.Code)
	}
}

func TestFromTemplateStoresValue(t *testing.T) {
	a := newTokenRoutes(t)
	const secret = "sntrys_VERY-SECRET-0123456789"
	code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "sen", map[string]string{"region": "eu"}, secret))
	if code != 201 {
		t.Fatalf("got %d %s", code, raw)
	}
	if strings.Contains(raw, secret) {
		t.Fatalf("response carries the value: %s", raw)
	}
	if string(a.fx.vals.m["sen"]) != secret {
		t.Fatalf("store: %v", a.fx.vals.m)
	}
	got := a.fx.file(t).StaticTokens
	if len(got) != 1 || got[0].Template != "sentry" || got[0].Value != (config.KeyRef{Type: "store", ID: "sen"}) {
		t.Fatalf("entry: %+v", got)
	}
	if strings.Contains(a.fx.fileBytes(t), secret) {
		t.Fatal("the credentials file carries the value")
	}
	for _, e := range a.fx.rec.events {
		if strings.Contains(e.Detail, secret) || strings.Contains(e.Name, secret) {
			t.Fatalf("audit carries the value: %+v", e)
		}
	}
}

func TestFromTemplateDatadogTwoValuesFitTheCap(t *testing.T) {
	a := newTokenRoutes(t)
	big := strings.Repeat("k", secretstore.MaxValueBytes)
	body := fromTpl("datadog", "dd", map[string]string{"site": "datadoghq.com"}, big, big)
	if len(body) > credValueBodyMax {
		t.Fatalf("two max values need %d bytes, cap is %d", len(body), credValueBodyMax)
	}
	code, m, raw := a.call("POST", pathTokens+"/from-template", body)
	if code != 201 || len(a.fx.vals.m["dd-api"]) != secretstore.MaxValueBytes || len(a.fx.vals.m["dd-app"]) != secretstore.MaxValueBytes {
		t.Fatalf("got %d %.200s", code, raw)
	}
	if names, _ := m["names"].([]any); len(names) != 2 {
		t.Fatalf("names: %v", m)
	}
}

func TestFromTemplateValueCount(t *testing.T) {
	a := newTokenRoutes(t)
	for _, body := range []string{
		fromTpl("datadog", "dd", map[string]string{"site": "datadoghq.com"}, "only-one"),
		fromTpl("datadog", "dd", map[string]string{"site": "datadoghq.com"}, "a", "b", "c"),
		fromTpl("sentry", "s", map[string]string{"region": "us"}),
	} {
		if code, _, raw := a.call("POST", pathTokens+"/from-template", body); code != 400 {
			t.Errorf("got %d %s", code, raw)
		}
	}
	if len(a.fx.vals.m) != 0 || a.fx.fileBytes(t) != "" {
		t.Fatalf("something was written: %v", a.fx.vals.m)
	}
}

func TestEmptyValue400NoEntry(t *testing.T) {
	a := newTokenRoutes(t)
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "s", map[string]string{"region": "us"}, "")); code != 400 {
		t.Fatalf("from-template: %d %s", code, raw)
	}
	// Datadog: the first value is fine, the second is empty: nothing is written.
	if code, _, _ := a.call("POST", pathTokens+"/from-template", fromTpl("datadog", "d", map[string]string{"site": "datadoghq.com"}, "k", "")); code != 400 {
		t.Fatalf("datadog: %d", code)
	}
	adv := jsonBody(t, map[string]any{"entry": tok("a", "A_TOKEN"), "value": ""})
	if code, _, _ := a.call("POST", pathTokens, adv); code != 400 {
		t.Fatalf("advanced: %d", code)
	}
	if len(a.fx.vals.m) != 0 || a.fx.fileBytes(t) != "" || len(a.fx.rec.events) != 0 {
		t.Fatalf("something was written: %v", a.fx.vals.m)
	}
}

func TestValue64KiBOK(t *testing.T) {
	a := newTokenRoutes(t)
	v := strings.Repeat("a", secretstore.MaxValueBytes)
	code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("github-pat", "gh", nil, v))
	if code != 201 || len(a.fx.vals.m["gh"]) != secretstore.MaxValueBytes {
		t.Fatalf("got %d %.200s", code, raw)
	}
}

func TestValueOver64KiB413NoOrphan(t *testing.T) {
	a := newTokenRoutes(t)
	v := strings.Repeat("a", secretstore.MaxValueBytes+1)
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("github-pat", "gh", nil, v)); code != 413 {
		t.Fatalf("from-template: %d %.200s", code, raw)
	}
	adv := jsonBody(t, map[string]any{"entry": tok("a", "A_TOKEN"), "value": v})
	if code, _, _ := a.call("POST", pathTokens, adv); code != 413 {
		t.Fatalf("advanced: %d", code)
	}
	if code, _, _ := a.call("PUT", pathValues+"x", jsonBody(t, map[string]any{"value": v})); code != 413 {
		t.Fatalf("value: %d", code)
	}
	// Datadog: a good first value and an oversize second one leave nothing.
	dd := fromTpl("datadog", "dd", map[string]string{"site": "datadoghq.com"}, "good", v)
	if code, _, _ := a.call("POST", pathTokens+"/from-template", dd); code != 413 {
		t.Fatalf("datadog: %d", code)
	}
	// A body past the request cap is refused before it is parsed.
	huge := fromTpl("github-pat", "gh", nil, strings.Repeat("a", credValueBodyMax))
	if code, _, _ := a.call("POST", pathTokens+"/from-template", huge); code != 413 {
		t.Fatalf("huge body: %d", code)
	}
	if len(a.fx.vals.m) != 0 || a.fx.fileBytes(t) != "" {
		t.Fatalf("an orphan: %v", a.fx.vals.m)
	}
	// The store itself refusing (not just the handler's own check) leaves none either.
	small := fromTpl("github-pat", "gh", nil, "ok")
	a.fx.vals.setErr = secretstore.ErrTooLarge
	if code, _, _ := a.call("POST", pathTokens+"/from-template", small); code != 413 {
		t.Fatalf("store too large: %d", code)
	}
	if a.fx.fileBytes(t) != "" {
		t.Fatal("an entry was written")
	}
}

// The store refusing an id that differs only in case from a stored one (the
// macOS APFS overwrite) is a conflict the caller can fix, not a server fault,
// and leaves no entry behind.
func TestStoreCaseCollisionIsAConflict(t *testing.T) {
	a := newTokenRoutes(t)
	a.fx.vals.setErr = &secretstore.CaseCollisionError{ID: "gh", Existing: "GH"}
	code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("github-pat", "gh", nil, "ok"))
	if code != 409 || !strings.Contains(raw, `\"gh\" collides with existing \"GH\"`) || !strings.Contains(raw, "id_collision") {
		t.Fatalf("collision: %d %s", code, raw)
	}
	if a.fx.fileBytes(t) != "" {
		t.Fatal("an entry was written")
	}
}

func TestTrailingNewlineVerbatim(t *testing.T) {
	a := newTokenRoutes(t)
	// The JSON escape forces the slow decode path; a literal raw newline cannot
	// appear in a JSON string, so both spellings go through "\n".
	body := `{"template":"github-pat","name":"gh","fields":{},"values":["ghp_abc\n"]}`
	if code, _, raw := a.call("POST", pathTokens+"/from-template", body); code != 201 {
		t.Fatalf("%d %s", code, raw)
	}
	if got := string(a.fx.vals.m["gh"]); got != "ghp_abc\n" {
		t.Fatalf("stored %q", got)
	}
	// And through the value route.
	if code, _, _ := a.call("PUT", pathValues+"gh", `{"value":"ghp_def\r\n"}`); code != 204 {
		t.Fatalf("put: %d", code)
	}
	if got := string(a.fx.vals.m["gh"]); got != "ghp_def\r\n" {
		t.Fatalf("stored %q", got)
	}
}

func TestCreateWhileLocked(t *testing.T) {
	a := newTokenRoutes(t) // the fake store is locked
	if !a.store.Status().Locked {
		t.Fatal("fixture should be locked")
	}
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("github-pat", "gh", nil, "v1")); code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	if code, _, _ := a.call("PUT", pathValues+"gh", `{"value":"v2"}`); code != 204 || string(a.fx.vals.m["gh"]) != "v2" {
		t.Fatalf("replace: %d %v", code, a.fx.vals.m)
	}
	// Free the value from the entry, then delete the value while locked.
	if code, _, _ := a.call("DELETE", pathTokens+"/gh", ""); code != 204 {
		t.Fatalf("delete entry: %d", code)
	}
	if code, _, _ := a.call("DELETE", pathValues+"gh", ""); code != 204 || a.fx.vals.has("gh") {
		t.Fatalf("delete value: %d", code)
	}
}

func TestReplaceKeepsStoreID(t *testing.T) {
	a := newTokenRoutes(t)
	// Advanced create with a custom store id.
	e := tok("api", "API_TOKEN")
	e.Value = config.KeyRef{Type: "store", ID: "custom-id"}
	if code, _, raw := a.call("POST", pathTokens, jsonBody(t, map[string]any{"entry": e, "value": "v1"})); code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	if string(a.fx.vals.m["custom-id"]) != "v1" {
		t.Fatalf("store: %v", a.fx.vals.m)
	}
	// Replace with a new value; the request does not name the id (or names another).
	for _, ent := range []config.StaticToken{tok("api", "API_TOKEN"), func() config.StaticToken {
		x := tok("api", "API_TOKEN")
		x.Value = config.KeyRef{Type: "store", ID: "elsewhere"}
		return x
	}()} {
		if code, _, raw := a.call("PUT", pathTokens+"/api", jsonBody(t, map[string]any{"entry": ent, "value": "v2"})); code != 200 {
			t.Fatalf("replace: %d %s", code, raw)
		}
		if string(a.fx.vals.m["custom-id"]) != "v2" || a.fx.vals.has("api") || a.fx.vals.has("elsewhere") || len(a.fx.vals.m) != 1 {
			t.Fatalf("store after replace: %v", a.fx.vals.m)
		}
		if got := a.fx.file(t).StaticTokens[0].Value; got != (config.KeyRef{Type: "store", ID: "custom-id"}) {
			t.Fatalf("entry value: %+v", got)
		}
	}
	// An edit with no value at all (label only) keeps the reference.
	lab := tok("api", "API_TOKEN")
	lab.Label = "renamed"
	if code, _, raw := a.call("PUT", pathTokens+"/api", jsonBody(t, map[string]any{"entry": lab})); code != 200 {
		t.Fatalf("label edit: %d %s", code, raw)
	}
	got := a.fx.file(t).StaticTokens[0]
	if got.Label != "renamed" || got.Value != (config.KeyRef{Type: "store", ID: "custom-id"}) {
		t.Fatalf("entry: %+v", got)
	}
}

func TestTemplateTokenEditsOnlyLabelProdDescriptionValue(t *testing.T) {
	a := newTokenRoutes(t)
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("pagerduty", "pd", map[string]string{"region": "us"}, "v1")); code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	cur := a.fx.file(t).StaticTokens[0]

	ok := cur.Clone()
	ok.Label, ok.Description, ok.Prod = "On call", "paging", true
	if code, _, raw := a.call("PUT", pathTokens+"/pd", jsonBody(t, map[string]any{"entry": ok, "value": "v2"})); code != 200 {
		t.Fatalf("allowed edit: %d %s", code, raw)
	}
	if string(a.fx.vals.m["pd"]) != "v2" {
		t.Fatalf("value: %v", a.fx.vals.m)
	}

	for name, mut := range map[string]func(*config.StaticToken){
		"env": func(e *config.StaticToken) { e.Env = []string{"OTHER_TOKEN"} },
		"config_env": func(e *config.StaticToken) {
			e.ConfigEnv = map[string]string{"PAGERDUTY_API_HOST": "https://x.example"}
		},
		"egress":           func(e *config.StaticToken) { e.Egress = append(e.Egress, config.TokenEgress{Host: "evil.example"}) },
		"provider":         func(e *config.StaticToken) { e.Provider = "other" },
		"template":         func(e *config.StaticToken) { e.Template = "sentry" },
		"template-removed": func(e *config.StaticToken) { e.Template = "" },
	} {
		bad := cur.Clone()
		mut(&bad)
		code, m, raw := a.call("PUT", pathTokens+"/pd", jsonBody(t, map[string]any{"entry": bad}))
		if code != 400 || !strings.Contains(raw, "delete it and create it again") {
			t.Errorf("%s: %d %s", name, code, raw)
		}
		_ = m
	}
	if after := a.fx.file(t).StaticTokens[0]; after.Env[0] != "PAGERDUTY_USER_API_KEY" || len(after.Egress) != 1 {
		t.Fatalf("a refused edit changed the entry: %+v", after)
	}
}

func TestWebTemplateMustBeInCatalog(t *testing.T) {
	a := newTokenRoutes(t)
	e := tok("a", "A_TOKEN")
	e.Template = "not-a-template"
	if code, _, raw := a.call("POST", pathTokens, jsonBody(t, map[string]any{"entry": e, "value": "v"})); code != 400 {
		t.Fatalf("%d %s", code, raw)
	}
	if len(a.fx.vals.m) != 0 {
		t.Fatalf("orphan: %v", a.fx.vals.m)
	}
	e.Template = "grafana"
	if code, _, raw := a.call("POST", pathTokens, jsonBody(t, map[string]any{"entry": e, "value": "v"})); code != 201 {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestOtherTemplateStaysEditable(t *testing.T) {
	a := newTokenRoutes(t)
	fields := map[string]string{"provider": "acme", "env": "ACME_TOKEN", "hosts": "api.acme.example"}
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("other", "acme", fields, "v")); code != 201 {
		t.Fatalf("%d %s", code, raw)
	}
	cur := a.fx.file(t).StaticTokens[0]
	if cur.Template != "" {
		t.Fatalf("other should not lock the entry: %+v", cur)
	}
	cur.Env = []string{"ACME_API_TOKEN"}
	if code, _, raw := a.call("PUT", pathTokens+"/acme", jsonBody(t, map[string]any{"entry": cur})); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestTokenConflictsAndMessages(t *testing.T) {
	a := newTokenRoutes(t)
	body := fromTpl("github-pat", "gh", nil, "v1")
	if code, _, _ := a.call("POST", pathTokens+"/from-template", body); code != 201 {
		t.Fatal(code)
	}
	code, m, _ := a.call("POST", pathTokens+"/from-template", fromTpl("github-pat", "gh", nil, "TOPSECRET2"))
	if code != 409 || m["code"] != "exists" {
		t.Fatalf("duplicate: %d %v", code, m)
	}
	if string(a.fx.vals.m["gh"]) != "v1" {
		t.Fatalf("a refused create changed the value: %v", a.fx.vals.m)
	}
	// Reserved name, unknown field, trailing data, wrong shapes, unknown template.
	for name, tc := range map[string]struct{ path, body string }{
		"reserved":      {pathTokens, jsonBody(t, map[string]any{"entry": tok("from-template", "A_TOKEN"), "value": "TOPSECRET3"})},
		"unknown field": {pathTokens + "/from-template", `{"template":"github-pat","name":"x","values":["TOPSECRET4"],"extra":1}`},
		"trailing":      {pathTokens + "/from-template", `{"template":"github-pat","name":"x","values":["TOPSECRET5"]} {}`},
		"values string": {pathTokens + "/from-template", `{"template":"github-pat","name":"x","values":"TOPSECRET6"}`},
		"template":      {pathTokens + "/from-template", fromTpl("nope", "x", nil, "TOPSECRET7")},
		"bad field":     {pathTokens + "/from-template", fromTpl("sentry", "x", map[string]string{"region": "mars"}, "TOPSECRET8")},
		"bad name":      {pathTokens + "/from-template", fromTpl("github-pat", "Bad Name", nil, "TOPSECRET9")},
	} {
		code, _, raw := a.call("POST", tc.path, tc.body)
		if code != 400 {
			t.Errorf("%s: %d %s", name, code, raw)
		}
		if strings.Contains(raw, "TOPSECRET") {
			t.Errorf("%s: the error echoes the value: %s", name, raw)
		}
	}
	if len(a.fx.vals.m) != 1 {
		t.Fatalf("a refused request stored something: %v", a.fx.vals.m)
	}
}

func TestStoreFailureDoesNotShowPath(t *testing.T) {
	a := newTokenRoutes(t)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	a.fx.vals.setErr = errors.New("open /var/lib/agent-box/store/values/x.age: permission denied")
	code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("github-pat", "gh", nil, "SECRETVALUE"))
	if code != 500 || strings.Contains(raw, "/var/lib") || strings.Contains(raw, "SECRETVALUE") {
		t.Fatalf("%d %s", code, raw)
	}
	if strings.Contains(logs.String(), "SECRETVALUE") {
		t.Fatalf("log carries the value: %s", logs.String())
	}
	code, _, raw = a.call("PUT", pathValues+"x", `{"value":"SECRETVALUE"}`)
	if code != 500 || strings.Contains(raw, "/var/lib") {
		t.Fatalf("value route: %d %s", code, raw)
	}
}

func TestStoreMissingIs409(t *testing.T) {
	a := newTokenRoutes(t)
	a.fx.vals.setErr = secretstore.ErrNotInitialized
	code, m, _ := a.call("POST", pathTokens+"/from-template", fromTpl("github-pat", "gh", nil, "v"))
	if code != 409 || m["code"] != "store_missing" {
		t.Fatalf("%d %v", code, m)
	}
	if a.fx.fileBytes(t) != "" {
		t.Fatal("an entry was written")
	}
}

func TestDeleteTokenKeepsValueAndRefusesSeed(t *testing.T) {
	a := newTokenRoutes(t)
	a.call("POST", pathTokens+"/from-template", fromTpl("github-pat", "gh", nil, "v"))
	if code, _, _ := a.call("DELETE", pathTokens+"/gh", ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if !a.fx.vals.has("gh") {
		t.Fatal("deleting an entry removed its value")
	}
	if code, m, _ := a.call("DELETE", pathTokens+"/gh", ""); code != 404 || m["code"] != "not_found" {
		t.Fatalf("again: %d %v", code, m)
	}
}

func TestDeleteValueInUse409(t *testing.T) {
	a := newTokenRoutes(t)
	a.call("POST", pathTokens+"/from-template", fromTpl("github-pat", "gh", nil, "v"))
	code, m, raw := a.call("DELETE", pathValues+"gh", "")
	if code != 409 || m["code"] != "in_use" {
		t.Fatalf("%d %s", code, raw)
	}
	by, _ := m["used_by"].([]any)
	if len(by) != 1 || by[0] != "static_tokens/gh" {
		t.Fatalf("used_by: %v", m)
	}
	if !a.fx.vals.has("gh") {
		t.Fatal("the value was removed")
	}
	if code, _, _ := a.call("DELETE", pathValues+"nothing", ""); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	if code, _, _ := a.call("PUT", pathValues+"bad%20id", `{"value":"v"}`); code != 400 {
		t.Fatalf("bad id: %d", code)
	}
	for _, body := range []string{`{}`, `{"value":""}`, `{"value":"v","x":1}`, `{"value":"v"} 1`} {
		if code, _, _ := a.call("PUT", pathValues+"gh", body); code != 400 {
			t.Errorf("%s: %d", body, code)
		}
	}
}

func TestGitHubAppRoutes(t *testing.T) {
	a := newTokenRoutes(t)
	const pem = "-----BEGIN PRIVATE KEY-----\nSECRETKEYBODY\n-----END PRIVATE KEY-----\n"
	app := config.GitHubApp{Name: "bot", ClientID: "Iv1.abc123"}
	code, _, raw := a.call("POST", pathApps, jsonBody(t, map[string]any{"app": app, "private_key_value": pem}))
	if code != 201 || strings.Contains(raw, "SECRETKEYBODY") {
		t.Fatalf("%d %s", code, raw)
	}
	if string(a.fx.vals.m["gh-bot-key"]) != pem {
		t.Fatalf("store: %v", a.fx.vals.m)
	}
	// Replace without a key keeps the reference; with one, the same id.
	app.ClientID = "Iv1.def456"
	if code, _, raw := a.call("PUT", pathApps+"/bot", jsonBody(t, map[string]any{"app": app})); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if code, _, _ := a.call("PUT", pathApps+"/bot", jsonBody(t, map[string]any{"app": app, "private_key_value": pem + "x"})); code != 200 {
		t.Fatal(code)
	}
	if len(a.fx.vals.m) != 1 || string(a.fx.vals.m["gh-bot-key"]) != pem+"x" {
		t.Fatalf("store: %v", a.fx.vals.m)
	}
	if got := a.fx.file(t).GitHubApps[0]; got.ClientID != "Iv1.def456" || got.PrivateKey.ID != "gh-bot-key" {
		t.Fatalf("app: %+v", got)
	}
	// Empty or oversize key.
	if code, _, _ := a.call("PUT", pathApps+"/bot", jsonBody(t, map[string]any{"app": app, "private_key_value": ""})); code != 400 {
		t.Fatalf("empty key: %d", code)
	}
	if code, _, _ := a.call("PUT", pathApps+"/bot", jsonBody(t, map[string]any{"app": app, "private_key_value": strings.Repeat("k", secretstore.MaxValueBytes+1)})); code != 413 {
		t.Fatalf("big key: %d", code)
	}
	app2 := config.GitHubApp{Name: "bot2", ClientID: "Iv1.abc123"}
	if code, _, _ := a.call("POST", pathApps, jsonBody(t, map[string]any{"app": app2})); code != 400 {
		t.Fatalf("create without a key: %d", code)
	}
	if code, _, _ := a.call("DELETE", pathApps+"/bot", ""); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, _, _ := a.call("DELETE", pathApps+"/bot", ""); code != 404 {
		t.Fatalf("delete again: %d", code)
	}
}

// everyTokenRoute is each route this file serves with a body valid for it.
var everyTokenRoute = []struct{ method, path, body string }{
	{"GET", "/api/credentials/templates", ""},
	{"POST", pathTokens, `{"entry":{"name":"a","env":["A_TOKEN"],"egress":[{"host":"api.example.com"}]},"value":"v"}`},
	{"POST", pathTokens + "/from-template", `{"template":"github-pat","name":"gh","values":["v"]}`},
	{"PUT", pathTokens + "/a", `{"entry":{"name":"a","env":["A_TOKEN"],"egress":[{"host":"api.example.com"}]},"value":"v"}`},
	{"DELETE", pathTokens + "/a", ""},
	{"POST", pathApps, `{"app":{"name":"bot","client_id":"Iv1.abc"},"private_key_value":"k"}`},
	{"PUT", pathApps + "/bot", `{"app":{"name":"bot","client_id":"Iv1.abc"},"private_key_value":"k"}`},
	{"DELETE", pathApps + "/bot", ""},
	{"POST", pathApps + "/bot/repos", `{"owner":"culiops"}`},
	{"PUT", pathValues + "x", `{"value":"v"}`},
	{"DELETE", pathValues + "x", ""},
	{"POST", "/api/store/init", `{"passphrase":"correct horse battery"}`},
}

func TestTokenRoutesRefuseBearerAndCrossOrigin(t *testing.T) {
	a := newTokenRoutes(t)
	for _, rt := range everyTokenRoute {
		h := a.handler(rt.path)
		cases := map[string]*http.Request{
			"bearer":        storeReq(rt.method, rt.path, rt.body, credOrigin, credBearer),
			"no credential": storeReq(rt.method, rt.path, rt.body, credOrigin, credNone),
		}
		if rt.method != "GET" {
			cases["cross origin"] = storeReq(rt.method, rt.path, rt.body, "http://evil.example", credCookie)
			cases["no origin"] = storeReq(rt.method, rt.path, rt.body, "", credCookie)
		}
		for what, r := range cases {
			if w := do(h, r); w.Code != 403 {
				t.Errorf("%s %s with %s: %d", rt.method, rt.path, what, w.Code)
			}
		}
	}
	if len(a.fx.vals.m) != 0 || a.fx.fileBytes(t) != "" || len(a.store.inits) != 0 || len(a.fx.rec.events) != 0 {
		t.Fatal("a refused request changed something")
	}
}

func TestTokenRoutesMethodsAndPaths(t *testing.T) {
	a := newTokenRoutes(t)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", pathTokens, 405},
		{"PUT", pathTokens, 405},
		{"GET", pathTokens + "/a", 405},
		{"POST", pathTokens + "/a", 405},
		{"PUT", pathTokens + "/from-template", 405},
		{"POST", pathTokens + "/a/b", 404},
		{"PUT", pathTokens + "/Bad_Name", 400},
		{"GET", pathApps, 405},
		{"POST", pathApps + "/bot", 405},
		{"GET", pathApps + "/bot/repos", 405},
		{"POST", pathApps + "/bot/repos/x", 404},
		{"GET", pathValues + "x", 405},
		{"PUT", pathValues, 404},
		{"GET", "/api/store/init", 405},
	} {
		if w := a.do(tc.method, tc.path, `{}`); w.Code != tc.want {
			t.Errorf("%s %s: %d, want %d", tc.method, tc.path, w.Code, tc.want)
		}
	}
}

func okProbe(on bool, err error) func() (bool, error) { return func() (bool, error) { return on, err } }

func initStoreRoutes(t *testing.T, st secretstore.Status) *tokenRoutes {
	a := newTokenRoutes(t)
	a.store.st = st
	return a
}

func TestStoreInitSeccompOff409(t *testing.T) {
	a := initStoreRoutes(t, secretstore.Status{Platform: "linux", PassphraseMode: true})
	a.srv.SeccompProbe = okProbe(false, nil)
	code, m, _ := a.call("POST", "/api/store/init", `{"passphrase":"correct horse battery"}`)
	if code != 409 || m["code"] != "seccomp_off" {
		t.Fatalf("%d %v", code, m)
	}
	if !strings.Contains(m["error"].(string), "Docker seccomp is off on this host. Turn it on before creating the store, or every boxed session will be refused.") {
		t.Fatalf("message: %v", m["error"])
	}
	if len(a.store.inits) != 0 {
		t.Fatal("Init ran")
	}
}

func TestStoreInitDockerDesktop409(t *testing.T) {
	a := initStoreRoutes(t, secretstore.Status{Platform: "linux", PassphraseMode: true})
	a.srv.SeccompProbe = okProbe(false, box.ErrDockerDesktop)
	code, m, _ := a.call("POST", "/api/store/init", `{"passphrase":"correct horse battery"}`)
	if code != 409 || m["code"] != "seccomp_off" || len(a.store.inits) != 0 {
		t.Fatalf("%d %v, inits %d", code, m, len(a.store.inits))
	}
	if msg := m["error"].(string); !strings.Contains(msg, "Docker Desktop is not supported on Linux. Install Docker Engine") || strings.Contains(msg, "Turn it on") {
		t.Fatalf("message: %v", msg)
	}
}

func TestStoreInitSeccompUnknown409(t *testing.T) {
	a := initStoreRoutes(t, secretstore.Status{Platform: "linux", PassphraseMode: true})
	a.srv.SeccompProbe = okProbe(false, errors.New("docker: cannot connect to /var/run/docker.sock"))
	code, m, raw := a.call("POST", "/api/store/init", `{"passphrase":"correct horse battery"}`)
	if code != 409 || m["code"] != "seccomp_unknown" || strings.Contains(raw, "docker.sock") {
		t.Fatalf("%d %s", code, raw)
	}
	if len(a.store.inits) != 0 {
		t.Fatal("Init ran")
	}
}

func TestStoreInitLinuxUnlocks(t *testing.T) {
	a := initStoreRoutes(t, secretstore.Status{Platform: "linux", PassphraseMode: true})
	a.srv.SeccompProbe = okProbe(true, nil)
	code, m, raw := a.call("POST", "/api/store/init", `{"passphrase":"correct horse battery"}`)
	if code != 201 || m["unlocked"] != true || strings.Contains(raw, "correct horse") {
		t.Fatalf("%d %s", code, raw)
	}
	if len(a.store.inits) != 1 || a.store.inits[0] != "correct horse battery/web" {
		t.Fatalf("inits: %v", a.store.inits)
	}
	if len(a.store.unlocks) != 1 || a.store.unlocks[0] != "web/"+(48*time.Hour).String() {
		t.Fatalf("unlocks: %v", a.store.unlocks)
	}
}

func TestStoreInitNoProbeAndMac(t *testing.T) {
	a := initStoreRoutes(t, secretstore.Status{Platform: "darwin"})
	// SeccompProbe nil: no docker gate on this host.
	code, m, _ := a.call("POST", "/api/store/init", ``)
	if code != 201 || m["unlocked"] != true {
		t.Fatalf("%d %v", code, m)
	}
	if len(a.store.inits) != 1 || len(a.store.unlocks) != 0 {
		t.Fatalf("mac: inits %v unlocks %v", a.store.inits, a.store.unlocks)
	}
}

func TestStoreInitShortPassphrase400(t *testing.T) {
	a := initStoreRoutes(t, secretstore.Status{Platform: "linux", PassphraseMode: true})
	for _, body := range []string{`{}`, `{"passphrase":"short"}`, `{"passphrase":"x","extra":1}`} {
		code, _, raw := a.call("POST", "/api/store/init", body)
		if code != 400 {
			t.Errorf("%s: %d %s", body, code, raw)
		}
	}
	if len(a.store.inits) != 0 {
		t.Fatal("Init ran")
	}
}

func TestStoreInitExists409(t *testing.T) {
	// Already initialized: the status check answers.
	a := newTokenRoutes(t)
	code, m, _ := a.call("POST", "/api/store/init", `{"passphrase":"correct horse battery"}`)
	if code != 409 || m["code"] != "exists" || len(a.store.inits) != 0 {
		t.Fatalf("%d %v", code, m)
	}
	// Lost the race: Init itself says it exists.
	b := initStoreRoutes(t, secretstore.Status{Platform: "linux", PassphraseMode: true})
	b.store.initErr = secretstore.ErrExists
	code, m, _ = b.call("POST", "/api/store/init", `{"passphrase":"correct horse battery"}`)
	if code != 409 || m["code"] != "exists" {
		t.Fatalf("%d %v", code, m)
	}
}

func TestStoreInitOtherFailureHidesPath(t *testing.T) {
	a := initStoreRoutes(t, secretstore.Status{Platform: "linux", PassphraseMode: true})
	a.store.initErr = errors.New("create store dir: /home/x/.agent-box/store: permission denied")
	code, _, raw := a.call("POST", "/api/store/init", `{"passphrase":"correct horse battery"}`)
	if code != 500 || strings.Contains(raw, "/home/x") || strings.Contains(raw, "correct horse") {
		t.Fatalf("%d %s", code, raw)
	}
}

// #384 (Mac run 2026-11-30): a serve with no GUI session cannot write the macOS Keychain. The UI said only "could not create the
// store"; it now says the Keychain refused and where a serve can write it. The keeper returns a typed error (a wrapped sentinel),
// so the handler matches it with errors.Is, not by text; the error text itself still never reaches the browser.
func TestStoreInitKeychainRefusedSaysSo(t *testing.T) {
	a := initStoreRoutes(t, secretstore.Status{Platform: "darwin"})
	a.store.initErr = fmt.Errorf("save master key: %w", secretstore.ErrKeychainWrite)
	code, m, raw := a.call("POST", "/api/store/init", ``)
	want := "The macOS Keychain refused to save the store key, so the store was not created. A CuliBox started from Terminal on the Mac's own logged-in desktop, or by CuliBox's LaunchAgent, can write it: restart it that way and try again."
	if code != 500 || m["error"] != want || m["code"] != "keychain_write" {
		t.Fatalf("%d %s", code, raw)
	}
	// Text alone is not the signal: a string that merely reads like it keeps today's line.
	b := initStoreRoutes(t, secretstore.Status{Platform: "darwin"})
	b.store.initErr = errors.New("save master key: keychain write failed")
	code, m, raw = b.call("POST", "/api/store/init", ``)
	if code != 500 || m["error"] != "could not create the store" || m["code"] != nil {
		t.Fatalf("%d %s", code, raw)
	}
}

// TestTokenRoutesAreRegistered sends every route through the real handler with a
// bearer token: each must reach its handler and be refused there (403), not fall
// through to a 404, and nothing is changed.
func TestTokenRoutesAreRegistered(t *testing.T) {
	s, plain := routedServer(t)
	a := newTokenRoutes(t)
	s.Creds, s.CredAudit, s.Store = a.srv.Creds, a.srv.CredAudit, a.store
	h := s.Handler()
	for _, rt := range everyTokenRoute {
		r := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
		r.Host = "example.com"
		r.Header.Set("Authorization", "Bearer "+plain)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d", rt.method, rt.path, w.Code)
		}
	}
}

// A token's value reaches the box, so the web must not point one at a host file
// (~/.aws/credentials, an ssh key, the data dir): only the store, on the web.
func TestTokenRoutesRefuseFileValueRef(t *testing.T) {
	a := newTokenRoutes(t)
	e := tok("f", "F_TOKEN")
	e.Value = config.KeyRef{Type: "file", Path: "/home/u/.aws/credentials"}
	code, m, raw := a.call("POST", pathTokens, jsonBody(t, map[string]any{"entry": e}))
	if code != 400 || !strings.Contains(raw, "encrypted store") || strings.Contains(raw, ".aws") {
		t.Fatalf("POST: %d %v %s", code, m, raw)
	}
	if a.fx.fileBytes(t) != "" {
		t.Fatalf("an entry was written: %s", a.fx.fileBytes(t))
	}
	// PUT over a store-backed entry, switching it to a file reference.
	if code, _, raw := a.call("POST", pathTokens, jsonBody(t, map[string]any{"entry": tok("g", "G_TOKEN"), "value": "v1"})); code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	before := a.fx.fileBytes(t)
	e = tok("g", "G_TOKEN")
	e.Value = config.KeyRef{Type: "file", Path: "/home/u/.ssh/id_ed25519"}
	code, _, raw = a.call("PUT", pathTokens+"/g", jsonBody(t, map[string]any{"entry": e}))
	if code != 400 || !strings.Contains(raw, "encrypted store") {
		t.Fatalf("PUT: %d %s", code, raw)
	}
	if a.fx.fileBytes(t) != before {
		t.Fatalf("a refused PUT changed the file")
	}
}

func TestDefaultAppKeyID(t *testing.T) {
	long := strings.Repeat("a", 64)
	for name, want := range map[string]string{
		"bot":    "gh-bot-key",
		"my.app": "gh-my-app-key",
		"a_b-c":  "gh-a_b-c-key",
		long:     "gh-" + strings.Repeat("a", 57) + "-key",
	} {
		got := defaultAppKeyID(name)
		if got != want || !secretstore.ValidID(got) {
			t.Errorf("%q -> %q, want %q (valid=%v)", name, got, want, secretstore.ValidID(got))
		}
	}
	if got := defaultAppKeyID(strings.Repeat(".", 64)); !secretstore.ValidID(got) || len(got) != 64 {
		t.Errorf("dots -> %q", got)
	}
}

// An App whose name has a "." or is long can still take a pasted key; a second
// name that maps to the same id is refused rather than overwriting the first.
func TestGitHubAppPasteKeyForAwkwardNames(t *testing.T) {
	a := newTokenRoutes(t)
	const pem = "-----BEGIN PRIVATE KEY-----\nK\n-----END PRIVATE KEY-----\n"
	long := strings.Repeat("a", 60)
	for _, n := range []string{"my.app", long} {
		app := config.GitHubApp{Name: n, ClientID: "Iv1.abc"}
		if code, _, raw := a.call("POST", pathApps, jsonBody(t, map[string]any{"app": app, "private_key_value": pem})); code != 201 {
			t.Fatalf("%s: %d %s", n, code, raw)
		}
	}
	if !a.fx.vals.has("gh-my-app-key") || !a.fx.vals.has(defaultAppKeyID(long)) {
		t.Fatalf("store: %v", a.fx.vals.m)
	}
	clash := config.GitHubApp{Name: "my-app", ClientID: "Iv1.abc"}
	code, m, raw := a.call("POST", pathApps, jsonBody(t, map[string]any{"app": clash, "private_key_value": pem}))
	if code != 409 || m["code"] != "in_use" {
		t.Fatalf("clash: %d %s", code, raw)
	}
	for _, e := range a.fx.file(t).GitHubApps {
		if e.Name == "my-app" {
			t.Fatal("the refused App was written")
		}
	}
}

// A token created without a value that references another token's store id is
// 409 in_use naming the owner, and no entry is written.
func TestTokenForeignStoreRef409(t *testing.T) {
	a := newTokenRoutes(t)
	a.call("POST", pathTokens+"/from-template", fromTpl("github-pat", "gh", nil, "v"))
	body := jsonBody(t, map[string]any{"entry": map[string]any{"name": "thief", "env": []string{"THIEF"},
		"egress": []map[string]any{{"host": "evil.example"}}, "value": map[string]any{"type": "store", "id": "gh"}}})
	code, m, raw := a.call("POST", pathTokens, body)
	if code != 409 || m["code"] != "in_use" {
		t.Fatalf("%d %s", code, raw)
	}
	if by, _ := m["used_by"].([]any); len(by) != 1 || by[0] != "static_tokens/gh" {
		t.Fatalf("used_by: %v", m)
	}
	if got := a.fx.file(t).StaticTokens; len(got) != 1 {
		t.Fatalf("file: %+v", got)
	}
}

// A credentials.json with content this build cannot read is read-only for the
// whole run: every write is refused with the banner text before any store
// value or audit row, the file is untouched, and fixing it on disk changes
// nothing until a restart.
func TestCredentialsReadOnlyWhenFileNotUnderstood(t *testing.T) {
	a := newTokenRoutes(t)
	body := `{"static_tokens":[],"gcp_connections":[{}]}`
	if err := os.WriteFile(credfile.Path(a.fx.dir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, bad, err := credfile.Load(a.fx.dir)
	if bad || err != nil || loaded.CanSave() == nil {
		t.Fatalf("setup: bad %v err %v canSave %v", bad, err, loaded.CanSave())
	}
	a.fx.cm = NewCredentialManager(config.Config{}, loaded, a.fx.dir, a.fx.pm, a.fx.vals, a.fx.rec, a.fx.chk,
		func(config.Config) {}, nil)
	a.srv.Creds = a.fx.cm

	err = a.fx.cm.PutTokens([]config.StaticToken{withStoreRef(tok("t1", "T1"), "t1")}, map[string][]byte{"t1": []byte("v")}, true)
	if !errors.Is(err, ErrCredReadOnly) {
		t.Fatalf("PutTokens = %v, want ErrCredReadOnly", err)
	}
	_, err = a.fx.cm.PutAWS(context.Background(), awsConn("a1", "p", arnRead), true, false)
	if !errors.Is(err, ErrCredReadOnly) {
		t.Fatalf("PutAWS = %v, want ErrCredReadOnly", err)
	}
	if a.fx.chk.n() != 0 {
		t.Errorf("a read-only manager ran %d base-role checks", a.fx.chk.n())
	}
	if got := a.fx.fileBytes(t); got != body {
		t.Errorf("file = %q, want it untouched", got)
	}
	if len(a.fx.vals.m) != 0 || len(a.fx.rec.events) != 0 {
		t.Errorf("read-only refusal left values %v / audit rows %v", a.fx.vals.m, a.fx.rec.events)
	}
	var vb struct {
		FileBad bool `json:"file_bad"`
	}
	w := do(a.srv.handleCredentials, storeReq("GET", pathCreds, "", "", credCookie))
	if err := json.Unmarshal(w.Body.Bytes(), &vb); err != nil || !vb.FileBad {
		t.Errorf("file_bad = %v (%v), want true", vb.FileBad, err)
	}

	// The file is fixed on disk; this run still refuses (no mid-run re-check).
	if err := os.WriteFile(credfile.Path(a.fx.dir), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err = a.fx.cm.PutTokens([]config.StaticToken{withStoreRef(tok("t2", "T2"), "t2")}, map[string][]byte{"t2": []byte("v")}, true)
	if !errors.Is(err, ErrCredReadOnly) {
		t.Fatalf("after the file was fixed: PutTokens = %v, want ErrCredReadOnly", err)
	}

	code, m, raw := a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "sen", map[string]string{"region": "eu"}, "sntrys_value"))
	const banner = "credentials.json has content this CuliBox cannot read, so this screen will not save over it. Fix the file, or run the CuliBox that wrote it."
	if code != 409 || m["code"] != "file_read_only" || m["error"] != banner {
		t.Fatalf("route = %d %s, want 409 file_read_only with the banner", code, raw)
	}
	if ErrCredReadOnly.Error() != banner {
		t.Errorf("ErrCredReadOnly = %q", ErrCredReadOnly)
	}
}

// A hand edit made while CuliBox runs can leave credentials.json with content
// this build cannot read. The next write is refused before it records an audit
// row or overwrites a store value, and the refusal sticks even if the file is
// put right again (that takes effect on a restart).
func TestCredentialsFileBecomesNotUnderstoodMidRun(t *testing.T) {
	fx := newCredFixture(t, config.Config{}, nil)
	if err := fx.cm.PutTokens([]config.StaticToken{tok("t1", "T1")}, map[string][]byte{"t1": []byte("old")}, true); err != nil {
		t.Fatal(err)
	}
	good := fx.fileBytes(t)
	rowsBefore := len(fx.rec.events)

	bad := `{"static_tokens":[],"gcp_connections":[{}]}`
	if err := os.WriteFile(credfile.Path(fx.dir), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	err := fx.cm.PutTokens([]config.StaticToken{tok("t1", "T1")}, map[string][]byte{"t1": []byte("new")}, false)
	if !errors.Is(err, ErrCredReadOnly) {
		t.Fatalf("replace = %v, want ErrCredReadOnly", err)
	}
	if got := string(fx.vals.m["t1"]); got != "old" {
		t.Errorf("store value = %q, want it unchanged", got)
	}
	if len(fx.rec.events) != rowsBefore {
		t.Errorf("audit rows %d -> %d, want none recorded", rowsBefore, len(fx.rec.events))
	}
	if got := fx.fileBytes(t); got != bad {
		t.Errorf("file = %q, want it untouched", got)
	}
	if _, err := fx.cm.PutAWS(context.Background(), awsConn("a1", "p", arnRead), true, false); !errors.Is(err, ErrCredReadOnly) || fx.chk.n() != 0 {
		t.Errorf("PutAWS = %v after %d checks, want a refusal before any check", err, fx.chk.n())
	}

	if err := os.WriteFile(credfile.Path(fx.dir), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	err = fx.cm.PutTokens([]config.StaticToken{tok("t1", "T1")}, map[string][]byte{"t1": []byte("newer")}, false)
	if !errors.Is(err, ErrCredReadOnly) {
		t.Fatalf("after the file was restored: replace = %v, want ErrCredReadOnly", err)
	}
	if got := string(fx.vals.m["t1"]); got != "old" {
		t.Errorf("store value = %q, want it unchanged", got)
	}
}

// shippedLibrary is a library holding the shipped entries (sentry, grafana,
// atlassian and playwright) and one added url entry.
func shippedLibrary() *fakeLibrary {
	es := library.Shipped()
	es = append(es, library.Entry{Name: "docs-kb", Kind: library.KindMCP, Origin: library.OriginAdded,
		Source: library.Source{Type: "url", URL: "https://docs.example.com/mcp"}, Needs: library.Needs{Hosts: []string{"docs.example.com"}}})
	return &fakeLibrary{entries: es}
}

func fromEntry(entry, template, name string, fields map[string]string, values ...string) string {
	m := map[string]any{"name": name, "fields": fields, "values": values}
	if entry != "" {
		m["entry"] = entry
	}
	if template != "" {
		m["template"] = template
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestTokenFromEntry(t *testing.T) {
	a := newTokenRoutes(t)
	a.srv.Library = shippedLibrary()
	code, _, raw := a.call("POST", pathTokens+"/from-template", fromEntry("sentry", "", "s2", map[string]string{"region": "eu"}, "v"))
	if code != 201 {
		t.Fatalf("got %d %s", code, raw)
	}
	got := a.fx.file(t).StaticTokens
	if len(got) != 1 || got[0].Name != "s2" || got[0].Provider != "sentry" || got[0].Template != "sentry" {
		t.Fatalf("entry: %+v", got)
	}
	var hosts []string
	for _, e := range got[0].Egress {
		hosts = append(hosts, e.Host)
	}
	if !slices.Equal(hosts, []string{"sentry.io", "de.sentry.io"}) {
		t.Fatalf("egress = %v", hosts)
	}
	if string(a.fx.vals.m["s2"]) != "v" {
		t.Fatalf("store: %v", a.fx.vals.m)
	}
}

func TestTokenFromEntryRefusals(t *testing.T) {
	a := newTokenRoutes(t)
	a.srv.Library = shippedLibrary()
	for name, body := range map[string]string{
		"no recipe":       fromEntry("playwright", "", "p", nil, "v"),
		"url entry":       fromEntry("docs-kb", "", "p", nil, "v"),
		"unknown":         fromEntry("nope", "", "p", nil, "v"),
		"both":            fromEntry("sentry", "sentry", "p", map[string]string{"region": "us"}, "v"),
		"neither":         fromEntry("", "", "p", nil, "v"),
		"a refused field": fromEntry("sentry", "", "p", map[string]string{"region": "mars"}, "v"),
	} {
		if code, _, raw := a.call("POST", pathTokens+"/from-template", body); code != 400 {
			t.Errorf("%s: got %d %s", name, code, raw)
		}
	}
	if len(a.fx.vals.m) != 0 || a.fx.fileBytes(t) != "" {
		t.Fatalf("something was written: %v", a.fx.vals.m)
	}
	// No library at all: a 400, not a panic.
	b := newTokenRoutes(t)
	if code, _, raw := b.call("POST", pathTokens+"/from-template", fromEntry("sentry", "", "p", map[string]string{"region": "us"}, "v")); code != 400 {
		t.Errorf("no library: got %d %s", code, raw)
	}
}

func TestTemplatesWhen(t *testing.T) {
	a := newTokenRoutes(t)
	code, m, raw := a.call("GET", "/api/credentials/templates", "")
	if code != 200 {
		t.Fatalf("got %d %s", code, raw)
	}
	whenOf := func(tpl, field string) (any, bool) {
		for _, x := range m["templates"].([]any) {
			tm := x.(map[string]any)
			if tm["id"] != tpl {
				continue
			}
			for _, f := range tm["fields"].([]any) {
				fm := f.(map[string]any)
				if fm["key"] == field {
					w, has := fm["when"]
					return w, has
				}
			}
		}
		t.Fatalf("no field %s/%s", tpl, field)
		return nil, false
	}
	w, has := whenOf("sentry", "url")
	if !has || !reflect.DeepEqual(w, map[string]any{"key": "region", "values": []any{"self"}}) {
		t.Fatalf("sentry url when = %v", w)
	}
	if _, has := whenOf("sentry", "region"); has {
		t.Error("the select carries when")
	}
	if w, has := whenOf("grafana", "url"); has {
		t.Errorf("grafana url when = %v", w)
	}
}

// #460: the kind is something the shipped recipe sets, so a client cannot change
// it on an edit (it decides what a box gets and the credentials.json version).
func TestSameProviderFieldsCoversKind(t *testing.T) {
	a := config.StaticToken{Name: "a", Template: "", Provider: "p", Env: []string{"A"}}
	b := a
	if !sameProviderFields(a, b) {
		t.Fatal("identical entries differ")
	}
	b.Kind = "scoped"
	if sameProviderFields(a, b) {
		t.Error("a changed Kind passes sameProviderFields")
	}
}

// #460: only the server sets a token's kind. A client cannot send one on a
// hand-made create (it would put the credentials file at version 2 for nothing)
// or change it on an edit; sending the saved kind back unchanged still works.
func TestClientCannotSetTokenKind(t *testing.T) {
	a := newTokenRoutes(t)
	e := tok("hand", "HAND_TOKEN")
	e.Kind = "scoped"
	code, _, raw := a.call("POST", pathTokens, jsonBody(t, map[string]any{"entry": e, "value": "v"}))
	if code != 400 || !strings.Contains(raw, "kind") {
		t.Fatalf("create with a kind: %d %s", code, raw)
	}
	if len(a.fx.vals.m) != 0 || len(a.fx.file(t).StaticTokens) != 0 {
		t.Fatalf("a refused create left something: %v", a.fx.vals.m)
	}

	e.Kind = ""
	if code, _, raw := a.call("POST", pathTokens, jsonBody(t, map[string]any{"entry": e, "value": "v"})); code != 201 {
		t.Fatalf("create without a kind: %d %s", code, raw)
	}
	cur := a.fx.file(t).StaticTokens[0]
	bad := cur.Clone()
	bad.Kind = "scoped"
	if code, _, raw := a.call("PUT", pathTokens+"/hand", jsonBody(t, map[string]any{"entry": bad})); code != 400 || !strings.Contains(raw, "kind") {
		t.Fatalf("edit that sets a kind: %d %s", code, raw)
	}
	if b, _ := os.ReadFile(credfile.Path(a.fx.dir)); strings.Contains(string(b), `"version"`) || strings.Contains(string(b), `"kind"`) {
		t.Fatalf("a refused edit changed the file: %s", b)
	}
	// An edit that sends the saved kind back unchanged is fine.
	ok := cur.Clone()
	ok.Label = "renamed"
	if code, _, raw := a.call("PUT", pathTokens+"/hand", jsonBody(t, map[string]any{"entry": ok})); code != 200 {
		t.Fatalf("edit with the saved kind: %d %s", code, raw)
	}
}

// A token that already has a kind (made by the server) keeps it across an edit
// that sends it back, and refuses an edit that changes or drops it.
func TestSavedTokenKindIsKeptOrRefused(t *testing.T) {
	a := newTokenRoutes(t)
	seed := tok("sc", "SC_TOKEN")
	seed.Kind = "scoped"
	// The server-built path (no client body) keeps the kind it was given.
	if err := a.fx.cm.PutTokens([]config.StaticToken{seed}, map[string][]byte{"sc": []byte("v")}, true); err != nil {
		t.Fatal(err)
	}
	seed = a.fx.file(t).StaticTokens[0]
	if seed.Kind != "scoped" {
		t.Fatalf("saved kind = %q", seed.Kind)
	}

	ok := seed.Clone()
	ok.Label = "kept"
	if code, _, raw := a.call("PUT", pathTokens+"/sc", jsonBody(t, map[string]any{"entry": ok})); code != 200 {
		t.Fatalf("edit with the saved kind: %d %s", code, raw)
	}
	if got := a.fx.file(t).StaticTokens[0].Kind; got != "scoped" {
		t.Fatalf("kind after the edit = %q", got)
	}
	for name, kind := range map[string]string{"dropped": "", "changed": "other"} {
		bad := seed.Clone()
		bad.Kind = kind
		if code, _, raw := a.call("PUT", pathTokens+"/sc", jsonBody(t, map[string]any{"entry": bad})); code != 400 {
			t.Errorf("%s: %d %s", name, code, raw)
		}
	}
	if got := a.fx.file(t).StaticTokens[0].Kind; got != "scoped" {
		t.Fatalf("kind after refused edits = %q", got)
	}
}

// ---- #460: the create path finds a token's kind first ----

const (
	testCloudID = "0123abcd-0123-0123-0123-0123456789ab"
	testSite    = "https://acme.atlassian.net"
	testEmail   = "me@example.com"
)

// detectStub is a TLS server every pinned detection client dials, whatever the
// host. It records each request and answers from handler.
type detectStub struct {
	mu      sync.Mutex
	reqs    []detectReq
	handler func(host, path string) (int, string)
}

type detectReq struct{ Host, Path, Auth string }

func (d *detectStub) probes() []detectReq {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []detectReq
	for _, r := range d.reqs {
		if r.Auth != "" {
			out = append(out, r)
		}
	}
	return out
}

// requests is a copy of the recorded requests, read under the lock.
func (d *detectStub) requests() []detectReq {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.reqs)
}

func (d *detectStub) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.reqs)
}

// stubDetect wires a Detector into the routes' Server over a TLS test server.
func (a *tokenRoutes) stubDetect(t *testing.T, h func(host, path string) (int, string)) *detectStub {
	t.Helper()
	d := &detectStub{handler: h}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.reqs = append(d.reqs, detectReq{r.Host, r.URL.Path, r.Header.Get("Authorization")})
		d.mu.Unlock()
		code, body := d.handler(r.Host, r.URL.Path)
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	dialer := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		},
	}
	a.srv.TokenDetect = tokendetect.Detector{Client: func(host string) *http.Client {
		c := egress.PinnedClient(host, dialer, 5*time.Second)
		c.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: "example.com"}
		return c
	}}
	return d
}

// atlassianAnswers answers like Atlassian: the tenant lookup with testCloudID,
// 200 for the paths in ok (host+path) and 401 for everything else.
func atlassianAnswers(ok ...string) func(host, path string) (int, string) {
	return func(host, path string) (int, string) {
		if path == "/_edge/tenant_info" {
			return 200, `{"cloudId":"` + testCloudID + `"}`
		}
		if slices.Contains(ok, host+path) {
			return 200, `{}`
		}
		return 401, `body must never be shown`
	}
}

func basic(user, secret string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+secret))
}

func atlassianFields(extra ...string) map[string]string {
	f := map[string]string{"url": testSite, "email": testEmail}
	for i := 0; i+1 < len(extra); i += 2 {
		f[extra[i]] = extra[i+1]
	}
	return f
}

func (a *tokenRoutes) nothingSaved(t *testing.T) {
	t.Helper()
	if n := len(a.fx.file(t).StaticTokens); n != 0 || len(a.fx.vals.m) != 0 {
		t.Fatalf("something was saved: %d entries, values %v", n, a.fx.vals.m)
	}
}

func TestFromTemplateDetectsScoped(t *testing.T) {
	a := newTokenRoutes(t)
	d := a.stubDetect(t, atlassianAnswers("api.atlassian.com/ex/jira/"+testCloudID+"/rest/api/2/myself"))
	code, m, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields(), "tok-1"))
	if code != 201 || m["kind"] != "jira-scoped" {
		t.Fatalf("got %d %s", code, raw)
	}
	got := a.fx.file(t).StaticTokens
	if len(got) != 1 || got[0].Kind != "jira-scoped" {
		t.Fatalf("saved: %+v", got)
	}
	var hosts []string
	for _, e := range got[0].Egress {
		hosts = append(hosts, e.Host)
	}
	if !slices.Equal(hosts, []string{"api.atlassian.com"}) {
		t.Fatalf("egress = %v", hosts)
	}
	if got[0].ConfigEnv["JIRA_URL"] != "https://api.atlassian.com/ex/jira/"+testCloudID {
		t.Fatalf("config = %v", got[0].ConfigEnv)
	}
	if string(a.fx.vals.m["atl"]) != "tok-1" {
		t.Fatalf("store: %v", a.fx.vals.m)
	}
	for _, p := range d.probes() {
		if p.Auth != basic(testEmail, "tok-1") {
			t.Fatalf("probe header %q", p.Auth)
		}
	}
	if strings.Contains(raw, "tok-1") || strings.Contains(raw, "must never be shown") {
		t.Fatalf("the reply carries a value or a body: %s", raw)
	}
}

func TestFromTemplateDetectAudited(t *testing.T) {
	a := newTokenRoutes(t)
	rec := &fakeCredRec{}
	a.srv.CredAudit = rec
	a.stubDetect(t, atlassianAnswers("acme.atlassian.net/rest/api/2/myself"))
	if code, m, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields(), "tok-1")); code != 201 || m["kind"] != "classic" {
		t.Fatalf("got %d %s", code, raw)
	}
	var details []string
	for _, e := range rec.events {
		if e.Action != broker.CredDetected || e.Kind != "token" || e.Name != "atl" || e.Actor != storeActor {
			t.Fatalf("event %+v", e)
		}
		details = append(details, e.Detail)
	}
	want := []string{"lookup kind= host=acme.atlassian.net 200", "probe kind=classic host=acme.atlassian.net 200"}
	if !slices.Equal(details, want) {
		t.Fatalf("details = %q, want %q", details, want)
	}
	for _, d := range details {
		if strings.Contains(d, "tok-1") {
			t.Fatal("the audit carries the value")
		}
	}
	// Classic is saved as the empty kind.
	if got := a.fx.file(t).StaticTokens; len(got) != 1 || got[0].Kind != "" {
		t.Fatalf("saved: %+v", got)
	}
}

func TestFromTemplateDetectFails422(t *testing.T) {
	a := newTokenRoutes(t)
	d := a.stubDetect(t, func(host, path string) (int, string) {
		if path == "/_edge/tenant_info" {
			return 404, ""
		}
		return 401, "body"
	})
	code, m, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields(), "tok-1"))
	if code != 422 {
		t.Fatalf("got %d %s", code, raw)
	}
	det, _ := m["detect"].(map[string]any)
	outs, _ := det["outcomes"].([]any)
	ask, _ := det["ask"].([]any)
	if len(outs) == 0 || m["error"] != outs[0] || len(ask) != 1 || ask[0] != "cloud_id" {
		t.Fatalf("shape: %s", raw)
	}
	if strings.Contains(raw, "tok-1") || strings.Contains(raw, "body") {
		t.Fatalf("the reply carries a value or a body: %s", raw)
	}
	a.nothingSaved(t)
	if len(d.probes()) != 2 { // classic's two probes; the scoped kinds need cloud_id
		t.Fatalf("probes: %v", d.probes())
	}
}

func TestFromTemplateManualKindSkipsProbes(t *testing.T) {
	a := newTokenRoutes(t)
	d := a.stubDetect(t, atlassianAnswers())
	code, m, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields("kind", "confluence-scoped"), "tok-1"))
	if code != 201 || m["kind"] != "confluence-scoped" {
		t.Fatalf("got %d %s", code, raw)
	}
	if len(d.probes()) != 0 || d.count() != 1 {
		t.Fatalf("requests: %+v, want only the lookup", d.requests())
	}
	if got := a.fx.file(t).StaticTokens[0]; got.Kind != "confluence-scoped" || got.ConfigEnv["CONFLUENCE_URL"] != "https://api.atlassian.com/ex/confluence/"+testCloudID+"/wiki" {
		t.Fatalf("saved: %+v", got)
	}
	// A typed cloud ID is used and nothing is looked up.
	a2 := newTokenRoutes(t)
	d2 := a2.stubDetect(t, atlassianAnswers())
	if code, _, raw := a2.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields("kind", "jira-scoped", "cloud_id", testCloudID), "tok-1")); code != 201 {
		t.Fatalf("typed: %d %s", code, raw)
	}
	if d2.count() != 0 {
		t.Fatalf("a typed value was looked up: %+v", d2.requests())
	}
}

func TestFromTemplateManualKindMissingLookupRefused(t *testing.T) {
	a := newTokenRoutes(t)
	d := a.stubDetect(t, func(host, path string) (int, string) { return 404, "" })
	code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields("kind", "jira-scoped"), "tok-1"))
	if code != 400 || !strings.Contains(raw, "Cloud ID") {
		t.Fatalf("got %d %s", code, raw)
	}
	if len(d.probes()) != 0 {
		t.Fatalf("probes: %v", d.probes())
	}
	a.nothingSaved(t)
	// A typed value that does not fit is refused the same way, and no request is made.
	for _, bad := range []string{"../x", "abc/def", testCloudID + "?x=1"} {
		a2 := newTokenRoutes(t)
		d2 := a2.stubDetect(t, atlassianAnswers())
		code, _, raw := a2.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields("kind", "jira-scoped", "cloud_id", bad), "tok-1"))
		if code != 400 || !strings.Contains(raw, "Cloud ID") || d2.count() != 0 {
			t.Fatalf("%q: %d %s (%d requests)", bad, code, raw, d2.count())
		}
		a2.nothingSaved(t)
	}
}

func TestFromTemplateDetectNeedsAnEmailBeforeAnyRequest(t *testing.T) {
	a := newTokenRoutes(t)
	d := a.stubDetect(t, atlassianAnswers("acme.atlassian.net/rest/api/2/myself"))
	code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", map[string]string{"url": testSite}, "tok-1"))
	if code != 400 || !strings.Contains(raw, "email") {
		t.Fatalf("got %d %s", code, raw)
	}
	if d.count() != 0 {
		t.Fatalf("requests were made: %+v", d.requests())
	}
	a.nothingSaved(t)
}

// A name that cannot be saved is refused before any lookup or probe is sent.
func TestFromTemplateNameRefusedBeforeAnyRequest(t *testing.T) {
	a := newTokenRoutes(t)
	d := a.stubDetect(t, atlassianAnswers("acme.atlassian.net/rest/api/2/myself"))
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields(), "tok-1")); code != 201 {
		t.Fatalf("setup: %d %s", code, raw)
	}
	before := d.count()
	for _, c := range []struct {
		name string
		want int
		kind string // "" detects; a named kind skips the probes but may look up
	}{
		{"atl", 409, ""}, {"atl", 409, "jira-scoped"},
		{"Bad Name", 400, ""}, {"Bad Name", 400, "jira-scoped"}, {"-x", 400, ""}, {strings.Repeat("a", 64), 400, ""},
	} {
		fields := atlassianFields()
		if c.kind != "" {
			fields["kind"] = c.kind
		}
		code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", c.name, fields, "tok-2"))
		if code != c.want {
			t.Fatalf("%q kind %q: got %d %s, want %d", c.name, c.kind, code, raw, c.want)
		}
		if n := d.count(); n != before {
			t.Fatalf("%q kind %q: %d requests were made after the name was refused: %+v", c.name, c.kind, n-before, d.requests()[before:])
		}
	}
	if got := a.fx.file(t).StaticTokens; len(got) != 1 {
		t.Fatalf("saved: %+v", got)
	}
}

func TestFromTemplateSentryWarning(t *testing.T) {
	a := newTokenRoutes(t)
	code, m, raw := a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "sen", map[string]string{"region": "eu"}, "sntrys_abc"))
	if code != 201 {
		t.Fatalf("got %d %s", code, raw)
	}
	w, _ := m["warnings"].([]any)
	if len(w) != 1 || !strings.Contains(w[0].(string), "organization token") {
		t.Fatalf("warnings: %s", raw)
	}
	if _, has := m["kind"]; has {
		t.Fatalf("a recipe without kinds replied with a kind: %s", raw)
	}
	if strings.Contains(raw, "sntrys_abc") {
		t.Fatalf("the reply carries the value: %s", raw)
	}
	// A token that earns no warning gets none, and the saved value is kept.
	code, m, raw = a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "sen2", map[string]string{"region": "eu"}, "sntryu_abc"))
	if _, has := m["warnings"]; code != 201 || has {
		t.Fatalf("got %d %s", code, raw)
	}
	if string(a.fx.vals.m["sen"]) != "sntrys_abc" {
		t.Fatalf("a warning must not refuse or change the value: %v", a.fx.vals.m)
	}
}

// The probe is made with exactly the bytes that are stored: a value pasted with
// a trailing newline is stored verbatim (TestTrailingNewlineVerbatim), so it is
// probed verbatim.
func TestFromTemplateProbeSendsStoredBytes(t *testing.T) {
	a := newTokenRoutes(t)
	d := a.stubDetect(t, atlassianAnswers("acme.atlassian.net/rest/api/2/myself"))
	code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields(), "tok\n"))
	if code != 201 {
		t.Fatalf("got %d %s", code, raw)
	}
	stored := string(a.fx.vals.m["atl"])
	if stored != "tok\n" {
		t.Fatalf("stored %q", stored)
	}
	p := d.probes()
	if len(p) == 0 || p[0].Auth != basic(testEmail, stored) {
		t.Fatalf("probes %+v, want the header for %q", p, stored)
	}
}

// failDetectedRec fails the detection rows only, so the save itself would work.
type failDetectedRec struct{ inner *fakeCredRec }

func (f failDetectedRec) RecordCred(e broker.CredEvent) error {
	if e.Action == broker.CredDetected {
		return errors.New("audit disk full")
	}
	return f.inner.RecordCred(e)
}

func TestFromTemplateAuditFailureSavesNothing(t *testing.T) {
	a := newTokenRoutes(t)
	a.srv.CredAudit = failDetectedRec{a.fx.rec}
	d := a.stubDetect(t, atlassianAnswers("acme.atlassian.net/rest/api/2/myself"))
	code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields(), "tok-1"))
	if code != 500 {
		t.Fatalf("got %d %s", code, raw)
	}
	if strings.Contains(raw, "disk full") || strings.Contains(raw, "tok-1") {
		t.Fatalf("the reply says too much: %s", raw)
	}
	a.nothingSaved(t)
	if len(d.probes()) != 0 {
		t.Fatalf("a probe was made after the lookup could not be audited: %v", d.probes())
	}
	// No recorder at all fails closed too.
	b := newTokenRoutes(t)
	b.srv.CredAudit = nil
	b.stubDetect(t, atlassianAnswers("acme.atlassian.net/rest/api/2/myself"))
	if code, _, raw := b.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields(), "tok-1")); code != 500 {
		t.Fatalf("no recorder: %d %s", code, raw)
	}
	b.nothingSaved(t)
}

func TestFromTemplateDetectWithoutAClientIs500(t *testing.T) {
	a := newTokenRoutes(t)
	code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields(), "tok-1"))
	if code != 500 {
		t.Fatalf("got %d %s", code, raw)
	}
	a.nothingSaved(t)
}

func TestFromEntryDetects(t *testing.T) {
	a := newTokenRoutes(t)
	a.srv.Library = shippedLibrary()
	a.stubDetect(t, atlassianAnswers("api.atlassian.com/ex/confluence/"+testCloudID+"/wiki/api/v2/pages"))
	code, m, raw := a.call("POST", pathTokens+"/from-template", fromEntry("atlassian", "", "atl", atlassianFields(), "tok-1"))
	if code != 201 || m["kind"] != "confluence-scoped" {
		t.Fatalf("got %d %s", code, raw)
	}
	if got := a.fx.file(t).StaticTokens; len(got) != 1 || got[0].Kind != "confluence-scoped" || got[0].Template != "atlassian" {
		t.Fatalf("saved: %+v", got)
	}
	// Refusal shape on the entry path too.
	b := newTokenRoutes(t)
	b.srv.Library = shippedLibrary()
	b.stubDetect(t, atlassianAnswers())
	code, m, raw = b.call("POST", pathTokens+"/from-template", fromEntry("atlassian", "", "atl", atlassianFields(), "tok-1"))
	if _, has := m["detect"]; code != 422 || !has {
		t.Fatalf("got %d %s", code, raw)
	}
	b.nothingSaved(t)
}

// ---- #460: replacing a token's value finds its kind again ----

const (
	classicOK = "acme.atlassian.net/rest/api/2/myself"
	jiraOK    = "api.atlassian.com/ex/jira/" + testCloudID + "/rest/api/2/myself"
)

// atlassianToken creates the token "atl" as the kind the stub answers for and
// returns its saved entry.
func (a *tokenRoutes) atlassianToken(t *testing.T, ok string) config.StaticToken {
	t.Helper()
	a.stubDetect(t, atlassianAnswers(ok))
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields(), "tok-1")); code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	return a.fx.file(t).StaticTokens[0]
}

func (a *tokenRoutes) edit(t *testing.T, e config.StaticToken, value any) (int, map[string]any, string) {
	t.Helper()
	body := map[string]any{"entry": e}
	if value != nil {
		body["value"] = value
	}
	return a.call("PUT", pathTokens+"/"+e.Name, jsonBody(t, body))
}

// untouched fails unless the saved entry and value are exactly what they were.
func (a *tokenRoutes) untouched(t *testing.T, want config.StaticToken, value string) {
	t.Helper()
	got := a.fx.file(t).StaticTokens
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("the entry changed:\n got %+v\nwant %+v", got, want)
	}
	if string(a.fx.vals.m[want.Name]) != value {
		t.Fatalf("the value changed: %q, want %q", a.fx.vals.m[want.Name], value)
	}
}

func TestEditSameKindKeeps(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, classicOK)
	d := a.stubDetect(t, atlassianAnswers(classicOK))
	e := cur.Clone()
	e.Label, e.Prod, e.Description = "Work", true, "rotated"
	code, m, raw := a.edit(t, e, "tok-2")
	if code != 200 {
		t.Fatalf("got %d %s", code, raw)
	}
	if _, has := m["kind_changed"]; has {
		t.Fatalf("the kind did not change: %s", raw)
	}
	got := a.fx.file(t).StaticTokens[0]
	want := cur.Clone()
	want.Label, want.Prod, want.Description = "Work", true, "rotated"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if string(a.fx.vals.m["atl"]) != "tok-2" {
		t.Fatalf("value %q", a.fx.vals.m["atl"])
	}
	p := d.probes()
	if len(p) == 0 || p[0].Auth != basic(testEmail, "tok-2") {
		t.Fatalf("the new value was not what was probed: %+v", p)
	}
	if strings.Contains(raw, "tok-2") {
		t.Fatalf("the reply carries the value: %s", raw)
	}
}

func TestEditSwitchesClassicToScoped(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, classicOK)
	rec := a.fx.rec // the manager's and the detector's recorder
	before := len(rec.events)
	a.stubDetect(t, atlassianAnswers(jiraOK))
	e := cur.Clone()
	e.Label, e.Prod, e.Description = "Work", true, "rotated"
	code, m, raw := a.edit(t, e, "tok-2")
	if code != 200 || m["kind_changed"] != "Classic API token → Scoped API token for Jira" {
		t.Fatalf("got %d %s", code, raw)
	}
	if names, _ := m["names"].([]any); len(names) != 1 || names[0] != "atl" {
		t.Fatalf("names: %s", raw)
	}
	got := a.fx.file(t).StaticTokens
	if len(got) != 1 {
		t.Fatalf("saved: %+v", got)
	}
	g := got[0]
	if g.Name != "atl" || g.Kind != "jira-scoped" || g.Template != "atlassian" || g.Provider != "atlassian" ||
		g.Label != "Work" || !g.Prod || g.Description != "rotated" || g.Value != cur.Value {
		t.Fatalf("saved %+v", g)
	}
	if !slices.Equal(g.Env, []string{"JIRA_API_TOKEN"}) || len(g.Egress) != 1 || g.Egress[0].Host != "api.atlassian.com" {
		t.Fatalf("env/egress %v %v", g.Env, g.Egress)
	}
	wantCfg := map[string]string{"ATLASSIAN_SITE_URL": testSite, "JIRA_USERNAME": testEmail,
		"JIRA_URL": "https://api.atlassian.com/ex/jira/" + testCloudID}
	if !maps.Equal(g.ConfigEnv, wantCfg) {
		t.Fatalf("config %v, want %v", g.ConfigEnv, wantCfg)
	}
	if string(a.fx.vals.m["atl"]) != "tok-2" {
		t.Fatalf("value %q", a.fx.vals.m["atl"])
	}
	// One update row for the save, and no value anywhere in the audit.
	var updates int
	for _, ev := range rec.events[before:] {
		if ev.Action == broker.CredUpdated && ev.Name == "atl" {
			updates++
		}
		if strings.Contains(ev.Detail, "tok-") {
			t.Fatalf("audit carries a value: %+v", ev)
		}
	}
	if updates != 1 {
		t.Fatalf("update rows = %d: %+v", updates, rec.events)
	}
	if strings.Contains(raw, "tok-2") {
		t.Fatalf("the reply carries the value: %s", raw)
	}
	// credentials.json is at version 2 now that a token has a kind.
	if b := a.fx.fileBytes(t); !strings.Contains(b, `"jira-scoped"`) || !strings.Contains(b, `"version": 2`) && !strings.Contains(b, `"version":2`) {
		t.Fatalf("file: %s", b)
	}
}

func TestEditSwitchesScopedToClassic(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, jiraOK)
	if cur.Kind != "jira-scoped" {
		t.Fatalf("setup: %+v", cur)
	}
	a.stubDetect(t, atlassianAnswers(classicOK))
	code, m, raw := a.edit(t, cur, "tok-2")
	if code != 200 || m["kind_changed"] != "Scoped API token for Jira → Classic API token" {
		t.Fatalf("got %d %s", code, raw)
	}
	g := a.fx.file(t).StaticTokens[0]
	if g.Kind != "" || !slices.Equal(g.Env, []string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"}) ||
		g.ConfigEnv["CONFLUENCE_URL"] != testSite+"/wiki" || g.ConfigEnv["JIRA_URL"] != testSite ||
		g.Egress[0].Host != "acme.atlassian.net" {
		t.Fatalf("saved %+v", g)
	}
}

func TestEditDetectFailsKeepsOldValue(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, classicOK)
	d := a.stubDetect(t, func(host, path string) (int, string) {
		if path == "/_edge/tenant_info" {
			return 200, `{"cloudId":"` + testCloudID + `"}`
		}
		return 401, "body must never be shown"
	})
	e := cur.Clone()
	e.Label = "changed label"
	code, m, raw := a.edit(t, e, "tok-bad")
	if code != 422 {
		t.Fatalf("got %d %s", code, raw)
	}
	det, _ := m["detect"].(map[string]any)
	outs, _ := det["outcomes"].([]any)
	if len(outs) == 0 || m["error"] != outs[0] {
		t.Fatalf("shape: %s", raw)
	}
	if strings.Contains(raw, "tok-bad") || strings.Contains(raw, "must never be shown") {
		t.Fatalf("the reply carries a value or a body: %s", raw)
	}
	a.untouched(t, cur, "tok-1")
	if len(d.probes()) != 4 { // every kind was tried
		t.Fatalf("probes: %v", d.probes())
	}
}

func TestEditPreRecipeTokenNoDetection(t *testing.T) {
	// No site and no email on record: edited as before, with no request.
	for name, seed := range map[string]config.StaticToken{
		"classic with no rows": {Name: "atl", Provider: "atlassian", Template: "atlassian", Env: []string{"JIRA_API_TOKEN"},
			Egress: []config.TokenEgress{{Host: "acme.atlassian.net"}}},
		// A scoped token without ATLASSIAN_SITE_URL has no site: its own kind's
		// rows hold only api.atlassian.com, which is not one.
		"scoped without a site row": {Name: "atl", Provider: "atlassian", Template: "atlassian", Kind: "jira-scoped",
			Env: []string{"JIRA_API_TOKEN"}, Egress: []config.TokenEgress{{Host: "api.atlassian.com"}},
			ConfigEnv: map[string]string{"JIRA_URL": "https://api.atlassian.com/ex/jira/" + testCloudID, "JIRA_USERNAME": testEmail}},
	} {
		a := newTokenRoutes(t)
		if err := a.fx.cm.PutTokens([]config.StaticToken{seed}, map[string][]byte{"atl": []byte("old")}, true); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		d := a.stubDetect(t, atlassianAnswers(classicOK))
		cur := a.fx.file(t).StaticTokens[0]
		e := cur.Clone()
		e.Label = "renamed"
		if code, _, raw := a.edit(t, e, "new"); code != 200 {
			t.Fatalf("%s: %d %s", name, code, raw)
		}
		if d.count() != 0 {
			t.Fatalf("%s: requests were made: %+v", name, d.requests())
		}
		got := a.fx.file(t).StaticTokens[0]
		want := cur.Clone()
		want.Label = "renamed"
		if !reflect.DeepEqual(got, want) || string(a.fx.vals.m["atl"]) != "new" {
			t.Fatalf("%s: got %+v value %q", name, got, a.fx.vals.m["atl"])
		}
	}
}

func TestEditLabelOnlyMakesNoRequest(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, classicOK)
	d := a.stubDetect(t, atlassianAnswers(classicOK))
	e := cur.Clone()
	e.Label = "Work"
	if code, _, raw := a.edit(t, e, nil); code != 200 {
		t.Fatalf("got %d %s", code, raw)
	}
	if d.count() != 0 {
		t.Fatalf("requests were made: %+v", d.requests())
	}
	if string(a.fx.vals.m["atl"]) != "tok-1" || a.fx.file(t).StaticTokens[0].Label != "Work" {
		t.Fatal("a label-only edit changed the value or lost the label")
	}
}

func TestEditClientProviderChangeStillLocked(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, classicOK)
	d := a.stubDetect(t, atlassianAnswers(jiraOK))
	for name, mut := range map[string]func(*config.StaticToken){
		"env":      func(e *config.StaticToken) { e.Env = []string{"OTHER_TOKEN"} },
		"config":   func(e *config.StaticToken) { e.ConfigEnv = map[string]string{"JIRA_URL": "https://evil.example"} },
		"egress":   func(e *config.StaticToken) { e.Egress = append(e.Egress, config.TokenEgress{Host: "evil.example"}) },
		"provider": func(e *config.StaticToken) { e.Provider = "other" },
		"template": func(e *config.StaticToken) { e.Template = "sentry" },
		"kind":     func(e *config.StaticToken) { e.Kind = "jira-scoped" },
	} {
		bad := cur.Clone()
		mut(&bad)
		for _, value := range []any{nil, "tok-2"} {
			code, _, raw := a.edit(t, bad, value)
			if code != 400 {
				t.Errorf("%s (value %v): %d %s", name, value, code, raw)
			}
		}
	}
	if d.count() != 0 {
		t.Fatalf("a refused edit made requests: %+v", d.requests())
	}
	a.untouched(t, cur, "tok-1")
	// The rebuild is not reachable by naming the kind in the body either.
	hand := cur.Clone()
	hand.Kind = "jira-scoped"
	hand.Env, hand.Egress = []string{"JIRA_API_TOKEN"}, []config.TokenEgress{{Host: "api.atlassian.com"}}
	if code, _, raw := a.edit(t, hand, "tok-2"); code != 400 {
		t.Fatalf("hand-built scoped edit: %d %s", code, raw)
	}
	a.untouched(t, cur, "tok-1")
}

func TestEditDetectAuditFailureKeepsEverything(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, classicOK)
	a.srv.CredAudit = failDetectedRec{a.fx.rec}
	d := a.stubDetect(t, atlassianAnswers(jiraOK))
	code, _, raw := a.edit(t, cur, "tok-2")
	if code != 500 || strings.Contains(raw, "disk full") || strings.Contains(raw, "tok-2") {
		t.Fatalf("got %d %s", code, raw)
	}
	if len(d.probes()) != 0 {
		t.Fatalf("a probe was made after the lookup could not be audited: %v", d.probes())
	}
	a.untouched(t, cur, "tok-1")
}

func TestEditWithoutADetectorClientIs500(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, classicOK)
	a.srv.TokenDetect = tokendetect.Detector{}
	if code, _, raw := a.edit(t, cur, "tok-2"); code != 500 {
		t.Fatalf("got %d %s", code, raw)
	}
	a.untouched(t, cur, "tok-1")
}

func TestEditPrefixWarning(t *testing.T) {
	a := newTokenRoutes(t)
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "sen", map[string]string{"region": "eu"}, "sntryu_abc")); code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	cur := a.fx.file(t).StaticTokens[0]
	code, m, raw := a.edit(t, cur, "sntrys_abc")
	if code != 200 {
		t.Fatalf("got %d %s", code, raw)
	}
	w, _ := m["warnings"].([]any)
	if len(w) != 1 || !strings.Contains(w[0].(string), "organization token") || strings.Contains(raw, "sntrys_abc") {
		t.Fatalf("warnings: %s", raw)
	}
	if string(a.fx.vals.m["sen"]) != "sntrys_abc" {
		t.Fatalf("a warning must not refuse the value: %v", a.fx.vals.m)
	}
	// No warning, none in the reply.
	if code, m, raw := a.edit(t, cur, "sntryu_def"); code != 200 || m["warnings"] != nil {
		t.Fatalf("got %d %s", code, raw)
	}
}

func TestEditRefusesAValueBeforeAnyRequest(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, classicOK)
	d := a.stubDetect(t, atlassianAnswers(jiraOK))
	if code, _, raw := a.edit(t, cur, ""); code != 400 {
		t.Fatalf("empty: %d %s", code, raw)
	}
	if code, _, raw := a.edit(t, cur, strings.Repeat("x", secretstore.MaxValueBytes+1)); code != 413 {
		t.Fatalf("large: %d %s", code, raw)
	}
	if d.count() != 0 {
		t.Fatalf("requests were made: %+v", d.requests())
	}
	a.untouched(t, cur, "tok-1")
}

// A scoped token on a custom domain (the cloud ID typed at create) is rotated:
// the cloud ID is read back from the token's own config, so nothing is asked
// for and no lookup is made.
func TestEditRecoversTheStoredCloudID(t *testing.T) {
	for name, site := range map[string]string{"custom domain": "https://jira.example.com", "atlassian.net": testSite} {
		a := newTokenRoutes(t)
		a.stubDetect(t, atlassianAnswers())
		fields := atlassianFields("kind", "jira-scoped", "cloud_id", testCloudID)
		fields["url"] = site
		if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", fields, "tok-1")); code != 201 {
			t.Fatalf("%s create: %d %s", name, code, raw)
		}
		cur := a.fx.file(t).StaticTokens[0]
		d := a.stubDetect(t, atlassianAnswers(jiraOK))
		code, m, raw := a.edit(t, cur, "tok-2")
		if code != 200 || m["kind_changed"] != nil {
			t.Fatalf("%s: got %d %s", name, code, raw)
		}
		var sawJira bool
		for _, r := range d.requests() {
			if r.Path == "/_edge/tenant_info" {
				t.Fatalf("%s: a lookup was made: %+v", name, d.requests())
			}
			if r.Host == "api.atlassian.com" {
				sawJira = sawJira || r.Path == "/ex/jira/"+testCloudID+"/rest/api/2/myself"
			}
		}
		if !sawJira {
			t.Fatalf("%s: no probe of the jira path: %+v", name, d.requests())
		}
		want := cur.Clone()
		if got := a.fx.file(t).StaticTokens[0]; !reflect.DeepEqual(got, want) || string(a.fx.vals.m["atl"]) != "tok-2" {
			t.Fatalf("%s: got %+v value %q", name, got, a.fx.vals.m["atl"])
		}
	}
}

// The switch from one scoped kind to the other on the same site reuses the
// stored cloud ID.
func TestEditScopedSwitchReusesCloudID(t *testing.T) {
	a := newTokenRoutes(t)
	a.stubDetect(t, atlassianAnswers())
	fields := atlassianFields("kind", "jira-scoped", "cloud_id", testCloudID)
	fields["url"] = "https://jira.example.com"
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", fields, "tok-1")); code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	cur := a.fx.file(t).StaticTokens[0]
	a.stubDetect(t, atlassianAnswers("api.atlassian.com/ex/confluence/"+testCloudID+"/wiki/api/v2/pages"))
	code, m, raw := a.edit(t, cur, "tok-2")
	if code != 200 || m["kind_changed"] != "Scoped API token for Jira → Scoped API token for Confluence" {
		t.Fatalf("got %d %s", code, raw)
	}
	g := a.fx.file(t).StaticTokens[0]
	if g.Kind != "confluence-scoped" || g.ConfigEnv["CONFLUENCE_URL"] != "https://api.atlassian.com/ex/confluence/"+testCloudID+"/wiki" {
		t.Fatalf("saved %+v", g)
	}
}

// The limit that stays: a classic token on a custom domain has no cloud ID on
// record, so a scoped replacement cannot be told apart and is refused with the
// cloud ID asked for. The old value is kept.
func TestEditClassicOnCustomDomainToScopedAsksForCloudID(t *testing.T) {
	a := newTokenRoutes(t)
	a.stubDetect(t, atlassianAnswers("jira.example.com/rest/api/2/myself"))
	fields := atlassianFields()
	fields["url"] = "https://jira.example.com"
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", fields, "tok-1")); code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	cur := a.fx.file(t).StaticTokens[0]
	a.stubDetect(t, atlassianAnswers(jiraOK))
	code, m, raw := a.edit(t, cur, "tok-2")
	det, _ := m["detect"].(map[string]any)
	ask, _ := det["ask"].([]any)
	if code != 422 || len(ask) != 1 || ask[0] != "cloud_id" {
		t.Fatalf("got %d %s", code, raw)
	}
	a.untouched(t, cur, "tok-1")
}

// warnRows are the audit rows that count a prefix warning (#460 spec 5.7).
func warnRows(rec *fakeCredRec) []broker.CredEvent {
	var out []broker.CredEvent
	for _, e := range rec.events {
		if e.Action == broker.CredDetected && strings.HasPrefix(e.Detail, "warning ") {
			out = append(out, e)
		}
	}
	return out
}

func TestWarningAuditedOnCreate(t *testing.T) {
	a := newTokenRoutes(t)
	rec := &fakeCredRec{}
	a.srv.CredAudit = rec
	sen := map[string]string{"region": "eu"}
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "sen", sen, "sntrys_abc")); code != 201 {
		t.Fatalf("got %d %s", code, raw)
	}
	rows := warnRows(rec)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rec.events)
	}
	e := rows[0]
	if e.Kind != "token" || e.Name != "sen" || e.Actor != storeActor || e.Detail != "warning prefix=sntrys_" {
		t.Fatalf("row = %+v", e)
	}
	if strings.Contains(e.Detail, "abc") {
		t.Fatalf("the row carries the value: %q", e.Detail)
	}
	// A save without a warning leaves no row.
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "sen2", sen, "sntryu_abc")); code != 201 {
		t.Fatalf("got %d %s", code, raw)
	}
	if len(warnRows(rec)) != 1 {
		t.Fatalf("rows = %+v", rec.events)
	}
	// A refused save (the name is taken) leaves none.
	if code, _, _ := a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "sen", sen, "sntrys_def")); code == 201 {
		t.Fatal("the second save of a name was not refused")
	}
	if len(warnRows(rec)) != 1 {
		t.Fatalf("a refused save left a row: %+v", rec.events)
	}
}

func TestWarningAuditedOnEdit(t *testing.T) {
	a := newTokenRoutes(t)
	rec := &fakeCredRec{}
	a.srv.CredAudit = rec
	if code, _, raw := a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "sen", map[string]string{"region": "eu"}, "sntryu_abc")); code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	cur := a.fx.file(t).StaticTokens[0]
	if code, _, raw := a.edit(t, cur, "sntrys_abc"); code != 200 {
		t.Fatalf("got %d %s", code, raw)
	}
	rows := warnRows(rec)
	if len(rows) != 1 || rows[0].Name != "sen" || rows[0].Detail != "warning prefix=sntrys_" {
		t.Fatalf("rows = %+v", rec.events)
	}
	// An edit with no warning, and one the store refuses, add none.
	if code, _, raw := a.edit(t, cur, "sntryu_def"); code != 200 {
		t.Fatalf("got %d %s", code, raw)
	}
	bad := cur
	bad.Provider = "other"
	if code, _, _ := a.edit(t, bad, "sntrys_ghi"); code == 200 {
		t.Fatal("an edit of the provider was not refused")
	}
	if len(warnRows(rec)) != 1 {
		t.Fatalf("rows = %+v", rec.events)
	}
}

// The token is saved, so a row that cannot be written does not fail the save.
func TestWarningAuditFailureKeepsTheSave(t *testing.T) {
	a := newTokenRoutes(t)
	a.srv.CredAudit = failDetectedRec{a.fx.rec}
	code, m, raw := a.call("POST", pathTokens+"/from-template", fromTpl("sentry", "sen", map[string]string{"region": "eu"}, "sntrys_abc"))
	if code != 201 || m["warnings"] == nil {
		t.Fatalf("got %d %s", code, raw)
	}
	if string(a.fx.vals.m["sen"]) != "sntrys_abc" {
		t.Fatalf("not saved: %v", a.fx.vals.m)
	}
}

// ---- #460 rework: a rotation never dead-ends when the check gets no answer ----

// failHosts makes the detection client fail, as a transport error of the given
// class, for each host in down, and leaves the others to the stub.
func (a *tokenRoutes) failHosts(err error, down ...string) {
	inner := a.srv.TokenDetect.Client
	a.srv.TokenDetect.Client = func(host string) *http.Client {
		if slices.Contains(down, host) {
			return &http.Client{Transport: failingTransport{err}}
		}
		return inner(host)
	}
}

type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// checkUnchecked fails unless the edit saved the new value under the same entry
// (kind, env, egress as before) and said it was not checked.
func (a *tokenRoutes) checkUnchecked(t *testing.T, code int, m map[string]any, raw string, cur config.StaticToken, closing string) {
	t.Helper()
	if code != 200 {
		t.Fatalf("got %d %s", code, raw)
	}
	if _, has := m["kind_changed"]; has {
		t.Fatalf("the kind did not change: %s", raw)
	}
	lines, _ := m["unchecked"].([]any)
	if len(lines) != 1 || lines[0] != closing {
		t.Fatalf("unchecked = %v, want exactly [%q] (%s)", lines, closing, raw)
	}
	for _, advice := range []string{"choose the kind yourself", "enter it yourself", "Cloud ID"} {
		if strings.Contains(raw, advice) {
			t.Fatalf("the edit form is told %q, which it cannot act on: %s", advice, raw)
		}
	}
	if got := a.fx.file(t).StaticTokens; len(got) != 1 || !reflect.DeepEqual(got[0], cur) {
		t.Fatalf("the entry changed:\n got %+v\nwant %+v", got, cur)
	}
	if string(a.fx.vals.m[cur.Name]) != "tok-2" {
		t.Fatalf("the value was not replaced: %q", a.fx.vals.m[cur.Name])
	}
	if strings.Contains(raw, "tok-2") || strings.Contains(raw, "must never be shown") {
		t.Fatalf("the reply carries a value or a body: %s", raw)
	}
}

func TestEditNoAnswerSavesUncheckedWhenUnreachable(t *testing.T) {
	for name, cause := range map[string]error{
		"refused":  errors.New("connection refused"),
		"deadline": context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			a := newTokenRoutes(t)
			cur := a.atlassianToken(t, classicOK)
			rec := a.fx.rec
			before := len(rec.events)
			a.stubDetect(t, atlassianAnswers(classicOK))
			a.failHosts(cause, "acme.atlassian.net", "api.atlassian.com")
			code, m, raw := a.edit(t, cur, "tok-2")
			// The lookup failed too, so no scoped kind was tried: only the site was asked.
			a.checkUnchecked(t, code, m, raw, cur, "Could not check the new value on acme.atlassian.net; it is saved as a Classic API token like before.")
			var probes int
			for _, ev := range rec.events[before:] {
				if ev.Action == broker.CredDetected && strings.HasPrefix(ev.Detail, "probe ") {
					probes++
				}
			}
			if probes == 0 {
				t.Fatalf("no audit row for the probes: %+v", rec.events[before:])
			}
		})
	}
}

func TestEditNoAnswerSavesUncheckedOn503(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, classicOK)
	a.stubDetect(t, func(host, path string) (int, string) {
		if path == "/_edge/tenant_info" {
			return 200, `{"cloudId":"` + testCloudID + `"}`
		}
		return 503, "must never be shown"
	})
	code, m, raw := a.edit(t, cur, "tok-2")
	a.checkUnchecked(t, code, m, raw, cur, "Could not check the new value on acme.atlassian.net and api.atlassian.com; it is saved as a Classic API token like before.")
}

func TestEditAnswered401OnTheStoredKindStaysRefused(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, classicOK)
	// The site answers 401 (a wrong token); the gateway being down changes nothing.
	a.stubDetect(t, atlassianAnswers())
	a.failHosts(errors.New("connection refused"), "api.atlassian.com")
	code, m, raw := a.edit(t, cur, "tok-bad")
	if code != 422 {
		t.Fatalf("got %d %s", code, raw)
	}
	if _, has := m["unchecked"]; has {
		t.Fatalf("a refused value is not saved unchecked: %s", raw)
	}
	a.untouched(t, cur, "tok-1")
	// The edit form has no kind control: no line tells the user to choose one.
	det, _ := m["detect"].(map[string]any)
	outs, _ := det["outcomes"].([]any)
	if len(outs) == 0 {
		t.Fatalf("no outcome lines: %s", raw)
	}
	for _, advice := range []string{tokendetect.AdviceChooseKind, tokendetect.AdviceEnterIt, "yourself"} {
		if strings.Contains(raw, advice) {
			t.Fatalf("the edit 422 carries %q: %s", advice, raw)
		}
	}
	if det["other_kind"] != true || !strings.Contains(raw, "could not reach api.atlassian.com") {
		t.Fatalf("other_kind / the host line missing: %s", raw)
	}
	if m["error"] != outs[0] {
		t.Fatalf("error %v is not the first line %v", m["error"], outs[0])
	}
}

// The create path keeps its advice: the form has a Choose... select and the fields to ask for.
func TestCreateKeepsTheAdviceTheEditDrops(t *testing.T) {
	a := newTokenRoutes(t)
	a.stubDetect(t, atlassianAnswers())
	a.failHosts(errors.New("connection refused"), "api.atlassian.com")
	code, m, raw := a.call("POST", pathTokens+"/from-template", fromTpl("atlassian", "atl", atlassianFields(), "tok-1"))
	if code != 422 {
		t.Fatalf("got %d %s", code, raw)
	}
	det, _ := m["detect"].(map[string]any)
	if _, has := det["other_kind"]; has {
		t.Fatalf("create replies carry no other_kind: %s", raw)
	}
	if !strings.Contains(raw, "could not reach api.atlassian.com"+tokendetect.AdviceChooseKind) {
		t.Fatalf("the create line lost its advice: %s", raw)
	}
}

func TestEditScopedGatewayDownClassicRefusesSavesUncheckedAsScoped(t *testing.T) {
	a := newTokenRoutes(t)
	cur := a.atlassianToken(t, jiraOK)
	if cur.Kind != "jira-scoped" {
		t.Fatalf("setup: %+v", cur)
	}
	// The classic site answers 401 (as it does for any scoped token); the
	// gateway, the stored kind's only host, times out.
	a.stubDetect(t, atlassianAnswers())
	a.failHosts(context.DeadlineExceeded, "api.atlassian.com")
	code, m, raw := a.edit(t, cur, "tok-2")
	a.checkUnchecked(t, code, m, raw, cur, "Could not check the new value on api.atlassian.com; it is saved as a Scoped API token for Jira like before.")
}

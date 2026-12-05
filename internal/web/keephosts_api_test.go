package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
)

type keepHostsFixture struct {
	s     *Server
	audit *egress.Audit
	now   time.Time
}

type keepHostsReply struct {
	Hosts []struct {
		Host  string `json:"host"`
		Count int    `json:"count"`
		Last  string `json:"last"`
	} `json:"hosts"`
	History   bool `json:"history"`
	Truncated bool `json:"truncated"`
}

// keepHostsAPI is a Server with profiles "p" and "q" over a real egress audit
// store, which holds rows for sessions p-1 and q-1.
func keepHostsAPI(t *testing.T) keepHostsFixture {
	t.Helper()
	a, err := egress.OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	pm := NewProfileManager([]config.AgentConfig{{Name: "p", Bin: "claude"}, {Name: "q", Bin: "claude"}}, nil, "", nil,
		newFakeStore(), func([]config.AgentConfig) {})
	s := &Server{AllowedHosts: []string{"example.com"}, API: &API{Sessions: &mockSvc{}}, Terminal: http.NotFoundHandler(),
		Profiles: pm, KeepHosts: a}
	return keepHostsFixture{s: s, audit: a, now: time.Now().Truncate(time.Second)}
}

func (f keepHostsFixture) row(t *testing.T, ago time.Duration, session, host string, o egress.Outcome) {
	t.Helper()
	if err := f.audit.Record(egress.Row{Time: f.now.Add(-ago), SessionID: session, Host: host, Port: 443, Outcome: o}); err != nil {
		t.Fatal(err)
	}
}

func keepHostsPost(s *Server, profile, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.handleProfile(rec, httptest.NewRequest("POST", "/api/profiles/"+profile+"/keep-hosts", strings.NewReader(body)))
	return rec
}

func decodeKeepHosts(t *testing.T, rec *httptest.ResponseRecorder) keepHostsReply {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var out keepHostsReply
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("reply %q: %v", rec.Body, err)
	}
	return out
}

func TestKeepHostsReply(t *testing.T) {
	f := keepHostsAPI(t)
	f.row(t, time.Hour, "p-1", "a.example.org", egress.OutcomeAllowed)
	f.row(t, 2*time.Hour, "p-1", "a.example.org", egress.OutcomeAllowedPrivate)
	f.row(t, 3*time.Hour, "p-2", "b.example.org", egress.OutcomeAllowed)
	f.row(t, 3*time.Hour, "p-2", "api.anthropic.com", egress.OutcomeAllowed) // already reachable
	f.row(t, 3*time.Hour, "q-1", "q.example.org", egress.OutcomeAllowed)     // another project
	f.row(t, 3*time.Hour, "p-1", "denied.example.org", egress.OutcomeDenied)
	rec := keepHostsPost(f.s, "p", `{"name":"p","bin":"claude"}`)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"hosts", "history", "truncated"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("reply %s has no %q", rec.Body, k)
		}
	}
	if len(raw) != 3 {
		t.Errorf("reply %s has %d keys, want 3", rec.Body, len(raw))
	}
	out := decodeKeepHosts(t, rec)
	if !out.History || out.Truncated {
		t.Errorf("history %v truncated %v, want true, false", out.History, out.Truncated)
	}
	if len(out.Hosts) != 2 || out.Hosts[0].Host != "a.example.org" || out.Hosts[0].Count != 2 ||
		out.Hosts[1].Host != "b.example.org" || out.Hosts[1].Count != 1 {
		t.Fatalf("hosts = %+v, want a.example.org x2 then b.example.org x1", out.Hosts)
	}
	last, err := time.Parse(time.RFC3339, out.Hosts[0].Last)
	if err != nil || !last.Equal(f.now.Add(-time.Hour)) {
		t.Errorf("last = %q (%v), want %v", out.Hosts[0].Last, err, f.now.Add(-time.Hour))
	}
}

// The draft's own bindings decide what is already reachable.
func TestKeepHostsDraftBindings(t *testing.T) {
	f := keepHostsAPI(t)
	f.s.Profiles.SetStaticTokens([]config.StaticToken{{Name: "tk", Egress: []config.TokenEgress{{Host: "tok.example.io"}}}})
	f.s.Profiles.SetAWSConnections([]config.AWSConnection{{Name: "conn", AWSBinding: config.AWSBinding{EgressAllow: []string{"*.corp.example.net"}}}})
	f.row(t, time.Hour, "p-1", "x.corp.example.net", egress.OutcomeAllowed)
	f.row(t, time.Hour, "p-1", "y.example.org", egress.OutcomeAllowed)
	f.row(t, time.Hour, "p-1", "z.example.com", egress.OutcomeAllowed)
	f.row(t, time.Hour, "p-1", "tok.example.io", egress.OutcomeAllowed)
	f.row(t, time.Hour, "p-1", "productionresultssa3.blob.core.windows.net", egress.OutcomeAllowed)

	hosts := func(body string) []string {
		var got []string
		for _, h := range decodeKeepHosts(t, keepHostsPost(f.s, "p", body)).Hosts {
			got = append(got, h.Host)
		}
		return got
	}
	if got, want := hosts(`{}`), []string{"productionresultssa3.blob.core.windows.net", "tok.example.io", "x.corp.example.net", "y.example.org", "z.example.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("no bindings: %v, want %v", got, want)
	}
	if got, want := hosts(`{"aws_connections":["conn"],"tokens":["tk"],"egress_allow":["*.example.com"]}`),
		[]string{"productionresultssa3.blob.core.windows.net", "y.example.org"}; !reflect.DeepEqual(got, want) {
		t.Errorf("conn + token + egress_allow: %v, want %v", got, want)
	}
	// GitHub bound: the Actions log shards are reachable.
	if got, want := hosts(`{"aws_connections":["nosuch"],"github":{"owners":[{"owner":"o"}]}}`),
		[]string{"tok.example.io", "x.corp.example.net", "y.example.org", "z.example.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("github (unknown connection skipped): %v, want %v", got, want)
	}
}

func TestKeepHostsUnknownProfile404(t *testing.T) {
	f := keepHostsAPI(t)
	rec := keepHostsPost(f.s, "nosuch", `{}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d: %s, want 404", rec.Code, rec.Body)
	}
}

func TestKeepHostsGETIs405(t *testing.T) {
	f := keepHostsAPI(t)
	rec := httptest.NewRecorder()
	f.s.handleProfile(rec, httptest.NewRequest("GET", "/api/profiles/p/keep-hosts", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET: %d Allow %q, want 405 POST", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestKeepHostsBadBody400(t *testing.T) {
	f := keepHostsAPI(t)
	for _, body := range []string{``, `not json`, `{"name":`} {
		if rec := keepHostsPost(f.s, "p", body); rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: %d, want 400", body, rec.Code)
		}
	}
	// 64 KiB at most, like every profile body.
	big := `{"description":"` + strings.Repeat("x", 70<<10) + `"}`
	if rec := keepHostsPost(f.s, "p", big); rec.Code != http.StatusBadRequest {
		t.Errorf("oversized body: %d, want 400", rec.Code)
	}
}

// A cookie POST from another origin never reaches the handler.
func TestKeepHostsCSRF(t *testing.T) {
	f := keepHostsAPI(t)
	f.row(t, time.Hour, "p-1", "a.example.org", egress.OutcomeAllowed)
	ck := issueCookie(t, f.s)
	h := f.s.Handler()
	do := func(origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/profiles/p/keep-hosts", strings.NewReader(`{}`))
		r.AddCookie(ck)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	if rec := do("http://evil.example"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin cookie POST: %d %s, want 403", rec.Code, rec.Body)
	}
	anon := httptest.NewRecorder()
	h.ServeHTTP(anon, httptest.NewRequest("POST", "/api/profiles/p/keep-hosts", strings.NewReader(`{}`)))
	if anon.Code == http.StatusOK {
		t.Fatalf("no cookie: %d, want a refusal", anon.Code)
	}
	if rec := do("http://example.com"); rec.Code != http.StatusOK {
		t.Fatalf("same-origin cookie POST: %d %s, want 200", rec.Code, rec.Body)
	}
}

func TestKeepHostsRetentionCaps(t *testing.T) {
	f := keepHostsAPI(t)
	f.row(t, time.Hour, "p-1", "new.example.org", egress.OutcomeAllowed)
	f.row(t, 10*24*time.Hour, "p-1", "old.example.org", egress.OutcomeAllowed)
	got := decodeKeepHosts(t, keepHostsPost(f.s, "p", `{}`))
	if len(got.Hosts) != 2 {
		t.Fatalf("no cap: %+v, want both hosts", got.Hosts)
	}
	f.s.AuditRetentionDays = 7
	got = decodeKeepHosts(t, keepHostsPost(f.s, "p", `{}`))
	if len(got.Hosts) != 1 || got.Hosts[0].Host != "new.example.org" {
		t.Fatalf("7-day retention: %+v, want only new.example.org", got.Hosts)
	}
	// A longer retention than 30 days never widens the window.
	f.row(t, 40*24*time.Hour, "p-1", "ancient.example.org", egress.OutcomeAllowed)
	f.s.AuditRetentionDays = 90
	got = decodeKeepHosts(t, keepHostsPost(f.s, "p", `{}`))
	if len(got.Hosts) != 2 {
		t.Fatalf("90-day retention: %+v, want the 30-day window", got.Hosts)
	}
}

func TestKeepHostsRoomCountsExistingAllow(t *testing.T) {
	f := keepHostsAPI(t)
	f.row(t, time.Hour, "p-1", "a.example.org", egress.OutcomeAllowed)
	f.row(t, time.Hour, "p-1", "a.example.org", egress.OutcomeAllowed)
	f.row(t, time.Hour, "p-1", "b.example.org", egress.OutcomeAllowed)
	var allow []string
	for i := 0; i < config.MaxEgressAllow-1; i++ {
		allow = append(allow, fmt.Sprintf("h%d.example.net", i))
	}
	body, _ := json.Marshal(map[string]any{"egress_allow": allow})
	got := decodeKeepHosts(t, keepHostsPost(f.s, "p", string(body)))
	if len(got.Hosts) != 1 || got.Hosts[0].Host != "a.example.org" || !got.Truncated {
		t.Fatalf("31 entries: %+v truncated %v, want a.example.org only, truncated", got.Hosts, got.Truncated)
	}
	allow = append(allow, "h31.example.net")
	body, _ = json.Marshal(map[string]any{"egress_allow": allow})
	got = decodeKeepHosts(t, keepHostsPost(f.s, "p", string(body)))
	if len(got.Hosts) != 0 || !got.Truncated || !got.History {
		t.Fatalf("32 entries: %+v truncated %v history %v, want none, truncated, history", got.Hosts, got.Truncated, got.History)
	}
}

func TestKeepHostsNoEgressLayer(t *testing.T) {
	f := keepHostsAPI(t)
	f.s.KeepHosts = nil
	rec := keepHostsPost(f.s, "p", `{}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"history":false,"hosts":[],"truncated":false}` {
		t.Fatalf("no egress layer: %d %s", rec.Code, rec.Body)
	}
}

// The route writes nothing: not the profile, not the audit.
func TestKeepHostsReadOnly(t *testing.T) {
	f := keepHostsAPI(t)
	f.row(t, time.Hour, "p-1", "a.example.org", egress.OutcomeAllowed)
	before, _ := f.s.Profiles.Get("p")
	revBefore := profileRev(before)
	all := f.s.Profiles.All()
	rec := keepHostsPost(f.s, "p", `{"name":"p","bin":"other","egress_allow":["x.example.org"],"description":"a draft"}`)
	if got := decodeKeepHosts(t, rec); len(got.Hosts) != 1 {
		t.Fatalf("hosts %+v", got.Hosts)
	}
	after, _ := f.s.Profiles.Get("p")
	if profileRev(after) != revBefore || !reflect.DeepEqual(f.s.Profiles.All(), all) {
		t.Fatal("the draft changed the stored profile")
	}
	again := decodeKeepHosts(t, keepHostsPost(f.s, "p", `{}`))
	if len(again.Hosts) != 1 || again.Hosts[0].Count != 1 {
		t.Fatalf("the audit changed: %+v", again.Hosts)
	}
}

// A profile name with SQL pattern characters never widens the read.
func TestKeepHostsNameIsLiteral(t *testing.T) {
	f := keepHostsAPI(t)
	f.s.Profiles = NewProfileManager([]config.AgentConfig{{Name: "p", Bin: "claude"}, {Name: "p%", Bin: "claude"}, {Name: "p_", Bin: "claude"}},
		nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	f.row(t, time.Hour, "p-1", "a.example.org", egress.OutcomeAllowed)
	f.row(t, time.Hour, "p%-1", "pct.example.org", egress.OutcomeAllowed)
	for name, want := range map[string]string{"p%25": "pct.example.org", "p_": "", "p": "a.example.org"} {
		rec := httptest.NewRecorder()
		f.s.handleProfile(rec, httptest.NewRequest("POST", "/api/profiles/"+name+"/keep-hosts", strings.NewReader(`{}`)))
		var got []string
		for _, h := range decodeKeepHosts(t, rec).Hosts {
			got = append(got, h.Host)
		}
		if want == "" && len(got) != 0 || want != "" && !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("profile %s: hosts %v, want [%s]", name, got, want)
		}
	}
}

package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
)

// fakeMCPPreviewer records what the route asked and answers fixed drops. Its
// drops carry a reason with a url and a token, which the reply must never show.
type fakeMCPPreviewer struct {
	calls       int
	includeUser bool
	entries     []bundle.EntryServer
	drops       []bundle.Drop
	err         error
}

func (f *fakeMCPPreviewer) PreviewMCP(includeUser bool, entries []bundle.EntryServer, _ bundle.Reach) ([]bundle.Drop, error) {
	f.calls++
	f.includeUser, f.entries = includeUser, entries
	return f.drops, f.err
}

func secretDrop() bundle.Drop {
	return bundle.Drop{Kind: "mcp", Name: "kb", Reason: "secret https://x/mcp?token=S3CRET",
		Host: "mcp.example-kb.com", Port: 443, Code: "not_allowed", Allowable: true}
}

func mcpLeftOutAPI(t *testing.T, fake *fakeMCPPreviewer) *Server {
	t.Helper()
	aws := &config.AWSBinding{SourceProfile: "sandbox-admin", RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent",
		Region: "ap-southeast-1", S3Read: []string{"example-tfstate"}, Label: "sandbox"}
	pm := NewProfileManager([]config.AgentConfig{
		{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, AWS: aws},
		{Name: "plain", Bin: "claude", Runtime: config.RuntimeBox},
		{Name: "onhost", Bin: "claude", Runtime: config.RuntimeHost, AWS: aws},
		{Name: "mcp-left-out", Bin: "claude", Runtime: config.RuntimeBox},
		{Name: "shell", Bin: "bash", Runtime: config.RuntimeBox, AWS: aws},
	}, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	pm.SetAccounts(fakeAccountsWeb{
		"inherit": {Account: account.Account{Name: "inherit", Provider: account.ProviderClaude, InheritPersonal: true}},
		"own":     {Account: account.Account{Name: "own", Provider: account.ProviderClaude}},
	})
	s := &Server{AllowedHosts: []string{"example.com"}, API: &API{Sessions: &mockSvc{}}, Terminal: http.NotFoundHandler(), Profiles: pm}
	if fake != nil { // never a typed nil in the interface
		s.MCPPreview = fake
	}
	return s
}

func mcpLeftOutGet(s *Server, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.handleProfile(rec, httptest.NewRequest("GET", "/api/profiles/"+path, nil))
	return rec
}

func TestMCPLeftOutAPIUnknownProfile404(t *testing.T) {
	s := mcpLeftOutAPI(t, &fakeMCPPreviewer{})
	if rec := mcpLeftOutGet(s, "nosuch/mcp-left-out"); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

func TestMCPLeftOutAPIMethod(t *testing.T) {
	s := mcpLeftOutAPI(t, &fakeMCPPreviewer{})
	rec := httptest.NewRecorder()
	s.handleProfile(rec, httptest.NewRequest("POST", "/api/profiles/p/mcp-left-out", strings.NewReader("{}")))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET" {
		t.Fatalf("status %d Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestMCPLeftOutAPIUnbound(t *testing.T) {
	fake := &fakeMCPPreviewer{drops: []bundle.Drop{secretDrop()}}
	s := mcpLeftOutAPI(t, fake)
	for _, name := range []string{"plain", "shell"} {
		rec := mcpLeftOutGet(s, name+"/mcp-left-out")
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Errorf("%s: status %d body %q, want 200 []", name, rec.Code, rec.Body)
		}
	}
	if fake.calls != 0 {
		t.Errorf("previewer called %d times for an unbound or non-claude profile", fake.calls)
	}
	s.MCPPreview = nil
	rec := mcpLeftOutGet(s, "p/mcp-left-out")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("no previewer: status %d body %q, want 200 []", rec.Code, rec.Body)
	}
}

// The preview answers what a Box start would leave out: the saved runtime is
// not read, since New session picks the tier per run.
func TestMCPLeftOutAPIHostSavedBoundProjectGetsTheBoxAnswer(t *testing.T) {
	fake := &fakeMCPPreviewer{drops: []bundle.Drop{secretDrop()}}
	s := mcpLeftOutAPI(t, fake)
	rec := mcpLeftOutGet(s, "onhost/mcp-left-out")
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || len(got) != 1 ||
		got[0]["name"] != "kb" || fake.calls != 1 {
		t.Fatalf("status %d calls %d reply %q: %v", rec.Code, fake.calls, rec.Body, err)
	}
}

type failingAccounts struct{}

func (failingAccounts) Resolve(string) (account.Resolved, error) {
	return account.Resolved{}, errors.New("read /home/u/accounts.json: S3CRET")
}

func TestMCPLeftOutAPIAccountErrors(t *testing.T) {
	fake := &fakeMCPPreviewer{drops: []bundle.Drop{secretDrop()}}
	s := mcpLeftOutAPI(t, fake)
	s.Profiles.SetAccounts(failingAccounts{})
	rec := mcpLeftOutGet(s, "p/mcp-left-out?account=x")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "S3CRET") ||
		strings.Contains(rec.Body.String(), "/home/u") || fake.calls != 0 {
		t.Errorf("a resolve error that is not ErrUnknown: status %d body %q calls %d", rec.Code, rec.Body, fake.calls)
	}
}

// Routing at the handler: only <profile>/mcp-left-out with a plain profile name
// reaches the preview; every other spelling is the normal profile handler.
func TestMCPLeftOutAPIRoutingAtTheHandler(t *testing.T) {
	fake := &fakeMCPPreviewer{drops: []bundle.Drop{secretDrop()}}
	s := mcpLeftOutAPI(t, fake)
	rec := mcpLeftOutGet(s, "mcp-left-out")
	var doc map[string]any
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &doc) != nil || doc["name"] != "mcp-left-out" {
		t.Errorf("a profile named mcp-left-out: status %d body %q", rec.Code, rec.Body)
	}
	for _, path := range []string{"p/mcp-left-out/", "a%2Fb/mcp-left-out"} {
		if rec := mcpLeftOutGet(s, path); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d body %q, want 404", path, rec.Code, rec.Body)
		}
	}
	if fake.calls != 0 {
		t.Errorf("previewer called %d times by routes that are not the preview", fake.calls)
	}
}

func TestMCPLeftOutAPIBound(t *testing.T) {
	fake := &fakeMCPPreviewer{drops: []bundle.Drop{secretDrop()}}
	s := mcpLeftOutAPI(t, fake)
	rec := mcpLeftOutGet(s, "p/mcp-left-out")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 1 {
		t.Fatalf("reply %q: %v", rec.Body, err)
	}
	var keys []string
	for k := range got[0] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if want := []string{"allowable", "code", "host", "name", "port"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("keys %v, want %v", keys, want)
	}
	if got[0]["name"] != "kb" || got[0]["host"] != "mcp.example-kb.com" || got[0]["port"] != float64(443) ||
		got[0]["code"] != "not_allowed" || got[0]["allowable"] != true {
		t.Errorf("element %v", got[0])
	}
}

func TestMCPLeftOutAPIOnlyCodedMCPDrops(t *testing.T) {
	fake := &fakeMCPPreviewer{drops: []bundle.Drop{
		{Kind: "settings", Name: "hooks", Reason: "x"},
		{Kind: "mcp", Name: "old", Reason: "needs a command the box lacks"},
		{Kind: "mcp", Name: "bad", Code: "bad_url"},
	}}
	s := mcpLeftOutAPI(t, fake)
	rec := mcpLeftOutGet(s, "p/mcp-left-out")
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 1 || got[0]["name"] != "bad" {
		t.Fatalf("reply %q: %v", rec.Body, err)
	}
	if _, has := got[0]["port"]; has {
		t.Errorf("port 0 must be omitted: %v", got[0])
	}
}

func TestMCPLeftOutAPINoURLFields(t *testing.T) {
	fake := &fakeMCPPreviewer{drops: []bundle.Drop{secretDrop()}}
	s := mcpLeftOutAPI(t, fake)
	body := mcpLeftOutGet(s, "p/mcp-left-out").Body.String()
	for _, bad := range []string{"S3CRET", "reason", "url", "://"} {
		if strings.Contains(body, bad) {
			t.Errorf("body %q contains %q", body, bad)
		}
	}
	fake.err = errors.New("read /home/u/.claude.json: token=S3CRET")
	rec := mcpLeftOutGet(s, "p/mcp-left-out")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "S3CRET") ||
		strings.Contains(rec.Body.String(), "/home/u") {
		t.Errorf("error reply %d %q must not echo the error", rec.Code, rec.Body)
	}
}

func TestMCPLeftOutAPIAccount(t *testing.T) {
	fake := &fakeMCPPreviewer{drops: []bundle.Drop{secretDrop()}}
	s := mcpLeftOutAPI(t, fake)
	if rec := mcpLeftOutGet(s, "p/mcp-left-out"); rec.Code != http.StatusOK || fake.calls != 1 || !fake.includeUser {
		t.Fatalf("default account: status %d calls %d includeUser %v", rec.Code, fake.calls, fake.includeUser)
	}
	if rec := mcpLeftOutGet(s, "p/mcp-left-out?account=nosuch"); rec.Code != http.StatusBadRequest ||
		strings.Contains(rec.Body.String(), "nosuch") {
		t.Errorf("unknown account: status %d body %q", rec.Code, rec.Body)
	}
	if rec := mcpLeftOutGet(s, "p/mcp-left-out?account=inherit"); rec.Code != http.StatusOK || fake.calls != 2 || !fake.includeUser {
		t.Errorf("inheriting account: status %d calls %d includeUser %v", rec.Code, fake.calls, fake.includeUser)
	}
	// An account that keeps its own config and has no token entry has no
	// CuliBox MCP config to preview.
	if rec := mcpLeftOutGet(s, "p/mcp-left-out?account=own"); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != "[]" || fake.calls != 2 {
		t.Errorf("own account: status %d body %q calls %d", rec.Code, rec.Body, fake.calls)
	}
}

func TestMCPLeftOutAPIRoute(t *testing.T) {
	for in, want := range map[string]struct {
		p  string
		ok bool
	}{
		"p/mcp-left-out":   {"p", true},
		"/mcp-left-out":    {"", false},
		"a/b/mcp-left-out": {"", false},
		"p":                {"", false},
		"p/keep-hosts":     {"", false},
	} {
		if p, ok := mcpLeftOutRoute(in); ok != want.ok || (ok && p != want.p) {
			t.Errorf("mcpLeftOutRoute(%q) = %q, %v", in, p, ok)
		}
	}
}

func TestMCPLeftOutAPIAuth(t *testing.T) {
	s := mcpLeftOutAPI(t, &fakeMCPPreviewer{drops: []bundle.Drop{secretDrop()}})
	h := s.Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/profiles/p/mcp-left-out", nil))
	if rec.Code == http.StatusOK {
		t.Fatal("the route must not be reachable without auth")
	}
	req := httptest.NewRequest("GET", "/api/profiles/p/mcp-left-out", nil)
	req.AddCookie(issueCookie(t, s))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("with a cookie: status %d: %s", rec.Code, rec.Body)
	}
}

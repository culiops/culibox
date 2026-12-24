package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/session"
)

// libraryPreviewServer has a project "lib" on account "own" that names two
// Library picks, and a previewer that records its arguments and answers pv.
func libraryPreviewServer(t *testing.T, pv session.LibraryPreview, calls *[]string) *Server {
	t.Helper()
	pm := NewProfileManager([]config.AgentConfig{
		{Name: "lib", Bin: "claude", Runtime: config.RuntimeBox, Account: "own",
			Library: []config.LibraryPick{{Kind: "mcp", Name: "grafana"}, {Kind: "skill", Name: "pre-flight"}}},
	}, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	pm.SetAccounts(fakeAccountsWeb{
		"inherit": {Account: account.Account{Name: "inherit", Provider: account.ProviderClaude, InheritPersonal: true}},
		"own":     {Account: account.Account{Name: "own", Provider: account.ProviderClaude}},
	})
	return &Server{AllowedHosts: []string{"example.com"}, API: &API{Sessions: &mockSvc{}}, Terminal: http.NotFoundHandler(), Profiles: pm,
		LibraryPreview: func(name string, acct account.Resolved, p config.AgentConfig) (session.LibraryPreview, error) {
			*calls = append(*calls, name+"|"+acct.Name+"|"+p.Library[0].Name)
			return pv, nil
		}}
}

// ?tier=host asks the Host previewer, and nothing about boxes is in the answer.
func TestProfileLibraryPreviewOnHost(t *testing.T) {
	var calls []string
	s := libraryPreviewServer(t, session.LibraryPreview{}, &calls)
	s.LibraryNotCarried = func(string) (library.NotCarriedCounts, bool) { return library.NotCarriedCounts{Skills: 1}, true }
	s.LibraryHostPreview = func(acct account.Resolved, p config.AgentConfig) session.LibraryPreview {
		calls = append(calls, "host|"+acct.Name+"|"+p.Name)
		return session.LibraryPreview{Skills: []string{"pre-flight"}, SkillCalls: map[string]string{"pre-flight": "/x:pre-flight"}, LeftOut: []bundle.Drop{
			bundle.HostDrop("mcp", "grafana", bundle.CodeNeedsBox, ""), bundle.HostDrop("skill", "a", bundle.CodeActsAlone, "hooks"),
			bundle.HostDrop("skill", "b", bundle.CodeTurnedOff, "your settings.json"), bundle.HostDrop("skill", "c", bundle.CodeNotInLibrary, "words")}}
	}
	rec := mcpLeftOutGet(s, "lib/library?tier=host")
	want := `{"mcp":[],"skills":["pre-flight"],"skill_calls":{"pre-flight":"/x:pre-flight"},"left_out":[` +
		`{"name":"grafana","entry":"grafana","kind":"mcp","code":"needs_box"},` +
		`{"name":"a","entry":"a","kind":"skill","code":"acts_alone","reason":"hooks"},` +
		`{"name":"b","entry":"b","kind":"skill","code":"turned_off","reason":"your settings.json"},` +
		`{"name":"c","entry":"c","kind":"skill","code":"not_in_library"}]}`
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
		t.Fatalf("status %d body\n%s\nwant\n%s", rec.Code, got, want)
	}
	if len(calls) != 1 || calls[0] != "host|own|lib" {
		t.Fatalf("calls = %q", calls)
	}
	if rec := mcpLeftOutGet(s, "lib/library?tier=box"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "not_carried") || calls[len(calls)-1] != "lib|own|grafana" {
		t.Fatalf("tier=box: %d %s, calls %q", rec.Code, rec.Body, calls)
	}
	if rec := mcpLeftOutGet(s, "lib/library?tier=moon"); rec.Code != http.StatusBadRequest || len(calls) != 2 {
		t.Fatalf("an unknown tier: %d, calls %q", rec.Code, calls)
	}
	s.LibraryHostPreview = nil
	if rec := mcpLeftOutGet(s, "lib/library?tier=host"); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"mcp":[],"skills":[],"left_out":[]}` {
		t.Fatalf("no previewer: %d %s", rec.Code, rec.Body)
	}
}

func TestProfileLibraryPreview(t *testing.T) {
	t.Run("shape", func(t *testing.T) {
		secret := "secret https://x/mcp?token=S3CRET"
		pv := session.LibraryPreview{MCP: []session.LibraryPreviewMCP{{Name: "grafana", Entry: "grafana"}}, Skills: []string{"pre-flight"}, LeftOut: []bundle.Drop{
			{Kind: "mcp", Name: "docs-kb", Entry: "docs-kb", Reason: secret, Host: "docs.example.com", Port: 443, Code: "not_allowed", Allowable: true},
			{Kind: "mcp", Name: "sentry-prod", Entry: "sentry", Reason: secret, Code: "token_stale", Token: "sentry-prod"},
			{Kind: "mcp", Name: "sentry", Entry: "sentry", Reason: secret, Code: "credential", Provider: "Sentry"},
			{Kind: "skill", Name: "tf-review", Entry: "tf-review", Reason: secret, Code: "image"},
			{Kind: "mcp", Name: "uncoded", Reason: "replaced by token entry x"},
		}}
		var calls []string
		s := libraryPreviewServer(t, pv, &calls)
		rec := mcpLeftOutGet(s, "lib/library")
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "S3CRET") {
			t.Fatalf("status %d body %q", rec.Code, rec.Body)
		}
		want := `{"mcp":[{"name":"grafana","entry":"grafana"}],"skills":["pre-flight"],"left_out":[` +
			`{"name":"docs-kb","entry":"docs-kb","kind":"mcp","code":"not_allowed","host":"docs.example.com","port":443,"allowable":true},` +
			`{"name":"sentry-prod","entry":"sentry","kind":"mcp","code":"token_stale"},` +
			`{"name":"sentry","entry":"sentry","kind":"mcp","code":"credential","provider":"Sentry"},` +
			`{"name":"tf-review","entry":"tf-review","kind":"skill","code":"image"}]}`
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Fatalf("body\n%s\nwant\n%s", got, want)
		}
		if len(calls) != 1 || calls[0] != "lib|own|grafana" {
			t.Fatalf("the previewer was called with %q; want the project's own account and picks", calls)
		}
	})
	t.Run("a loaded entry that needs a token is sent as name and host, never its address or token", func(t *testing.T) {
		pv := session.LibraryPreview{MCP: []session.LibraryPreviewMCP{{Name: "grafana", Entry: "grafana"}, {Name: "tracker", Entry: "tracker"}}, Skills: []string{}, Remote: []config.LibraryGrant{
			{Name: "tracker", URL: "https://mcp.tracker.example.com/mcp?k=S3CRET", Host: "mcp.tracker.example.com", Token: "tracker-key"}}}
		var calls []string
		s := libraryPreviewServer(t, pv, &calls)
		rec := mcpLeftOutGet(s, "lib/library")
		body := strings.TrimSpace(rec.Body.String())
		want := `{"mcp":[{"name":"grafana","entry":"grafana"},{"name":"tracker","entry":"tracker"}],"skills":[],"left_out":[],"remote":[{"name":"tracker","host":"mcp.tracker.example.com"}]}`
		if rec.Code != http.StatusOK || body != want {
			t.Fatalf("status %d body\n%s\nwant\n%s", rec.Code, body, want)
		}
		if strings.Contains(body, "S3CRET") || strings.Contains(body, "tracker-key") {
			t.Fatalf("the reply leaks the address or the token's name: %s", body)
		}
	})
	t.Run("the account asked for wins", func(t *testing.T) {
		var calls []string
		s := libraryPreviewServer(t, session.LibraryPreview{}, &calls)
		if rec := mcpLeftOutGet(s, "lib/library?account=inherit"); rec.Code != http.StatusOK || len(calls) != 1 || calls[0] != "lib|inherit|grafana" {
			t.Fatalf("status %d calls %q", rec.Code, calls)
		}
	})
	t.Run("nothing to say is empty lists, not null", func(t *testing.T) {
		var calls []string
		s := libraryPreviewServer(t, session.LibraryPreview{}, &calls)
		var doc map[string]json.RawMessage
		rec := mcpLeftOutGet(s, "lib/library")
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil ||
			string(doc["mcp"]) != "[]" || string(doc["skills"]) != "[]" || string(doc["left_out"]) != "[]" {
			t.Fatalf("body %q: %v", rec.Body, err)
		}
	})
	t.Run("no previewer wired", func(t *testing.T) {
		s := mcpLeftOutAPI(t, nil)
		rec := mcpLeftOutGet(s, "p/library")
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"mcp":[],"skills":[],"left_out":[]}` {
			t.Fatalf("status %d body %q", rec.Code, rec.Body)
		}
	})
	t.Run("unknown project", func(t *testing.T) {
		s := mcpLeftOutAPI(t, nil)
		if rec := mcpLeftOutGet(s, "nosuch/library"); rec.Code != http.StatusNotFound {
			t.Fatalf("status %d", rec.Code)
		}
	})
	t.Run("unknown account", func(t *testing.T) {
		var calls []string
		s := libraryPreviewServer(t, session.LibraryPreview{}, &calls)
		rec := mcpLeftOutGet(s, "lib/library?account=nosuch")
		if rec.Code != http.StatusBadRequest || len(calls) != 0 {
			t.Fatalf("status %d calls %q", rec.Code, calls)
		}
	})
	t.Run("only GET", func(t *testing.T) {
		s := mcpLeftOutAPI(t, nil)
		rec := httptest.NewRecorder()
		s.handleProfile(rec, httptest.NewRequest("POST", "/api/profiles/p/library", strings.NewReader("{}")))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
			t.Fatalf("status %d allow %q", rec.Code, rec.Header().Get("Allow"))
		}
	})
	t.Run("a project named library is still a project", func(t *testing.T) {
		if _, ok := profileLibraryRoute("library"); ok {
			t.Fatal("library alone is a project name")
		}
		if _, ok := profileLibraryRoute("a/b/library"); ok {
			t.Fatal("a path with a slash in the name is not the route")
		}
	})
}

// A plugin the project picks is sent in "plugins". Its composed servers are
// "mcp" rows whose entry is the plugin and that say "plugin": true; a server
// left out is a "plugin" left_out row named "<plugin>/<server>", entry the
// plugin.
func TestLibraryPreviewPlugins(t *testing.T) {
	pv := session.LibraryPreview{
		MCP: []session.LibraryPreviewMCP{
			{Name: "grafana", Entry: "grafana"},
			{Name: "plugin_fmt-tools_docs", Entry: "fmt-tools", Plugin: true}},
		Skills:  []string{"pre-flight"},
		Plugins: []string{"fmt-tools"},
		LeftOut: []bundle.Drop{
			{Kind: "plugin", Name: "fmt-tools/local", Entry: "fmt-tools", Code: bundle.CodePluginServer, Reason: "secret https://x/?t=S3CRET"},
			{Kind: "plugin", Name: "other", Entry: "other", Code: "not_in_box"}},
	}
	var calls []string
	s := libraryPreviewServer(t, pv, &calls)
	rec := mcpLeftOutGet(s, "lib/library")
	body := strings.TrimSpace(rec.Body.String())
	want := `{"mcp":[{"name":"grafana","entry":"grafana"},{"name":"plugin_fmt-tools_docs","entry":"fmt-tools","plugin":true}],"skills":["pre-flight"],"plugins":["fmt-tools"],"left_out":[` +
		`{"name":"fmt-tools/local","entry":"fmt-tools","kind":"plugin","code":"plugin_server"},` +
		`{"name":"other","entry":"other","kind":"plugin","code":"not_in_box"}]}`
	if rec.Code != http.StatusOK || body != want {
		t.Fatalf("status %d body\n%s\nwant\n%s", rec.Code, body, want)
	}
	if strings.Contains(body, "S3CRET") {
		t.Fatalf("the reply leaks a reason: %s", body)
	}
	// With no plugin the reply has the keys it had before slice 2.
	rec = mcpLeftOutGet(libraryPreviewServer(t, session.LibraryPreview{}, &calls), "lib/library")
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	if _, has := doc["plugins"]; has {
		t.Fatalf("plugins sent for a project with none: %s", rec.Body)
	}
}

// A plugin server left out when the picks are resolved is sent with the closed code of its reason, and with the host and port a line names:
// one case per code. The reason text is never sent, whatever it holds.
func TestLibraryPreviewPluginServerCodes(t *testing.T) {
	const secret = "S3CRET-https://x/?t=S3CRET"
	for _, c := range []struct {
		code, host string
		port       int
		want       string // the row as sent, without name/entry/kind
	}{
		{bundle.CodePluginToken, "mcp.example.com", 0, `"code":"plugin_token","host":"mcp.example.com"`},
		{bundle.CodePluginToken, "", 0, `"code":"plugin_token"`},
		{bundle.CodeUnresolvedVar, "mcp.example.com", 0, `"code":"unresolved_var","host":"mcp.example.com"`},
		{bundle.CodeUnresolvedVar, "", 0, `"code":"unresolved_var"`},
		{"http", "mcp.example.com", 0, `"code":"http","host":"mcp.example.com"`},
		{"port", "mcp.example.com", 9443, `"code":"port","host":"mcp.example.com","port":9443`},
		{"local", "10.0.0.1", 443, `"code":"local","host":"10.0.0.1","port":443`},
		{"bad_url", "", 0, `"code":"bad_url"`},
		{bundle.CodeImage, "", 0, `"code":"image"`},
		{bundle.CodeNameTooLong, "", 0, `"code":"name_too_long"`},
		{bundle.CodePluginServer, "", 0, `"code":"plugin_server"`},
	} {
		t.Run(c.code+"/"+c.host, func(t *testing.T) {
			pv := session.LibraryPreview{
				Plugins: []string{"acme"},
				LeftOut: []bundle.Drop{{Kind: "plugin", Name: "acme/web", Entry: "acme", Code: c.code, Host: c.host, Port: c.port, Reason: secret}},
			}
			var calls []string
			body := strings.TrimSpace(mcpLeftOutGet(libraryPreviewServer(t, pv, &calls), "lib/library").Body.String())
			want := `{"mcp":[],"skills":[],"plugins":["acme"],"left_out":[{"name":"acme/web","entry":"acme","kind":"plugin",` + c.want + `}]}`
			if body != want {
				t.Fatalf("body\n%s\nwant\n%s", body, want)
			}
			if strings.Contains(body, "S3CRET") {
				t.Fatalf("the reply leaks a reason: %s", body)
			}
		})
	}
}

// #460: a server left out for its token's kind carries the entry's own words (a shipped entry's fixed text, so no secret can be in it);
// every other code still sends none.
func TestLibraryPreviewTokenKindSendsItsReason(t *testing.T) {
	pv := session.LibraryPreview{LeftOut: []bundle.Drop{
		{Kind: "mcp", Name: "atlassian", Entry: "atlassian", Code: bundle.CodeTokenKind, Provider: "Atlassian", Reason: "use the CLI: agentbox-env"},
		{Kind: "mcp", Name: "grafana", Entry: "grafana", Code: bundle.CodeCredential, Provider: "Grafana", Reason: "needs a Grafana token"},
	}}
	var calls []string
	body := strings.TrimSpace(mcpLeftOutGet(libraryPreviewServer(t, pv, &calls), "lib/library").Body.String())
	if !strings.Contains(body, `"code":"token_kind","provider":"Atlassian","reason":"use the CLI: agentbox-env"`) {
		t.Fatalf("no reason on the token_kind row: %s", body)
	}
	if strings.Contains(body, "needs a Grafana token") {
		t.Fatalf("another code sends its reason: %s", body)
	}
}

// A server a plugin brings that was left out at compose time is a kind "mcp"
// row (the compose rules name it so); plugin:true says it is the plugin's. A
// stand-alone entry's row, even of the same name, is not marked.
func TestLibraryPreviewPluginServerLeftOutAtCompose(t *testing.T) {
	pv := session.LibraryPreview{
		Plugins:       []string{"acme"},
		PluginServers: map[string]string{"plugin_acme_run": "acme"},
		LeftOut: []bundle.Drop{
			{Kind: "mcp", Name: "plugin_acme_run", Entry: "acme", Code: "image", Reason: "secret"},
			{Kind: "mcp", Name: "plugin_acme_run", Entry: "other", Code: "image"},
			{Kind: "mcp", Name: "docs-kb", Entry: "docs-kb", Code: "image"}},
	}
	var calls []string
	rec := mcpLeftOutGet(libraryPreviewServer(t, pv, &calls), "lib/library")
	want := `{"mcp":[],"skills":[],"plugins":["acme"],"left_out":[` +
		`{"name":"plugin_acme_run","entry":"acme","kind":"mcp","code":"image","plugin":true},` +
		`{"name":"plugin_acme_run","entry":"other","kind":"mcp","code":"image"},` +
		`{"name":"docs-kb","entry":"docs-kb","kind":"mcp","code":"image"}]}`
	if body := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || body != want {
		t.Fatalf("status %d body\n%s\nwant\n%s", rec.Code, body, want)
	}
}

// Library slice 2 (B5, R16, R31, RW1): the preview carries not_carried, the counts
// of what an account named in the record no longer gets from this machine,
// whatever the project picks (none here); an account not in the record, or no
// counter wired, gets no member at all.
func TestProfileLibraryPreviewNotCarried(t *testing.T) {
	var calls []string
	s := libraryPreviewServer(t, session.LibraryPreview{}, &calls)
	s.LibraryPreview = nil // no picks are read: the counts do not depend on them
	var asked []string
	s.LibraryNotCarried = func(acct string) (library.NotCarriedCounts, bool) {
		asked = append(asked, acct)
		if acct == "inherit" {
			return library.NotCarriedCounts{Skills: 2, Plugins: 1, SkillsBlocked: 3, MCPBlocked: 4, PluginsBlocked: 5}, true
		}
		return library.NotCarriedCounts{}, false
	}
	rec := mcpLeftOutGet(s, "lib/library?account=inherit")
	// RW1: the items that cannot be added are counted per kind too.
	want := `{"mcp":[],"skills":[],"left_out":[],"not_carried":{"skills":2,"mcp":0,"plugins":1,"skills_blocked":3,"mcp_blocked":4,"plugins_blocked":5}}`
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
		t.Fatalf("status %d body\n%s\nwant\n%s", rec.Code, got, want)
	}
	rec = mcpLeftOutGet(s, "lib/library")
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || strings.Contains(got, "not_carried") {
		t.Fatalf("an account not in the record: status %d body %s", rec.Code, got)
	}
	if strings.Join(asked, ",") != "inherit,own" {
		t.Fatalf("asked for %q", asked)
	}
	s.LibraryNotCarried = nil
	if got := mcpLeftOutGet(s, "lib/library?account=inherit").Body.String(); strings.Contains(got, "not_carried") {
		t.Fatalf("no counter wired: %s", got)
	}
}

// A tool that loads is sent by name with its programs. What another program hides
// is worded by the drop, because only it names the program.
func TestPreviewStoreToolsAPI(t *testing.T) {
	pv := session.LibraryPreview{
		Tools: []library.LoadedTool{{Name: "kctx", Programs: []string{"kctx", "kns"}, BoxHas: []string{"kns"}}, {Name: "bare"}},
		LeftOut: []bundle.Drop{bundle.ToolDrop("tofu", bundle.CodeToolMissing), bundle.ToolShadowDrop("tool", "kctx", "kns"), bundle.ToolCapDrop("folder", "ops", 32),
			{Kind: "mcp", Name: "srv", Entry: "srv", Code: bundle.CodeToolGone, Reason: bundle.ToolDrop("mine", bundle.CodeToolGone).Reason},
			{Kind: "mcp", Name: "two", Entry: "two", Code: bundle.CodeServerTool, Reason: "its tool mine is not installed"},
			{Kind: "tool", Name: "dark", Entry: "dark", Code: bundle.CodeToolUnknown, Reason: "It cannot be read."}}}
	var calls []string
	rec := mcpLeftOutGet(libraryPreviewServer(t, pv, &calls), "lib/library")
	want := `{"mcp":[],"skills":[],"tools":[{"name":"kctx","programs":["kctx","kns"]},{"name":"bare","programs":[]}],"left_out":[` +
		`{"name":"tofu","entry":"tofu","kind":"tool","code":"tool_missing"},` +
		`{"name":"kctx","entry":"kctx","kind":"tool","code":"tool_shadow","reason":"the box's own kns is used"},` +
		`{"name":"ops","entry":"ops","kind":"folder","code":"tool_cap"},` +
		`{"name":"srv","entry":"srv","kind":"mcp","code":"tool_gone","reason":"its tool mine is no longer in your Library; add it again, or remove this server"},` +
		`{"name":"two","entry":"two","kind":"mcp","code":"server_tool","reason":"its tool mine is not installed"},` +
		`{"name":"dark","entry":"dark","kind":"tool","code":"tool_unknown","reason":"It cannot be read."}]}`
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
		t.Fatalf("status %d body\n%s\nwant\n%s", rec.Code, got, want)
	}
}

func TestPreviewToolFoldersAPI(t *testing.T) {
	pv := session.LibraryPreview{
		Folders: []session.ToolFolder{{Name: "ops", Path: "/srv/ops", Programs: []string{"deploy.sh"}, BoxHas: []string{"git"}}, {Name: "empty", Path: "/srv/empty"}},
		LeftOut: []bundle.Drop{bundle.FolderDrop("home", bundle.CodeFolderUnsafe, "it is your home folder"), bundle.FolderDrop("gone", bundle.CodeFolderGone, "")}}
	var calls []string
	rec := mcpLeftOutGet(libraryPreviewServer(t, pv, &calls), "lib/library")
	want := `{"mcp":[],"skills":[],"folders":[{"name":"ops","programs":["deploy.sh"]},{"name":"empty","programs":[]}],"left_out":[` +
		`{"name":"home","entry":"home","kind":"folder","code":"folder_unsafe","reason":"CuliBox cannot use its folder: it is your home folder"},` +
		`{"name":"gone","entry":"gone","kind":"folder","code":"folder_gone"}]}`
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
		t.Fatalf("status %d body\n%s\nwant\n%s", rec.Code, got, want)
	}
}

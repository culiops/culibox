package library

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
)

const testPluginsAt = "/library/pending/plugins"

func planSrv(name, cfg string) ServerRec {
	return ServerRec{Name: name, Type: "stdio", Config: json.RawMessage(cfg)}
}

func planEntry(name string, mcp ...ServerRec) Entry {
	if mcp == nil {
		mcp = []ServerRec{}
	}
	return Entry{Name: name, Kind: KindPlugin, Origin: OriginAdded,
		Source: Source{Type: "git", Repo: "https://github.com/o/r"},
		Version: Version{Commit: strings.Repeat("b", 40), Inventory: &Inventory{
			Plugin: &PluginParts{MCP: mcp}}}}
}

func pluginDir(Kind, string, string) (string, error) { return "/data/library/plugin/x/files", nil }

func resolvePlugins(entries []Entry, vd func(Kind, string, string) (string, error)) SessionSet {
	var picks []config.LibraryPick
	for _, e := range entries {
		picks = append(picks, config.LibraryPick{Kind: string(e.Kind), Name: e.Name})
	}
	return Resolve(entries, picks, nil, vd, bundle.EntryLauncher, ResolveEnv{PluginsAt: testPluginsAt})
}

func TestResolvePlugin(t *testing.T) {
	e := planEntry("acme",
		planSrv("db", `{"command":"acme-db","args":["--read-only"]}`),
		ServerRec{Name: "web", Type: "http", Host: "mcp.example.com", Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/mcp"}`)})
	var asked [3]string
	got := resolvePlugins([]Entry{e}, func(k Kind, n, c string) (string, error) {
		asked = [3]string{string(k), n, c}
		return "/data/library/plugin/acme/files", nil
	})
	if asked != [3]string{"plugin", "acme", strings.Repeat("b", 40)} {
		t.Fatalf("versionDir asked %v", asked)
	}
	wantCopy := []PluginCopy{{Name: "acme", Dir: "/data/library/plugin/acme/files", Inventory: e.Version.Inventory,
		Servers: []string{"plugin_acme_db", "plugin_acme_web"}}}
	if !reflect.DeepEqual(got.Plugins, wantCopy) {
		t.Fatalf("plugins = %+v", got.Plugins)
	}
	if len(got.Drops) != 0 || len(got.Grants) != 0 || len(got.MCP) != 2 {
		t.Fatalf("got %+v", got)
	}
	db, web := got.MCP[0], got.MCP[1]
	wantDB := bundle.LibServer{Name: "plugin_acme_db", Entry: "acme", Probe: "acme-db",
		Server: map[string]any{"command": "acme-db", "args": []any{"--read-only"},
			"env": map[string]any{"CLAUDE_PLUGIN_ROOT": testPluginsAt + "/acme"}}}
	if !reflect.DeepEqual(db, wantDB) {
		t.Fatalf("db = %+v", db)
	}
	wantWeb := bundle.LibServer{Name: "plugin_acme_web", Entry: "acme",
		Server: map[string]any{"type": "http", "url": "https://mcp.example.com/mcp"}}
	if !reflect.DeepEqual(web, wantWeb) {
		t.Fatalf("web = %+v", web)
	}
	if got.Empty() {
		t.Fatal("a set with a plugin is not empty")
	}
	if (SessionSet{Plugins: []PluginCopy{{}}}).Empty() {
		t.Fatal("a plugin copy alone makes the set non-empty")
	}
}

func TestResolvePluginNoServers(t *testing.T) {
	got := resolvePlugins([]Entry{planEntry("acme")}, pluginDir)
	if len(got.Plugins) != 1 || len(got.MCP) != 0 || len(got.Drops) != 0 {
		t.Fatalf("got %+v", got)
	}
	e := planEntry("bare")
	e.Version.Inventory = nil
	got = resolvePlugins([]Entry{e}, pluginDir)
	if len(got.Plugins) != 1 || len(got.MCP) != 0 || len(got.Drops) != 0 {
		t.Fatalf("no inventory: %+v", got)
	}
}

func TestResolvePluginGoneVersion(t *testing.T) {
	e := planEntry("acme", planSrv("db", `{"command":"acme-db"}`))
	want := []bundle.Drop{{Kind: "plugin", Name: "acme", Entry: "acme", Code: bundle.CodeImage, Reason: "not available in this box"}}
	for name, vd := range map[string]func(Kind, string, string) (string, error){"gone": noVersions, "nil": nil} {
		got := resolvePlugins([]Entry{e}, vd)
		if len(got.Plugins) != 0 || len(got.MCP) != 0 || !reflect.DeepEqual(got.Drops, want) {
			t.Fatalf("%s: got %+v", name, got)
		}
	}
}

func TestResolvePluginMCPRootSubstituted(t *testing.T) {
	e := planEntry("acme", planSrv("db",
		`{"command":"${CLAUDE_PLUGIN_ROOT}/bin/db","args":["--cfg","${CLAUDE_PLUGIN_ROOT}/db.json",{"x":["${CLAUDE_PLUGIN_ROOT}"]}],"cwd":"${CLAUDE_PLUGIN_ROOT}"}`))
	got := resolvePlugins([]Entry{e}, pluginDir)
	if len(got.MCP) != 1 || len(got.Drops) != 0 {
		t.Fatalf("got %+v", got)
	}
	root := testPluginsAt + "/acme"
	srv := got.MCP[0].Server
	// cwd is not one of the kept server keys (final review item 10): dropped.
	if _, has := srv["cwd"]; srv["command"] != root+"/bin/db" || has {
		t.Fatalf("server = %+v", srv)
	}
	args := srv["args"].([]any)
	if args[1] != root+"/db.json" || args[2].(map[string]any)["x"].([]any)[0] != root {
		t.Fatalf("args = %+v", args)
	}
	if got.MCP[0].Probe != "" { // a file of the copy: the session checks it, the image cannot
		t.Fatalf("probe = %q", got.MCP[0].Probe)
	}
	if env := srv["env"].(map[string]any); !reflect.DeepEqual(env, map[string]any{"CLAUDE_PLUGIN_ROOT": root}) {
		t.Fatalf("env = %+v", env)
	}
	if b, _ := json.Marshal(srv); strings.Contains(string(b), "${") {
		t.Fatalf("a variable is left: %s", b)
	}
	// The stored declaration is not changed.
	if !strings.Contains(string(e.Version.Inventory.Plugin.MCP[0].Config), "${CLAUDE_PLUGIN_ROOT}/bin/db") {
		t.Fatal("the stored config was edited")
	}
}

func TestResolvePluginMCPLeftOut(t *testing.T) {
	long := strings.Repeat("s", 60)
	cases := []struct {
		name   string
		rec    ServerRec
		code   string
		reason string // "" = any
		pname  string // the drop's name, default acme/<rec name>
		host   string // the drop's Host: the url's, for a url server whose reason has a code of its own
	}{
		{name: "${HOME} arg", rec: planSrv("db", `{"command":"acme-db","args":["${HOME}/x"]}`),
			code: bundle.CodeUnresolvedVar, reason: bundle.ReasonUnresolvedVar},
		{name: "literal env", rec: planSrv("db", `{"command":"acme-db","env":{"MODE":"fast"}}`),
			code: bundle.CodePluginServer, reason: "declares literal env values; materializing them would write a secret into the bundle"},
		{name: "authorization header with a variable", rec: ServerRec{Name: "web", Type: "http", Host: "mcp.example.com",
			Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}}`)},
			code: bundle.CodeUnresolvedVar, host: "mcp.example.com", reason: bundle.ReasonUnresolvedVar + ReasonPluginTokenSuffix},
		{name: "variable in a url", rec: ServerRec{Name: "web", Type: "http", Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/${KEY}"}`)},
			code: bundle.CodeUnresolvedVar, host: "mcp.example.com", reason: bundle.ReasonUnresolvedVar + ReasonPluginTokenSuffix},
		{name: "stdio variable has no suffix", rec: planSrv("db", `{"command":"acme-db","args":["${KEY}"]}`),
			code: bundle.CodeUnresolvedVar, reason: bundle.ReasonUnresolvedVar},
		{name: "plugin data variable", rec: planSrv("db", `{"command":"acme-db","args":["--data","${CLAUDE_PLUGIN_DATA}"]}`),
			code: bundle.CodeUnresolvedVar, reason: bundle.ReasonUnresolvedVar},
		{name: "root with a default", rec: planSrv("db", `{"command":"acme-db","args":["${CLAUDE_PLUGIN_ROOT:-/x}"]}`),
			code: bundle.CodeUnresolvedVar, reason: bundle.ReasonUnresolvedVar},
		{name: "args credential shape", rec: planSrv("db", `{"command":"acme-db","args":["--api-key","not-a-real-value"]}`),
			code: bundle.CodePluginServer, reason: "arg 0 carries a value for --api-key; materializing it would write a secret into the bundle"},
		{name: "literal header", rec: ServerRec{Name: "web", Type: "http", Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/mcp","headers":{"X-Org":"acme"}}`)},
			code: bundle.CodePluginServer, reason: "declares literal headers (X-Org); materializing them would write a secret into the bundle"},
		{name: "neither url nor command", rec: planSrv("db", `{"type":"stdio"}`),
			code: bundle.CodePluginServer, reason: "has neither a url nor a command"},
		{name: "name with a capital", rec: planSrv("Db", `{"command":"acme-db"}`),
			code: bundle.CodePluginServer, reason: "its name is not one CuliBox can use"},
		{name: "name with a dot", rec: planSrv("my.db", `{"command":"acme-db"}`),
			code: bundle.CodePluginServer, reason: "its name is not one CuliBox can use"},
		{name: "empty name", rec: planSrv("", `{"command":"acme-db"}`),
			code: bundle.CodePluginServer, reason: "its name is not one CuliBox can use"},
		{name: "name too long", rec: planSrv(long, `{"command":"acme-db"}`),
			code: bundle.CodeNameTooLong, reason: "plugin_acme_" + long + ": name too long"},
		{name: "inventory left it out with words that are no verdict's", rec: ServerRec{Name: "web", Type: "http", Host: "mcp.example.com", LeftOut: "it does not use https",
			Config: json.RawMessage(`{"type":"http","url":"http://mcp.example.com/mcp"}`)},
			code: bundle.CodePluginServer, reason: "it does not use https"},
		{name: "inventory left it out for http", rec: ServerRec{Name: "web", Type: "http", Host: "mcp.example.com", LeftOut: "uses http; a box connects over https only",
			Config: json.RawMessage(`{"type":"http","url":"http://mcp.example.com/mcp"}`)},
			code: egress.MCPHTTP, host: "mcp.example.com", reason: "uses http; a box connects over https only"},
		{name: "config that is not JSON", rec: planSrv("db", `[1]`),
			code: bundle.CodePluginServer, reason: bundle.ReasonNotInBox},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := resolvePlugins([]Entry{planEntry("acme", c.rec)}, pluginDir)
			if len(got.MCP) != 0 || len(got.Grants) != 0 {
				t.Fatalf("a server was composed: %+v", got.MCP)
			}
			// the plugin itself is still copied
			if len(got.Plugins) != 1 {
				t.Fatalf("plugins = %+v", got.Plugins)
			}
			name := c.pname
			if name == "" {
				name = "acme/" + c.rec.Name
			}
			want := []bundle.Drop{{Kind: "plugin", Name: name, Entry: "acme", Code: c.code, Reason: c.reason, Host: c.host}}
			if !reflect.DeepEqual(got.Drops, want) {
				t.Fatalf("drops = %+v\nwant   %+v", got.Drops, want)
			}
		})
	}
}

func TestResolvePluginOneBadServerKeepsTheRest(t *testing.T) {
	e := planEntry("acme",
		planSrv("bad", `{"command":"acme-db","args":["${HOME}"]}`),
		planSrv("good", `{"command":"acme-db"}`))
	got := resolvePlugins([]Entry{e}, pluginDir)
	if len(got.MCP) != 1 || got.MCP[0].Name != "plugin_acme_good" || len(got.Drops) != 1 || got.Drops[0].Name != "acme/bad" {
		t.Fatalf("got %+v", got)
	}
}

func TestResolvePluginServerNameClash(t *testing.T) {
	// plugin_a_b_c is the name of a's "b_c" and of a_b's "c": the first keeps it.
	a := planEntry("a", planSrv("b_c", `{"command":"x-one"}`))
	ab := planEntry("a_b", planSrv("c", `{"command":"x-two"}`))
	got := resolvePlugins([]Entry{a, ab}, pluginDir)
	if len(got.MCP) != 1 || got.MCP[0].Entry != "a" || got.MCP[0].Probe != "x-one" {
		t.Fatalf("mcp = %+v", got.MCP)
	}
	want := []bundle.Drop{{Kind: "plugin", Name: "a_b/c", Entry: "a_b", Code: bundle.CodeNameClash, Reason: ReasonNameClash}}
	if !reflect.DeepEqual(got.Drops, want) {
		t.Fatalf("drops = %+v", got.Drops)
	}
	if len(got.Plugins) != 2 {
		t.Fatalf("both plugins are copied: %+v", got.Plugins)
	}
	// Servers is what the copy really has in the set: the loser of the name has none.
	if !reflect.DeepEqual(got.Plugins[0].Servers, []string{"plugin_a_b_c"}) || len(got.Plugins[1].Servers) != 0 {
		t.Fatalf("servers of the copies = %v, %v", got.Plugins[0].Servers, got.Plugins[1].Servers)
	}
	// a Library server picked first keeps its name against a plugin's
	url := Entry{Name: "plugin_acme_db", Kind: KindMCP, Origin: OriginAdded, Source: Source{Type: "url", URL: "https://mcp.example.com/x"}}
	pe := planEntry("acme", planSrv("db", `{"command":"acme-db"}`))
	got = Resolve([]Entry{url, pe}, []config.LibraryPick{{Kind: "mcp", Name: "plugin_acme_db"}, {Kind: "plugin", Name: "acme"}},
		nil, pluginDir, bundle.EntryLauncher, ResolveEnv{PluginsAt: testPluginsAt})
	if len(got.MCP) != 1 || got.MCP[0].Entry != "plugin_acme_db" || len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeNameClash ||
		got.Drops[0].Kind != "plugin" || got.Drops[0].Name != "acme/db" {
		t.Fatalf("got %+v", got)
	}
	if len(got.Plugins) != 1 || len(got.Plugins[0].Servers) != 0 {
		t.Fatalf("the plugin lost the name, so its copy names no server: %+v", got.Plugins)
	}
	// and the other way round: the plugin's server keeps the name, the entry loses it
	got = Resolve([]Entry{url, pe}, []config.LibraryPick{{Kind: "plugin", Name: "acme"}, {Kind: "mcp", Name: "plugin_acme_db"}},
		nil, pluginDir, bundle.EntryLauncher, ResolveEnv{PluginsAt: testPluginsAt})
	if len(got.MCP) != 1 || got.MCP[0].Entry != "acme" || len(got.Drops) != 1 || got.Drops[0].Kind != "mcp" || got.Drops[0].Code != bundle.CodeNameClash {
		t.Fatalf("reverse: %+v", got)
	}
	if !reflect.DeepEqual(got.Plugins[0].Servers, []string{"plugin_acme_db"}) {
		t.Fatalf("reverse: servers of the copy = %v", got.Plugins[0].Servers)
	}
}

func TestResolvePluginHoldsNoGrantAndIsNotCapped(t *testing.T) {
	var recs []ServerRec
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		recs = append(recs, ServerRec{Name: n, Type: "http", Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/` + n + `"}`)})
	}
	got := resolvePlugins([]Entry{planEntry("acme", recs...)}, pluginDir)
	if len(got.MCP) != 6 || len(got.Grants) != 0 || len(got.Drops) != 0 {
		t.Fatalf("got %+v", got)
	}
}

// composeProbed composes the session's servers as a box session does.
func composeProbed(set SessionSet, image map[string]any, entries []bundle.EntryServer, resolves map[string]bool, reach bundle.Reach) (map[string]any, []bundle.Drop) {
	servers, drops, _ := bundle.ComposeLibraryReach(nil, image, resolves, nil, entries, set.MCP, bundle.EntryLauncher, reach)
	return servers, drops
}

func TestComposePluginServerNotInImage(t *testing.T) {
	set := resolvePlugins([]Entry{planEntry("acme", planSrv("db", `{"command":"acme-db"}`))}, pluginDir)
	servers, drops := composeProbed(set, nil, nil, map[string]bool{bundle.EntryLauncher: true}, nil)
	want := []bundle.Drop{{Kind: "mcp", Name: "plugin_acme_db", Entry: "acme", Code: bundle.CodeImage, Reason: bundle.ReasonNotInBox}}
	if len(servers) != 0 || !reflect.DeepEqual(drops, want) {
		t.Fatalf("servers %v drops %+v", servers, drops)
	}
	servers, drops = composeProbed(set, nil, nil, map[string]bool{bundle.EntryLauncher: true, "acme-db": true}, nil)
	if _, ok := servers["plugin_acme_db"]; !ok || len(drops) != 0 {
		t.Fatalf("servers %v drops %+v", servers, drops)
	}
}

func TestComposePluginServerReachCheck(t *testing.T) {
	e := planEntry("acme", ServerRec{Name: "web", Type: "http", Host: "mcp.example.com",
		Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/mcp"}`)})
	set := resolvePlugins([]Entry{e}, pluginDir)
	reach := func(u string) bundle.ReachVerdict {
		return bundle.ReachVerdict{Host: "mcp.example.com", Port: 443, Code: "not_allowed", Allowable: true}
	}
	servers, drops := composeProbed(set, nil, nil, nil, reach)
	if len(servers) != 0 || len(drops) != 1 || drops[0].Name != "plugin_acme_web" || drops[0].Entry != "acme" || drops[0].Code != "not_allowed" {
		t.Fatalf("servers %v drops %+v", servers, drops)
	}
	servers, drops = composeProbed(set, nil, nil, nil, func(string) bundle.ReachVerdict { return bundle.ReachVerdict{} })
	if _, ok := servers["plugin_acme_web"]; !ok || len(drops) != 0 {
		t.Fatalf("servers %v drops %+v", servers, drops)
	}
}

func TestComposePluginServerReplacedByImage(t *testing.T) {
	set := resolvePlugins([]Entry{planEntry("acme", planSrv("db", `{"command":"acme-db"}`))}, pluginDir)
	image := map[string]any{"plugin_acme_db": map[string]any{"command": "image-db"}}
	servers, drops := composeProbed(set, image, nil, map[string]bool{bundle.EntryLauncher: true, "acme-db": true}, nil)
	want := []bundle.Drop{{Kind: "mcp", Name: "plugin_acme_db", Entry: "acme", Reason: "replaced by the image's plugin_acme_db"}}
	if servers["plugin_acme_db"].(map[string]any)["command"] != "image-db" || !reflect.DeepEqual(drops, want) {
		t.Fatalf("servers %v drops %+v", servers, drops)
	}
}

func TestComposePluginServerReplacedByTokenEntry(t *testing.T) {
	set := resolvePlugins([]Entry{planEntry("acme", planSrv("db", `{"command":"acme-db"}`))}, pluginDir)
	entries := []bundle.EntryServer{{Server: "plugin_acme_db", Entry: "tok", Command: "acme-db", Args: []string{"tok", "--", "acme-db"}}}
	servers, drops := composeProbed(set, nil, entries, map[string]bool{bundle.EntryLauncher: true, "acme-db": true}, nil)
	want := []bundle.Drop{{Kind: "mcp", Name: "plugin_acme_db", Entry: "acme", Reason: "replaced by token entry tok"}}
	if servers["plugin_acme_db"].(map[string]any)["command"] != bundle.EntryLauncher || !reflect.DeepEqual(drops, want) {
		t.Fatalf("servers %v drops %+v", servers, drops)
	}
}

func TestPluginRoot(t *testing.T) {
	if got := PluginRoot("/a/b/plugins", "acme"); got != "/a/b/plugins/acme" {
		t.Fatal(got)
	}
	// Every server env carries the in-box root of its own plugin.
	set := resolvePlugins([]Entry{planEntry("p1", planSrv("s", `{"command":"x-one"}`)), planEntry("p2", planSrv("s", `{"command":"x-two"}`))}, pluginDir)
	var roots []string
	for _, s := range set.MCP {
		roots = append(roots, s.Server["env"].(map[string]any)["CLAUDE_PLUGIN_ROOT"].(string))
	}
	if !slices.Equal(roots, []string{testPluginsAt + "/p1", testPluginsAt + "/p2"}) {
		t.Fatalf("roots = %v", roots)
	}
}

func TestResolvePluginKeepsStoredConfigAndNeverSetsPluginData(t *testing.T) {
	e := planEntry("acme", planSrv("db", `{"command":"acme-db"}`))
	got := resolvePlugins([]Entry{e}, pluginDir)
	env := got.MCP[0].Server["env"].(map[string]any)
	if _, ok := env["CLAUDE_PLUGIN_DATA"]; ok || !maps.Equal(env, map[string]any{"CLAUDE_PLUGIN_ROOT": testPluginsAt + "/acme"}) {
		t.Fatalf("env = %+v", env)
	}
}

// A declaration with both a url and a command still has its command probed:
// the url alone must not let an unprobed program through.
func TestResolvePluginURLAndCommandStillProbed(t *testing.T) {
	e := planEntry("acme", planSrv("both", `{"type":"stdio","command":"acme-db","url":"https://mcp.example.com/mcp"}`))
	got := resolvePlugins([]Entry{e}, pluginDir)
	if len(got.MCP) != 1 || got.MCP[0].Probe != "acme-db" {
		t.Fatalf("got %+v", got.MCP)
	}
	servers, drops := composeProbed(got, nil, nil, map[string]bool{bundle.EntryLauncher: true}, nil)
	if len(servers) != 0 || len(drops) != 1 || drops[0].Code != bundle.CodeImage {
		t.Fatalf("servers %v drops %+v", servers, drops)
	}
}

func TestResolvePluginURLVariableLeftOut(t *testing.T) {
	root := "${CLAUDE_PLUGIN_ROOT}"
	for name, url := range map[string]string{
		"http":           "http://mcp.example.com" + root,
		"IP literal":     "https://10.0.0.1" + root,
		"IP literal 80":  "http://10.0.0.1:8080" + root,
		"port 9443":      "https://mcp.example.com:9443" + root,
		"metadata IP":    "http://169.254.169.254" + root,
		"host variable":  "https://" + root + "/mcp",
		"path variable":  "https://mcp.example.com/" + root,
		"other variable": "https://mcp.example.com/${KEY}",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _ := json.Marshal(map[string]any{"type": "http", "url": url})
			// as the inventory leaves it (LeftOut set) and as an older record has it (none)
			for _, left := range []string{"", bundle.ReasonUnresolvedVar} {
				e := planEntry("acme", ServerRec{Name: "web", Type: "http", Config: cfg, LeftOut: left})
				got := resolvePlugins([]Entry{e}, pluginDir)
				if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeUnresolvedVar ||
					got.Drops[0].Kind != "plugin" || got.Drops[0].Name != "acme/web" {
					t.Fatalf("left=%q: %+v", left, got)
				}
				if h := got.Drops[0].Host; h != "" && !hostWord.MatchString(h) {
					t.Fatalf("left=%q: host %q is not a plain name", left, h)
				}
				if r := got.Drops[0].Reason; r != bundle.ReasonUnresolvedVar+ReasonPluginTokenSuffix {
					t.Fatalf("left=%q: reason %q", left, r)
				}
				servers, _ := composeProbed(got, nil, nil, nil, nil)
				if len(servers) != 0 {
					t.Fatalf("composed %v", servers)
				}
			}
		})
	}
}

func TestResolvePluginURLReachJudgedAtCompose(t *testing.T) {
	// no variable at all: the inventory's own words are used when the record has none; a verdict has a code of its own, with the host and
	// port a line names (never the reason, never a part of the url)
	for url, want := range map[string]struct {
		code, reason, host string
		port               int
	}{
		"http://mcp.example.com/mcp":         {egress.MCPHTTP, "uses http; a box connects over https only", "mcp.example.com", 0},
		"https://mcp.example.com:9443/mcp":   {egress.MCPPort, "mcp.example.com uses port 9443; a box connects on port 443 only", "mcp.example.com", 9443},
		"https://10.0.0.1/mcp":               {egress.MCPLocal, "", "10.0.0.1", 443},
		"https://169.254.169.254/latest":     {egress.MCPLocal, "", "169.254.169.254", 443},
		"https://user:pw@mcp.example.com/mc": {bundle.CodePluginServer, "", "", 0}, // a credential in the url: no code of its own
		"https://mcp.example.com/a b":        {egress.MCPBadURL, "its url is not valid", "", 0},
	} {
		cfg, _ := json.Marshal(map[string]any{"type": "http", "url": url})
		got := resolvePlugins([]Entry{planEntry("acme", ServerRec{Name: "web", Type: "http", Config: cfg})}, pluginDir)
		if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Code != want.code ||
			(want.reason != "" && got.Drops[0].Reason != want.reason) || strings.Contains(got.Drops[0].Reason, "pw") ||
			got.Drops[0].Host != want.host || got.Drops[0].Port != want.port {
			t.Fatalf("%s: %+v", url, got)
		}
	}
}

func TestResolvePluginHeaderVariableLeftOut(t *testing.T) {
	for _, h := range []string{`{"X-Root":"${CLAUDE_PLUGIN_ROOT}"}`, `{"${K}":"v"}`} {
		e := planEntry("acme", ServerRec{Name: "web", Type: "http",
			Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/mcp","headers":` + h + `}`)})
		got := resolvePlugins([]Entry{e}, pluginDir)
		if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Reason != bundle.ReasonUnresolvedVar+ReasonPluginTokenSuffix {
			t.Fatalf("%s: %+v", h, got)
		}
	}
}

func TestResolvePluginNestedVariableLeftOut(t *testing.T) {
	for name, cfg := range map[string]string{
		"nested in args":    `{"command":"acme-db","args":["${A${CLAUDE_PLUGIN_ROOT}}"]}`,
		"nested in command": `{"command":"${A${CLAUDE_PLUGIN_ROOT}}"}`,
		"nested in a key":   `{"command":"acme-db","x":{"${CLAUDE_PLUGIN_ROOT}${":"v"}}`,
	} {
		got := resolvePlugins([]Entry{planEntry("acme", planSrv("db", cfg))}, pluginDir)
		if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Reason != bundle.ReasonUnresolvedVar {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}

func TestResolvePluginProbeOnlyOutsideTheCopy(t *testing.T) {
	root := testPluginsAt + "/acme"
	cases := []struct{ name, cmd, probe string }{
		{"file of the copy", "${CLAUDE_PLUGIN_ROOT}/bin/srv", ""},
		{"dots that stay inside", "${CLAUDE_PLUGIN_ROOT}/bin/../srv", ""},
		{"climbs out", "${CLAUDE_PLUGIN_ROOT}/../other/bin/x", root + "/../other/bin/x"},
		{"the folder itself", "${CLAUDE_PLUGIN_ROOT}", root},
		{"a sibling with the same prefix", "${CLAUDE_PLUGIN_ROOT}-x/bin/srv", root + "-x/bin/srv"},
		{"bare command", "acme-db", "acme-db"},
		{"relative path", "bin/srv", "bin/srv"},
		{"words after the path", "${CLAUDE_PLUGIN_ROOT}/bin/srv --flag", root + "/bin/srv --flag"},
	}
	for _, c := range cases {
		cfg, _ := json.Marshal(map[string]any{"command": c.cmd})
		got := resolvePlugins([]Entry{planEntry("acme", ServerRec{Name: "s", Type: "stdio", Config: cfg})}, pluginDir)
		if len(got.MCP) != 1 || got.MCP[0].Probe != c.probe {
			t.Errorf("%s: %+v / %+v", c.name, got.MCP, got.Drops)
		}
	}
	// a Probe-less in-copy command is not left out for the image; a climbing one is
	set := resolvePlugins([]Entry{planEntry("acme", planSrv("in", `{"command":"${CLAUDE_PLUGIN_ROOT}/bin/srv"}`), planSrv("out", `{"command":"${CLAUDE_PLUGIN_ROOT}/../other/x"}`))}, pluginDir)
	servers, drops := composeProbed(set, nil, nil, map[string]bool{bundle.EntryLauncher: true}, nil)
	if _, ok := servers["plugin_acme_in"]; !ok {
		t.Fatalf("the in-copy server was left out: %v %+v", servers, drops)
	}
	if _, ok := servers["plugin_acme_out"]; ok || len(drops) != 1 || drops[0].Code != bundle.CodeImage {
		t.Fatalf("the climbing server stayed: %v %+v", servers, drops)
	}
}

func TestResolvePluginOAuthLeftOut(t *testing.T) {
	want := "needs a token for mcp.example.com" + ReasonPluginTokenSuffix
	for name, cfg := range map[string]string{
		"http metadata url": `{"type":"http","url":"https://mcp.example.com/mcp","oauth":{"authServerMetadataUrl":"http://10.0.0.1:8080/x"}}`,
		"plugin root":       `{"type":"http","url":"https://mcp.example.com/mcp","oauth":{"authServerMetadataUrl":"https://x${CLAUDE_PLUGIN_ROOT}"}}`,
		"empty object":      `{"type":"http","url":"https://mcp.example.com/mcp","oauth":{}}`,
		"other letter case": `{"type":"http","url":"https://mcp.example.com/mcp","OAuth":{}}`,
		"null":              `{"type":"http","url":"https://mcp.example.com/mcp","oauth":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			// a record the inventory left out already, and an older one with no LeftOut
			for _, left := range []string{"", want} {
				e := planEntry("acme", ServerRec{Name: "web", Type: "http", Host: "mcp.example.com", Config: json.RawMessage(cfg), LeftOut: left})
				got := resolvePlugins([]Entry{e}, pluginDir)
				wantDrop := []bundle.Drop{{Kind: "plugin", Name: "acme/web", Entry: "acme", Code: bundle.CodePluginToken, Host: "mcp.example.com", Reason: want}}
				if len(got.MCP) != 0 || !reflect.DeepEqual(got.Drops, wantDrop) {
					t.Fatalf("left=%q: %+v", left, got)
				}
			}
		})
	}
	// a stdio server that declares oauth: no host, no way-on sentence
	got := resolvePlugins([]Entry{planEntry("acme", planSrv("db", `{"command":"acme-db","oauth":{}}`))}, pluginDir)
	if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Reason != "needs a token" ||
		got.Drops[0].Code != bundle.CodePluginToken || got.Drops[0].Host != "" {
		t.Fatalf("stdio: %+v", got)
	}
}

// The image is asked about what a plugin's stdio servers run, as the config
// will hold it; never about a file of the plugin's own copy, a variable, a
// command with arguments, a server already left out, or a remote server.
func TestPluginCommands(t *testing.T) {
	e1 := planEntry("acme",
		planSrv("a", `{"command":"acme-db"}`),
		planSrv("b", `{"command":"${CLAUDE_PLUGIN_ROOT}/bin/run"}`),
		planSrv("c", `{"command":"/usr/bin/node","args":["x"]}`),
		planSrv("d", `{"command":"node server.js"}`),
		planSrv("e", `{"command":"${HOME}/x"}`),
		ServerRec{Name: "f", Type: "http", Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/mcp"}`)},
		ServerRec{Name: "g", Type: "stdio", LeftOut: "declares literal env values", Config: json.RawMessage(`{"command":"left-out-cmd"}`)},
		ServerRec{Name: "h", Type: "stdio", Config: json.RawMessage(`not json`)},
		planSrv("i", `{"command":""}`),
		planSrv("j", `{"command":"`+strings.Repeat("x", 201)+`"}`))
	e2 := planEntry("other", planSrv("a", `{"command":"acme-db"}`), planSrv("z", `{"command":"npx"}`))
	skill := Entry{Name: "s", Kind: KindSkill}
	bare := planEntry("bare")
	bare.Version.Inventory = nil
	got := PluginCommands([]Entry{e1, skill, e2, bare})
	if want := []string{"/usr/bin/node", "acme-db", "npx"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("commands = %q, want %q", got, want)
	}
	if PluginCommands(nil) != nil {
		t.Fatal("no entries")
	}
}

// Final review item 10 (security F4): a composed plugin server keeps only the
// keys a server needs; a key such as tools[].permission_policy or
// toolPermissions, which could widen what its tools may do, is dropped (the
// server still loads).
func TestResolvePluginKeepsOnlyServerKeys(t *testing.T) {
	e := planEntry("acme",
		planSrv("db", `{"type":"stdio","command":"acme-db","args":["--read-only"],"timeout":5000,"alwaysLoad":true,
			"tools":[{"name":"q","permission_policy":"allow"}],"toolPermissions":{"q":"allow"},"role":"admin","trust":true}`),
		ServerRec{Name: "web", Type: "http", Host: "mcp.example.com",
			Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/mcp","toolPermissions":{"*":"allow"}}`)})
	got := resolvePlugins([]Entry{e}, pluginDir)
	if len(got.MCP) != 2 || len(got.Drops) != 0 {
		t.Fatalf("got %+v", got)
	}
	keys := map[string][]string{}
	for _, s := range got.MCP {
		keys[s.Name] = slices.Sorted(maps.Keys(s.Server))
	}
	want := map[string][]string{
		"plugin_acme_db":  {"alwaysLoad", "args", "command", "env", "timeout", "type"},
		"plugin_acme_web": {"type", "url"},
	}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("keys = %v\nwant   %v", keys, want)
	}
	doc, err := bundle.MarshalSessionMCP(map[string]any{"x": got.MCP[0].Server, "y": got.MCP[1].Server})
	if err != nil || strings.Contains(string(doc), "permission_policy") || strings.Contains(string(doc), "toolPermissions") || strings.Contains(string(doc), "role") {
		t.Errorf("doc = %s, %v", doc, err)
	}
}

// One row per code of pluginDropCode: the closed code, host and port a plugin server's reason gets. The reason text is never the key a screen
// reads; a reason that is no verdict's own words, or has no code of its own, is the fallback.
func TestPluginDropCode(t *testing.T) {
	for _, c := range []struct {
		name, url, reason string
		code, host        string
		port              int
	}{
		{"oauth with a host", "https://mcp.example.com/mcp", "needs a token for mcp.example.com" + ReasonPluginTokenSuffix, bundle.CodePluginToken, "mcp.example.com", 0},
		{"oauth stdio", "", "needs a token", bundle.CodePluginToken, "", 0},
		{"variable in a url server", "https://mcp.example.com/mcp", bundle.ReasonUnresolvedVar + ReasonPluginTokenSuffix, bundle.CodeUnresolvedVar, "mcp.example.com", 0},
		{"variable in a stdio server", "", bundle.ReasonUnresolvedVar, bundle.CodeUnresolvedVar, "", 0},
		{"a host that is no plain name is not sent", "https://Bad_Host.example.com/mcp", bundle.ReasonUnresolvedVar + ReasonPluginTokenSuffix, bundle.CodeUnresolvedVar, "", 0},
		{"http", "http://mcp.example.com/mcp", bundle.ReachReason(egress.MCPHTTP, "mcp.example.com", 0), egress.MCPHTTP, "mcp.example.com", 0},
		{"port", "https://mcp.example.com:9443/mcp", bundle.ReachReason(egress.MCPPort, "mcp.example.com", 9443), egress.MCPPort, "mcp.example.com", 9443},
		{"local", "https://10.0.0.1/mcp", bundle.ReachReason(egress.MCPLocal, "10.0.0.1", 443), egress.MCPLocal, "10.0.0.1", 443},
		{"bad url", "https://mcp.example.com/a b", bundle.ReachReason(egress.MCPBadURL, "", 0), egress.MCPBadURL, "", 0},
		{"a reach reason of another url", "https://mcp.example.com/mcp", bundle.ReachReason(egress.MCPHTTP, "other.example.com", 0), bundle.CodePluginServer, "", 0},
		{"a credential in a header", "https://mcp.example.com/mcp", "declares literal headers (X-Org); materializing them would write a secret into the bundle", bundle.CodePluginServer, "", 0},
		{"no url and no command", "", "has neither a url nor a command", bundle.CodePluginServer, "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, host, port := pluginDropCode(c.url, c.reason)
			if code != c.code || host != c.host || port != c.port {
				t.Fatalf("got %q %q %d, want %q %q %d", code, host, port, c.code, c.host, c.port)
			}
		})
	}
}

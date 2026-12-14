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
	wantCopy := []PluginCopy{{Name: "acme", Dir: "/data/library/plugin/acme/files", Inventory: e.Version.Inventory}}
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
	if srv["command"] != root+"/bin/db" || srv["cwd"] != root {
		t.Fatalf("server = %+v", srv)
	}
	args := srv["args"].([]any)
	if args[1] != root+"/db.json" || args[2].(map[string]any)["x"].([]any)[0] != root {
		t.Fatalf("args = %+v", args)
	}
	if got.MCP[0].Probe != root+"/bin/db" {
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
	}{
		{name: "${HOME} arg", rec: planSrv("db", `{"command":"acme-db","args":["${HOME}/x"]}`),
			code: bundle.CodePluginServer, reason: bundle.ReasonUnresolvedVar},
		{name: "literal env", rec: planSrv("db", `{"command":"acme-db","env":{"MODE":"fast"}}`),
			code: bundle.CodePluginServer, reason: "declares literal env values; materializing them would write a secret into the bundle"},
		{name: "authorization header with a variable", rec: ServerRec{Name: "web", Type: "http", Host: "mcp.example.com",
			Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}}`)},
			code: bundle.CodePluginServer, reason: bundle.ReasonUnresolvedVar + ReasonPluginTokenSuffix},
		{name: "variable in a url", rec: ServerRec{Name: "web", Type: "http", Config: json.RawMessage(`{"type":"http","url":"https://mcp.example.com/${KEY}"}`)},
			code: bundle.CodePluginServer, reason: bundle.ReasonUnresolvedVar + ReasonPluginTokenSuffix},
		{name: "stdio variable has no suffix", rec: planSrv("db", `{"command":"acme-db","args":["${KEY}"]}`),
			code: bundle.CodePluginServer, reason: bundle.ReasonUnresolvedVar},
		{name: "plugin data variable", rec: planSrv("db", `{"command":"acme-db","args":["--data","${CLAUDE_PLUGIN_DATA}"]}`),
			code: bundle.CodePluginServer, reason: bundle.ReasonUnresolvedVar},
		{name: "root with a default", rec: planSrv("db", `{"command":"acme-db","args":["${CLAUDE_PLUGIN_ROOT:-/x}"]}`),
			code: bundle.CodePluginServer, reason: bundle.ReasonUnresolvedVar},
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
			code: bundle.CodeNameTooLong, reason: "plugin_acme_" + long + ": name too long, rename the token"},
		{name: "inventory left it out", rec: ServerRec{Name: "web", Type: "http", Host: "mcp.example.com", LeftOut: "it does not use https",
			Config: json.RawMessage(`{"type":"http","url":"http://mcp.example.com/mcp"}`)},
			code: bundle.CodePluginServer, reason: "it does not use https"},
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
			want := []bundle.Drop{{Kind: "plugin", Name: name, Entry: "acme", Code: c.code, Reason: c.reason}}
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
	// a Library server picked first keeps its name against a plugin's
	url := Entry{Name: "plugin_acme_db", Kind: KindMCP, Origin: OriginAdded, Source: Source{Type: "url", URL: "https://mcp.example.com/x"}}
	pe := planEntry("acme", planSrv("db", `{"command":"acme-db"}`))
	got = Resolve([]Entry{url, pe}, []config.LibraryPick{{Kind: "mcp", Name: "plugin_acme_db"}, {Kind: "plugin", Name: "acme"}},
		nil, pluginDir, bundle.EntryLauncher, ResolveEnv{PluginsAt: testPluginsAt})
	if len(got.MCP) != 1 || got.MCP[0].Entry != "plugin_acme_db" || len(got.Drops) != 1 || got.Drops[0].Code != bundle.CodeNameClash ||
		got.Drops[0].Kind != "plugin" || got.Drops[0].Name != "acme/db" {
		t.Fatalf("got %+v", got)
	}
	// and the other way round: the plugin's server keeps the name, the entry loses it
	got = Resolve([]Entry{url, pe}, []config.LibraryPick{{Kind: "plugin", Name: "acme"}, {Kind: "mcp", Name: "plugin_acme_db"}},
		nil, pluginDir, bundle.EntryLauncher, ResolveEnv{PluginsAt: testPluginsAt})
	if len(got.MCP) != 1 || got.MCP[0].Entry != "acme" || len(got.Drops) != 1 || got.Drops[0].Kind != "mcp" || got.Drops[0].Code != bundle.CodeNameClash {
		t.Fatalf("reverse: %+v", got)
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
	want := []bundle.Drop{{Kind: "mcp", Name: "plugin_acme_db", Entry: "", Reason: "replaced by token entry tok"}}
	if servers["plugin_acme_db"].(map[string]any)["command"] != bundle.EntryLauncher || len(drops) != 1 ||
		drops[0].Reason != want[0].Reason || drops[0].Name != want[0].Name {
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

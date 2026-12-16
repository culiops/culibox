package bundle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
)

func grafanaServer() EntryServer {
	return EntryServer{Server: "grafana", Entry: "grafana-cloud", Command: "mcp-grafana",
		Args: []string{"grafana-cloud", "--", "mcp-grafana", "--disable-docs"}}
}

func marshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestComposePrecedence(t *testing.T) {
	user := map[string]any{"grafana": map[string]any{"command": "old-grafana"}, "keep": map[string]any{"command": "npx"}}
	image := map[string]any{"playwright": map[string]any{"command": "playwright-mcp"}}

	t.Run("entry replaces a host server", func(t *testing.T) {
		got, drops := ComposeSessionMCP(user, image, nil, nil, []EntryServer{grafanaServer()}, "agentbox-env")
		if got["grafana"].(map[string]any)["command"] != "agentbox-env" {
			t.Fatalf("grafana = %v", got["grafana"])
		}
		want := []Drop{{Kind: "mcp", Name: "grafana", Reason: "replaced by token entry grafana-cloud"}}
		if !reflect.DeepEqual(drops, want) {
			t.Fatalf("drops = %+v", drops)
		}
		if _, ok := got["keep"]; !ok {
			t.Fatal("an unrelated host server was lost")
		}
	})

	t.Run("image replaces an entry", func(t *testing.T) {
		e := EntryServer{Server: "playwright", Entry: "pw", Command: "mcp-pw", Args: []string{"pw", "--", "mcp-pw"}}
		got, drops := ComposeSessionMCP(nil, image, nil, nil, []EntryServer{e}, "agentbox-env")
		if got["playwright"].(map[string]any)["command"] != "playwright-mcp" {
			t.Fatalf("playwright = %v", got["playwright"])
		}
		want := []Drop{{Kind: "mcp", Name: "playwright", Reason: "replaced by the image's playwright"}}
		if !reflect.DeepEqual(drops, want) {
			t.Fatalf("drops = %+v", drops)
		}
	})

	t.Run("a host ${VAR} drop of the same name is replaced by the entry drop", func(t *testing.T) {
		in := []Drop{
			{Kind: "mcp", Name: "grafana", Reason: "uses ${VAR} substitution"},
			{Kind: "mcp", Name: "other", Reason: "x"},
		}
		_, drops := ComposeSessionMCP(nil, nil, nil, in, []EntryServer{grafanaServer()}, "agentbox-env")
		want := []Drop{
			{Kind: "mcp", Name: "other", Reason: "x"},
			{Kind: "mcp", Name: "grafana", Reason: "replaced by token entry grafana-cloud"},
		}
		if !reflect.DeepEqual(drops, want) {
			t.Fatalf("drops = %+v", drops)
		}
		if in[0].Name != "grafana" || len(in) != 2 {
			t.Fatalf("the caller's drops were modified: %+v", in)
		}
	})

	t.Run("a host server, token entries and an image server of one name: one row", func(t *testing.T) {
		host := map[string]any{"playwright": map[string]any{"command": "host-playwright"}}
		a := EntryServer{Server: "playwright", Entry: "pw-a", Command: "mcp-pw", Args: []string{"pw-a", "--", "mcp-pw"}}
		b := EntryServer{Server: "playwright", Entry: "pw-b", Command: "mcp-pw", Args: []string{"pw-b", "--", "mcp-pw"}}
		got, drops := ComposeSessionMCP(host, image, nil, nil, []EntryServer{a, b}, "agentbox-env")
		want := []Drop{{Kind: "mcp", Name: "playwright", Reason: "replaced by the image's playwright"}}
		if !reflect.DeepEqual(drops, want) {
			t.Fatalf("drops = %+v", drops)
		}
		if got["playwright"].(map[string]any)["command"] != "playwright-mcp" {
			t.Fatalf("playwright = %v", got["playwright"])
		}
	})

	t.Run("no host server of that name: no replacement row", func(t *testing.T) {
		_, drops := ComposeSessionMCP(nil, nil, nil, nil, []EntryServer{grafanaServer()}, "agentbox-env")
		if len(drops) != 0 {
			t.Fatalf("drops = %+v", drops)
		}
	})
}

func TestComposeProbe(t *testing.T) {
	e := grafanaServer()
	t.Run("command missing", func(t *testing.T) {
		user := map[string]any{"grafana": map[string]any{"command": "old"}}
		got, drops := ComposeSessionMCP(user, nil, map[string]bool{"agentbox-env": true, "mcp-grafana": false}, nil, []EntryServer{e}, "agentbox-env")
		want := []Drop{{Kind: "mcp", Name: "grafana", Reason: "command mcp-grafana does not exist inside the box image"}}
		if !reflect.DeepEqual(drops, want) {
			t.Fatalf("drops = %+v", drops)
		}
		// A dropped entry replaces nothing: the host's server stays.
		if got["grafana"].(map[string]any)["command"] != "old" {
			t.Fatalf("grafana = %v", got["grafana"])
		}
	})
	t.Run("agentbox-env missing drops every entry", func(t *testing.T) {
		other := EntryServer{Server: "sentry", Entry: "sentry", Command: "npx", Args: []string{"sentry", "--", "npx"}}
		got, drops := ComposeSessionMCP(nil, nil, map[string]bool{"mcp-grafana": true, "npx": true}, nil, []EntryServer{e, other}, "agentbox-env")
		reason := "the box image has no agentbox-env; update box_image"
		want := []Drop{{Kind: "mcp", Name: "grafana", Reason: reason}, {Kind: "mcp", Name: "sentry", Reason: reason}}
		if !reflect.DeepEqual(drops, want) || len(got) != 0 {
			t.Fatalf("servers = %v drops = %+v", got, drops)
		}
	})
	t.Run("nil resolves is unprobed", func(t *testing.T) {
		got, drops := ComposeSessionMCP(nil, nil, nil, nil, []EntryServer{e}, "agentbox-env")
		if len(got) != 1 || len(drops) != 0 {
			t.Fatalf("servers = %v drops = %+v", got, drops)
		}
	})
}

func TestComposeServerShape(t *testing.T) {
	got, _ := ComposeSessionMCP(nil, nil, nil, nil, []EntryServer{grafanaServer()}, "agentbox-env")
	want := `{"grafana":{"args":["grafana-cloud","--","mcp-grafana","--disable-docs"],"command":"agentbox-env","type":"stdio"}}`
	if s := marshal(t, got); s != want {
		t.Fatalf("got  %s\nwant %s", s, want)
	}
}

// A Host session names its own launcher (the shim in its dir); the argv and
// the rest of the shape are the box's.
func TestComposeServerShapeHostLauncher(t *testing.T) {
	got, _ := ComposeSessionMCP(nil, nil, nil, nil, []EntryServer{grafanaServer()}, "/d/bin/agentbox-env")
	want := `{"grafana":{"args":["grafana-cloud","--","mcp-grafana","--disable-docs"],"command":"/d/bin/agentbox-env","type":"stdio"}}`
	if s := marshal(t, got); s != want {
		t.Fatalf("got  %s\nwant %s", s, want)
	}
}

// entryManager is imageManager with entry commands and a source that has one
// kept host server and an image that declares one server.
func entryManager(t *testing.T, resolves map[string]bool, cmds []string) (*Manager, *fakeImageProbe) {
	t.Helper()
	p := &fakeImageProbe{id: "sha256:a", facts: ImageFacts{HasMCP: true,
		MCP:      []byte(`{"mcpServers":{"cbm":{"command":"codebase-memory-mcp"}}}`),
		Resolves: resolves}}
	dir := t.TempDir()
	src := filepath.Join(dir, ".claude")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	mcpFile := filepath.Join(dir, ".claude.json")
	if err := os.WriteFile(mcpFile, []byte(`{"mcpServers":{"mine":{"command":"npx","args":["x"]},"grafana":{"command":"npx"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := New(Options{Source: src, Root: filepath.Join(dir, "bundles"), MCPFile: mcpFile, Prober: p, EntryCommands: cmds})
	if err != nil {
		t.Fatal(err)
	}
	return m, p
}

func TestSessionMCPNonInheriting(t *testing.T) {
	m, _ := entryManager(t, map[string]bool{"npx": true, "agentbox-env": true, "mcp-grafana": true}, []string{"agentbox-env", "mcp-grafana"})
	p := NewProvider(m)

	inherit, err := p.SessionMCP(nil, true, nil, []EntryServer{grafanaServer()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(inherit.Doc, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.MCPServers["mine"]; !ok || doc.MCPServers["grafana"]["command"] != "agentbox-env" || doc.MCPServers["cbm"] == nil {
		t.Fatalf("inheriting servers = %s", inherit.Doc)
	}
	if !strings.HasSuffix(inherit.Key, "-u") {
		t.Fatalf("key = %q", inherit.Key)
	}

	solo, err := p.SessionMCP(nil, false, nil, []EntryServer{grafanaServer()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc.MCPServers = nil
	if err := json.Unmarshal(solo.Doc, &doc); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for n := range doc.MCPServers {
		names[n] = true
	}
	if !reflect.DeepEqual(names, map[string]bool{"grafana": true, "cbm": true}) {
		t.Fatalf("non-inheriting servers = %s", solo.Doc)
	}
	if !strings.HasSuffix(solo.Key, "-i") || strings.TrimSuffix(solo.Key, "-i") != strings.TrimSuffix(inherit.Key, "-u") {
		t.Fatalf("keys %q / %q", inherit.Key, solo.Key)
	}
	if len(solo.Drops) != 0 {
		t.Fatalf("non-inheriting drops = %+v", solo.Drops)
	}
	// The host's grafana was replaced by the entry (inheriting) and is not
	// reported at all when the host's servers are not in play.
	if len(inherit.Drops) != 1 || inherit.Drops[0].Reason != "replaced by token entry grafana-cloud" {
		t.Fatalf("inheriting drops = %+v", inherit.Drops)
	}
}

func TestSessionMCPUsesTheBundleProbe(t *testing.T) {
	// mcp-grafana is absent from the image: the lock recorded it, so the session
	// config leaves the entry out without a second probe.
	m, probe := entryManager(t, map[string]bool{"npx": true, "agentbox-env": true}, []string{"agentbox-env", "mcp-grafana"})
	p := NewProvider(m)
	got, err := p.SessionMCP(nil, true, nil, []EntryServer{grafanaServer()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if probe.probes != 1 {
		t.Fatalf("probes = %d, want one per build", probe.probes)
	}
	var found bool
	for _, d := range got.Drops {
		if d.Name == "grafana" && d.Reason == "command mcp-grafana does not exist inside the box image" {
			found = true
		}
	}
	if !found {
		t.Fatalf("drops = %+v", got.Drops)
	}
	if strings.Contains(string(got.Doc), "agentbox-env") {
		t.Fatalf("a dropped entry is in the config: %s", got.Doc)
	}
}

func TestBundleWritesImageMCP(t *testing.T) {
	m, _ := entryManager(t, map[string]bool{"npx": true, "agentbox-env": true}, nil)
	b := mustEnsure(t, m)
	raw, err := os.ReadFile(filepath.Join(b.Dir, imageMCPName))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCPServers map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.MCPServers) != 1 || doc.MCPServers["cbm"] == nil {
		t.Fatalf("image-mcp.json = %s", raw)
	}
	if _, ok := b.Lock.Files[imageMCPName]; !ok {
		t.Fatalf("lock files = %v", b.Lock.Files)
	}
	if b.Lock.EntryResolves != nil {
		t.Fatalf("no entry commands were asked: %v", b.Lock.EntryResolves)
	}
	// The merged file keeps both.
	if s := bundleServers(t, b); s["cbm"] == nil || s["mine"] == nil {
		t.Fatalf("mcp.json = %v", s)
	}

	// No image file: an empty set, never absent.
	p := &fakeImageProbe{id: "sha256:a", facts: ImageFacts{Resolves: map[string]bool{}}}
	m2, _ := imageManager(t, `{"mcpServers":{}}`, p)
	b2 := mustEnsure(t, m2)
	raw, err = os.ReadFile(filepath.Join(b2.Dir, imageMCPName))
	if err != nil || !strings.Contains(string(raw), `"mcpServers": {}`) {
		t.Fatalf("image-mcp.json = %q, %v", raw, err)
	}
}

// EntryCommandsFunc is asked at every build: what it adds moves the hash and is
// probed with the rest, and a nil func adds nothing.
func TestEntryCommandsFuncIsReadAtEveryBuild(t *testing.T) {
	m, _ := entryManager(t, nil, []string{"agentbox-env"})
	h0, _, _ := m.sourceHash(false, readMCPSource(m.opts.MCPFile), ImportSet{}, m.entryCommands())
	extra := []string{"acme-db"}
	m.opts.EntryCommandsFunc = func() []string { return extra }
	h1, _, _ := m.sourceHash(false, readMCPSource(m.opts.MCPFile), ImportSet{}, m.entryCommands())
	extra = []string{"acme-db", "acme-db", "other"}
	h2, _, _ := m.sourceHash(false, readMCPSource(m.opts.MCPFile), ImportSet{}, m.entryCommands())
	extra = nil
	h3, _, _ := m.sourceHash(false, readMCPSource(m.opts.MCPFile), ImportSet{}, m.entryCommands())
	if h0 == h1 || h1 == h2 || h0 != h3 {
		t.Fatalf("hashes %s %s %s %s", h0, h1, h2, h3)
	}
	if got := strings.Join(m.entryCommands(), ","); got != "agentbox-env" {
		t.Fatalf("entry commands = %q", got)
	}
	extra = []string{"zeta", "acme-db", "zeta"}
	if got := strings.Join(m.entryCommands(), ","); got != "acme-db,agentbox-env,zeta" {
		t.Fatalf("entry commands = %q", got)
	}
}

func TestEntryCommandsChangeTheSourceHash(t *testing.T) {
	m, _ := entryManager(t, nil, nil)
	h0, _, _ := m.sourceHash(false, readMCPSource(m.opts.MCPFile), ImportSet{}, m.entryCommands())
	m.opts.EntryCommands = []string{"mcp-grafana", "agentbox-env"}
	h1, _, _ := m.sourceHash(false, readMCPSource(m.opts.MCPFile), ImportSet{}, m.entryCommands())
	m.opts.EntryCommands = []string{"agentbox-env", "mcp-grafana", "agentbox-env"}
	h2, _, _ := m.sourceHash(false, readMCPSource(m.opts.MCPFile), ImportSet{}, m.entryCommands())
	m.opts.EntryCommands = []string{"agentbox-env"}
	h3, _, _ := m.sourceHash(false, readMCPSource(m.opts.MCPFile), ImportSet{}, m.entryCommands())
	if h0 == h1 || h1 == h3 || h0 == h3 {
		t.Fatalf("entry commands do not move the hash: %s %s %s", h0, h1, h3)
	}
	if h1 != h2 {
		t.Fatalf("order and duplicates must not matter: %s vs %s", h1, h2)
	}
}

// The session's file names servers and commands, never a value, a variable or
// where one lives.
func TestSessionMCPFileHasNoValue(t *testing.T) {
	m, _ := entryManager(t, map[string]bool{"npx": true, "agentbox-env": true, "mcp-grafana": true}, []string{"agentbox-env", "mcp-grafana"})
	entry := config.StaticToken{Name: "grafana-cloud", Value: config.KeyRef{Type: "file", Path: "/secret/path/grafana.token"},
		Env: []string{"GRAFANA_SA_TOKEN_VAR"}, ConfigEnv: map[string]string{"GRAFANA_URL": "https://g.example.com"},
		Egress: []config.TokenEgress{{Host: "g.example.com"}},
		MCP:    &config.TokenMCP{Server: "grafana", Command: "mcp-grafana", Args: []string{"--disable-docs"}}}
	args, err := config.EntryMCPArgs(entry, map[string]bool{"grafana-cloud": true})
	if err != nil {
		t.Fatal(err)
	}
	sm, err := NewProvider(m).SessionMCP(nil, true, nil, []EntryServer{{Server: "grafana", Entry: "grafana-cloud", Command: "mcp-grafana", Args: args}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bs := config.Bindings{Tokens: []config.StaticToken{entry}}
	boxPath, err := broker.WriteSessionMCP(root, bs, sm.Key, sm.Doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(boxPath, broker.BoxDir+"/mcp-") {
		t.Fatalf("box path = %s", boxPath)
	}
	var files int
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || !strings.HasPrefix(fi.Name(), "mcp-") {
			return nil
		}
		files++
		b, _ := os.ReadFile(p)
		for _, bad := range []string{"tok-SECRET-1234", "GRAFANA_SA_TOKEN_VAR", "/secret/path", "g.example.com"} {
			if strings.Contains(string(b), bad) {
				t.Fatalf("%s holds %q:\n%s", fi.Name(), bad, b)
			}
		}
		if !strings.Contains(string(b), `"agentbox-env"`) {
			t.Fatalf("%s lacks the launcher:\n%s", fi.Name(), b)
		}
		return nil
	})
	if files != 1 {
		t.Fatalf("session mcp files = %d", files)
	}
}

// The personal config gets a directory of its own under the bundle root: not a
// bundle dir (a bundle's identity is its content hash), 0600 files, and a
// symlink planted at a name is replaced, never followed.
func TestSessionMCPPersonalDir(t *testing.T) {
	m, _ := entryManager(t, map[string]bool{"npx": true}, nil)
	p := NewProvider(m)
	b := mustEnsure(t, m)
	before, _ := os.ReadDir(b.Dir)

	mt, err := p.SessionMCPMount("abc123")
	if err != nil {
		t.Fatal(err)
	}
	if mt.Box != BoxSessionMCPDir || mt.Host != filepath.Join(m.opts.Root, "session-mcp", "abc123") || mt.Optional {
		t.Fatalf("mount = %+v", mt)
	}
	got, err := p.WriteSessionMCP("abc123", "h-u", []byte(`{"v":1}`))
	if err != nil || got != BoxSessionMCPDir+"/mcp-h-u.json" {
		t.Fatalf("%q, %v", got, err)
	}
	file := filepath.Join(mt.Host, "mcp-h-u.json")
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	if after, _ := os.ReadDir(b.Dir); len(after) != len(before) {
		t.Fatalf("the bundle dir changed: %d -> %d entries", len(before), len(after))
	}

	// A symlink planted at the file name is replaced, and its target untouched.
	outside := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(file)
	if err := os.Symlink(outside, file); err != nil {
		t.Fatal(err)
	}
	if _, err := p.WriteSessionMCP("abc123", "h-u", []byte(`{"v":2}`)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatalf("the symlink target was written: %q", b)
	}
	if fi, _ := os.Lstat(file); fi.Mode()&os.ModeSymlink != 0 {
		t.Fatal("the symlink was kept")
	}

	// A symlink in place of the binding's directory is refused.
	_ = os.RemoveAll(mt.Host)
	if err := os.Symlink(t.TempDir(), mt.Host); err != nil {
		t.Fatal(err)
	}
	if _, err := p.WriteSessionMCP("abc123", "h-u", []byte("x")); err == nil {
		t.Fatal("wrote through a symlinked directory")
	}

	for _, bad := range []string{"", "../x", "A", "a/b", strings.Repeat("a", 65)} {
		if _, err := p.SessionMCPMount(bad); err == nil {
			t.Fatalf("binding key %q accepted", bad)
		}
	}
	if _, err := p.WriteSessionMCP("abc123", "../k", nil); err == nil {
		t.Fatal("a path-like key was accepted")
	}
}

// reachRefusing refuses every url whose host is in the set, as not_allowed.
func reachRefusing(hosts ...string) Reach {
	return func(raw string) ReachVerdict {
		for _, h := range hosts {
			if strings.Contains(raw, "//"+h+"/") {
				return ReachVerdict{Host: h, Port: 443, Code: "not_allowed", Allowable: true}
			}
		}
		return ReachVerdict{}
	}
}

func urlServersManager(t *testing.T, userMCP string, facts ImageFacts) (*Manager, *fakeImageProbe, string) {
	t.Helper()
	p := &fakeImageProbe{id: "sha256:a", facts: facts}
	m, _ := imageManager(t, userMCP, p)
	return m, p, m.opts.MCPFile
}

func TestSessionMCPLeavesOutWithReach(t *testing.T) {
	m, _ := entryManager(t, map[string]bool{"npx": true, "agentbox-env": true, "mcp-grafana": true}, []string{"agentbox-env", "mcp-grafana"})
	if err := os.WriteFile(m.opts.MCPFile, []byte(`{"mcpServers":{"kb":{"url":"https://mcp.example-kb.com/mcp"},"ok":{"url":"https://ok.example.com/"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := NewProvider(m)
	entries := []EntryServer{grafanaServer()}
	plain, err := p.SessionMCP(nil, true, nil, entries, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.SessionMCP(nil, true, nil, entries, reachRefusing("mcp.example-kb.com"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(got.Doc, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.MCPServers["ok"] == nil || doc.MCPServers["grafana"]["command"] != "agentbox-env" || doc.MCPServers["kb"] != nil {
		t.Fatalf("doc = %s", got.Doc)
	}
	if got.LeftOut != 1 || len(got.Drops) != 1 || got.Drops[0].Code != "not_allowed" || got.Drops[0].Name != "kb" {
		t.Fatalf("LeftOut %d drops %+v", got.LeftOut, got.Drops)
	}
	if got.Key != plain.Key || !strings.HasSuffix(got.Key, "-u") {
		t.Fatalf("keys %q vs %q", got.Key, plain.Key)
	}
	if plain.LeftOut != 0 || !strings.Contains(string(plain.Doc), `"kb"`) {
		t.Fatalf("nil reach changed the doc: %s", plain.Doc)
	}
}

func TestSessionMCPNilReachIsToday(t *testing.T) {
	m, _ := entryManager(t, map[string]bool{"npx": true, "agentbox-env": true, "mcp-grafana": true}, []string{"agentbox-env", "mcp-grafana"})
	p := NewProvider(m)
	entries := []EntryServer{grafanaServer()}
	got, err := p.SessionMCP(nil, true, nil, entries, nil)
	if err != nil {
		t.Fatal(err)
	}
	built, err := m.Ensure()
	if err != nil {
		t.Fatal(err)
	}
	image, _ := readServers(filepath.Join(built.Dir, imageMCPName))
	user, _ := readServers(filepath.Join(built.Dir, mcpName))
	for n := range image {
		delete(user, n)
	}
	servers, drops := ComposeSessionMCP(user, image, built.Lock.EntryResolves, nil, entries, EntryLauncher)
	want, _ := marshalMCPDoc(servers)
	if string(got.Doc) != string(want) || got.LeftOut != 0 || !reflect.DeepEqual(got.Drops, drops) {
		t.Fatalf("doc %s\nwant %s", got.Doc, want)
	}
}

func previewNames(left []Drop) []string {
	out := []string{}
	for _, d := range left {
		out = append(out, d.Name)
	}
	return out
}

func TestPreviewMCPNeverProbes(t *testing.T) {
	user := `{"mcpServers":{"u-remote":{"url":"https://u.example.com/"},"u-stdio":{"command":"npx"}}}`
	m, probe, mcpFile := urlServersManager(t, user, imageFacts(`{"mcpServers":{"img-remote":{"url":"https://img.example.net/"}}}`))
	p := NewProvider(m)
	refuse := reachRefusing("u.example.com", "img.example.net")

	left, err := p.PreviewMCP(true, nil, refuse)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(previewNames(left), []string{"u-remote"}) || probe.probes != 0 {
		t.Fatalf("before Ensure: left %+v, probes %d", left, probe.probes)
	}

	if _, err := m.Ensure(); err != nil {
		t.Fatal(err)
	}
	if probe.probes != 1 {
		t.Fatalf("probes = %d", probe.probes)
	}
	left, err = p.PreviewMCP(true, nil, refuse)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(previewNames(left), []string{"img-remote", "u-remote"}) || probe.probes != 1 {
		t.Fatalf("after Ensure: left %+v, probes %d", left, probe.probes)
	}

	if err := os.WriteFile(mcpFile, []byte(`{"mcpServers":{"u-other":{"url":"https://u.example.com/"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	left, _ = p.PreviewMCP(true, nil, refuse)
	if !reflect.DeepEqual(previewNames(left), []string{"img-remote", "u-other"}) || probe.probes != 1 {
		t.Fatalf("after edit: left %+v, probes %d", left, probe.probes)
	}

	left, _ = p.PreviewMCP(false, nil, refuse)
	if !reflect.DeepEqual(previewNames(left), []string{"img-remote"}) {
		t.Fatalf("includeUser=false: left %+v", left)
	}
	for _, d := range left {
		if d.Code == "" {
			t.Fatalf("uncoded drop %+v", d)
		}
	}

	// C3: a last bundle dir that is gone leaves the image without servers.
	if err := os.RemoveAll(m.lastDir()); err != nil {
		t.Fatal(err)
	}
	left, _ = p.PreviewMCP(false, nil, refuse)
	if len(left) != 0 {
		t.Fatalf("gone dir: left %+v", left)
	}
}

// previewEntryManager has a user url server named like the grafana entry.
func previewEntryManager(t *testing.T, resolves map[string]bool) *Manager {
	t.Helper()
	m, _ := entryManager(t, resolves, []string{"agentbox-env", "mcp-grafana"})
	if err := os.WriteFile(m.opts.MCPFile, []byte(`{"mcpServers":{"grafana":{"url":"https://g.example.com/"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPreviewMCPComposesEntriesLikeTheSession(t *testing.T) {
	entries := []EntryServer{grafanaServer()}
	refuse := reachRefusing("g.example.com")

	t.Run("a resolved entry replaces the user server of its name", func(t *testing.T) {
		m := previewEntryManager(t, map[string]bool{"agentbox-env": true, "mcp-grafana": true})
		p := NewProvider(m)
		if _, err := m.Ensure(); err != nil {
			t.Fatal(err)
		}
		left, err := p.PreviewMCP(true, entries, refuse)
		if err != nil {
			t.Fatal(err)
		}
		if len(left) != 0 {
			t.Fatalf("left = %+v, want none: the entry replaces the server", left)
		}
		sm, err := p.SessionMCP(nil, true, nil, entries, refuse)
		if err != nil {
			t.Fatal(err)
		}
		if sm.LeftOut != 0 || !strings.Contains(string(sm.Doc), "agentbox-env") {
			t.Fatalf("session disagrees: %+v %s", sm.Drops, sm.Doc)
		}
	})

	t.Run("an entry whose command is missing leaves the user server to be refused", func(t *testing.T) {
		m := previewEntryManager(t, map[string]bool{"agentbox-env": true})
		p := NewProvider(m)
		if _, err := m.Ensure(); err != nil {
			t.Fatal(err)
		}
		left, err := p.PreviewMCP(true, entries, refuse)
		if err != nil {
			t.Fatal(err)
		}
		if len(left) != 1 || left[0].Name != "grafana" || left[0].Code != "not_allowed" {
			t.Fatalf("left = %+v, want grafana left out", left)
		}
		sm, err := p.SessionMCP(nil, true, nil, entries, refuse)
		if err != nil {
			t.Fatal(err)
		}
		if sm.LeftOut != 1 || strings.Contains(string(sm.Doc), "agentbox-env") {
			t.Fatalf("session disagrees: %+v %s", sm.Drops, sm.Doc)
		}
	})
}

// With the spawn's grant, the session config is composed from the grant's own
// bundle, not a second Ensure: a source change between For and SessionMCP does
// not reach it, and the Key is the grant's hash, as it would be with Ensure.
func TestSessionMCPFromGrantUsesItsBundle(t *testing.T) {
	m, _ := entryManager(t, map[string]bool{"npx": true, "agentbox-env": true, "mcp-grafana": true}, []string{"agentbox-env", "mcp-grafana"})
	p := NewProvider(m)
	g, err := p.For("claude", false)
	if err != nil {
		t.Fatal(err)
	}
	want, err := p.SessionMCP(nil, true, nil, []EntryServer{grafanaServer()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.opts.MCPFile, []byte(`{"mcpServers":{"later":{"command":"npx"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, includeUser := range []bool{true, false} {
		got, err := p.SessionMCP(&g, includeUser, nil, []EntryServer{grafanaServer()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		suffix := map[bool]string{true: "-u", false: "-i"}[includeUser]
		if got.Key != g.Hash+suffix {
			t.Fatalf("key %q, want %q", got.Key, g.Hash+suffix)
		}
		if strings.Contains(string(got.Doc), `"later"`) {
			t.Fatalf("composed from another bundle:\n%s", got.Doc)
		}
		if includeUser && (string(got.Doc) != string(want.Doc) || !reflect.DeepEqual(got.Drops, want.Drops)) {
			t.Fatalf("grant doc %s drops %+v\nensure doc %s drops %+v", got.Doc, got.Drops, want.Doc, want.Drops)
		}
	}
	if fresh, err := p.SessionMCP(nil, true, nil, []EntryServer{grafanaServer()}, nil); err != nil || fresh.Key == g.Hash+"-u" {
		t.Fatalf("without a grant the new source was not built: key %q, %v", fresh.Key, err)
	}
}

// A bundle with two skill folders, user servers a and b and the image's
// playwright: the host's own setup, as the Library page counts it.
func TestHostCounts(t *testing.T) {
	user := `{"mcpServers":{"a":{"url":"https://a.example.com/"},"b":{"url":"https://b.example.com/"}}}`
	m, _, _ := urlServersManager(t, user, imageFacts(`{"mcpServers":{"playwright":{"command":"playwright-mcp"}}}`))
	for _, n := range []string{"one", "two"} {
		dir := filepath.Join(m.opts.Source, "skills", n)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+n+"\n---\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := NewProvider(m)
	if s, mcp, ok := p.HostCounts(); ok || s != 0 || mcp != 0 {
		t.Fatalf("no bundle yet: %d %d %v", s, mcp, ok)
	}
	if _, err := m.Ensure(); err != nil {
		t.Fatal(err)
	}
	if s, mcp, ok := p.HostCounts(); !ok || s != 2 || mcp != 2 {
		t.Fatalf("HostCounts = %d, %d, %v; want 2, 2, true", s, mcp, ok)
	}
	if !p.HostHasSkill("one") || p.HostHasSkill("three") || p.HostHasSkill("../one") || p.HostHasSkill("") {
		t.Fatal("HostHasSkill")
	}
}

func libURL(name, host string) LibServer {
	return LibServer{Name: name, Entry: name, Server: map[string]any{"type": "http", "url": "https://" + host + "/mcp"}}
}

func libStdio(name, probe string) LibServer {
	return LibServer{Name: name, Entry: name, Probe: probe,
		Server: map[string]any{"type": "stdio", "command": EntryLauncher, "args": []string{"tok", "--", probe}}}
}

// The preview composes what SessionMCPLib composes, from the last bundle and
// the host file, and never builds or probes.
func TestPreviewLibraryMCPNeverProbes(t *testing.T) {
	user := `{"mcpServers":{"u-remote":{"url":"https://u.example.com/"}}}`
	m, probe, _ := urlServersManager(t, user, imageFacts(`{"mcpServers":{"img":{"url":"https://img.example.net/"}}}`))
	p := NewProvider(m)
	refuse := reachRefusing("docs.example.com")
	lib := []LibServer{libURL("docs", "docs.example.com"), libURL("wiki", "wiki.example.com"), libStdio("sen", "sentry-mcp")}

	loaded, drops := p.PreviewLibraryMCP(true, nil, lib, refuse)
	if !reflect.DeepEqual(loaded, []string{"wiki", "sen"}) || probe.probes != 0 {
		t.Fatalf("before Ensure: loaded %v drops %+v probes %d", loaded, drops, probe.probes)
	}
	var coded []Drop
	for _, d := range drops {
		if d.Code != "" {
			coded = append(coded, d)
		}
	}
	if len(coded) != 1 || coded[0].Name != "docs" || coded[0].Code != "not_allowed" || coded[0].Host != "docs.example.com" || !coded[0].Allowable {
		t.Fatalf("coded drops = %+v", coded)
	}

	// The probe of an Ensure that does not resolve sentry-mcp: the same
	// composition SessionMCPLib makes leaves it out, coded image.
	probe.facts.Resolves = map[string]bool{"agentbox-env": true, "mcp-wiki": true}
	m.opts.EntryCommands = []string{"agentbox-env", "sentry-mcp", "mcp-wiki"}
	if _, err := m.Ensure(); err != nil {
		t.Fatal(err)
	}
	probes := probe.probes
	loaded, drops = p.PreviewLibraryMCP(true, nil, lib, refuse)
	if !reflect.DeepEqual(loaded, []string{"wiki"}) || probe.probes != probes {
		t.Fatalf("after Ensure: loaded %v drops %+v probes %d (was %d)", loaded, drops, probe.probes, probes)
	}
	if !slices.Contains(drops, Drop{Kind: "mcp", Name: "sen", Entry: "sen", Code: CodeImage, Reason: ReasonNotInBox}) {
		t.Fatalf("drops = %+v", drops)
	}
	sm, err := p.SessionMCPLib(nil, true, nil, nil, lib, refuse)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sm.Drops, drops) || strings.Contains(string(sm.Doc), `"sen"`) || !strings.Contains(string(sm.Doc), `"wiki"`) {
		t.Fatalf("session disagrees: %+v\n%s", sm.Drops, sm.Doc)
	}

	// A token entry of the Library server's name replaces it: not loaded, and
	// no coded row (the replacement is one uncoded line).
	e := EntryServer{Server: "wiki", Entry: "wiki-tok", Command: "mcp-wiki", Args: []string{"wiki-tok", "--", "mcp-wiki"}}
	loaded, drops = p.PreviewLibraryMCP(true, []EntryServer{e}, lib[:2], nil)
	if !reflect.DeepEqual(loaded, []string{"docs"}) {
		t.Fatalf("loaded %v drops %+v", loaded, drops)
	}
	if got, want := previewNames(drops), []string{"wiki"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("drops = %+v", drops)
	}
}

// A host skill counts for the clash only when the bundle would carry it: the
// bundle copies regular files, so an empty folder or a broken link has none.
func TestHostHasSkillFollowsWhatTheBundleCarries(t *testing.T) {
	m, _, _ := urlServersManager(t, `{"mcpServers":{}}`, imageFacts(`{"mcpServers":{}}`))
	skills := filepath.Join(m.opts.Source, "skills")
	write := func(rel, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(skills, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(skills, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("real/SKILL.md", "x")
	write("nested/sub/deep/SKILL.md", "x")
	write("shared/SKILL.md", "x")
	if err := os.Symlink(filepath.Join(skills, "shared"), filepath.Join(skills, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(skills, "nowhere"), filepath.Join(skills, "broken")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skills, "empty", "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"real": true, "nested": true, "linked": true, "broken": false, "empty": false, "absent": false}
	p := NewProvider(m)
	check := func(when string) {
		t.Helper()
		for n, w := range want {
			if got := p.HostHasSkill(n); got != w {
				t.Fatalf("%s: HostHasSkill(%q) = %v, want %v", when, n, got, w)
			}
		}
	}
	check("before a bundle")
	if _, err := m.Ensure(); err != nil {
		t.Fatal(err)
	}
	check("with a bundle") // the bundle's own skills/ folder answers, as Grant.HasSkill does
}

// A link loop or a link to an enclosing tree is not followed: the walk shares
// walkAllowed's visited set and refusal, so the answer is "no file" at once and
// does not fan out over the loop.
func TestHostHasSkillDoesNotFollowLoopsOrEnclosingLinks(t *testing.T) {
	m, _, _ := urlServersManager(t, `{"mcpServers":{}}`, imageFacts(`{"mcpServers":{}}`))
	skills := filepath.Join(m.opts.Source, "skills")
	loop := filepath.Join(skills, "loop")
	if err := os.MkdirAll(loop, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		if err := os.Symlink(loop, filepath.Join(loop, n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Dir(m.opts.Source), filepath.Join(skills, "up")); err != nil {
		t.Fatal(err)
	}
	p := NewProvider(m)
	start := time.Now()
	for _, n := range []string{"loop", "up"} {
		if p.HostHasSkill(n) {
			t.Errorf("HostHasSkill(%q) = true", n)
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the walk took %v: a link loop fans out", d)
	}
}

// Final review item 2: EntryCommandsFunc is read once per Ensure, so the hash
// and the probe see the same commands even when the func's answer changes
// between calls (a plugin added mid-build): the bundle's lock never holds a
// command its hash was not made from.
func TestEnsureReadsEntryCommandsFuncOnce(t *testing.T) {
	m, _ := entryManager(t, map[string]bool{"agentbox-env": true, "acme-db": true, "late": true}, []string{"agentbox-env"})
	calls := 0
	m.opts.EntryCommandsFunc = func() []string {
		calls++
		if calls == 1 {
			return []string{"acme-db"}
		}
		return []string{"acme-db", "late"}
	}
	b := mustEnsure(t, m)
	if calls != 1 {
		t.Fatalf("EntryCommandsFunc was read %d times in one Ensure", calls)
	}
	if _, ok := b.Lock.EntryResolves["late"]; ok || !b.Lock.EntryResolves["acme-db"] {
		t.Fatalf("the lock's commands are not the hash's: %v", b.Lock.EntryResolves)
	}
	if h, _, _ := m.sourceHash(false, readMCPSource(m.opts.MCPFile), ImportSet{}, []string{"acme-db", "agentbox-env"}); h != b.Hash {
		t.Fatalf("hash %s is not the one of the probed commands (%s)", b.Hash, h)
	}
}

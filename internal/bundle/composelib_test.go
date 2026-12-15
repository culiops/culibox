package bundle

import (
	"encoding/json"
	"reflect"
	"testing"
)

func libServer(name, probe string) LibServer {
	return LibServer{Name: name, Entry: name, Probe: probe,
		Server: map[string]any{"type": "stdio", "command": "agentbox-env", "args": []string{"tok", "--", probe}}}
}

func TestComposeWithLibraryPrecedence(t *testing.T) {
	cmd := func(c string) map[string]any { return map[string]any{"command": c} }
	cases := []struct {
		name    string
		user    map[string]any
		image   map[string]any
		entries []EntryServer
		lib     []LibServer
		want    string // the "command" or "args[0]" that wins for server x
		drops   []Drop
	}{
		{
			name: "library beats host", user: map[string]any{"x": cmd("host")},
			lib: []LibServer{libServer("x", "mcp-x")}, want: "agentbox-env",
			drops: []Drop{{Kind: "mcp", Name: "x", Reason: "replaced by the library's x"}},
		},
		{
			name: "entry beats library", lib: []LibServer{libServer("x", "mcp-x")},
			entries: []EntryServer{{Server: "x", Entry: "tok-x", Command: "mcp-x", Args: []string{"tok-x", "--", "mcp-x"}}},
			want:    "agentbox-env",
			drops:   []Drop{{Kind: "mcp", Name: "x", Entry: "x", Reason: "replaced by token entry tok-x"}},
		},
		{
			name: "image beats library", image: map[string]any{"x": cmd("image")},
			lib: []LibServer{libServer("x", "mcp-x")}, want: "image",
			drops: []Drop{{Kind: "mcp", Name: "x", Entry: "x", Reason: "replaced by the image's x"}},
		},
		{
			name: "image beats entry", image: map[string]any{"x": cmd("image")},
			entries: []EntryServer{{Server: "x", Entry: "tok-x", Command: "mcp-x", Args: []string{"tok-x", "--", "mcp-x"}}},
			want:    "image",
			drops:   []Drop{{Kind: "mcp", Name: "x", Reason: "replaced by the image's x"}},
		},
		{
			name: "host, library and entry of one name leave one drop",
			user: map[string]any{"x": cmd("host")}, lib: []LibServer{libServer("x", "mcp-x")},
			entries: []EntryServer{{Server: "x", Entry: "tok-x", Command: "mcp-x", Args: []string{"tok-x", "--", "mcp-x"}}},
			want:    "agentbox-env",
			drops:   []Drop{{Kind: "mcp", Name: "x", Entry: "x", Reason: "replaced by token entry tok-x"}},
		},
		{
			name: "image beats host (unchanged: no drop)", user: map[string]any{"x": cmd("host")},
			image: map[string]any{"x": cmd("image")}, want: "image",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, drops := ComposeWithLibrary(c.user, c.image, nil, nil, c.entries, c.lib, "agentbox-env")
			m, _ := got["x"].(map[string]any)
			cmdv, _ := m["command"].(string)
			if cmdv != c.want {
				t.Fatalf("x = %v, want command %q", got["x"], c.want)
			}
			if len(c.drops) == 0 && len(drops) == 0 {
				return
			}
			if !reflect.DeepEqual(drops, c.drops) {
				t.Fatalf("drops = %+v, want %+v", drops, c.drops)
			}
		})
	}
}

func TestComposeWithLibraryKeepsHostDropsOfOthers(t *testing.T) {
	in := []Drop{{Kind: "mcp", Name: "other", Reason: "uses ${VAR}"}, {Kind: "mcp", Name: "x", Reason: "uses ${VAR}"}}
	_, drops := ComposeWithLibrary(nil, nil, nil, in, nil, []LibServer{libServer("x", "mcp-x")}, "agentbox-env")
	want := []Drop{{Kind: "mcp", Name: "other", Reason: "uses ${VAR}"},
		{Kind: "mcp", Name: "x", Reason: "replaced by the library's x"}}
	if !reflect.DeepEqual(drops, want) {
		t.Fatalf("drops = %+v", drops)
	}
}

// ComposeSessionMCP delegates to ComposeWithLibrary with no Library servers; the
// guard that its behaviour is unchanged is the whole of sessionmcp_test.go
// (TestComposePrecedence, TestComposeProbe, TestComposeServerShape and the
// SessionMCP tests), which this change leaves as they were.

func TestComposeImageReplacesLibraryAndEntryOnce(t *testing.T) {
	image := map[string]any{"x": map[string]any{"command": "image"}}
	e := []EntryServer{{Server: "x", Entry: "tok-x", Command: "mcp-x", Args: []string{"tok-x", "--", "mcp-x"}}}
	got, drops := ComposeWithLibrary(nil, image, nil, nil, e, []LibServer{libServer("x", "mcp-x")}, "agentbox-env")
	if got["x"].(map[string]any)["command"] != "image" {
		t.Fatalf("x = %v", got["x"])
	}
	want := []Drop{{Kind: "mcp", Name: "x", Entry: "x", Reason: "replaced by the image's x"}}
	if !reflect.DeepEqual(drops, want) {
		t.Fatalf("drops = %+v, want one", drops)
	}
}

func TestComposeLibraryProbe(t *testing.T) {
	want := []Drop{{Kind: "mcp", Name: "x", Entry: "x", Code: CodeImage, Reason: "not available in this box"}}
	t.Run("missing program", func(t *testing.T) {
		got, drops := ComposeWithLibrary(nil, nil, map[string]bool{"agentbox-env": true, "mcp-x": false}, nil,
			nil, []LibServer{libServer("x", "mcp-x")}, "agentbox-env")
		if _, ok := got["x"]; ok {
			t.Fatal("a server whose program is missing was kept")
		}
		if !reflect.DeepEqual(drops, want) {
			t.Fatalf("drops = %+v", drops)
		}
	})
	t.Run("missing launcher", func(t *testing.T) {
		got, drops := ComposeWithLibrary(nil, nil, map[string]bool{"mcp-x": true}, nil,
			nil, []LibServer{libServer("x", "mcp-x")}, "agentbox-env")
		if _, ok := got["x"]; ok || !reflect.DeepEqual(drops, want) {
			t.Fatalf("got %v drops %+v", got, drops)
		}
	})
	t.Run("empty launcher", func(t *testing.T) {
		got, drops := ComposeWithLibrary(nil, nil, nil, nil, nil, []LibServer{libServer("x", "mcp-x")}, "")
		if _, ok := got["x"]; ok || !reflect.DeepEqual(drops, want) {
			t.Fatalf("got %v drops %+v", got, drops)
		}
	})
	t.Run("a url server is never probed", func(t *testing.T) {
		u := LibServer{Name: "kb", Entry: "kb", Server: map[string]any{"type": "http", "url": "https://kb.example.com/mcp"}}
		got, drops := ComposeWithLibrary(nil, nil, map[string]bool{}, nil, nil, []LibServer{u}, "agentbox-env")
		if _, ok := got["kb"]; !ok || len(drops) != 0 {
			t.Fatalf("got %v drops %+v", got, drops)
		}
	})
	t.Run("nothing probed keeps it", func(t *testing.T) {
		got, drops := ComposeWithLibrary(nil, nil, nil, nil, nil, []LibServer{libServer("x", "mcp-x")}, "/shim")
		if _, ok := got["x"]; !ok || len(drops) != 0 {
			t.Fatalf("got %v drops %+v", got, drops)
		}
	})
}

// libServers is what library.Resolve builds for a grafana and a sentry pick and
// one remote server, all with the one launcher.
func libServers() []LibServer {
	return []LibServer{
		{Name: "grafana", Entry: "grafana", Probe: "mcp-grafana",
			Server: map[string]any{"type": "stdio", "command": EntryLauncher, "args": []string{"grafana-tok", "--", "mcp-grafana"}}},
		{Name: "sentry", Entry: "sentry", Probe: "sentry-mcp",
			Server: map[string]any{"type": "stdio", "command": EntryLauncher, "args": []string{"sentry-tok", "--", "sentry-mcp"}}},
		{Name: "docs-kb", Entry: "docs-kb",
			Server: map[string]any{"type": "http", "url": "https://docs-kb.example.com/mcp"}},
	}
}

// SessionMCPLib composes the Library servers from the grant's bundle and its
// probe: a stdio server whose program the probe did not find is left out as
// image ("not available in this box", kind mcp), one it found composes, a url
// server needs no probe, and the reach check leaves out what the box cannot
// reach. The document has no Key: it is one session's, never a file shared by
// key, and the shared writer refuses it.
func TestSessionMCPLib(t *testing.T) {
	// sentry-mcp was asked and not found; mcp-grafana was found.
	m, _ := entryManager(t, map[string]bool{"npx": true, "agentbox-env": true, "mcp-grafana": true, "sentry-mcp": false},
		[]string{"agentbox-env", "mcp-grafana", "sentry-mcp"})
	p := NewProvider(m)
	type doc struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	read := func(t *testing.T, b []byte) doc {
		t.Helper()
		var d doc
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}

	got, err := p.SessionMCPLib(nil, true, nil, nil, libServers(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// The host's own servers (mine, grafana) never reach a bundle (Library
	// slice 2), so an inheriting account gets no replaced-by row either.
	d := read(t, got.Doc)
	if d.MCPServers["grafana"]["command"] != EntryLauncher || d.MCPServers["docs-kb"]["url"] != "https://docs-kb.example.com/mcp" ||
		d.MCPServers["mine"] != nil || d.MCPServers["cbm"] == nil || d.MCPServers["sentry"] != nil {
		t.Fatalf("doc = %s", got.Doc)
	}
	want := []Drop{
		{Kind: "mcp", Name: "sentry", Entry: "sentry", Code: CodeImage, Reason: ReasonNotInBox},
	}
	if !reflect.DeepEqual(got.Drops, want) {
		t.Fatalf("drops = %+v", got.Drops)
	}
	if got.Key != "" {
		t.Fatalf("a Library document has key %q", got.Key)
	}
	if _, err := p.WriteSessionMCP("deadbeef", got.Key, got.Doc); err == nil {
		t.Fatal("the shared writer took a Library document")
	}

	// A non-inheriting account: the image's servers and the Library's, never the host's.
	solo, err := p.SessionMCPLib(nil, false, nil, nil, libServers(), nil)
	if err != nil {
		t.Fatal(err)
	}
	d = read(t, solo.Doc)
	if d.MCPServers["mine"] != nil || d.MCPServers["cbm"] == nil || d.MCPServers["grafana"] == nil || d.MCPServers["docs-kb"] == nil {
		t.Fatalf("non-inheriting doc = %s", solo.Doc)
	}

	// The reach check leaves out the remote Library server, coded.
	left, err := p.SessionMCPLib(nil, false, nil, nil, libServers(), reachRefusing("docs-kb.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if d = read(t, left.Doc); d.MCPServers["docs-kb"] != nil || left.LeftOut != 1 {
		t.Fatalf("doc = %s, left out %d", left.Doc, left.LeftOut)
	}
	if n := len(left.Drops); n == 0 || left.Drops[n-1].Code != "not_allowed" || left.Drops[n-1].Name != "docs-kb" || left.Drops[n-1].Kind != "mcp" {
		t.Fatalf("drops = %+v", left.Drops)
	}

	// SessionMCP is SessionMCPLib without a Library: today's key and document.
	plain, err := p.SessionMCP(nil, true, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	none, err := p.SessionMCPLib(nil, true, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain.Key == "" || plain.Key != none.Key || string(plain.Doc) != string(none.Doc) {
		t.Fatalf("SessionMCP %q vs SessionMCPLib(nil) %q", plain.Key, none.Key)
	}
}

// A Library entry that needs a token is the in-box pipe, a command server with
// no url and no probe (library.Resolve builds it so): a bound box whose
// websites lack the entry's host keeps it, because the box connects to the
// broker, never to that host. The reach check is never asked about it and the
// image is not probed for node. A url server of the same host is still refused.
func TestComposeBearerNotReachChecked(t *testing.T) {
	pipe := LibServer{Name: "docs-kb", Entry: "docs-kb",
		Server: map[string]any{"type": "stdio", "command": "node", "args": []string{BoxLibraryDir + "/culibox-mcp.js", "docs-kb"}}}
	plain := LibServer{Name: "kb-open", Entry: "kb-open",
		Server: map[string]any{"type": "http", "url": "https://kb.example.com/open"}}
	var asked []string
	reach := func(raw string) ReachVerdict {
		asked = append(asked, raw)
		return ReachVerdict{Host: "kb.example.com", Port: 443, Code: "not_allowed", Allowable: true}
	}
	// The probe found nothing: neither node nor the launcher.
	servers, drops, leftOut := ComposeLibraryReach(nil, nil, map[string]bool{}, nil, nil, []LibServer{pipe, plain}, EntryLauncher, reach)
	if !reflect.DeepEqual(servers["docs-kb"], pipe.Server) {
		t.Fatalf("the pipe was not kept: %v", servers)
	}
	if _, ok := servers["kb-open"]; ok || leftOut != 1 {
		t.Fatalf("the url server was kept: %v (left out %d)", servers, leftOut)
	}
	want := []Drop{{Kind: "mcp", Name: "kb-open", Entry: "kb-open", Reason: "kb.example.com is not allowed", Host: "kb.example.com", Port: 443,
		Code: "not_allowed", Allowable: true}}
	if !reflect.DeepEqual(drops, want) {
		t.Fatalf("drops = %+v", drops)
	}
	if !reflect.DeepEqual(asked, []string{"https://kb.example.com/open"}) {
		t.Fatalf("the reach check was asked %q", asked)
	}
}

// Every drop of a Library server names the Library entry, not the server: a
// server called sentry-prod belongs to the entry sentry (#448). That holds for
// the row that says the image's server of the name replaced it and for the
// reach check's refusal.
func TestComposeLibraryDropsNameTheEntry(t *testing.T) {
	multi := func(name string) LibServer {
		l := libServer(name, "")
		l.Entry = "sentry"
		l.Server = map[string]any{"type": "http", "url": "https://" + name + ".example.com/mcp"}
		return l
	}
	t.Run("replaced by the image's", func(t *testing.T) {
		_, drops := ComposeWithLibrary(nil, map[string]any{"sentry-prod": map[string]any{"command": "image"}}, nil, nil, nil,
			[]LibServer{multi("sentry-prod")}, "agentbox-env")
		want := []Drop{{Kind: "mcp", Name: "sentry-prod", Entry: "sentry", Reason: "replaced by the image's sentry-prod"}}
		if !reflect.DeepEqual(drops, want) {
			t.Fatalf("drops %+v\nwant  %+v", drops, want)
		}
	})
	t.Run("refused by the reach check", func(t *testing.T) {
		reach := func(url string) ReachVerdict {
			return ReachVerdict{Code: "not_allowed", Host: "x.example.com", Port: 443}
		}
		_, drops, left := ComposeLibraryReach(map[string]any{"mine": map[string]any{"type": "http", "url": "https://mine.example.com"}},
			nil, nil, nil, nil, []LibServer{multi("sentry-prod"), multi("sentry-staging")}, "agentbox-env", reach)
		entries := map[string]string{}
		for _, d := range drops {
			entries[d.Name] = d.Entry
		}
		if left != 3 || entries["sentry-prod"] != "sentry" || entries["sentry-staging"] != "sentry" || entries["mine"] != "" {
			t.Fatalf("left %d, entries by server %v", left, entries)
		}
	})
}

func TestMCPRejectReason(t *testing.T) {
	ok := map[string]bool{"node": true}
	cases := []struct {
		name string
		srv  map[string]any
		res  map[string]bool
		want string
	}{
		{"stdio the image has", map[string]any{"command": "node", "args": []any{"a.js"}}, ok, ""},
		{"url", map[string]any{"type": "http", "url": "https://mcp.example.com/x"}, nil, ""},
		{"image lacks it", map[string]any{"command": "node"}, map[string]bool{}, "command node does not exist inside the box image"},
		{"nil resolves refuses stdio", map[string]any{"command": "node"}, nil, "command node does not exist inside the box image"},
		{"${VAR} in args", map[string]any{"command": "node", "args": []any{"${HOME}/x"}}, ok, ReasonUnresolvedVar},
		{"literal env", map[string]any{"command": "node", "env": map[string]any{"A": "b"}}, ok, "declares literal env values; materializing them would write a secret into the bundle"},
		{"neither", map[string]any{"type": "stdio"}, ok, "has neither a url nor a command"},
	}
	for _, c := range cases {
		got, bad := MCPRejectReason(c.srv, c.res)
		if bad != (c.want != "") || got != c.want {
			t.Errorf("%s: got %q %v, want %q", c.name, got, bad, c.want)
		}
		// the filter's own path says the same for the named type
		if got2, bad2 := rejectReason(mcpServer(c.srv), c.res); got2 != got || bad2 != bad {
			t.Errorf("%s: rejectReason differs: %q %v", c.name, got2, bad2)
		}
	}
}

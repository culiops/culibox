package bundle

import (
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
			drops:   []Drop{{Kind: "mcp", Name: "x", Reason: "replaced by token entry tok-x"}},
		},
		{
			name: "image beats library", image: map[string]any{"x": cmd("image")},
			lib: []LibServer{libServer("x", "mcp-x")}, want: "image",
			drops: []Drop{{Kind: "mcp", Name: "x", Reason: "replaced by the image's x"}},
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
			drops:   []Drop{{Kind: "mcp", Name: "x", Reason: "replaced by token entry tok-x"}},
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
	want := []Drop{{Kind: "mcp", Name: "x", Reason: "replaced by the image's x"}}
	if !reflect.DeepEqual(drops, want) {
		t.Fatalf("drops = %+v, want one", drops)
	}
}

func TestComposeLibraryProbe(t *testing.T) {
	want := []Drop{{Kind: "mcp", Name: "x", Code: CodeImage, Reason: "not available in this box"}}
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

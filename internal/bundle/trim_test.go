package bundle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Library slice 2 (B5): the inherit tick brings CLAUDE.md, the settings
// keep-list, agents and commands into a box. The host's skills, MCP servers
// and plugins come from the Library instead, so the bundle carries none of
// them: no skills folder, no host server in mcp.json (the image's stay), no
// enabledPlugins in settings.json, no plugin mount and no plugin snapshot.
func TestBundleTrimmedScopeHasNoSkillsMCPPlugins(t *testing.T) {
	src := realisticSource(t)
	writeSettings(t, src, `{"model":"claude-opus-5","enabledPlugins":{"demo@official":true}}`)
	pluginTree(t, src)
	mcpFile := filepath.Join(filepath.Dir(src), ".claude.json")
	if err := os.WriteFile(mcpFile, []byte(`{"mcpServers":{
		"web":{"type":"http","url":"https://mcp.example.com/mcp"},
		"local":{"command":"npx","args":["x"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	m, err := New(Options{Source: src, Root: root, MCPFile: mcpFile,
		Prober: &fakeImageProbe{id: "img1", facts: ImageFacts{HasMCP: true,
			MCP:      []byte(`{"mcpServers":{"img":{"command":"img-mcp"}}}`),
			Resolves: map[string]bool{"npx": true, "img-mcp": true}}}})
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewProvider(m).For("claude", true)
	if err != nil {
		t.Fatal(err)
	}

	// What still comes along.
	for _, want := range []string{"CLAUDE.md", "agents/reviewer.md", "commands/deploy.md", "settings.json", mcpName, imageMCPName} {
		if _, err := os.Stat(filepath.Join(g.Dir, want)); err != nil {
			t.Errorf("the bundle lacks %s: %v", want, err)
		}
	}
	// No skills folder, so no skills mount.
	if _, err := os.Lstat(filepath.Join(g.Dir, "skills")); !os.IsNotExist(err) {
		t.Errorf("the bundle carries a skills folder: %v", err)
	}
	for _, mt := range g.Mounts {
		if strings.HasSuffix(mt.Box, "/.claude/skills") || strings.Contains(mt.Box, "/.claude/plugins") {
			t.Errorf("the box mounts %s from %s", mt.Box, mt.Host)
		}
	}
	// mcp.json: the image's servers only.
	merged, err := readServers(filepath.Join(g.Dir, mcpName))
	if err != nil {
		t.Fatal(err)
	}
	if len(merged) != 1 || merged["img"] == nil {
		t.Errorf("mcp.json = %v, want the image's server only", merged)
	}
	// settings.json: the keep-list without enabledPlugins.
	b, err := os.ReadFile(filepath.Join(g.Dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(b, &settings); err != nil {
		t.Fatal(err)
	}
	if _, ok := settings["enabledPlugins"]; ok {
		t.Errorf("settings.json keeps enabledPlugins: %s", b)
	}
	if settings["model"] != "claude-opus-5" {
		t.Errorf("settings.json lost the keep-list: %s", b)
	}
	// No plugin drop row (nothing was tried) and no snapshot dir under the root.
	for _, d := range g.Drops {
		if d.Kind == "plugins" || d.Kind == "mcp" && d.Name == "*" {
			t.Errorf("unexpected drop %+v", d)
		}
	}
	ents, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "plugins-") {
			t.Errorf("a plugin snapshot was made: %s", e.Name())
		}
	}
	// A host skill, server or plugin change does not rebuild the bundle.
	if err := os.WriteFile(filepath.Join(src, "skills", "demo", "SKILL.md"), []byte("# changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mcpFile, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	g2, err := NewProvider(m).For("claude", true)
	if err != nil {
		t.Fatal(err)
	}
	if g2.Hash != g.Hash {
		t.Errorf("a host skill or MCP change rebuilt the bundle: %s -> %s", g.Hash, g2.Hash)
	}
}

// The box bundle's allowlist lost skills; host-tier accounts keep the four
// names (provision.go links them), through their own list.
func TestBoxAllowlistLeavesSkillsOut(t *testing.T) {
	var box []string
	for _, e := range allowlist {
		box = append(box, e.rel)
	}
	if got := strings.Join(box, ","); got != "CLAUDE.md,agents,commands" {
		t.Fatalf("box allowlist = %s", got)
	}
	if got := strings.Join(AllowlistNames(), ","); got != "CLAUDE.md,skills,agents,commands" {
		t.Fatalf("AllowlistNames (host-tier accounts) = %s", got)
	}
}

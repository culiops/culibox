package bundle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeLayoutFlags(t *testing.T) {
	l, ok := LayoutFor("/usr/local/bin/claude") // absolute path must still match
	if !ok {
		t.Fatal("no layout for claude")
	}
	flags := l.Flags("/b")
	joined := strings.Join(flags, " ")

	// Flags run INSIDE the container, so they must name in-box paths; a host
	// path here produces "Settings file not found" at spawn — something only a
	// real container catches, so it is pinned here.
	for _, want := range []string{"--strict-mcp-config", "--setting-sources user",
		"--mcp-config " + BoxBundleDir + "/mcp.json", "--settings " + BoxBundleDir + "/settings.json"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
	// --mcp-config is variadic; last position would swallow a following argument.
	if flags[len(flags)-1] == "--mcp-config" || flags[len(flags)-2] == "--mcp-config" {
		t.Fatalf("--mcp-config must not be last: %q", joined)
	}
}

// The quick-shell profile must never be handed agent flags.
func TestShellBinsHaveNoLayout(t *testing.T) {
	for _, bin := range []string{"bash", "zsh", "/usr/bin/zsh", "sh"} {
		if _, ok := LayoutFor(bin); ok {
			t.Fatalf("%q must not get an agent layout", bin)
		}
	}
}

// A bind mount whose source does not exist makes docker fail the whole box, so
// optional entries are filtered out rather than assumed present.
func TestMountsSkipAbsentSources(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, _ := LayoutFor("claude")
	got := l.MountsFor(dir, "/home/agent", func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	})
	// The bundle root plus the one existing file.
	if len(got) != 2 {
		t.Fatalf("expected the bundle root and the existing entry, got %+v", got)
	}
	if got[0].Box != BoxBundleDir {
		t.Fatalf("the bundle root must be mounted so the flags resolve: %+v", got[0])
	}
	if !strings.HasSuffix(got[1].Box, "/.claude/CLAUDE.md") {
		t.Fatalf("wrong mount target: %+v", got[1])
	}
}

// The claude layout delivers a session's Library skills as one plugin,
// culibox-library, in the session's plugins folder: --plugin-dir loads a
// plugin's skills for every account, also under --setting-sources user, which
// leaves an --add-dir folder's skills out (#453, measured on claude 2.1.325).
// The plugin's name, its folders and its manifest are the layout's, never the
// session layer's, and there is no --add-dir any more.
func TestClaudeLayoutLibraryFlags(t *testing.T) {
	l, ok := LayoutFor("/usr/local/bin/claude")
	if !ok || !l.TakesLibrarySkills() {
		t.Fatal("the claude layout takes no Library skills")
	}
	if BoxLibraryDir != "/opt/agent-library" || l.LibrarySkillsPlugin != "culibox-library" || l.LibrarySkills != "skills" {
		t.Fatalf("dir %q plugin %q skills %q", BoxLibraryDir, l.LibrarySkillsPlugin, l.LibrarySkills)
	}
	if got := l.LibrarySkillsDir(); got != "plugins/culibox-library/skills" {
		t.Fatalf("skills folder %q", got)
	}
	rel, body := l.LibrarySkillsManifest()
	if rel != ".claude-plugin/plugin.json" {
		t.Fatalf("manifest at %q", rel)
	}
	var man map[string]any
	if err := json.Unmarshal(body, &man); err != nil || len(man) != 2 || man["name"] != "culibox-library" || man["version"] != "1.0.0" {
		t.Fatalf("manifest %s: %v", body, err)
	}
	if got := l.LibrarySkillAs("tf-review"); got != "culibox-library:tf-review" {
		t.Fatalf("listed as %q", got)
	}
	// Each call is a fresh copy: a caller cannot change the next session's manifest.
	_, b1 := l.LibrarySkillsManifest()
	b1[0] = 'x'
	if _, b2 := l.LibrarySkillsManifest(); b2[0] != '{' {
		t.Fatalf("manifest shared: %s", b2)
	}
	if sh, ok := LayoutFor("bash"); ok && sh.TakesLibrarySkills() {
		t.Fatalf("a shell layout takes skills: %+v", sh)
	}
	if (Layout{}).TakesLibrarySkills() || (Layout{}).LibrarySkillsDir() != "" {
		t.Fatal("an empty layout takes skills")
	}
}

// No Library plugin may take the name of the plugin a layout delivers skills
// in, in any letter case: the two would share one folder and one name.
func TestReservedPluginName(t *testing.T) {
	for _, n := range []string{"culibox-library", "CuliBox-Library", "CULIBOX-LIBRARY"} {
		if !ReservedPluginName(n) {
			t.Fatalf("%q is not reserved", n)
		}
	}
	for _, n := range []string{"", "culibox", "culibox-library2", "acme", "culibox_library"} {
		if ReservedPluginName(n) {
			t.Fatalf("%q is reserved", n)
		}
	}
}

// The claude layout hands a session's plugins folder to the agent with
// --plugin-dir; an agent without the capability (a shell) has neither field.
func TestClaudeLayoutLibraryPluginFlags(t *testing.T) {
	l, ok := LayoutFor("/usr/local/bin/claude")
	if !ok || l.LibraryPluginFlags == nil {
		t.Fatal("the claude layout has no plugin flags")
	}
	dir := BoxLibraryDir + "/claude-3/" + l.LibraryPlugins
	if got := l.LibraryPluginFlags(dir); strings.Join(got, "\x00") != "--plugin-dir\x00"+dir {
		t.Fatalf("flags = %q", got)
	}
	if l.LibraryPlugins != "plugins" {
		t.Fatalf("plugins folder %q", l.LibraryPlugins)
	}
	if sh, ok := LayoutFor("bash"); ok && (sh.LibraryPluginFlags != nil || sh.LibraryPlugins != "") {
		t.Fatalf("a shell layout takes plugins: %+v", sh)
	}
}

// Where a Host session reads the user's own skills, and how one is called, is the
// agent's layout's to say (#485).
func TestLayoutHostSkills(t *testing.T) {
	l, ok := LayoutFor("/usr/local/bin/claude")
	if !ok || l.HostSkills == nil {
		t.Fatal("claude says nothing of Host skills")
	}
	h := *l.HostSkills
	if got := h.CallAs("notes"); got != "/notes" {
		t.Fatalf("call = %q", got)
	}
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"HOME": "/home/u"}, "/home/u/.claude/skills"},
		{map[string]string{"HOME": "/home/u", "CLAUDE_CONFIG_DIR": ""}, "/home/u/.claude/skills"},
		{map[string]string{"HOME": "/home/u", "CLAUDE_CONFIG_DIR": "/srv/cfg"}, "/srv/cfg/skills"},
		{map[string]string{"CLAUDE_CONFIG_DIR": "/srv/cfg"}, "/srv/cfg/skills"},
		// Nothing to tell: no folder is better than a wrong one.
		{map[string]string{"HOME": "/home/u", "CLAUDE_CONFIG_DIR": "rel/cfg"}, ""},
		{map[string]string{"HOME": "rel"}, ""},
		{map[string]string{}, ""},
	} {
		if got := h.Folder(c.env); got != c.want {
			t.Errorf("Folder(%v) = %q, want %q", c.env, got, c.want)
		}
	}
	if _, ok := LayoutFor("bash"); ok {
		t.Fatal("bash has no layout, so it takes no skills")
	}
}

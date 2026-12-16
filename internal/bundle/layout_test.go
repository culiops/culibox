package bundle

import (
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

// The claude layout hands a session's Library folder to the agent with
// --add-dir: a read-only <dir>/.claude/skills/<name>/SKILL.md given that way
// loads (measured in Task 0, design section 12 item 3b). Both the flag and the
// skills folder are the layout's, never the session layer's.
func TestClaudeLayoutLibraryFlags(t *testing.T) {
	l, ok := LayoutFor("/usr/local/bin/claude")
	if !ok || l.LibraryFlags == nil {
		t.Fatal("the claude layout has no Library flags")
	}
	dir := BoxLibraryDir + "/claude-3"
	if got := l.LibraryFlags(dir); strings.Join(got, "\x00") != "--add-dir\x00"+dir {
		t.Fatalf("flags = %q", got)
	}
	if BoxLibraryDir != "/opt/agent-library" || l.LibrarySkills != ".claude/skills" {
		t.Fatalf("dir %q skills %q", BoxLibraryDir, l.LibrarySkills)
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

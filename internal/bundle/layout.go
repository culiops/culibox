package bundle

import "path/filepath"

// Mount is a read-only bind mount a bundle needs inside the box. Declared here
// rather than reusing the box package's type so the two packages stay
// independent; the caller converts.
type Mount struct{ Host, Box string }

// Layout describes how one agent binary consumes a bundle: what must be mounted
// where, and what flags point the agent at the rest.
type Layout struct {
	Bin    string
	Mounts func(dir, home string) []Mount
	Flags  func(dir string) []string
	// LibraryFlags points the agent at one session's Library folder, an in-box
	// path under BoxLibraryDir; nil for an agent that takes no Library skills.
	// LibrarySkills is where, under that folder, the skills are laid out (a
	// relative slash path): both are the agent's own convention (design §18).
	LibraryFlags  func(dir string) []string
	LibrarySkills string
	// LibraryPluginFlags points the agent at a folder of plugins, one child
	// folder per plugin (an in-box path under BoxLibraryDir); nil for an agent
	// that takes no plugins, which leaves every Library plugin out. LibraryPlugins
	// is where, under a session's Library folder, the plugin copies are laid out
	// (a relative slash path). Both are the agent's own convention (design §18).
	LibraryPluginFlags func(dir string) []string
	LibraryPlugins     string
}

// BoxBundleDir is where the bundle itself is mounted inside the box. The flags
// are executed IN the container, so they must name in-box paths — pointing them
// at the host directory yields "Settings file not found" at spawn.
const BoxBundleDir = "/opt/agent-bundle"

// BoxLibraryDir is where a box mounts its Library folder (read-only): one
// folder per box, holding one folder per session (library.Sessions).
const BoxLibraryDir = "/opt/agent-library"

// layouts is the registry. Only the Claude CLI is implemented; another agent
// means another entry, not a redesign.
var layouts = []Layout{
	{
		Bin: "claude",
		Mounts: func(dir, home string) []Mount {
			cfg := filepath.Join(home, ".claude")
			return []Mount{
				// The bundle root, so the flags below can name in-box paths.
				{Host: dir, Box: BoxBundleDir},
				{Host: filepath.Join(dir, "CLAUDE.md"), Box: filepath.Join(cfg, "CLAUDE.md")},
				// No skills mount: a bundle carries no skills (they come from
				// the Library, through LibraryFlags).
				{Host: filepath.Join(dir, "agents"), Box: filepath.Join(cfg, "agents")},
				{Host: filepath.Join(dir, "commands"), Box: filepath.Join(cfg, "commands")},
			}
		},
		Flags: func(_ string) []string {
			// --mcp-config is variadic: it would swallow a following positional,
			// so it must never be last. --strict-mcp-config confines MCP loading
			// to the pinned file. --setting-sources user is the control that
			// stops a settings.json inside the MOUNTED WORKSPACE from running its
			// hooks — arbitrary code from an untrusted repo, which matters more
			// than the MCP listing does.
			return []string{
				"--mcp-config", filepath.Join(BoxBundleDir, mcpName),
				"--settings", filepath.Join(BoxBundleDir, "settings.json"),
				"--setting-sources", "user",
				"--strict-mcp-config",
			}
		},
		// A read-only <dir>/.claude/skills/<name>/SKILL.md given by --add-dir
		// <dir> loads, after the user's own skills (measured on claude 2.1.325,
		// design section 12 item 3b). --add-dir is variadic too, so it is never
		// the last option before a positional: Build puts "--" first.
		LibraryFlags:  func(dir string) []string { return []string{"--add-dir", dir} },
		LibrarySkills: ".claude/skills",
		// "--plugin-dir <folder of plugins>" loads each child of the folder as a
		// plugin, from a read-only folder, and a Library plugin replaces a host
		// plugin of its name; with --strict-mcp-config a plugin's own MCP servers
		// are not loaded, so only the servers CuliBox composes run (design section
		// 19.1, items 1, 2 and 4, measured). The flag is
		// last before a positional either: Build puts "--" first, as for --add-dir.
		LibraryPluginFlags: func(dir string) []string { return []string{"--plugin-dir", dir} },
		LibraryPlugins:     "plugins",
	},
}

// LayoutFor returns the layout for an agent binary, matched on basename so a
// configured absolute path still resolves — and so the quick-shell profile
// (bash/zsh) never receives agent flags.
func LayoutFor(bin string) (Layout, bool) {
	base := filepath.Base(bin)
	for _, l := range layouts {
		if l.Bin == base {
			return l, true
		}
	}
	return Layout{}, false
}

// MountsFor returns only the mounts whose source actually exists, so an absent
// optional entry (no agents/ directory, say) does not make docker fail the whole
// box on a missing bind source.
func (l Layout) MountsFor(dir, home string, exists func(string) bool) []Mount {
	var out []Mount
	for _, m := range l.Mounts(dir, home) {
		if exists(m.Host) {
			out = append(out, m)
		}
	}
	return out
}

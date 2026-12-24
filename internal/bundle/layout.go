package bundle

import (
	"path"
	"path/filepath"
	"strings"
)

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
	// LibrarySkillsPlugin is the plugin a session's Library skills are
	// delivered in: one folder of that name in LibraryPlugins, holding the
	// skills in LibrarySkills (a relative slash path in the plugin's folder),
	// one folder per skill, and LibrarySkillsManifest. The agent is pointed at
	// it by LibraryPluginFlags, as at a Library plugin. No Library plugin may
	// take the name in any letter case (ReservedPluginName). "" for an agent
	// that takes no Library skills. All of it is the agent's own convention
	// (design §18).
	LibrarySkillsPlugin string
	LibrarySkills       string
	// LibrarySkillsManifest is that plugin's manifest: its relative slash path
	// in the plugin's folder and its content, a fresh copy on each call.
	LibrarySkillsManifest func() (rel string, body []byte)
	// LibrarySkillAs is the name the agent lists a Library skill under.
	LibrarySkillAs func(name string) string
	// LibraryPluginFlags points the agent at a folder of plugins, one child
	// folder per plugin (an in-box path under BoxLibraryDir); nil for an agent
	// that takes no plugins, which leaves every Library plugin out. LibraryPlugins
	// is where, under a session's Library folder, the plugin copies are laid out
	// (a relative slash path). Both are the agent's own convention (design §18).
	LibraryPluginFlags func(dir string) []string
	LibraryPlugins     string
	// HostSkills is where the agent keeps the user's setup in a Host session, and
	// how a skill is called there; nil for an agent that takes none.
	HostSkills *HostSkills
	// LibrarySkillsHostFlags points the agent of a Host session at the skills
	// plugin's own folder (pluginDir, a host path), beside the user's own setup.
	// The folder of plugins that holds it is never named on Host: an agent may
	// watch such a folder and load whatever is dropped in it (#485).
	// LibraryHostRefuses is what a skill may not hold there, and
	// LibrarySkillsOff whether the agent would leave the plugin off in a run, and
	// where that is said. An agent takes Library skills on Host only with the
	// first two (TakesHostLibrarySkills).
	LibrarySkillsHostFlags func(pluginDir string) []string
	LibraryHostRefuses     *HostRefusals
	LibrarySkillsOff       func(HostRun) (where string, off bool)
}

// HostRun is what is known of a Host run for LibrarySkillsOff. "" ConfigDir or
// Cwd: not known, and nothing is read there. Env is the run's environment, by
// name; nil: not known.
type HostRun struct {
	ConfigDir, Cwd string
	Args           []string
	Env            func(name string) string
}

// HostRefusals is what lets a skill act without the agent deciding to, in the
// agent's own convention: the header keys that do, and the form of a command in
// the text that runs when the skill loads. In a box the box holds it; on Host
// nothing would.
type HostRefusals struct {
	HeaderKeys []string
	// ArgumentNames is the header key that names a skill's own placeholders, and
	// Inline gets those names, plain words only: a placeholder can hide a command.
	// It says what lets the text act (HostActs…), "" for nothing.
	ArgumentNames string
	Inline        func(text []byte, names []string) string
}

// HostSkills says how a skill is called on Host, and where the agent keeps its
// setup: in the folder the variable ConfigEnv names, else in HomeDir under HOME.
type HostSkills struct {
	ConfigEnv, HomeDir string
	CallAs             func(name string) string
}

// ConfigDir is the folder an agent started with env keeps its setup in; "" when
// env does not tell it (no absolute path).
func (h HostSkills) ConfigDir(env map[string]string) string {
	cfg := env[h.ConfigEnv]
	if cfg == "" {
		if home := env["HOME"]; filepath.IsAbs(home) {
			cfg = filepath.Join(home, h.HomeDir)
		}
	}
	if !filepath.IsAbs(cfg) {
		return ""
	}
	return cfg
}

// BoxBundleDir is where the bundle itself is mounted inside the box. The flags
// are executed IN the container, so they must name in-box paths — pointing them
// at the host directory yields "Settings file not found" at spawn.
const BoxBundleDir = "/opt/agent-bundle"

// BoxLibraryDir is where a box mounts its Library folder (read-only): one
// folder per box, holding one folder per session (library.Sessions).
const BoxLibraryDir = "/opt/agent-library"

// BoxToolsDir is where a box mounts the Library's tools: each version read-only
// in a folder of its own, <entry>/<vid>.
const BoxToolsDir = "/opt/culibox-tools"

// libraryPluginName is the claude layout's plugin of Library skills.
const libraryPluginName = "culibox-library"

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
				// the Library, as the skills plugin).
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
		// The Library skills are one plugin of the session's plugins folder:
		// a skill in an --add-dir folder is not loaded under --setting-sources
		// user (#453), a plugin's skills are, for every account, listed as
		// culibox-library:<name> (measured on claude 2.1.325). The manifest
		// holds the name and a version only: no hook, server or other part.
		LibrarySkillsPlugin: libraryPluginName,
		LibrarySkills:       "skills",
		LibrarySkillsManifest: func() (string, []byte) {
			return ".claude-plugin/plugin.json", []byte(`{"name": "` + libraryPluginName + `", "version": "1.0.0"}` + "\n")
		},
		LibrarySkillAs: func(name string) string { return libraryPluginName + ":" + name },
		// "--plugin-dir <folder of plugins>" loads each child of the folder as a
		// plugin, from a read-only folder, and a Library plugin replaces a host
		// plugin of its name; with --strict-mcp-config a plugin's own MCP servers
		// are not loaded, so only the servers CuliBox composes run (design section
		// 19.1, items 1, 2 and 4, measured). The flag is
		// never last before a positional: Build puts "--" first.
		LibraryPluginFlags: func(dir string) []string { return []string{"--plugin-dir", dir} },
		LibraryPlugins:     "plugins",
		HostSkills: &HostSkills{
			ConfigEnv: "CLAUDE_CONFIG_DIR", HomeDir: ".claude",
			CallAs: func(name string) string { return "/" + name },
		},
		// Measured on claude 2.1.354 (#485): the plugin's own folder is read at the
		// start and not watched, and the user's skills, plugins, hooks and MCP
		// servers stay.
		LibrarySkillsHostFlags: func(pluginDir string) []string { return []string{"--plugin-dir", pluginDir} },
		LibraryHostRefuses:     &HostRefusals{HeaderKeys: []string{"hooks", "allowed-tools"}, ArgumentNames: "arguments", Inline: claudeInlineCommand},
		LibrarySkillsOff:       claudeSkillsPluginOff,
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

// TakesLibrarySkills reports whether the agent takes Library skills: as one
// plugin of its plugins folder.
func (l Layout) TakesLibrarySkills() bool {
	return l.LibrarySkillsPlugin != "" && l.LibrarySkills != "" && l.LibrarySkillsManifest != nil &&
		l.LibrarySkillAs != nil && l.LibraryPluginFlags != nil && l.LibraryPlugins != ""
}

// TakesHostLibrarySkills reports whether a Host session of the agent takes
// Library skills.
func (l Layout) TakesHostLibrarySkills() bool {
	return l.TakesLibrarySkills() && l.LibrarySkillsHostFlags != nil && l.LibraryHostRefuses != nil && l.LibraryHostRefuses.Inline != nil
}

// LibrarySkillCall is what to type for a Library skill, the full name: it stays
// right when the user has a skill of that name too. "" for an agent that takes
// no Library skills.
func (l Layout) LibrarySkillCall(name string) string {
	if l.LibrarySkillAs == nil {
		return ""
	}
	if l.HostSkills == nil || l.HostSkills.CallAs == nil {
		return l.LibrarySkillAs(name)
	}
	return l.HostSkills.CallAs(l.LibrarySkillAs(name))
}

// LibrarySkillsDir is where, under a session's Library folder, the skills are
// laid out (a relative slash path): the skills folder of the skills plugin. ""
// for an agent that takes no Library skills.
func (l Layout) LibrarySkillsDir() string {
	if !l.TakesLibrarySkills() {
		return ""
	}
	return path.Join(l.LibraryPlugins, l.LibrarySkillsPlugin, l.LibrarySkills)
}

// ReservedPluginName reports whether name, in any letter case, is the plugin
// some agent's layout delivers Library skills in: no Library plugin may take it.
func ReservedPluginName(name string) bool {
	for _, l := range layouts {
		if l.LibrarySkillsPlugin != "" && strings.EqualFold(name, l.LibrarySkillsPlugin) {
			return true
		}
	}
	return false
}

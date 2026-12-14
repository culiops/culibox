package library

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/culiops/culibox/internal/bundle"
)

// ReasonPluginTokenSuffix is P34 (draft words): it follows the ${VAR} reason of
// a plugin's url server, because a url server added on its own in the Library
// can be given a token (slice 1b); a plugin's own server cannot.
const ReasonPluginTokenSuffix = "; add it on its own in the Library"

// pluginRootVar is the variable a plugin's declaration uses for its own folder.
// It is the only variable CuliBox fills. CLAUDE_PLUGIN_DATA is never set: a
// declaration that uses it is left out like any other ${VAR}.
const (
	pluginRootVar = "CLAUDE_PLUGIN_ROOT"
	pluginRootRef = "${" + pluginRootVar + "}"
)

// pluginServerPart is what a server's own name may hold for the composed name
// "plugin_<plugin>_<server>" to be a valid server name but for its length.
var pluginServerPart = regexp.MustCompile(`^[a-z0-9_-]+$`)

// PluginRoot is the in-box folder of one plugin's copy, inside pluginsAt (the
// session's plugins folder). It is also what CLAUDE_PLUGIN_ROOT is for the
// plugin's servers.
func PluginRoot(pluginsAt, name string) string { return path.Join(pluginsAt, name) }

// PluginServerName is the name a plugin's MCP server gets in a session's MCP
// config. It gives the same tool prefix, mcp__plugin_<plugin>_<server>__, as the
// agent's own name for a plugin's server (measured, Task 0 item 2), so the tool
// names a plugin's own skills and commands expect are the ones the agent lists.
func PluginServerName(plugin, server string) string { return "plugin_" + plugin + "_" + server }

// resolvePlugin gives the session the plugin's pinned copy and composes its MCP
// servers. A version that is gone leaves the whole plugin out, servers with it.
// Each server then passes the Library's rules or is left out on its own, as one
// plugin drop of the name "<plugin>/<server>" (resolve-time drops, ruling 17).
func (s *SessionSet) resolvePlugin(e Entry, versionDir func(Kind, string, string) (string, error), env ResolveEnv) {
	if versionDir == nil {
		s.Drops = append(s.Drops, NotInBox(KindPlugin, e.Name, e.Name))
		return
	}
	dir, err := versionDir(KindPlugin, e.Name, e.Version.Commit)
	if err != nil {
		s.Drops = append(s.Drops, NotInBox(KindPlugin, e.Name, e.Name))
		return
	}
	s.Plugins = append(s.Plugins, PluginCopy{Name: e.Name, Dir: dir, Inventory: e.Version.Inventory})
	if e.Version.Inventory == nil || e.Version.Inventory.Plugin == nil {
		return
	}
	for _, rec := range e.Version.Inventory.Plugin.MCP {
		srv, drop, ok := pluginServer(e.Name, rec, env)
		if !ok {
			s.Drops = append(s.Drops, drop)
			continue
		}
		s.MCP = append(s.MCP, srv)
	}
}

// pluginServer composes one MCP server of plugin, or says why it cannot be.
// Order: the name, what the inventory already refused, then the declaration
// with the plugin's own folder filled in, through the same rules as a server of
// the host's own file (bundle.MCPRejectReason). The image check is left to
// ComposeWithLibrary through LibServer.Probe, so resolves here holds the
// command as found.
func pluginServer(plugin string, rec ServerRec, env ResolveEnv) (bundle.LibServer, bundle.Drop, bool) {
	drop := func(code, reason string) (bundle.LibServer, bundle.Drop, bool) {
		return bundle.LibServer{}, bundle.Drop{Kind: string(KindPlugin), Name: plugin + "/" + rec.Name, Entry: plugin, Code: code, Reason: reason}, false
	}
	name := PluginServerName(plugin, rec.Name)
	if rec.Name == "" || !ValidName(name) {
		if rec.Name != "" && pluginServerPart.MatchString(rec.Name) && len(name) > MaxServerName {
			return drop(bundle.CodeNameTooLong, fmt.Sprintf(ReasonNameTooLongFmt, name))
		}
		return drop(bundle.CodePluginServer, reasonPluginName)
	}
	if rec.LeftOut != "" {
		return drop(bundle.CodePluginServer, rec.LeftOut)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rec.Config, &cfg); err != nil || cfg == nil {
		return drop(bundle.CodePluginServer, bundle.ReasonNotInBox)
	}
	root := ""
	if env.PluginsAt != "" {
		root = PluginRoot(env.PluginsAt, plugin)
		for k, v := range cfg {
			cfg[k] = substituteRoot(v, root)
		}
	}
	cmd, _ := cfg["command"].(string)
	if reason, bad := bundle.MCPRejectReason(cfg, map[string]bool{cmd: true}); bad {
		if u, _ := cfg["url"].(string); u != "" && reason == bundle.ReasonUnresolvedVar {
			reason += ReasonPluginTokenSuffix
		}
		return drop(bundle.CodePluginServer, reason)
	}
	// The plugin's declaration is clean: only now does CuliBox write the
	// variable the agent itself sets for a plugin's server. The declared env was
	// empty (a literal one is refused above), so nothing of the plugin's is lost.
	if cmd != "" && root != "" {
		cfg["env"] = map[string]any{pluginRootVar: root}
	}
	return bundle.LibServer{Name: name, Entry: plugin, Probe: cmd, Server: cfg}, bundle.Drop{}, true
}

// substituteRoot replaces ${CLAUDE_PLUGIN_ROOT} in every string of v.
func substituteRoot(v any, root string) any {
	switch t := v.(type) {
	case string:
		return strings.ReplaceAll(t, pluginRootRef, root)
	case []any:
		for i := range t {
			t[i] = substituteRoot(t[i], root)
		}
		return t
	case map[string]any:
		for k := range t {
			t[k] = substituteRoot(t[k], root)
		}
		return t
	}
	return v
}

// claimPluginNames is the name clash rule of Resolve for the servers a plugin
// pick added from index from: the first server of the session to take a name
// keeps it, and a later one is left out. A plugin's server holds no grant.
func (s *SessionSet) claimPluginNames(seen map[string]bool, from int, plugin string) {
	kept := append([]bundle.LibServer(nil), s.MCP[:from]...)
	for _, srv := range s.MCP[from:] {
		if seen[srv.Name] {
			s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindPlugin), Name: plugin + "/" + strings.TrimPrefix(srv.Name, PluginServerName(plugin, "")),
				Entry: plugin, Code: bundle.CodeNameClash, Reason: ReasonNameClash})
			continue
		}
		seen[srv.Name] = true
		kept = append(kept, srv)
	}
	s.MCP = kept
}

package library

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
)

// ReasonPluginTokenSuffix is P34 (draft words): it follows the ${VAR} reason of
// a plugin's url server, because a url server added on its own in the Library
// can be given a token (slice 1b); a plugin's own server cannot.
const ReasonPluginTokenSuffix = "; add it on its own in the Library"

// ReasonPluginNameTooLongFmt is P40: a plugin server's name, with the plugin's
// name in front, over MaxServerName characters; the argument is that name.
// Token servers keep 1a's ReasonNameTooLongFmt, which tells the user to rename
// the token (a plugin's server cannot be renamed).
const ReasonPluginNameTooLongFmt = "%s: name too long"

// pluginRootVar is the variable a plugin's declaration uses for its own folder.
// It is the only variable CuliBox fills. CLAUDE_PLUGIN_DATA is never set: a
// declaration that uses it is left out like any other ${VAR}.
const (
	pluginRootVar = "CLAUDE_PLUGIN_ROOT"
	pluginRootRef = "${" + pluginRootVar + "}"
)

// pluginServerKeys are the keys of a plugin's MCP server a session's config
// keeps; env and headers are checked above (a literal one is left out).
var pluginServerKeys = map[string]bool{
	"type": true, "url": true, "command": true, "args": true, "env": true,
	"headers": true, "timeout": true, "alwaysLoad": true,
}

// hostWord matches a host that is safe to name in a reason.
var hostWord = regexp.MustCompile(`^[a-z0-9.-]{1,253}$`)

// declaresOAuth reports an "oauth" key (any value, any letter case) in a
// server's declaration. A server that signs in for itself needs a token, and
// slice 2 gives a plugin's server none: the sign-in's own addresses are not
// judged by the url rules, so the server is left out whole.
func declaresOAuth(d map[string]any) bool {
	for k := range d {
		if strings.EqualFold(k, "oauth") {
			return true
		}
	}
	return false
}

// oauthReason is the words for a plugin server that declares oauth: the
// existing "needs a token for <host>" (ReasonTokenForHostFmt), "needs a token"
// when no usable host is known, and for a url server P34's way on.
func oauthReason(host string, isURL bool) string {
	r := "needs a token"
	if hostWord.MatchString(host) {
		r = fmt.Sprintf(ReasonTokenForHostFmt, host)
	}
	if isURL {
		r += ReasonPluginTokenSuffix
	}
	return r
}

// pluginDropCode is the closed code of a plugin server left out when the picks
// are resolved, from the reason text that is about to be recorded and the
// server's url ("" for a stdio server), plus the host and port a line names:
//   - http, port, local and bad_url: the reach codes the Access tab already has
//     words for (the verdict is asked again of the url, and the reason must be
//     the verdict's own words, so no other text is taken for it). A command that
//     is not in the box image is the compose step's code, image, not this one's;
//   - plugin_token (P34): the server declares oauth, host the url's when it is a
//     plain name;
//   - unresolved_var: a ${VAR} the box does not have, host the url's;
//   - plugin_server: any other reason, worded "not available in this box".
//
// The preview sends the code, host and port, never the reason.
func pluginDropCode(rawURL, reason string) (code, host string, port int) {
	if h := lexicalHost(rawURL); hostWord.MatchString(h) {
		host = h
	}
	switch {
	case reason == bundle.ReasonUnresolvedVar || reason == bundle.ReasonUnresolvedVar+ReasonPluginTokenSuffix:
		return bundle.CodeUnresolvedVar, host, 0
	case strings.HasPrefix(reason, "needs a token"):
		return bundle.CodePluginToken, host, 0
	case reason == bundle.ReachReason(egress.MCPBadURL, "", 0):
		return egress.MCPBadURL, "", 0
	}
	if rawURL != "" && !strings.Contains(rawURL, "${") {
		switch v := egress.MCPReach(config.Bindings{}, rawURL); v.Code {
		case egress.MCPHTTP, egress.MCPLocal, egress.MCPPort:
			if reason == bundle.ReachReason(v.Code, v.Host, v.Port) {
				return v.Code, v.Host, v.Port
			}
		}
	}
	return bundle.CodePluginServer, "", 0
}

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
	// left is a server left out for a reason that has a code of its own: the drop carries the code (and the host and port a line names), so a
	// screen words it from the code and never needs the reason text, which the preview does not send.
	var rawURL string
	left := func(reason string) (bundle.LibServer, bundle.Drop, bool) {
		code, host, port := pluginDropCode(rawURL, reason)
		_, d, ok := drop(code, reason)
		d.Host, d.Port = host, port
		return bundle.LibServer{}, d, ok
	}
	name := PluginServerName(plugin, rec.Name)
	if rec.Name == "" || !ValidName(name) {
		if rec.Name != "" && pluginServerPart.MatchString(rec.Name) && len(name) > MaxServerName {
			return drop(bundle.CodeNameTooLong, fmt.Sprintf(ReasonPluginNameTooLongFmt, name))
		}
		return drop(bundle.CodePluginServer, reasonPluginName)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rec.Config, &cfg); err != nil || cfg == nil {
		return drop(bundle.CodePluginServer, bundle.ReasonNotInBox)
	}
	rawURL, _ = cfg["url"].(string)
	// varReason is the ${VAR} reason; a url server's carries the way on (P34).
	varReason := func() string {
		if rawURL != "" {
			return bundle.ReasonUnresolvedVar + ReasonPluginTokenSuffix
		}
		return bundle.ReasonUnresolvedVar
	}
	if rec.LeftOut != "" {
		if rec.LeftOut == bundle.ReasonUnresolvedVar {
			return left(varReason())
		}
		return left(rec.LeftOut)
	}
	if declaresOAuth(cfg) {
		return left(oauthReason(lexicalHost(rawURL), rawURL != ""))
	}
	// A box path means nothing in a url or a header, and a variable there could
	// make the host, scheme or port something the reach rules never saw: left
	// out before any substitution, and the url judged on its own words.
	if hasVar(cfg["url"]) || hasVar(cfg["headers"]) {
		return left(varReason())
	}
	if rawURL != "" {
		if _, out := urlReach(rawURL); out != "" {
			return left(out)
		}
	}
	root := ""
	if env.PluginsAt != "" {
		root = PluginRoot(env.PluginsAt, plugin)
		for k, v := range cfg {
			cfg[k] = substituteRoot(v, root)
		}
	}
	// Nothing may keep a "${" after the folder is filled in: a nested
	// ${A${CLAUDE_PLUGIN_ROOT}} turns into a form the variable check misses.
	if hasVar(cfg) {
		return left(varReason())
	}
	cmd, _ := cfg["command"].(string)
	if reason, bad := bundle.MCPRejectReason(cfg, map[string]bool{cmd: true}); bad {
		if rawURL != "" && reason == bundle.ReasonUnresolvedVar {
			reason = varReason()
		}
		return left(reason)
	}
	// Only the keys a server needs reach the session (security F4): another
	// key (tools[].permission_policy, toolPermissions, role) could widen what
	// the server's tools may do, so it is dropped; the server still loads.
	// The rules above saw the whole declaration.
	for k := range cfg {
		if !pluginServerKeys[k] {
			delete(cfg, k)
		}
	}
	// The plugin's declaration is clean: only now does CuliBox write the
	// variable the agent itself sets for a plugin's server. The declared env was
	// empty (a literal one is refused above), so nothing of the plugin's is lost.
	if cmd != "" && root != "" {
		cfg["env"] = map[string]any{pluginRootVar: root}
	}
	probe := cmd
	if insidePlugin(cmd, root) {
		probe = "" // a file of the copy, which the session checks file by file
	}
	return bundle.LibServer{Name: name, Entry: plugin, Probe: probe, Server: cfg}, bundle.Drop{}, true
}

// insidePlugin reports that cmd, one word, names a file strictly inside the
// plugin's own folder once its dots are resolved. The image never holds the
// session's copy, so the image probe cannot judge it; a path that climbs out
// of the folder (root/../other/x) is not inside, keeps its probe, and so is
// left out when the image lacks it.
func insidePlugin(cmd, root string) bool {
	if root == "" || cmd == "" || strings.ContainsAny(cmd, " \t\r\n\x00") {
		return false
	}
	return strings.HasPrefix(path.Clean(cmd), root+"/")
}

// hasVar reports a "${" in any string of v: a value, or a key of a map.
func hasVar(v any) bool {
	switch t := v.(type) {
	case string:
		return strings.Contains(t, "${")
	case []any:
		for _, e := range t {
			if hasVar(e) {
				return true
			}
		}
	case map[string]any:
		for k, e := range t {
			if strings.Contains(k, "${") || hasVar(e) {
				return true
			}
		}
	}
	return false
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

// DropServers takes the named servers out of the set's MCP list. A caller that
// leaves a plugin out of a session uses it with the copy's Servers, so no server
// of a plugin that is not there is composed.
func (s *SessionSet) DropServers(names []string) {
	if len(names) == 0 {
		return
	}
	s.MCP = slices.DeleteFunc(slices.Clone(s.MCP), func(l bundle.LibServer) bool { return slices.Contains(names, l.Name) })
}

// PluginCommands is the programs the image is asked about for the stored
// plugins' stdio servers, so a server whose program the image has can be
// composed (bundle.Options.EntryCommandsFunc): the declaration's command, as the
// session's config will hold it, for each stdio server of each plugin entry in
// entries. A command that names a file of the plugin's own copy, or holds a
// "${" or a blank, is never probed (the copy is checked file by file, and the
// rest is left out whatever the image holds), so it is not asked. Sorted, once
// each.
func PluginCommands(entries []Entry) []string {
	var out []string
	for _, e := range entries {
		if e.Kind != KindPlugin || e.Version.Inventory == nil || e.Version.Inventory.Plugin == nil {
			continue
		}
		for _, rec := range e.Version.Inventory.Plugin.MCP {
			var cfg map[string]any
			if rec.LeftOut != "" || json.Unmarshal(rec.Config, &cfg) != nil {
				continue
			}
			cmd, _ := cfg["command"].(string)
			if cmd == "" || len(cmd) > pluginCommandMax || strings.Contains(cmd, "${") || strings.ContainsFunc(cmd, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
				continue
			}
			out = append(out, cmd)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

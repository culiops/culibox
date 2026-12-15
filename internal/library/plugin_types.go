package library

import (
	"encoding/json"
	"slices"
	"strings"
)

// PluginParts is what a plugin entry holds, read from its files as data and
// never run. Every slice is non-nil and sorted, so two versions compare field
// by field. Other holds the manifest keys and files CuliBox reads but does not
// show as a row.
type PluginParts struct {
	Manifest []string     `json:"manifest"`
	Skills   []PartRec    `json:"skills"`
	Commands []PartRec    `json:"commands"`
	Agents   []PartRec    `json:"agents"`
	Hooks    []HookRec    `json:"hooks"`
	MCP      []ServerRec  `json:"mcp"`
	LSP      []ServerRec  `json:"lsp"`
	Programs []ProgramRec `json:"programs"`
	Asks     []string     `json:"asks"`
	Other    []string     `json:"other"`
}

// PartRec is one skill, command or agent file of a plugin. Extra lists the
// header keys beyond the ones CuliBox shows (allowed-tools, hooks, ...).
type PartRec struct {
	Name  string   `json:"name"`
	Path  string   `json:"path"`
	Extra []string `json:"extra"`
}

// HookRec is one hook a plugin declares. Command is cut to 200 bytes on a
// UTF-8 boundary. Path is the file the hook came from. Approves is true for
// the events that can allow a tool use without asking (PreToolUse and
// PermissionRequest), and for a header hook.
//
// A header hook (Event and Type headerHookEvent, no Command) stands for a
// skill or command file whose header has a hooks or allowed-tools key: Path
// is that file.
type HookRec struct {
	Event    string `json:"event"`
	Matcher  string `json:"matcher,omitempty"`
	Type     string `json:"type"`
	Command  string `json:"command,omitempty"`
	Path     string `json:"path"`
	Approves bool   `json:"approves,omitempty"`
}

// ServerRec is one MCP or LSP server a plugin declares. Config is the
// declaration as read, compacted; a session composes from it.
type ServerRec struct {
	Name    string          `json:"name"`
	Type    string          `json:"type"`
	Host    string          `json:"host,omitempty"`
	Command string          `json:"command,omitempty"`
	Config  json.RawMessage `json:"config"`
	LeftOut string          `json:"left_out,omitempty"`
}

// ProgramRec is a program a plugin ships or names that is not a hook or a
// server. Kind is one of monitor, bin, workflow, binaries, module.
type ProgramRec struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Command string `json:"command,omitempty"`
}

// headerHookEvent is the Event and Type of a header hook (HookRec).
const headerHookEvent = "header"

// isHeaderHook reports a header hook: that event and type, and no command.
func isHeaderHook(h HookRec) bool {
	return h.Event == headerHookEvent && h.Type == headerHookEvent && h.Command == ""
}

// runsSettings are the keys of the plugin's "settings" that start a program
// or set the environment of one (lower case). The agent's list of allowed
// keys is not readable, so any of these counts, spelled in any letter case.
var runsSettings = map[string]bool{
	"hooks": true, "statusline": true, "subagentstatusline": true, "apikeyhelper": true,
	"awsauthrefresh": true, "awscredentialexport": true, "otelheadershelper": true,
	"filesuggestion": true, "env": true,
}

// Runs reports whether the plugin holds something that runs on a session's
// side: a hook, a script file, a program, a settings key that starts one, an LSP server (nothing composes or
// filters it), an MCP server with a command, or a skill, command or agent header with a hooks key. It is the
// condition for the sentence that says so.
func (p *PluginParts) Runs(inv Inventory) bool {
	if len(inv.Scripts) > 0 {
		return true
	}
	if p == nil {
		return false
	}
	// A header hook stands for a header key, which the header rule below
	// judges: allowed-tools alone runs nothing. Only one with nothing to run
	// is passed over, so a hooks file cannot hide a hook by naming its type so.
	if slices.ContainsFunc(p.Hooks, func(h HookRec) bool { return !isHeaderHook(h) }) || len(p.Programs) > 0 || len(p.LSP) > 0 {
		return true
	}
	// A stdio MCP server runs a program the plugin chooses.
	if slices.ContainsFunc(p.MCP, func(s ServerRec) bool { return s.Command != "" }) {
		return true
	}
	for _, o := range p.Other {
		if k, ok := strings.CutPrefix(o, "settings."); ok && runsSettings[strings.ToLower(k)] {
			return true
		}
	}
	for _, recs := range [][]PartRec{p.Skills, p.Commands, p.Agents} {
		for _, r := range recs {
			if slices.ContainsFunc(r.Extra, func(k string) bool { return headerKeyIs(k, "hooks") }) {
				return true
			}
		}
	}
	return false
}

func (p *PluginParts) clone() *PluginParts {
	if p == nil {
		return nil
	}
	c := *p
	c.Manifest = cloneSlice(p.Manifest)
	c.Skills = clonePartRecs(p.Skills)
	c.Commands = clonePartRecs(p.Commands)
	c.Agents = clonePartRecs(p.Agents)
	c.Hooks = cloneSlice(p.Hooks)
	c.MCP = cloneServerRecs(p.MCP)
	c.LSP = cloneServerRecs(p.LSP)
	c.Programs = cloneSlice(p.Programs)
	c.Asks = cloneSlice(p.Asks)
	c.Other = cloneSlice(p.Other)
	return &c
}

// cloneSlice keeps nil as nil and an empty slice as an empty slice.
func cloneSlice[T any](s []T) []T {
	if s == nil {
		return nil
	}
	return append(make([]T, 0, len(s)), s...)
}

func clonePartRecs(rs []PartRec) []PartRec {
	out := cloneSlice(rs)
	for i := range out {
		out[i].Extra = cloneSlice(out[i].Extra)
	}
	return out
}

func cloneServerRecs(rs []ServerRec) []ServerRec {
	out := cloneSlice(rs)
	for i := range out {
		out[i].Config = cloneSlice(out[i].Config)
	}
	return out
}

// Approves reports whether the plugin can allow an agent action without
// asking: a hook that can approve (PreToolUse, PermissionRequest), or the
// plugin's "permissions" setting (spelled in any letter case). It is the
// condition for the sentence that says so. A nil inventory, or one that is
// not a plugin's, approves nothing.
func Approves(inv *Inventory) bool {
	if inv == nil || inv.Plugin == nil {
		return false
	}
	for _, h := range inv.Plugin.Hooks {
		if h.Approves {
			return true
		}
	}
	return slices.ContainsFunc(inv.Plugin.Other, func(o string) bool {
		return strings.EqualFold(o, "settings.permissions")
	})
}

// HasPluginManifest reports whether the plugin's own .claude-plugin/plugin.json
// is one of the files of the inventory. The engine treats the file as optional
// (a plugin with no manifest is named by its folder), so a screen that opens it
// asks first. Nil, or an inventory that is not a plugin's, has none.
func (inv *Inventory) HasPluginManifest() bool {
	if inv == nil || inv.Plugin == nil {
		return false
	}
	return slices.ContainsFunc(inv.Files, func(f FileRec) bool { return f.Path == pluginManifest })
}

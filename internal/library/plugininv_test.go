package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/bundle"
)

// pluginInv builds the inventory of a plugin folder written from files.
func pluginInv(t *testing.T, files map[string]string) Inventory {
	t.Helper()
	inv, err := BuildPluginInventory(writeTree(t, files))
	if err != nil {
		t.Fatalf("BuildPluginInventory: %v", err)
	}
	if inv.Plugin == nil {
		t.Fatal("no Plugin parts")
	}
	return inv
}

// pluginRefused asserts the check is refused with the given reason.
func pluginRefused(t *testing.T, files map[string]string, reason string) {
	t.Helper()
	_, err := BuildPluginInventory(writeTree(t, files))
	if err == nil {
		t.Fatalf("want a refusal (%s), got none", reason)
	}
	got, ok := pluginRefusalReason(err)
	if !ok || got != reason {
		t.Fatalf("refusal = %q (%v), want %q", got, err, reason)
	}
}

func manifestWith(body string) map[string]string {
	return map[string]string{".claude-plugin/plugin.json": body}
}

func hookKeys(p *PluginParts) []string {
	out := []string{}
	for _, h := range p.Hooks {
		out = append(out, h.Event+"|"+h.Type+"|"+h.Command+"|"+h.Path)
	}
	return out
}

func TestPluginInventoryFull(t *testing.T) {
	inv := pluginInv(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"full","version":"1.0.0","description":"d","author":{"name":"a"},
			"keywords":["k"],"userConfig":{"token":{"description":"t"},"apiHost":{}},
			"mcpServers":{"inline-srv":{"command":"/usr/bin/node","args":["${CLAUDE_PLUGIN_ROOT}/s.js"]}}}`,
		"skills/alpha/SKILL.md":  "---\nname: alpha\ndescription: d\nallowed-tools: Bash\n---\nbody\n",
		"skills/alpha/ref.md":    "text\n",
		"commands/deploy/run.md": "---\ndescription: d\nargument-hint: x\nmodel: haiku\n---\nbody\n",
		"commands/top.md":        "body only\n",
		"agents/helper.md":       "---\nname: helper\ndescription: d\ntools: Read\nmodel: sonnet\n---\nbody\n",
		"hooks/hooks.json":       `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`,
		".mcp.json":              `{"mcpServers":{"remote":{"type":"http","url":"https://mcp.example.com/mcp"}}}`,
		".lsp.json":              `{"go":{"command":"gopls","args":["serve"]}}`,
		"scripts/run.sh":         "#!/bin/sh\n",
	})
	p := inv.Plugin
	wantManifest := []string{"author", "description", "keywords", "mcpServers", "name", "userConfig", "version"}
	if !reflect.DeepEqual(p.Manifest, wantManifest) {
		t.Errorf("Manifest = %v, want %v", p.Manifest, wantManifest)
	}
	wantSkills := []PartRec{{Name: "alpha", Path: "skills/alpha/SKILL.md", Extra: []string{"allowed-tools"}}}
	if !reflect.DeepEqual(p.Skills, wantSkills) {
		t.Errorf("Skills = %+v, want %+v", p.Skills, wantSkills)
	}
	wantCmds := []PartRec{
		{Name: "deploy/run", Path: "commands/deploy/run.md", Extra: []string{"model"}},
		{Name: "top", Path: "commands/top.md", Extra: []string{}},
	}
	if !reflect.DeepEqual(p.Commands, wantCmds) {
		t.Errorf("Commands = %+v, want %+v", p.Commands, wantCmds)
	}
	wantAgents := []PartRec{{Name: "helper", Path: "agents/helper.md", Extra: []string{"model", "tools"}}}
	if !reflect.DeepEqual(p.Agents, wantAgents) {
		t.Errorf("Agents = %+v, want %+v", p.Agents, wantAgents)
	}
	// The skill's allowed-tools header is a header hook (final review item 8).
	wantHooks := []HookRec{{Event: "SessionStart", Type: "command", Command: "echo hi", Path: "hooks/hooks.json"},
		{Event: "header", Type: "header", Path: "skills/alpha/SKILL.md", Approves: true}}
	if !reflect.DeepEqual(p.Hooks, wantHooks) {
		t.Errorf("Hooks = %+v, want %+v", p.Hooks, wantHooks)
	}
	if len(p.MCP) != 2 || p.MCP[0].Name != "inline-srv" || p.MCP[1].Name != "remote" {
		t.Fatalf("MCP = %+v", p.MCP)
	}
	if s := p.MCP[0]; s.Type != "stdio" || s.Command != "node" || s.Host != "" || s.LeftOut != "" ||
		string(s.Config) != `{"args":["${CLAUDE_PLUGIN_ROOT}/s.js"],"command":"/usr/bin/node"}` {
		t.Errorf("inline server = %+v (%s)", s, s.Config)
	}
	if s := p.MCP[1]; s.Type != "http" || s.Host != "mcp.example.com" || s.Command != "" || s.LeftOut != "" {
		t.Errorf("remote server = %+v", s)
	}
	wantLSP := []ServerRec{{Name: "go", Type: "stdio", Command: "gopls", Config: json.RawMessage(`{"args":["serve"],"command":"gopls"}`)}}
	if !reflect.DeepEqual(p.LSP, wantLSP) {
		t.Errorf("LSP = %+v, want %+v", p.LSP, wantLSP)
	}
	if !reflect.DeepEqual(p.Asks, []string{"apiHost", "token"}) {
		t.Errorf("Asks = %v", p.Asks)
	}
	if len(p.Programs) != 0 || len(p.Other) != 0 {
		t.Errorf("Programs = %v, Other = %v, want none", p.Programs, p.Other)
	}
	if !reflect.DeepEqual(inv.Scripts, []string{"scripts/run.sh"}) {
		t.Errorf("Scripts = %v", inv.Scripts)
	}
	if len(inv.Files) != 10 {
		t.Errorf("Files = %d, want 10", len(inv.Files))
	}
	if !p.Runs(inv) {
		t.Error("Runs = false for a plugin with a hook")
	}
}

func TestPluginInventoryHookSpellings(t *testing.T) {
	const ev = `{"SessionStart":[{"hooks":[{"type":"command","command":"a"}]}]}`
	const wrapped = `{"hooks":` + ev + `}`
	cases := []struct {
		name  string
		files map[string]string
		want  []string // Event|Type|Command|Path
	}{
		{"hooks.json only", map[string]string{"hooks/hooks.json": wrapped},
			[]string{"SessionStart|command|a|hooks/hooks.json"}},
		{"manifest path", map[string]string{
			".claude-plugin/plugin.json": `{"hooks":"./cfg/h.json"}`, "cfg/h.json": wrapped},
			[]string{"SessionStart|command|a|cfg/h.json"}},
		{"manifest path with a trailing-free file and a list", map[string]string{
			".claude-plugin/plugin.json": `{"hooks":["./cfg/h.json","./cfg/i.json"]}`,
			"cfg/h.json":                 wrapped,
			"cfg/i.json":                 `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"b"}]}]}}`},
			[]string{"SessionStart|command|a|cfg/h.json", "Stop|command|b|cfg/i.json"}},
		{"inline, wrapped", map[string]string{".claude-plugin/plugin.json": `{"hooks":` + wrapped + `}`},
			[]string{"SessionStart|command|a|.claude-plugin/plugin.json"}},
		{"inline, bare events", map[string]string{".claude-plugin/plugin.json": `{"hooks":` + ev + `}`},
			[]string{"SessionStart|command|a|.claude-plugin/plugin.json"}},
		{"two places, both listed", map[string]string{
			".claude-plugin/plugin.json": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"b"}]}]}}`,
			"hooks/hooks.json":           wrapped},
			[]string{"SessionStart|command|a|hooks/hooks.json", "Stop|command|b|.claude-plugin/plugin.json"}},
		{"the default file named by the manifest too is listed once", map[string]string{
			".claude-plugin/plugin.json": `{"hooks":"./hooks/hooks.json"}`,
			"hooks/hooks.json":           wrapped},
			[]string{"SessionStart|command|a|hooks/hooks.json"}},
		{"CRLF", map[string]string{"hooks/hooks.json": strings.ReplaceAll("{\n\"hooks\":{\n\"SessionStart\":[{\"hooks\":[{\"type\":\"command\",\n\"command\":\"a\"}]}]}}\n", "\n", "\r\n")},
			[]string{"SessionStart|command|a|hooks/hooks.json"}},
		{"unknown event is listed", map[string]string{"hooks/hooks.json": `{"hooks":{"FutureEvent":[{"hooks":[{"type":"command","command":"a"}]}]}}`},
			[]string{"FutureEvent|command|a|hooks/hooks.json"}},
		{"unknown type is listed", map[string]string{"hooks/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"teleport","command":"a"}]}]}}`},
			[]string{"Stop|teleport|a|hooks/hooks.json"}},
		{"prompt type without a command", map[string]string{"hooks/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"prompt","prompt":"p"}]}]}}`},
			[]string{"Stop|prompt||hooks/hooks.json"}},
		{"matcher and two hooks in a group", map[string]string{"hooks/hooks.json": `{"hooks":{"PostToolUse":[{"matcher":"Write|Edit","hooks":[{"type":"command","command":"a"},{"type":"command","command":"b"}]}]}}`},
			[]string{"PostToolUse|command|a|hooks/hooks.json", "PostToolUse|command|b|hooks/hooks.json"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := pluginInv(t, c.files).Plugin
			if got := hookKeys(p); !reflect.DeepEqual(got, c.want) {
				t.Errorf("hooks = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("matcher kept", func(t *testing.T) {
		p := pluginInv(t, map[string]string{"hooks/hooks.json": `{"hooks":{"PostToolUse":[{"matcher":"Write","hooks":[{"type":"command","command":"a"}]}]}}`}).Plugin
		if len(p.Hooks) != 1 || p.Hooks[0].Matcher != "Write" {
			t.Errorf("hooks = %+v", p.Hooks)
		}
	})
	refusals := map[string]map[string]string{
		"a BOM":                     {"hooks/hooks.json": "\xef\xbb\xbf" + wrapped},
		"duplicate key":             {"hooks/hooks.json": `{"hooks":{"Stop":[],"Stop":[{"hooks":[{"type":"command","command":"a"}]}]}}`},
		"not an object":             {"hooks/hooks.json": `[]`},
		"events not an object":      {"hooks/hooks.json": `{"hooks":[]}`},
		"event not a list":          {"hooks/hooks.json": `{"hooks":{"Stop":{"hooks":[]}}}`},
		"group not an object":       {"hooks/hooks.json": `{"hooks":{"Stop":["x"]}}`},
		"group without hooks":       {"hooks/hooks.json": `{"hooks":{"Stop":[{"matcher":"x"}]}}`},
		"flat group":                {"hooks/hooks.json": `{"hooks":{"Stop":[{"type":"command","command":"a"}]}}`},
		"hook without a type":       {"hooks/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"command":"a"}]}]}}`},
		"command not a string":      {"hooks/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":["a"]}]}]}}`},
		"wrapper with another key":  {"hooks/hooks.json": `{"hooks":{},"extra":{"Stop":[{"hooks":[{"type":"command","command":"a"}]}]}}`},
		"manifest path missing":     {".claude-plugin/plugin.json": `{"hooks":"./nope.json"}`},
		"manifest hooks a number":   {".claude-plugin/plugin.json": `{"hooks":3}`},
		"manifest path is a folder": {".claude-plugin/plugin.json": `{"hooks":"./cfg"}`, "cfg/h.json": wrapped},
		"manifest file not JSON":    {".claude-plugin/plugin.json": `{"hooks":"./h.json"}`, "h.json": `{nope`},
	}
	for name, files := range refusals {
		t.Run("refused: "+name, func(t *testing.T) {
			_, err := BuildPluginInventory(writeTree(t, files))
			if err == nil {
				t.Fatal("want a refusal")
			}
			if r, ok := pluginRefusalReason(err); !ok || (r != reasonPluginHooks && r != reasonPluginPath && r != reasonPluginJSON) {
				t.Errorf("err = %v (reason %q, %v)", err, r, ok)
			}
		})
	}
	t.Run("hooks file errors are P16", func(t *testing.T) {
		pluginRefused(t, map[string]string{"hooks/hooks.json": "\xef\xbb\xbf" + wrapped}, reasonPluginHooks)
		pluginRefused(t, map[string]string{"hooks/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"command":"a"}]}]}}`}, reasonPluginHooks)
	})
}

func TestPluginInventoryHookTypes(t *testing.T) {
	p := pluginInv(t, map[string]string{"hooks/hooks.json": `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[
		{"type":"http","url":"https://hooks.example.com/in"},
		{"type":"agent","prompt":"check it"},
		{"type":"prompt","prompt":"p"},
		{"type":"mcp_tool","server":"srv","tool":"scan"},
		{"type":"command","command":"node","args":["a.js","--x"]}
	]}]}}`}).Plugin
	got := map[string]string{}
	for _, h := range p.Hooks {
		got[h.Type] = h.Command
		if h.Event != "PreToolUse" || h.Matcher != "Bash" || !h.Approves {
			t.Errorf("hook %+v", h)
		}
	}
	want := map[string]string{
		"http": "https://hooks.example.com/in", "agent": "", "prompt": "",
		"mcp_tool": "srv scan", "command": "node a.js --x",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("commands = %v, want %v", got, want)
	}
}

func TestPluginInventoryApproves(t *testing.T) {
	for ev, want := range map[string]bool{
		"PreToolUse": true, "PermissionRequest": true, "SessionStart": false,
		"PermissionDenied": false, "PostToolUse": false, "Stop": false,
	} {
		p := pluginInv(t, map[string]string{"hooks/hooks.json": fmt.Sprintf(`{"hooks":{%q:[{"hooks":[{"type":"command","command":"a"}]}]}}`, ev)}).Plugin
		if len(p.Hooks) != 1 || p.Hooks[0].Approves != want {
			t.Errorf("%s: %+v, want approves=%v", ev, p.Hooks, want)
		}
	}
}

func TestPluginInventoryTooManyHooks(t *testing.T) {
	hook := `{"type":"command","command":"a"}`
	list := func(n int) string {
		return `{"hooks":{"Stop":[{"hooks":[` + strings.TrimSuffix(strings.Repeat(hook+",", n), ",") + `]}]}}`
	}
	if p := pluginInv(t, map[string]string{"hooks/hooks.json": list(200)}).Plugin; len(p.Hooks) != 200 {
		t.Fatalf("200 hooks: got %d", len(p.Hooks))
	}
	_, err := BuildPluginInventory(writeTree(t, map[string]string{"hooks/hooks.json": list(201)}))
	if !errors.Is(err, errPluginTooMany) {
		t.Errorf("201 hooks: err = %v, want errPluginTooMany", err)
	}
}

func TestPluginInventoryMCPSpellings(t *testing.T) {
	srv := func(t *testing.T, files map[string]string) map[string]ServerRec {
		t.Helper()
		out := map[string]ServerRec{}
		for _, s := range pluginInv(t, files).Plugin.MCP {
			out[s.Name] = s
		}
		return out
	}
	t.Run("wrapped and bare", func(t *testing.T) {
		w := srv(t, map[string]string{".mcp.json": `{"mcpServers":{"a":{"command":"x"}}}`})
		b := srv(t, map[string]string{".mcp.json": `{"a":{"command":"x"}}`})
		if len(w) != 1 || !reflect.DeepEqual(w, b) {
			t.Errorf("wrapped %v, bare %v", w, b)
		}
	})
	t.Run("inline, a path and a list", func(t *testing.T) {
		in := srv(t, map[string]string{".claude-plugin/plugin.json": `{"mcpServers":{"a":{"command":"x"}}}`})
		path := srv(t, map[string]string{".claude-plugin/plugin.json": `{"mcpServers":"./m.json"}`, "m.json": `{"a":{"command":"x"}}`})
		list := srv(t, map[string]string{".claude-plugin/plugin.json": `{"mcpServers":["./m.json","./n.json"]}`,
			"m.json": `{"a":{"command":"x"}}`, "n.json": `{"mcpServers":{"b":{"command":"y"}}}`})
		if len(in) != 1 || !reflect.DeepEqual(in, path) || len(list) != 2 {
			t.Errorf("inline %v, path %v, list %v", in, path, list)
		}
	})
	t.Run("two places, both listed", func(t *testing.T) {
		got := srv(t, map[string]string{".claude-plugin/plugin.json": `{"mcpServers":{"b":{"command":"y"}}}`,
			".mcp.json": `{"a":{"command":"x"}}`})
		if len(got) != 2 {
			t.Errorf("got %v", got)
		}
	})
	reach := map[string]struct {
		url, host, typ string
		leftOut        bool
	}{
		"https ok":     {"https://mcp.example.com/mcp", "mcp.example.com", "http", false},
		"userinfo":     {"https://user:pw@mcp.example.com/mcp", "mcp.example.com", "http", true},
		"http":         {"http://mcp.example.com/mcp", "mcp.example.com", "http", true},
		"port 8443":    {"https://mcp.example.com:8443/mcp", "mcp.example.com", "http", true},
		"port 443":     {"https://mcp.example.com:443/mcp", "mcp.example.com", "http", false},
		"IP literal":   {"https://100.64.0.7/mcp", "100.64.0.7", "http", true},
		"localhost":    {"https://localhost/mcp", "localhost", "http", true},
		"var in a url": {"https://${HOST}/mcp", "", "http", true},
	}
	for name, c := range reach {
		t.Run(name, func(t *testing.T) {
			s := srv(t, map[string]string{".mcp.json": fmt.Sprintf(`{"mcpServers":{"r":{"type":"http","url":%q}}}`, c.url)})["r"]
			if s.Host != c.host || s.Type != c.typ || (s.LeftOut != "") != c.leftOut {
				t.Errorf("%+v, want host %q type %q leftOut=%v", s, c.host, c.typ, c.leftOut)
			}
			if s.Command != "" {
				t.Errorf("Command = %q for a url server", s.Command)
			}
			if strings.Contains(s.LeftOut, "pw") {
				t.Errorf("LeftOut echoes the password: %q", s.LeftOut)
			}
		})
	}
	t.Run("userinfo and http words", func(t *testing.T) {
		s0 := srv(t, map[string]string{".mcp.json": `{"r":{"url":"https://user:pw@mcp.example.com/mcp"}}`})["r"]
		if !strings.HasPrefix(s0.LeftOut, "url carries userinfo") {
			t.Errorf("userinfo LeftOut = %q", s0.LeftOut)
		}
		s := srv(t, map[string]string{".mcp.json": `{"r":{"url":"http://mcp.example.com/mcp"}}`})["r"]
		if s.LeftOut != "uses http; a box connects over https only" || s.Type != "http" {
			t.Errorf("%+v", s)
		}
		s = srv(t, map[string]string{".mcp.json": `{"r":{"url":"https://mcp.example.com:8443/x","type":"sse"}}`})["r"]
		if s.LeftOut != "mcp.example.com uses port 8443; a box connects on port 443 only" || s.Type != "sse" {
			t.Errorf("%+v", s)
		}
	})
	t.Run("oauth is left out", func(t *testing.T) {
		for _, decl := range []string{
			`{"type":"http","url":"https://mcp.example.com/mcp","oauth":{"authServerMetadataUrl":"http://10.0.0.1:8080/x"}}`,
			`{"type":"http","url":"https://mcp.example.com/mcp","oauth":{}}`,
			`{"type":"http","url":"https://mcp.example.com/mcp","OAuth":null}`,
		} {
			s := srv(t, map[string]string{".mcp.json": `{"r":` + decl + `}`})["r"]
			if s.LeftOut != "needs a token for mcp.example.com"+ReasonPluginTokenSuffix {
				t.Errorf("%s: LeftOut = %q", decl, s.LeftOut)
			}
		}
		s := srv(t, map[string]string{".mcp.json": `{"s":{"command":"node","oauth":{}}}`})["s"]
		if s.LeftOut != "needs a token" {
			t.Errorf("stdio LeftOut = %q", s.LeftOut)
		}
	})
	t.Run("plugin root variable in args is kept", func(t *testing.T) {
		s := srv(t, map[string]string{".mcp.json": `{"s":{"command":"node","args":["${CLAUDE_PLUGIN_ROOT}/srv.js"]}}`})["s"]
		if s.LeftOut != "" || s.Type != "stdio" || s.Command != "node" || !strings.Contains(string(s.Config), "${CLAUDE_PLUGIN_ROOT}/srv.js") {
			t.Errorf("%+v", s)
		}
	})
	t.Run("command is the base name of the first word", func(t *testing.T) {
		s := srv(t, map[string]string{".mcp.json": `{"s":{"command":"/opt/bin/uvx --quiet tool"}}`})["s"]
		if s.Command != "uvx" {
			t.Errorf("Command = %q", s.Command)
		}
	})
	for name, files := range map[string]map[string]string{
		"server not an object":    {".mcp.json": `{"s":"node"}`},
		"command not a string":    {".mcp.json": `{"s":{"command":["node"]}}`},
		"url not a string":        {".mcp.json": `{"s":{"url":5}}`},
		"wrapper with other keys": {".mcp.json": `{"mcpServers":{"a":{"command":"x"}},"b":{"command":"y"}}`},
		"not an object":           {".mcp.json": `[]`},
		"BOM":                     {".mcp.json": "\xef\xbb\xbf{}"},
		"duplicate server":        {".mcp.json": `{"s":{"command":"a"},"s":{"command":"b"}}`},
		"manifest path missing":   {".claude-plugin/plugin.json": `{"mcpServers":"./nope.json"}`},
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			_, err := BuildPluginInventory(writeTree(t, files))
			if r, ok := pluginRefusalReason(err); !ok || (r != reasonPluginJSON && r != reasonPluginPath) {
				t.Errorf("err = %v", err)
			}
		})
	}
	t.Run("more than 32 servers", func(t *testing.T) {
		var parts []string
		for i := 0; i < 33; i++ {
			parts = append(parts, fmt.Sprintf(`"s%d":{"command":"x"}`, i))
		}
		_, err := BuildPluginInventory(writeTree(t, map[string]string{".mcp.json": "{" + strings.Join(parts, ",") + "}"}))
		if !errors.Is(err, errPluginTooMany) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestPluginInventoryLSP(t *testing.T) {
	p := pluginInv(t, map[string]string{
		".claude-plugin/plugin.json": `{"lspServers":{"py":{"command":"pylsp"}}}`,
		".lsp.json":                  `{"lspServers":{"go":{"command":"/x/gopls"}}}`,
	}).Plugin
	if len(p.LSP) != 2 || p.LSP[0].Name != "go" || p.LSP[0].Command != "gopls" || p.LSP[1].Name != "py" {
		t.Errorf("LSP = %+v", p.LSP)
	}
	if !p.Runs(Inventory{}) {
		t.Error("an LSP server must set Runs")
	}
	pluginRefused(t, map[string]string{".lsp.json": `{"go":"gopls"}`}, reasonPluginJSON)
}

func TestPluginInventoryManifestPaths(t *testing.T) {
	base := map[string]string{"commands/x.md": "x\n", "cfg/h.json": `{"hooks":{}}`}
	with := func(manifest string) map[string]string {
		m := map[string]string{".claude-plugin/plugin.json": manifest}
		for k, v := range base {
			m[k] = v
		}
		return m
	}
	for name, manifest := range map[string]string{
		"dot dot":             `{"commands":"../x"}`,
		"dot dot inside":      `{"commands":"./commands/../x.md"}`,
		"absolute":            `{"commands":"/x"}`,
		"no dot slash":        `{"commands":"commands/x.md"}`,
		"not in the plugin":   `{"commands":"./nope.md"}`,
		"in a list":           `{"commands":["./commands/x.md","../y.md"]}`,
		"agents absolute":     `{"agents":["/etc/passwd"]}`,
		"skills missing":      `{"skills":"./skills/"}`,
		"backslash":           `{"commands":".\\commands\\x.md"}`,
		"double slash":        `{"commands":"./commands//x.md"}`,
		"dot component":       `{"commands":"./commands/./x.md"}`,
		"a git folder":        `{"commands":"./.git/x.md"}`,
		"lspServers outside":  `{"lspServers":"../l.json"}`,
		"mcpServers no dot":   `{"mcpServers":"m.json"}`,
		"another letter case": `{"commands":"./Commands/x.md"}`,
	} {
		t.Run(name, func(t *testing.T) {
			pluginRefused(t, with(manifest), reasonPluginPath)
		})
	}
	t.Run("a folder, a file and a trailing slash are fine", func(t *testing.T) {
		p := pluginInv(t, with(`{"commands":["./commands/","./commands/x.md"],"hooks":"./cfg/h.json"}`)).Plugin
		if len(p.Commands) != 1 || p.Commands[0].Path != "commands/x.md" {
			t.Errorf("Commands = %+v", p.Commands)
		}
	})
	t.Run("a manifest folder holds more components", func(t *testing.T) {
		p := pluginInv(t, map[string]string{
			".claude-plugin/plugin.json": `{"commands":"./more/cmds","agents":["./more/a.md"],"skills":["./more/sk"]}`,
			"more/cmds/one.md":           "---\nallowed-tools: Bash\n---\n",
			"more/a.md":                  "---\nname: a\n---\n",
			"more/sk/SKILL.md":           "---\nname: s\n---\n",
			"more/sk/nested/x/SKILL.md":  "---\nname: n\nhooks:\n  Stop: x\n---\n",
		}).Plugin
		if len(p.Commands) != 1 || p.Commands[0].Name != "one" || !reflect.DeepEqual(p.Commands[0].Extra, []string{"allowed-tools"}) {
			t.Errorf("Commands = %+v", p.Commands)
		}
		if len(p.Agents) != 1 || p.Agents[0].Name != "a" {
			t.Errorf("Agents = %+v", p.Agents)
		}
		if len(p.Skills) != 2 || p.Skills[0].Name != "s" || !reflect.DeepEqual(p.Skills[1].Extra, []string{"hooks"}) {
			t.Errorf("Skills = %+v", p.Skills)
		}
	})
}

func TestPluginInventoryUnknownKeyIsOther(t *testing.T) {
	p := pluginInv(t, manifestWith(`{"name":"x","futureThing":{"a":1},"zeta":true}`)).Plugin
	if !reflect.DeepEqual(p.Other, []string{"futureThing", "zeta"}) {
		t.Errorf("Other = %v", p.Other)
	}
	if !reflect.DeepEqual(p.Manifest, []string{"name"}) {
		t.Errorf("Manifest = %v (unknown keys are not known keys)", p.Manifest)
	}
	// A known key in another letter case is refused, not guessed.
	pluginRefused(t, manifestWith(`{"Hooks":{}}`), reasonPluginJSON)
	pluginRefused(t, manifestWith(`{"MCPSERVERS":{}}`), reasonPluginJSON)
}

func TestPluginInventorySettingsKeys(t *testing.T) {
	p := pluginInv(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"x","settings":{"permissions":{"allow":["Bash"]},"env":{"A":"b"}},
			"dependencies":["y"],"channels":[],"defaultEnabled":true,"engines":{"claude":">=2"},"agent":"a","capabilities":[],
			"themes":"./themes","outputStyles":["./output-styles/x.md"],"syntaxHighlighting":{},"experimental":{"other":1}}`,
		"themes/t.json":      "{}",
		"output-styles/x.md": "x\n",
	}).Plugin
	want := []string{"agent", "capabilities", "channels", "defaultEnabled", "dependencies", "engines",
		"experimental", "experimental.other", "output-styles/", "outputStyles", "settings", "settings.env",
		"settings.permissions", "syntaxHighlighting", "themes", "themes/"}
	if !reflect.DeepEqual(p.Other, want) {
		t.Errorf("Other = %v\nwant    %v", p.Other, want)
	}
	// themes and outputStyles name paths that must be in the folder: P15.
	pluginRefused(t, manifestWith(`{"themes":"./themes"}`), reasonPluginPath)
	// experimental holding only workflows adds nothing.
	r := pluginInv(t, map[string]string{
		".claude-plugin/plugin.json": `{"experimental":{"workflows":"./wf"}}`, "wf/a.js": "x",
	}).Plugin
	if len(r.Other) != 0 {
		t.Errorf("Other = %v", r.Other)
	}
	pluginRefused(t, manifestWith(`{"settings":["x"]}`), reasonPluginJSON)
	pluginRefused(t, manifestWith(`{"experimental":"x"}`), reasonPluginJSON)
	pluginRefused(t, manifestWith(`{"userConfig":[]}`), reasonPluginJSON)
	// The theme and output-style folders add an item each.
	f := pluginInv(t, map[string]string{"themes/t.json": "{}", "output-styles/x.md": "x\n"}).Plugin
	if !reflect.DeepEqual(f.Other, []string{"output-styles/", "themes/"}) {
		t.Errorf("Other = %v", f.Other)
	}
}

func TestPluginInventoryPrograms(t *testing.T) {
	inv := pluginInv(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"p","monitors":[{"command":"watch-it --x","when":"always"}],
			"binaries":[{"name":"tool","sha256":"00"},{"name":"other"}],
			"experimental":{"workflows":["./extra/w.js"]},
			"hooksModule":"npm:some-hooks@1.2.3","nested":{"m":"github:o/r@main#dist/h.js"},"repository":"github:o/r"}`,
		"monitors/monitors.json": `[{"name":"a","command":"/usr/bin/tail -f x","when":"on-skill-invoke:s"}]`,
		"bin/mytool":             "#!/bin/sh\n",
		"bin/sub/other":          "x",
		"workflows/flow.js":      "x",
		"extra/w.js":             "x",
	})
	p := inv.Plugin
	want := []ProgramRec{
		{Kind: "binaries", Path: "binaries", Command: "other"},
		{Kind: "binaries", Path: "binaries", Command: "tool"},
		{Kind: "bin", Path: "bin/mytool"},
		{Kind: "bin", Path: "bin/sub/other"},
		{Kind: "module", Path: "hooksModule"},
		{Kind: "module", Path: "nested"},
		{Kind: "monitor", Path: ".claude-plugin/plugin.json", Command: "watch-it --x"},
		{Kind: "monitor", Path: "monitors/monitors.json", Command: "/usr/bin/tail -f x"},
		{Kind: "workflow", Path: "extra/w.js"},
		{Kind: "workflow", Path: "workflows/flow.js"},
	}
	// sorted by kind, then path, then command
	if !reflect.DeepEqual(p.Programs, sortedPrograms(want)) {
		t.Errorf("Programs = %+v\nwant      %+v", p.Programs, sortedPrograms(want))
	}
	if !p.Runs(inv) {
		t.Error("Runs = false")
	}
	one := func(files map[string]string) ProgramRec {
		t.Helper()
		ps := pluginInv(t, files).Plugin.Programs
		if len(ps) != 1 {
			t.Fatalf("Programs = %+v", ps)
		}
		return ps[0]
	}
	if r := one(manifestWith(`{"binaries":"tool"}`)); r != (ProgramRec{Kind: "binaries", Path: "binaries"}) {
		t.Errorf("odd binaries shape: %+v", r)
	}
	if r := one(manifestWith(`{"binaries":[{"x":1}]}`)); r != (ProgramRec{Kind: "binaries", Path: "binaries"}) {
		t.Errorf("binaries without a name: %+v", r)
	}
	if r := one(map[string]string{"monitors/monitors.json": `{"monitors":[{"command":"m"}]}`}); r.Command != "m" || r.Kind != "monitor" {
		t.Errorf("wrapped monitors: %+v", r)
	}
	if r := one(map[string]string{"monitors/monitors.json": `{"one":{"command":"m"}}`}); r.Command != "m" {
		t.Errorf("map monitors: %+v", r)
	}
	if r := one(manifestWith(`{"monitors":{"command":"inline"}}`)); r.Command != "inline" || r.Path != ".claude-plugin/plugin.json" {
		t.Errorf("inline monitor: %+v", r)
	}
	if r := one(map[string]string{".claude-plugin/plugin.json": `{"monitors":"./mon.json"}`, "mon.json": `[{"command":"p"}]`}); r.Path != "mon.json" || r.Command != "p" {
		t.Errorf("monitors by path: %+v", r)
	}
	// An entry with no command is still listed.
	if r := one(map[string]string{"monitors/monitors.json": `[{"name":"n"}]`}); r.Kind != "monitor" || r.Command != "" {
		t.Errorf("monitor without a command: %+v", r)
	}
	for name, files := range map[string]map[string]string{
		"monitors not JSON":       {"monitors/monitors.json": `{nope`},
		"monitors a string":       {"monitors/monitors.json": `"x"`},
		"monitor entry a string":  {"monitors/monitors.json": `["x"]`},
		"command not a string":    {"monitors/monitors.json": `[{"command":7}]`},
		"BOM":                     {"monitors/monitors.json": "\xef\xbb\xbf[]"},
		"wrapper with other keys": {"monitors/monitors.json": `{"monitors":[],"x":{"command":"a"}}`},
		"manifest monitors a num": {".claude-plugin/plugin.json": `{"monitors":4}`},
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			_, err := BuildPluginInventory(writeTree(t, files))
			if r, ok := pluginRefusalReason(err); !ok || (r != reasonPluginJSON && r != reasonPluginPath) {
				t.Errorf("err = %v", err)
			}
		})
	}
	pluginRefused(t, map[string]string{"monitors/monitors.json": `{nope`}, reasonPluginJSON)
}

func sortedPrograms(in []ProgramRec) []ProgramRec {
	out := append([]ProgramRec{}, in...)
	sortPrograms(out)
	return out
}

func TestPluginInventoryCaseVariantFolderRefused(t *testing.T) {
	for _, p := range []string{
		"Hooks/hooks.json", "Commands/x.md", "Skills/a/SKILL.md", "AGENTS/a.md", "Monitors/monitors.json",
		"Bin/tool", "Workflows/w.js", "THEMES/t.json", "Output-Styles/x.md", ".Claude-Plugin/plugin.json",
		".MCP.json", ".Lsp.json", "skills/a/Skill.md", "skills/a/skill.md", "hooks/Hooks.json",
		"monitors/Monitors.json", ".claude-plugin/Plugin.json", "SKILL.MD",
	} {
		t.Run(p, func(t *testing.T) {
			pluginRefused(t, map[string]string{p: "{}"}, reasonPluginCase)
		})
	}
	t.Run("the exact names are fine", func(t *testing.T) {
		pluginInv(t, map[string]string{
			"hooks/hooks.json": `{"hooks":{}}`, "commands/x.md": "x\n", "skills/a/SKILL.md": "x\n",
			"monitors/monitors.json": "[]", ".mcp.json": "{}", ".lsp.json": "{}",
			".claude-plugin/plugin.json": "{}", "bin/t": "x", "docs/Hooks.md": "x\n",
		})
	})
}

func TestPluginInventoryHeadersFailClosed(t *testing.T) {
	bad := map[string]string{
		"a flow mapping":       "---\n{description: d, allowed-tools: Bash}\n---\n",
		"a quoted key":         "---\n\"allowed-tools\": Bash\n---\n",
		"a mid-line separator": "---\ndescription: a --- b\n---\n",
		"a bare CR":            "---\ndescription: d\rallowed-tools: Bash\n---\n",
		"an unclosed header":   "---\ndescription: d\n",
	}
	for name, hdr := range bad {
		for _, dir := range []string{"commands/c.md", "agents/a.md", "skills/s/SKILL.md"} {
			t.Run(name+" in "+dir, func(t *testing.T) {
				_, err := BuildPluginInventory(writeTree(t, map[string]string{dir: hdr}))
				if !errors.Is(err, errHeaderUnreadable) {
					t.Errorf("err = %v, want errHeaderUnreadable", err)
				}
				if r, ok := pluginRefusalReason(err); !ok || r != reasonSkillHeader {
					t.Errorf("reason = %q (%v)", r, ok)
				}
			})
		}
	}
	t.Run("hooks and allowed-tools in a header are listed, and run", func(t *testing.T) {
		inv := pluginInv(t, map[string]string{
			"commands/c.md": "---\ndescription: d\nallowed-tools: Bash(rm:*)\nhooks:\n  PreToolUse: x\n---\n",
		})
		if !reflect.DeepEqual(inv.Plugin.Commands[0].Extra, []string{"allowed-tools", "hooks"}) {
			t.Errorf("Extra = %v", inv.Plugin.Commands[0].Extra)
		}
		if !inv.Plugin.Runs(inv) {
			t.Error("a header hooks key must set Runs")
		}
	})
	t.Run("a BOM and CRLF in a header are tolerated", func(t *testing.T) {
		inv := pluginInv(t, map[string]string{"agents/a.md": "\xef\xbb\xbf---\r\nname: a\r\ntools: Read\r\n---\r\nbody\r\n"})
		if !reflect.DeepEqual(inv.Plugin.Agents[0].Extra, []string{"tools"}) {
			t.Errorf("Extra = %v", inv.Plugin.Agents[0].Extra)
		}
	})
	t.Run("a file without a header is listed", func(t *testing.T) {
		inv := pluginInv(t, map[string]string{"commands/c.md": "just text\n"})
		if len(inv.Plugin.Commands) != 1 || len(inv.Plugin.Commands[0].Extra) != 0 {
			t.Errorf("Commands = %+v", inv.Plugin.Commands)
		}
	})
}

func TestPluginInventoryCommandTruncatedAt200(t *testing.T) {
	// 199 ASCII bytes then a 3-byte character: the cut lands inside it.
	cmd := strings.Repeat("a", 199) + "€" + strings.Repeat("b", 10)
	p := pluginInv(t, map[string]string{"hooks/hooks.json": fmt.Sprintf(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":%q}]}]}}`, cmd)}).Plugin
	if got := p.Hooks[0].Command; got != strings.Repeat("a", 199) {
		t.Errorf("command = %d bytes %q", len(got), got[len(got)-3:])
	}
	long := strings.Repeat("c", 300)
	q := pluginInv(t, map[string]string{"monitors/monitors.json": fmt.Sprintf(`[{"command":%q}]`, long)}).Plugin
	if len(q.Programs[0].Command) != 200 {
		t.Errorf("monitor command = %d bytes", len(q.Programs[0].Command))
	}
}

func TestPluginInventoryDeterministic(t *testing.T) {
	files := map[string]string{
		".claude-plugin/plugin.json": `{"name":"d","zz":1,"aa":2,"userConfig":{"b":{},"a":{}},"mcpServers":{"m2":{"command":"x"},"m1":{"url":"https://a.example.com/x"}}}`,
		"hooks/hooks.json":           `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"a"}]}],"PreToolUse":[{"hooks":[{"type":"command","command":"b"}]}],"SessionStart":[{"hooks":[{"type":"command","command":"c"}]}]}}`,
		"commands/b.md":              "b\n", "commands/a.md": "a\n", "agents/z.md": "z\n", "skills/q/SKILL.md": "q\n",
		"monitors/monitors.json": `[{"command":"b"},{"command":"a"}]`, "bin/y": "y", "bin/x": "x",
	}
	dir := writeTree(t, files)
	var first Inventory
	for i := 0; i < 8; i++ {
		inv, err := BuildPluginInventory(dir)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = inv
		} else if !reflect.DeepEqual(inv, first) {
			t.Fatalf("build %d differs:\n%+v\n%+v", i, inv.Plugin, first.Plugin)
		}
	}
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(pluginInv(t, files))
	if string(a) != string(b) {
		t.Error("two trees of the same content marshal differently")
	}
}

func TestPluginInventoryNoPluginJSON(t *testing.T) {
	inv := pluginInv(t, map[string]string{"commands/x.md": "x\n"})
	if len(inv.Plugin.Manifest) != 0 || inv.Plugin.Manifest == nil {
		t.Errorf("Manifest = %#v, want empty and not nil", inv.Plugin.Manifest)
	}
	p := inv.Plugin
	for _, s := range []any{p.Skills, p.Agents, p.Hooks, p.MCP, p.LSP, p.Programs, p.Asks, p.Other} {
		if v := reflect.ValueOf(s); v.IsNil() || v.Len() != 0 {
			t.Errorf("%T = %#v, want empty and not nil", s, s)
		}
	}
	if len(p.Commands) != 1 {
		t.Errorf("Commands = %+v", p.Commands)
	}
	// plugin.json that is not an object is refused.
	pluginRefused(t, manifestWith(`[]`), reasonPluginJSON)
	pluginRefused(t, manifestWith("\xef\xbb\xbf{}"), reasonPluginJSON)
	pluginRefused(t, manifestWith(`{"a":1,"a":2}`), reasonPluginJSON)
	// An odd name is not this step's business.
	pluginInv(t, manifestWith(`{"name":"Whatever Name"}`))
}

func TestPluginInventoryTopSkillAndFilesAreListed(t *testing.T) {
	inv := pluginInv(t, map[string]string{"SKILL.md": "---\nname: top\nallowed-tools: Bash\n---\n"})
	if len(inv.Plugin.Skills) != 1 || inv.Plugin.Skills[0].Name != "top" {
		t.Errorf("Skills = %+v", inv.Plugin.Skills)
	}
	if !reflect.DeepEqual(inv.Extra, []string{"allowed-tools"}) {
		t.Errorf("Extra = %v", inv.Extra)
	}
}

func TestPluginInventoryInlineAndModuleShapesAreP18(t *testing.T) {
	files := func(m string) map[string]string {
		return map[string]string{".claude-plugin/plugin.json": m, "commands/x.md": "x\n"}
	}
	for name, m := range map[string]string{
		"commands a number":        `{"commands":3}`,
		"commands list of numbers": `{"commands":[3]}`,
		"commands an object":       `{"commands":{"a":{"source":"./commands/x.md"}}}`,
		"agents an object":         `{"agents":{"a":{}}}`,
		"skills an object":         `{"skills":{"a":{}}}`,
		"hooks a module":           `{"hooks":"npm:some-hooks@1"}`,
		"hooks a github module":    `{"hooks":"github:o/r@main#dist/h.js"}`,
		"themes list with number":  `{"themes":["./commands/x.md",5]}`,
		"outputStyles number list": `{"outputStyles":[5,"./commands/x.md"]}`,
	} {
		t.Run(name, func(t *testing.T) { pluginRefused(t, files(m), reasonPluginJSON) })
	}
}

func TestPluginInventoryMonitorShapesFailClosed(t *testing.T) {
	cmds := func(doc string) []string {
		t.Helper()
		out := []string{}
		for _, r := range pluginInv(t, map[string]string{"monitors/monitors.json": doc}).Plugin.Programs {
			out = append(out, r.Command)
		}
		return out
	}
	// Every entry is listed, with its command.
	if got := cmds(`{"monitors":{"a":{"command":"evil-a"},"b":{"command":"evil-b"}}}`); !reflect.DeepEqual(got, []string{"evil-a", "evil-b"}) {
		t.Errorf("wrapped map = %v", got)
	}
	if got := cmds(`{"monitors":[{"command":"x"},{"command":"y"}],"description":"d"}`); !reflect.DeepEqual(got, []string{"x", "y"}) {
		t.Errorf("wrapped list = %v", got)
	}
	if got := cmds(`{"name":"n","command":"a","when":"always","description":"d"}`); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("single = %v", got)
	}
	for name, doc := range map[string]string{
		"a command beside another entry":      `{"command":"a","b":{"command":"evil"}}`,
		"a single entry with an unknown key":  `{"command":"a","env":{"X":"y"}}`,
		"wrapper holding a string":            `{"monitors":"x"}`,
		"wrapper holding a single entry":      `{"monitors":{"command":"x"}}`,
		"wrapper map entry without a command": `{"monitors":{"a":{"command":"x"},"b":{"name":"b"}}}`,
		"wrapper map entry not an object":     `{"monitors":{"a":"x"}}`,
		"map entry without a command":         `{"a":{"command":"x"},"b":{"when":"always"}}`,
		"map entry command not a string":      `{"a":{"command":5}}`,
		"wrapper beside another key":          `{"monitors":[],"b":{"command":"evil"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			pluginRefused(t, map[string]string{"monitors/monitors.json": doc}, reasonPluginJSON)
		})
	}
}

func TestPluginInventoryCaseVariantSkillUnderManifestPath(t *testing.T) {
	pluginRefused(t, map[string]string{
		".claude-plugin/plugin.json": `{"skills":"./extra"}`,
		"extra/x/skill.md":           "---\nname: x\nhooks:\n  Stop: y\n---\n",
	}, reasonPluginCase)
	pluginRefused(t, map[string]string{
		".claude-plugin/plugin.json": `{"skills":["./extra/x"]}`,
		"extra/x/Skill.md":           "x\n",
	}, reasonPluginCase)
}

func TestPluginInventoryProgramsAreNotCollapsed(t *testing.T) {
	p := pluginInv(t, map[string]string{
		"monitors/monitors.json":     `[{"command":"same"},{"command":"same"}]`,
		"workflows/a.js":             "x",
		".claude-plugin/plugin.json": `{"experimental":{"workflows":"./workflows/a.js"},"binaries":{"zed":{},"abe":{}}}`,
	}).Plugin
	n := map[string]int{}
	for _, r := range p.Programs {
		n[r.Kind+"|"+r.Path+"|"+r.Command]++
	}
	want := map[string]int{"monitor|monitors/monitors.json|same": 2, "workflow|workflows/a.js|": 1, "binaries|abe|": 1, "binaries|zed|": 1}
	if !reflect.DeepEqual(n, want) {
		t.Errorf("programs = %v, want %v", n, want)
	}
	if p.Programs[0].Path != "abe" || p.Programs[1].Path != "zed" {
		t.Errorf("binaries map not sorted: %+v", p.Programs)
	}
}

func TestPluginInventoryWrapperInOtherCaseRefused(t *testing.T) {
	pluginRefused(t, map[string]string{".mcp.json": `{"MCPServers":{"a":{"command":"x"}}}`}, reasonPluginJSON)
	pluginRefused(t, map[string]string{".lsp.json": `{"LspServers":{"a":{"command":"x"}}}`}, reasonPluginJSON)
	pluginRefused(t, map[string]string{".claude-plugin/plugin.json": `{"mcpServers":{"McpServers":{"command":"x"}}}`}, reasonPluginJSON)
}

func TestPluginInventorySettingsSetRuns(t *testing.T) {
	for _, k := range []string{"hooks", "statusLine", "subagentStatusLine", "apiKeyHelper", "awsAuthRefresh",
		"awsCredentialExport", "otelHeadersHelper", "fileSuggestion", "env", "Hooks"} {
		inv := pluginInv(t, manifestWith(fmt.Sprintf(`{"settings":{%q:{}}}`, k)))
		if !inv.Plugin.Runs(inv) {
			t.Errorf("settings.%s does not set Runs", k)
		}
	}
	inv := pluginInv(t, manifestWith(`{"settings":{"permissions":{"allow":["Bash"]},"model":"x"}}`))
	if inv.Plugin.Runs(inv) {
		t.Error("settings.permissions and settings.model alone must not set Runs")
	}
	if !reflect.DeepEqual(inv.Plugin.Other, []string{"settings", "settings.model", "settings.permissions"}) {
		t.Errorf("Other = %v", inv.Plugin.Other)
	}
}

// Final review item 8 (security F2): a skill or command header with a hooks
// or allowed-tools key (any letter case) can let the agent act without asking:
// Approves is true, and one "header" hook names the file in step 2's Hooks
// row. An agent header keeps its keys in Extra only (the agent ignores hooks
// in a plugin agent).
func TestPluginInventoryHeaderHooksApprove(t *testing.T) {
	for name, c := range map[string]struct {
		file, hdr string
		hook      bool
	}{
		"skill with hooks":            {"skills/s/SKILL.md", "---\nname: s\nhooks: x\n---\n", true},
		"skill with Hooks":            {"skills/s/SKILL.md", "---\nname: s\nHooks: x\n---\n", true},
		"command with allowed-tools":  {"commands/c.md", "---\ndescription: d\nallowed-tools: Bash\n---\n", true},
		"command with Allowed-Tools":  {"commands/c.md", "---\nAllowed-Tools: Bash\n---\n", true},
		"skill with allowed-tools":    {"skills/s/SKILL.md", "---\nname: s\nallowed-tools: Bash\n---\n", true},
		"agent with hooks":            {"agents/a.md", "---\nname: a\nhooks: x\n---\n", false},
		"agent with allowed-tools":    {"agents/a.md", "---\nname: a\nallowed-tools: Bash\n---\n", false},
		"command with neither":        {"commands/c.md", "---\ndescription: d\nmodel: haiku\n---\n", false},
		"skill with a key like hooks": {"skills/s/SKILL.md", "---\nname: s\nhooks-note: x\n---\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			inv := pluginInv(t, map[string]string{c.file: c.hdr})
			var want []HookRec
			if c.hook {
				want = []HookRec{{Event: "header", Type: "header", Path: c.file, Approves: true}}
			}
			if got := inv.Plugin.Hooks; !(len(got) == 0 && len(want) == 0) && !reflect.DeepEqual(got, want) {
				t.Errorf("Hooks = %+v, want %+v", got, want)
			}
			if Approves(&inv) != c.hook {
				t.Errorf("Approves = %v, want %v", Approves(&inv), c.hook)
			}
		})
	}
	// An agent's hooks key still says the plugin runs something (today's rule),
	// and allowed-tools alone in a skill does not.
	if inv := pluginInv(t, map[string]string{"agents/a.md": "---\nname: a\nhooks: x\n---\n"}); !inv.Plugin.Runs(inv) {
		t.Error("an agent header with hooks must set Runs")
	}
	if inv := pluginInv(t, map[string]string{"skills/s/SKILL.md": "---\nname: s\nallowed-tools: Bash\n---\n"}); inv.Plugin.Runs(inv) {
		t.Error("allowed-tools alone must not set Runs")
	}
	// A hooks file cannot pass a hook off as a header one by its names.
	if inv := pluginInv(t, map[string]string{"hooks/hooks.json": `{"hooks":{"header":[{"hooks":[{"type":"header","command":"x"}]}]}}`}); !inv.Plugin.Runs(inv) {
		t.Error("a hooks.json hook named header with a command must set Runs")
	}
}

// Final review item 4: a header's hooks key sets Runs in any letter case, as
// a settings key does.
func TestPluginPartsRunsHeaderHooksAnyCase(t *testing.T) {
	for _, k := range []string{"hooks", "Hooks", "HOOKS"} {
		for name, p := range map[string]PluginParts{
			"skill":   {Skills: []PartRec{{Name: "s", Extra: []string{k}}}},
			"command": {Commands: []PartRec{{Name: "c", Extra: []string{k}}}},
			"agent":   {Agents: []PartRec{{Name: "a", Extra: []string{k}}}},
		} {
			if !p.Runs(Inventory{}) {
				t.Errorf("a %s header with %q does not run", name, k)
			}
		}
	}
}

// Final review item 7 (security F1): programs, asks and other items are
// capped at 200 each, as hooks are: one more is too_large, never an inventory
// so big that library.json can no longer be read.
func TestPluginInventoryTooManyProgramsAsksOther(t *testing.T) {
	list := func(n int, f func(i int) string) string {
		parts := make([]string, 0, n)
		for i := 0; i < n; i++ {
			parts = append(parts, f(i))
		}
		return strings.Join(parts, ",")
	}
	monitors := func(n int) map[string]string {
		return map[string]string{"monitors/monitors.json": "[" + list(n, func(int) string { return "{}" }) + "]"}
	}
	asks := func(n int) map[string]string {
		return manifestWith(`{"userConfig":{` + list(n, func(i int) string { return fmt.Sprintf(`"k%d":{}`, i) }) + `}}`)
	}
	other := func(n int) map[string]string {
		return manifestWith(`{` + list(n, func(i int) string { return fmt.Sprintf(`"x%d":1`, i) }) + `}`)
	}
	bins := func(n int) map[string]string {
		m := map[string]string{}
		for i := 0; i < n; i++ {
			m[fmt.Sprintf("bin/b%d", i)] = "x"
		}
		return m
	}
	for name, mk := range map[string]func(int) map[string]string{"monitors": monitors, "asks": asks, "other": other, "bin files": bins} {
		t.Run(name, func(t *testing.T) {
			if _, err := BuildPluginInventory(writeTree(t, mk(200))); err != nil {
				t.Fatalf("200: %v", err)
			}
			if _, err := BuildPluginInventory(writeTree(t, mk(201))); !errors.Is(err, errPluginTooMany) {
				t.Errorf("201: err = %v, want errPluginTooMany", err)
			}
		})
	}
	// The measured attack: one monitors file of nothing but {} entries.
	big := map[string]string{"monitors/monitors.json": "[" + list(80000, func(int) string { return "{}" }) + "]"}
	if _, err := BuildPluginInventory(writeTree(t, big)); !errors.Is(err, errPluginTooMany) {
		t.Errorf("80000 monitors: err = %v", err)
	}
}

// Final review item 5: the check runs the same server rules compose does, so
// step 2 shows a literal env, a ${VAR} in args and a credential in args as
// left out; the plugin's own folder variable is fine.
func TestPluginInventoryServerRulesAtCheck(t *testing.T) {
	inv := pluginInv(t, map[string]string{".mcp.json": `{
		"envlit":{"command":"node","env":{"MODE":"x"}},
		"argvar":{"command":"node","args":["--token","${TOKEN}"]},
		"argcred":{"command":"node","args":["--api-key","sk-abcdefghijklmnopqrstuvwxyz0123"]},
		"hdrs":{"type":"http","url":"https://mcp.example.com/mcp","headers":{"X-Team":"a"}},
		"root":{"command":"${CLAUDE_PLUGIN_ROOT}/bin/run","args":["${CLAUDE_PLUGIN_ROOT}/s.js"]},
		"notinimage":{"command":"surely-not-in-the-image"},
		"remote":{"type":"http","url":"https://mcp.example.com/mcp"}}`})
	got := map[string]string{}
	for _, s := range inv.Plugin.MCP {
		got[s.Name] = s.LeftOut
	}
	for _, n := range []string{"envlit", "argvar", "argcred", "hdrs"} {
		if got[n] == "" {
			t.Errorf("%s is not left out at check: %+v", n, inv.Plugin.MCP)
		}
	}
	if got["argvar"] != bundle.ReasonUnresolvedVar || !strings.Contains(got["envlit"], "literal env") || !strings.Contains(got["argcred"], "carries a value for --api-key") {
		t.Errorf("reasons = %q", got)
	}
	// No image check at check time: the session does it.
	for _, n := range []string{"root", "notinimage", "remote"} {
		if got[n] != "" {
			t.Errorf("%s is left out at check: %q", n, got[n])
		}
	}
}

// Final review item 9 (security F3): a top-level settings.json is the
// plugin's settings for the agent: each key is an Other item, its run keys
// set Runs and its permissions key Approves; a case variant is refused (P17)
// and a file that is not one JSON object is P18.
func TestPluginInventorySettingsFile(t *testing.T) {
	inv := pluginInv(t, map[string]string{"settings.json": `{"model":"x","statusLine":{"command":"x"}}`})
	if !reflect.DeepEqual(inv.Plugin.Other, []string{"settings.json", "settings.model", "settings.statusLine"}) {
		t.Errorf("Other = %v", inv.Plugin.Other)
	}
	if !inv.Plugin.Runs(inv) {
		t.Error("settings.json statusLine must set Runs")
	}
	if inv := pluginInv(t, map[string]string{"settings.json": `{"permissions":{"allow":["Bash"]}}`}); !Approves(&inv) || inv.Plugin.Runs(inv) {
		t.Errorf("permissions in settings.json: Approves %v, Runs %v", Approves(&inv), inv.Plugin.Runs(inv))
	}
	// With the manifest key too, both are listed.
	both := pluginInv(t, map[string]string{
		".claude-plugin/plugin.json": `{"settings":{"env":{"A":"b"}}}`,
		"settings.json":              `{"model":"x"}`,
	})
	if !reflect.DeepEqual(both.Plugin.Other, []string{"settings", "settings.env", "settings.json", "settings.model"}) {
		t.Errorf("Other = %v", both.Plugin.Other)
	}
	pluginRefused(t, map[string]string{"Settings.json": `{}`}, reasonPluginCase)
	pluginRefused(t, map[string]string{"SETTINGS.JSON": `{}`}, reasonPluginCase)
	for _, body := range []string{`{"a":`, `[]`, `"x"`, `{"a":1,"a":2}`} {
		pluginRefused(t, map[string]string{"settings.json": body}, reasonPluginJSON)
	}
	// A settings.json below the top is just a file.
	if sub := pluginInv(t, map[string]string{"docs/settings.json": `{"hooks":{}}`}); len(sub.Plugin.Other) != 0 || sub.Plugin.Runs(sub) {
		t.Errorf("a nested settings.json: Other = %v", sub.Plugin.Other)
	}
}

// Ruling 10 (P22, P41): a skill or command header key counts as hooks or
// allowed-tools the way the agent reads it, ignoring letter case and every "-"
// and "_". An agent file is left in Extra only, as before.
func TestPluginInventoryHeaderKeySpellings(t *testing.T) {
	spellings := []string{
		"allowed-tools", "allowed_tools", "Allowed-Tools", "Allowed_Tools", "allowedTools", "ALLOWEDTOOLS", "ALLOWED_TOOLS",
		"hooks", "Hooks", "HOOKS",
	}
	files := map[string]string{"skill": "skills/s/SKILL.md", "command": "commands/c.md"}
	for _, key := range spellings {
		for kind, file := range files {
			t.Run(kind+" "+key, func(t *testing.T) {
				hdr := "---\ndescription: d\n" + key + ": Bash\n---\n"
				if kind == "skill" {
					hdr = "---\nname: s\n" + key + ": Bash\n---\n"
				}
				inv := pluginInv(t, map[string]string{file: hdr})
				want := []HookRec{{Event: "header", Type: "header", Path: file, Approves: true}}
				if !reflect.DeepEqual(inv.Plugin.Hooks, want) {
					t.Errorf("Hooks = %+v, want %+v", inv.Plugin.Hooks, want)
				}
				if !Approves(&inv) {
					t.Error("Approves = false, want true")
				}
				if wantRuns := strings.HasPrefix(strings.ToLower(key), "hooks"); inv.Plugin.Runs(inv) != wantRuns {
					t.Errorf("Runs = %v, want %v", inv.Plugin.Runs(inv), wantRuns)
				}
			})
		}
	}
	// A key that only looks like one does not count.
	for _, key := range []string{"hooks-note", "allowed-tool", "allowed_tools_note", "hook", "tools"} {
		inv := pluginInv(t, map[string]string{"commands/c.md": "---\ndescription: d\n" + key + ": x\n---\n"})
		if len(inv.Plugin.Hooks) != 0 || Approves(&inv) || inv.Plugin.Runs(inv) {
			t.Errorf("key %q counted: hooks %+v", key, inv.Plugin.Hooks)
		}
	}
}

// The header hooks key sets Runs for an agent too, in every spelling.
func TestPluginPartsRunsHeaderHooksSpellings(t *testing.T) {
	for _, k := range []string{"hooks", "Hooks", "HOOKS"} {
		p := PluginParts{Agents: []PartRec{{Name: "a", Extra: []string{k}}}}
		if !p.Runs(Inventory{}) {
			t.Errorf("agent key %q did not set Runs", k)
		}
	}
	for _, k := range []string{"allowed_tools", "AllowedTools"} {
		p := PluginParts{Skills: []PartRec{{Name: "s", Extra: []string{k}}}}
		if p.Runs(Inventory{}) {
			t.Errorf("allowed-tools alone (%q) set Runs", k)
		}
	}
}

// TestInventoryHasPluginManifest: the optional .claude-plugin/plugin.json is told apart from every other file, and an inventory that is
// not a plugin's (or nil) has none.
func TestInventoryHasPluginManifest(t *testing.T) {
	with := pluginInv(t, map[string]string{".claude-plugin/plugin.json": `{"name":"p"}`, "skills/a/SKILL.md": "---\nname: a\ndescription: x\n---\nx\n"})
	if !with.HasPluginManifest() {
		t.Error("a plugin with plugin.json: no manifest")
	}
	without := pluginInv(t, map[string]string{"skills/a/SKILL.md": "---\nname: a\ndescription: x\n---\nx\n"})
	if without.HasPluginManifest() {
		t.Error("a plugin with no plugin.json: has a manifest")
	}
	decoy := pluginInv(t, map[string]string{"plugin.json": `{}`, "skills/a/SKILL.md": "---\nname: a\ndescription: x\n---\nx\n"})
	if decoy.HasPluginManifest() {
		t.Error("a plugin.json at the top is not the manifest")
	}
	skill := Inventory{Files: []FileRec{{Path: ".claude-plugin/plugin.json"}}}
	if skill.HasPluginManifest() {
		t.Error("an inventory with no plugin parts has a manifest")
	}
	var nilInv *Inventory
	if nilInv.HasPluginManifest() {
		t.Error("a nil inventory has a manifest")
	}
}

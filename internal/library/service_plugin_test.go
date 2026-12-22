package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const testPluginName = "fmt-tools"

// onePlugin is a plugin that holds one of each part the check lists.
func onePlugin() map[string]map[string]string {
	return map[string]map[string]string{testPluginName: {
		".claude-plugin/plugin.json": `{"name":"fmt-tools","description":"Formats things","version":"1.0.0","userConfig":{"token":{"description":"t"}}}`,
		"skills/fmt/SKILL.md":        "---\nname: fmt\ndescription: x\nallowed-tools: Bash\n---\nformat\n",
		"commands/run.md":            "---\ndescription: run\n---\nrun it\n",
		"agents/helper.md":           "---\nname: helper\ndescription: x\n---\nhelp\n",
		"hooks/hooks.json":           `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo hi"}]}]}}`,
		".mcp.json":                  `{"mcpServers":{"docs":{"type":"http","url":"https://docs.example.com/mcp"}}}`,
		".lsp.json":                  `{"go":{"command":"gopls"}}`,
		"scripts/run.sh":             "#!/bin/sh\n",
	}}
}

// pluginEnv is an env whose plugin fake serves onePlugin from "plugins/fmt-tools".
func pluginEnv(t *testing.T) *svcEnv {
	t.Helper()
	e := newSvcEnv(t)
	e.plugins = onePlugin()
	e.pluginDirs = map[string]string{testPluginName: "plugins/fmt-tools"}
	return e
}

func (e *svcEnv) checkPlugin(t *testing.T) CheckResult {
	t.Helper()
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r", Plugin: testPluginName})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// storePlugin puts a minimal plugin into the store, as an earlier add would have.
func (e *svcEnv) storePlugin(t *testing.T, name string) {
	t.Helper()
	dir := e.makeDir(t, "pre-", map[string]map[string]string{name: {".claude-plugin/plugin.json": `{"name":"` + name + `"}`}})
	inv, err := BuildPluginInventory(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	en := Entry{Name: name, Kind: KindPlugin, Origin: OriginAdded,
		Source:  Source{Type: "git", Repo: "https://github.com/o/p", Path: "plugins/" + name},
		Version: Version{Commit: commitOf('a'), Inventory: &inv}}
	if err := e.st.Add(en, filepath.Join(dir, name), "tester"); err != nil {
		t.Fatal(err)
	}
	os.Remove(dir)
}

func (e *svcEnv) noLeftovers(t *testing.T) {
	t.Helper()
	if got := e.stagingNames(t); len(got) != 0 {
		t.Errorf("staging holds %v", got)
	}
	if got := e.tmpNames(t); len(got) != 0 {
		t.Errorf("tmp holds %v", got)
	}
}

func TestServiceCheckMarketplaceListsPlugins(t *testing.T) {
	e := newSvcEnv(t)
	e.storePlugin(t, "taken-one")
	e.mkt = &MarketResult{Name: "acme", Skills: 3, Plugins: []MarketPlugin{
		{Name: "fmt-tools", Description: "Formats", Dir: "plugins/fmt-tools"},
		{Name: "far", Description: "Elsewhere", Reason: fmt.Sprintf(PluginElsewhereAddressFormat, "https://github.com/x/y"), Elsewhere: "https://github.com/x/y"},
		{Name: "parts", Reason: PluginPartsText},
		{Name: "taken-one", Dir: "plugins/taken-one"},
	}}
	// Each marketplace answer takes one of the two slots and gives it back.
	for i := 0; i < 4; i++ {
		res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
		if err != nil {
			t.Fatalf("check %d: %v", i, err)
		}
		if res.Check != "" || res.Kind != "marketplace" || res.Marketplace != "acme" || res.SkillCount != 3 || len(res.Plugins) != 4 {
			t.Fatalf("result = %+v", res)
		}
		if res.Where != "github.com/o/r · 0123456" {
			t.Errorf("where = %q", res.Where)
		}
	}
	res, _ := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	want := []MarketRow{
		{Name: "fmt-tools", Description: "Formats", OK: true},
		{Name: "far", Description: "Elsewhere", Reason: fmt.Sprintf(PluginElsewhereAddressFormat, "https://github.com/x/y"), Address: "https://github.com/x/y"},
		{Name: "parts", Reason: PluginPartsText},
		{Name: "taken-one", OK: true, Taken: true},
	}
	if !reflect.DeepEqual(res.Plugins, want) {
		t.Errorf("plugins = %+v\nwant     %+v", res.Plugins, want)
	}
	// Nothing is staged and no check is kept for it.
	e.noLeftovers(t)
	if len(e.checks) != 0 {
		t.Errorf("%d checks kept", len(e.checks))
	}
	if got := e.fetchLog(); !slices.Equal(got[:2], []string{"market", "market"}) || slices.Contains(got, "skills") || slices.Contains(got, "plugin:") {
		t.Errorf("fetches = %v", got)
	}
	// The wire form: the skill count goes out as "skills", and a marketplace
	// with no plugins and no skills still sends both.
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["check"] != "" || m["kind"] != "marketplace" || m["marketplace"] != "acme" || m["skills"] != float64(3) || m["where"] != "github.com/o/r · 0123456" {
		t.Errorf("json = %s", b)
	}
	if rows, _ := m["plugins"].([]any); len(rows) != 4 {
		t.Errorf("plugins = %v", m["plugins"])
	} else if r1 := rows[1].(map[string]any); r1["ok"] != false || r1["address"] != "https://github.com/x/y" || r1["taken"] != false {
		t.Errorf("row 1 = %v", r1)
	}
	for _, k := range []string{"commit", "plugin", "url", "name", "tokens"} {
		if _, has := m[k]; has {
			t.Errorf("a marketplace answer carries %q: %s", k, b)
		}
	}
	empty, _ := json.Marshal(CheckResult{Kind: "marketplace"})
	if !strings.Contains(string(empty), `"skills":0`) || !strings.Contains(string(empty), `"plugins":[]`) {
		t.Errorf("empty marketplace json = %s", empty)
	}
}

func TestServiceCheckPluginStagesOne(t *testing.T) {
	e := pluginEnv(t)
	e.storePlugin(t, "other")
	res := e.checkPlugin(t)
	if len(res.Check) != 32 || res.Kind != KindPlugin || res.Commit != testCommit || res.Tag != "v1.2.0" ||
		res.Follows == nil || *res.Follows != (Follows{Kind: "tag", Name: "v1.2.0"}) {
		t.Fatalf("result = %+v", res)
	}
	if res.Where != "github.com/o/r · plugins/fmt-tools · 0123456" {
		t.Errorf("where = %q", res.Where)
	}
	if res.Skills != nil || res.Plugins != nil || res.Marketplace != "" {
		t.Errorf("a plugin result carries skill or marketplace fields: %+v", res)
	}
	p := res.Plugin
	if p == nil {
		t.Fatal("no plugin view")
	}
	if p.Name != testPluginName || p.Description != "Formats things" || p.Files != 8 || p.Lines != 15 || p.Taken {
		t.Errorf("plugin = %+v", p)
	}
	if !reflect.DeepEqual(p.Skills, []CheckPart{{Name: "fmt", Path: "skills/fmt/SKILL.md", Extra: []string{"allowed-tools"}}}) ||
		!reflect.DeepEqual(p.Commands, []CheckPart{{Name: "run", Path: "commands/run.md", Extra: []string{}}}) ||
		!reflect.DeepEqual(p.Agents, []CheckPart{{Name: "helper", Path: "agents/helper.md", Extra: []string{}}}) {
		t.Errorf("parts = %+v %+v %+v", p.Skills, p.Commands, p.Agents)
	}
	// The skill's allowed-tools header is a header hook too (final review item 8).
	if !reflect.DeepEqual(p.Hooks, []CheckHook{{Event: "PreToolUse", Matcher: "Bash", Type: "command", Command: "echo hi", Path: "hooks/hooks.json", Approves: true},
		{Event: "header", Type: "header", Path: "skills/fmt/SKILL.md", Approves: true}}) {
		t.Errorf("hooks = %+v", p.Hooks)
	}
	if !reflect.DeepEqual(p.MCP, []CheckServer{{Name: "docs", Type: "http", Host: "docs.example.com"}}) ||
		!reflect.DeepEqual(p.LSP, []CheckLSP{{Name: "go", Command: "gopls"}}) {
		t.Errorf("servers = %+v %+v", p.MCP, p.LSP)
	}
	if !reflect.DeepEqual(p.Scripts, []string{"scripts/run.sh"}) || !reflect.DeepEqual(p.Asks, []string{"token"}) ||
		len(p.Extra) != 0 || len(p.Programs) != 0 || !p.Runs || !p.Approves {
		t.Errorf("scripts %v asks %v extra %v programs %v runs %v approves %v", p.Scripts, p.Asks, p.Extra, p.Programs, p.Runs, p.Approves)
	}
	// One fetch, for the named plugin. Staged under staging/<id>/<name>.
	if got := e.fetchLog(); !slices.Equal(got, []string{"plugin:fmt-tools"}) {
		t.Errorf("fetches = %v", got)
	}
	if got := e.stagingNames(t); !reflect.DeepEqual(got, []string{res.Check}) {
		t.Fatalf("staging = %v", got)
	}
	if _, err := os.Stat(filepath.Join(e.lib, "staging", res.Check, testPluginName, "hooks", "hooks.json")); err != nil {
		t.Error(err)
	}
	if got := e.tmpNames(t); len(got) != 0 {
		t.Errorf("tmp still holds %v", got)
	}
	// The wire form: every list is an array, never null.
	b, _ := json.Marshal(res)
	var m struct{ Plugin map[string]any }
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	e2 := pluginEnv(t)
	e2.plugins = map[string]map[string]string{"bare": {".claude-plugin/plugin.json": `{"name":"bare"}`}}
	e2.pluginDirs = map[string]string{}
	bare, err := e2.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r", Plugin: "bare"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(bare)
	m = struct{ Plugin map[string]any }{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"skills", "commands", "agents", "hooks", "mcp", "lsp", "programs", "scripts", "extra", "asks"} {
		if l, ok := m.Plugin[k].([]any); !ok || len(l) != 0 {
			t.Errorf("bare plugin %q = %v in %s", k, m.Plugin[k], b)
		}
	}
	for _, k := range []string{"runs", "approves", "taken"} {
		if v, ok := m.Plugin[k].(bool); !ok || v {
			t.Errorf("bare plugin %q = %v", k, m.Plugin[k])
		}
	}
	if _, has := m.Plugin["description"]; has {
		t.Errorf("a plugin with no description sends one: %s", b)
	}
}

// TestServiceCheckPluginManifestField: the answer says whether the plugin has its own plugin.json (the file is optional), so a screen
// opens it only when it is there. The field is on the wire as "manifest", true or false, for a bare plugin too.
func TestServiceCheckPluginManifestField(t *testing.T) {
	e := pluginEnv(t)
	with := e.checkPlugin(t)
	if with.Plugin == nil || !with.Plugin.Manifest {
		t.Fatalf("a plugin with a manifest: %+v", with.Plugin)
	}
	b, _ := json.Marshal(with)
	if !strings.Contains(string(b), `"manifest":true`) {
		t.Errorf("wire form lacks manifest true: %s", b)
	}
	e2 := pluginEnv(t)
	e2.plugins = map[string]map[string]string{testPluginName: {
		"skills/fmt/SKILL.md": "---\nname: fmt\ndescription: x\n---\nformat\n",
	}}
	without, err := e2.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r", Plugin: testPluginName})
	if err != nil {
		t.Fatal(err)
	}
	if without.Plugin == nil || without.Plugin.Manifest {
		t.Fatalf("a plugin with no manifest: %+v", without.Plugin)
	}
	b, _ = json.Marshal(without)
	if !strings.Contains(string(b), `"manifest":false`) {
		t.Errorf("wire form lacks manifest false: %s", b)
	}
}

func TestServiceCheckPluginTaken(t *testing.T) {
	e := pluginEnv(t)
	e.storePlugin(t, testPluginName)
	if res := e.checkPlugin(t); res.Plugin == nil || !res.Plugin.Taken {
		t.Errorf("plugin = %+v, want taken", res.Plugin)
	}
}

func TestServiceCheckPluginAddressOrRootIsTwoFetches(t *testing.T) {
	e := pluginEnv(t)
	e.mkt = &MarketResult{IsPlugin: true, PluginDir: "plugins/fmt-tools"}
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r/tree/main/plugins/fmt-tools"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != KindPlugin || res.Plugin == nil || res.Plugin.Name != testPluginName {
		t.Fatalf("result = %+v", res)
	}
	if got := e.fetchLog(); !slices.Equal(got, []string{"market", "plugin:"}) {
		t.Errorf("fetches = %v", got)
	}
}

func TestServiceCheckSkillsWantedRunsSkillPath(t *testing.T) {
	e := pluginEnv(t)
	e.mkt = &MarketResult{Name: "acme", Plugins: []MarketPlugin{{Name: testPluginName}}}
	e.skills = map[string]map[string]string{"x": {"SKILL.md": "x\n"}}
	e.paths = map[string]string{"x": "skills/x"}
	// Skills wins, even with a plugin named.
	for _, r := range []CheckRequest{
		{Address: "https://github.com/o/r", Skills: true},
		{Address: "https://github.com/o/r", Skills: true, Plugin: testPluginName},
	} {
		res, err := e.Check(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		if res.Kind != KindSkill || len(res.Skills) != 1 {
			t.Errorf("%+v gave %+v", r, res)
		}
	}
	if got := e.fetchLog(); !slices.Equal(got, []string{"skills", "skills"}) {
		t.Errorf("fetches = %v, want the skill fetch only", got)
	}
}

func TestServiceCheckNoMarketplaceIsSkills(t *testing.T) {
	e := newSvcEnv(t)
	e.skills = threeSkills()
	e.paths = map[string]string{}
	res, err := e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != KindSkill || len(res.Skills) != 3 || res.Plugin != nil || res.Plugins != nil {
		t.Errorf("result = %+v", res)
	}
	if got := e.fetchLog(); !slices.Equal(got, []string{"market", "skills"}) {
		t.Errorf("fetches = %v", got)
	}
	// The skill answer keeps "skills" as the list.
	b, _ := json.Marshal(res)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if l, ok := m["skills"].([]any); !ok || len(l) != 3 {
		t.Errorf("skills in %s", b)
	}
	// A plugin asked for in a repository the market fake does not know is the
	// plugin fetch's own refusal (no skill fallback).
	e.fetches = new([]string)
	_, err = e.Check(context.Background(), CheckRequest{Address: "https://github.com/o/r", Plugin: "nope"})
	if r := refusalOf(t, err); r.Code != "no_plugin" {
		t.Errorf("refusal = %+v", r)
	}
	if got := e.fetchLog(); !slices.Equal(got, []string{"plugin:nope"}) {
		t.Errorf("fetches = %v", got)
	}
}

func TestServiceCheckPluginRefusals(t *testing.T) {
	many := strings.Repeat(`{"type":"command","command":"a"},`, 200) + `{"type":"command","command":"a"}`
	cases := []struct {
		name  string
		setup func(e *svcEnv)
		req   CheckRequest
		code  string
		text  string
	}{
		{"elsewhere", func(e *svcEnv) {
			e.pluginErr = &Refusal{Code: "plugin_elsewhere", Text: PluginElsewhereText}
		}, CheckRequest{Plugin: "x"}, "plugin_elsewhere", PluginElsewhereText},
		{"no plugin", nil, CheckRequest{Plugin: "nope"}, "no_plugin", fmt.Sprintf(NoPluginFormat, "nope")},
		{"fetch failed", func(e *svcEnv) { e.pluginErr = errors.New("git: exit 128 at /home/agent/x") },
			CheckRequest{Plugin: "x"}, "not_found", ""},
		{"marketplace unsafe", func(e *svcEnv) { e.marketErr = refuseUnsafe(reasonPluginJSON) },
			CheckRequest{}, "unsafe_content", fmt.Sprintf(UnsafeFormat, reasonPluginJSON)},
		{"marketplace fetch failed", func(e *svcEnv) { e.marketErr = errors.New("boom") },
			CheckRequest{}, "not_found", ""},
		{"plugin.json unreadable", func(e *svcEnv) {
			e.plugins[testPluginName][".claude-plugin/plugin.json"] = `{"name":`
		}, CheckRequest{Plugin: testPluginName}, "unsafe_content", fmt.Sprintf(UnsafeFormat, reasonPluginJSON)},
		{"header unreadable", func(e *svcEnv) {
			e.plugins[testPluginName]["commands/run.md"] = "---\n  x: y\n---\nx\n"
		}, CheckRequest{Plugin: testPluginName}, "unsafe_content", ""},
		{"too many hooks", func(e *svcEnv) {
			e.plugins[testPluginName]["hooks/hooks.json"] = `{"hooks":{"SessionStart":[{"hooks":[` + many + `]}]}}`
		}, CheckRequest{Plugin: testPluginName}, "too_large", ""},
		{"too many programs", func(e *svcEnv) {
			e.plugins[testPluginName]["monitors/monitors.json"] = "[" + strings.TrimSuffix(strings.Repeat("{},", 201), ",") + "]"
		}, CheckRequest{Plugin: testPluginName}, "too_large", TooManyHooksText},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := pluginEnv(t)
			if c.setup != nil {
				c.setup(e)
			}
			c.req.Address = "https://github.com/o/r"
			_, err := e.Check(context.Background(), c.req)
			r := refusalOf(t, err)
			if r.Code != c.code || (c.text != "" && r.Text != c.text) {
				t.Errorf("refusal = %+v, want %s %q", r, c.code, c.text)
			}
			if strings.Contains(r.Text, "/home") || strings.Contains(r.Text, "exit 128") {
				t.Errorf("raw error text in %q", r.Text)
			}
			e.noLeftovers(t)
			if len(e.checks) != 0 || e.running != 0 {
				t.Errorf("%d checks kept, %d running", len(e.checks), e.running)
			}
			if c.name == "marketplace unsafe" || c.name == "marketplace fetch failed" {
				if got := e.fetchLog(); !slices.Equal(got, []string{"market"}) {
					t.Errorf("fetches = %v: a marketplace failure must not fall back", got)
				}
			}
		})
	}
}

func TestServiceCheckPluginDropRemovesStaging(t *testing.T) {
	e := pluginEnv(t)
	res := e.checkPlugin(t)
	*e.now = fixedNow.Add(16 * time.Minute)
	e.Sweep()
	if _, err := e.Add(context.Background(), res.Check, AddPick{Plugin: testPluginName}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("an expired check: %v", err)
	}
	e.noLeftovers(t)
	// A ninth check drops the oldest with its folder.
	*e.now = fixedNow
	for i := 0; i < 9; i++ {
		*e.now = fixedNow.Add(time.Duration(i) * time.Second)
		e.checkPlugin(t)
	}
	if got := e.stagingNames(t); len(got) != 8 || len(e.checks) != 8 {
		t.Errorf("staging holds %d folders for %d checks, want 8", len(got), len(e.checks))
	}
}

func TestServiceAddPlugin(t *testing.T) {
	e := pluginEnv(t)
	res := e.checkPlugin(t)
	added, err := e.Add(context.Background(), res.Check, AddPick{Plugin: testPluginName}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 {
		t.Fatalf("added = %+v", added)
	}
	got, ok := e.st.Get(KindPlugin, testPluginName)
	if !ok || !reflect.DeepEqual(added[0], got) {
		t.Fatalf("stored %+v (%v), returned %+v", got, ok, added[0])
	}
	if got.Kind != KindPlugin || got.Origin != OriginAdded || got.Description != "Formats things" ||
		got.Source.Type != "git" || got.Source.Repo != "https://github.com/o/r" || got.Source.Path != "plugins/fmt-tools" ||
		got.Source.Follows == nil || *got.Source.Follows != (Follows{Kind: "tag", Name: "v1.2.0"}) ||
		got.Version.Commit != testCommit || got.Version.Tag != "v1.2.0" || got.Version.Inventory == nil ||
		got.Version.Inventory.Plugin == nil || len(got.Version.Inventory.Plugin.Hooks) != 2 {
		t.Errorf("entry = %+v", got)
	}
	if rows := *e.st.rows; len(rows) != 1 || rows[0] != (auditRow{"created", testPluginName, "tester"}) {
		t.Errorf("audit rows = %+v", rows)
	}
	// The files moved into the store; nothing is left staged.
	if b, err := e.File(KindPlugin, testPluginName, "hooks/hooks.json"); err != nil || !strings.Contains(string(b), "echo hi") {
		t.Errorf("file = %q, %v", b, err)
	}
	e.noLeftovers(t)
	if _, err := e.Add(context.Background(), res.Check, AddPick{Plugin: testPluginName}, "u"); !errors.Is(err, ErrCheckExpired) {
		t.Errorf("a second add of the same check: %v", err)
	}
}

func TestServiceAddPluginDescriptionIsCut(t *testing.T) {
	e := pluginEnv(t)
	long := strings.Repeat("é", 150) + "‮" + strings.Repeat("x", 50) // 300+ bytes, a bidi override
	e.plugins[testPluginName][".claude-plugin/plugin.json"] = `{"name":"fmt-tools","description":"` + long + `"}`
	res := e.checkPlugin(t)
	added, err := e.Add(context.Background(), res.Check, AddPick{Plugin: testPluginName}, "u")
	if err != nil {
		t.Fatal(err)
	}
	if d := added[0].Description; len(d) > 200 || len(d) < 190 || strings.ContainsRune(d, '‮') || !strings.HasPrefix(d, "éé") {
		t.Errorf("description = %q (%d bytes)", d, len(d))
	}
}

func TestServiceAddPluginStagedChanged(t *testing.T) {
	for name, change := range map[string]func(dir string) error{
		"a file changed": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "hooks", "hooks.json"), []byte(`{"hooks":{}}`), 0o600)
		},
		"a file added": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "bin-extra"), []byte("x"), 0o600)
		},
		"a file removed": func(dir string) error { return os.Remove(filepath.Join(dir, "scripts", "run.sh")) },
	} {
		t.Run(name, func(t *testing.T) {
			e := pluginEnv(t)
			res := e.checkPlugin(t)
			if err := change(filepath.Join(e.lib, "staging", res.Check, testPluginName)); err != nil {
				t.Fatal(err)
			}
			_, err := e.Add(context.Background(), res.Check, AddPick{Plugin: testPluginName}, "u")
			if !errors.Is(err, ErrCheckExpired) {
				t.Fatalf("err = %v, want expired", err)
			}
			if _, ok := e.st.Get(KindPlugin, testPluginName); ok {
				t.Error("the changed plugin was added")
			}
			e.noLeftovers(t)
			if len(e.checks) != 0 {
				t.Errorf("%d checks kept", len(e.checks))
			}
		})
	}
}

// #453 review I1: Add reads the staged plugin.json name again. A check whose
// copy names another plugin, or the skills plugin, is refused (P14, P12) even
// when its listing is the one shown (a check staged before this rule), and
// nothing is added.
func TestServiceAddPluginManifestNameRechecked(t *testing.T) {
	for manifest, want := range map[string]string{
		`{"name":"other"}`:           unsafeText(reasonPluginMismatch),
		`{"name":"culibox-library"}`: unsafeText(reasonPluginName),
		`{"name":7}`:                 unsafeText(reasonPluginJSON),
		`{"version":"1"}`:            unsafeText(reasonPluginNoName),
		`{"name":""}`:                unsafeText(reasonPluginNoName),
	} {
		t.Run(manifest, func(t *testing.T) {
			e := pluginEnv(t)
			res := e.checkPlugin(t)
			staged := filepath.Join(e.lib, "staging", res.Check, testPluginName)
			if err := os.WriteFile(filepath.Join(staged, ".claude-plugin", "plugin.json"), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			inv, err := BuildPluginInventory(staged)
			if err != nil {
				t.Fatal(err)
			}
			e.mu.Lock()
			e.checks[res.Check].plugin.inv = inv
			e.mu.Unlock()
			_, err = e.Add(context.Background(), res.Check, AddPick{Plugin: testPluginName}, "u")
			if r := refusalOf(t, err); r.Code != "unsafe_content" || r.Text != want {
				t.Fatalf("refusal %q %q, want %q", r.Code, r.Text, want)
			}
			if _, ok := e.st.Get(KindPlugin, testPluginName); ok {
				t.Error("added anyway")
			}
		})
	}
}

func TestServiceAddPluginTaken(t *testing.T) {
	e := pluginEnv(t)
	res := e.checkPlugin(t)
	e.storePlugin(t, testPluginName) // added by someone else meanwhile
	for i := 0; i < 2; i++ {
		_, err := e.Add(context.Background(), res.Check, AddPick{Plugin: testPluginName}, "u")
		if r := refusalOf(t, err); r.Code != "name_taken" || r.Text != fmt.Sprintf(NameTakenFormat, testPluginName) {
			t.Fatalf("refusal = %+v", r)
		}
	}
	// The check stays, so the user can choose again.
	if len(e.checks) != 1 || len(e.stagingNames(t)) != 1 {
		t.Errorf("%d checks, staging %v", len(e.checks), e.stagingNames(t))
	}
}

func TestServiceAddPluginTooMany(t *testing.T) {
	e := pluginEnv(t)
	for i := 0; i < maxPlugins; i++ {
		e.storePlugin(t, fmt.Sprintf("p%02d", i))
	}
	res := e.checkPlugin(t)
	_, err := e.Add(context.Background(), res.Check, AddPick{Plugin: testPluginName}, "u")
	r := refusalOf(t, err)
	if r.Code != "too_many" || r.Text != fmt.Sprintf(TooManyFormat, maxPlugins, "plugins") {
		t.Fatalf("refusal = %+v", r)
	}
	if !strings.Contains(r.Text, "16 added plugins") {
		t.Errorf("text = %q", r.Text)
	}
	if len(e.checks) != 1 {
		t.Error("the check did not stay")
	}
}

func TestServiceAddPluginMustBeTheOneInTheCheck(t *testing.T) {
	e := pluginEnv(t)
	res := e.checkPlugin(t)
	for _, name := range []string{"", "other", "FMT-TOOLS", "../x"} {
		_, err := e.Add(context.Background(), res.Check, AddPick{Plugin: name}, "u")
		if r := refusalOf(t, err); r.Code != "no_plugin" {
			t.Errorf("pick %q: %+v", name, r)
		}
	}
	if _, err := e.Add(context.Background(), res.Check, AddPick{Skills: []string{testPluginName}}, "u"); refusalOf(t, err).Code != "no_plugin" {
		t.Errorf("a skill pick on a plugin check: %v", err)
	}
	if len(e.checks) != 1 {
		t.Error("the check did not stay")
	}
	if _, ok := e.st.Get(KindPlugin, testPluginName); ok {
		t.Error("something was added")
	}
}

func TestServiceStagedFilePlugin(t *testing.T) {
	e := pluginEnv(t)
	res := e.checkPlugin(t)
	b, err := e.StagedFile(context.Background(), res.Check, testPluginName+"/hooks/hooks.json")
	if err != nil || !strings.Contains(string(b), "echo hi") {
		t.Fatalf("StagedFile = %q, %v", b, err)
	}
	for _, rel := range []string{"../x", testPluginName + "/../etc", testPluginName + "/hooks/../hooks/hooks.json", "/etc/passwd",
		testPluginName + "//hooks", testPluginName + "/hooks", testPluginName + "\\hooks.json", ""} {
		if _, err := e.StagedFile(context.Background(), res.Check, rel); !errors.Is(err, ErrBadPath) {
			t.Errorf("StagedFile(%q) = %v, want ErrBadPath", rel, err)
		}
	}
	if _, err := e.StagedFile(context.Background(), res.Check, "other/hooks/hooks.json"); !errors.Is(err, ErrNotFound) {
		t.Errorf("another plugin's name: %v", err)
	}
	// A link planted in the staged folder is refused.
	secret := filepath.Join(t.TempDir(), "s")
	os.WriteFile(secret, []byte("x"), 0o600)
	if err := os.Symlink(secret, filepath.Join(e.lib, "staging", res.Check, testPluginName, "evil")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.StagedFile(context.Background(), res.Check, testPluginName+"/evil"); !errors.Is(err, ErrBadPath) {
		t.Errorf("planted link: %v", err)
	}
}

func TestServiceEntryFilePlugin(t *testing.T) {
	e := pluginEnv(t)
	res := e.checkPlugin(t)
	if _, err := e.Add(context.Background(), res.Check, AddPick{Plugin: testPluginName}, "u"); err != nil {
		t.Fatal(err)
	}
	b, err := e.File(KindPlugin, testPluginName, "skills/fmt/SKILL.md")
	if err != nil || !strings.Contains(string(b), "format") {
		t.Fatalf("File = %q, %v", b, err)
	}
	for _, rel := range []string{"../fmt-tools/x", "/etc/passwd", "skills/../skills/fmt/SKILL.md", "", "skills"} {
		if _, err := e.File(KindPlugin, testPluginName, rel); err == nil {
			t.Errorf("File(%q) succeeded", rel)
		}
	}
	if _, err := e.File(KindPlugin, "missing", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown plugin: %v", err)
	}
	// Still no files for an MCP entry, and the skill of the same name is not the plugin.
	if _, err := e.File(KindSkill, testPluginName, "skills/fmt/SKILL.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the skill kind: %v", err)
	}
	if _, err := e.File(KindMCP, "docs", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an mcp entry: %v", err)
	}
}

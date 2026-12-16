package library

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The daily pass for plugins (Task 11): a plugin entry is checked like a git
// skill, grouped by repository with the skills, its candidate read by the
// plugin folder rule and compared by the plugin comparison.

// pluginPassRepo is a repository for repoA with the skill a, and a marketplace
// that lists the plugin x in plugins/x; tagged v1.0.0.
func (env *passEnv) pluginPassRepo(withSkill bool) *fixture {
	env.t.Helper()
	fx := newFixture(env.t, "main")
	if withSkill {
		fx.write("skills/a/SKILL.md", skillMD("a", "first"), 0o644)
	}
	fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
	fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x","version":"1.0.0"}`, 0o644)
	fx.write("plugins/x/commands/run.md", "---\ndescription: Run\n---\nfirst\n", 0o644)
	fx.commit("one")
	fx.git("tag", "v1.0.0")
	env.repos[repoA] = fx
	return fx
}

// addPlugin adds the plugin name of the repository as the Library's add does:
// the plugin fetch, the plugin inventory, Store.Add.
func (env *passEnv) addPlugin(name string) Entry {
	env.t.Helper()
	found, err := env.f.Plugin(context.Background(), probeAddr(env.t, repoA), name)
	if err != nil {
		env.t.Fatal(err)
	}
	defer os.RemoveAll(found.Dir)
	dir := filepath.Join(found.Dir, name)
	inv, err := BuildPluginInventory(dir)
	if err != nil {
		env.t.Fatal(err)
	}
	f := found.Follows
	e := Entry{Name: name, Kind: KindPlugin, Source: Source{Type: "git", Repo: found.Repo, Path: found.Skills[0].Path, Follows: &f},
		Version: Version{Commit: found.Commit, Tag: found.Tag, Inventory: &inv}}
	if err := env.ts.Add(e, dir, "web"); err != nil {
		env.t.Fatal(err)
	}
	env.rec.mu.Lock()
	env.rec.calls = nil
	env.rec.mu.Unlock()
	got, _ := env.ts.Get(KindPlugin, name)
	return got
}

func (env *passEnv) pluginEntry(name string) Entry {
	env.t.Helper()
	e, ok := env.ts.Get(KindPlugin, name)
	if !ok {
		env.t.Fatalf("plugin %s is not in the store", name)
	}
	return e
}

func (env *passEnv) wantPluginState(name, want string) State {
	env.t.Helper()
	e := env.pluginEntry(name)
	st := StateOf(e, true, env.clock, DefaultUpdateWait)
	if st.State != want {
		env.t.Fatalf("plugin %s: state = %+v (update %+v), want %s", name, st, e.Update, want)
	}
	return st
}

// tagPlugin commits changes to the plugin x (and any extra files) and tags it.
func tagPlugin(fx *fixture, tag string, files map[string]string) string {
	for p, c := range files {
		fx.write(p, c, 0o644)
	}
	c := fx.commit(tag)
	fx.git("tag", tag)
	return c
}

func (env *passEnv) offerPlugin(fx *fixture, tag string, files map[string]string) {
	env.t.Helper()
	tagPlugin(fx, tag, files)
	env.day(0)
	env.pass()
	env.day(14)
	env.pass()
}

func TestPassChecksPlugins(t *testing.T) {
	env := newPassEnv(t)
	fx := env.pluginPassRepo(true)
	env.add(repoA)
	env.addPlugin("x")
	c2 := tagPlugin(fx, "v1.1.0", map[string]string{
		"skills/a/SKILL.md":                    skillMD("a", "two"),
		"plugins/x/commands/run.md":            "---\ndescription: Run\n---\nsecond\n",
		"plugins/x/.claude-plugin/plugin.json": `{"name":"x","version":"1.1.0"}`,
	})

	env.day(0)
	env.pass()
	if st := env.wantPluginState("x", "waiting"); st.To == nil || st.To.Commit != c2 {
		t.Fatalf("plugin x on day 0: %+v", st)
	}
	env.wantState("a", "waiting")
	// The skill and the plugin of one repository share the probe and the listing.
	if env.listings() != 1 || env.probeCount() != 1 {
		t.Fatalf("%d listings and %d probes, want 1 and 1", env.listings(), env.probeCount())
	}
	env.day(14)
	env.pass()
	st := env.wantPluginState("x", "offer")
	if st.To.Commit != c2 || st.To.Tag != "v1.1.0" || st.Review {
		t.Fatalf("plugin x on day 14: %+v", st)
	}
	env.wantState("a", "offer")
	dir, err := env.ts.VersionDir(KindPlugin, "x", c2)
	if err != nil {
		t.Fatalf("the candidate is not stored: %v", err)
	}
	if got := readText(t, filepath.Join(dir, "commands", "run.md")); got != "---\ndescription: Run\n---\nsecond\n" {
		t.Fatalf("stored command = %q", got)
	}
	e := env.pluginEntry("x")
	if r := e.Update.Ready; r == nil || r.Commit != c2 || r.Inventory == nil || r.Inventory.Plugin == nil {
		t.Fatalf("Ready = %+v", r)
	}
	env.wantNoTmp()
	// A pass never switches: the plugin in use is the one added.
	if e.Version.Tag != "v1.0.0" {
		t.Fatalf("the pass switched the plugin: %+v", e.Version)
	}
}

func TestPassPluginNewPowerNeedsReview(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"a hook":    {"plugins/x/hooks/hooks.json": hookOne},
		"a script":  {"plugins/x/tools/run.sh": "#!/bin/sh\n"},
		"an MCP":    {"plugins/x/.mcp.json": `{"s":{"type":"http","url":"https://mcp.example.com/m"}}`},
		"an LSP":    {"plugins/x/.lsp.json": `{"go":{"command":"gopls"}}`},
		"a program": {"plugins/x/bin/tool": "text\n"},
		"a setting": {"plugins/x/.claude-plugin/plugin.json": `{"name":"x","version":"1.1.0","settings":{"env":{"A":"b"}}}`},
		"tools":     {"plugins/x/commands/run.md": "---\ndescription: Run\nallowed-tools: Bash(*)\n---\nfirst\n"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newPassEnv(t)
			fx := env.pluginPassRepo(false)
			env.addPlugin("x")
			env.offerPlugin(fx, "v1.1.0", files)
			if st := env.wantPluginState("x", "offer"); !st.Review {
				t.Fatalf("an update with %s is offered without a review", name)
			}
		})
	}
	t.Run("text only", func(t *testing.T) {
		env := newPassEnv(t)
		fx := env.pluginPassRepo(false)
		env.addPlugin("x")
		env.offerPlugin(fx, "v1.1.0", map[string]string{"plugins/x/README.md": "words\n"})
		if st := env.wantPluginState("x", "offer"); st.Review {
			t.Fatal("a text-only plugin update asks for a review")
		}
	})
}

func TestPassPluginBlockedReason(t *testing.T) {
	cases := map[string]struct {
		change func(fx *fixture)
		key    string
		words  string
	}{
		"moved": {func(fx *fixture) {
			fx.git("mv", "plugins/x", "plugins/x2")
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x2"}`), 0o644)
		}, RefusalPluginMoved, PluginMovedWords},
		"renamed": {func(fx *fixture) {
			fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"other"}`, 0o644)
		}, RefusalPluginRenamed, PluginRenamedWords},
		"elsewhere": {func(fx *fixture) {
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":{"source":"github","repo":"o/far"}}`), 0o644)
		}, RefusalPluginElsewhere, PluginElsewhereWords},
		"parts": {func(fx *fixture) {
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x","strict":false}`), 0o644)
		}, "plugin_parts", PluginPartsWords},
		"a symlink": {func(fx *fixture) { fx.symlink("plugins/x/link", "/etc/passwd") }, "symlink", reasonSymlink},
		"a hooks file that cannot be read": {func(fx *fixture) {
			fx.write("plugins/x/hooks/hooks.json", `{"hooks":[]}`, 0o644)
		}, "plugin_hooks", PluginHooksWords},
		"plugin.json that cannot be read": {func(fx *fixture) {
			fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x","name":"x"}`, 0o644)
		}, "plugin_json", PluginJSONWords},
		"a command header the comparison cannot read": {func(fx *fixture) {
			fx.write("plugins/x/commands/run.md", "---\ndescription: Run\nallowed-tools:\n  - a\n# gap\n  - b\n---\nfirst\n", 0o644)
		}, "plugin_header", PluginHeaderWords},
		"unlisted with no manifest": {func(fx *fixture) {
			fx.git("rm", "-q", "plugins/x/.claude-plugin/plugin.json")
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"y","source":"./plugins/y"}`), 0o644)
		}, "plugin_unlisted", PluginUnlistedWords},
		"a folder of another case": {func(fx *fixture) {
			fx.write("plugins/x/Hooks/a.md", "x\n", 0o644)
		}, "plugin_case", PluginCaseWords},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			env := newPassEnv(t)
			fx := env.pluginPassRepo(false)
			env.addPlugin("x")
			c.change(fx)
			c2 := fx.commit("two")
			_ = c2
			fx.git("tag", "v1.1.0")
			env.day(0)
			env.pass()
			env.day(14)
			env.pass()
			st := env.wantPluginState("x", "blocked")
			if st.Reason != c.key || BlockedWords(st.Reason) != c.words {
				t.Fatalf("reason = %q (%q), want %q (%q)", st.Reason, BlockedWords(st.Reason), c.key, c.words)
			}
			env.wantNoTmp()
			n := env.fetches()
			env.day(15)
			env.pass()
			if env.fetches() != n {
				t.Fatal("a blocked plugin candidate was fetched again")
			}
		})
	}
}

// A plugin and a skill pinned at one commit of one repository are two fetches
// (each is read by its own rule), one listing.
func TestPassPluginAndSkillAreSeparateFetches(t *testing.T) {
	env := newPassEnv(t)
	fx := env.pluginPassRepo(true)
	env.add(repoA)
	env.addPlugin("x")
	tagPlugin(fx, "v1.1.0", map[string]string{"skills/a/SKILL.md": skillMD("a", "two"), "plugins/x/README.md": "n\n"})
	env.day(0)
	env.pass()
	env.day(14)
	env.pass()
	if env.fetches() != 2 {
		t.Fatalf("%d fetches, want 2", env.fetches())
	}
	env.wantState("a", "offer")
	env.wantPluginState("x", "offer")
}

func TestBlockedWordsOfPluginReasons(t *testing.T) {
	for r, key := range map[string]string{
		reasonMarketParts: "plugin_parts", reasonPluginName: "plugin_name", reasonPluginSource: "plugin_source",
		reasonPluginJSON: "plugin_json", reasonPluginPath: "plugin_path", reasonPluginHooks: "plugin_hooks", reasonPluginCase: "plugin_case",
		reasonPluginNoName: "plugin_no_name",
	} {
		if got := blockedKeyOf(refuseUnsafe(r)); got != key || BlockedWords(got) != r {
			t.Errorf("%q -> %q (%q), want %q", r, got, BlockedWords(got), key)
		}
	}
	for code, want := range map[string]string{RefusalPluginMoved: PluginMovedWords, RefusalPluginRenamed: PluginRenamedWords, RefusalPluginElsewhere: PluginElsewhereWords, RefusalPluginUnlisted: PluginUnlistedWords} {
		if got := BlockedWords(blockedKeyOf(&Refusal{Code: code})); got != want {
			t.Errorf("%s -> %q", code, got)
		}
	}
}

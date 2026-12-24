package bundle

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func claudeLayout(t *testing.T) Layout {
	t.Helper()
	l, ok := LayoutFor("claude")
	if !ok {
		t.Fatal("no claude layout")
	}
	return l
}

// On Host the flag names the one skills plugin, never the folder it is in: the
// agent watches a folder of plugins and runs the hooks of one dropped in it (#485).
func TestHostSkillsFlagNamesOnePlugin(t *testing.T) {
	l := claudeLayout(t)
	if !l.TakesHostLibrarySkills() {
		t.Fatal("claude takes no Library skills on Host")
	}
	dir := "/state/library-host-sessions/p-1/plugins/culibox-library"
	if got := l.LibrarySkillsHostFlags(dir); !slices.Equal(got, []string{"--plugin-dir", dir}) {
		t.Fatalf("flags = %q", got)
	}
	if got := l.LibrarySkillCall("pdf"); got != "/culibox-library:pdf" {
		t.Fatalf("call = %q", got)
	}
}

func TestAgentWithoutHostSkillsTakesNone(t *testing.T) {
	if (Layout{}).TakesHostLibrarySkills() || (Layout{}).LibrarySkillCall("x") != "" {
		t.Fatal("an empty layout takes skills on Host")
	}
	l := claudeLayout(t)
	l.LibrarySkillsHostFlags = nil
	if l.TakesHostLibrarySkills() {
		t.Fatal("no Host flag, and it takes skills on Host")
	}
	l = claudeLayout(t)
	l.LibraryHostRefuses = nil // nothing says what may not load: nothing loads
	if l.TakesHostLibrarySkills() {
		t.Fatal("no list of what is refused, and it takes skills on Host")
	}
}

func TestHostRefusesInlineCommands(t *testing.T) {
	r := claudeLayout(t).LibraryHostRefuses
	if !slices.Equal(r.HeaderKeys, []string{"hooks", "allowed-tools"}) {
		t.Fatalf("header keys = %q", r.HeaderKeys)
	}
	for _, s := range []string{
		"Status: !`git status`\n",
		"!`x`",
		"(!`x`)",
		"é!`x`",
		"!`two\nlines`",
		"```!\ngit status\n```\n",
		"  ``` !\nx\n```\n",
		"~~~!\nx\n~~~\n",
		"> ```!\n> x\n> ```\n",
		"````!bash\nx\n````\n",
		"Now: !`x #\nmore\n", // the arguments of the call end up behind it
		"wow !`",
		"!`$ARGUMENTS`",
	} {
		if r.Inline([]byte(s), nil) != "an inline command" {
			t.Errorf("%q is let through", s)
		}
	}
	// The agent fills its placeholders in before it looks for a command (measured
	// on 2.1.300 and 2.1.330; the pinned version breaks such a marker itself).
	for _, s := range []string{
		// Filled in with nothing, the marker is there: before, inside, between.
		"$ARGUMENTS!`x`", "!$ARGUMENTS`x`", "!$ARGUMENTS[0]`x`", "!$0`x`", "!$12`x`", "!$what`x`", "!$a-b`x`", "!$what$0$ARGUMENTS`x`",
		"!${CLAUDE_EFFORT}`x`", "Now: ${CLAUDE_SKILL_DIR}`x`", "!${user_config.a}`x`", "!\uFFFE`x`", "!\uFFFF`x`",
		"!$0`$ARGUMENTS`", "!$what`x", "awk '!$0'", "Do $0${CLAUDE_EFFORT}0! x $0",
		"```$ARGUMENTS!\nx\n```\n", "```$what!\nx\n```\n", "```$0 !\nx\n```\n", "``$what`!\nx\n```\n", "`$what``!\nx\n```\n",
		"`$0`$what`$ARGUMENTS!bash\nx\n```\n",
		// A placeholder that is there only once another one is gone.
		"!$$ARGUMENTS[0]1`x`", "!$$whatARGUMENTS`x`", "```$$what-n!\nx\n```\n",
		// The value can be the marker's "!".
		"$ARGUMENTS`x`", "$0`x`", "Now: $what`x`\n", "`a` and $0`x` or `b`", "`a $0`x`", "``a $0`x``", "text\n$what`two\nlines`\n",
		"```$ARGUMENTS\nx\n```\n", "``` $0\nx\n```\n", "```bash $what\nx\n```\n", "> ```$0\r\n> x\r\n> ```\r\n", "```$0 x```",
		// The value can be the backticks.
		"Do $ARGUMENTS!\nx\n```\n", "Do ``$ARGUMENTS! x ```", "Do $0! x $0", "Say $0! Then $what `x`.\n",
		// Older versions fill the names in one after the other, so what one leaves of a
		// longer name can join the text before it to another (measured on 2.1.150 and 2.1.220).
		"!$q$aaaaaa-bz`x`", "```$q$aaaaaa-bz!\nx\n```\n", "``$q$aaaaaa-bz`!\nx\n```\n", "$q$aaaaaa-bz`x`", "$q$aaaaaa-bz!`x`",
		"```$q$aaaaaa-bz\nx\n```\n", "$0$what0!`x`", "!$ARGU$whatMENTS`x`", "!$$what0`x`",
		// What only looks like a placeholder does not take a marker with it.
		"${ !$ARGUMENTS`x` }", "${a !$0`x`}",
		strings.Repeat("$", 40) + strings.Repeat("ARGUMENTS", 40), // it never settles: refused, not followed
	} {
		if r.Inline([]byte(s), []string{"what", "a-b", "n", "aaaaaa", "aaaaaa-b", "q-bz"}) != "a placeholder that can complete an inline command" {
			t.Errorf("%q is let through", s)
		}
	}
	for _, s := range []string{
		"", "Run `git status` first!\n", "Stop! Then `x`.\n", "```sh\n! true\n```\n", "```\n!x\n```\n", "a ! b `c`",
		// Placeholders in ordinary text.
		"Review $ARGUMENTS now!\n", "Look at `gh pr view $ARGUMENTS` and `gh pr diff $0`, then `$what`.\n", "Say $0. Then $what `x`!\n",
		"```sh\ngh pr view $ARGUMENTS\necho \"${what}\" `date $0`\n```\nThen $0.\n", "Run ${CLAUDE_SKILL_DIR}/scripts/a.sh $0\n", "```gh pr view $0```\n",
		// The agent wants no letter, digit or "_" right before the "!" (measured on five
		// versions from 2.1.150 to 2.1.354).
		"Use `println!` and then `dbg!(x)`.\n", "Call `save!`.\n", "wow!`x` $0\n", "`vec!` takes $0\n",
		// Not a placeholder: no such name in the header.
		"if (!$user) { x(); }\n", "$HOME`x`", "!$other `x`", "costs $5.", "const s = `a\n${cols}`;\n", "`a!${x}`",
	} {
		if r.Inline([]byte(s), []string{"what", "a-b", "n", "aaaaaa", "aaaaaa-b", "q-bz"}) != "" {
			t.Errorf("%q is refused", s)
		}
	}
}

func TestLibrarySkillsOff(t *testing.T) {
	l := claudeLayout(t)
	const off, on = `{"enabledPlugins": {"culibox-library@inline": false}}`, `{"enabledPlugins": {"culibox-library@inline": true}}`
	const user, project, local = "your settings.json", "this folder's .claude/settings.json", "this folder's .claude/settings.local.json"
	const flag, safeEnv = "this project's arguments (--settings)", "the environment (CLAUDE_CODE_SAFE_MODE)"
	safe := func(v string) string { return `{"env": {"CLAUDE_CODE_SAFE_MODE": "` + v + `"}}` }
	for _, c := range []struct {
		name                 string
		user, project, local string
		args                 []string
		env                  string
		where                string
	}{
		{name: "nothing said"},
		{name: "other plugin off", user: `{"enabledPlugins": {"x@inline": false}}`},
		{name: "user", user: off, where: user},
		{name: "project", project: off, where: project},
		{name: "local", local: off, where: local},
		{name: "the nearer file wins", user: off, project: on},
		{name: "local over project", user: on, project: off, local: on},
		{name: "local off over project on", project: on, local: off, where: local},
		{name: "not JSON", user: `{"enabledPlugins": {"culibox-library@inline": false}`},
		{name: "odd shapes", user: `{"enabledPlugins": ["culibox-library@inline"]}`, project: `[]`, local: `{"enabledPlugins": {"culibox-library@inline": "false"}}`},
		{name: "safe mode", args: []string{"-v", "--safe-mode"}, where: "this project's arguments (--safe-mode)"},
		{name: "no slash commands", args: []string{"--disable-slash-commands"}, where: "this project's arguments (--disable-slash-commands)"},
		{name: "the options end there", args: []string{"--", "hi"}, where: "this project's arguments (--)"},
		// The agent's own order, measured on 2.1.354: only the last --settings counts, and it is nearer than any file.
		{name: "--settings", args: []string{"--settings", off}, where: flag},
		{name: "--settings=", args: []string{"--settings=" + off}, where: flag},
		{name: "--settings, blanks first", args: []string{"--settings", "  " + off}, where: flag},
		{name: "--settings, a file from the folder", args: []string{"--settings", ".claude/off.json"}, where: flag},
		{name: "--settings twice, on last", args: []string{"--settings", off, "--settings", on}},
		{name: "--settings twice, off last", args: []string{"--settings", on, "--settings", off}, where: flag},
		{name: "--settings twice, the last says nothing", args: []string{"--settings", off, "--settings", "{}"}},
		{name: "--settings on over a local off", local: off, args: []string{"--settings", on}},
		{name: "--settings with no value", args: []string{"--settings"}},
		{name: "sources without the user's", user: off, args: []string{"--setting-sources", "project"}},
		{name: "sources without the folder's", project: off, local: off, args: []string{"--setting-sources=user"}},
		{name: "sources with the folder's", project: off, args: []string{"--setting-sources", "user, project"}, where: project},
		{name: "no sources", user: off, project: off, local: off, args: []string{"--setting-sources", ""}},
		{name: "sources twice, the last counts", project: off, args: []string{"--setting-sources", "project", "--setting-sources", "user"}},
		{name: "sources do not hold --settings", args: []string{"--setting-sources", "user", "--settings", off}, where: flag},
		{name: "safe mode in the env", env: "1", where: safeEnv},
		{name: "safe mode in the env, in words", env: " Yes ", where: safeEnv},
		{name: "safe mode off in the env", env: "0"},
		{name: "safe mode in the user's settings", user: safe("1"), where: user},
		{name: "safe mode in the user's settings, not a string", user: `{"env": {"CLAUDE_CODE_SAFE_MODE": true}}`, where: user},
		{name: "the user's settings over the env", env: "1", user: safe("0")},
		{name: "safe mode in the folder's settings is not read", project: safe("1"), local: safe("1")},
		{name: "safe mode in --settings", args: []string{"--settings", safe("on")}, where: flag},
		{name: "--settings over the user's", user: safe("1"), args: []string{"--settings", safe("0")}},
		{name: "safe mode in a source left out", user: safe("1"), args: []string{"--setting-sources", "project"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, cwd := t.TempDir(), t.TempDir()
			for p, body := range map[string]string{
				filepath.Join(cfg, "settings.json"):                  c.user,
				filepath.Join(cwd, ".claude", "settings.json"):       c.project,
				filepath.Join(cwd, ".claude", "settings.local.json"): c.local,
				filepath.Join(cwd, ".claude", "off.json"):            off,
			} {
				if body == "" {
					continue
				}
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			env := func(n string) string {
				if n == "CLAUDE_CODE_SAFE_MODE" {
					return c.env
				}
				return ""
			}
			if where, off := l.LibrarySkillsOff(HostRun{ConfigDir: cfg, Cwd: cwd, Args: c.args, Env: env}); where != c.where || off != (c.where != "") {
				t.Fatalf("off = %q, %v, want %q", where, off, c.where)
			}
		})
	}
	if where, off := l.LibrarySkillsOff(HostRun{}); off {
		t.Fatalf("no folder known, and off: %q", where)
	}
}

// A settings file that is not a plain file is not read, so it cannot hold a start.
func TestLibrarySkillsOffSkipsAPipe(t *testing.T) {
	cfg := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(cfg, "settings.json"), 0o600); err != nil {
		t.Skip(err)
	}
	if where, off := claudeLayout(t).LibrarySkillsOff(HostRun{ConfigDir: cfg}); off {
		t.Fatalf("off: %q", where)
	}
}

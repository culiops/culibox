package bundle

import (
	"os"
	"path/filepath"
	"slices"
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
		"a!`x`",
		"!`two\nlines`",
		"```!\ngit status\n```\n",
		"  ``` !\nx\n```\n",
		"~~~!\nx\n~~~\n",
		"> ```!\n> x\n> ```\n",
		"````!bash\nx\n````\n",
	} {
		if !r.Inline([]byte(s)) {
			t.Errorf("%q is let through", s)
		}
	}
	for _, s := range []string{
		"", "Run `git status` first!\n", "Stop! Then `x`.\n", "```sh\n! true\n```\n", "```\n!x\n```\n", "wow!`", "a ! b `c`",
	} {
		if r.Inline([]byte(s)) {
			t.Errorf("%q is refused", s)
		}
	}
}

func TestLibrarySkillsOff(t *testing.T) {
	l := claudeLayout(t)
	const off, on = `{"enabledPlugins": {"culibox-library@inline": false}}`, `{"enabledPlugins": {"culibox-library@inline": true}}`
	const user, project, local = "your settings.json", "this folder's .claude/settings.json", "this folder's .claude/settings.local.json"
	for _, c := range []struct {
		name                 string
		user, project, local string
		args                 []string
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
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, cwd := t.TempDir(), t.TempDir()
			for p, body := range map[string]string{
				filepath.Join(cfg, "settings.json"):                  c.user,
				filepath.Join(cwd, ".claude", "settings.json"):       c.project,
				filepath.Join(cwd, ".claude", "settings.local.json"): c.local,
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
			if where, off := l.LibrarySkillsOff(cfg, cwd, c.args); where != c.where || off != (c.where != "") {
				t.Fatalf("off = %q, %v, want %q", where, off, c.where)
			}
		})
	}
	if where, off := l.LibrarySkillsOff("", "", nil); off {
		t.Fatalf("no folder known, and off: %q", where)
	}
}

// A settings file that is not a plain file is not read, so it cannot hold a start.
func TestLibrarySkillsOffSkipsAPipe(t *testing.T) {
	cfg := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(cfg, "settings.json"), 0o600); err != nil {
		t.Skip(err)
	}
	if where, off := claudeLayout(t).LibrarySkillsOff(cfg, "", nil); off {
		t.Fatalf("off: %q", where)
	}
}

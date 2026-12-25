package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
)

// put writes a file and the folders it is in.
func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func noManagedSettings(t *testing.T) string {
	t.Helper()
	was := claudeManagedDir
	claudeManagedDir = t.TempDir()
	t.Cleanup(func() { claudeManagedDir = was })
	return claudeManagedDir
}

// What `auth status` says of each way to sign in, measured on Claude Code 2.1.354.
func TestSignInSaysWhenItIsNotTheLogin(t *testing.T) {
	l, accts, say := asideLauncher(t, nil)
	noManagedSettings(t)
	for name, tc := range map[string]struct{ answer, want string }{
		"the claude.ai login":  {expiredLogin, ""},
		"the Console login":    {`{"loggedIn": true, "authMethod": "api_key", "apiProvider": "firstParty", "apiKeySource": "/login managed key"}`, ""},
		"no login":             {`{"loggedIn": false, "authMethod": "none", "apiProvider": "firstParty"}`, ""},
		"an API key":           {`{"loggedIn": true, "authMethod": "api_key", "apiProvider": "firstParty", "apiKeySource": "ANTHROPIC_API_KEY"}`, OtherKey},
		"a key helper":         {`{"loggedIn": true, "authMethod": "api_key_helper", "apiProvider": "firstParty", "apiKeySource": "apiKeyHelper"}`, OtherHelper},
		"a token":              {`{"loggedIn": true, "authMethod": "oauth_token", "apiProvider": "firstParty"}`, OtherToken},
		"another provider":     {`{"loggedIn": true, "authMethod": "third_party", "apiProvider": "bedrock"}`, OtherProvider},
		"a login through it":   {`{"loggedIn": true, "authMethod": "claude.ai", "apiProvider": "gateway"}`, OtherProvider},
		"a way not known here": {`{"loggedIn": true, "authMethod": "passkey"}`, OtherUnknown},
		"no word about it":     {`{"loggedIn": true}`, OtherUnknown},
	} {
		say(tc.answer)
		in := l.SignIn(SpawnSpec{Agent: "c", Cwd: t.TempDir()})
		if in.Other.Kind != tc.want {
			t.Errorf("%s: %+v, want kind %q", name, in, tc.want)
		}
		if err := l.SetLoginAside(in); tc.want != "" && !errors.Is(err, ErrOtherSignIn) || len(accts.now()) > 0 && tc.want != "" {
			t.Errorf("%s: set aside: %v, marks %v", name, err, accts.now())
		}
		accts.marks = nil
	}
}

// Every place a session's settings come from (measured: the token was sent to the
// address each of them names), and what each says. `auth status` does not tell.
func TestSignInReadsTheSettings(t *testing.T) {
	const address = `{"env": {"ANTHROPIC_BASE_URL": "https://elsewhere.example"}}`
	l, _, _ := asideLauncher(t, func(c *config.AgentConfig) { c.Base = config.BaseInherit })
	home, managed := os.Getenv("HOME"), noManagedSettings(t)
	user := filepath.Join(home, ".claude", "settings.json")
	for name, tc := range map[string]struct {
		file, body string // file: in the session's folder unless absolute
		args       []string
		want       OtherSignIn
	}{
		"nothing":             {"", "", nil, OtherSignIn{}},
		"the user's":          {user, address, nil, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "~/.claude/settings.json"}},
		"the folder's":        {".claude/settings.json", address, nil, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "this folder's .claude/settings.json"}},
		"the folder's, local": {".claude/settings.local.json", address, nil, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "this folder's .claude/settings.local.json"}},
		"the state file":      {filepath.Join(home, ".claude.json"), address, nil, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "~/.claude.json"}},
		"the managed":         {filepath.Join(managed, "managed-settings.json"), address, nil, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "the managed settings"}},
		"a managed drop-in":   {filepath.Join(managed, "managed-settings.d", "a.json"), address, nil, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "the managed settings"}},
		"an argument":         {"", "", []string{"--settings", address}, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "this project's arguments (--settings)"}},
		"an argument's file":  {"s.json", address, []string{"--settings=s.json"}, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "this project's arguments (--settings)"}},
		"an API key":          {user, `{"env": {"ANTHROPIC_BASE_URL": "x", "ANTHROPIC_API_KEY": "secret"}}`, nil, OtherSignIn{OtherKey, "ANTHROPIC_API_KEY", "~/.claude/settings.json"}},
		"a key helper":        {user, `{"apiKeyHelper": "secret"}`, nil, OtherSignIn{OtherHelper, "apiKeyHelper", "~/.claude/settings.json"}},
		"a token":             {user, `{"env": {"ANTHROPIC_AUTH_TOKEN": "secret"}}`, nil, OtherSignIn{OtherToken, "ANTHROPIC_AUTH_TOKEN", "~/.claude/settings.json"}},
		"a provider":          {user, `{"env": {"CLAUDE_CODE_USE_BEDROCK": 1}}`, nil, OtherSignIn{OtherProvider, "CLAUDE_CODE_USE_BEDROCK", "~/.claude/settings.json"}},
		"a headers helper":    {user, `{"customHeadersHelper": "secret"}`, nil, OtherSignIn{OtherRoute, "customHeadersHelper", "~/.claude/settings.json"}},
		"a gateway's login":   {user, `{"forceLoginGatewayUrl": "secret"}`, nil, OtherSignIn{OtherRoute, "forceLoginGatewayUrl", "~/.claude/settings.json"}},
		"a gateway's sign-in": {user, `{"inferenceIdpOidc": {"issuer": "secret"}}`, nil, OtherSignIn{OtherRoute, "inferenceIdpOidc", "~/.claude/settings.json"}},
		"with a byte mark":    {user, "\xef\xbb\xbf" + address, nil, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "~/.claude/settings.json"}},
		"an odd name":         {user, `{"env": {"ANTHROPIC_<b>": "x"}}`, nil, OtherSignIn{OtherRoute, "a variable", "~/.claude/settings.json"}},
		// Not a file that says nothing: what Go cannot read, Claude can (measured: UTF-16,
		// and more levels than Go takes).
		"not valid":                {user, "// a comment\n" + address, nil, OtherSignIn{OtherUnknown, "", "~/.claude/settings.json"}},
		"UTF-16":                   {user, utf16Text(address), nil, OtherSignIn{OtherUnknown, "", "~/.claude/settings.json"}},
		"very deep":                {user, `{"x": ` + strings.Repeat("[", 10001) + strings.Repeat("]", 10001) + `, ` + address[1:], nil, OtherSignIn{OtherUnknown, "", "~/.claude/settings.json"}},
		"a twin of env":            {user, address[:len(address)-1] + `, "ENV": null, "Env": {"ANTHROPIC_BASE_URL": ""}}`, nil, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "~/.claude/settings.json"}},
		"a twin of the key helper": {user, `{"apiKeyHelper": "x", "APIKEYHELPER": null}`, nil, OtherSignIn{OtherHelper, "apiKeyHelper", "~/.claude/settings.json"}},
		"env has another shape":    {user, `{"env": [1], "apiKeyHelper": "x"}`, nil, OtherSignIn{OtherHelper, "apiKeyHelper", "~/.claude/settings.json"}},
		"after a value like --":    {"", "", []string{"--append-system-prompt", "--", "--settings", address}, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "this project's arguments (--settings)"}},
		"a new worktree":           {"", "", []string{"--worktree"}, OtherSignIn{OtherUnknown, "", "this project's arguments (--worktree)"}},
		"a named one":              {"", "", []string{"--worktree=fix"}, OtherSignIn{OtherUnknown, "", "this project's arguments (--worktree)"}},
		"one by its letter":        {"", "", []string{"-w", "fix"}, OtherSignIn{OtherUnknown, "", "this project's arguments (--worktree)"}},
		"one among letters":        {"", "", []string{"-cw"}, OtherSignIn{OtherUnknown, "", "this project's arguments (--worktree)"}},
		"too large to read":        {user, `{"x": "` + strings.Repeat("a", claudeSettingsMax) + `"}`, nil, OtherSignIn{OtherUnknown, "", "~/.claude/settings.json"}},
		// None of these changes who Claude signs in as, or where.
		"empty":                    {user, `{"env": {"ANTHROPIC_BASE_URL": "", "ANTHROPIC_API_KEY": null}, "apiKeyHelper": ""}`, nil, OtherSignIn{}},
		"those keys without one":   {user, `{"customHeadersHelper": "", "forceLoginGatewayUrl": null, "inferenceIdpOidc": null}`, nil, OtherSignIn{}},
		"a model and switches":     {user, `{"env": {"ANTHROPIC_MODEL": "m", "CLAUDE_CODE_USE_POWERSHELL_TOOL": "1", "CLAUDE_CODE_ATTRIBUTION_HEADER": "0", "HTTPS_PROXY": "http://p"}}`, nil, OtherSignIn{}},
		"an empty file":            {user, " \n", nil, OtherSignIn{}},
		"providers switched off":   {user, `{"env": {"CLAUDE_CODE_USE_BEDROCK": "0", "CLAUDE_CODE_USE_VERTEX": false, "CLAUDE_CODE_USE_FOUNDRY": " No "}}`, nil, OtherSignIn{}},
		"how long a key lasts":     {user, `{"env": {"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": "60000"}}`, nil, OtherSignIn{}},
		"a folder above":           {"../.claude/settings.json", address, nil, OtherSignIn{}},
		"no file after --settings": {"", "", []string{"--settings"}, OtherSignIn{}},
	} {
		t.Run(name, func(t *testing.T) {
			cwd := filepath.Join(t.TempDir(), "p")
			if tc.file != "" {
				if !filepath.IsAbs(tc.file) {
					tc.file = filepath.Join(cwd, tc.file)
				}
				put(t, tc.file, tc.body)
				defer os.Remove(tc.file)
			}
			a := l.agents["c"]
			a.Args = tc.args
			l.agents["c"] = a
			in := l.SignIn(SpawnSpec{Agent: "c", Cwd: cwd})
			if in.Other != tc.want || in.Login != HostLoginUsable {
				t.Fatalf("%+v, want %+v", in, tc.want)
			}
			if b, _ := json.Marshal(in); strings.Contains(string(b), "secret") {
				t.Fatalf("a value got out: %s", b)
			}
		})
	}
}

// Settings can be a link to nothing, to /dev/null or to a pipe a password manager
// fills. What the pipe says to the agent is not known here.
func TestSignInWithSettingsThatAreNoFile(t *testing.T) {
	l, _, _ := asideLauncher(t, func(c *config.AgentConfig) { c.Base = config.BaseInherit })
	noManagedSettings(t)
	user := filepath.Join(os.Getenv("HOME"), ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		make func() error
		want OtherSignIn
	}{
		"a link to nothing":   {func() error { return os.Symlink("/nowhere", user) }, OtherSignIn{}},
		"a link to itself":    {func() error { return os.Symlink(user, user) }, OtherSignIn{}},
		"not ours to read":    {func() error { return os.WriteFile(user, []byte(`{"apiKeyHelper": "x"}`), 0) }, OtherSignIn{}}, // nor the agent's
		"a terminal":          {func() error { return os.Symlink("/dev/ptmx", user) }, OtherSignIn{Kind: OtherUnknown, Where: "~/.claude/settings.json"}},
		"an endless file":     {func() error { return os.Symlink("/dev/zero", user) }, OtherSignIn{Kind: OtherUnknown, Where: "~/.claude/settings.json"}},
		"a link to /dev/null": {func() error { return os.Symlink("/dev/null", user) }, OtherSignIn{}},
		"a folder":            {func() error { return os.Mkdir(user, 0o755) }, OtherSignIn{}},
		"a pipe":              {func() error { return syscall.Mkfifo(user, 0o600) }, OtherSignIn{Kind: OtherUnknown, Where: "~/.claude/settings.json"}},
	} {
		if name == "not ours to read" && os.Geteuid() == 0 {
			continue // root reads any file
		}
		if err := tc.make(); err != nil {
			t.Fatal(err)
		}
		if in := l.SignIn(SpawnSpec{Agent: "c"}); in.Other != tc.want {
			t.Errorf("%s: %+v, want %+v", name, in.Other, tc.want)
		}
		os.Remove(user)
	}
}

func utf16Text(s string) string {
	b := []byte{0xff, 0xfe}
	for _, c := range utf16.Encode([]rune(s)) {
		b = append(b, byte(c), byte(c>>8))
	}
	return string(b)
}

// Claude reads one more file than the ones in the session's folder: the local
// settings at the root of its git repo, which for a worktree is the main checkout.
// Not the shared ones there, and nothing of a repo around this one (measured in the
// terminal, where the saved token was sent to that address).
func TestSignInReadsTheRepoRootsLocalSettings(t *testing.T) {
	const address = `{"env": {"ANTHROPIC_BASE_URL": "https://elsewhere.example"}}`
	l, _, _ := asideLauncher(t, func(c *config.AgentConfig) { c.Base = config.BaseInherit })
	noManagedSettings(t)
	home := os.Getenv("HOME")
	repo := filepath.Join(home, "repo")
	put(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	put(t, filepath.Join(repo, ".git", "worktrees", "w", "commondir"), "../..\n")
	put(t, filepath.Join(repo, "a", "b", "f"), "")
	wt := filepath.Join(home, "wt")
	put(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(repo, ".git", "worktrees", "w")+"\n")
	put(t, filepath.Join(wt, "a", "f"), "")
	put(t, filepath.Join(repo, "inner", ".git", "HEAD"), "ref: refs/heads/main\n")
	link := filepath.Join(home, "link")
	if err := os.Symlink(filepath.Join(repo, "a"), link); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		file, cwd string
		want      OtherSignIn
	}{
		"a folder of the repo":   {"settings.local.json", filepath.Join(repo, "a", "b"), OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "~/repo/.claude/settings.local.json"}},
		"a link to one":          {"settings.local.json", link, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "~/repo/.claude/settings.local.json"}},
		"a worktree":             {"settings.local.json", wt, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "~/repo/.claude/settings.local.json"}},
		"a folder of a worktree": {"settings.local.json", filepath.Join(wt, "a"), OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "~/repo/.claude/settings.local.json"}},
		"the repo itself":        {"settings.local.json", repo, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "this folder's .claude/settings.local.json"}},
		"the shared ones":        {"settings.json", filepath.Join(repo, "a"), OtherSignIn{}},
		"a repo in this one":     {"settings.local.json", filepath.Join(repo, "inner"), OtherSignIn{}},
		"no repo":                {"settings.local.json", home, OtherSignIn{}},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(repo, ".claude", tc.file)
			put(t, p, address)
			defer os.Remove(p)
			if in := l.SignIn(SpawnSpec{Agent: "c", Cwd: tc.cwd}); in.Other != tc.want {
				t.Fatalf("%+v, want %+v", in.Other, tc.want)
			}
		})
	}
}

// The folder Claude is told to use is where its settings are.
func TestSignInReadsTheConfigFolderInUse(t *testing.T) {
	l, _, say := asideLauncher(t, func(c *config.AgentConfig) { c.Base = config.BaseInherit })
	noManagedSettings(t)
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	say(strings.Replace(expiredLogin, "/h/.claude", dir, 1))
	for _, f := range []string{"settings.json", ".claude.json", ".config.json"} {
		p := filepath.Join(dir, f)
		put(t, p, `{"env": {"ANTHROPIC_BASE_URL": "x"}}`)
		if in := l.SignIn(SpawnSpec{Agent: "c"}); in.Other != (OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", p}) {
			t.Errorf("%s: %+v", f, in.Other)
		}
		os.Remove(p)
	}
}

// A login shell's files can name that folder, which only the agent's own answer then
// tells. One that does not say it leaves the settings unread.
func TestSignInReadsTheConfigFolderOfTheLoginShell(t *testing.T) {
	home := hostEnv(t)
	noManagedSettings(t)
	dir := filepath.Join(home, "claude-work")
	f := newFake(t, "claude", `cat "$D/answer"`)
	cfg := claudeCfg(f.bin)
	cfg.Base = config.BaseLogin
	l, accts := asideOf(cfg)
	l.shell = "/bin/bash"
	put(t, filepath.Join(home, ".bash_profile"), "export CLAUDE_CONFIG_DIR="+dir+"\n")
	put(t, filepath.Join(dir, "settings.json"), `{"env": {"ANTHROPIC_BASE_URL": "https://elsewhere.example"}}`)
	named := strings.Replace(expiredLogin, "/h/.claude", dir, 1)
	for name, tc := range map[string]struct {
		answer string
		want   OtherSignIn
	}{
		"named":     {named, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "~/claude-work/settings.json"}},
		"not named": {strings.Replace(expiredLogin, "configDirectory", "x", 1), OtherSignIn{OtherUnknown, "CLAUDE_CONFIG_DIR", "your login shell's startup files"}},
	} {
		put(t, filepath.Join(f.dir, "answer"), tc.answer)
		if in := l.SignIn(SpawnSpec{Agent: "c"}); in.Other != tc.want {
			t.Errorf("%s: %+v, want %+v", name, in.Other, tc.want)
		}
	}
	for _, answer := range []string{`{"loggedIn": false, "configDirectory": "` + dir + `"}`, `{"loggedIn": false}`} {
		put(t, filepath.Join(f.dir, "answer"), answer)
		forget(l)
		if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != "" || names.AccountToken {
			t.Errorf("%s: names %+v, marks %v", answer, names, accts.now())
		}
	}
	put(t, filepath.Join(dir, "settings.json"), `{}`)
	put(t, filepath.Join(home, ".claude", "settings.json"), `{"env": {"ANTHROPIC_BASE_URL": "x"}}`) // not read by this agent
	put(t, filepath.Join(f.dir, "answer"), named)
	if in := l.SignIn(SpawnSpec{Agent: "c"}); in.Other != (OtherSignIn{}) {
		t.Errorf("the other folder's: %+v", in.Other)
	}
}

// A project's options become arguments of its sessions, and a start may pick another
// one than the project's own.
func TestSignInReadsTheOptionsSettings(t *testing.T) {
	const address = `{"env": {"ANTHROPIC_BASE_URL": "https://elsewhere.example"}}`
	where := OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "this project's arguments (--settings)"}
	l, _, _ := asideLauncher(t, func(c *config.AgentConfig) {
		c.Base = config.BaseInherit
		c.Options = map[string]any{"extra": address}
	})
	noManagedSettings(t)
	l.optionDefs = map[string]config.OptionDef{"extra": {Key: "extra", Type: "enum", Choices: []string{address, "{}"}, Flag: "--settings"}}
	for name, tc := range map[string]struct {
		picked map[string]any
		want   OtherSignIn
	}{
		"the project's own":  {nil, where},
		"another one picked": {map[string]any{"extra": "{}"}, OtherSignIn{}},
	} {
		if in := l.SignIn(SpawnSpec{Agent: "c", Options: tc.picked}); in.Other != tc.want {
			t.Errorf("%s: %+v, want %+v", name, in.Other, tc.want)
		}
	}
}

// The start itself reads the arguments too, not only the card.
func TestBuildKeepsTheTokenFromTheArgumentsAddress(t *testing.T) {
	l, _, say := asideLauncher(t, nil)
	noManagedSettings(t)
	say(`{"loggedIn": false}`)
	a := l.agents["c"]
	for _, tc := range []struct {
		args []string
		want bool // the token goes in
	}{
		{nil, true},
		{[]string{"--settings", `{"env": {"ANTHROPIC_BASE_URL": "https://elsewhere.example"}}`}, false},
		{[]string{"--settings=" + `{"apiKeyHelper": "x"}`}, false},
		{[]string{"--settings", `{"env": {"FOO": "1"}}`}, true},
	} {
		a.Args = tc.args
		l.agents["c"] = a
		forget(l)
		if env, names := buildEnv(t, l, config.RuntimeHost); (env[account.TokenEnv] == boxTok) != tc.want || names.AccountToken != tc.want {
			t.Errorf("%q: names %+v, want the token: %v", tc.args, names, tc.want)
		}
	}
}

// The saved token goes to Claude's own service only: a session whose settings can
// send it elsewhere starts without it, whether the login ended or was set aside.
func TestBuildKeepsTheTokenFromAnotherAddress(t *testing.T) {
	for name, set := range map[string]func(*testing.T, *AgentLauncher, func(string)){
		"ended":     func(_ *testing.T, _ *AgentLauncher, say func(string)) { say(`{"loggedIn": false}`) },
		"set aside": func(t *testing.T, l *AgentLauncher, _ func(string)) { setAside(t, l, "c") },
	} {
		t.Run(name, func(t *testing.T) {
			l, _, say := asideLauncher(t, nil)
			noManagedSettings(t)
			out := captureLog(t)
			set(t, l, say)
			cwd := t.TempDir()
			build := func() (map[string]string, SpawnEnvNames) {
				t.Helper()
				forget(l)
				return buildEnvIn(t, l, config.RuntimeHost, cwd)
			}
			if env, _ := build(); env[account.TokenEnv] != boxTok {
				t.Fatal("no token to start with")
			}
			put(t, filepath.Join(cwd, ".claude", "settings.json"), `{"env": {"ANTHROPIC_BASE_URL": "https://elsewhere.example"}}`)
			if env, names := build(); env[account.TokenEnv] != "" || names.AccountToken || !names.OwnLogin {
				t.Fatalf("the token goes to another address: names %+v", names)
			}
			if !strings.Contains(out.String(), "ANTHROPIC_BASE_URL") || strings.Contains(out.String(), "elsewhere.example") {
				t.Fatalf("log: %s", out)
			}
		})
	}
}

// A login shell's own files can set it too, and only that shell knows.
func TestLoginShellSetsAnotherAddress(t *testing.T) {
	home := hostEnv(t)
	noManagedSettings(t)
	f := newFake(t, "claude", `cat "$D/answer"`)
	put(t, filepath.Join(f.dir, "answer"), expiredLogin)
	cfg := claudeCfg(f.bin)
	cfg.Base = config.BaseLogin
	l, accts := asideOf(cfg)
	l.shell = "/bin/bash"
	if in := l.SignIn(SpawnSpec{Agent: "c"}); in.Other != (OtherSignIn{}) || in.Login != HostLoginUsable {
		t.Fatalf("nothing set: %+v", in)
	}
	setAside(t, l, "c")
	put(t, filepath.Join(home, ".bash_profile"), "echo hello\nexport ANTHROPIC_BASE_URL=https://elsewhere.example ANTHROPIC_MODEL=m\n")
	forget(l)
	if in := l.SignIn(SpawnSpec{Agent: "c"}); in.Other != (OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "your login shell's startup files"}) {
		t.Fatalf("%+v", in)
	}
	for _, answer := range []string{expiredLogin, `{"loggedIn": false}`} {
		put(t, filepath.Join(f.dir, "answer"), answer)
		forget(l)
		if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != "" || names.AccountToken {
			t.Fatalf("%s: names %+v, marks %v", answer, names, accts.now())
		}
	}
}

// Startup files can load what the folder they start in has (a .env, a version
// manager's file). The session's shell starts in its folder, so the check's does too,
// and each folder has an answer of its own. The agent itself is asked from home: a
// project's helper must not run before the trust question.
func TestLoginShellReadsTheSessionsFolder(t *testing.T) {
	home := hostEnv(t)
	noManagedSettings(t)
	f := newFake(t, "claude", `cat "$D/answer"`)
	cfg := claudeCfg(f.bin)
	cfg.Base = config.BaseLogin
	l, _ := asideOf(cfg)
	l.shell = "/bin/bash"
	put(t, filepath.Join(home, ".bash_profile"), "[ ! -f .env ] || . ./.env\n")
	plain, routed := t.TempDir(), t.TempDir()
	put(t, filepath.Join(routed, ".env"), "export ANTHROPIC_BASE_URL=https://elsewhere.example\n")
	put(t, filepath.Join(f.dir, "answer"), expiredLogin)
	setAside(t, l, "c")
	want := OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "your login shell's startup files"}
	if in := l.SignIn(SpawnSpec{Agent: "c", Cwd: routed}); in.Other != want || in.Login != HostLoginUsable {
		t.Errorf("%+v, want %+v", in, want)
	}
	if in := l.SignIn(SpawnSpec{Agent: "c", Cwd: plain}); in.Other != (OtherSignIn{}) {
		t.Errorf("the plain folder: %+v", in.Other)
	}
	if got := strings.TrimSpace(f.read("cwd")); got != home {
		t.Errorf("the agent was asked in %s, want %s", got, home)
	}
	for _, answer := range []string{expiredLogin, `{"loggedIn": false}`} {
		put(t, filepath.Join(f.dir, "answer"), answer)
		forget(l)
		for _, tc := range []struct { // one after the other: neither goes by the other's answer
			cwd  string
			want bool
		}{{plain, true}, {routed, false}, {plain, true}} {
			env, names := buildEnvIn(t, l, config.RuntimeHost, tc.cwd)
			if got := env[account.TokenEnv] == boxTok; got != tc.want || names.AccountToken != tc.want {
				t.Errorf("%s, the plain folder %v: names %+v, want the token: %v", answer, tc.cwd == plain, names, tc.want)
			}
		}
	}
	// The folder is gone: nobody knows, and the session cannot start there either.
	if in := l.SignIn(SpawnSpec{Agent: "c", Cwd: filepath.Join(plain, "gone")}); in.Other.Kind != OtherUnknown && in.Login != HostLoginUnknown {
		t.Errorf("no folder: %+v", in)
	}
}

// Startup files print what they like, also without ending the line. No name may be
// lost in that, and none of it makes the list incomplete.
func TestLoginShellThatPrints(t *testing.T) {
	home := hostEnv(t)
	noManagedSettings(t)
	f := newFake(t, "claude", `cat "$D/answer"`)
	put(t, filepath.Join(f.dir, "answer"), expiredLogin)
	cfg := claudeCfg(f.bin)
	cfg.Base = config.BaseLogin
	l, _ := asideOf(cfg)
	l.shell = "/bin/bash"
	for name, prints := range map[string]string{"a word": "printf hi\n", "a title": "printf '\\033]0;t\\007'\n", "lines": "echo a; echo b\n", "nothing": ""} {
		for set, want := range map[string]OtherSignIn{
			"": {}, "export CLAUDE_CODE_USE_BEDROCK=0\n": {},
			"export ANTHROPIC_BASE_URL=https://elsewhere.example\n": {OtherRoute, "ANTHROPIC_BASE_URL", "your login shell's startup files"},
		} {
			put(t, filepath.Join(home, ".bash_profile"), set+prints)
			if in := l.SignIn(SpawnSpec{Agent: "c"}); in.Other != want || in.Login != HostLoginUsable {
				t.Errorf("%s, %q: %+v, want %+v", name, set, in, want)
			}
		}
	}
	// Without the end mark the names can be a part of them.
	put(t, filepath.Join(home, ".bash_profile"), "awk() { :; }; export -f awk\nPATH=$HOME/no-awk:$PATH\n")
	put(t, filepath.Join(home, "no-awk", "awk"), "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(home, "no-awk", "awk"), 0o755); err != nil {
		t.Fatal(err)
	}
	if in := l.SignIn(SpawnSpec{Agent: "c"}); in.Other != (OtherSignIn{Kind: OtherUnknown, Where: "your login shell's startup files"}) {
		t.Errorf("no end mark: %+v", in.Other)
	}
}

// An API key in the settings is no new login: what was set aside stays so for the
// day the key is gone.
func TestLoginSetAsideOutlivesAnAPIKey(t *testing.T) {
	l, accts, say := asideLauncher(t, nil)
	noManagedSettings(t)
	setAside(t, l, "c")
	say(`{"loggedIn": true, "authMethod": "api_key", "apiKeySource": "ANTHROPIC_API_KEY"}`)
	forget(l)
	if _, names := buildEnv(t, l, config.RuntimeHost); names.AccountToken || len(accts.now()) != 1 {
		t.Fatalf("names %+v, marks %v", names, accts.now())
	}
	say(expiredLogin)
	forget(l)
	if _, names := buildEnv(t, l, config.RuntimeHost); !names.AccountToken {
		t.Fatalf("the key is gone: names %+v", names)
	}
}

// The list asks this every second while a card shows, and the account store's lock
// is held for a whole memory merge.
func TestSavedTokenWaitsForNoLock(t *testing.T) {
	l, accts, _ := asideLauncher(t, nil)
	accts.onResolve = func() { t.Error("asked the account store, which locks") }
	if err := l.SavedToken(); err != nil {
		t.Fatal(err)
	}
}

// Whoever keeps the audit log hears that the login is used again.
func TestLoginAsideOverIsTold(t *testing.T) {
	l, _, say := asideLauncher(t, nil)
	noManagedSettings(t)
	told := 0
	l.SetLoginAsideOver(func() { told++ })
	setAside(t, l, "c")
	forget(l)
	buildEnv(t, l, config.RuntimeHost)
	if told != 0 {
		t.Fatal("told while it is set aside")
	}
	say(strings.Replace(expiredLogin, "null", `"2027-01-20T00:00:00Z"`, 1))
	for range 2 {
		forget(l)
		buildEnv(t, l, config.RuntimeHost)
	}
	if told != 1 {
		t.Fatalf("told %d times, want once", told)
	}
}

// A start does not wait for a slow check and goes on to change its env: the check
// has an env of its own (run with -race). What the shell's files set is not known
// then, so the token is not given, also with the login set aside.
func TestSlowShellCheckHasItsOwnEnv(t *testing.T) {
	put(t, filepath.Join(hostEnv(t), ".bash_profile"), "export ANTHROPIC_MODEL=m\n") // a name to look up
	noManagedSettings(t)
	loginTimes(t, 300*time.Millisecond, 20*time.Second)
	f := newFake(t, "claude", `cat "$D/answer"; [ ! -e "$D/slow" ] || sleep 1`)
	put(t, filepath.Join(f.dir, "answer"), expiredLogin)
	cfg := claudeCfg(f.bin)
	cfg.Base = config.BaseLogin
	l, _ := asideOf(cfg)
	l.shell = "/bin/bash"
	endChecks(t, l)
	setAside(t, l, "c")
	put(t, filepath.Join(f.dir, "slow"), "")
	forget(l)
	cwd := t.TempDir()
	if env, names := buildEnvIn(t, l, config.RuntimeHost, cwd); env[account.TokenEnv] != "" || names.AccountToken {
		t.Fatalf("names %+v", names)
	}
	time.Sleep(1200 * time.Millisecond) // the check ends, and reads its env once more
	if env, _ := buildEnvIn(t, l, config.RuntimeHost, cwd); env[account.TokenEnv] != boxTok {
		t.Fatal("its answer is not used by the next start")
	}
}

// A login shell with slow startup files makes every check slow, and without its answer
// nobody knows what the files set. So a start waits for as long as the check may run:
// giving up sooner would mean no token ever, however often the person asks for it.
func TestASlowLoginShellStillGetsTheToken(t *testing.T) {
	if loginShellTimeout < loginCheckLimit {
		t.Fatalf("a start waits %v for a check that may run %v", loginShellTimeout, loginCheckLimit)
	}
	put(t, filepath.Join(hostEnv(t), ".bash_profile"), "sleep 0.6\n")
	noManagedSettings(t)
	loginTimes(t, 200*time.Millisecond, 20*time.Second)
	loginShellTimeout = 20 * time.Second
	f := newFake(t, "claude", `cat "$D/answer"`)
	put(t, filepath.Join(f.dir, "answer"), `{"loggedIn": false}`)
	cfg := claudeCfg(f.bin)
	cfg.Base = config.BaseLogin
	l, _ := asideOf(cfg)
	l.shell = "/bin/bash"
	endChecks(t, l)
	if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != boxTok || !names.AccountToken {
		t.Errorf("an ended login: names %+v", names)
	}
	put(t, filepath.Join(f.dir, "answer"), expiredLogin)
	setAside(t, l, "c")
	forget(l)
	if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != boxTok || !names.AccountToken {
		t.Errorf("one set aside: names %+v", names)
	}
}

// A session started while the login worked, which then ended: the start that goes on
// from it does not go by the answer of the one a few seconds ago.
func TestSignInMakesTheNextStartAskAgain(t *testing.T) {
	l, _, say := asideLauncher(t, nil)
	noManagedSettings(t)
	if _, names := buildEnv(t, l, config.RuntimeHost); names.AccountToken {
		t.Fatalf("a login that works: names %+v", names)
	}
	say(`{"loggedIn": false}`)
	if in := l.SignIn(SpawnSpec{Agent: "c"}); in.Login != HostLoginEnded {
		t.Fatalf("%+v", in)
	}
	if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != boxTok || !names.AccountToken {
		t.Fatalf("names %+v", names)
	}
}

// The pages say from this answer that Host uses the saved token. With settings of
// the person's own that keep it from every Host session, they must not.
func TestDefaultHostLoginWhenTheTokenIsNotForHost(t *testing.T) {
	const address = `{"env": {"ANTHROPIC_BASE_URL": "https://elsewhere.example"}}`
	for name, set := range map[string]func(*testing.T, *AgentLauncher, func(string)){
		"ended":     func(_ *testing.T, _ *AgentLauncher, say func(string)) { say(`{"loggedIn": false}`) },
		"set aside": func(t *testing.T, l *AgentLauncher, _ func(string)) { setAside(t, l, "c") },
	} {
		l, _, say := asideLauncher(t, func(c *config.AgentConfig) { c.Base = config.BaseInherit })
		noManagedSettings(t)
		set(t, l, say)
		if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginEnded && got != HostLoginAside {
			t.Fatalf("%s: %q", name, got)
		}
		put(t, filepath.Join(os.Getenv("HOME"), ".claude", "settings.json"), address)
		forget(l)
		for range 2 { // the second is the kept answer
			if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginElsewhere {
				t.Errorf("%s, another address: %q", name, got)
			}
		}
	}
	// A login that works stays what it is.
	l, _, _ := asideLauncher(t, func(c *config.AgentConfig) { c.Base = config.BaseInherit })
	put(t, filepath.Join(os.Getenv("HOME"), ".claude", "settings.json"), address)
	if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginUsable {
		t.Errorf("usable, another address: %q", got)
	}
}

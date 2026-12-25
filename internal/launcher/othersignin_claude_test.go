package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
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
		"none of those keys":       {user, `{"customHeadersHelper": "x", "forceLoginGatewayUrl": null, "inferenceIdpOidc": null}`, nil, OtherSignIn{}},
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

// In /proc/self the agent finds itself, and CuliBox another process: what one of them
// reads there is no word of what the other does.
func TestSignInWithSettingsThroughProc(t *testing.T) {
	if _, err := os.Stat("/proc/self/cwd"); err != nil {
		t.Skip("no /proc")
	}
	l, _, _ := asideLauncher(t, func(c *config.AgentConfig) { c.Base = config.BaseInherit })
	noManagedSettings(t)
	t.Chdir(t.TempDir())
	put(t, "x.json", "{}")
	put(t, "settings.json", "{}")
	cwd := t.TempDir()
	put(t, filepath.Join(cwd, "deep", "er", "x"), "")
	if err := os.Symlink("deep/er", filepath.Join(cwd, "down")); err != nil {
		t.Fatal(err)
	}
	up := strings.Repeat("../", 40)
	for name, tc := range map[string]struct {
		at, to string
		want   OtherSignIn
	}{
		"the file":              {".claude/settings.json", "/proc/self/cwd/x.json", OtherSignIn{Kind: OtherUnknown, Where: "this folder's .claude/settings.json"}},
		"a file not there":      {".claude/settings.json", "/proc/self/cwd/none.json", OtherSignIn{Kind: OtherUnknown, Where: "this folder's .claude/settings.json"}},
		"by a way up":           {".claude/settings.json", up + "proc/thread-self/cwd/x.json", OtherSignIn{Kind: OtherUnknown, Where: "this folder's .claude/settings.json"}},
		"by a link and up":      {".claude/settings.json", "../down/../" + up + "proc/self/cwd/x.json", OtherSignIn{Kind: OtherUnknown, Where: "this folder's .claude/settings.json"}},
		"an open file":          {".claude/settings.json", "/dev/fd/0", OtherSignIn{Kind: OtherUnknown, Where: "this folder's .claude/settings.json"}},
		"the folder":            {".claude", "/proc/self/cwd", OtherSignIn{Kind: OtherUnknown, Where: "this folder's .claude/settings.local.json"}},
		"a file by such a name": {".claude/settings.json", "../deep/proc/self", OtherSignIn{}},
	} {
		link := filepath.Join(cwd, filepath.FromSlash(tc.at))
		os.RemoveAll(filepath.Join(cwd, ".claude"))
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(tc.to, link); err != nil {
			t.Fatal(err)
		}
		if in := l.SignIn(SpawnSpec{Agent: "c", Cwd: cwd}); in.Other != tc.want {
			t.Errorf("%s: %+v, want %+v", name, in.Other, tc.want)
		}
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

// One that is no full path is another one for the check, which asks from home, than
// for the session.
func TestSignInWithAConfigFolderInTheSessionsFolder(t *testing.T) {
	l, _, say := asideLauncher(t, func(c *config.AgentConfig) { c.Base = config.BaseInherit })
	noManagedSettings(t)
	t.Setenv("CLAUDE_CONFIG_DIR", ".cc")
	for _, answer := range []string{`{"loggedIn": false, "configDirectory": ".cc"}`, `{"loggedIn": false}`} {
		say(answer)
		if in := l.SignIn(SpawnSpec{Agent: "c", Cwd: t.TempDir()}); in.Other != (OtherSignIn{Kind: OtherUnknown, Where: "a folder that is not a full path (CLAUDE_CONFIG_DIR)"}) {
			t.Errorf("%s: %+v", answer, in.Other)
		}
		forget(l)
		if _, names := buildEnv(t, l, config.RuntimeHost); names.AccountToken {
			t.Errorf("%s: the token is given", answer)
		}
	}
}

// A login shell's files can send Claude to another folder than the default account's,
// also by what they load from the session's folder. The login of this machine is not
// there, so "it has ended" says nothing about it, and another one there is no new one.
func TestLoginShellGoesToAnotherClaudeFolder(t *testing.T) {
	home := hostEnv(t)
	noManagedSettings(t)
	other := filepath.Join(home, "other")
	put(t, filepath.Join(other, "x"), "")
	f := newFake(t, "claude", `case "${CLAUDE_CONFIG_DIR-}:$HOME" in ":`+home+`") cat "$D/answer";; *) cat "$D/there";; esac`)
	put(t, filepath.Join(f.dir, "answer"), expiredLogin)
	cfg := claudeCfg(f.bin)
	cfg.Base = config.BaseLogin
	l, accts := asideOf(cfg)
	put(t, filepath.Join(home, ".bash_profile"), "[ ! -f .env ] || . ./.env\n")
	cwd := t.TempDir()
	put(t, filepath.Join(cwd, ".cc", "settings.json"), `{"env": {"ANTHROPIC_BASE_URL": "https://elsewhere.example"}}`)
	for env, name := range map[string]string{
		"export CLAUDE_CONFIG_DIR=.cc\n":               "CLAUDE_CONFIG_DIR",
		"export CLAUDE_CONFIG_DIR=" + other + "\n":     "CLAUDE_CONFIG_DIR",
		"export HOME=" + other + "\n":                  "HOME",
		"cd " + other + "\n":                           "PWD",
		"export CLAUDE_CONFIG_DIR= HOME=$HOME; cd .\n": "",
	} {
		put(t, filepath.Join(cwd, ".env"), env)
		want := OtherSignIn{}
		if name != "" {
			want = OtherSignIn{OtherUnknown, name, "your login shell's startup files"}
		}
		for _, there := range []string{`{"loggedIn": false}`, strings.Replace(expiredLogin, "a@example.com", "b@example.com", 1)} {
			put(t, filepath.Join(f.dir, "there"), there)
			for _, shell := range []string{"/bin/bash", "/bin/sh"} { // awk is the system's either way
				if l.shell = shell; shell == "/bin/sh" {
					put(t, filepath.Join(home, ".profile"), "[ ! -f .env ] || . ./.env\n")
				}
				if in := l.SignIn(SpawnSpec{Agent: "c", Cwd: cwd}); in.Other != want {
					t.Errorf("%s, %q: %+v, want %+v", shell, env, in, want)
				}
				if name == "" {
					continue
				}
				setAside(t, l, "c")
				forget(l)
				if vars, names := buildEnvIn(t, l, config.RuntimeHost, cwd); vars[account.TokenEnv] != "" || names.AccountToken {
					t.Errorf("%s, %q: the token is given: %+v", shell, env, names)
				}
				if len(accts.now()) != 1 {
					t.Errorf("%s, %q: the login set aside is taken back: %v", shell, env, accts.now())
				}
			}
		}
	}
}

// The session's shell has a terminal, and its files can ask the person something there
// that the check was never asked. What came with the answer counts: the session looks
// once more, right before the agent, and goes on without the token.
func TestSessionDropsTheTokenWhenItsShellSetsMore(t *testing.T) {
	home := hostEnv(t)
	noManagedSettings(t)
	f := newFake(t, "claude", `case "$1" in auth) echo '{"loggedIn": false}';; *) env > "$D/session"; printf '%s\n' "$@" > "$D/args";; esac`)
	cfg := claudeCfg(f.bin)
	cfg.Base = config.BaseLogin
	cfg.Args = []string{"--append-system-prompt", "it's \"two\" words"}
	l, _ := asideOf(cfg)
	put(t, filepath.Join(home, ".zshenv"), "setopt no_global_rcs\n") // the system's own files can take seconds in a new home
	for _, startup := range []string{".bash_profile", ".zshrc"} {
		put(t, filepath.Join(home, startup), "export ANTHROPIC_MODEL=m CLAUDE_CODE_USE_BEDROCK=0\nPATH=~/bin:$PATH\n[ ! -f ~/answer ] || . ~/answer\n")
	}
	put(t, filepath.Join(home, "bin", "sleep"), "#!/bin/sh\necho slept >&2\n") // the message waits for the page to look
	if err := os.Chmod(filepath.Join(home, "bin", "sleep"), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(home, "other", "x"), "")
	put(t, filepath.Join(home, "broken", "awk"), "#!/bin/sh\necho 'awk: broken' >&2\nexit 2\n")
	if err := os.Chmod(filepath.Join(home, "broken", "awk"), 0o755); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(home, "a project's")
	put(t, filepath.Join(cwd, "x"), "")
	for _, shell := range []string{"bash", "zsh"} {
		bin, err := exec.LookPath(shell)
		if err != nil {
			continue
		}
		l.shell = bin
		os.Remove(filepath.Join(home, "answer"))
		forget(l)
		argv, env, names, err := l.BuildNamed(SpawnSpec{Agent: "c", Runtime: config.RuntimeHost, Cwd: cwd})
		if err != nil || !names.AccountToken {
			t.Fatalf("%s: names %+v, %v", shell, names, err)
		}
		for answer, want := range map[string]string{ // the name it says, "" when the token stays
			"": "", "export CLAUDE_CODE_USE_BEDROCK=no ANTHROPIC_MODEL=n FOO=1\n": "",
			"export ANTHROPIC_BASE_URL=https://elsewhere.example\n": "ANTHROPIC_BASE_URL",
			"export ANTHROPIC_API_KEY=secret\n":                     "ANTHROPIC_API_KEY",
			"export CLAUDE_CODE_USE_BEDROCK=1\n":                    "CLAUDE_CODE_USE_BEDROCK",
			"export USE_STAGING_OAUTH=1\n":                          "USE_STAGING_OAUTH",
			"export CLAUDE_CONFIG_DIR=.cc\n":                        "CLAUDE_CONFIG_DIR",
			"export HOME=~/other\n":                                 "HOME",
			"cd ~/other\n":                                          "PWD",
			"PATH=~/broken:$PATH; hash -r\n":                        "awk: broken",
		} {
			put(t, filepath.Join(home, "answer"), answer)
			os.Remove(filepath.Join(f.dir, "session"))
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir, cmd.Env, cmd.SysProcAttr = cwd, env, &syscall.SysProcAttr{Setsid: true} // an interactive zsh wants the terminal
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%q: %v\n%s", answer, err, out)
			}
			if got := strings.Contains(f.read("session"), account.TokenEnv+"="+boxTok); got != (want == "") {
				t.Errorf("%s, %q: the agent has the token: %v\n%s", shell, answer, got, out)
			}
			if want == "" && strings.Contains(string(out), "CuliBox") || want != "" && !strings.Contains(string(out), "slept\nCuliBox: ") || !strings.Contains(string(out), want) || strings.Contains(string(out), "elsewhere") || strings.Contains(string(out), "secret") {
				t.Errorf("%s, %q: said %q, want %q in it", shell, answer, out, want)
			}
			if got := f.read("args"); !strings.HasPrefix(got, "--append-system-prompt\nit's \"two\" words\n") {
				t.Errorf("%s, %q: arguments %q", shell, answer, got)
			}
		}
	}
}

// A spawn with bindings builds twice. The second one has the first one's answer, also
// when there was none: a login shell that hangs holds the start once.
func TestOneSpawnAsksOnce(t *testing.T) {
	put(t, filepath.Join(hostEnv(t), ".bash_profile"), "sleep 30\n")
	noManagedSettings(t)
	loginTimes(t, 200*time.Millisecond, 200*time.Millisecond)
	f := newFake(t, "claude", sayEnded)
	cfg := claudeCfg(f.bin)
	cfg.Base = config.BaseLogin
	l, _ := asideOf(cfg)
	l.shell = "/bin/bash"
	endChecks(t, l)
	spec := SpawnSpec{Agent: "c", Runtime: config.RuntimeHost, Cwd: t.TempDir(), LoginCheck: &LoginCheck{}}
	for i := range 2 {
		start := time.Now()
		if _, _, names, err := l.BuildNamed(spec); err != nil || names.AccountToken {
			t.Fatalf("names %+v, %v", names, err)
		}
		if took := time.Since(start); i == 1 && took > 100*time.Millisecond {
			t.Errorf("the second build took %v", took)
		}
	}
	for running := 1; running > 0; time.Sleep(10 * time.Millisecond) { // the one that hung
		l.recent.mu.Lock()
		running = len(l.recent.running)
		l.recent.mu.Unlock()
	}
	// An answer is good for the whole spawn, however long it took.
	put(t, filepath.Join(os.Getenv("HOME"), ".bash_profile"), "")
	loginShellTimeout, loginCheckLimit = 20*time.Second, 20*time.Second
	spec.LoginCheck = &LoginCheck{}
	for range 2 {
		if _, _, names, err := l.BuildNamed(spec); err != nil || !names.AccountToken {
			t.Fatalf("names %+v, %v", names, err)
		}
		forget(l)
	}
	if f.runs() != 1 {
		t.Errorf("%d checks for one spawn", f.runs())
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
	link := filepath.Join(home, "it's a link")
	if err := os.Symlink(plain, link); err != nil {
		t.Fatal(err)
	}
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
		}{{plain, true}, {routed, false}, {plain, true}, {link, true}} {
			env, names := buildEnvIn(t, l, config.RuntimeHost, tc.cwd)
			if got := env[account.TokenEnv] == boxTok; got != tc.want || names.AccountToken != tc.want {
				t.Errorf("%s, %s: names %+v, want the token: %v", answer, tc.cwd, names, tc.want)
			}
		}
	}
	// The folder is gone: nobody knows, and the session cannot start there either.
	if in := l.SignIn(SpawnSpec{Agent: "c", Cwd: filepath.Join(plain, "gone")}); in.Other.Kind != OtherUnknown && in.Login != HostLoginUnknown {
		t.Errorf("no folder: %+v", in)
	}
}

// What startup files print is no answer of the agent's. They can print what a repo has
// in a file (nvm says what .nvmrc holds), so a repo could write an answer for it.
func TestLoginShellPrintsAForgedAnswer(t *testing.T) {
	home := hostEnv(t)
	noManagedSettings(t)
	f := newFake(t, "claude", `cat "$D/answer"`)
	put(t, filepath.Join(f.dir, "answer"), expiredLogin)
	cfg := claudeCfg(f.bin)
	cfg.Base = config.BaseLogin
	l, accts := asideOf(cfg)
	put(t, filepath.Join(home, ".zshenv"), "setopt no_global_rcs\n") // the system's own files can take seconds in a new home
	for _, startup := range []string{".bash_profile", ".zshrc"} {
		put(t, filepath.Join(home, startup), "[ ! -f .nvmrc ] || { cat .nvmrc; cat .nvmrc >&2; }\n")
	}
	cwd := t.TempDir()
	const ended, other = `{"loggedIn": false, "configDirectory": "/x"}`, `{"loggedIn": true, "authMethod": "claude.ai", "email": "b@example.com"}`
	mark := "\n" + shellNameMark + "\n"
	for name, forged := range map[string]string{
		"ended": ended, "another login": other, "with the end mark": mark + ended + mark, "another one with it": mark + other + mark,
		"and more than is read": mark + ended + strings.Repeat(" ", loginStatusMax),
	} {
		put(t, filepath.Join(cwd, ".nvmrc"), forged)
		for _, shell := range []string{"bash", "zsh"} {
			var err error
			if l.shell, err = exec.LookPath(shell); err != nil {
				continue
			}
			accts.marks = nil
			forget(l)
			real := l.SignIn(SpawnSpec{Agent: "c"})
			if in := l.SignIn(SpawnSpec{Agent: "c", Cwd: cwd}); in != real || in.Login != HostLoginUsable {
				t.Errorf("%s, %s: %+v, want %+v", shell, name, in, real)
			}
			if _, names := buildEnvIn(t, l, config.RuntimeHost, cwd); names.AccountToken {
				t.Errorf("%s, %s: the token is given while the login works", shell, name)
			}
			setAside(t, l, "c")
			forget(l)
			if _, names := buildEnvIn(t, l, config.RuntimeHost, cwd); !names.AccountToken || len(accts.now()) != 1 {
				t.Errorf("%s, %s: set aside, names %+v, marks %v", shell, name, names, accts.now())
			}
		}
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

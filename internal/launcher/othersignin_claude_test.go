package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		"with a byte mark":    {user, "\xef\xbb\xbf" + address, nil, OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", "~/.claude/settings.json"}},
		"an odd name":         {user, `{"env": {"ANTHROPIC_<b>": "x"}}`, nil, OtherSignIn{OtherRoute, "a variable", "~/.claude/settings.json"}},
		"too large to read":   {user, `{"x": "` + strings.Repeat("a", claudeSettingsMax) + `"}`, nil, OtherSignIn{OtherUnknown, "", "~/.claude/settings.json"}},
		// None of these changes who Claude signs in as, or where.
		"empty":                    {user, `{"env": {"ANTHROPIC_BASE_URL": "", "ANTHROPIC_API_KEY": null}, "apiKeyHelper": ""}`, nil, OtherSignIn{}},
		"a model and switches":     {user, `{"env": {"ANTHROPIC_MODEL": "m", "CLAUDE_CODE_USE_POWERSHELL_TOOL": "1", "CLAUDE_CODE_ATTRIBUTION_HEADER": "0", "HTTPS_PROXY": "http://p"}}`, nil, OtherSignIn{}},
		"a file claude leaves out": {user, "// a comment\n" + address, nil, OtherSignIn{}},
		"a folder above":           {"../.claude/settings.json", address, nil, OtherSignIn{}},
		"after the options":        {"", "", []string{"--", "--settings", address}, OtherSignIn{}},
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

// The folder Claude is told to use is where its settings are.
func TestSignInReadsTheConfigFolderInUse(t *testing.T) {
	l, _, _ := asideLauncher(t, func(c *config.AgentConfig) { c.Base = config.BaseInherit })
	noManagedSettings(t)
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	for _, f := range []string{"settings.json", ".claude.json", ".config.json"} {
		p := filepath.Join(dir, f)
		put(t, p, `{"env": {"ANTHROPIC_BASE_URL": "x"}}`)
		if in := l.SignIn(SpawnSpec{Agent: "c"}); in.Other != (OtherSignIn{OtherRoute, "ANTHROPIC_BASE_URL", p}) {
			t.Errorf("%s: %+v", f, in.Other)
		}
		os.Remove(p)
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
				_, env, names, err := l.BuildNamed(SpawnSpec{Agent: "c", Runtime: config.RuntimeHost, Cwd: cwd})
				if err != nil {
					t.Fatal(err)
				}
				return envMap(env), names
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

// A start does not wait for a slow check and goes on to change its env, the token
// included: the check has an env of its own (run with -race).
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
	if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != boxTok || !names.AccountToken {
		t.Fatalf("names %+v", names)
	}
	time.Sleep(1200 * time.Millisecond) // the check ends, and reads its env once more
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

package launcher

import (
	"bytes"
	"context"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
)

const boxTok = "box-tok"

// personalAccounts is the account store once default holds the box token.
type personalAccounts struct{ fakeAccounts }

func (p personalAccounts) Resolve(n string) (account.Resolved, error) {
	if n == "" || n == account.Default {
		r := account.DefaultResolved("/home/u/.claude")
		r.TokenSecret = account.TokenID(account.Default)
		return r, nil
	}
	return p.fakeAccounts.Resolve(n)
}

// countResolver is a store that says how often it was read.
type countResolver struct {
	mu    sync.Mutex
	vals  map[string]string
	err   error
	reads int
}

func (c *countResolver) Resolve(name string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	if c.err != nil {
		return "", false, c.err
	}
	v, ok := c.vals[name]
	return v, ok, nil
}

func (c *countResolver) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

func savedToken() *countResolver {
	return &countResolver{vals: map[string]string{account.TokenID(account.Default): boxTok}}
}

// fakeClaude is a program named name that notes each run (args, folder, env)
// beside itself and then does body. $D is its folder.
type fakeClaude struct{ dir, bin string }

func newFake(t *testing.T, name, body string) fakeClaude {
	t.Helper()
	dir := t.TempDir()
	f := fakeClaude{dir: dir, bin: filepath.Join(dir, name)}
	script := "#!/bin/sh\nD='" + dir + "'\necho \"$*\" >> \"$D/calls\"\npwd -P > \"$D/cwd\"\nenv > \"$D/env\"\n" + body + "\n"
	if err := os.WriteFile(f.bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fakeClaude) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(b)
}

func (f fakeClaude) runs() int { return strings.Count(f.read("calls"), "\n") }

const (
	sayUsable = `echo '{"loggedIn": true, "authMethod": "api_key"}'`
	sayEnded  = `echo '{"loggedIn": false}'; exit 1`
)

// hostEnv keeps this machine's own credentials and home out of a test.
func hostEnv(t *testing.T) string {
	t.Helper()
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); account.IsAuthEnv(k) {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	return home
}

func personalLauncher(cfg config.AgentConfig, chain map[string]string, store SecretResolver) *AgentLauncher {
	l := New([]config.AgentConfig{cfg}, fakeResolver{vals: chain}, nil)
	l.SetAccounts(personalAccounts{})
	l.SetAccountTokenStore(store)
	return l
}

func claudeCfg(bin string) config.AgentConfig {
	return config.AgentConfig{Name: "c", Bin: bin, Base: "clean"}
}

func buildEnv(t *testing.T, l *AgentLauncher, tier string) (map[string]string, SpawnEnvNames) {
	t.Helper()
	return buildEnvIn(t, l, tier, t.TempDir())
}

func buildEnvIn(t *testing.T, l *AgentLauncher, tier, cwd string) (map[string]string, SpawnEnvNames) {
	t.Helper()
	_, env, names, err := l.BuildNamed(SpawnSpec{Agent: "c", Runtime: tier, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	return envMap(env), names
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	out := log.Writer()
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(out) })
	return &b
}

func TestHasLoginStatus(t *testing.T) {
	for bin, want := range map[string]bool{"claude": true, "/opt/x/claude": true, "codex": false, "bash": false, "": false} {
		if got := HasLoginStatus(bin); got != want {
			t.Errorf("HasLoginStatus(%q) = %v, want %v", bin, got, want)
		}
	}
}

func TestBuildHostDefaultUsableLoginGetsNoToken(t *testing.T) {
	home := hostEnv(t)
	f := newFake(t, "claude", sayUsable)
	store := savedToken()
	l := personalLauncher(claudeCfg(f.bin), nil, store)
	env, names := buildEnv(t, l, config.RuntimeHost)
	if _, ok := env[account.TokenEnv]; ok || names.AccountToken {
		t.Fatalf("a usable login got the token (names %+v)", names)
	}
	if store.count() != 0 {
		t.Fatalf("a usable login read the store %d times", store.count())
	}
	if got := f.read("calls"); got != "auth status --json\n" {
		t.Fatalf("check ran as %q", got)
	}
	if got := strings.TrimSpace(f.read("cwd")); got != home {
		t.Fatalf("check ran in %q, want the home folder %q", got, home)
	}
}

func TestBuildHostDefaultEndedLoginGetsTheToken(t *testing.T) {
	hostEnv(t)
	f := newFake(t, "claude", sayEnded)
	l := personalLauncher(claudeCfg(f.bin), nil, savedToken())
	env, names := buildEnv(t, l, config.RuntimeHost)
	if env[account.TokenEnv] != boxTok || !names.AccountToken {
		t.Fatalf("an ended login got no token (names %+v)", names)
	}
	if v, ok := env["CLAUDE_CONFIG_DIR"]; ok {
		t.Fatalf("default stays in ~/.claude, got CLAUDE_CONFIG_DIR=%q", v)
	}
	if strings.Contains(f.read("env"), account.TokenEnv) || f.runs() != 1 {
		t.Fatalf("runs = %d; the check must run once, without the token", f.runs())
	}
}

func TestBuildHostDefaultReadsTheAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want bool // the token goes in
	}{
		"noise around the JSON": {`echo 'welcome {not json'; echo '{"a": 1}'; printf '{\n  "loggedIn": false\n}\n'; echo 'bye }'`, true},
		"first answer decides":  {`echo '{"loggedIn": true}'; echo '{"loggedIn": false}'`, false},
		"not a boolean":         {`echo '{"loggedIn": "no"}'`, false},
		"no JSON":               {`echo 'unknown command'; exit 1`, false},
		"nothing":               {`exit 0`, false},
		"past the size limit":   {`head -c 70000 /dev/zero | tr '\0' x; echo '{"loggedIn": false}'`, false},
	} {
		t.Run(name, func(t *testing.T) {
			hostEnv(t)
			f := newFake(t, "claude", tc.body)
			env, _ := buildEnv(t, personalLauncher(claudeCfg(f.bin), nil, savedToken()), config.RuntimeHost)
			if _, got := env[account.TokenEnv]; got != tc.want {
				t.Fatalf("token in env = %v, want %v", got, tc.want)
			}
		})
	}
}

// A check that hangs holds a start for loginStatusTimeout. It is cut at
// loginCheckLimit, its children with it, and it runs in
// its own session: an interactive login shell in a background group of the
// daemon's terminal is stopped by the kernel until the limit.
func TestBuildHostDefaultHangingCheck(t *testing.T) {
	hostEnv(t)
	loginTimes(t, 400*time.Millisecond, 1200*time.Millisecond)
	f := newFake(t, "claude", `echo '{"loggedIn": false}'; sleep 30 & echo $! > "$D/child"; echo $$ > "$D/leader"; wait`)
	l := personalLauncher(claudeCfg(f.bin), nil, savedToken())
	endChecks(t, l)
	type result struct {
		env []string
		err error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		_, env, err := l.Build(SpawnSpec{Agent: "c", Runtime: config.RuntimeHost})
		done <- result{env, err}
	}()
	leader := waitPid(t, f, "leader")
	if sid, err := unix.Getsid(leader); err != nil || sid != leader {
		t.Errorf("check's session = %d, %v; want its own (%d)", sid, err, leader)
	}
	r := <-done
	if took := time.Since(start); took < loginStatusTimeout || took > loginStatusTimeout+600*time.Millisecond {
		t.Fatalf("Build took %v, want about %v", took, loginStatusTimeout)
	}
	if r.err != nil {
		t.Fatal(r.err)
	}
	if _, ok := envMap(r.env)[account.TokenEnv]; ok {
		t.Fatal("a slow check is unknown: no token")
	}
	if _, _, err := l.Build(SpawnSpec{Agent: "c", Runtime: config.RuntimeHost}); err != nil {
		t.Fatal(err)
	}
	if f.runs() != 1 {
		t.Fatalf("%d checks for one command and env at a time, want one", f.runs())
	}
	child := waitPid(t, f, "child")
	for i := 0; syscall.Kill(child, 0) == nil; i++ {
		if i > 250 {
			t.Fatalf("the check's child %d is still running", child)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// loginTimes shortens how long a start waits for the check and how long the
// check may run.
func loginTimes(t *testing.T, wait, limit time.Duration) {
	t.Helper()
	w, s, l := loginStatusTimeout, loginShellTimeout, loginCheckLimit
	loginStatusTimeout, loginShellTimeout, loginCheckLimit = wait, wait, limit
	t.Cleanup(func() { loginStatusTimeout, loginShellTimeout, loginCheckLimit = w, s, l })
}

// endChecks makes a test that leaves a check behind wait for it before loginTimes
// puts the times back, which that check reads. Call it after loginTimes.
func endChecks(t *testing.T, l *AgentLauncher) {
	t.Helper()
	t.Cleanup(func() {
		l.recent.mu.Lock()
		runs := slices.Collect(maps.Values(l.recent.running))
		l.recent.mu.Unlock()
		for _, c := range runs {
			select {
			case <-c.done:
			case <-time.After(20 * time.Second):
				t.Error("a check is still running")
			}
		}
	})
}

// The first check after a reboot can take longer than a start waits. That start
// goes on without the token, and the next one, at once, gets the real answer of
// the same check.
func TestBuildHostDefaultRetryAfterASlowCheck(t *testing.T) {
	hostEnv(t)
	loginTimes(t, 150*time.Millisecond, 20*time.Second)
	f := newFake(t, "claude", `while [ ! -e "$D/go" ]; do sleep 0.02; done; `+sayEnded)
	l := personalLauncher(claudeCfg(f.bin), nil, savedToken())
	if env, _ := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != "" {
		t.Fatal("no answer yet: no token")
	}
	loginStatusTimeout = 15 * time.Second // the retry waits for what is left of the check
	if err := os.WriteFile(filepath.Join(f.dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != boxTok || !names.AccountToken {
		t.Fatal("the retry did not get the answer")
	}
	if f.runs() != 1 {
		t.Fatalf("%d checks, want the first one's answer", f.runs())
	}
}

// A spawn with bindings builds twice. A check that hangs holds both together for
// loginStatusTimeout, counted from when it began, and neither gets the token.
func TestBuildHostDefaultHangingCheckHoldsTwoBuildsOnce(t *testing.T) {
	hostEnv(t)
	loginTimes(t, 600*time.Millisecond, 3*time.Second)
	f := newFake(t, "claude", `sleep 30`)
	l := personalLauncher(claudeCfg(f.bin), nil, savedToken())
	endChecks(t, l)
	start := time.Now()
	for range 2 {
		if env, _ := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != "" {
			t.Fatal("no answer: no token")
		}
	}
	if took := time.Since(start); took < loginStatusTimeout || took > loginStatusTimeout+500*time.Millisecond {
		t.Fatalf("two builds took %v, want about %v", took, loginStatusTimeout)
	}
	if f.runs() != 1 {
		t.Fatalf("%d checks, want one", f.runs())
	}
}

// No answer is never kept: the next start asks again.
func TestBuildHostDefaultUnknownIsNotKept(t *testing.T) {
	hostEnv(t)
	f := newFake(t, "claude", `[ -e "$D/calls2" ] && { `+sayEnded+`; }; touch "$D/calls2"; exit 1`)
	l := personalLauncher(claudeCfg(f.bin), nil, savedToken())
	if env, _ := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != "" {
		t.Fatal("unknown: no token")
	}
	if env, _ := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != boxTok || f.runs() != 2 {
		t.Fatalf("runs = %d; the second start did not ask again", f.runs())
	}
}

// The person signed in again: an answer counts from when its check began, so a
// slow one that ends late hands out no token after loginReuseTTL. The clock on
// the wall counts too: the other one can stand still while the machine sleeps.
func TestSpawnLoginAnswerAge(t *testing.T) {
	r := &recentLogins{}
	key := loginKey([]string{"claude"}, nil, "")
	ask := func(answer HostLogin) (HostLogin, bool) {
		ran := false
		got := r.ask(key, loginStatusTimeout, func() loginAnswer { ran = true; return loginAnswer{login: answer} })
		return got.login, ran
	}
	age := func(by time.Duration) {
		r.mu.Lock()
		defer r.mu.Unlock()
		a := r.answers[key]
		a.at = time.Now().Round(0).Add(-by) // Round(0): the wall clock only
		r.answers[key] = a
	}
	if got, ran := ask(HostLoginEnded); got != HostLoginEnded || !ran {
		t.Fatalf("first: %q, ran %v", got, ran)
	}
	age(loginReuseTTL - time.Second)
	if got, ran := ask(HostLoginUsable); got != HostLoginEnded || ran {
		t.Fatalf("inside the window: %q, ran %v", got, ran)
	}
	for _, by := range []time.Duration{loginReuseTTL, time.Hour, -time.Minute} { // the last: the clock was set back
		r.put(key, loginAnswer{login: HostLoginEnded}, time.Now())
		age(by)
		if got, ran := ask(HostLoginUsable); got != HostLoginUsable || !ran {
			t.Fatalf("%v old: %q, ran %v; want a new check", by, got, ran)
		}
	}

	// A check that took longer than the window has no usable answer at all.
	r = &recentLogins{}
	got := r.ask(key, loginStatusTimeout, func() loginAnswer {
		r.mu.Lock()
		r.running[key].at = time.Now().Add(-loginReuseTTL)
		r.mu.Unlock()
		return loginAnswer{login: HostLoginEnded}
	}).login
	if got != HostLoginUnknown || len(r.answers) != 0 {
		t.Fatalf("an answer from before the window: %q, kept %d", got, len(r.answers))
	}
	if loginCheckLimit > loginReuseTTL {
		t.Fatalf("a check may run %v, past the %v its answer is good for", loginCheckLimit, loginReuseTTL)
	}
}

func waitPid(t *testing.T, f fakeClaude, name string) int {
	t.Helper()
	for range 200 {
		if s := f.read(name); strings.HasSuffix(s, "\n") {
			n, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %s pid", name)
	return 0
}

// A credential the project supplies, or the session inherits, wins: the check
// does not even run.
func TestBuildDefaultCredentialInEnvWins(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg     func(*config.AgentConfig)
		inherit string // set in the daemon's env
		chain   map[string]string
	}{
		"project env key":    {cfg: func(c *config.AgentConfig) { c.Env = map[string]string{"ANTHROPIC_API_KEY": "own"} }},
		"project route":      {cfg: func(c *config.AgentConfig) { c.Env = map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"} }},
		"project secret":     {cfg: func(c *config.AgentConfig) { c.Secrets = []string{account.TokenEnv} }, chain: map[string]string{account.TokenEnv: "own"}},
		"project key secret": {cfg: func(c *config.AgentConfig) { c.Secrets = []string{"ANTHROPIC_API_KEY"} }, chain: map[string]string{"ANTHROPIC_API_KEY": "own"}},
		"inherited key":      {cfg: func(c *config.AgentConfig) { c.Base = "inherit" }, inherit: "ANTHROPIC_API_KEY"},
		"inherited token":    {cfg: func(c *config.AgentConfig) { c.Base = "inherit" }, inherit: account.TokenEnv},
	} {
		tiers := []string{config.RuntimeHost, config.RuntimeBox}
		if tc.inherit != "" {
			tiers = tiers[:1] // a box never inherits
		}
		for _, tier := range tiers {
			t.Run(name+" "+tier, func(t *testing.T) {
				hostEnv(t)
				if tc.inherit != "" {
					t.Setenv(tc.inherit, "own")
				}
				f := newFake(t, "claude", sayEnded)
				cfg := claudeCfg(f.bin)
				tc.cfg(&cfg)
				store := savedToken()
				env, names := buildEnv(t, personalLauncher(cfg, tc.chain, store), tier)
				if env[account.TokenEnv] == boxTok || names.AccountToken {
					t.Fatal("the fallback overrode a credential")
				}
				if f.runs() != 0 || store.count() != 0 {
					t.Fatalf("check ran %d times, store read %d times; want neither", f.runs(), store.count())
				}
			})
		}
	}
}

// A config folder the project names, or moves with HOME, is another login's: when
// that one has ended, the session shows that folder's login screen and never runs
// on default's token.
func TestBuildHostOwnConfigDirGetsNoToken(t *testing.T) {
	const dir = "CLAUDE_CONFIG_DIR"
	for name, tc := range map[string]struct {
		cfg    func(*config.AgentConfig)
		daemon string // the daemon's own value, inherited
		chain  map[string]string
		opts   map[string]config.OptionDef
		token  bool
	}{
		"env":                         {cfg: func(c *config.AgentConfig) { c.Env = map[string]string{dir: "/srv/cfg"} }},
		"env, empty":                  {cfg: func(c *config.AgentConfig) { c.Env = map[string]string{dir: ""} }},
		"env over daemon":             {cfg: func(c *config.AgentConfig) { c.Env = map[string]string{dir: "/srv/cfg"} }, daemon: "/srv/mine"},
		"env as daemon":               {cfg: func(c *config.AgentConfig) { c.Env = map[string]string{dir: "/srv/mine"} }, daemon: "/srv/mine"},
		"secret":                      {cfg: func(c *config.AgentConfig) { c.Secrets = []string{dir} }, chain: map[string]string{dir: "/srv/cfg"}},
		"option":                      {cfg: func(c *config.AgentConfig) { c.Options = map[string]any{"home": "/srv/cfg"} }, opts: map[string]config.OptionDef{"home": {Type: config.OptEnum, Env: dir, Choices: []string{"/srv/cfg"}}}},
		"home":                        {cfg: func(c *config.AgentConfig) { c.Env = map[string]string{"HOME": "/srv/other"} }},
		"home, empty":                 {cfg: func(c *config.AgentConfig) { c.Env = map[string]string{"HOME": ""} }},
		"home by a secret":            {cfg: func(c *config.AgentConfig) { c.Secrets = []string{"HOME"} }, chain: map[string]string{"HOME": "/srv/other"}},
		"home, the same":              {cfg: func(c *config.AgentConfig) { c.Env = map[string]string{"HOME": os.Getenv("HOME")} }, token: true},
		"home under the daemon's own": {cfg: func(c *config.AgentConfig) { c.Env = map[string]string{"HOME": "/srv/other"} }, daemon: "/srv/mine", token: true},
		"the daemon's own":            {cfg: func(*config.AgentConfig) {}, daemon: "/srv/mine", token: true},
	} {
		t.Run(name, func(t *testing.T) {
			hostEnv(t)
			f := newFake(t, "claude", sayEnded)
			cfg := claudeCfg(f.bin)
			if tc.daemon != "" {
				t.Setenv(dir, tc.daemon)
				cfg.Base = config.BaseInherit
			}
			tc.cfg(&cfg)
			store := savedToken()
			l := personalLauncher(cfg, tc.chain, store)
			if tc.opts != nil {
				l.optionDefs = tc.opts
			}
			env, names := buildEnv(t, l, config.RuntimeHost)
			if got := env[account.TokenEnv] == boxTok; got != tc.token || names.AccountToken != tc.token {
				t.Fatalf("token in env = %v, named %v; want %v", got, names.AccountToken, tc.token)
			}
			if !tc.token && (f.runs() != 0 || store.count() != 0) {
				t.Fatalf("check ran %d times, store read %d times; want neither", f.runs(), store.count())
			}
		})
	}
}

// Another tool's config folder is not a credential, and an empty value is none.
func TestBuildHostDefaultPointersAreNoCredential(t *testing.T) {
	hostEnv(t)
	f := newFake(t, "claude", sayEnded)
	cfg := claudeCfg(f.bin)
	cfg.Env = map[string]string{"CODEX_HOME": "/srv/codex", "ANTHROPIC_API_KEY": "", "ANTHROPIC_MODEL": "m"}
	env, _ := buildEnv(t, personalLauncher(cfg, nil, savedToken()), config.RuntimeHost)
	if env[account.TokenEnv] != boxTok {
		t.Fatal("no token although nothing in the env signs in")
	}
}

// Some names account.IsAuthEnv covers neither sign Claude in nor route it, so
// they leave the token in. Every other one keeps it out.
func TestBuildHostDefaultWhichNamesStopTheToken(t *testing.T) {
	for name, want := range map[string]bool{ // the token goes in
		"CLAUDE_CONFIG_DIR": false, "CODEX_HOME": true, "OPENAI_API_KEY": true,
		"CLOUDSDK_AUTH_ACCESS_TOKEN": true, "CLAUDE_CODE_ACCOUNT_UUID": true,
		"CLAUDE_CODE_ORGANIZATION_UUID": true, "CLAUDE_CODE_USER_EMAIL": true,
		"CLAUDE_CODE_ACCOUNT_TAGGED_ID": true, "CLAUDE_CODE_SUBSCRIPTION_TYPE": true,
		"CLAUDE_CODE_RATE_LIMIT_TIER": true,
		"ANTHROPIC_API_KEY":           false, "ANTHROPIC_BASE_URL": false,
		"CLAUDE_CODE_USE_BEDROCK": false, "AWS_BEARER_TOKEN_BEDROCK": false,
		// One more model to pick, and how the agent connects: none of them says where.
		"ANTHROPIC_CUSTOM_MODEL_OPTION": true, "ANTHROPIC_CUSTOM_MODEL_OPTION_NAME": true,
		"ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION": true, "ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION": true,
		"CLAUDE_CODE_CERT_STORE": true, "CLAUDE_CODE_CLIENT_CERT": true, "CLAUDE_CODE_CLIENT_KEY": true,
		"CLAUDE_CODE_CUSTOM_HEADERS_HELPER_TTL_MS": true, "CLAUDE_CODE_OTEL_HEADERS_HELPER_DEBOUNCE_MS": true,
		"ANTHROPIC_CUSTOM_HEADERS": false, "CLAUDE_CODE_CLIENT_KEY_PASSPHRASE": false,
	} {
		t.Run(name, func(t *testing.T) {
			hostEnv(t)
			f := newFake(t, "claude", sayEnded)
			cfg := claudeCfg(f.bin)
			cfg.Env = map[string]string{name: "1"}
			env, _ := buildEnv(t, personalLauncher(cfg, nil, savedToken()), config.RuntimeHost)
			if got := env[account.TokenEnv] == boxTok; got != want {
				t.Fatalf("token in env = %v, want %v", got, want)
			}
		})
	}
}

// A Host session with bindings builds twice: one check answers both. Another env is another question, and an old answer is asked again.
func TestBuildHostDefaultReusesTheCheck(t *testing.T) {
	for name, body := range map[string]string{"usable": sayUsable, "ended": sayEnded} {
		t.Run(name, func(t *testing.T) {
			hostEnv(t)
			f := newFake(t, "claude", body)
			l := personalLauncher(claudeCfg(f.bin), nil, savedToken())
			first, _ := buildEnv(t, l, config.RuntimeHost)
			second, _ := buildEnv(t, l, config.RuntimeHost)
			if f.runs() != 1 || first[account.TokenEnv] != second[account.TokenEnv] {
				t.Fatalf("runs = %d for two builds, same answer = %v", f.runs(), first[account.TokenEnv] == second[account.TokenEnv])
			}

			cfg := claudeCfg(f.bin)
			cfg.Env = map[string]string{"OTHER": "1"}
			l.SetAgents([]config.AgentConfig{cfg})
			buildEnv(t, l, config.RuntimeHost)
			if f.runs() != 2 {
				t.Fatalf("runs = %d after the env changed, want 2", f.runs())
			}

			l.recent.mu.Lock()
			for k, a := range l.recent.answers {
				a.at = time.Now().Add(-loginReuseTTL - time.Second)
				l.recent.answers[k] = a
			}
			l.recent.mu.Unlock()
			buildEnv(t, l, config.RuntimeHost)
			if f.runs() != 3 {
				t.Fatalf("runs = %d after the answer aged out, want 3", f.runs())
			}
		})
	}
}

func TestRecentLoginsStaysSmall(t *testing.T) {
	var r recentLogins
	for i := range 5 * loginReuseMax {
		r.put(loginKey([]string{"claude"}, []string{"N=" + strconv.Itoa(i)}, ""), loginAnswer{login: HostLoginEnded}, time.Now())
		if len(r.answers) > loginReuseMax {
			t.Fatalf("%d answers kept, want at most %d", len(r.answers), loginReuseMax)
		}
	}
	// The argv and the env cannot be shifted into each other.
	if loginKey([]string{"a", "b"}, nil, "") == loginKey([]string{"a"}, []string{"b"}, "") {
		t.Fatal("argv and env share a key")
	}
}

// base=login checks through the login shell, so what its rc files export counts.
func TestBuildHostDefaultLoginShellSeesRC(t *testing.T) {
	home := hostEnv(t)
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("export FAKE_RC=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFake(t, "claude", `if [ -n "$FAKE_RC" ]; then `+sayUsable+`; else `+sayEnded+`; fi`)
	cfg := claudeCfg(f.bin)
	cfg.Base = "login"
	l := personalLauncher(cfg, nil, savedToken())
	l.shell = "/bin/sh"
	env, _ := buildEnv(t, l, config.RuntimeHost)
	if _, ok := env[account.TokenEnv]; ok || f.runs() != 1 {
		t.Fatalf("runs = %d, token = %v; the rc export makes the login usable", f.runs(), ok)
	}
}

func TestBuildBoxDefaultGetsTheTokenWithoutACheck(t *testing.T) {
	hostEnv(t)
	f := newFake(t, "claude", sayUsable)
	env, names := buildEnv(t, personalLauncher(claudeCfg(f.bin), nil, savedToken()), config.RuntimeBox)
	if env[account.TokenEnv] != boxTok || !names.AccountToken || f.runs() != 0 {
		t.Fatalf("token = %v, names %+v, check runs %d", env[account.TokenEnv] == boxTok, names, f.runs())
	}
}

func TestBuildDefaultTokenUnreadable(t *testing.T) {
	for name, tc := range map[string]struct {
		err     error
		wantBox error
	}{
		"locked":      {credref.ErrLocked, ErrStoreLocked},
		"unavailable": {unavailableErr(), ErrStoreUnavailable},
		"other":       {errors.New("disk gone"), nil},
		"no value":    {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			hostEnv(t)
			f := newFake(t, "claude", sayEnded)
			store := &countResolver{err: tc.err}
			l := personalLauncher(claudeCfg(f.bin), nil, store)

			logs := captureLog(t)
			env, names := buildEnv(t, l, config.RuntimeHost)
			if _, ok := env[account.TokenEnv]; ok || names.AccountToken {
				t.Fatal("host: a token from nowhere")
			}
			if n := strings.Count(logs.String(), "\n"); n != 1 || !strings.Contains(logs.String(), "without it") {
				t.Fatalf("host: want one log line, got %q", logs.String())
			}

			_, boxEnv, err := l.Build(SpawnSpec{Agent: "c", Runtime: config.RuntimeBox})
			switch {
			case tc.wantBox != nil:
				if !errors.Is(err, tc.wantBox) {
					t.Fatalf("box: err = %v, want %v", err, tc.wantBox)
				}
			case tc.err != nil: // as for a named account
				if err == nil || !errors.Is(err, tc.err) {
					t.Fatalf("box: err = %v, want it wrapped", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := envMap(boxEnv)[account.TokenEnv]; ok {
					t.Fatal("box: a token from nowhere")
				}
			}
		})
	}
}

func TestBuildDefaultWithoutTokenRunsNoCheck(t *testing.T) {
	hostEnv(t)
	f := newFake(t, "claude", sayEnded)
	l := New([]config.AgentConfig{claudeCfg(f.bin)}, fakeResolver{}, nil)
	l.SetAccounts(fakeAccounts{})
	buildEnv(t, l, config.RuntimeHost)
	if f.runs() != 0 {
		t.Fatalf("check ran %d times with no token saved", f.runs())
	}
}

func TestBuildDefaultNonClaudeNeverChecked(t *testing.T) {
	for _, tier := range []string{config.RuntimeHost, config.RuntimeBox} {
		hostEnv(t)
		f := newFake(t, "tool", sayEnded)
		store := savedToken()
		env, names := buildEnv(t, personalLauncher(claudeCfg(f.bin), nil, store), tier)
		if _, ok := env[account.TokenEnv]; ok || names.AccountToken || f.runs() != 0 || store.count() != 0 {
			t.Fatalf("%s: token %v, runs %d, reads %d; want none", tier, ok, f.runs(), store.count())
		}
	}
}

// Nothing changes for a named account, byte for byte.
func TestBuildNamedAccountUnchangedByDefaultToken(t *testing.T) {
	hostEnv(t)
	f := newFake(t, "claude", sayEnded)
	acct := workAcct("/data/accounts/work/claude")
	acct.TokenSecret = account.TokenID("work")
	l := personalLauncher(claudeCfg(f.bin), nil, fakeResolver{vals: map[string]string{account.TokenID("work"): "work-tok"}})
	l.SetAccounts(personalAccounts{fakeAccounts{"work": acct}})
	argv, env, err := l.Build(SpawnSpec{Agent: "c", Account: "work", Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	want := append(CuratedEnv(), "CLAUDE_CONFIG_DIR=/data/accounts/work/claude", account.TokenEnv+"=work-tok", "TERM=xterm-256color")
	slices.Sort(want)
	if !slices.Equal(env, want) || f.runs() != 0 || !slices.Equal(argv, []string{f.bin}) {
		t.Fatalf("env = %q\nwant %q\nargv %q, check runs %d", env, want, argv, f.runs())
	}
}

func TestDefaultHostLoginCachesOneRun(t *testing.T) {
	hostEnv(t)
	f := newFake(t, "claude", `sleep 0.3; `+sayEnded)
	// The project's own env and secrets are not part of the answer.
	cfg := claudeCfg(f.bin)
	cfg.Env = map[string]string{"ANTHROPIC_API_KEY": "own"}
	cfg.Secrets = []string{"GITHUB_PAT"}
	l := personalLauncher(cfg, nil, savedToken())
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got, checking := l.DefaultHostLogin(context.Background()); got != HostLoginEnded || checking {
				t.Errorf("DefaultHostLogin = %q, checking %v; want ended", got, checking)
			}
		})
	}
	wg.Wait()
	if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginEnded || f.runs() != 1 {
		t.Fatalf("answer %q after %d runs, want ended after one", got, f.runs())
	}
	if strings.Contains(f.read("env"), "ANTHROPIC_API_KEY") {
		t.Fatal("the project's env reached the check")
	}
	// An old answer is asked again.
	l.login.mu.Lock()
	l.login.at = time.Now().Add(-loginStatusTTL - time.Second)
	l.login.mu.Unlock()
	l.DefaultHostLogin(context.Background())
	if f.runs() != 2 {
		t.Fatalf("runs = %d after the answer aged out, want 2", f.runs())
	}
}

func TestDefaultHostLoginCallerGivesUp(t *testing.T) {
	hostEnv(t)
	f := newFake(t, "claude", `sleep 0.5; `+sayUsable)
	l := personalLauncher(claudeCfg(f.bin), nil, savedToken())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if got, checking := l.DefaultHostLogin(ctx); got != HostLoginUnknown || !checking {
		t.Fatalf("got %q, checking %v; want unknown, and a check that goes on", got, checking)
	}
	if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginUsable || f.runs() != 1 {
		t.Fatalf("answer %q after %d runs, want the first run's", got, f.runs())
	}
}

// Once there was an answer, the list shows it while a newer check runs or when
// one fails, and never holds on to "unknown".
func TestDefaultHostLoginKeepsTheLastAnswer(t *testing.T) {
	hostEnv(t)
	f := newFake(t, "claude", `cat "$D/answer" 2>/dev/null; while [ -e "$D/hold" ]; do sleep 0.02; done`)
	put := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l := personalLauncher(claudeCfg(f.bin), nil, savedToken())
	soon := func() (HostLogin, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		return l.DefaultHostLogin(ctx)
	}
	if got, checking := l.DefaultHostLogin(context.Background()); got != HostLoginUnknown || checking {
		t.Fatalf("a check with no answer: %q, checking %v", got, checking)
	}
	put("answer", `{"loggedIn": false}`)
	if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginEnded || f.runs() != 2 {
		t.Fatalf("unknown was kept: %q after %d runs", got, f.runs())
	}
	age := func() {
		l.login.mu.Lock()
		l.login.at = time.Now().Add(-loginStatusTTL - time.Second)
		l.login.mu.Unlock()
	}
	// The person signed in again; the new check is slow.
	age()
	put("answer", `{"loggedIn": true}`)
	put("hold", "")
	if got, checking := soon(); got != HostLoginEnded || !checking {
		t.Fatalf("while a check runs: %q, checking %v; want the last answer and a word that it runs", got, checking)
	}
	if err := os.Remove(filepath.Join(f.dir, "hold")); err != nil {
		t.Fatal(err)
	}
	if got, checking := l.DefaultHostLogin(context.Background()); got != HostLoginUsable || checking || f.runs() != 3 {
		t.Fatalf("after it: %q, checking %v, %d runs", got, checking, f.runs())
	}
	age()
	put("answer", "no")
	if got, checking := l.DefaultHostLogin(context.Background()); got != HostLoginUsable || checking {
		t.Fatalf("a check that failed: %q, checking %v; want the last answer", got, checking)
	}
}

// The first agent that can answer is asked, with the env a session of it gets.
func TestDefaultHostLoginPicksTheFirstClaude(t *testing.T) {
	hostEnv(t)
	t.Setenv("FAKE_DAEMON", "1")
	t.Setenv("AB_FAKE", "1")
	t.Setenv("CLAUDECODE", "1")
	first := newFake(t, "claude", sayUsable)
	second := newFake(t, "claude", sayEnded)
	other := newFake(t, "tool", sayEnded)
	cfgs := []config.AgentConfig{
		{Name: "z-tool", Bin: other.bin},
		{Name: "y", Bin: first.bin, Base: "inherit"},
		{Name: "a", Bin: second.bin, Base: "clean"},
	}
	l := New(cfgs, fakeResolver{}, nil)
	if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginUsable || second.runs()+other.runs() != 0 {
		t.Fatalf("answer %q, other runs %d", got, second.runs()+other.runs())
	}
	env := first.read("env")
	if !strings.Contains(env, "FAKE_DAEMON=1") || strings.Contains(env, "AB_FAKE") || strings.Contains(env, "CLAUDECODE") {
		t.Fatal("base=inherit: want the daemon's env without markers and AB_ names")
	}
	l = New(cfgs[2:], fakeResolver{}, nil)
	l.DefaultHostLogin(context.Background())
	if strings.Contains(second.read("env"), "FAKE_DAEMON") {
		t.Fatal("base=clean got the daemon's env")
	}
	l = New(cfgs[:1], fakeResolver{}, nil)
	if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginUnknown || other.runs() != 0 {
		t.Fatalf("no claude agent: answer %q, runs %d", got, other.runs())
	}
}

func TestHeadlessDefaultUsesTheBoxToken(t *testing.T) {
	store := savedToken()
	l := personalLauncher(headlessProject("", "GITHUB_PAT"), map[string]string{"GITHUB_PAT": "x"}, store)
	env, err := l.HeadlessAuth("p")
	if err != nil || !slices.Equal(env, []string{account.TokenEnv + "=" + boxTok}) {
		t.Fatalf("env %d entries, err %v", len(env), err)
	}
	if err := l.HeadlessReady("p"); err != nil {
		t.Fatal(err)
	}

	// The project's own token comes first, and a declared one that resolves to
	// nothing is not replaced.
	l = personalLauncher(headlessProject("", account.TokenEnv), map[string]string{account.TokenEnv: "own"}, store)
	if env, err := l.HeadlessAuth("p"); err != nil || !slices.Equal(env, []string{account.TokenEnv + "=own"}) {
		t.Fatalf("project secret: %v", err)
	}
	l = personalLauncher(headlessProject("", account.TokenEnv), nil, store)
	if _, err := l.HeadlessAuth("p"); !errors.Is(err, ErrNoHeadlessToken) {
		t.Fatalf("declared, missing: err %v", err)
	}

	l = personalLauncher(headlessProject(""), nil, errResolver{credref.ErrLocked})
	if _, err := l.HeadlessAuth("p"); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("locked: err %v", err)
	}
	l = personalLauncher(headlessProject(""), nil, fakeResolver{})
	if _, err := l.HeadlessAuth("p"); !errors.Is(err, ErrNoHeadlessToken) {
		t.Fatalf("nothing saved: err %v", err)
	}
}

// A default project that signs Claude in its own way is not switched to the box
// token: that would change who is billed.
func TestHeadlessDefaultProjectCredential(t *testing.T) {
	for name, tc := range map[string]struct {
		env     map[string]string
		secrets []string
		refused bool
	}{
		"key in env":       {env: map[string]string{"ANTHROPIC_API_KEY": "own"}, refused: true},
		"key secret":       {secrets: []string{"ANTHROPIC_API_KEY"}, refused: true},
		"route in env":     {env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, refused: true},
		"static token":     {env: map[string]string{account.TokenEnv: "own"}, refused: true},
		"openai in env":    {env: map[string]string{"OPENAI_API_KEY": "own"}},
		"openai secret":    {secrets: []string{"OPENAI_API_KEY"}},
		"github secret":    {secrets: []string{"GITHUB_PAT"}},
		"empty key in env": {env: map[string]string{"ANTHROPIC_API_KEY": ""}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := headlessProject("", tc.secrets...)
			cfg.Env = tc.env
			chain, store := &countResolver{}, savedToken()
			l := New([]config.AgentConfig{cfg}, chain, nil)
			l.SetAccounts(personalAccounts{})
			l.SetAccountTokenStore(store)
			env, err := l.HeadlessAuth("p")
			ready := l.HeadlessReady("p")
			if !tc.refused {
				if err != nil || ready != nil || !slices.Equal(env, []string{account.TokenEnv + "=" + boxTok}) {
					t.Fatalf("err %v, ready %v; want default's token", err, ready)
				}
				return
			}
			if !errors.Is(err, ErrNoHeadlessToken) || !errors.Is(ready, ErrNoHeadlessToken) || env != nil {
				t.Fatalf("err %v, ready %v; want ErrNoHeadlessToken", err, ready)
			}
			if chain.count()+store.count() != 0 {
				t.Fatalf("read %d times; default's token must not be read", chain.count()+store.count())
			}
		})
	}
}

// asideAccounts is an account store whose default holds the box token and that
// keeps the mark of a sign-in set aside.
type asideAccounts struct {
	personalAccounts
	mu      sync.Mutex
	marks   map[string]string
	noToken bool
	err     error
	// onResolve runs when the store is asked in the way that takes its lock.
	onResolve func()
}

// Personal is the store's answer that takes no lock.
func (a *asideAccounts) Personal() account.Personal {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := account.Personal{TokenSecret: account.TokenID(account.Default), LoginAside: maps.Clone(a.marks)}
	if a.noToken {
		p.TokenSecret = ""
	}
	return p
}

func (a *asideAccounts) Resolve(n string) (account.Resolved, error) {
	if a.onResolve != nil {
		a.onResolve()
	}
	r, err := a.personalAccounts.Resolve(n)
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.IsDefault {
		r.LoginAside = maps.Clone(a.marks)
		if a.noToken {
			r.TokenSecret = ""
		}
	}
	return r, err
}

func (a *asideAccounts) change(f func(map[string]string)) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return a.err
	}
	if a.marks == nil {
		a.marks = map[string]string{}
	}
	f(a.marks)
	return nil
}

func (a *asideAccounts) SetLoginAside(scope, mark string) error {
	return a.change(func(m map[string]string) { m[scope] = mark })
}

func (a *asideAccounts) DropLoginAside(scope, mark string) (dropped bool, err error) {
	err = a.change(func(m map[string]string) {
		if m[scope] == mark {
			delete(m, scope)
			dropped = true
		}
	})
	return dropped, err
}

func (a *asideAccounts) now() map[string]string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.marks)
}

// What `auth status` says of a sign-in whose access token expired and that
// nothing can renew (Claude Code 2.1.354): the same words as for a working one.
const expiredLogin = `{"loggedIn": true, "authMethod": "claude.ai", "email": "a@example.com", "orgId": "o1", "configDirectory": "/h/.claude", "loginExpiresAt": null}`

// asideLauncher is a launcher whose claude answers what $D/answer holds.
func asideLauncher(t *testing.T, cfg func(*config.AgentConfig)) (*AgentLauncher, *asideAccounts, func(answer string)) {
	t.Helper()
	home := hostEnv(t)
	f := newFake(t, "claude", `cat "$D/answer"`)
	say := func(answer string) {
		t.Helper()
		answer = strings.Replace(answer, "/h/.claude", filepath.Join(home, ".claude"), 1) // as the real one says it
		if err := os.WriteFile(filepath.Join(f.dir, "answer"), []byte(answer), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	say(expiredLogin)
	c := claudeCfg(f.bin)
	if cfg != nil {
		cfg(&c)
	}
	l, accts := asideOf(c)
	return l, accts, say
}

func asideOf(cfgs ...config.AgentConfig) (*AgentLauncher, *asideAccounts) {
	l := New(cfgs, fakeResolver{}, nil)
	accts := &asideAccounts{}
	l.SetAccounts(accts)
	l.SetAccountTokenStore(savedToken())
	return l, accts
}

// forget drops the checks kept for a few seconds and a minute.
func forget(l *AgentLauncher) {
	l.recent.forget()
	l.login.mu.Lock()
	l.login.at = time.Time{}
	l.login.mu.Unlock()
}

// The sign-in is refused, the person takes the saved token: this start and the
// later ones get it, until another sign-in is there.
func TestLoginSetAsideGivesTheToken(t *testing.T) {
	l, accts, say := asideLauncher(t, nil)
	ctx := context.Background()
	if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != "" || names.AccountToken || !names.OwnLogin {
		t.Fatalf("before: names %+v", names)
	}
	if got, _ := l.DefaultHostLogin(ctx); got != HostLoginUsable {
		t.Fatalf("before: %q", got)
	}
	setAside(t, l, "c")
	for scope, mark := range accts.now() {
		if len(mark) != 64 || len(scope) != 64 || strings.Contains(scope+mark, "example") {
			t.Fatalf("mark %q of %q: want digests", mark, scope)
		}
	}
	// At once: the answers kept from before do not stand in the way.
	if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != boxTok || !names.AccountToken || names.OwnLogin {
		t.Fatalf("set aside: names %+v", names)
	}
	if got, _ := l.DefaultHostLogin(ctx); got != HostLoginAside {
		t.Fatalf("set aside: %q", got)
	}
	// A check that does not answer changes nothing about what the person chose.
	forget(l)
	say("no")
	if _, names := buildEnv(t, l, config.RuntimeHost); !names.AccountToken {
		t.Fatalf("no answer: names %+v", names)
	}
	// The person signs in again, with the same account.
	forget(l)
	say(strings.Replace(expiredLogin, "null", `"2027-01-20T00:00:00Z"`, 1))
	if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != "" || !names.OwnLogin {
		t.Fatalf("a new sign-in is not used: names %+v", names)
	}
	if got, _ := l.DefaultHostLogin(ctx); got != HostLoginUsable {
		t.Fatalf("a new sign-in: %q", got)
	}
	// From here on nothing is set aside, also for a check that does not answer.
	if m := accts.now(); len(m) != 0 {
		t.Fatalf("after a new sign-in: %v", m)
	}
	forget(l)
	say("no")
	if _, names := buildEnv(t, l, config.RuntimeHost); !names.OwnLogin {
		t.Fatalf("a new sign-in, then no answer: names %+v", names)
	}
}

// setAside is what "Use the saved token" does in a session of agent.
func setAside(t *testing.T, l *AgentLauncher, agent string) {
	t.Helper()
	if err := l.SetLoginAside(l.SignIn(SpawnSpec{Agent: agent})); err != nil {
		t.Fatal(err)
	}
}

// The Settings page sees the new sign-in first.
func TestDefaultHostLoginDropsTheMark(t *testing.T) {
	l, accts, say := asideLauncher(t, nil)
	setAside(t, l, "c")
	say(strings.Replace(expiredLogin, "null", `"2027-01-20T00:00:00Z"`, 1))
	if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginUsable || len(accts.now()) != 0 {
		t.Fatalf("%q, marks %v", got, accts.now())
	}
}

// Setting it aside takes longer than a start waits: that start has the token all
// the same.
func TestLoginSetAsideWithASlowCheck(t *testing.T) {
	hostEnv(t)
	loginTimes(t, 100*time.Millisecond, 20*time.Second)
	f := newFake(t, "claude", `sleep 0.6; echo '`+expiredLogin+`'`)
	l, _ := asideOf(claudeCfg(f.bin))
	endChecks(t, l)
	setAside(t, l, "c")
	if env, names := buildEnv(t, l, config.RuntimeHost); env[account.TokenEnv] != boxTok || !names.AccountToken {
		t.Fatalf("names %+v", names)
	}
}

// Two projects that run two programs, or read two folders, have two sign-ins: one
// is set aside, by the project whose session was refused, and the other is not.
func TestLoginSetAsideIsTheProjectsOwn(t *testing.T) {
	hostEnv(t)
	say := func(name, dir string) config.AgentConfig {
		c := claudeCfg(newFake(t, name, `echo '`+strings.Replace(expiredLogin, "/h/.claude", dir, 1)+`'`).bin)
		return c
	}
	first, second, plain := say("claude", "/h/.claude"), say("claude", "/x"), config.AgentConfig{}
	second.Name = "second"
	plain = first
	plain.Name, plain.Env = "plain", map[string]string{"NOTHING": "to do with it"}
	l, accts := asideOf(first, second, plain)
	token := func(agent string) bool {
		_, _, names, err := l.BuildNamed(SpawnSpec{Agent: agent, Runtime: config.RuntimeHost})
		if err != nil {
			t.Fatal(err)
		}
		return names.AccountToken
	}
	setAside(t, l, "second")
	if !token("second") || token("c") {
		t.Fatalf("set aside for the second: %v, first %v", token("second"), token("c"))
	}
	if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginUsable {
		t.Fatalf("the default account's row: %q", got)
	}
	setAside(t, l, "c")
	if !token("c") || !token("second") || !token("plain") || len(accts.now()) != 2 {
		t.Fatalf("both: first %v, second %v, one that asks as the first does %v; marks %v", token("c"), token("second"), token("plain"), accts.now())
	}
}

// The login is what was refused: a start that reaches the same one in another way,
// from a terminal with another PATH or through the login shell, does not get it.
func TestLoginSetAsideWhateverTheWayToIt(t *testing.T) {
	l, _, say := asideLauncher(t, nil)
	setAside(t, l, "c")
	t.Setenv("PATH", t.TempDir()+":"+os.Getenv("PATH")) // CuliBox was started again elsewhere
	for _, answer := range []string{expiredLogin, "no"} {
		forget(l)
		say(answer)
		if _, names := buildEnv(t, l, config.RuntimeHost); !names.AccountToken {
			t.Fatalf("another PATH, answer %q: names %+v", answer, names)
		}
		if got, _ := l.DefaultHostLogin(context.Background()); got != HostLoginAside {
			t.Fatalf("another PATH, answer %q: %q", answer, got)
		}
	}

	hostEnv(t)
	clean := claudeCfg(newFake(t, "claude", `echo '`+expiredLogin+`'`).bin)
	other := clean
	other.Name, other.Base = "other", config.BaseClean
	if clean.BasePolicy() == other.BasePolicy() {
		other.Base = config.BaseLogin
	}
	l, accts := asideOf(clean, other)
	setAside(t, l, "c")
	if _, _, names, err := l.BuildNamed(SpawnSpec{Agent: "other", Runtime: config.RuntimeHost}); err != nil || !names.AccountToken || len(accts.now()) != 1 {
		t.Fatalf("another base: names %+v, %v, marks %v", names, err, accts.now())
	}
}

func TestLoginMark(t *testing.T) {
	base := parseHostLogin([]byte(expiredLogin))
	if base.login != HostLoginUsable || base.mark == "" {
		t.Fatalf("%+v", base)
	}
	for name, tc := range map[string]struct {
		answer string
		same   bool
	}{
		"the plan was read later": {strings.Replace(expiredLogin, `"orgId"`, `"subscriptionType": "max", "orgId"`, 1), true},
		"another expiry":          {strings.Replace(expiredLogin, "null", `"2027-01-20T00:00:00Z"`, 1), false},
		"another person":          {strings.Replace(expiredLogin, "a@", "b@", 1), false},
		"another organisation":    {strings.Replace(expiredLogin, "o1", "o2", 1), false},
		"another method":          {strings.Replace(expiredLogin, "claude.ai", "console", 1), false},
		"another folder":          {strings.Replace(expiredLogin, "/h/.claude", "/x", 1), false},
	} {
		if got := parseHostLogin([]byte(tc.answer)); (got.mark == base.mark) != tc.same {
			t.Errorf("%s: same mark %v, want %v", name, got.mark == base.mark, tc.same)
		}
	}
}

func TestSetLoginAsideNeedsAnAnswer(t *testing.T) {
	l, accts, say := asideLauncher(t, nil)
	for _, answer := range []string{"no", `{"loggedIn": false}`} { // an ended one needs nothing: the token stands in as it is
		say(answer)
		if err := l.SetLoginAside(l.SignIn(SpawnSpec{Agent: "c"})); !errors.Is(err, ErrLoginUnknown) || len(accts.now()) != 0 {
			t.Fatalf("%s: %v, marks %v", answer, err, accts.now())
		}
	}
	if in := l.SignIn(SpawnSpec{Agent: "nobody"}); in.Login != HostLoginUnknown {
		t.Fatalf("no such agent: %+v", in)
	}
	say(expiredLogin)
	accts.err = errors.New("disk full")
	if err := l.SetLoginAside(l.SignIn(SpawnSpec{Agent: "c"})); !errors.Is(err, accts.err) {
		t.Fatal(err)
	}
}

func TestSavedToken(t *testing.T) {
	l, accts, _ := asideLauncher(t, nil)
	store := savedToken()
	l.SetAccountTokenStore(store)
	if err := l.SavedToken(); err != nil {
		t.Fatal(err)
	}
	store.err = credref.ErrLocked
	if err := l.SavedToken(); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("locked: %v", err)
	}
	store.err, store.vals = nil, nil
	if err := l.SavedToken(); !errors.Is(err, ErrAccountNoToken) {
		t.Fatalf("nothing stored: %v", err)
	}
	accts.noToken = true
	if err := l.SavedToken(); !errors.Is(err, ErrAccountNoToken) {
		t.Fatalf("no token: %v", err)
	}
	if err := New(nil, fakeResolver{}, nil).SavedToken(); err == nil {
		t.Fatal("no account store")
	}
}

// OwnLogin is only for a session whose 401 is this machine's sign-in's.
func TestBuildSaysWhichLoginTheSessionUses(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg  func(*config.AgentConfig)
		tier string
		want bool
	}{
		"host":              {nil, config.RuntimeHost, true},
		"box":               {nil, config.RuntimeBox, false},
		"own key":           {func(c *config.AgentConfig) { c.Env = map[string]string{"ANTHROPIC_API_KEY": "k"} }, config.RuntimeHost, false},
		"own config folder": {func(c *config.AgentConfig) { c.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/x"} }, config.RuntimeHost, false},
	} {
		l, accts, _ := asideLauncher(t, tc.cfg)
		if _, names := buildEnv(t, l, tc.tier); names.OwnLogin != tc.want {
			t.Errorf("%s: OwnLogin %v, want %v", name, names.OwnLogin, tc.want)
		}
		accts.noToken = true // with no token saved it is still this machine's sign-in
		if _, names := buildEnv(t, l, tc.tier); names.OwnLogin != tc.want {
			t.Errorf("%s, no token: OwnLogin %v, want %v", name, names.OwnLogin, tc.want)
		}
	}
}

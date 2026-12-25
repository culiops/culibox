package launcher

// This file is the launcher's `login status` capability (one-agent rule): the
// agent says whether its own sign-in works, and the default account's box token
// stands in on Host only when it says it does not. CuliBox reads no credential
// file and no Keychain item to decide that.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
)

// HostLogin is the answer to "does this machine's own sign-in work".
type HostLogin string

const (
	HostLoginUsable HostLogin = "usable"
	HostLoginEnded  HostLogin = "ended"
	// HostLoginAside: the agent says the sign-in works, but its service refused
	// it and the person set it aside for the saved token (SetLoginAside).
	HostLoginAside HostLogin = "aside"
	// HostLoginElsewhere is DefaultHostLogin's alone, for ended or aside: the saved
	// token does not stand in on Host, because the person's Claude settings can sign
	// it in, or send it, elsewhere (SignIn.Other).
	HostLoginElsewhere HostLogin = "elsewhere"
	// HostLoginUnknown: no answer (missing, failing or slow). Treated as before
	// the check existed: the session starts without the box token, unless the
	// person chose it (loginAnswer.given). It is never kept: the next one who
	// asks starts a check, or joins the one that runs.
	HostLoginUnknown HostLogin = "unknown"
)

const (
	loginStatusTTL = time.Minute
	loginStatusMax = 64 << 10

	// loginReuseTTL is how old an answer a session start may use, from when its
	// check began: a retry right after a slow check gets that check's answer. Never
	// older: the person can have signed in again since.
	loginReuseTTL = 10 * time.Second
	loginReuseMax = 32
)

var ( // a test lowers them
	// loginStatusTimeout is how long a session start waits for the check,
	// counted from when the check began.
	loginStatusTimeout = 3 * time.Second
	// loginShellTimeout is the same for a project on the login shell, whose startup
	// files make every check of it as slow: only its answer says what they set, so a
	// start that gave up sooner would never have the token.
	loginShellTimeout = loginCheckLimit
	// loginCheckLimit is how long a check may run. A longer one's answer would
	// be too old for any start.
	loginCheckLimit = loginReuseTTL
)

// HasLoginStatus is the capability "`<bin> auth status --json` says whether the
// sign-in is usable". Claude only: enable it for another CLI when it has that.
func HasLoginStatus(bin string) bool { return IsClaudeBin(bin) }

// loginAnswer is what one check said: the word, a mark of the sign-in it was about
// ("" without a word), the folder the agent keeps its settings in ("" when it does
// not say), whether that sign-in is another one than the login, or goes to another
// address, as far as the check can tell (SignIn.Other), and the variables of the
// agent's that a login shell had (shellNames).
type loginAnswer struct {
	login HostLogin // usable, ended or unknown
	mark  string
	dir   string
	other OtherSignIn
	names []string
}

// LoginCheck keeps what the check of this machine's login said, or that it said
// nothing, for all the builds of one spawn (SpawnSpec.LoginCheck).
type LoginCheck struct{ said *loginAnswer }

// given is the answer of a check in scope once the sign-ins in aside are set
// aside (account.Personal.LoginAside). A check cannot tell a refused sign-in from
// a working one: measured on Claude Code 2.1.354, `auth status` says loggedIn for
// an access token that expired and that nothing can renew. The mark says which
// sign-in it is, however it was reached. Without an answer there is only the
// scope to go by, and the person's choice in it stands: it is dropped when
// another sign-in is seen (noteSignIn).
func (a loginAnswer) given(scope string, aside map[string]string) HostLogin {
	switch a.login {
	case HostLoginUnknown:
		if aside[scope] != "" {
			return HostLoginAside
		}
	case HostLoginUsable:
		for _, mark := range aside {
			if mark != "" && mark == a.mark {
				return HostLoginAside
			}
		}
	}
	return a.login
}

// SignIn is which sign-in of this machine a Host session of a project has.
type SignIn struct {
	Login HostLogin `json:"login"` // usable, ended or unknown
	// Scope is where the project's agent looks for it, Mark the sign-in of a
	// usable answer (account.Personal.LoginAside). Both are digests.
	Scope string `json:"scope,omitempty"`
	Mark  string `json:"mark,omitempty"`
	// Other says that it is not the login that signs the session in, or that the
	// session can go to another address with it. The saved token is not for those.
	Other OtherSignIn `json:"other"`
}

// loginScope is a digest of what leads a Host session of cfg to its sign-in: the
// program as the project names it, the login shell (its files can set the next
// two) and the variables for the folder. Never PATH: it is another one whenever
// CuliBox was started from another terminal.
func loginScope(cfg config.AgentConfig, env map[string]string) string {
	h := sha256.New()
	for _, v := range []string{cfg.Bin, cfg.BasePolicy(), env["HOME"], env[claudeConfigDir]} {
		h.Write([]byte(v + "\x00")) // none can hold a NUL
	}
	return hex.EncodeToString(h.Sum(nil))
}

// loginMark is a digest of what tells one sign-in from the next in the check's
// answer: who, how, in which folder, and until when it can be renewed. A digest,
// because it is written down and the answer names the person's email.
func loginMark(answer map[string]any) string {
	h := sha256.New()
	for _, k := range []string{"authMethod", "email", "orgId", "configDirectory", "loginExpiresAt"} {
		v, _ := json.Marshal(answer[k])
		fmt.Fprintf(h, "%s=%s\x00", k, v)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// addDefaultToken puts the default account's box token into a session's
// finished env, as the last resort: a credential already there wins. A box
// gets it and refuses when it cannot be read, as for a named account. A Host
// session gets it only when its own sign-in has ended or was set aside, and is
// never refused; nor when its settings, read for its folder cwd and arguments
// args, give it another sign-in or can send the token to another address.
// The login is asked first, so a usable one costs no store read. guard is what a
// session on the login shell that got the token goes through before its command
// (shellGuard), nil for any other.
func (l *AgentLauncher) addDefaultToken(cfg config.AgentConfig, acct account.Resolved, boxed bool, spec SpawnSpec, args []string, env map[string]string, names *SpawnEnvNames) (guard []string, err error) {
	if acct.TokenSecret == "" || hasCredential(env) {
		return nil, nil
	}
	if !boxed {
		a := l.spawnLogin(cfg, env, spec, acct.LoginAside)
		if a.login != HostLoginEnded && a.login != HostLoginAside {
			return nil, nil
		}
		if o := firstOther(settingsSignIn(env, a.dir, spec.Cwd, args), a.other); o.Kind != "" {
			log.Printf("launcher: the default account's token is not given to this Host session: its Claude settings can sign it in, or send it, elsewhere (%s, %s in %s)", o.Kind, cmp.Or(o.Name, "?"), cmp.Or(o.Where, "?"))
			return nil, nil
		}
		if cfg.BasePolicy() == config.BaseLogin {
			guard = shellGuard(a.names, env, spec.Cwd)
		}
	}
	v, ok, err := l.resolveAccountToken(acct.Account)
	switch {
	case err != nil && boxed:
		if locked := storeLocked(acct.TokenSecret, err); locked != nil {
			return nil, locked
		}
		return nil, fmt.Errorf("launcher: account %q: resolving token secret %s: %w", acct.Name, acct.TokenSecret, err)
	case err != nil:
		log.Printf("launcher: the default account's token could not be read, so this Host session starts without it: %v", err)
	case !ok || v == "":
		log.Printf("launcher: no value is saved for the default account's token, so this session starts without it")
	default:
		env[account.TokenEnv] = v
		names.AccountToken = true
		return guard, nil
	}
	return nil, nil
}

// claudeConfigDir names the folder Claude Code keeps its sign-in in; without it
// that is .claude in HOME.
const claudeConfigDir = "CLAUDE_CONFIG_DIR"

// ownConfigDir reports whether the project, not the session's base env, says
// which folder that is, by its env, an option or a secret. The sign-in there is
// another one than the default account's, whose folder the base names, also when
// the daemon itself was started with the variable. CLAUDE_CONFIG_DIR in the
// project's env counts whatever its value; a HOME only when it is another one.
func ownConfigDir(cfg config.AgentConfig, base, env map[string]string) bool {
	if _, named := cfg.Env[claudeConfigDir]; named {
		return true
	}
	was, had := base[claudeConfigDir]
	dir, has := env[claudeConfigDir]
	return has != had || dir != was || dir == "" && env["HOME"] != base["HOME"]
}

// notClaudeCredential are the names account.IsAuthEnv covers that can neither
// sign Claude in nor route it elsewhere: config folder pointers (ownConfigDir
// looks at Claude's), other tools' keys and identity hints. Any other name it
// covers, a later one too, counts.
var notClaudeCredential = map[string]bool{
	claudeConfigDir: true, "CODEX_HOME": true,
	"OPENAI_API_KEY": true, "CLOUDSDK_AUTH_ACCESS_TOKEN": true,
	"CLAUDE_CODE_ACCOUNT_UUID": true, "CLAUDE_CODE_ORGANIZATION_UUID": true,
	"CLAUDE_CODE_USER_EMAIL": true, "CLAUDE_CODE_ACCOUNT_TAGGED_ID": true,
	"CLAUDE_CODE_SUBSCRIPTION_TYPE": true, "CLAUDE_CODE_RATE_LIMIT_TIER": true,
	// Switches people keep in their settings: tools, a header without a
	// credential in it, API features, logging, how long a helper's key lasts.
	"CLAUDE_CODE_USE_NATIVE_FILE_SEARCH": true, "CLAUDE_CODE_USE_POWERSHELL_TOOL": true,
	"CLAUDE_CODE_ATTRIBUTION_HEADER": true, "ANTHROPIC_BETAS": true, "ANTHROPIC_LOG": true,
	"CLAUDE_CODE_API_KEY_HELPER_TTL_MS": true, "CLAUDE_CODE_CUSTOM_HEADERS_HELPER_TTL_MS": true,
	"CLAUDE_CODE_OTEL_HEADERS_HELPER_DEBOUNCE_MS": true,
	// One more model to pick, and how the agent connects, not where to.
	"ANTHROPIC_CUSTOM_MODEL_OPTION": true, "ANTHROPIC_CUSTOM_MODEL_OPTION_NAME": true,
	"ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION": true, "ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION": true,
	"CLAUDE_CODE_CERT_STORE": true, "CLAUDE_CODE_CLIENT_CERT": true, "CLAUDE_CODE_CLIENT_KEY": true,
}

// claudeCredentialEnv reports whether a variable of this name signs Claude in
// or routes it elsewhere.
func claudeCredentialEnv(name string) bool {
	return !notClaudeCredential[name] && account.IsAuthEnv(name)
}

// hasCredential reports whether env already carries such a variable with a
// value.
func hasCredential(env map[string]string) bool {
	for k, v := range env {
		if v != "" && claudeCredentialEnv(k) {
			return true
		}
	}
	return false
}

// loginArgv is the check as a Host session of cfg with env in the folder cwd would
// start the agent, and the folder to start it in: a base=login profile goes through
// the login shell, whose rc files may export a credential, also one they find in that
// folder. The agent itself always runs in the home folder, never the workspace: a
// project's apiKeyHelper must not run before Claude's trust question.
func (l *AgentLauncher) loginArgv(cfg config.AgentConfig, env map[string]string, cwd string) (argv []string, dir string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, "", err
	}
	if dir = home; cwd != "" && cfg.BasePolicy() == config.BaseLogin {
		dir = cwd
	}
	argv, err = l.argv(cfg, statusCommand(cfg, env, dir, home), env["PATH"], false)
	if err == nil && cfg.BasePolicy() == config.BaseLogin {
		argv = shellCheck(argv)
	}
	return argv, dir, err
}

// spawnLogin is the check for the spawn spec: what an earlier build of it was told,
// else the answer of the same command and env from a few seconds ago, else that of a
// run, for which it waits loginStatusTimeout or loginShellTimeout at most. Its login
// is given for aside, the default account's LoginAside. Without an answer nobody
// knows what a login shell's files set.
func (l *AgentLauncher) spawnLogin(cfg config.AgentConfig, env map[string]string, spec SpawnSpec, aside map[string]string) (a loginAnswer) {
	if c := spec.LoginCheck; c != nil {
		if c.said != nil {
			return *c.said
		}
		defer func() { c.said = &a }()
	}
	argv, from, err := l.loginArgv(cfg, env, spec.Cwd)
	if err != nil {
		return loginAnswer{login: HostLoginUnknown}
	}
	env = maps.Clone(env) // the check can outlast this start, which goes on to change its own
	envs := envSlice(env)
	scope := loginScope(cfg, env)
	patience := loginStatusTimeout
	if cfg.BasePolicy() == config.BaseLogin {
		patience = loginShellTimeout
	}
	a = l.recent.ask(loginKey(argv, envs, from), patience, func() loginAnswer {
		a := l.hostLogin(cfg, argv, env, from)
		l.noteSignIn(scope, aside[scope], a)
		return a
	})
	if a.login == HostLoginUnknown && cfg.BasePolicy() == config.BaseLogin {
		a.other = OtherSignIn{Kind: OtherUnknown, Where: shellFiles}
	}
	a.login = a.given(scope, aside)
	return a
}

// noteSignIn drops the mark was (as read before the check that said a) once a
// says another login is there: the person signed in again, so nothing is set
// aside any more, also for a later check that does not answer. An API key or a
// token in the settings is no login: the one set aside is back once that is gone.
func (l *AgentLauncher) noteSignIn(scope, was string, a loginAnswer) {
	if was == "" || a.login != HostLoginUsable || a.mark == was || a.other.Kind != "" {
		return
	}
	l.mu.RLock()
	st, ok := l.accounts.(interface {
		DropLoginAside(scope, mark string) (dropped bool, err error)
	})
	over := l.asideOver
	l.mu.RUnlock()
	if !ok {
		return
	}
	dropped, err := st.DropLoginAside(scope, was)
	if err != nil {
		log.Printf("launcher: the sign-in that was set aside could not be taken off the list: %v", err)
	}
	if dropped && over != nil {
		over()
	}
}

// SetLoginAsideOver installs what is told that a sign-in set aside is used again
// because the person signed in again. Call at boot.
func (l *AgentLauncher) SetLoginAsideOver(f func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asideOver = f
}

// hostLogin runs a check that loginArgv composed, from its folder. It gets its own
// session, so its whole process group can be killed and an interactive login shell
// is not stopped for touching the daemon's terminal from the background.
func (l *AgentLauncher) hostLogin(cfg config.AgentConfig, argv []string, env map[string]string, from string) loginAnswer {
	none := loginAnswer{login: HostLoginUnknown}
	ctx, cancel := context.WithTimeout(context.Background(), loginCheckLimit)
	defer cancel()
	out := &headBuffer{max: loginStatusMax}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout = from, envSlice(env), out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 500 * time.Millisecond // a child that left the group may hold the pipe
	if err := cmd.Start(); err != nil {
		return none
	}
	_ = cmd.Wait() // the exit status says nothing: an ended login exits 1
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if ctx.Err() != nil {
		return none
	}
	if cfg.BasePolicy() != config.BaseLogin {
		return parseHostLogin(out.buf.Bytes())
	}
	names, other, answer := shellNames(out.buf.Bytes(), env)
	a := parseHostLogin(answer)
	a.names, a.other = names, firstOther(other, a.other)
	return a
}

// headBuffer keeps the first max bytes and takes the rest without complaint.
type headBuffer struct {
	buf bytes.Buffer
	max int
}

func (h *headBuffer) Write(p []byte) (int, error) {
	h.buf.Write(p[:min(len(p), h.max-h.buf.Len())])
	return len(p), nil
}

// parseHostLogin reads the first JSON object in out with a boolean loggedIn: the
// program can be a wrapper that prints around it.
func parseHostLogin(out []byte) loginAnswer {
	for i := 0; i < len(out); i++ {
		if out[i] != '{' {
			continue
		}
		var m map[string]any
		dec := json.NewDecoder(bytes.NewReader(out[i:]))
		if dec.Decode(&m) != nil {
			continue
		}
		if in, ok := m["loggedIn"].(bool); ok {
			dir, _ := m["configDirectory"].(string)
			if in {
				return loginAnswer{login: HostLoginUsable, mark: loginMark(m), dir: dir, other: signInMethod(m)}
			}
			return loginAnswer{login: HostLoginEnded, dir: dir}
		}
		i += int(dec.InputOffset()) - 1
	}
	return loginAnswer{login: HostLoginUnknown}
}

// loginCache is DefaultHostLogin's last answer and the run in flight.
type loginCache struct {
	mu      sync.Mutex
	answer  loginAnswer // usable or ended; no word when there never was one
	at      time.Time
	running chan struct{} // closed when the run ends; nil when none runs
}

// DefaultHostLogin is the default account's Host sign-in, for the UI, never for
// a session start: one run at a time, its answer kept for a minute. A caller
// whose ctx ends first gets the last answer there was and checking true: the run
// goes on, and asking again soon gives its answer. A run without an answer
// changes nothing. HostLoginUnknown is said only when there never was one.
func (l *AgentLauncher) DefaultHostLogin(ctx context.Context) (answer HostLogin, checking bool) {
	scope, env, ask := l.defaultCheck()
	aside := l.loginAside()
	was := aside[scope]
	c := &l.login
	c.mu.Lock()
	if c.answer.login != "" && younger(c.at, loginStatusTTL) {
		defer c.mu.Unlock()
		return c.answer.onHost(scope, aside), false
	}
	done := c.running
	if done == nil {
		done = make(chan struct{})
		c.running = done
		began := time.Now()
		go func() {
			answer := ask()
			l.noteSignIn(scope, was, answer)
			answer.other = firstOther(settingsSignIn(env, answer.dir, "", nil), answer.other)
			c.mu.Lock()
			if c.running = nil; answer.login != HostLoginUnknown {
				c.answer, c.at = answer, began
			}
			c.mu.Unlock()
			close(done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		checking = true
	}
	aside = l.loginAside() // the check can have dropped one
	c.mu.Lock()
	defer c.mu.Unlock()
	last := c.answer
	last.login = cmp.Or(last.login, HostLoginUnknown)
	return last.onHost(scope, aside), checking
}

// onHost is given, and HostLoginElsewhere when the token is not used then.
func (a loginAnswer) onHost(scope string, aside map[string]string) HostLogin {
	in := a.given(scope, aside)
	if a.other.Kind != "" && (in == HostLoginEnded || in == HostLoginAside) {
		return HostLoginElsewhere
	}
	return in
}

// loginAside is the default account's LoginAside now.
func (l *AgentLauncher) loginAside() map[string]string {
	acct, err := l.defaultAccount()
	if err != nil {
		return nil
	}
	return acct.LoginAside
}

// defaultAccount is the default account's token pointer and LoginAside, as the
// account store has them. It waits for no lock of that store when it can answer
// without one, as the real one does: a memory merge holds it for long.
func (l *AgentLauncher) defaultAccount() (account.Resolved, error) {
	l.mu.RLock()
	r := l.accounts
	l.mu.RUnlock()
	if r == nil {
		return account.Resolved{}, account.ErrUnknown
	}
	if st, ok := r.(interface{ Personal() account.Personal }); ok {
		p := st.Personal()
		return account.Resolved{Account: account.Account{Name: account.Default, TokenSecret: p.TokenSecret}, IsDefault: true, LoginAside: p.LoginAside}, nil
	}
	return r.Resolve(account.Default)
}

// ErrLoginUnknown: the agent did not say which sign-in this machine has, or said
// it has none, so there is nothing to set aside.
var ErrLoginUnknown = errors.New("Claude did not answer which login this machine has, so nothing was changed; try again in a moment")

// SavedToken says whether the default account's token can stand in for this
// machine's own sign-in right now: nil, ErrStoreLocked or ErrStoreUnavailable,
// ErrAccountNoToken, or another error of the source it is kept in. It decrypts
// nothing. That source can be the system's keychain, which has no time limit.
func (l *AgentLauncher) SavedToken() error {
	acct, err := l.defaultAccount()
	if err != nil {
		return err
	}
	if acct.TokenSecret == "" {
		return ErrAccountNoToken
	}
	_, ok, err := l.readAccountToken(acct.Account, checkPresent)
	if err != nil {
		if locked := storeLocked(acct.TokenSecret, err); locked != nil {
			return locked
		}
		return err
	}
	if !ok {
		return ErrAccountNoToken
	}
	return nil
}

// SignIn asks which sign-in of this machine a Host session started as spec (its
// Agent, Cwd and Options) has: now, not from an answer kept from before, and for
// loginCheckLimit at most.
func (l *AgentLauncher) SignIn(spec SpawnSpec) SignIn {
	cfg, ok := l.agent(spec.Agent)
	if !ok || !HasLoginStatus(cfg.Bin) {
		return SignIn{Login: HostLoginUnknown}
	}
	scope, env, ask := l.loginCheck(cfg, cfg.Env, spec.Cwd)
	a := ask()
	l.recent.forget() // a start from here on is not to go by what was true before
	args := l.applyOptionFlags(config.StripBoxOnly(l.optionDefs, l.mergeOptions(cfg, spec)), slices.Clone(cfg.Args))
	return SignIn{Login: a.login, Scope: scope, Mark: a.mark, Other: firstOther(settingsSignIn(env, a.dir, spec.Cwd, args), a.other)}
}

// SetLoginAside sets the usable sign-in in aside for the saved token: the Host
// sessions of the default account that have it and start from here on get the
// token, until another sign-in is there or the person takes this one back
// (account.Store.ClearLoginAside).
func (l *AgentLauncher) SetLoginAside(in SignIn) error {
	if in.Other.Kind != "" {
		return ErrOtherSignIn
	}
	if in.Login != HostLoginUsable || in.Scope == "" || in.Mark == "" {
		return ErrLoginUnknown
	}
	l.mu.RLock()
	st, ok := l.accounts.(interface {
		SetLoginAside(scope, mark string) error
	})
	l.mu.RUnlock()
	if !ok {
		return account.ErrUnknown
	}
	if err := st.SetLoginAside(in.Scope, in.Mark); err != nil {
		if errors.Is(err, account.ErrNoToken) {
			return ErrAccountNoToken
		}
		return err
	}
	l.recent.forget() // an answer from before says nothing about this one
	return nil
}

// loginCheck is the check a Host session of cfg in cwd would make, with the env it
// gets from its base and own (its project's, never a secret), its scope and that env.
func (l *AgentLauncher) loginCheck(cfg config.AgentConfig, own map[string]string, cwd string) (scope string, env map[string]string, ask func() loginAnswer) {
	env = l.sessionBaseEnv(cfg.BasePolicy())
	if _, ok := env["TERM"]; !ok {
		env["TERM"] = "xterm-256color"
	}
	maps.Copy(env, own)
	stripBoxOnlyEnv(env)
	argv, from, err := l.loginArgv(cfg, env, cwd)
	if err != nil {
		return "", env, func() loginAnswer { return loginAnswer{login: HostLoginUnknown} }
	}
	return loginScope(cfg, env), env, func() loginAnswer { return l.hostLogin(cfg, argv, env, from) }
}

// defaultCheck is loginCheck for the first agent that can answer, with nothing of
// its project or a folder: what a Host session of a plain one gets.
func (l *AgentLauncher) defaultCheck() (scope string, env map[string]string, ask func() loginAnswer) {
	l.mu.RLock()
	var cfg config.AgentConfig
	found := false
	for _, name := range l.order {
		if a := l.agents[name]; HasLoginStatus(a.Bin) {
			cfg, found = a, true
			break
		}
	}
	l.mu.RUnlock()
	if !found {
		return "", nil, func() loginAnswer { return loginAnswer{login: HostLoginUnknown} }
	}
	return l.loginCheck(cfg, nil, "")
}

// recentLogins are spawnLogin's last answers and the runs in flight. A key is a
// digest: the env holds secrets and is never kept.
type recentLogins struct {
	mu      sync.Mutex
	answers map[[sha256.Size]byte]recentLogin
	running map[[sha256.Size]byte]*loginRun
}

type recentLogin struct {
	answer loginAnswer // usable or ended
	at     time.Time   // when its check began
}

// loginRun is one check in flight. answer is unknown until it ends.
type loginRun struct {
	at     time.Time
	done   chan struct{}
	answer loginAnswer // guarded by recentLogins.mu
}

// loginKey is a digest of one command, env (sorted, as envSlice gives it) and the
// folder it starts in.
func loginKey(argv, env []string, dir string) [sha256.Size]byte {
	h := sha256.New()
	fmt.Fprintf(h, "%d\x00%s\x00", len(argv), dir) // where the env begins
	for _, list := range [][]string{argv, env} {
		for _, v := range list {
			h.Write([]byte(v + "\x00")) // neither can hold a NUL
		}
	}
	return [sha256.Size]byte(h.Sum(nil))
}

// younger reports whether at is less than d ago, by the clock on the wall too:
// the monotonic one can stand still while the machine sleeps. A time in the
// wall clock's future is not.
func younger(at time.Time, d time.Duration) bool {
	wall := time.Now().Round(0).Sub(at.Round(0))
	return time.Since(at) < d && wall >= 0 && wall < d
}

// ask is the answer for key: a recent one, else that of run, waited for until
// patience after it began. One run per key goes at a time, and it goes
// on when nobody waits, so the next one who asks can have its answer.
func (r *recentLogins) ask(key [sha256.Size]byte, patience time.Duration, run func() loginAnswer) loginAnswer {
	r.mu.Lock()
	if a, ok := r.answers[key]; ok && younger(a.at, loginReuseTTL) {
		r.mu.Unlock()
		return a.answer
	}
	c := r.running[key]
	if c == nil {
		c = &loginRun{at: time.Now(), done: make(chan struct{}), answer: loginAnswer{login: HostLoginUnknown}}
		if r.running == nil {
			r.running = map[[sha256.Size]byte]*loginRun{}
		}
		r.running[key] = c
		go func() {
			answer := run()
			r.mu.Lock()
			delete(r.running, key)
			if answer.login != HostLoginUnknown && younger(c.at, loginReuseTTL) {
				r.put(key, answer, c.at)
				c.answer = answer
			}
			r.mu.Unlock()
			close(c.done)
		}()
	}
	left := patience - time.Since(c.at)
	r.mu.Unlock()
	wait := time.NewTimer(left)
	defer wait.Stop()
	select {
	case <-c.done:
	case <-wait.C:
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return c.answer
}

// forget drops the answers kept.
func (r *recentLogins) forget() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.answers)
}

// put keeps at most loginReuseMax answers: the old ones go first, and all of
// them when none is old, which only costs a new check. at is when the check
// began. The caller holds mu.
func (r *recentLogins) put(key [sha256.Size]byte, answer loginAnswer, at time.Time) {
	if r.answers == nil {
		r.answers = map[[sha256.Size]byte]recentLogin{}
	}
	if len(r.answers) >= loginReuseMax {
		maps.DeleteFunc(r.answers, func(_ [sha256.Size]byte, a recentLogin) bool { return !younger(a.at, loginReuseTTL) })
	}
	if len(r.answers) >= loginReuseMax {
		clear(r.answers)
	}
	r.answers[key] = recentLogin{answer, at}
}

// ConfigDirFor is the config folder a Host start of spec on the default account
// reads, as far as it is known before Build, which alone reads secrets. "" when
// the project says which folder that is (ownConfigDir), a secret by its name.
func (l *AgentLauncher) ConfigDirFor(spec SpawnSpec) string {
	cfg, ok := l.agent(spec.Agent)
	if !ok || slices.Contains(cfg.Secrets, claudeConfigDir) || slices.Contains(cfg.Secrets, "HOME") {
		return ""
	}
	base := l.sessionBaseEnv(cfg.BasePolicy())
	env := maps.Clone(base)
	maps.Copy(env, cfg.Env)
	l.applyOptionEnv(config.StripBoxOnly(l.optionDefs, l.mergeOptions(cfg, spec)), env)
	if ownConfigDir(cfg, base, env) {
		return ""
	}
	if dir := env[claudeConfigDir]; dir != "" {
		return dir
	}
	if env["HOME"] == "" {
		return ""
	}
	return filepath.Join(env["HOME"], ".claude")
}

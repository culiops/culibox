package launcher

// This file is the launcher's `login status` capability (one-agent rule): the
// agent says whether its own sign-in works, and the default account's box token
// stands in on Host only when it says it does not. CuliBox reads no credential
// file and no Keychain item to decide that.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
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
	// HostLoginUnknown: no answer (missing, failing or slow). Treated as before
	// the check existed: the session starts without the box token.
	HostLoginUnknown HostLogin = "unknown"
)

const (
	loginStatusTimeout = 3 * time.Second
	loginStatusTTL     = time.Minute
	loginStatusMax     = 64 << 10

	// A Host session with bindings is built twice in one spawn: the second
	// build takes the first one's answer.
	loginReuseTTL = 10 * time.Second
	loginReuseMax = 32
)

// HasLoginStatus is the capability "`<bin> auth status --json` says whether the
// sign-in is usable". Claude only: enable it for another CLI when it has that.
func HasLoginStatus(bin string) bool { return IsClaudeBin(bin) }

// addDefaultToken puts the default account's box token into a session's
// finished env, as the last resort: a credential already there wins. A box
// gets it and refuses when it cannot be read, as for a named account. A Host
// session gets it only when its own sign-in has ended, and is never refused.
// The login is asked first, so a usable one costs no store read.
func (l *AgentLauncher) addDefaultToken(cfg config.AgentConfig, acct account.Resolved, boxed bool, env map[string]string, names *SpawnEnvNames) error {
	if acct.TokenSecret == "" || hasCredential(env) {
		return nil
	}
	if !boxed && l.spawnLogin(cfg, env) != HostLoginEnded {
		return nil
	}
	v, ok, err := l.resolveAccountToken(acct.Account)
	switch {
	case err != nil && boxed:
		if locked := storeLocked(acct.TokenSecret, err); locked != nil {
			return locked
		}
		return fmt.Errorf("launcher: account %q: resolving token secret %s: %w", acct.Name, acct.TokenSecret, err)
	case err != nil:
		log.Printf("launcher: the default account's token could not be read, so this Host session starts without it: %v", err)
	case !ok || v == "":
		log.Printf("launcher: no value is saved for the default account's token, so this session starts without it")
	default:
		env[account.TokenEnv] = v
		names.AccountToken = true
	}
	return nil
}

// notClaudeCredential are the names account.IsAuthEnv covers that can neither
// sign Claude in nor route it elsewhere: config folder pointers, other tools'
// keys and identity hints. Any other name it covers, a later one too, counts.
var notClaudeCredential = map[string]bool{
	"CLAUDE_CONFIG_DIR": true, "CODEX_HOME": true,
	"OPENAI_API_KEY": true, "CLOUDSDK_AUTH_ACCESS_TOKEN": true,
	"CLAUDE_CODE_ACCOUNT_UUID": true, "CLAUDE_CODE_ORGANIZATION_UUID": true,
	"CLAUDE_CODE_USER_EMAIL": true, "CLAUDE_CODE_ACCOUNT_TAGGED_ID": true,
	"CLAUDE_CODE_SUBSCRIPTION_TYPE": true, "CLAUDE_CODE_RATE_LIMIT_TIER": true,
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

// loginArgv is the check as a Host session of cfg with env would start the
// agent: a base=login profile goes through the login shell, whose rc files may
// export a credential.
func (l *AgentLauncher) loginArgv(cfg config.AgentConfig, env map[string]string) ([]string, error) {
	return l.argv(cfg, []string{cfg.Bin, "auth", "status", "--json"}, env["PATH"], false)
}

// spawnLogin is the check for a spawn: the answer of the same command and env
// from a few seconds ago, else a new run. Two spawns that ask at once both run
// it.
func (l *AgentLauncher) spawnLogin(cfg config.AgentConfig, env map[string]string) HostLogin {
	argv, err := l.loginArgv(cfg, env)
	if err != nil {
		return HostLoginUnknown
	}
	envs := envSlice(env)
	key := loginKey(argv, envs)
	if answer, ok := l.recent.get(key); ok {
		return answer
	}
	answer := l.hostLogin(argv, envs)
	l.recent.put(key, answer)
	return answer
}

// hostLogin runs a composed check. It runs in the home folder, never the
// workspace: a project's apiKeyHelper must not run before Claude's trust
// question. It gets its own session, so its whole process group can be killed
// and an interactive login shell is not stopped for touching the daemon's
// terminal from the background.
func (l *AgentLauncher) hostLogin(argv, env []string) HostLogin {
	home, err := os.UserHomeDir()
	if err != nil {
		return HostLoginUnknown
	}
	ctx, cancel := context.WithTimeout(context.Background(), loginStatusTimeout)
	defer cancel()
	out := &headBuffer{max: loginStatusMax}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout = home, env, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 500 * time.Millisecond // a child that left the group may hold the pipe
	if err := cmd.Start(); err != nil {
		return HostLoginUnknown
	}
	_ = cmd.Wait() // the exit status says nothing: an ended login exits 1
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if ctx.Err() != nil {
		return HostLoginUnknown
	}
	return parseHostLogin(out.buf.Bytes())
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

// parseHostLogin reads the first JSON object in out with a boolean loggedIn: a
// login shell's rc files may print around it.
func parseHostLogin(out []byte) HostLogin {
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
			if in {
				return HostLoginUsable
			}
			return HostLoginEnded
		}
		i += int(dec.InputOffset()) - 1
	}
	return HostLoginUnknown
}

// loginCache is DefaultHostLogin's last answer and the run in flight.
type loginCache struct {
	mu      sync.Mutex
	answer  HostLogin
	at      time.Time
	running chan struct{} // closed when the run ends; nil when none runs
}

// DefaultHostLogin is the default account's Host sign-in, for the UI: one run
// at a time, its answer kept for a minute. A caller whose ctx ends first gets
// HostLoginUnknown; the run goes on and fills the cache.
func (l *AgentLauncher) DefaultHostLogin(ctx context.Context) HostLogin {
	c := &l.login
	c.mu.Lock()
	if c.answer != "" && time.Since(c.at) < loginStatusTTL {
		defer c.mu.Unlock()
		return c.answer
	}
	done := c.running
	if done == nil {
		done = make(chan struct{})
		c.running = done
		go func() {
			answer := l.askDefaultLogin()
			c.mu.Lock()
			c.answer, c.at, c.running = answer, time.Now(), nil
			c.mu.Unlock()
			close(done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-done:
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.answer
	case <-ctx.Done():
		return HostLoginUnknown
	}
}

// askDefaultLogin asks the first agent that can answer, with the env a Host
// session of it would get from its base alone: no project env or secrets.
func (l *AgentLauncher) askDefaultLogin() HostLogin {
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
		return HostLoginUnknown
	}
	env := l.sessionBaseEnv(cfg.BasePolicy())
	if _, ok := env["TERM"]; !ok {
		env["TERM"] = "xterm-256color"
	}
	stripBoxOnlyEnv(env)
	argv, err := l.loginArgv(cfg, env)
	if err != nil {
		return HostLoginUnknown
	}
	return l.hostLogin(argv, envSlice(env))
}

// recentLogins are spawnLogin's last answers. A key is a digest: the env holds
// secrets and is never kept.
type recentLogins struct {
	mu      sync.Mutex
	answers map[[sha256.Size]byte]recentLogin
}

type recentLogin struct {
	answer HostLogin
	at     time.Time
}

// loginKey is a digest of one command and env (sorted, as envSlice gives it).
func loginKey(argv, env []string) [sha256.Size]byte {
	h := sha256.New()
	fmt.Fprintf(h, "%d\x00", len(argv)) // where the env begins
	for _, list := range [][]string{argv, env} {
		for _, v := range list {
			h.Write([]byte(v + "\x00")) // neither can hold a NUL
		}
	}
	return [sha256.Size]byte(h.Sum(nil))
}

func (r *recentLogins) get(key [sha256.Size]byte) (HostLogin, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.answers[key]
	if !ok || time.Since(a.at) >= loginReuseTTL {
		return "", false
	}
	return a.answer, true
}

// put keeps at most loginReuseMax answers: the old ones go first, and all of
// them when none is old, which only costs a new check.
func (r *recentLogins) put(key [sha256.Size]byte, answer HostLogin) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.answers == nil {
		r.answers = map[[sha256.Size]byte]recentLogin{}
	}
	if len(r.answers) >= loginReuseMax {
		maps.DeleteFunc(r.answers, func(_ [sha256.Size]byte, a recentLogin) bool { return time.Since(a.at) >= loginReuseTTL })
	}
	if len(r.answers) >= loginReuseMax {
		clear(r.answers)
	}
	r.answers[key] = recentLogin{answer, time.Now()}
}

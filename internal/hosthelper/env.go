package hosthelper

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	envPrefix = "agentbox-env: "
	envUsage  = "usage: agentbox-env NAME [NAME...] -- CMD [ARGS...]\n       agentbox-env --list\n"
)

// envMain is agentbox-env:
//
//	env NAME [NAME...] -- CMD [ARGS...]   run CMD with the named tokens in its env
//	env --list                            show what is bound, never a value
//
// Nothing is asked for until it runs, and nothing runs when a token is refused or
// two of them set the same variable.
func envMain(args []string, std IO) int {
	if len(args) == 1 && args[0] == "--list" {
		return list(std)
	}
	sep := slices.Index(args, "--")
	if sep < 1 || len(args) == sep+1 || args[sep+1] == "" || repeated(args[:sep]) {
		io.WriteString(std.Stderr, envUsage)
		return 2
	}
	names, argv := args[:sep], args[sep+1:]
	toks, err := FetchSession(std.Environ, names)
	if err != nil {
		return envFail(std, err.Error())
	}
	return RunWith(envPrefix, names, toks, argv, std)
}

func envFail(std IO, msg string) int {
	fmt.Fprintf(std.Stderr, "%s%s\n", envPrefix, msg)
	return 1
}

func repeated(names []string) bool {
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			return true
		}
		seen[n] = true
	}
	return false
}

// Token is one entry as the broker returns it.
type Token struct {
	Value     string            `json:"value"`
	Env       []string          `json:"env"`
	ConfigEnv map[string]string `json:"config_env"`
}

// FetchSession asks the session's broker for each name, in order. The first one
// that fails ends it, and is named in the error, which never holds a value.
func FetchSession(environ []string, names []string) ([]Token, error) {
	if noSession(environ) {
		return nil, errors.New("not a CuliBox session with tokens (AGENTBOX_BROKER / AGENTBOX_BROKER_TOKEN unset)")
	}
	toks := make([]Token, 0, len(names))
	for _, name := range names {
		tok, err := fetchToken(environ, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		toks = append(toks, tok)
	}
	return toks, nil
}

func fetchToken(environ []string, name string) (Token, error) {
	body := quote(struct {
		Name string `json:"name"`
	}{name})
	status, text, err := post(environ, "/v1/static/token", body, envTimeout(environ))
	if err != nil {
		return Token{}, err
	}
	if status != 200 {
		return Token{}, errors.New(brokerMessage(text, status))
	}
	reply, _ := parseJSON(text)
	tok := Token{ConfigEnv: map[string]string{}}
	tok.Value, _ = field(reply, "value").(string)
	env, _ := field(reply, "env").([]any)
	if tok.Value == "" || len(env) == 0 {
		return Token{}, errNoToken
	}
	for _, k := range env {
		tok.Env = append(tok.Env, str(k))
	}
	cfg, _ := field(reply, "config_env").(map[string]any)
	for k, v := range cfg {
		tok.ConfigEnv[k] = str(v)
	}
	return tok, nil
}

// envTimeout is how long the broker may be silent: 10 s, or less when
// AGENTBOX_ENV_TIMEOUT_MS (tests only) says so. Anything that is not a positive
// number of milliseconds is ignored.
func envTimeout(environ []string) time.Duration {
	const def = 10 * time.Second
	ms, err := strconv.ParseFloat(strings.TrimSpace(getenv(environ, "AGENTBOX_ENV_TIMEOUT_MS")), 64)
	if err != nil || math.IsNaN(ms) || math.IsInf(ms, 0) || ms <= 0 || ms >= 10000 {
		return def
	}
	return time.Duration(ms * float64(time.Millisecond))
}

// RunWith runs argv with the tokens added to environ, stdio passed through,
// INT/TERM/QUIT/HUP forwarded; it returns the child's code, 128+n for a signal,
// 127 when it cannot run, 1 when two tokens set one variable. Messages go to
// io.Stderr with prefix ("agentbox-env: ").
func RunWith(prefix string, names []string, toks []Token, argv []string, io IO) int {
	environ, ok := withTokens(prefix, names, toks, io)
	if !ok {
		return 1
	}
	code, err := run(argv, environ, io, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP)
	if err != nil {
		fmt.Fprintf(io.Stderr, "%scannot run %s (%s)\n", prefix, argv[0], err)
	}
	return code
}

// withTokens is io.Environ with the tokens' variables added after it; false, with
// the message written, when two tokens set one variable.
func withTokens(prefix string, names []string, toks []Token, io IO) ([]string, bool) {
	owner := map[string]string{}
	environ := childEnv(io.Environ)
	for i, tok := range toks {
		config := slices.Sorted(maps.Keys(tok.ConfigEnv)) // one order, so one message
		for _, k := range slices.Concat(tok.Env, config) {
			if first, taken := owner[k]; taken {
				fmt.Fprintf(io.Stderr, "%s%s and %s both set %s; name one\n", prefix, first, names[i], k)
				return nil, false
			}
			owner[k] = names[i]
		}
		for _, k := range config {
			environ = append(environ, k+"="+tok.ConfigEnv[k])
		}
		for _, k := range tok.Env {
			environ = append(environ, k+"="+tok.Value)
		}
	}
	return environ, true
}

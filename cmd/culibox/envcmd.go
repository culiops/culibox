package main

// `culibox env [-project <name>] <token>... -- <command>` runs a command with a
// Host project's tokens in its environment, for a script started by hand or by a
// schedule. It does not stay as the command's parent: it replaces itself with
// it. Inside a session it uses that session's credentials, as agentbox-env
// does; else it asks the running CuliBox on the command's socket, which picks
// the project and audits each token. It moves no data root, writes no file and
// prints no value.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hosthelper"
	"github.com/culiops/culibox/internal/vmshares"
)

// envArgs is what `culibox env` was asked for.
type envArgs struct {
	Project string   // "" = the project whose folder holds the current one
	Names   []string // the tokens, in the order given
	Command []string // everything after the first "--", untouched
}

// maxEnvTokens is the broker's limit for one request on the command's socket. It
// is checked here, for a session too, so that the message says what is wrong.
const maxEnvTokens = 16

const envNeeds = "env needs [-project <name>] [-config <path>] <token> [<token>...] -- <command> [args...], with the flags before the first token"

// parseEnvArgs reads argv after "env". It has its own flags, so that no other
// command learns -project.
func parseEnvArgs(argv []string) (cliArgs, error) {
	sep := slices.Index(argv, "--")
	if sep < 0 || len(argv) == sep+1 || argv[sep+1] == "" {
		return cliArgs{}, errors.New(envNeeds)
	}
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", "", "path to config file")
	project := fs.String("project", "", "the project whose tokens these are")
	if err := fs.Parse(argv[:sep]); err != nil {
		return cliArgs{}, err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["project"] && *project == "" { // -project "$EMPTY" must not fall back to the folder's
		return cliArgs{}, errors.New("-project needs a name")
	}
	names := fs.Args()
	if len(names) == 0 {
		return cliArgs{}, errors.New(envNeeds)
	}
	if len(names) > maxEnvTokens {
		return cliArgs{}, fmt.Errorf("at most %d tokens at a time", maxEnvTokens)
	}
	for i, n := range names {
		// A late flag ends here too, and so does a variable's name, which the
		// server would only call a bad request.
		if !config.ValidTokenName(n) {
			return cliArgs{}, fmt.Errorf("%q is not a token name; %s", n, envNeeds)
		}
		if slices.Contains(names[:i], n) {
			return cliArgs{}, fmt.Errorf("env: %s is named twice", n)
		}
	}
	return cliArgs{Cmd: "env", ConfigPath: *path, ConfigSet: set["config"],
		Env: &envArgs{Project: *project, Names: names, Command: argv[sep+1:]}}, nil
}

const envPrefix = "culibox env: "

func envFail(std hosthelper.IO, format string, args ...any) int {
	fmt.Fprintf(std.Stderr, envPrefix+format+"\n", args...)
	return 1
}

// environValue is key's value in environ; of two entries the last one counts, as
// it does for a child.
func environValue(environ []string, key string) string {
	for i := len(environ) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(environ[i], key+"="); ok {
			return v
		}
	}
	return ""
}

// inSession: a session's broker is named, with or without a token to it.
func inSession(environ []string) bool { return environValue(environ, "AGENTBOX_BROKER") != "" }

// envFromProcess is envCommand with this process's streams and environment.
func envFromProcess(a cliArgs) int {
	return envCommand(a, hosthelper.IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Environ: os.Environ()})
}

// envCommand is main's `env`: the config, then runEnv. In a session no config is
// read, so that a broken one cannot break a live session. Everything comes from
// std.Environ.
func envCommand(a cliArgs, std hosthelper.IO) int {
	if inSession(std.Environ) {
		return runEnv(a, config.Config{}, "", std)
	}
	get := func(key string) string { return environValue(std.Environ, key) }
	envHome, notice, err := config.HomeEnv(get)
	if err != nil {
		return envFail(std, "%v", err)
	}
	if notice != "" {
		fmt.Fprintln(std.Stderr, envPrefix+notice)
	}
	home, err := serveHome(func() (string, error) { return get("HOME"), nil })
	if err != nil {
		return envFail(std, "%v", err)
	}
	cfg, _, err := config.Resolve(a.ConfigPath, a.ConfigSet, home, get("XDG_CONFIG_HOME"), envHome)
	if err != nil {
		return envFail(std, "config: %v", err)
	}
	return runEnv(a, cfg, home, std)
}

// envExec and envUID are variables for the tests.
var (
	envExec = syscall.Exec
	envUID  = os.Getuid
)

// runEnv replaces this process with the command, which gets the tokens asked
// for. It returns only when the command did not start: 1 when the tokens are
// refused, 127 when the command cannot run.
func runEnv(a cliArgs, cfg config.Config, home string, std hosthelper.IO) int {
	ask := a.Env
	var toks []hosthelper.Token
	var err error
	if inSession(std.Environ) {
		if ask.Project != "" {
			return envFail(std, "inside a session culibox env uses that session's credentials; -project is not available here")
		}
		toks, err = hosthelper.FetchSession(std.Environ, ask.Names)
	} else {
		toks, err = fetchCommandTokens(cfg, home, std.Dir, ask)
	}
	if err != nil {
		return envFail(std, "%v", err)
	}
	return hosthelper.ExecWith(envPrefix, ask.Names, toks, ask.Command, std, envExec)
}

// stateRootFor is the data dir as the broker spells it, for its sockets: on
// darwin with symlinks resolved, as the box layer's state root is (the VM mounts
// those paths).
func stateRootFor(dataDir, goos string) string {
	if goos == "darwin" {
		return vmshares.Resolve(dataDir)
	}
	return dataDir
}

// The limits of one request. A connect is local and quick. The answer is not
// bound to be: the server resolves every project's folder first, and on a dead
// mount each can take some seconds the first time. Variables for the tests.
var (
	envDialTimeout  = 5 * time.Second
	envReplyTimeout = 60 * time.Second
)

const envNoAnswer = "CuliBox did not answer within 60 s; try again"

// envRestart ends a message about an answer that makes no sense.
const envRestart = "; restart CuliBox and try again"

// maxEnvReply bounds what is read of a reply; 16 tokens are far below it.
const maxEnvReply = 1 << 20

// fetchCommandTokens asks the running CuliBox for the tokens, on the command's
// socket. An error's text is the message for the user, and never holds a value.
func fetchCommandTokens(cfg config.Config, home, dir string, ask *envArgs) ([]hosthelper.Token, error) {
	dataDir, err := filepath.Abs(cfg.ResolvedDataDir(home))
	if err != nil {
		return nil, fmt.Errorf("data dir: %w", err)
	}
	sock := filepath.Join(stateRootFor(dataDir, runtime.GOOS), broker.CommandSockRel)
	if dir == "" {
		// A folder that was removed has no path. With -project none is needed.
		if dir, err = os.Getwd(); err != nil && ask.Project == "" {
			return nil, fmt.Errorf("the current folder: %w; name the project with -project", err)
		}
	}
	body, err := json.Marshal(broker.CommandRequest{Project: ask.Project, Cwd: dir, Names: ask.Names})
	if err != nil {
		return nil, err
	}
	// A data_dir in a shared folder lets another user put a socket there, and
	// that one would get the request and name the variables of the command. A
	// socket that cannot be looked at is left to the connect, which says why.
	if fi, err := os.Stat(sock); err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != envUID() {
			return nil, fmt.Errorf("%s does not belong to you, so culibox env does not use it", sock)
		}
	}
	c := &http.Client{
		Timeout: envReplyTimeout,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: envDialTimeout}).DialContext(ctx, "unix", sock)
			},
		},
	}
	failed := func(err error) error {
		var timed net.Error
		if errors.As(err, &timed) && timed.Timeout() {
			return errors.New(envNoAnswer)
		}
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("CuliBox is not running (no answer on %s)", sock)
		}
		// Only a socket's own error is shown: Go quotes the bytes of a reply that is
		// not HTTP, and they can hold a value.
		var op *net.OpError
		if errors.As(err, &op) {
			return fmt.Errorf("no answer from CuliBox on %s: %w", sock, op)
		}
		return fmt.Errorf("no answer from CuliBox on %s: the connection closed or the reply is not HTTP%s", sock, envRestart)
	}
	resp, err := c.Post("http://culibox/v1/command/tokens", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, failed(err)
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(io.LimitReader(resp.Body, maxEnvReply))
	if err != nil {
		return nil, failed(err)
	}
	if resp.StatusCode != http.StatusOK {
		var refused struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(text, &refused) != nil || refused.Error == "" {
			return nil, fmt.Errorf("CuliBox answered HTTP %d%s", resp.StatusCode, envRestart)
		}
		return nil, errors.New(refused.Error)
	}
	// Nothing of a reply that does not fit is shown: it can hold a value.
	var reply broker.CommandReply
	incomplete := func(t hosthelper.Token) bool { return t.Value == "" || len(t.Env) == 0 }
	if json.Unmarshal(text, &reply) != nil || len(reply.Tokens) != len(ask.Names) || slices.ContainsFunc(reply.Tokens, incomplete) {
		return nil, errors.New("CuliBox's reply does not hold the tokens asked for" + envRestart)
	}
	return reply.Tokens, nil
}

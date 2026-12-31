package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hosthelper"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/session"
)

// Nothing here reaches a real broker: every environment a test hands over is
// built from nothing, so the AGENTBOX_* variables of a session that runs the
// tests never get in.

// sockRoot is a data root short enough for a unix socket on darwin, whose
// TMPDIR is too long for one.
func sockRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func serveUnix(t *testing.T, sock string, h http.HandlerFunc) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

// fakeCommandSocket answers every request at the command's socket under root
// with status and body, and returns the requests it got.
func fakeCommandSocket(t *testing.T, root string, status int, body any) <-chan broker.CommandRequest {
	t.Helper()
	got := make(chan broker.CommandRequest, 4)
	serveUnix(t, filepath.Join(root, broker.CommandSockRel), func(w http.ResponseWriter, r *http.Request) {
		var req broker.CommandRequest
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/command/tokens" || dec.Decode(&req) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		got <- req
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body)
	})
	return got
}

func tokensReply(toks ...hosthelper.Token) broker.CommandReply {
	return broker.CommandReply{Project: "marketing", Tokens: toks}
}

func fakeToken(value string, env ...string) hosthelper.Token {
	return hosthelper.Token{Value: value, Env: env, ConfigEnv: map[string]string{}}
}

func envAsk(command []string, names ...string) cliArgs {
	return cliArgs{Cmd: "env", Env: &envArgs{Names: names, Command: command}}
}

func shell(script string, args ...string) []string {
	return append([]string{"sh", "-c", script, "sh"}, args...)
}

type envOut struct {
	code        int
	out, errOut string
	ran         *execed // nil: nothing was run
}

// execed is what culibox env would have replaced itself with.
type execed struct {
	argv, env []string
}

// get is every value of key: the command must get one.
func (e *execed) get(key string) (values []string) {
	if e == nil {
		return nil
	}
	for _, kv := range e.env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			values = append(values, v)
		}
	}
	return values
}

// refuseExec is envExec for every test that did not ask for a fake.
func refuseExec(string, []string, []string) error {
	return errors.New("a test must not replace the test process")
}

// recordExec makes envExec record the command and not run it.
func recordExec(run func() int) (code int, ran *execed) {
	old := envExec
	defer func() { envExec = old }()
	envExec = func(_ string, argv, env []string) error {
		ran = &execed{argv, env}
		return nil
	}
	code = run()
	return code, ran
}

func plainEnviron(home string) []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
}

// runEnvAt is runEnv against the data root root, outside any session.
func runEnvAt(t *testing.T, root string, a cliArgs) envOut {
	t.Helper()
	var out, errOut bytes.Buffer
	home := sockRoot(t)
	code, ran := recordExec(func() int {
		return runEnv(a, config.Config{DataDir: root}, home, hosthelper.IO{Stdout: &out, Stderr: &errOut, Environ: plainEnviron(home)})
	})
	return envOut{code, out.String(), errOut.String(), ran}
}

func runEnvCommand(a cliArgs, environ []string) envOut {
	var out, errOut bytes.Buffer
	code, ran := recordExec(func() int {
		return envCommand(a, hosthelper.IO{Stdout: &out, Stderr: &errOut, Environ: environ})
	})
	return envOut{code, out.String(), errOut.String(), ran}
}

func TestEnvCmdRunsTheCommandWithTheTokens(t *testing.T) {
	root := sockRoot(t)
	openai := fakeToken("fake-openai", "OPENAI_API_KEY")
	openai.ConfigEnv = map[string]string{"OPENAI_BASE_URL": "https://api.example.test"}
	asked := fakeCommandSocket(t, root, 200, tokensReply(openai, fakeToken("fake-gh", "GH_TOKEN", "GITHUB_TOKEN")))
	a := envAsk([]string{"true", "an arg"}, "openai", "gh")
	a.Env.Project = "marketing"

	got := runEnvAt(t, root, a)
	if got.code != 0 || got.out != "" || got.errOut != "" || got.ran == nil || !reflect.DeepEqual(got.ran.argv, []string{"true", "an arg"}) {
		t.Fatalf("got %+v", got)
	}
	for key, want := range map[string]string{"OPENAI_API_KEY": "fake-openai", "GH_TOKEN": "fake-gh", "GITHUB_TOKEN": "fake-gh", "OPENAI_BASE_URL": "https://api.example.test"} {
		if v := got.ran.get(key); !reflect.DeepEqual(v, []string{want}) {
			t.Errorf("%s = %q, want %q", key, v, want)
		}
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if req, want := <-asked, (broker.CommandRequest{Project: "marketing", Cwd: wd, Names: []string{"openai", "gh"}}); !reflect.DeepEqual(req, want) {
		t.Errorf("asked %+v, want %+v", req, want)
	}
}

// refusedEnv asks for a command that must not run.
func refusedEnv(t *testing.T, root string, names ...string) envOut {
	t.Helper()
	got := runEnvAt(t, root, envAsk([]string{"true"}, names...))
	if got.ran != nil {
		t.Errorf("the command ran: %q", got.ran.argv)
	}
	return got
}

func TestEnvCmdShowsARefusalAndRunsNothing(t *testing.T) {
	for _, c := range []struct {
		status int
		msg    string
	}{
		{403, `marketing has no token "nope"; it has openai`},
		{503, "the store is locked; unlock it in CuliBox or run: culibox store unlock"},
		{429, "this would be more than 60 tokens from marketing in a minute; wait a minute and try again"},
	} {
		root := sockRoot(t)
		fakeCommandSocket(t, root, c.status, map[string]string{"error": c.msg})
		got := refusedEnv(t, root, "nope")
		if got.code != 1 || got.errOut != "culibox env: "+c.msg+"\n" || got.out != "" {
			t.Errorf("%d: got %+v", c.status, got)
		}
	}
}

// A reply that does not give what was asked runs nothing, and nothing of it is
// shown: it can hold a value.
func TestEnvCmdRefusesAReplyWithoutTheTokens(t *testing.T) {
	const value = "fake-value-never-shown"
	for name, reply := range map[string]any{
		"one short":   tokensReply(fakeToken(value, "OPENAI_API_KEY")),
		"no variable": tokensReply(fakeToken(value), fakeToken(value, "GH_TOKEN")),
		"no value":    tokensReply(fakeToken("", "OPENAI_API_KEY"), fakeToken(value, "GH_TOKEN")),
		"not a reply": value,
	} {
		root := sockRoot(t)
		fakeCommandSocket(t, root, 200, reply)
		got := refusedEnv(t, root, "openai", "gh")
		if got.code != 1 || got.errOut != "culibox env: CuliBox's reply does not hold the tokens asked for; restart CuliBox and try again\n" || got.out != "" {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

func TestEnvCmdARefusalWithoutAText(t *testing.T) {
	root := sockRoot(t)
	fakeCommandSocket(t, root, 500, nil)
	got := refusedEnv(t, root, "openai")
	if got.code != 1 || got.errOut != "culibox env: CuliBox answered HTTP 500; restart CuliBox and try again\n" {
		t.Errorf("got %+v", got)
	}
}

// A data_dir in a shared folder lets another user put a socket there, and that
// one would get the request and name the variables of the command.
func TestEnvCmdRefusesAnotherUsersSocket(t *testing.T) {
	root := sockRoot(t)
	asked := fakeCommandSocket(t, root, 200, tokensReply(fakeToken("fake-openai", "OPENAI_API_KEY")))
	old := envUID
	t.Cleanup(func() { envUID = old })
	envUID = func() int { return os.Getuid() + 1 } // a test cannot give the socket away
	got := refusedEnv(t, root, "openai")
	want := "culibox env: " + filepath.Join(stateRootFor(root, runtime.GOOS), broker.CommandSockRel) + " does not belong to you, so culibox env does not use it\n"
	if got.code != 1 || got.errOut != want {
		t.Errorf("got %+v, want %q", got, want)
	}
	if len(asked) != 0 {
		t.Error("the socket was asked")
	}
}

// Go quotes the bytes of a reply that is not HTTP in its error, and they can
// hold a value.
func TestEnvCmdNeverQuotesABrokenReply(t *testing.T) {
	root := sockRoot(t)
	sock := filepath.Join(root, broker.CommandSockRel)
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.Read(make([]byte, 4096))
		io.WriteString(c, "fake-value-never-shown\r\n\r\n")
	}()
	got := refusedEnv(t, root, "openai")
	want := "culibox env: no answer from CuliBox on " + filepath.Join(stateRootFor(root, runtime.GOOS), broker.CommandSockRel) + ": the connection closed or the reply is not HTTP; restart CuliBox and try again\n"
	if got.code != 1 || got.errOut != want || got.out != "" {
		t.Errorf("got %+v, want %q", got, want)
	}
}

func TestEnvCmdTwoTokensOneVariable(t *testing.T) {
	root := sockRoot(t)
	fakeCommandSocket(t, root, 200, tokensReply(fakeToken("fake-a", "API_KEY"), fakeToken("fake-b", "API_KEY")))
	got := refusedEnv(t, root, "first", "second")
	if got.code != 1 || got.errOut != "culibox env: first and second both set API_KEY; name one\n" {
		t.Errorf("got %+v", got)
	}
}

func TestEnvCmdNotRunning(t *testing.T) {
	want := func(root string) string {
		return "culibox env: CuliBox is not running (no answer on " + filepath.Join(stateRootFor(root, runtime.GOOS), broker.CommandSockRel) + ")\n"
	}
	t.Run("no socket", func(t *testing.T) {
		root := sockRoot(t)
		if got := refusedEnv(t, root, "openai"); got.code != 1 || got.errOut != want(root) {
			t.Errorf("got %+v, want %q", got, want(root))
		}
	})
	t.Run("a socket nobody listens on", func(t *testing.T) {
		root := sockRoot(t)
		sock := filepath.Join(root, broker.CommandSockRel)
		if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
			t.Fatal(err)
		}
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock})
		if err != nil {
			t.Fatal(err)
		}
		l.SetUnlinkOnClose(false)
		l.Close()
		if got := refusedEnv(t, root, "openai"); got.code != 1 || got.errOut != want(root) {
			t.Errorf("got %+v, want %q", got, want(root))
		}
	})
}

// A server that is there and says nothing is not one that is not running.
func TestEnvCmdNoAnswerInTime(t *testing.T) {
	if envDialTimeout != 5*time.Second || envReplyTimeout != 60*time.Second {
		t.Fatalf("limits %v to connect, %v in all", envDialTimeout, envReplyTimeout)
	}
	t.Cleanup(func() { envReplyTimeout = 60 * time.Second })
	envReplyTimeout = 200 * time.Millisecond

	for name, h := range map[string]func(w http.ResponseWriter, done <-chan struct{}){
		"no reply": func(_ http.ResponseWriter, done <-chan struct{}) { <-done },
		"half a reply": func(w http.ResponseWriter, done <-chan struct{}) {
			io.WriteString(w, `{"project":`)
			w.(http.Flusher).Flush()
			<-done
		},
	} {
		root := sockRoot(t)
		done := make(chan struct{})
		serveUnix(t, filepath.Join(root, broker.CommandSockRel), func(w http.ResponseWriter, _ *http.Request) { h(w, done) })
		got := refusedEnv(t, root, "openai")
		close(done)
		if got.code != 1 || got.errOut != "culibox env: CuliBox did not answer within 60 s; try again\n" {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

// processEnv is the env of a culibox env run as a process of its own, against
// the data root root.
func processEnv(t *testing.T, root string, more ...string) []string {
	t.Helper()
	return append(append(plainEnviron(sockRoot(t)), "CULIBOX_HOME="+root), more...)
}

// envProcess is culibox env as a process of its own, not yet started. The caller
// sets its streams. It is killed, with its process group if it leads one, when the
// test ends or takes too long.
func envProcess(t *testing.T, env []string, name string, argv ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, name, argv...)
	cmd.Env = append([]string{mainVar + "=1", "GORACE=atexit_sleep_ms=0"}, env...)
	cmd.Dir = t.TempDir()
	cmd.WaitDelay = time.Second
	return cmd
}

func testBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// defaultSignals gives the children of this test the signals' default actions,
// also when the tests run under nohup or in the background of a script.
func defaultSignals(t *testing.T) {
	c := make(chan os.Signal, 8)
	signal.Notify(c, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	t.Cleanup(func() { signal.Stop(c) })
}

func openaiSocket(t *testing.T, value string) (root string) {
	t.Helper()
	root = sockRoot(t)
	fakeCommandSocket(t, root, 200, tokensReply(fakeToken(value, "OPENAI_API_KEY")))
	return root
}

// signalled is the signal that ended the process, 0 when none did.
func signalled(cmd *exec.Cmd) syscall.Signal {
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return ws.Signal()
	}
	return 0
}

// culibox env does not stay as a parent: the exit status is the command's own, and
// a signal that ends it is what the caller sees.
func TestEnvProcessEndsAsTheCommandDoes(t *testing.T) {
	defaultSignals(t)
	for _, c := range []struct {
		command []string
		code    int
		signal  syscall.Signal
		stderr  string
	}{
		{shell("exit 7"), 7, 0, ""},
		{shell("kill -TERM $$"), -1, syscall.SIGTERM, ""},
		{[]string{"culibox-no-such-command"}, 127, 0, "culibox env: cannot run culibox-no-such-command (spawn culibox-no-such-command ENOENT)\n"},
	} {
		root := openaiSocket(t, "fake-openai")
		cmd := envProcess(t, processEnv(t, root), testBinary(t), append([]string{"env", "openai", "--"}, c.command...)...)
		var errOut bytes.Buffer
		cmd.Stderr = &errOut
		cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != c.code || signalled(cmd) != c.signal || errOut.String() != c.stderr {
			t.Errorf("%q: state %v, stderr %q", c.command, cmd.ProcessState, errOut.String())
		}
	}
}

// nohup culibox env ... & must outlive the terminal.
func TestEnvProcessKeepsAnIgnoredHangup(t *testing.T) {
	defaultSignals(t)
	root := openaiSocket(t, "fake-openai")
	argv := []string{"env", "openai", "--", "sh", "-c", "kill -HUP $$; echo survived"}
	nohup := envProcess(t, processEnv(t, root), "sh", append([]string{"-c", `trap "" HUP; exec "$0" "$@"`, testBinary(t)}, argv...)...)
	out, err := nohup.Output()
	if string(out) != "survived\n" || err != nil {
		t.Errorf("ignored on entry: out %q, %v", out, err)
	}
	plain := envProcess(t, processEnv(t, root), testBinary(t), argv...)
	out, err = plain.Output()
	if len(out) != 0 || plain.ProcessState == nil || signalled(plain) != syscall.SIGHUP {
		t.Errorf("not ignored: out %q, %v", out, err)
	}
}

// Ctrl-C goes to the whole group. The command must get it once: a second one
// makes a tool like terraform give up without tidying.
func TestEnvProcessInterruptArrivesOnce(t *testing.T) {
	defaultSignals(t)
	root := openaiSocket(t, "fake-openai")
	stop := filepath.Join(sockRoot(t), "stop")
	// A loop of builtins: the trap runs at once, so a second signal is counted.
	// It ends with its parent: in a group of its own it would else spin for good
	// after a run of the tests that was killed.
	script := `trap 'echo int' INT; echo "ready $$"; while [ ! -e "$1" ] && kill -0 $PPID 2>/dev/null; do :; done; echo done`
	cmd := envProcess(t, processEnv(t, root), testBinary(t), append([]string{"env", "openai", "--"}, shell(script, stop)...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	out := bufio.NewReader(pipe)
	ready, err := out.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("ready %d\n", cmd.Process.Pid); ready != want {
		t.Errorf("the command is not the process that was started: %q, want %q", ready, want)
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // a forwarded second one would be here by now
	if err := os.WriteFile(stop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || string(rest) != "int\ndone\n" {
		t.Errorf("after one interrupt: %q, %v", rest, err)
	}
}

// A value arrives byte for byte, and a pipe on stdin is the command's.
func TestEnvProcessPassesBytesAndStdin(t *testing.T) {
	root := openaiSocket(t, "a \"b\" $HOME 'c'\n")
	cmd := envProcess(t, processEnv(t, root), testBinary(t),
		append([]string{"env", "openai", "--"}, shell(`printf %s "$OPENAI_API_KEY" | od -An -tx1 | tr -d ' \n'; echo; cat`)...)...)
	cmd.Stdin = strings.NewReader("from the pipe\n")
	out, err := cmd.Output()
	if want := "61202262222024484f4d45202763270a\nfrom the pipe\n"; string(out) != want || err != nil {
		t.Fatalf("out %q, %v; want %q", out, err, want)
	}
}

// An old copy of the key, from a shell file, must not be the one that counts.
func TestEnvProcessReplacesAnOldValue(t *testing.T) {
	root := openaiSocket(t, "fake-new")
	cmd := envProcess(t, processEnv(t, root, "OPENAI_API_KEY=fake-old"), testBinary(t), "env", "openai", "--", "env")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "OPENAI_API_KEY=") {
			lines = append(lines, line)
		}
	}
	if !reflect.DeepEqual(lines, []string{"OPENAI_API_KEY=fake-new"}) {
		t.Errorf("the command got %q", lines)
	}
}

// Refused before anything is sent.
func TestEnvProcessTooManyTokens(t *testing.T) {
	root := sockRoot(t)
	asked := fakeCommandSocket(t, root, 200, tokensReply())
	argv := []string{"env"}
	for i := range 17 {
		argv = append(argv, fmt.Sprintf("t%d", i))
	}
	cmd := envProcess(t, processEnv(t, root), testBinary(t), append(argv, "--", "true")...)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	cmd.Run()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 2 || !strings.HasPrefix(errOut.String(), "culibox: at most 16 tokens at a time\n") || len(asked) != 0 {
		t.Errorf("state %v, %d requests, stderr %.80q", cmd.ProcessState, len(asked), errOut.String())
	}
}

// cron gives a command little more than PATH and HOME: the config and the data
// root are then the default ones under HOME.
func TestEnvCmdWithOnlyPathAndHome(t *testing.T) {
	home := sockRoot(t)
	fakeCommandSocket(t, filepath.Join(home, ".local", "share", "culibox"), 200, tokensReply(fakeToken("fake-openai", "OPENAI_API_KEY")))
	got := runEnvCommand(envAsk([]string{"true"}, "openai"), plainEnviron(home))
	if got.code != 0 || !reflect.DeepEqual(got.ran.get("OPENAI_API_KEY"), []string{"fake-openai"}) || got.errOut != "" {
		t.Fatalf("got %+v", got)
	}
}

func TestEnvCmdFindsTheDataRootTheConfigNames(t *testing.T) {
	root := sockRoot(t)
	fakeCommandSocket(t, root, 200, tokensReply(fakeToken("fake-openai", "OPENAI_API_KEY")))
	file := filepath.Join(sockRoot(t), "c.json")
	text, _ := json.Marshal(map[string]string{"data_dir": root})
	if err := os.WriteFile(file, text, 0o600); err != nil {
		t.Fatal(err)
	}
	a := envAsk([]string{"true"}, "openai")
	a.ConfigPath, a.ConfigSet = file, true
	if got := runEnvCommand(a, plainEnviron(sockRoot(t))); got.code != 0 || !reflect.DeepEqual(got.ran.get("OPENAI_API_KEY"), []string{"fake-openai"}) {
		t.Errorf("-config: got %+v", got)
	}
	// And $CULIBOX_HOME is the root.
	b := envAsk([]string{"true"}, "openai")
	if got := runEnvCommand(b, append(plainEnviron(sockRoot(t)), "CULIBOX_HOME="+root)); got.code != 0 || !reflect.DeepEqual(got.ran.get("OPENAI_API_KEY"), []string{"fake-openai"}) {
		t.Errorf("CULIBOX_HOME: got %+v", got)
	}
}

func TestEnvCmdConfigErrors(t *testing.T) {
	home := sockRoot(t)
	missing := envAsk([]string{"true"}, "openai")
	missing.ConfigPath, missing.ConfigSet = filepath.Join(home, "no.json"), true
	for name, c := range map[string]struct {
		a       cliArgs
		environ []string
		want    string
	}{
		"no such -config":       {missing, plainEnviron(home), "no.json"},
		"relative CULIBOX_HOME": {envAsk([]string{"true"}, "openai"), append(plainEnviron(home), "CULIBOX_HOME=rel"), "is not an absolute path"},
		"no HOME":               {envAsk([]string{"true"}, "openai"), []string{"PATH=/bin:/usr/bin"}, "set $HOME"},
	} {
		got := runEnvCommand(c.a, c.environ)
		if got.code != 1 || !strings.HasPrefix(got.errOut, "culibox env: ") || !strings.Contains(got.errOut, c.want) || strings.Count(got.errOut, "\n") != 1 {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

// It moves no data root and writes nothing, also where serve would.
func TestEnvCmdWritesNothing(t *testing.T) {
	home := sockRoot(t)
	legacy := filepath.Join(home, ".local", "share", "agent-box")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	tree := func() (all []string) {
		if err := filepath.WalkDir(home, func(p string, _ fs.DirEntry, err error) error {
			all = append(all, p)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return all
	}
	before := tree()
	got := runEnvCommand(envAsk([]string{"true"}, "openai"), plainEnviron(home))
	if got.code != 1 || !strings.Contains(got.errOut, "no answer on "+filepath.Join(stateRootFor(legacy, runtime.GOOS), broker.CommandSockRel)) {
		t.Errorf("got %+v", got)
	}
	if after := tree(); !reflect.DeepEqual(before, after) {
		t.Errorf("before %q, after %q", before, after)
	}
}

// In a session it is that session's credentials, over that session's socket, and
// no config is read.
func TestEnvCmdInASession(t *testing.T) {
	sock := filepath.Join(sockRoot(t), "s")
	serveUnix(t, sock, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/static/token" || r.Header.Get("Authorization") != "Bearer fake-session-token" {
			http.Error(w, "bad request", http.StatusForbidden)
			return
		}
		json.NewEncoder(w).Encode(fakeToken("fake-session-value", "OPENAI_API_KEY"))
	})
	home := sockRoot(t)
	broken := filepath.Join(home, "broken.json")
	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	environ := append(plainEnviron(home), "AGENTBOX_BROKER=unix://"+sock, "AGENTBOX_BROKER_TOKEN=fake-session-token", "CULIBOX_HOME=rel")
	a := envAsk([]string{"true"}, "openai")
	a.ConfigPath, a.ConfigSet = broken, true

	if got := runEnvCommand(a, environ); got.code != 0 || !reflect.DeepEqual(got.ran.get("OPENAI_API_KEY"), []string{"fake-session-value"}) || got.errOut != "" {
		t.Errorf("got %+v", got)
	}

	a.Env.Project = "marketing"
	got := runEnvCommand(a, environ)
	if want := "culibox env: inside a session culibox env uses that session's credentials; -project is not available here\n"; got.code != 1 || got.errOut != want || got.out != "" {
		t.Errorf("-project: got %+v", got)
	}

	// A broker and no token to it is still a session: its own message stands.
	a.Env.Project = ""
	got = runEnvCommand(a, append(plainEnviron(home), "AGENTBOX_BROKER=unix://"+sock))
	if want := "culibox env: not a CuliBox session with tokens (AGENTBOX_BROKER / AGENTBOX_BROKER_TOKEN unset)\n"; got.code != 1 || got.errOut != want {
		t.Errorf("no token: got %+v", got)
	}
}

// Against the broker itself, so that the two ends agree on the wire.
func TestEnvCmdAsksTheRealBroker(t *testing.T) {
	t.Setenv("CMD_WIRE_FAKE", "fake-value-1")
	dataDir := sockRoot(t)
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc, err := startBroker(dataDir, stateRootFor(dataDir, runtime.GOOS), "linux", 0, func(string) (*session.Session, bool) { return nil, false },
		func(string) (session.Info, bool) { return session.Info{}, false }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Stop(t.Context())
	lnch := launcher.New([]config.AgentConfig{{Name: "marketing", Bin: "claude", Runtime: config.RuntimeHost, DefaultCwd: project, Tokens: []string{"openai"}}}, noSecrets{}, nil)
	lnch.SetStaticTokens([]config.StaticToken{{Name: "openai", Value: config.KeyRef{Type: "env", Var: "CMD_WIRE_FAKE"}, Env: []string{"OPENAI_API_KEY"}}})
	svc.Hooks.B.SetCommandSource(lnch.CommandProject)

	run := func(names ...string) (int, string, *execed) {
		var errOut bytes.Buffer
		code, ran := recordExec(func() int {
			return runEnv(envAsk([]string{"true"}, names...), config.Config{DataDir: dataDir}, project,
				hosthelper.IO{Stderr: &errOut, Environ: plainEnviron(project), Dir: project})
		})
		return code, errOut.String(), ran
	}
	if code, errOut, ran := run("openai"); code != 0 || !reflect.DeepEqual(ran.get("OPENAI_API_KEY"), []string{"fake-value-1"}) {
		t.Fatalf("code %d, err %q", code, errOut)
	}
	// As many names as the client allows are still a request the broker reads.
	names := []string{"openai"}
	for i := 1; i < maxEnvTokens; i++ {
		names = append(names, fmt.Sprintf("t%d", i))
	}
	if code, errOut, _ := run(names...); code != 1 || !strings.Contains(errOut, `marketing has no token "t1"`) {
		t.Errorf("%d names: code %d, err %q", len(names), code, errOut)
	}
}

// The data root as the broker spells it: the box VM mounts resolved paths, so on
// darwin links are followed, and elsewhere the path is as written.
func TestStateRootFor(t *testing.T) {
	real, err := filepath.EvalSymlinks(sockRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(sockRoot(t), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for _, dataDir := range []string{link, filepath.Join(link, "not", "yet")} {
		vm := boxvm.NewVM(boxvm.Config{Root: dataDir}, nil).Config().Root // what boxLayer.stateRoot is on darwin
		if got := stateRootFor(dataDir, "darwin"); got != vm || !strings.HasPrefix(got, real) {
			t.Errorf("darwin %q: %q, the box layer says %q", dataDir, got, vm)
		}
		if got := stateRootFor(dataDir, "linux"); got != dataDir {
			t.Errorf("linux %q: %q", dataDir, got)
		}
	}
}

// What no test runs is main itself: env is dispatched before the data root can
// move and before the config is resolved, which in a session must not happen.
func TestMainDispatchesEnvBeforeTheConfig(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	env, move, resolve := strings.Index(src, "os.Exit(envFromProcess("), strings.Index(src, "maybeMoveDataRoot("), strings.Index(src, "config.Resolve(")
	if env < 0 || env > move || env > resolve {
		t.Fatalf("envFromProcess at %d, maybeMoveDataRoot at %d, config.Resolve at %d", env, move, resolve)
	}
}

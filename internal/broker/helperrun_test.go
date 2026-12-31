package broker

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/hosthelper"
)

// helperVar turns a run of this test binary into one Host helper ("env", "cred"
// or "gh"). It is only ever set in the env of the command helperRun builds.
const helperVar = "CULIBOX_TEST_HOST_HELPER"

func TestMain(m *testing.M) {
	if kind := os.Getenv(helperVar); kind != "" {
		// Gone before the helper reads its env: its child sees what a script's child
		// sees, and never becomes a helper itself.
		os.Unsetenv(helperVar)
		os.Unsetenv("GORACE")
		os.Exit(hosthelper.Main(kind, os.Args[1:], hosthelper.IO{
			Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Environ: os.Environ()}))
	}
	os.Exit(m.Run())
}

// helperRun runs one credential helper the way one of the two implementations
// does: the node script a box mounts, or the Go one in culibox (package
// hosthelper), which a Host session uses.
type helperRun struct {
	t       *testing.T
	program bool
}

// eachHelper runs f against both implementations, as subtests "script" and
// "program", so a case cannot hold for one of them only.
func eachHelper(t *testing.T, f func(t *testing.T, run helperRun)) {
	t.Helper()
	t.Run("script", func(t *testing.T) {
		needNode(t)
		f(t, helperRun{t: t})
	})
	t.Run("program", func(t *testing.T) { f(t, helperRun{t: t, program: true}) })
}

// command is the run of args (the script's path, then its arguments) with
// exactly env. The program needs the path only to know which helper is meant.
func (r helperRun) command(args []string, env ...string) *exec.Cmd {
	r.t.Helper()
	if !r.program {
		return bounded(r.t, env, "node", args...)
	}
	kind, ok := map[string]string{"agentbox-env.js": "env", "agentbox-cred.js": "cred", "agentbox-gh.js": "gh"}[filepath.Base(args[0])]
	if !ok {
		r.t.Fatalf("%s is not a credential helper", args[0])
	}
	exe, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	// Under -race every process sleeps a second as it ends, unless told not to.
	env = append(env[:len(env):len(env)], helperVar+"="+kind, "GORACE=atexit_sleep_ms=0")
	return bounded(r.t, env, exe, args[1:]...)
}

// bounded is a command with exactly env, in a process group of its own. The
// group is killed when the command takes too long or the test ends first.
func bounded(t *testing.T, env []string, name string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append([]string{}, env...) // nil would be this process's own
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	return cmd
}

// defaultSignals gives the children of this test the default actions for HUP and
// INT, also when the tests run under nohup or in the background of a script.
func defaultSignals(t *testing.T) {
	t.Helper()
	c := make(chan os.Signal, 8)
	signal.Notify(c, syscall.SIGHUP, syscall.SIGINT)
	t.Cleanup(func() { signal.Stop(c) })
}

// node runs the helper to its end with a minimal env plus extra (see
// scriptEnv), and returns stdout, stderr and the exit code.
func (r helperRun) node(cwd, stdin string, args []string, env ...string) (string, string, int) {
	r.t.Helper()
	return runToEnd(r.t, r.command(args, scriptEnv(r.t, env...)...), cwd, stdin)
}

// raw is node without the listing overrides: the helper picks its own paths.
func (r helperRun) raw(args []string, env ...string) (string, string, int) {
	r.t.Helper()
	return runToEnd(r.t, r.command(args, bareEnv(r.t, env...)...), "", "")
}

func needNode(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
}

func bareEnv(t *testing.T, env ...string) []string {
	t.Helper()
	return append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)
}

// scriptEnv is a minimal env plus extra. Every agentbox-env listing defaults to a
// missing file: inside a CuliBox box the /opt/agentbox ones may exist. A test's
// own value comes later and wins (exec keeps the last of duplicate keys).
func scriptEnv(t *testing.T, env ...string) []string {
	t.Helper()
	none := filepath.Join(t.TempDir(), "absent.json")
	return append(bareEnv(t, "AGENTBOX_ENV_LIST_FILE="+none, "AGENTBOX_ENV_AWS_FILE="+none, "AGENTBOX_ENV_GITHUB_FILE="+none), env...)
}

func runToEnd(t *testing.T, cmd *exec.Cmd, cwd, stdin string) (string, string, int) {
	t.Helper()
	cmd.Dir = cwd
	cmd.Stdin = strings.NewReader(stdin)
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

// runNode runs node itself, for what is not one of the credential helpers (the
// MCP pipe has no Go twin).
func runNode(t *testing.T, cwd, stdin string, args []string, env ...string) (string, string, int) {
	t.Helper()
	needNode(t)
	return runToEnd(t, bounded(t, scriptEnv(t, env...), "node", args...), cwd, stdin)
}

// What the child of a helper has in its env: the helper's own, the token, and
// nothing of how this test runs it.
func TestHelperChildEnv(t *testing.T) {
	eachHelper(t, func(t *testing.T, run helperRun) {
		f := newFakeTokenBroker(t)
		f.static = map[string]staticReply{"T": {Value: "v", Env: []string{"V"}}}
		env := append(brokerEnv(f), "HOME=/h", "PATH="+os.Getenv("PATH"))
		out, stderr, code := runToEnd(t, run.command([]string{filepath.Join(envScriptDir(t), "agentbox-env.js"), "T", "--", "env"}, env...), "", "")
		got := strings.Split(strings.TrimSpace(out), "\n")
		if runtime.GOOS == "darwin" && !run.program { // macOS puts it into node's own env; the script runs in a box, which is Linux
			got = slices.DeleteFunc(got, func(kv string) bool { return strings.HasPrefix(kv, "__CF_USER_TEXT_ENCODING=") })
		}
		want := append(env, "V=v")
		// Only names are printed: what is there by mistake is this machine's own env.
		names := func(in, notIn []string) (out []string) {
			for _, kv := range in {
				if !slices.Contains(notIn, kv) {
					k, _, _ := strings.Cut(kv, "=")
					out = append(out, k)
				}
			}
			return out
		}
		if extra, missing := names(got, want), names(want, got); code != 0 || stderr != "" || len(got) != len(want) || extra != nil || missing != nil {
			t.Fatalf("code=%d stderr=%q, %d variables of %d; not expected: %q; missing or other value: %q", code, stderr, len(got), len(want), extra, missing)
		}
	})
}

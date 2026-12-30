package broker

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
		cmd := exec.Command("node", args...)
		cmd.Env = env
		return cmd
	}
	kind, ok := map[string]string{"agentbox-env.js": "env", "agentbox-cred.js": "cred", "agentbox-gh.js": "gh"}[filepath.Base(args[0])]
	if !ok {
		r.t.Fatalf("%s is not a credential helper", args[0])
	}
	exe, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command(exe, args[1:]...)
	// Under -race every process sleeps a second as it ends, unless told not to.
	cmd.Env = append(env[:len(env):len(env)], helperVar+"="+kind, "GORACE=atexit_sleep_ms=0")
	return cmd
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
	cmd := exec.Command("node", args...)
	cmd.Env = scriptEnv(t, env...)
	return runToEnd(t, cmd, cwd, stdin)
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
		want := append(env, "V=v")
		slices.Sort(got)
		slices.Sort(want)
		if code != 0 || stderr != "" || !slices.Equal(got, want) {
			t.Fatalf("code=%d stderr=%q\n got %q\nwant %q", code, stderr, got, want)
		}
	})
}

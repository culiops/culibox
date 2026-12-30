package main

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
)

// mainVar makes a run of this test binary the program itself: TestMain calls
// main with the arguments. It is only ever set in the env of a child, and is gone
// before main starts.
const mainVar = "CULIBOX_TEST_MAIN"

// runMain runs the program with exactly env, to its end. Nothing of this test's
// own environment is passed on: in a CuliBox session it names a real broker.
func runMain(t *testing.T, env []string, argv ...string) (stdout, stderr string, code int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return runChild(t, exec.Command(exe, argv...), env)
}

func runChild(t *testing.T, cmd *exec.Cmd, env []string) (stdout, stderr string, code int) {
	t.Helper()
	cmd.Env = append([]string{mainVar + "=1", "GORACE=atexit_sleep_ms=0"}, env...)
	cmd.Dir = t.TempDir()
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if _, exited := err.(*exec.ExitError); err != nil && !exited {
		t.Fatal(err)
	}
	return out.String(), errb.String(), cmd.ProcessState.ExitCode()
}

// host-helper is only the first argument, so a value of another command is
// never taken for it, and it is not a command to type.
func TestHostHelperIsOnlyTheFirstArgument(t *testing.T) {
	for _, argv := range [][]string{nil, {}, {"serve"}, {"-config", "host-helper"}, {"--", "host-helper"}, {"host-helpers"}, {""}} {
		if code, handled := hostHelper(argv); handled || code != 0 {
			t.Errorf("hostHelper(%q) = %d, %v", argv, code, handled)
		}
	}
	if strings.Contains(usage, "host-helper") {
		t.Error("the usage text names host-helper")
	}
}

// A live session's helpers must not depend on what the program needs to start:
// a config that parses, a home, a data root it may move. Each is broken here, and
// the helper answers as always and writes nothing.
func TestHostHelperNeedsNoConfigAndNoHome(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".local", "share")
	for _, name := range []string{"culibox", "agent-box"} { // two roots: serve would refuse, or move one
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "config.json"), []byte("{ not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := config.Resolve("", false, home, "", filepath.Join(root, "culibox")); err == nil {
		t.Fatal("the config of this test parses")
	}
	before := paths(t, home)
	for name, env := range map[string][]string{
		"a config that does not parse": {"HOME=" + home, "CULIBOX_HOME=" + filepath.Join(root, "culibox")},
		"the same, by default":         {"HOME=" + home},
		"no HOME":                      nil,
		"a data root that is refused":  {"HOME=" + home, "CULIBOX_HOME=relative"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct {
				argv   []string
				code   int
				stderr string
			}{
				{[]string{"host-helper", "cred", "aws"}, 1, "agentbox: the default AWS profile has no credentials"},
				{[]string{"host-helper", "env", "--list"}, 1, "agentbox-env: cannot read the token list"},
				{[]string{"host-helper", "env"}, 2, "usage: agentbox-env NAME"},
				{[]string{"host-helper", "gh", "pr", "list"}, 1, "agentbox: not a CuliBox GitHub session"},
				{[]string{"host-helper", "other"}, 2, `culibox: unknown helper "other"`},
				{[]string{"host-helper"}, 2, `culibox: unknown helper ""`},
			} {
				env := append([]string{"AGENTBOX_DIR=" + t.TempDir()}, env...)
				out, stderr, code := runMain(t, env, c.argv...)
				if code != c.code || out != "" || !strings.HasPrefix(stderr, c.stderr) {
					t.Errorf("%q: code=%d stdout=%q stderr=%q, want %d and %q", c.argv, code, out, stderr, c.code, c.stderr)
				}
			}
		})
	}
	if after := paths(t, home); !slices.Equal(after, before) {
		t.Errorf("a helper changed the home:\nbefore %q\nafter  %q", before, after)
	}
}

func paths(t *testing.T, dir string) (out []string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		out = append(out, p)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// The running service hands Host sessions its own program, and a helper run by
// it gets a token through the whole way: shim, program, the session's socket,
// broker, command.
func TestBrokerServiceHostHelpersRunThisProgram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket transport")
	}
	t.Setenv("HOST_HELPER_FAKE", "fake value 1")
	dataDir := shortRoot(t)
	entry := config.StaticToken{Name: "openai", Value: config.KeyRef{Type: "env", Var: "HOST_HELPER_FAKE"}, Env: []string{"OPENAI_API_KEY"}}
	sessions := map[string]*session.Session{
		"claude-1": {ID: "claude-1", Agent: "claude", Runtime: config.RuntimeHost, HostBroker: true, BrokerNonce: wireNonce, Tokens: []config.StaticToken{entry}},
	}
	svc, err := startBroker(dataDir, dataDir, "linux", 0,
		func(id string) (*session.Session, bool) { s, ok := sessions[id]; return s, ok },
		func(string) (session.Info, bool) { return session.Info{}, false }, nil, []config.StaticToken{entry})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Stop(context.Background())
	if svc.Hooks.Program != exePath() || !filepath.IsAbs(svc.Hooks.Program) {
		t.Fatalf("Hooks.Program = %q, want this program, %q", svc.Hooks.Program, exePath())
	}
	env, dir, err := svc.Hooks.HostFor("claude-1", config.Bindings{Tokens: []config.StaticToken{entry}}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Hooks.ReleaseHost("claude-1", true)
	env = append(env, "AGENTBOX_BROKER_TOKEN="+svc.Hooks.Token("claude-1", wireNonce))
	cmd := exec.Command(filepath.Join(dir, "bin", "agentbox-env"), "openai", "--", "/bin/sh", "-c", `echo "$OPENAI_API_KEY${`+mainVar+`}"; exit 7`)
	out, stderr, code := runChild(t, cmd, env)
	if code != 7 || out != "fake value 1\n" || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out, stderr)
	}
}

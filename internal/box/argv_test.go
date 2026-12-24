package box

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// #430: every program CuliBox runs inside a box and relies on is found without
// the box PATH, which puts the agent-writable ~/go/bin ahead of /usr/bin and
// /usr/local/bin. KillSession must reach the real sh, and inside it the real
// cat, sleep and rm, or a planted one could make "kill" a silent no-op that
// still reports success.
func TestKillSessionRunsAFixedShellWithAFixedPath(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	var got []string
	f.stdoutHook = func(args []string) (string, bool, error) {
		if len(args) > 0 && args[0] == "exec" {
			got = append([]string(nil), args...)
			return "ended", true, nil
		}
		return "", false, nil
	}
	if err := m.KillSession(context.Background(), "ab-box-x", "sid"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 8 || got[1] != "ab-box-x" || got[2] != "/bin/sh" || got[3] != "-c" || got[5] != "sh" || got[6] != pidFile("sid") || got[7] != homePidArg("sid") {
		t.Fatalf("argv = %q, want exec ab-box-x /bin/sh -c <script> sh <pidfile> <home pidfile>", got)
	}
	if !strings.HasPrefix(got[4], "PATH=/usr/bin:/bin; ") {
		t.Errorf("script does not start by fixing PATH: %q", got[4])
	}
}

// The in-box node a check runs is an absolute path, never a name for the box
// PATH to resolve.
func TestInBoxNodeIsAbsolute(t *testing.T) {
	if InBoxNode != "/usr/local/bin/node" {
		t.Errorf("InBoxNode = %q", InBoxNode)
	}
}

// The store key is protected from a box by Docker's default seccomp profile
// (it blocks keyctl). No argv this package builds may weaken that.
func TestBoxArgvNeverDisablesSeccompOrPrivileges(t *testing.T) {
	m := newTestManager(t)
	var all [][]string
	for _, fenced := range []bool{false, true} {
		for _, excl := range []bool{false, true} {
			all = append(all, m.runArgs("ab-box-x", "/w", []Mount{{Host: "/h", Box: "/b"}}, fenced, excl, "", DefaultMemory, "", nil))
		}
	}
	all = append(all, m.execArgv("ab-box-x", "/w", "sid", []string{"claude"}, []string{"A=1"}))
	for _, argv := range all {
		j := strings.Join(argv, " ")
		for _, bad := range []string{"seccomp=unconfined", "--privileged", "apparmor=unconfined"} {
			if strings.Contains(j, bad) {
				t.Fatalf("box argv contains %q: %s", bad, j)
			}
		}
	}
}

// The out dir is how the boxed Playwright MCP's screenshots reach the host:
// writable (the box writes into it) and keyed by the box name, outside the home.
func TestRunArgsMountsOutputDir(t *testing.T) {
	m := newTestManager(t)
	got := m.runArgs(outTestBox, "/w", nil, false, false, "", DefaultMemory, "", nil)
	want := "type=bind,src=" + OutputDir(m.opts.StateRoot, outTestBox) + ",dst=/tmp/playwright-mcp"
	if !containsPair(got, "--mount", want) {
		t.Fatalf("missing writable out dir mount %q in %q", want, strings.Join(got, " "))
	}
}

// #430: the box's first process and every session's wrapper are found by absolute
// path. The box PATH puts the agent-writable ~/go/bin ahead of /usr/bin, and the
// home survives a recreate, so a bare sleep or sh left there by an earlier
// session would run at the next start, while the egress probe runs. runArgs and
// execArgv feed no hash or reuse comparison (reuse reads names, labels and
// mounts), so naming the paths recreates no existing box.
func TestBoxStartAndSessionWrapperUseAbsolutePaths(t *testing.T) {
	m := newTestManager(t)
	run := m.runArgs("ab-box-abc", "/w", nil, true, false, "", DefaultMemory, "", nil)
	if n := len(run); n < 3 || run[n-2] != "/bin/sleep" || run[n-1] != "infinity" {
		t.Errorf("runArgs ends %q, want /bin/sleep infinity", run[max(0, len(run)-3):])
	}
	ex := m.execArgv("ab-box-x", "/w", "s1", []string{"claude"}, nil)
	i := indexOf(ex, "ab-box-x")
	if i < 0 || len(ex) < i+4 || ex[i+1] != "/bin/sh" || ex[i+2] != "-c" || ex[i+3] != inContainerWrap {
		t.Errorf("execArgv = %q, want ... ab-box-x /bin/sh -c <wrapper> ...", ex)
	}
}

// #441: the checks run as a user other than the box's own, so the agent's
// processes cannot ptrace, signal or read the fds of the probe. Whatever uid the
// box runs as, the probe's must differ.
func TestProbeUserNeverEqualsTheBoxUser(t *testing.T) {
	for uid, want := range map[int]string{
		65534: "65533:65533",
		65533: "65534:65534",
		1000:  "65534:65534",
		0:     "65534:65534",
	} {
		got := probeUserFor(uid)
		if got != want {
			t.Errorf("probeUserFor(%d) = %q, want %q", uid, got, want)
		}
		if strings.HasPrefix(got, strconv.Itoa(uid)+":") {
			t.Errorf("probeUserFor(%d) = %q is the box's own uid", uid, got)
		}
	}
	if got := ProbeUser(); got != probeUserFor(os.Getuid()) {
		t.Errorf("ProbeUser() = %q, want it built from the host uid", got)
	}
}

// wrapPath is the PATH the wrapper tests run under, standing for the image's.
const wrapPath = "/usr/bin:/bin"

// runWrap runs inContainerWrap as execArgv does, under wrapPath plus env, with a
// /bin/sh that runs script as the agent. It fails the test unless the wrapper
// exits 0, prints nothing and the agent is the recorded process (exec replaced
// the shell). It returns what script wrote to "$OUT".
func runWrap(t *testing.T, script string, env ...string) string {
	t.Helper()
	dir := t.TempDir()
	a, b, c, out := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c"), filepath.Join(dir, "out")
	cmd := exec.Command("/bin/sh", "-c", inContainerWrap, a, b, "/bin/sh", "-c", `echo $$ > "$PIDOUT"; `+script)
	cmd.Env = append([]string{"PATH=" + wrapPath, "PIDOUT=" + c, "OUT=" + out}, env...)
	if got, err := cmd.CombinedOutput(); err != nil || len(got) != 0 {
		t.Fatalf("wrapper: %v, output %q; want a silent success", err, got)
	}
	if pa, pb, pc := readTrim(t, a), readTrim(t, b), readTrim(t, c); pa == "" || pa != pb || pa != pc {
		t.Fatalf("the agent is not the recorded process: %q %q %q", pa, pb, pc)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

const printPath = `printf "%s" "$PATH" > "$OUT"`

// The wrapper appends the variable's valid entries after the image's PATH and
// skips the others without a word. The name is a literal: box cannot import
// config (TestWrapperNamesToolPathEnv there keeps the two in step).
func TestInContainerWrapAppendsToolPath(t *testing.T) {
	var many, first32 string
	for i := 1; i <= 40; i++ {
		many += fmt.Sprintf(":/e%d", i)
		if i == 32 {
			first32 = many
		}
	}
	for _, c := range []struct{ name, value, added string }{
		{"one", "/srv/tools", ":/srv/tools"},
		{"two, in order", "/b:/a", ":/b:/a"},
		{"a space in it", "/srv/my tools:/a", ":/srv/my tools:/a"},
		{"empty", "", ""},
		{"dot", ".", ""},
		{"relative", "relative/x", ""},
		{"an empty entry", "/a::/b", ":/a:/b"},
		{"dot in the middle", "/a/./b", ""},
		{"dot dot in the middle", "/a/../b", ""},
		{"dot at the end", "/a/.", ""},
		{"dot dot at the end", "/a/..", ""},
		{"relative after a good one", "/a:relative", ":/a"},
		{"never globbed", "/*:/a", ":/*:/a"},
		{"never run", "/$(echo x):/`echo y`", ":/$(echo x):/`echo y`"},
		{"a name that starts with dots", "/a/..b/.c", ":/a/..b/.c"},
		{"over the cap", many[1:], first32},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, want := runWrap(t, printPath, "CULIBOX_TOOL_PATH="+c.value), wrapPath+c.added; got != want {
				t.Errorf("PATH = %q, want %q", got, want)
			}
			if got := runWrap(t, `printf "%s" "$CULIBOX_TOOL_PATH" > "$OUT"`, "CULIBOX_TOOL_PATH="+c.value); got != c.value {
				t.Errorf("the variable became %q, want it kept as %q", got, c.value)
			}
		})
	}
}

// A program of an added folder is found by name, and never takes the place of
// one the box has.
func TestInContainerWrapToolPathNeverShadows(t *testing.T) {
	tools := t.TempDir()
	for _, n := range []string{"kctx", "cat"} {
		if err := os.WriteFile(filepath.Join(tools, n), []byte("#!/bin/sh\necho from-tools\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := runWrap(t, `{ kctx; command -v cat; } > "$OUT"`, "CULIBOX_TOOL_PATH="+tools)
	if lines := strings.Split(got, "\n"); len(lines) != 3 || lines[0] != "from-tools" || strings.HasPrefix(lines[1], tools) {
		t.Fatalf("got %q, want kctx from the folder and the box's own cat", got)
	}
}

func TestInContainerWrapNoVariableUnchanged(t *testing.T) {
	if got := runWrap(t, printPath); got != wrapPath {
		t.Fatalf("PATH = %q, want %q", got, wrapPath)
	}
}

package box

import (
	"context"
	"os"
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
	f.runHook = func(args []string) (string, bool, error) {
		if len(args) > 0 && args[0] == "exec" {
			got = append([]string(nil), args...)
			return "", true, nil
		}
		return "", false, nil
	}
	if err := m.KillSession(context.Background(), "ab-box-x", "sid"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 7 || got[1] != "ab-box-x" || got[2] != "/bin/sh" || got[3] != "-c" || got[5] != "sh" || got[6] != pidFile("sid") {
		t.Fatalf("argv = %q, want exec ab-box-x /bin/sh -c <script> sh <pidfile>", got)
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

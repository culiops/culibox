package box

import (
	"context"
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

package box

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// needProc skips where the scripts of a box cannot run on this machine: they
// read /proc, which every box has (its kernel is Linux on a Mac too).
func needProc(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc on this host")
	}
}

// boxShells is every shell on this machine that a box image can have as /bin/sh.
func boxShells() [][]string {
	shells := [][]string{{"/bin/sh"}}
	for _, sh := range [][]string{{"dash"}, {"busybox", "sh"}} {
		if p, err := exec.LookPath(sh[0]); err == nil {
			shells = append(shells, append([]string{p}, sh[1:]...))
		}
	}
	return shells
}

func shell(sh []string, args ...string) *exec.Cmd {
	return exec.Command(sh[0], append(slices.Clone(sh[1:]), args...)...)
}

// inBox answers the docker exec of an end or a kill by running its script here
// in sh, on the pidfile pf and its home copy instead of the ones in the box. Only
// for pidfiles that name a process the test started: the script signals for real.
func inBox(t *testing.T, sh []string, pf string) *Manager {
	t.Helper()
	m, f := newTestManagerWithFake(t)
	f.running = map[string]bool{"ab-box-x": true}
	f.stdoutHook = func(args []string) (string, bool, error) {
		if len(args) != 8 || args[0] != "exec" || args[2] != "/bin/sh" || args[6] != pidFile("sid") || args[7] != homePidArg("sid") {
			t.Errorf("argv %q", args)
			return "", true, errors.New("not the script")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, sh[0], append(slices.Clone(sh[1:]), args[3], args[4], args[5], pf, homeOf(pf))...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if stderr.Len() != 0 {
			t.Errorf("the script says %q", stderr.String())
		}
		return strings.TrimSpace(string(out)), true, err
	}
	return m
}

// homeOf is the home pidfile that goes with pf in these tests.
func homeOf(pf string) string { return pf + "-home" }

// agent starts script under the session wrapper, as a box does, and returns its
// process, its pidfile and a channel closed when it has gone.
func agent(t *testing.T, sh []string, script string) (*exec.Cmd, string, <-chan struct{}) {
	t.Helper()
	pf := filepath.Join(t.TempDir(), "s.pid")
	up := pf + ".up"
	cmd := shell(sh, "-c", inContainerWrap, pf, homeOf(pf), "/bin/sh", "-c", `: > "$UP"; `+script)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "UP=" + up}
	return cmd, pf, startUntil(t, cmd, up)
}

func startUntil(t *testing.T, cmd *exec.Cmd, up string) <-chan struct{} {
	t.Helper()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(gone) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-gone })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(up); err == nil {
			return gone
		}
		if time.Now().After(deadline) {
			t.Fatal("the process did not start")
		}
	}
}

const loop = `while :; do sleep 0.05; done`

func isGone(gone <-chan struct{}, wait time.Duration) bool {
	select {
	case <-gone:
		return true
	case <-time.After(wait):
		return false
	}
}

func remove(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
}

// The agent of a session whose docker client died still runs: it is ended, one
// that does not listen to TERM too, and one that emptied /tmp.
func TestEndSessionEndsItsOwnAgent(t *testing.T) {
	needProc(t)
	for _, sh := range boxShells() {
		for _, c := range []struct {
			name, script string
			lost         func(pf string) []string
		}{
			{"listens", loop, nil},
			{"ignores TERM", `trap "" TERM; ` + loop, nil},
			{"/tmp is empty", loop, func(pf string) []string { return []string{pf, pf + ".start"} }},
			{"no home record", loop, func(pf string) []string { return []string{homeOf(pf), homeOf(pf) + ".start"} }},
		} {
			t.Run(strings.Join(sh, " ")+" "+c.name, func(t *testing.T) {
				t.Parallel()
				_, pf, gone := agent(t, sh, c.script)
				if c.lost != nil {
					remove(t, c.lost(pf)...)
				}
				ended, err := inBox(t, sh, pf).EndSession(context.Background(), "ab-box-x", "sid")
				if err != nil || !ended {
					t.Fatalf("ended %v, err %v", ended, err)
				}
				if !isGone(gone, 5*time.Second) {
					t.Fatal("the agent still runs")
				}
				for _, p := range []string{pf, pf + ".start"} {
					if _, err := os.Stat(p); !os.IsNotExist(err) {
						t.Errorf("%s is left: %v", filepath.Base(p), err)
					}
				}
			})
		}
	}
}

// A normal exit leaves the record behind. The pid can be another process by
// then: it is not touched, whoever asks.
func TestEndSessionLeavesAReusedPid(t *testing.T) {
	needProc(t)
	for _, sh := range boxShells() {
		t.Run(strings.Join(sh, " "), func(t *testing.T) {
			other, pf, gone := agent(t, sh, loop)
			start := readTrim(t, pf+".start")
			n, err := strconv.Atoi(start)
			if err != nil || readTrim(t, homeOf(pf)+".start") != start {
				t.Fatalf("start times %q and %q", start, readTrim(t, homeOf(pf)+".start"))
			}
			record := func() { // of the agent that had the pid before
				for _, p := range []string{pf, homeOf(pf)} {
					writeFile(t, p, strconv.Itoa(other.Process.Pid)+"\n")
					writeFile(t, p+".start", strconv.Itoa(n-1)+"\n")
				}
			}
			m := inBox(t, sh, pf)
			record()
			if ended, err := m.EndSession(context.Background(), "ab-box-x", "sid"); err != nil || !ended {
				t.Errorf("ended %v, err %v: the session's own agent is gone", ended, err)
			}
			record()
			if err := m.KillSession(context.Background(), "ab-box-x", "sid"); err != nil {
				t.Error(err)
			}
			if isGone(gone, 300*time.Millisecond) {
				t.Fatal("another process was killed")
			}
		})
	}
}

// A record that proves nothing kills nothing, and says so: one from before the
// start time was written, or one the box wrote over.
func TestEndSessionWithoutProof(t *testing.T) {
	needProc(t)
	for _, sh := range boxShells() {
		t.Run(strings.Join(sh, " "), func(t *testing.T) {
			other, pf, gone := agent(t, sh, loop)
			pid := strconv.Itoa(other.Process.Pid)
			m := inBox(t, sh, pf)
			end := func() bool {
				t.Helper()
				ended, err := m.EndSession(context.Background(), "ab-box-x", "sid")
				if err != nil {
					t.Fatal(err)
				}
				return ended
			}
			// The home pidfile stays, as an older CuliBox wrote it: its pid alone is
			// no record, for it outlives the container.
			remove(t, pf+".start", homeOf(pf)+".start")
			for _, text := range []string{pid + "\n", "", "\n", "0\n", "1\n", "-" + pid + "\n", pid + " 1\n", "x\n", "$(kill " + pid + ")\n", "99999999999999999999999\n"} {
				writeFile(t, pf, text)
				if end() {
					t.Errorf("record %q: ended", text)
				}
			}
			writeFile(t, pf, pid+"\n")
			for _, text := range []string{"", "x\n", "-1\n"} {
				writeFile(t, pf+".start", text)
				if end() {
					t.Errorf("start time %q: ended", text)
				}
			}
			remove(t, pf, pf+".start")
			if err := syscall.Mkfifo(pf, 0o600); err != nil {
				t.Fatal(err)
			}
			if end() { // and the read does not hang
				t.Error("a pipe for a record: ended")
			}
			// No record in /tmp: another container, or nothing started here.
			remove(t, pf)
			if !end() {
				t.Error("no record: not ended")
			}
			if isGone(gone, 300*time.Millisecond) {
				t.Fatal("a process was killed with no proof")
			}
			// Without a start time a pid that nobody has is proof enough.
			dead := exec.Command("/bin/sh", "-c", "exit 0")
			if err := dead.Run(); err != nil {
				t.Fatal(err)
			}
			writeFile(t, pf, strconv.Itoa(dead.Process.Pid)+"\n")
			if !end() {
				t.Error("nobody has the pid: not ended")
			}
			// A user's End still reaches the agent of a box from before.
			writeFile(t, pf, pid+"\n")
			if err := m.KillSession(context.Background(), "ab-box-x", "sid"); err != nil {
				t.Fatal(err)
			}
			if !isGone(gone, 5*time.Second) {
				t.Fatal("End did not end it")
			}
		})
	}
}

// What docker answers when the script cannot run: only a box that is not
// running proves the agent gone.
func TestEndSessionWhenTheBoxDoesNotAnswer(t *testing.T) {
	boom := errors.New("exec failed")
	for _, c := range []struct {
		name            string
		running, exited bool
		inspectErr      error
		ended           bool
	}{
		{"removed", false, false, nil, true},
		{"stopped", false, true, nil, true},
		{"running", true, false, nil, false},
		{"docker does not answer", true, false, boom, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, f := newTestManagerWithFake(t)
			f.running, f.exited, f.inspectErr = map[string]bool{"b": c.running}, map[string]bool{"b": c.exited}, c.inspectErr
			f.stdoutHook = func([]string) (string, bool, error) { return "", true, boom }
			ended, err := m.EndSession(context.Background(), "b", "sid")
			if ended != c.ended || (err == nil) != c.ended {
				t.Fatalf("ended %v, err %v", ended, err)
			}
			if err := m.KillSession(context.Background(), "b", "sid"); (err == nil) != c.ended {
				t.Fatalf("End: %v", err)
			}
		})
	}
	m, _ := newTestManagerWithFake(t)
	if ended, err := m.EndSession(context.Background(), "", "sid"); err != nil || !ended {
		t.Errorf("no box: ended %v, err %v", ended, err)
	}
	// An answer that is not the script's is no proof.
	m, f := newTestManagerWithFake(t)
	f.running = map[string]bool{"b": true}
	for _, answer := range []string{"", "running", "unknown", "not ended"} {
		f.stdoutHook = func([]string) (string, bool, error) { return answer, true, nil }
		if ended, _ := m.EndSession(context.Background(), "b", "sid"); ended {
			t.Errorf("answer %q: ended", answer)
		}
		if m.KillSession(context.Background(), "b", "sid") == nil {
			t.Errorf("answer %q: End says it is done", answer)
		}
	}
}

// The start time is written beside the agent's back: whether that works or not,
// the agent gets its arguments, environment, input and exit code, and nothing
// else is said.
func TestInContainerWrapStartTimeIsNotSeen(t *testing.T) {
	const script = `printf "%s|" "$@"; env | grep -v -e "^_=" -e "^SHLVL=" | sort; cat; exit 7`
	env := []string{"PATH=/usr/bin:/bin", "PWD=/", "l=mine", "h=too"}
	run := func(cmd *exec.Cmd) string {
		t.Helper()
		cmd.Env, cmd.Dir, cmd.Stdin = env, "/", strings.NewReader("typed\nahead\n")
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 7 {
			t.Fatalf("exit %v, output %q", err, out)
		}
		return string(out)
	}
	agent := []string{"/bin/sh", "-c", script, "sh", "a b", "", "*", "$HOME", "--resume"}
	want := run(exec.Command(agent[0], agent[1:]...))
	for _, sh := range boxShells() {
		for _, c := range []struct {
			name string
			dirs bool // folders in the place of both files
		}{{"written", false}, {"cannot be written", true}} {
			t.Run(strings.Join(sh, " ")+" "+c.name, func(t *testing.T) {
				pf := filepath.Join(t.TempDir(), "s.pid")
				if c.dirs {
					for _, p := range []string{pf, homeOf(pf)} {
						if err := os.Mkdir(p+".start", 0o700); err != nil {
							t.Fatal(err)
						}
					}
				}
				if got := run(shell(sh, append([]string{"-c", inContainerWrap, pf, homeOf(pf)}, agent...)...)); got != want {
					t.Fatalf("got  %q\nwant %q", got, want)
				}
			})
		}
	}
}

package abduco

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/culiops/culibox/internal/procinfo"
)

// abduco's client opens the alternate screen and homes the cursor before it
// passes on anything the program printed.
const clientPreamble = "\x1b[?1049h\x1b[H"

// attached is one CreateAttached session under test, its output collected from
// the start.
type attached struct {
	t      *testing.T
	a      *Adapter
	id     string
	cmd    *exec.Cmd
	f      *os.File
	chunks chan []byte
	got    string
	waited chan struct{}
}

func createAttached(t *testing.T, a *Adapter, id, cwd string, argv, env []string, rows, cols uint16) *attached {
	t.Helper()
	cmd, f, out, err := a.CreateAttached(id, cwd, argv, env, rows, cols)
	if err != nil {
		t.Fatalf("CreateAttached: %v", err)
	}
	return watch(t, a, id, cmd, f, out)
}

func watch(t *testing.T, a *Adapter, id string, cmd *exec.Cmd, f *os.File, out io.Reader) *attached {
	s := &attached{t: t, a: a, id: id, cmd: cmd, f: f, chunks: make(chan []byte, 4096), waited: make(chan struct{})}
	go func() {
		defer close(s.chunks)
		b := make([]byte, 4096)
		for {
			n, err := out.Read(b)
			if n > 0 {
				s.chunks <- slices.Clone(b[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { _ = cmd.Wait(); close(s.waited) }()
	t.Cleanup(func() {
		_ = a.Kill(id)
		_ = cmd.Process.Kill()
		<-s.waited
		_ = f.Close()
	})
	return s
}

// until collects output until done says it is enough, the stream ends or d passes.
func (s *attached) until(d time.Duration, done func(got string) bool) bool {
	s.t.Helper()
	deadline := time.After(d)
	for !done(s.got) {
		select {
		case b, ok := <-s.chunks:
			if !ok {
				return done(s.got)
			}
			s.got += string(b)
		case <-deadline:
			return false
		}
	}
	return true
}

func (s *attached) wants(want string) {
	s.t.Helper()
	if !s.until(10*time.Second, func(got string) bool { return strings.Contains(got, want) }) {
		s.t.Fatalf("no %q in the terminal's output %q", want, s.got)
	}
}

func (s *attached) clientEnds() {
	s.t.Helper()
	select {
	case <-s.waited:
	case <-time.After(5 * time.Second):
		s.t.Fatal("the client did not end")
	}
}

// alive reports whether pid runs (a zombie is no longer running).
func alive(pid int) bool {
	args, err := procinfo.Args(pid)
	return err == nil && len(args) > 0
}

// procsOf lists the running processes that name the session's pidfile: abduco's
// server and client, and the wrapper before it became the program.
func procsOf(t *testing.T, a *Adapter, id string) []int {
	t.Helper()
	pids, err := procinfo.PIDs()
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, pid := range pids {
		if args, err := procinfo.Args(pid); err == nil && slices.Contains(args, a.pidfile(id)) {
			out = append(out, pid)
		}
	}
	return out
}

func openFDs(t *testing.T) int {
	t.Helper()
	dir := "/proc/self/fd"
	if _, err := os.Stat(dir); err != nil {
		dir = "/dev/fd"
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	names, err := f.Readdirnames(-1) // names only: a stat through /dev/fd fails on macOS
	if err != nil {
		t.Fatal(err)
	}
	return len(names)
}

// nothingLeft is what a failed start owes: no process, socket or pidfile.
func nothingLeft(t *testing.T, a *Adapter, id string) {
	t.Helper()
	if ids, err := a.List(); err != nil || len(ids) != 0 {
		t.Errorf("sockets left: %v (%v)", ids, err)
	}
	if fi, err := os.Lstat(a.pidfile(id)); err == nil && !fi.IsDir() {
		t.Error("a pidfile is left")
	}
	if p := procsOf(t, a, id); len(p) != 0 {
		t.Errorf("processes left: %v", p)
	}
}

// needPromptBash returns a bash that turns bracketed paste on at its first
// prompt (5.1 and later; macOS ships 3.2, which never does).
func needPromptBash(t *testing.T) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	if exec.Command(bash, "-c", "((BASH_VERSINFO[0]*100+BASH_VERSINFO[1] >= 501))").Run() != nil {
		t.Skip("this bash has no bracketed paste by default")
	}
	return bash
}

// The page types a saved command only into a shell that turned bracketed paste
// on, which bash does with its first prompt, a few milliseconds after it starts.
func TestCreateAttachedKeepsBashsFirstPrompt(t *testing.T) {
	a := testAdapter(t)
	bash := needPromptBash(t)
	home := t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color", "HOME=" + home, "INPUTRC=/dev/null", "PS1=first-prompt> "}
	for i := range 10 { // one shell in three was quick enough to pass the old way
		// An id each: the server of a client that has ended can still be on its way out.
		s := createAttached(t, a, fmt.Sprintf("bash-%d", i), home, []string{bash, "--noprofile", "--norc", "-i"}, env, 24, 80)
		s.wants("\x1b[?2004h")
		s.wants("first-prompt> ")
		if _, err := s.f.WriteString("exit\r"); err != nil {
			t.Fatal(err)
		}
		s.clientEnds()
	}
}

// Every byte once and in order, from the first one, also when the program prints
// far more than one read before anything attached.
func TestCreateAttachedLosesAndDoublesNothing(t *testing.T) {
	a := testAdapter(t)
	const script = `i=1; while [ $i -le 4000 ]; do echo "line $i"; i=$((i+1)); done; echo END; exec sleep 300`
	s := createAttached(t, a, "sh-1", "", []string{"sh", "-c", script}, os.Environ(), 24, 80)
	s.wants("END\r\n")
	var want strings.Builder
	want.WriteString(clientPreamble)
	for i := 1; i <= 4000; i++ {
		fmt.Fprintf(&want, "line %d\r\n", i)
	}
	want.WriteString("END\r\n")
	got := s.got
	if runtime.GOOS == "darwin" {
		// The kernel writes a line end's "\r" again when its queue was full right after
		// it (ttyoutput in xnu's bsd/kern/tty.c), before any byte reaches abduco.
		got = regexp.MustCompile(`\r+\n`).ReplaceAllLiteralString(got, "\r\n")
	}
	if w := want.String(); got != w {
		i := 0
		for i < min(len(got), len(w)) && got[i] == w[i] {
			i++
		}
		from := max(i-40, 0)
		t.Fatalf("got %d bytes, want %d; they part at byte %d: %q, want %q", len(got), len(w), i, got[from:min(len(got), i+40)], w[from:min(len(w), i+40)])
	}
}

// The program starts on a terminal of the asked size (Create starts it on
// abduco's 80x25 and corrects it at the attach), and a later resize reaches it.
func TestCreateAttachedTerminalSize(t *testing.T) {
	a := testAdapter(t)
	s := createAttached(t, a, "sh-1", "", []string{"sh", "-c", `stty size; read x; stty size; exec sleep 300`}, os.Environ(), 33, 101)
	s.wants("33 101\r\n")
	if err := pty.Setsize(s.f, &pty.Winsize{Rows: 40, Cols: 120}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // the client passes the size on by itself
	if _, err := s.f.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	s.wants("40 120\r\n")
}

// Callers read the program's pid the moment the session exists.
func TestCreateAttachedPidfileAndFolder(t *testing.T) {
	a := testAdapter(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := createAttached(t, a, "sh-1", dir, []string{"sh", "-c", `echo "in $(pwd)"; exec sleep 300`}, os.Environ(), 24, 200)
	if !a.InnerAlive("sh-1") {
		t.Fatal("not InnerAlive on return")
	}
	inner, ok := a.InnerPid("sh-1")
	if !ok || !alive(inner) {
		t.Fatalf("InnerPid = %d, %v on return", inner, ok)
	}
	srv := a.SessionPids()["sh-1"]
	if srv == 0 || srv == s.cmd.Process.Pid {
		t.Fatalf("SessionPids says %d; the client is %d, the server is another process", srv, s.cmd.Process.Pid)
	}
	s.wants("in " + dir + "\r\n")
}

// Ctrl-\ (abduco's default detach key) goes to the program; only our key
// detaches, and the program lives on for the next attach.
func TestCreateAttachedDetachKey(t *testing.T) {
	a := testAdapter(t)
	s := createAttached(t, a, "sh-1", "", []string{"sh", "-c", `trap "" QUIT; echo READY; exec cat`}, os.Environ(), 24, 80)
	s.wants("READY")
	if _, err := s.f.WriteString("\x1cstill\n"); err != nil {
		t.Fatal(err)
	}
	s.wants("still\r\nstill\r\n") // the echo and cat's own
	if _, err := s.f.WriteString("\x1e"); err != nil {
		t.Fatal(err)
	}
	s.clientEnds()
	if !a.InnerAlive("sh-1") {
		t.Fatal("the program did not survive the detach")
	}
	reattach(t, a, "sh-1")
}

// reattach proves the session takes a new client, as Reconcile gives it one.
func reattach(t *testing.T, a *Adapter, id string) {
	t.Helper()
	cmd, f, out, err := a.Attach(id, 24, 80)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	n := watch(t, a, id, cmd, f, out)
	n.wants(clientPreamble)
	if _, err := f.WriteString("again\n"); err != nil {
		t.Fatal(err)
	}
	n.wants("again\r\nagain\r\n")
}

func TestCreateAttachedKillEndsAll(t *testing.T) {
	a := testAdapter(t)
	s := createAttached(t, a, "sh-1", "", []string{"sh", "-c", `sleep 300 & echo "child $!."; wait`}, os.Environ(), 24, 80)
	s.wants(".\r\n")
	_, rest, _ := strings.Cut(s.got, "child ")
	child, err := strconv.Atoi(strings.TrimSuffix(rest, ".\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Kill("sh-1"); err != nil {
		t.Fatal(err)
	}
	s.clientEnds()
	nothingLeft(t, a, "sh-1")
	if alive(child) {
		t.Errorf("the shell's child %d is still running", child)
	}
}

// hungSh is a folder with an sh that does nothing, for good.
func hungSh(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sh"), []byte("#!/bin/sh\ntrap '' HUP TERM\nwhile :; do /bin/sleep 1; done\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Each way to fail reports as much as Create does for the same cause and leaves
// nothing behind: no process, socket, pidfile or open PTY.
func TestCreateAttachedFailures(t *testing.T) {
	// Prints before it runs on and does not end by a hangup or a polite kill.
	sleeper := []string{"sh", "-c", `trap "" HUP TERM; echo hunter2; while :; do sleep 1; done`}
	for _, c := range []struct {
		name  string
		id    string
		cwd   string
		argv  []string
		env   []string
		setup func(t *testing.T, a *Adapter)
		is    error
		says  string
	}{
		{name: "no program named", argv: nil, says: "empty argv"},
		{name: "bad folder", cwd: "/nonexistent/culibox-folder", argv: sleeper, is: os.ErrNotExist, says: "/nonexistent/culibox-folder"},
		{name: "socket path too long", id: strings.Repeat("x", 120), argv: sleeper, is: ErrSocketPathTooLong},
		{name: "abduco missing", argv: sleeper, is: os.ErrNotExist, says: "culibox-no-abduco",
			setup: func(_ *testing.T, a *Adapter) { a.Bin = "/nonexistent/culibox-no-abduco" }},
		{name: "abduco refuses", argv: sleeper, says: "create-session: No space left on device",
			setup: func(t *testing.T, a *Adapter) {
				a.Bin = filepath.Join(t.TempDir(), "abduco")
				if err := os.WriteFile(a.Bin, []byte("#!/bin/sh\necho 'create-session: No space left on device' >&2\nexit 1\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}},
		// abduco's server is up and waits for a wrapper that never gets to run.
		{name: "wrapper hangs", argv: sleeper, env: []string{"PATH=" + hungSh(t)}, says: "not ready after create"},
		// The program runs, with nothing on disk that says where.
		{name: "pidfile cannot be written", argv: sleeper, says: "not ready after create",
			setup: func(t *testing.T, a *Adapter) {
				if err := os.MkdirAll(filepath.Join(a.pidfile("sh-1"), "in-the-way"), 0o700); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testAdapter(t)
			if c.setup != nil {
				c.setup(t, a)
			}
			id := c.id
			if id == "" {
				id = "sh-1"
			}
			fds := openFDs(t)
			cmd, f, out, err := a.CreateAttached(id, c.cwd, c.argv, append(os.Environ(), c.env...), 24, 80)
			t.Cleanup(func() { // a red run must not leave what it is red about
				pids, _ := a.procs.pids()
				for _, pid := range procsOf(t, a, id) {
					for _, p := range pids {
						if p > 1 && a.ppidOf(p) == pid {
							_ = a.procs.kill(-p, syscall.SIGKILL)
						}
					}
					_ = a.procs.kill(pid, syscall.SIGKILL)
				}
			})
			if err == nil {
				watch(t, a, id, cmd, f, out)
				t.Fatal("no error")
			}
			if cmd != nil || f != nil || out != nil {
				t.Error("a failed start returned a client, a PTY or a reader")
			}
			if !strings.Contains(err.Error(), c.says) || (c.is != nil && !errors.Is(err, c.is)) {
				t.Errorf("error %q, want %q in it (is %v)", err, c.says, c.is)
			}
			// The page shows the reason and the log keeps it.
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the program's own output is in the error %q", err)
			}
			nothingLeft(t, a, id)
			if n := openFDs(t); n != fds {
				t.Errorf("open descriptors: %d before, %d after", fds, n)
			}
		})
	}
}

// A program that cannot run, or ends at once, is a session that ended: what it
// (or the wrapper's sh, for a missing one) said is in its terminal, with abduco's
// line on the exit, and nothing of it stays behind.
func TestCreateAttachedProgramThatEndsAtOnce(t *testing.T) {
	for _, c := range []struct {
		name string
		argv []string
		says []string
	}{
		// 127 from dash and a newer bash, 126 from the bash 3.2 that is sh on macOS (CI, #478).
		{"missing program", []string{"/nonexistent/culibox-no-such-shell"}, []string{"/nonexistent/culibox-no-such-shell", "exit status 12[67]"}},
		{"ends at once", []string{"sh", "-c", "echo LAST WORDS; exit 3"}, []string{"LAST WORDS\r\n", "exit status 3"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testAdapter(t)
			for range 10 { // the program can end before or after the first look at it
				s := createAttached(t, a, "sh-1", "", c.argv, os.Environ(), 24, 80)
				for _, w := range c.says {
					re := regexp.MustCompile(w)
					if !s.until(10*time.Second, re.MatchString) {
						t.Fatalf("no %q in the terminal's output %q", w, s.got)
					}
				}
				s.clientEnds()
				if a.InnerAlive("sh-1") {
					t.Fatal("InnerAlive after the program ended")
				}
				_ = a.Kill("sh-1") // as the session's end does: the pidfile goes
				nothingLeft(t, a, "sh-1")
			}
		})
	}
}

// An id that is in use belongs to a running session: it is refused, and that
// session and its pidfile are left as they were.
func TestCreateAttachedRefusesALiveID(t *testing.T) {
	a := testAdapter(t)
	createAttached(t, a, "sh-1", "", []string{"cat"}, os.Environ(), 24, 80)
	inner, _ := a.InnerPid("sh-1")
	if _, _, _, err := a.CreateAttached("sh-1", "", []string{"cat"}, os.Environ(), 24, 80); err == nil {
		t.Fatal("the same id was given twice")
	}
	if now, _ := a.InnerPid("sh-1"); now != inner || !a.InnerAlive("sh-1") {
		t.Fatalf("the running session changed: pid %d, was %d, alive %v", now, inner, a.InnerAlive("sh-1"))
	}
}

// The client a dead daemon left is swept, though its argv and env are those of
// the server that holds the user's shell; the server never is.
func TestSweepOrphanAttachersTellsAClientFromItsServer(t *testing.T) {
	a := testAdapter(t)
	s := createAttached(t, a, "sh-1", "", []string{"cat"}, os.Environ(), 24, 80)
	srv := a.SessionPids()["sh-1"]
	inner, _ := a.InnerPid("sh-1")
	a.procs = only(t, s.cmd.Process.Pid, srv, inner)

	other := &Adapter{SocketDir: a.SocketDir + "x", PidDir: a.PidDir, procs: only(t, s.cmd.Process.Pid, srv, inner)}
	if n := other.SweepOrphanAttachers(); n != 0 {
		t.Fatalf("a daemon of another socket dir swept %d", n)
	}
	// Without a pidfile the two cannot be told apart: neither is touched.
	b, err := os.ReadFile(a.pidfile("sh-1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(a.pidfile("sh-1")); err != nil {
		t.Fatal(err)
	}
	if n := a.SweepOrphanAttachers(); n != 0 {
		t.Fatalf("swept %d with no pidfile to tell the server by", n)
	}
	if err := os.WriteFile(a.pidfile("sh-1"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	if n := a.SweepOrphanAttachers(); n != 1 {
		t.Fatalf("swept %d, want the client", n)
	}
	s.clientEnds()
	if !alive(srv) || !a.InnerAlive("sh-1") {
		t.Fatal("the sweep ended the shell")
	}
	reattach(t, a, "sh-1")
}

// The client stays for as long as the shell is watched, so what /proc shows of it
// must not be more than the server already shows. It is less than an attach
// client's, which has the daemon's own environment.
func TestCreateAttachedClientShowsNoMoreThanTheServer(t *testing.T) {
	a := testAdapter(t)
	t.Setenv("CULIBOX_TEST_DAEMON_ONLY", "1")
	env := []string{"PATH=" + os.Getenv("PATH"), "SHELL_SECRET=s3cret"}
	s := createAttached(t, a, "sh-1", "", []string{"cat"}, env, 24, 80)
	client, srv := s.cmd.Process.Pid, a.SessionPids()["sh-1"]
	for what, read := range map[string]func(int) ([]string, error){"argv": procinfo.Args, "environment": procinfo.Env} {
		c, err := read(client)
		if err != nil {
			t.Fatal(err)
		}
		v, err := read(srv)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(c, v) { // never printed: a red run would show an environment
			t.Errorf("%s: the client's %d entries are not the server's %d", what, len(c), len(v))
		}
		if slices.ContainsFunc(c, func(s string) bool { return strings.HasPrefix(s, "CULIBOX_TEST_DAEMON_ONLY=") }) {
			t.Errorf("the client has the daemon's own environment")
		}
	}
	args, _ := procinfo.Args(client)
	if strings.Contains(strings.Join(args, " "), "s3cret") {
		t.Error("the shell's env is in argv, which every user of the machine can read")
	}
}

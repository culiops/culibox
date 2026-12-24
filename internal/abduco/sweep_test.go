package abduco

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// machine is a made-up process table: a sweep over it cannot meet a real process.
type machine map[int]*fakeProc

type fakeProc struct {
	uid, ppid int
	argv, env []string
	envRead   bool
	killed    bool
}

func (m machine) processes(t *testing.T) processes {
	get := func(pid int) (*fakeProc, error) {
		if p := m[pid]; p != nil {
			return p, nil
		}
		return nil, syscall.ESRCH
	}
	return processes{
		pids: func() ([]int, error) {
			var out []int
			for pid := range m {
				out = append(out, pid)
			}
			slices.Sort(out)
			return out, nil
		},
		args: func(pid int) ([]string, error) {
			p, err := get(pid)
			if err != nil {
				return nil, err
			}
			return p.argv, nil
		},
		env: func(pid int) ([]string, error) {
			p, err := get(pid)
			if err != nil {
				return nil, err
			}
			p.envRead = true
			return p.env, nil
		},
		ppid: func(pid int) (int, error) {
			p, err := get(pid)
			if err != nil {
				return 0, err
			}
			return p.ppid, nil
		},
		uid: func(pid int) (int, error) {
			p, err := get(pid)
			if err != nil {
				return 0, err
			}
			return p.uid, nil
		},
		kill: func(pid int, sig syscall.Signal) error {
			p, err := get(pid)
			if err != nil {
				return err
			}
			if sig != 0 {
				p.killed = true
			}
			return nil
		},
	}
}

const srvPid, clientPid, innerPid = 1000101, 1000102, 1000103

// shellMachine is a shell sh-1 started by CreateAttached whose CuliBox is gone:
// the server, its client with the same argv and env, and the shell.
func shellMachine(t *testing.T) (*Adapter, machine) {
	t.Helper()
	dir := t.TempDir()
	a := &Adapter{SocketDir: filepath.Join(dir, "s"), PidDir: filepath.Join(dir, "p")}
	writePidfile(t, a, "sh-1", innerPid, srvPid)
	argv := creatorArgv("sh-1", a.pidfile("sh-1"))
	env := []string{"PATH=/bin", "ABDUCO_SOCKET_DIR=" + a.SocketDir}
	uid := os.Getuid()
	m := machine{
		srvPid:    {uid: uid, ppid: 1, argv: argv, env: env},
		clientPid: {uid: uid, ppid: 1, argv: argv, env: env},
		innerPid:  {uid: uid, ppid: srvPid, argv: []string{"bash"}, env: env},
	}
	a.procs = m.processes(t)
	return a, m
}

func creatorArgv(id, pidfile string) []string {
	return append([]string{"abduco", "-e", "\x1e^", "-c", id}, wrapped(pidfile, []string{"bash"})...)
}

// swept runs the sweep, bounded, and returns what it killed.
func swept(t *testing.T, a *Adapter, m machine) []int {
	t.Helper()
	done := make(chan int, 1)
	go func() { done <- a.SweepOrphanAttachers() }()
	select {
	case n := <-done:
		var out []int
		for pid, p := range m {
			if p.killed {
				out = append(out, pid)
			}
		}
		slices.Sort(out)
		if n != len(out) {
			t.Errorf("reports %d, killed %v", n, out)
		}
		return out
	case <-time.After(3 * time.Second):
		t.Fatal("the sweep blocks, and CuliBox's start with it")
		return nil
	}
}

// A create that failed ends what it started and nothing that only names the same
// pidfile: another user's process, or one of another CuliBox.
func TestDiscardEndsOnlyThisAdaptersProcesses(t *testing.T) {
	for name, c := range map[string]struct {
		spoil func(p *fakeProc)
		want  bool
	}{
		"its own":                    {func(*fakeProc) {}, true},
		"another user's":             {func(p *fakeProc) { p.uid++ }, false},
		"of another socket folder":   {func(p *fakeProc) { p.env = []string{"ABDUCO_SOCKET_DIR=/elsewhere"} }, false},
		"with another session's id":  {func(p *fakeProc) { p.argv = creatorArgv("sh-2", "/elsewhere/sh-2.pid") }, false},
		"with nothing in common yet": {func(p *fakeProc) { p.argv = []string{"bash"} }, false},
	} {
		t.Run(name, func(t *testing.T) {
			a, m := shellMachine(t)
			_ = os.Remove(a.pidfile("sh-1")) // the server came up without one
			c.spoil(m[srvPid])
			m[clientPid].argv = []string{"gone"}
			cmd := exec.Command("true")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			f, err := os.Create(filepath.Join(t.TempDir(), "pty"))
			if err != nil {
				t.Fatal(err)
			}
			a.discard("sh-1", cmd, f, strings.NewReader(""))
			if m[srvPid].killed != c.want || m[clientPid].killed {
				t.Errorf("server killed %v, want %v; other process killed %v", m[srvPid].killed, c.want, m[clientPid].killed)
			}
		})
	}
}

func TestSweepKillsOnlyTheClientOfALiveShell(t *testing.T) {
	for _, c := range []struct {
		name  string
		spoil func(t *testing.T, a *Adapter, m machine)
		want  []int
	}{
		{"an orphaned client", func(*testing.T, *Adapter, machine) {}, []int{clientPid}},
		// Its server tells the client the program ended, and it goes by itself; with
		// the pid gone, nothing says for certain which of the two is the server.
		{"the shell is gone", func(_ *testing.T, _ *Adapter, m machine) { delete(m, innerPid) }, nil},
		{"the pid is another program's now", func(_ *testing.T, _ *Adapter, m machine) { m[innerPid].ppid = 1 }, nil},
		{"no pidfile", func(t *testing.T, a *Adapter, _ machine) { _ = os.Remove(a.pidfile("sh-1")) }, nil},
		{"another CuliBox's pidfile", func(_ *testing.T, _ *Adapter, m machine) {
			m[srvPid].argv = creatorArgv("sh-1", "/elsewhere/p/sh-1.pid")
			m[clientPid].argv = m[srvPid].argv
		}, nil},
		{"another CuliBox's socket folder", func(_ *testing.T, a *Adapter, m machine) {
			m[clientPid].env = []string{"ABDUCO_SOCKET_DIR=" + a.SocketDir + "x"}
		}, nil},
		{"another user's process", func(_ *testing.T, _ *Adapter, m machine) { m[clientPid].uid++ }, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, m := shellMachine(t)
			c.spoil(t, a, m)
			if got := swept(t, a, m); !slices.Equal(got, c.want) {
				t.Fatalf("killed %v, want %v (server %d, client %d)", got, c.want, srvPid, clientPid)
			}
		})
	}
}

func TestSweepAttachClients(t *testing.T) {
	a, m := shellMachine(t)
	uid, ours := os.Getuid(), []string{"ABDUCO_SOCKET_DIR=" + a.SocketDir}
	m[1] = &fakeProc{uid: uid, argv: []string{"abduco", "-a", "x"}, env: ours}
	m[1000200] = &fakeProc{uid: uid, argv: []string{"abduco", "-e", "\x1e^", "-a", "claude-1"}, env: ours}
	m[1000201] = &fakeProc{uid: uid, argv: []string{"abduco", "-n", "claude-1", "sh"}, env: ours}
	m[1000202] = &fakeProc{uid: uid, argv: []string{"abduco", "-a", "claude-1"}, env: []string{"ABDUCO_SOCKET_DIR=/other"}}
	m[1000203] = &fakeProc{uid: uid + 1, argv: []string{"abduco", "-a", "claude-1"}, env: ours}
	m[1000204] = &fakeProc{uid: uid, argv: []string{"vim"}, env: ours}
	if got, want := swept(t, a, m), []int{clientPid, 1000200}; !slices.Equal(got, want) {
		t.Fatalf("killed %v, want %v", got, want)
	}
	for _, pid := range []int{1000203, 1000204} {
		if m[pid].envRead {
			t.Errorf("read the environment of %d, which is another user's or no abduco", pid)
		}
	}
}

// Any process on the machine can have an argv that names a session: a name that is
// not one of CuliBox's opens nothing.
func TestSweepOpensNoFileAnotherProcessNames(t *testing.T) {
	a, m := shellMachine(t)
	out := filepath.Join(filepath.Dir(a.PidDir), "work")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo(t, filepath.Join(out, "evil.pid"))
	m[1000300] = &fakeProc{uid: os.Getuid(), ppid: 1, env: m[clientPid].env, argv: creatorArgv("../work/evil", filepath.Join(out, "evil.pid"))}
	if got := swept(t, a, m); !slices.Equal(got, []int{clientPid}) {
		t.Fatalf("killed %v, want the orphaned client alone", got)
	}
}

// fifo makes one, and lets a read that is stuck on it go when the test ends.
func fifo(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
	})
}

// The pidfile of a name CuliBox did not make is not read, whatever is there.
func TestPidfileOnlyForAPlainID(t *testing.T) {
	a, _ := shellMachine(t)
	good := fmt.Sprintf("inner=%d srv=%d", innerPid, srvPid)
	for _, id := range []string{"", ".", "..", "../work/evil", "sub/x", "./sh-1", "/abs", "sh-1/"} {
		p := a.pidfile(id)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(good), 0o600); err != nil {
			t.Fatal(err)
		}
		if pid, ok := a.InnerPid(id); ok {
			t.Errorf("%q: read pid %d from %s", id, pid, p)
		}
		if err := a.Kill(id); err != ErrNotFound {
			t.Errorf("%q: Kill = %v", id, err)
		}
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%q: Kill touched the file it refused to read: %v", id, err)
		}
	}
	if pid, ok := a.InnerPid("sh-1"); !ok || pid != innerPid {
		t.Fatalf("sh-1: %d, %v", pid, ok)
	}
}

// Only a small regular file is a pidfile: not a link (where to?), a FIFO (the read
// would wait for ever) or a file without end.
func TestPidfileMustBeASmallRegularFile(t *testing.T) {
	a, _ := shellMachine(t)
	good := fmt.Sprintf("inner=%d srv=%d", innerPid, srvPid)
	fifo(t, a.pidfile("fifo"))
	if err := os.Symlink(a.pidfile("sh-1"), a.pidfile("link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.pidfile("big"), []byte(good+strings.Repeat(" ", 1<<20)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(a.pidfile("folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"fifo", "link", "big", "folder"} {
		got := make(chan bool, 1)
		go func() { _, ok := a.InnerPid(id); got <- ok }()
		select {
		case ok := <-got:
			if ok {
				t.Errorf("%s: read as a pidfile", id)
			}
		case <-time.After(3 * time.Second):
			t.Errorf("%s: the read blocks", id)
		}
	}
}

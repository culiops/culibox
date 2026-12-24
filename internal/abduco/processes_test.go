package abduco

import (
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/culiops/culibox/internal/procinfo"
)

// No test in this package may look for processes on the whole machine and signal
// what it finds: live sessions run here, and a test of a guard is run with the
// guard broken. testAdapter's processes are those of its own temporary folder,
// and a sweep test names its processes one by one (only). Either way a signal
// for any other process fails the test and is not sent.

// only is a machine on which nothing runs but pids.
func only(t *testing.T, pids ...int) processes {
	t.Helper()
	p := hostProcesses()
	p.pids = func() ([]int, error) { return slices.Clone(pids), nil }
	p.kill = guardedKill(t, func(pid int) bool { return slices.Contains(pids, pid) })
	return p
}

// under is a machine on which nothing runs but what was started for dir, a
// folder made by this test: the processes that name it and those below them.
func under(t reporter, dir string) processes {
	var mu sync.Mutex
	known := map[int]string{} // pid to start time: still ours when its parent is gone
	ours := func(pid int) bool {
		mu.Lock()
		defer mu.Unlock()
		for p, depth := pid, 0; p > 1 && depth < 8; depth++ {
			start, err := procinfo.StartTime(p)
			if err != nil {
				return false
			}
			args, _ := procinfo.Args(p)
			if known[p] == start || slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, dir+"/") }) {
				known[p] = start
				if own, err := procinfo.StartTime(pid); err == nil {
					known[pid] = own
				}
				return true
			}
			if p, err = procinfo.Ppid(p); err != nil {
				return false
			}
		}
		return false
	}
	p := hostProcesses()
	p.pids = func() ([]int, error) {
		all, err := procinfo.PIDs()
		return slices.DeleteFunc(all, func(pid int) bool { return !ours(pid) }), err
	}
	p.kill = guardedKill(t, ours)
	return p
}

type reporter interface {
	Errorf(format string, args ...any)
}

type failures int

func (f *failures) Errorf(string, ...any) { *f++ }

func guardedKill(t reporter, ours func(pid int) bool) func(int, syscall.Signal) error {
	return func(pid int, sig syscall.Signal) error {
		leader := max(pid, -pid)
		switch {
		case sig == 0: // only asks whether it exists
			return syscall.Kill(pid, 0)
		case leader > 1 && ours(leader):
			return syscall.Kill(pid, sig)
		case leader > 1 && syscall.Kill(leader, 0) == syscall.ESRCH:
			return syscall.ESRCH
		}
		// One that is ending has no argv any more, so nobody can say whose it was. It
		// gets no signal either.
		if args, err := procinfo.Args(leader); leader > 1 && (err != nil || len(strings.Join(args, "")) == 0) {
			return syscall.ESRCH
		}
		t.Errorf("signal %v for %d, which this test did not start", sig, pid)
		return syscall.EPERM
	}
}

// The guard itself, with a signal that would do nothing (SIGCONT to this process).
func TestAForeignProcessIsNeverSignalled(t *testing.T) {
	a := testAdapter(t)
	self := syscall.Getpid()
	for name, p := range map[string]processes{"only": only(t, 4), "under": a.procs} {
		if pids, _ := p.pids(); slices.Contains(pids, self) {
			t.Errorf("%s lists this process", name)
		}
	}
	var probe failures
	for _, kill := range []func(int, syscall.Signal) error{
		guardedKill(&probe, func(int) bool { return false }), under(&probe, a.SocketDir).kill,
	} {
		if err := kill(self, syscall.SIGCONT); err != syscall.EPERM {
			t.Errorf("err = %v, want EPERM", err)
		}
	}
	if probe != 2 {
		t.Error("a signal for a foreign process does not fail the test")
	}
}

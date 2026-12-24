package abduco

import (
	"syscall"

	"github.com/culiops/culibox/internal/procinfo"
)

// processes is how an Adapter reads the process table and signals what it finds.
//
// A test never uses the machine's table (hostProcesses) to end what it finds, and
// a run with a check of this package taken out happens only in a box or a separate
// PID namespace: next to a running CuliBox it ends that one's clients (#484; the
// rule is at the top of scripts/test.sh).
type processes struct {
	pids func() ([]int, error)
	args func(pid int) ([]string, error)
	env  func(pid int) ([]string, error)
	ppid func(pid int) (int, error)
	uid  func(pid int) (int, error)
	kill func(pid int, sig syscall.Signal) error // a negative pid is a process group
}

// hostProcesses is this machine's.
func hostProcesses() processes {
	return processes{pids: procinfo.PIDs, args: procinfo.Args, env: procinfo.Env, ppid: procinfo.Ppid, uid: procinfo.Uid, kill: syscall.Kill}
}

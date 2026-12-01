//go:build darwin

package procinfo

import (
	"context"
	"fmt"
	"os/exec"
	"time"

	"golang.org/x/sys/unix"
)

// Sample reads the process table once with the kern.proc.all sysctl (pid,
// parent, name, state, start) and joins memory and CPU time from one
// `/bin/ps -A -o pid=,rss=,time=,state=` (absolute path: PATH must not choose
// the binary) by pid. A pid ps did not list keeps
// RSS = -1 (unavailable). If ps itself fails there is no memory or CPU to
// report for anyone, so Sample returns the error rather than a table of
// zeros.
func Sample() ([]Proc, error) {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "/bin/ps", "-A", "-o", "pid=,rss=,time=,state=").Output()
	if err != nil {
		return nil, fmt.Errorf("procinfo: ps: %w", err)
	}
	rows, err := parsePs(string(raw))
	if err != nil {
		return nil, err
	}
	out := make([]Proc, 0, len(ks))
	for i := range ks {
		k := &ks[i]
		pid := int(k.Proc.P_pid)
		// pid 0 (kernel_task) is dropped on purpose: it is not a process a user can act on.
		if pid <= 0 {
			continue
		}
		comm := make([]byte, 0, len(k.Proc.P_comm))
		for _, c := range k.Proc.P_comm {
			if c == 0 {
				break
			}
			comm = append(comm, byte(c))
		}
		tv := k.Proc.P_starttime
		p := Proc{
			PID:       pid,
			PPID:      int(k.Eproc.Ppid),
			Comm:      string(comm),
			State:     kinfoState(int8(k.Proc.P_stat)),
			RSS:       -1,
			StartUnix: float64(tv.Sec) + float64(tv.Usec)/1e6,
		}
		if r, ok := rows[pid]; ok {
			p.RSS, p.CPUTime = r.RSS, r.CPU
			p.State = darwinState(p.State, r.State)
		}
		out = append(out, p)
	}
	return out, nil
}

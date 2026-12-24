//go:build linux

package procinfo

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
)

func stat(pid int) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return string(b), err
}

// Ppid is /proc/<pid>/stat field 4.
func Ppid(pid int) (int, error) {
	s, err := stat(pid)
	if err != nil {
		return 0, err
	}
	f, ok := statField(s, 4)
	if !ok {
		return 0, fmt.Errorf("procinfo: malformed stat for pid %d", pid)
	}
	return strconv.Atoi(f)
}

// Uid is the owner of /proc/<pid>: the process's effective uid, or root when its
// owner may not look into it.
func Uid(pid int) (int, error) {
	fi, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("procinfo: no owner for pid %d", pid)
	}
	return int(st.Uid), nil
}

// StartTime is /proc/<pid>/stat field 22 (starttime, clock ticks since boot).
func StartTime(pid int) (string, error) {
	s, err := stat(pid)
	if err != nil {
		return "", err
	}
	f, ok := statField(s, 22)
	if !ok {
		return "", fmt.Errorf("procinfo: malformed stat for pid %d", pid)
	}
	return f, nil
}

// Args is /proc/<pid>/cmdline.
func Args(pid int) ([]string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil, err
	}
	return splitNul(b), nil
}

// Env is /proc/<pid>/environ — readable only for our own processes.
func Env(pid int) ([]string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return nil, err
	}
	return splitNul(b), nil
}

// PIDs lists every numeric entry of /proc.
func PIDs() ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []int
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	return out, nil
}

// Table counts processes only: Linux has no one process limit to compare
// against (see TableStats).
func Table() (TableStats, error) {
	pids, err := PIDs()
	if err != nil {
		return TableStats{}, err
	}
	return TableStats{Procs: len(pids)}, nil
}

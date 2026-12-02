package procinfo

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Proc is one process as seen by a single Sample pass: identity, parent, the
// kernel's accounting name, state, memory and CPU time. It carries no
// argv and no env.
type Proc struct {
	PID, PPID int
	Comm      string // accounting name (ucomm), never the full command line
	State     byte   // R S D Z T I, or the raw letter the kernel gave
	RSS       int64  // resident bytes; -1 means unavailable (never 0)
	CPUTime   time.Duration
	StartUnix float64 // process start, seconds since the Unix epoch
}

// clkTck is /proc's tick rate. Go has no sysconf without cgo; USER_HZ is 100 on every Linux arch Go supports.
const clkTck = 100

// parseStat reads one /proc/<pid>/stat line (proc(5): fields 1, 2, 3, 4, 14+15,
// 22, 24). comm may hold spaces and ')', so everything after the LAST ')' is
// split on spaces; the pid is the text before the FIRST '('.
func parseStat(line string, btime, pageSize int64) (Proc, error) {
	open := strings.IndexByte(line, '(')
	closeIdx := strings.LastIndexByte(line, ')')
	if open < 0 || closeIdx < open {
		return Proc{}, errors.New("procinfo: malformed stat line")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line[:open]))
	if err != nil {
		return Proc{}, fmt.Errorf("procinfo: stat pid: %w", err)
	}
	f := strings.Fields(line[closeIdx+1:])
	// f[0] is field 3, so field n is f[n-3]; field 24 is the last one needed.
	if len(f) < 24-2 || len(f[0]) != 1 {
		return Proc{}, fmt.Errorf("procinfo: stat for pid %d has too few fields", pid)
	}
	num := func(n int) (int64, error) {
		v, err := strconv.ParseInt(f[n-3], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("procinfo: stat pid %d field %d: %w", pid, n, err)
		}
		return v, nil
	}
	var v [5]int64
	for i, n := range [...]int{4, 14, 15, 22, 24} {
		if v[i], err = num(n); err != nil {
			return Proc{}, err
		}
	}
	return Proc{
		PID:       pid,
		PPID:      int(v[0]),
		Comm:      line[open+1 : closeIdx],
		State:     f[0][0],
		RSS:       v[4] * pageSize,
		CPUTime:   time.Duration(v[1]+v[2]) * (time.Second / clkTck),
		StartUnix: float64(btime) + float64(v[3])/clkTck,
	}, nil
}

// parseBtime returns the boot time (Unix seconds) from /proc/stat contents.
func parseBtime(procStat string) (int64, error) {
	for _, l := range strings.Split(procStat, "\n") {
		if rest, ok := strings.CutPrefix(l, "btime "); ok {
			return strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
		}
	}
	return 0, errors.New("procinfo: no btime in /proc/stat")
}

// ParsePsTime parses a ps CPU or elapsed time: M:SS.ss and MMM:SS.ss (darwin),
// HH:MM:SS and DD-HH:MM:SS (procps). Anything else is an error.
func ParsePsTime(s string) (time.Duration, error) {
	orig := s
	bad := func() (time.Duration, error) {
		return 0, fmt.Errorf("procinfo: bad ps time %q", orig)
	}
	var days int64
	if d, rest, ok := strings.Cut(s, "-"); ok {
		n, err := strconv.ParseInt(d, 10, 64)
		if err != nil || n < 0 {
			return bad()
		}
		days, s = n, rest
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return bad()
	}
	var total time.Duration
	for i, p := range parts {
		last := i == len(parts)-1
		if last {
			sec, err := strconv.ParseFloat(p, 64)
			if err != nil || sec < 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
				return bad()
			}
			total += time.Duration(sec*1e9 + 0.5)
			continue
		}
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 {
			return bad()
		}
		if len(parts) == 3 && i == 0 {
			total += time.Duration(n) * time.Hour
		} else {
			total += time.Duration(n) * time.Minute
		}
	}
	return total + time.Duration(days)*24*time.Hour, nil
}

// psRow is one line of `ps -A -o pid=,rss=,time=,state=`.
type psRow struct {
	RSS   int64 // bytes (ps prints KiB)
	CPU   time.Duration
	State byte // first letter of ps's state column
}

// parsePs parses the four-column ps output. A malformed row is skipped; it is
// an error only when no row parses at all.
func parsePs(out string) (map[int]psRow, error) {
	rows := make(map[int]psRow)
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) != 4 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		kib, err2 := strconv.ParseInt(f[1], 10, 64)
		cpu, err3 := ParsePsTime(f[2])
		if err1 != nil || err2 != nil || err3 != nil || pid <= 0 || kib < 0 {
			continue
		}
		rows[pid] = psRow{RSS: kib * 1024, CPU: cpu, State: f[3][0]}
	}
	if len(rows) == 0 {
		return nil, errors.New("procinfo: ps output had no usable rows")
	}
	return rows, nil
}

// kinfoState maps the BSD p_stat value to a state letter (SRUN 2, SSLEEP 3,
// SSTOP 4, SZOMB 5; SIDL and anything unknown read as sleeping).
func kinfoState(pStat int8) byte {
	switch pStat {
	case 2:
		return 'R'
	case 4:
		return 'T'
	case 5:
		return 'Z'
	default:
		return 'S'
	}
}

// darwinState joins the kernel state with ps's: a ps state starting with U
// (uninterruptible wait) is D, which the kernel record cannot express;
// otherwise the kernel state stands.
func darwinState(kinfo, ps byte) byte {
	if ps == 'U' {
		return 'D'
	}
	return kinfo
}

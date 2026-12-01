package health

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/procinfo"
)

// ProcList is one session's live process list (GET /api/sessions/<id>/procs).
// It carries process names (comm), so it is never part of a Snapshot. A host
// session lists its abduco server tree, depth-first; a boxed session lists
// its whole box (every session in it, Shared), biggest memory first. CPU is
// a percent of the session's basis: the whole host for a host session, the
// box's cpu.max cap (else the cores) for a box.
type ProcList struct {
	At     time.Time `json:"at"`
	ID     string    `json:"id"`
	Boxed  bool      `json:"boxed"`
	Shared bool      `json:"shared"`
	// Measuring: no earlier list to take CPU rates from yet.
	Measuring bool      `json:"measuring"`
	Procs     []ProcRow `json:"procs"`
	// Truncated is how many processes were left out past maxProcRows.
	Truncated   int    `json:"truncated"`
	Unavailable string `json:"unavailable,omitempty"`
}

// ProcRow is one process. RSS is nil when it was not measured (never 0);
// CPUPercent is nil while measuring or when the rate is unknown. Depth is the
// distance from the session's abduco server (0) in a host list, 0 in a box.
type ProcRow struct {
	PID        int      `json:"pid"`
	PPID       int      `json:"ppid"`
	Comm       string   `json:"comm"`
	State      string   `json:"state"`
	RSS        *int64   `json:"rss,omitempty"`
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	AgeSec     int64    `json:"age_sec"`
	Depth      int      `json:"depth"`
}

// BoxTop is the biggest process of a box at its memory cap, for the warning
// ("Biggest: chromium 4.5 GB"). A process name: never in a Snapshot.
type BoxTop struct {
	Box  string `json:"box"`
	Comm string `json:"comm"`
	RSS  int64  `json:"rss"`
}

// maxProcRows caps a list (D9): the rest is counted in Truncated.
const maxProcRows = 300

// Fixed reasons of a list.
const (
	unavailNoSessionProc = "session process not found"
	unavailBoxProcs      = "box processes not read"
)

// topArgs is the docker top of a box's process list. Always -o …,comm: never
// ps's default columns, whose CMD carries every process's arguments.
func topArgs(box string) []string {
	return []string{"top", box, "-o", "pid,ppid,stat,rss,etime,time,comm"}
}

// topBiggestArgs is the docker top behind BoxTop: pid, memory and name only.
func topBiggestArgs(box string) []string {
	return []string{"top", box, "-o", "pid,rss,comm"}
}

// topRow is one docker top row; columns that were not asked for are zero.
type topRow struct {
	PID, PPID int
	State     string // first letter of STAT
	RSS       int64  // bytes
	Elapsed   time.Duration
	CPU       time.Duration
	Comm      string
}

var errTop = errors.New("docker top answer not recognised")

var (
	// psTimeRe is procps' etime and time: [[DD-]HH:]MM:SS, digits only.
	// procinfo.ParsePsTime alone accepts more (signs, exponents, fractions).
	psTimeRe  = regexp.MustCompile(`^(?:(?:[0-9]{1,7}-)?[0-9]{1,2}:)?[0-9]{1,2}:[0-9]{2}$`)
	digitsRe  = regexp.MustCompile(`^[0-9]{1,18}$`)
	stateRe   = regexp.MustCompile(`^[A-Z]`)
	topTitles = map[string]bool{"PID": true, "PPID": true, "STAT": true, "RSS": true, "ELAPSED": true, "TIME": true, "COMMAND": true}
)

// parseDockerTop reads docker top's answer to topArgs or topBiggestArgs: a
// header line, then whitespace columns where the last, COMMAND (comm), is
// the rest of the line and may hold spaces. The header must name only the
// columns those calls ask for, PID, RSS and a final COMMAND among them, each
// once; a value that does not parse refuses the whole answer. So a docker
// that answers with ps's default CMD column (arguments) is never read.
func parseDockerTop(out string) ([]topRow, error) {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	head := strings.Fields(lines[0])
	if len(head) < 2 || head[len(head)-1] != "COMMAND" {
		return nil, errTop
	}
	seen := map[string]bool{}
	for _, h := range head {
		if !topTitles[h] || seen[h] {
			return nil, errTop
		}
		seen[h] = true
	}
	if !seen["PID"] || !seen["RSS"] {
		return nil, errTop
	}
	var rows []topRow
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		r, ok := parseTopLine(head, line)
		if !ok {
			return nil, errTop
		}
		rows = append(rows, r)
	}
	return rows, nil
}

func parseTopLine(head []string, line string) (topRow, bool) {
	var r topRow
	rest := line
	for _, h := range head[:len(head)-1] {
		rest = strings.TrimLeft(rest, " \t")
		end := strings.IndexAny(rest, " \t")
		if end <= 0 {
			return r, false
		}
		v := rest[:end]
		rest = rest[end:]
		switch h {
		case "PID", "PPID":
			if !digitsRe.MatchString(v) {
				return r, false
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				return r, false
			}
			if h == "PID" {
				r.PID = n
			} else {
				r.PPID = n
			}
		case "RSS":
			if !digitsRe.MatchString(v) {
				return r, false
			}
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n > (1<<63-1)/1024 {
				return r, false
			}
			r.RSS = n * 1024 // ps reports KiB
		case "STAT":
			if !stateRe.MatchString(v) {
				return r, false
			}
			r.State = v[:1]
		case "ELAPSED", "TIME":
			if !psTimeRe.MatchString(v) {
				return r, false
			}
			d, err := procinfo.ParsePsTime(v)
			if err != nil {
				return r, false
			}
			if h == "ELAPSED" {
				r.Elapsed = d
			} else {
				r.CPU = d
			}
		}
	}
	r.Comm = strings.TrimSpace(rest)
	return r, r.Comm != ""
}

// hostProcList is a host session's process list: its abduco server srv and
// everything below it, depth-first with children in pid order, Depth counted
// from srv. pct is the sample's per-process CPU (CPUPercents; nil on the
// first sample: Measuring); a row's CPU is a percent of the whole host
// (cores). Capped at maxProcRows (D9).
func hostProcList(idx *procIndex, srv int, pct map[int]float64, cores int, at time.Time) ProcList {
	l := ProcList{At: at, Measuring: pct == nil, Procs: []ProcRow{}}
	root, ok := idx.byPID[srv]
	if !ok {
		l.Unavailable = unavailNoSessionProc
		return l
	}
	if cores < 1 {
		cores = 1
	}
	type item struct {
		p     procinfo.Proc
		depth int
	}
	stack := []item{{root, 0}}
	seen := map[int]bool{srv: true}
	total := 0
	for len(stack) > 0 {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		total++
		if len(l.Procs) < maxProcRows {
			l.Procs = append(l.Procs, hostRow(it.p, it.depth, pct, cores, at))
		}
		kids := idx.kids[it.p.PID]
		for i := len(kids) - 1; i >= 0; i-- { // pushed in reverse: lowest pid next
			if c := kids[i]; !seen[c] {
				seen[c] = true
				stack = append(stack, item{idx.byPID[c], it.depth + 1})
			}
		}
	}
	l.Truncated = total - len(l.Procs)
	return l
}

func hostRow(p procinfo.Proc, depth int, pct map[int]float64, cores int, at time.Time) ProcRow {
	r := ProcRow{PID: p.PID, PPID: p.PPID, Comm: p.Comm, Depth: depth}
	if p.State != 0 {
		r.State = string(rune(p.State))
	}
	if p.RSS >= 0 {
		rss := p.RSS
		r.RSS = &rss
	}
	if v, ok := pct[p.PID]; ok {
		c := capHost(v / float64(cores))
		r.CPUPercent = &c
	}
	if p.StartUnix > 0 {
		r.AgeSec = max(0, int64(float64(at.UnixNano())/1e9-p.StartUnix))
	}
	return r
}

// startSlack is how far apart two readings of one process's start may be:
// docker top's etime has whole seconds, read at slightly different times.
const startSlack = 2 * time.Second

// boxProcList is a boxed session's list from docker top (topArgs): the whole
// box, biggest memory first. prev is the box's previous list, wall ago (nil
// on the first: Measuring). A process's CPU is its CPU time since prev over
// wall, as a percent of cpuBasis CPUs (the box's cap, else its cores); prev
// and now are the same process when the pid matches and the start times
// (now - etime) agree within startSlack. A process that started inside the
// window counts all its CPU time; any other without a match has no rate.
func boxProcList(rows, prev []topRow, wall time.Duration, cpuBasis float64, at time.Time) ProcList {
	l := ProcList{At: at, Boxed: true, Measuring: prev == nil, Procs: []ProcRow{}}
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b topRow) int {
		if a.RSS != b.RSS {
			if a.RSS > b.RSS {
				return -1
			}
			return 1
		}
		return a.PID - b.PID
	})
	old := make(map[int]topRow, len(prev))
	for _, p := range prev {
		old[p.PID] = p
	}
	rate := prev != nil && wall >= time.Second && cpuBasis > 0
	for i, r := range rows {
		if i == maxProcRows {
			l.Truncated = len(rows) - maxProcRows
			break
		}
		rss := r.RSS
		row := ProcRow{PID: r.PID, PPID: r.PPID, Comm: r.Comm, State: r.State, RSS: &rss, AgeSec: int64(r.Elapsed / time.Second)}
		if rate {
			var used time.Duration
			ok := false
			if p, found := old[r.PID]; found && (wall+p.Elapsed-r.Elapsed).Abs() <= startSlack && r.CPU >= p.CPU {
				used, ok = r.CPU-p.CPU, true
			} else if r.Elapsed <= wall {
				used, ok = r.CPU, true
			}
			if ok {
				c := min(100, used.Seconds()/wall.Seconds()/cpuBasis*100)
				row.CPUPercent = &c
			}
		}
		l.Procs = append(l.Procs, row)
	}
	return l
}

// biggest is the row with the most memory, for BoxTop; ok is false when
// there is none.
func biggest(rows []topRow) (topRow, bool) {
	var best topRow
	found := false
	for _, r := range rows {
		if !found || r.RSS > best.RSS {
			best, found = r, true
		}
	}
	return best, found
}

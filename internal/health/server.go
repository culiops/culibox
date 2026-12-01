package health

import (
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/procinfo"
)

// Server is the CuliBox server process itself.
type Server struct {
	At          time.Time `json:"at"`
	RSS         *int64    `json:"rss,omitempty"`         // nil: not measured
	CPUPercent  *float64  `json:"cpu_percent,omitempty"` // % of the host; absent while measuring
	Goroutines  int       `json:"goroutines"`
	FDs         *int      `json:"fds,omitempty"` // nil: not measured
	UptimeSec   int64     `json:"uptime_sec"`
	Version     string    `json:"version"`
	Unavailable string    `json:"unavailable,omitempty"` // why a field above is absent
}

// Children is everything the server runs, counted from the process table:
// its own descendants plus each live session's abduco server tree (abduco
// servers are daemons, never descendants of the server).
type Children struct {
	At          time.Time      `json:"at"`
	ByKind      map[string]int `json:"by_kind"`
	All         Usage          `json:"all"` // the server and every child
	Sessions    int            `json:"sessions"`
	Method      string         `json:"method"`
	Unavailable string         `json:"unavailable,omitempty"`
}

const methodProcessTree = "process-tree"

// countFDs counts this process's open descriptors, not the one that reads
// the directory.
func countFDs() (int, error) {
	ents, err := os.ReadDir(fdDir)
	if err != nil {
		return 0, err
	}
	return len(ents) - 1, nil
}

// serverAndChildren builds the server and children facts from one process
// table. prevProcs/prevAt are the previous sample (nil on the first, so CPU
// stays absent). sessions maps session id to its abduco server pid. The
// children are the server's descendants (minus the server) joined with each
// session's server tree, each pid once; All adds the server itself. cores is
// the host's core count, the basis of the CPU percent.
func serverAndChildren(procs, prevProcs []procinfo.Proc, prevAt, at time.Time, self int,
	sessions map[string]int, start time.Time, version string, cores int) (Server, Children) {
	srv := Server{
		At:         at,
		Goroutines: runtime.NumGoroutine(),
		UptimeSec:  int64(at.Sub(start).Seconds()),
		Version:    version,
	}
	ch := Children{At: at, ByKind: map[string]int{}, Sessions: len(sessions), Method: methodProcessTree}
	var why []string
	if n, err := countFDs(); err == nil {
		srv.FDs = &n
	} else {
		why = append(why, "open files not counted")
	}

	own := Descendants(procs, self)
	if len(own) == 0 {
		srv.Unavailable = strings.Join(append(why, "server not in the process table"), "; ")
		ch.Unavailable = "process table not available"
		return srv, ch
	}
	pct := CPUPercents(prevProcs, procs, prevAt, at)
	if cores < 1 {
		cores = 1
	}
	me := own[0]
	if me.RSS < 0 {
		why = append(why, "memory not measured")
	} else {
		rss := me.RSS
		srv.RSS = &rss
	}
	if v, ok := pct[me.PID]; ok {
		c := v / float64(cores)
		srv.CPUPercent = &c
	}
	srv.Unavailable = strings.Join(why, "; ")

	seen := map[int]bool{self: true}
	var kids []procinfo.Proc
	add := func(ps []procinfo.Proc) {
		for _, p := range ps {
			if !seen[p.PID] {
				seen[p.PID] = true
				kids = append(kids, p)
			}
		}
	}
	add(own)
	for _, pid := range sessions {
		add(Descendants(procs, pid))
	}
	for _, p := range kids {
		ch.ByKind[KindOf(p.Comm)]++
	}
	ch.All = sumUsage(append([]procinfo.Proc{me}, kids...), pct, cores)
	return srv, ch
}

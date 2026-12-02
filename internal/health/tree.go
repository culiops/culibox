package health

import (
	"slices"
	"time"

	"github.com/culiops/culibox/internal/procinfo"
)

// procIndex is one process table indexed by pid and by parent. It is built
// once per sample and shared by every tree walked in it (the server's and
// each session's), so a sample costs one pass over the table, not one per
// session.
type procIndex struct {
	byPID map[int]procinfo.Proc
	kids  map[int][]int // children by parent pid, in ascending pid order
}

func newProcIndex(procs []procinfo.Proc) *procIndex {
	x := &procIndex{byPID: make(map[int]procinfo.Proc, len(procs)), kids: make(map[int][]int, len(procs))}
	for _, p := range procs {
		x.byPID[p.PID] = p
		x.kids[p.PPID] = append(x.kids[p.PPID], p.PID)
	}
	for _, k := range x.kids {
		slices.Sort(k)
	}
	return x
}

// descendants returns root and every process below it, root first (breadth
// first). A root that is not in the table yields nothing. Each pid appears
// once, so a ppid loop ends.
func (x *procIndex) descendants(root int) []procinfo.Proc {
	top, ok := x.byPID[root]
	if !ok {
		return nil
	}
	out := []procinfo.Proc{top}
	seen := map[int]bool{root: true}
	for i := 0; i < len(out); i++ {
		for _, c := range x.kids[out[i].PID] {
			if !seen[c] {
				seen[c] = true
				out = append(out, x.byPID[c])
			}
		}
	}
	return out
}

// Descendants returns root and every process below it, root first. A root
// that is not in procs yields nothing. Each pid appears once, so a ppid loop
// ends.
func Descendants(procs []procinfo.Proc, root int) []procinfo.Proc {
	return newProcIndex(procs).descendants(root)
}

// Kinds a process is counted under (fixed enum; no process name leaves here).
const (
	KindAbduco = "abduco"
	KindDocker = "docker"
	KindGit    = "git"
	KindColima = "colima"
	KindOther  = "other"
)

// KindOf buckets a process by its accounting name alone. ssh is "other" here:
// whether an ssh is the box VM's tunnel depends on its parents (countKinds).
func KindOf(comm string) string {
	switch comm {
	case "abduco":
		return KindAbduco
	case "docker":
		return KindDocker
	case "git":
		return KindGit
	case "colima", "limactl":
		return KindColima
	}
	return KindOther
}

// countKinds counts ps by kind. ssh is the colima kind only on macOS and only
// when a colima or limactl process is among its ancestors inside ps (the
// tunnel CuliBox's own VM runs); any other ssh, such as a host session's
// git push, is "other". goos is a parameter so tests can run both cases.
func countKinds(ps []procinfo.Proc, goos string) map[string]int {
	byPID := make(map[int]procinfo.Proc, len(ps))
	for _, p := range ps {
		byPID[p.PID] = p
	}
	underColima := func(p procinfo.Proc) bool {
		seen := map[int]bool{p.PID: true}
		for {
			par, ok := byPID[p.PPID]
			if !ok || seen[par.PID] {
				return false
			}
			if k := KindOf(par.Comm); k == KindColima {
				return true
			}
			seen[par.PID] = true
			p = par
		}
	}
	out := map[string]int{}
	for _, p := range ps {
		k := KindOf(p.Comm)
		if p.Comm == "ssh" && goos == "darwin" && underColima(p) {
			k = KindColima
		}
		out[k]++
	}
	return out
}

// hostCPUMax is the ceiling of a CPU percent of the whole host. A forward
// clock step can make old processes look new for one sample and give a huge
// rate; no sum can honestly exceed every core.
const hostCPUMax = 100

func capHost(c float64) float64 {
	if c > hostCPUMax {
		return hostCPUMax
	}
	return c
}

// CPUPercents is each process's CPU use between two samples, in percent of
// one core. It is nil on the first sample (prev == nil) or when no time
// passed. Under a second of wall time there is no rate (nil). A pid that is absent from the result has an unknown rate: it
// pre-dates prev but is missing from it, or its counter went down. A rate is
// never negative.
func CPUPercents(prev, cur []procinfo.Proc, prevAt, curAt time.Time) map[int]float64 {
	if prev == nil {
		return nil
	}
	wall := curAt.Sub(prevAt).Seconds()
	if wall < 1 {
		return nil // too short a window to divide by
	}
	type key struct {
		pid   int
		start float64
	}
	old := make(map[key]time.Duration, len(prev))
	for _, p := range prev {
		old[key{p.PID, p.StartUnix}] = p.CPUTime
	}
	since := float64(prevAt.UnixNano()) / 1e9
	out := make(map[int]float64, len(cur))
	for _, p := range cur {
		was, ok := old[key{p.PID, p.StartUnix}]
		switch {
		case ok && p.CPUTime >= was:
			out[p.PID] = (p.CPUTime - was).Seconds() / wall * 100
		case !ok && p.StartUnix >= since:
			out[p.PID] = p.CPUTime.Seconds() / wall * 100
		}
	}
	return out
}

// Usage is the memory and CPU of a set of processes. Partial means some
// process was skipped in a sum because its memory or its CPU is unknown.
type Usage struct {
	RSS        int64    `json:"rss"`
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	Procs      int      `json:"procs"`
	Partial    bool     `json:"partial,omitempty"`
}

// sumUsage adds up ps. Memory and CPU are summed independently: a process
// with RSS < 0 ("not measured") is skipped in the memory sum, never counted as
// 0, but still adds its known CPU; a process with no entry in pct is skipped in
// the CPU sum; skipping either marks the result Partial. CPU is a percent
// of the whole host: the sum of per-core percents over cores, capped at 100. It is nil when
// pct is nil (still measuring).
func sumUsage(ps []procinfo.Proc, pct map[int]float64, cores int) Usage {
	if cores < 1 {
		cores = 1
	}
	u := Usage{Procs: len(ps)}
	var cpu float64
	for _, p := range ps {
		if p.RSS < 0 {
			u.Partial = true
		} else {
			u.RSS += p.RSS
		}
		if pct == nil {
			continue
		}
		if v, ok := pct[p.PID]; ok {
			cpu += v
		} else {
			u.Partial = true
		}
	}
	if pct != nil {
		c := capHost(cpu / float64(cores))
		u.CPUPercent = &c
	}
	return u
}

package health

import (
	"strconv"
	"strings"
	"time"
)

// cgroupFiles is the contents of a box's cgroup v2 files, by file name. An
// absent key is a file that is missing or could not be read. Parsing is
// tagless: Linux reads the files directly, macOS through the colima script.
type cgroupFiles map[string]string

// cgroupStat is one reading of a box's cgroup.
type cgroupStat struct {
	// Pid is the box's init pid when it was read (statOf sets it from the
	// BoxRef). A different pid next time means the box restarted and its
	// counters started again.
	Pid        int
	MemCurrent int64
	MemMax     *int64 // nil: memory.max is "max" (no cap)
	EventsMax  int64  // memory.events max: times the box hit its cap
	// InactiveFile is memory.stat inactive_file: page cache the kernel frees
	// first. 0 when memory.stat is missing or unusable.
	InactiveFile int64
	OOMKill      int64 // memory.events oom_kill
	PSIFull60    *float64
	// PSIUnavailable is why PSIFull60 is nil.
	PSIUnavailable string
	UsageUsec      int64    // cpu.stat usage_usec
	CPUCap         *float64 // CPUs; nil: no cpu.max cap
}

// Box.CPUOf values: what 100 % of Box.CPUPercent is.
const (
	CPUOfCap   = "cap"
	CPUOfCores = "cores"
)

// Fixed reasons for a box's numbers.
const (
	unavailCgroupMem     = "box memory not readable"
	unavailCgroupCPU     = "box CPU not readable"
	unavailNoPSI         = "kernel without PSI"
	unavailPSIUnreadable = "memory pressure not readable"
	// unavailPSINotMeasured: no PSI and no measured reason why.
	unavailPSINotMeasured = "pressure not measured"
)

// At-cap thresholds (spec 7.4): the working set at least 95 % of memory.max,
// and PSI full avg60 above 10 % or memory.events max rising (see atCap).
const (
	atCapMemShare = 0.95
	atCapPSIFull  = 10.0
)

// Box is one box's memory and CPU against the caps its cgroup enforces. Name
// is the box hash name (ab-box-<hex>), never a workspace or repo.
type Box struct {
	Name     string    `json:"name"`
	At       time.Time `json:"at"`
	MemBytes int64     `json:"mem_bytes"`
	MemCap   *int64    `json:"mem_cap,omitempty"` // nil: no memory cap
	// CPUPercent is a percent of CPUOf: the cap when set, else Cores.
	CPUPercent   *float64 `json:"cpu_percent,omitempty"` // absent while measuring
	CPUCap       *float64 `json:"cpu_cap,omitempty"`     // CPUs; nil: no CPU cap
	CPUOf        string   `json:"cpu_of"`
	Cores        int      `json:"cores"`
	PSIFullAvg60 *float64 `json:"psi_full_avg60,omitempty"`
	// PSIUnavailable is why PSIFullAvg60 is absent.
	PSIUnavailable string `json:"psi_unavailable,omitempty"`
	// OOMKills is processes killed for memory since the box started; OOMRose
	// says it went up since the last sample of the same box.
	OOMKills int64 `json:"oom_kills"`
	OOMRose  bool  `json:"oom_rose"`
	AtCap    bool  `json:"at_cap"`
	// PressureMeasured is false when AtCap was decided without PSI ("pressure
	// not measured").
	PressureMeasured bool `json:"pressure_measured"`
	// Measuring: CPUPercent has no previous reading of this box to compare
	// with yet (first sample, a short window, or the box restarted).
	Measuring   bool   `json:"measuring"`
	Unavailable string `json:"unavailable,omitempty"` // no numbers above
}

// parseCgroup reads the cgroup files. memory.current, memory.max,
// memory.events and cpu.stat are required (the first three come with the
// memory controller together); a missing or malformed one makes the box
// unavailable rather than a 0. A missing cpu.max means no cpu controller, so
// no CPU cap; a missing memory.pressure means a kernel without PSI.
func parseCgroup(f cgroupFiles) (cgroupStat, string) {
	var st cgroupStat
	cur, present := f["memory.current"]
	v, ok := parseCount(cur)
	if !present || !ok {
		return cgroupStat{}, unavailCgroupMem
	}
	st.MemCurrent = v
	memMax, present := f["memory.max"]
	if !present {
		return cgroupStat{}, unavailCgroupMem
	}
	if strings.TrimSpace(memMax) != "max" {
		v, ok := parseCount(memMax)
		if !ok {
			return cgroupStat{}, unavailCgroupMem
		}
		st.MemMax = &v
	}
	ev, present := f["memory.events"]
	if !present {
		return cgroupStat{}, unavailCgroupMem
	}
	kv, ok := parseKeyed(ev)
	if !ok {
		return cgroupStat{}, unavailCgroupMem
	}
	evMax, hasMax := kv["max"]
	oom, hasOOM := kv["oom_kill"]
	if !hasMax || !hasOOM {
		return cgroupStat{}, unavailCgroupMem
	}
	st.EventsMax, st.OOMKill = evMax, oom

	// memory.stat is optional (the at-cap working set); a missing, malformed
	// or impossible value leaves InactiveFile 0, so near uses memory.current.
	if ms, present := f["memory.stat"]; present {
		if kv, ok := parseKeyed(ms); ok {
			if v, has := kv["inactive_file"]; has && v <= st.MemCurrent {
				st.InactiveFile = v
			}
		}
	}

	cs, present := f["cpu.stat"]
	if !present {
		return cgroupStat{}, unavailCgroupCPU
	}
	kv, ok = parseKeyed(cs)
	usage, has := kv["usage_usec"]
	if !ok || !has {
		return cgroupStat{}, unavailCgroupCPU
	}
	st.UsageUsec = usage
	if cm, present := f["cpu.max"]; present {
		cpus, ok := parseCPUMax(cm)
		if !ok {
			return cgroupStat{}, unavailCgroupCPU
		}
		st.CPUCap = cpus
	}

	if p, present := f["memory.pressure"]; !present {
		st.PSIUnavailable = unavailNoPSI
	} else if v, ok := parsePSIFull60(p); ok {
		st.PSIFull60 = &v
	} else {
		st.PSIUnavailable = unavailPSIUnreadable
	}
	return st, ""
}

// parseCount parses a file holding one non-negative integer.
func parseCount(s string) (int64, bool) {
	v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return v, err == nil && v >= 0
}

// parseKeyed parses "key value" lines (memory.events, cpu.stat). Every line
// must be well formed.
func parseKeyed(s string) (map[string]int64, bool) {
	out := map[string]int64{}
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		fs := strings.Fields(line)
		if len(fs) == 0 {
			continue
		}
		if len(fs) != 2 {
			return nil, false
		}
		v, err := strconv.ParseInt(fs[1], 10, 64)
		if err != nil || v < 0 {
			return nil, false
		}
		out[fs[0]] = v
	}
	return out, true
}

// parseCPUMax parses cpu.max: "max <period>" is no cap (nil), "<quota>
// <period>" is quota/period CPUs.
func parseCPUMax(s string) (*float64, bool) {
	fs := strings.Fields(s)
	if len(fs) != 2 {
		return nil, false
	}
	period, err := strconv.ParseInt(fs[1], 10, 64)
	if err != nil || period <= 0 {
		return nil, false
	}
	if fs[0] == "max" {
		return nil, true
	}
	quota, err := strconv.ParseInt(fs[0], 10, 64)
	if err != nil || quota <= 0 {
		return nil, false
	}
	c := float64(quota) / float64(period)
	return &c, true
}

// parsePSIFull60 finds avg60 on the "full" line of a pressure file.
func parsePSIFull60(s string) (float64, bool) {
	for _, line := range strings.Split(s, "\n") {
		fs := strings.Fields(line)
		if len(fs) == 0 || fs[0] != "full" {
			continue
		}
		for _, kv := range fs[1:] {
			if v, ok := strings.CutPrefix(kv, "avg60="); ok {
				f, err := strconv.ParseFloat(v, 64)
				return f, err == nil && f >= 0
			}
		}
	}
	return 0, false
}

// atCap is the memory-cap rule of spec 7.4: the working set (memory.current
// less inactive_file, the page cache the kernel frees first, as docker stats
// counts it) at least 95 % of memory.max, and either PSI full avg60 above 10 or memory.events max rose
// since prev (the previous reading of the same box; nil on the first). The
// rise counts with PSI too: measured on Linux (2026-12-01), a box held at
// 99.9 % of its cap kept hitting it and had processes OOM-killed while PSI
// full avg60 stayed near 1, because the kernel kills rather than stalls. No
// cap is never at cap. pressureMeasured says whether PSI was read.
func atCap(cur cgroupStat, prev *cgroupStat) (at bool, pressureMeasured bool) {
	pressureMeasured = cur.PSIFull60 != nil
	if cur.MemMax == nil {
		return false, pressureMeasured
	}
	near := float64(cur.MemCurrent-cur.InactiveFile) >= atCapMemShare*float64(*cur.MemMax)
	rose := prev != nil && cur.EventsMax > prev.EventsMax
	if pressureMeasured {
		return near && (*cur.PSIFull60 > atCapPSIFull || rose), true
	}
	return near && rose, false
}

// sameBox reports whether prev is an earlier reading of the box cur was read
// from: the same init pid and no counter that went down. A restarted box
// starts its counters again, so a reading of its previous run is no base for
// a rate or a rise.
func sameBox(cur cgroupStat, prev *cgroupStat) bool {
	return prev != nil && prev.Pid == cur.Pid &&
		cur.UsageUsec >= prev.UsageUsec && cur.OOMKill >= prev.OOMKill && cur.EventsMax >= prev.EventsMax
}

// boxFrom builds a Box from this reading and the previous one of the same
// box name (nil on the first). wall is the time between the two readings;
// cores is the host's core count (the VM's on macOS), the CPU basis when the
// box has no cpu.max cap. The caller sets At.
func boxFrom(name string, cur cgroupStat, prev *cgroupStat, wall time.Duration, cores int) Box {
	if !sameBox(cur, prev) {
		prev = nil
	}
	if cores < 1 {
		cores = 1
	}
	b := Box{
		Name:           name,
		MemBytes:       cur.MemCurrent,
		MemCap:         cur.MemMax,
		CPUCap:         cur.CPUCap,
		CPUOf:          CPUOfCores,
		Cores:          cores,
		PSIFullAvg60:   cur.PSIFull60,
		PSIUnavailable: cur.PSIUnavailable,
		OOMKills:       cur.OOMKill,
		OOMRose:        prev != nil && cur.OOMKill > prev.OOMKill,
	}
	if b.PSIFullAvg60 == nil && b.PSIUnavailable == "" {
		b.PSIUnavailable = unavailPSINotMeasured // an absent number always says why
	}
	b.AtCap, b.PressureMeasured = atCap(cur, prev)
	basis := float64(cores)
	if cur.CPUCap != nil {
		basis, b.CPUOf = *cur.CPUCap, CPUOfCap
	}
	if prev == nil || wall < time.Second {
		b.Measuring = true
		return b
	}
	pct := float64(cur.UsageUsec-prev.UsageUsec) / (float64(wall.Microseconds()) * basis) * 100
	if pct > 100 {
		pct = 100 // the kernel enforces the cap per period; a window edge can overshoot
	}
	b.CPUPercent = &pct
	return b
}

// statOf parses what the reader returned for ref. A reason from the reader
// wins; otherwise a parse failure gives one. The stat carries ref's pid, so
// boxFrom can tell a restarted box.
func statOf(ref BoxRef, r BoxRead) (cgroupStat, string) {
	if r.Unavailable != "" {
		return cgroupStat{}, r.Unavailable
	}
	st, why := parseCgroup(r.Files)
	st.Pid = ref.Pid
	return st, why
}

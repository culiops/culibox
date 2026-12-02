package health

import (
	"encoding/binary"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

// Host methods: how the numbers were read.
const (
	hostMethodProc   = "proc"
	hostMethodDarwin = "sysctl+ps (approximate)"
)

// Host is the machine CuliBox runs on: memory, CPU and load, so "is it my box
// or the machine?" can be answered. A number that could not be read is absent
// (nil), never 0; Unavailable says why (fixed text, "; "-joined when several
// parts failed). CPUPercent is also nil while measuring (the first sample has
// no earlier one to compare). CPUPercent is of the whole host: 100 = every
// core busy. On macOS MemAvailable is approximate (Method says so).
type Host struct {
	At           time.Time   `json:"at"`
	MemTotal     *int64      `json:"mem_total,omitempty"`
	MemAvailable *int64      `json:"mem_available,omitempty"`
	CPUPercent   *float64    `json:"cpu_percent,omitempty"`
	Load         *[3]float64 `json:"load,omitempty"`
	Cores        int         `json:"cores"`
	Method       string      `json:"method"`
	Unavailable  string      `json:"unavailable,omitempty"`
}

// hostRaw is what the next sample's CPU percent needs: Linux CPU ticks of the
// first cpu line of /proc/stat. Zero on macOS (its CPU comes from the process
// samples).
type hostRaw struct {
	busy, total uint64
}

// Fixed reasons. Parser errors carry only these, never file content.
var (
	errMemTotalMissing = errors.New("MemTotal missing")
	errMemAvailMissing = errors.New("MemAvailable missing")
	errMemBad          = errors.New("memory not readable")
	errCPUBad          = errors.New("cpu not readable")
	errLoadBad         = errors.New("load not readable")
)

// parseMeminfo reads MemTotal and MemAvailable (kB in the file) as bytes.
// MemAvailable is never guessed from MemFree: an old kernel without it is an
// error, and both numbers are then unmeasured.
func parseMeminfo(s string) (total, avail int64, err error) {
	var haveT, haveA bool
	for _, line := range strings.Split(s, "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok || (key != "MemTotal" && key != "MemAvailable") {
			continue
		}
		f := strings.Fields(rest)
		if len(f) != 2 || f[1] != "kB" {
			return 0, 0, errMemBad
		}
		n, perr := strconv.ParseInt(f[0], 10, 64)
		if perr != nil || n < 0 || n > math.MaxInt64/1024 {
			return 0, 0, errMemBad
		}
		if key == "MemTotal" {
			total, haveT = n*1024, true
		} else {
			avail, haveA = n*1024, true
		}
	}
	switch {
	case !haveT:
		return 0, 0, errMemTotalMissing
	case !haveA:
		return 0, 0, errMemAvailMissing
	case total == 0 || avail > total:
		return 0, 0, errMemBad
	}
	return total, avail, nil
}

// parseCPULine reads the aggregate "cpu" line of /proc/stat (the first line;
// "cpu0" and the other per-core lines are not it). total sums user, nice,
// system, idle, iowait, irq, softirq and steal (guest time is already inside
// user); busy = total - idle - iowait. The kernel prints "cpu" followed by
// two spaces, which Fields handles.
func parseCPULine(s string) (busy, total uint64, err error) {
	line, _, _ := strings.Cut(s, "\n")
	f := strings.Fields(line)
	if len(f) < 6 || f[0] != "cpu" { // name + user nice system idle iowait
		return 0, 0, errCPUBad
	}
	f = f[1:]
	if len(f) > 8 {
		f = f[:8]
	}
	var idle uint64
	for i, w := range f {
		n, perr := strconv.ParseUint(w, 10, 64)
		if perr != nil {
			return 0, 0, errCPUBad
		}
		total += n
		if i == 3 || i == 4 { // idle, iowait
			idle += n
		}
	}
	if total == 0 || idle > total {
		return 0, 0, errCPUBad
	}
	return total - idle, total, nil
}

// parseLoadavg reads the three load averages from /proc/loadavg.
func parseLoadavg(s string) ([3]float64, error) {
	var l [3]float64
	f := strings.Fields(s)
	if len(f) < 3 {
		return l, errLoadBad
	}
	for i := range l {
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return l, errLoadBad
		}
		l[i] = v
	}
	return l, nil
}

// darwinLoadavgSize is struct loadavg { uint32 ldavg[3]; long fscale } on
// arm64 and amd64 macOS: 12 bytes, 4 bytes of padding, an 8-byte long.
const darwinLoadavgSize = 24

// parseDarwinLoadavg reads the raw vm.loadavg sysctl (little-endian on both
// Mac architectures). Each average is ldavg[i] / fscale.
func parseDarwinLoadavg(b []byte) ([3]float64, error) {
	var l [3]float64
	if len(b) < darwinLoadavgSize {
		return l, errLoadBad
	}
	fscale := binary.LittleEndian.Uint64(b[16:24])
	if fscale == 0 || fscale > 1<<24 {
		return l, errLoadBad
	}
	for i := range l {
		l[i] = float64(binary.LittleEndian.Uint32(b[4*i:])) / float64(fscale)
	}
	return l, nil
}

// cpuDelta is the host CPU percent between two Linux tick readings: nil with
// no earlier reading, no ticks in between or counters that went down (never a
// 0 that means "unknown"). A zero prev is a failed earlier read, not a
// reading: no since-boot average. 100 = every core busy; capped there.
func cpuDelta(prev *hostRaw, cur hostRaw) *float64 {
	if prev == nil || prev.total == 0 || cur.total <= prev.total || cur.busy < prev.busy {
		return nil
	}
	c := capHost(float64(cur.busy-prev.busy) / float64(cur.total-prev.total) * 100)
	return &c
}

// sumCPU is the host CPU percent from per-process rates (macOS): their sum
// over the cores, capped at 100. nil when there are no rates (the first
// sample, or every pid unknown) or no cores: no figure, never a 0.
func sumCPU(cpuPct map[int]float64, cores int) *float64 {
	if len(cpuPct) == 0 || cores < 1 {
		return nil
	}
	var sum float64
	for _, v := range cpuPct {
		sum += v
	}
	c := capHost(sum / float64(cores))
	return &c
}

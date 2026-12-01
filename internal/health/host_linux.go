package health

import (
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/procinfo"
)

// readHost reads the host's memory, CPU ticks and load from /proc. The process
// list and per-process rates are not used on Linux (the kernel's own tick
// counters are exact); prev is the previous reading, nil on the first sample
// (CPUPercent then stays nil: measuring). The returned hostRaw is the next
// call's prev; it is zero when the ticks could not be read.
func readHost(_ []procinfo.Proc, _ map[int]float64, prev *hostRaw) (Host, hostRaw) {
	h := Host{At: time.Now(), Cores: runtime.NumCPU(), Method: hostMethodProc}
	var raw hostRaw
	var why []string

	if b, err := os.ReadFile("/proc/meminfo"); err != nil {
		why = append(why, errMemBad.Error())
	} else if total, avail, err := parseMeminfo(string(b)); err != nil {
		why = append(why, err.Error())
	} else {
		h.MemTotal, h.MemAvailable = &total, &avail
	}

	if b, err := os.ReadFile("/proc/stat"); err != nil {
		why = append(why, errCPUBad.Error())
	} else if busy, total, err := parseCPULine(string(b)); err != nil {
		why = append(why, err.Error())
	} else {
		raw = hostRaw{busy: busy, total: total}
		h.CPUPercent = cpuDelta(prev, raw)
	}

	if b, err := os.ReadFile("/proc/loadavg"); err != nil {
		why = append(why, errLoadBad.Error())
	} else if l, err := parseLoadavg(string(b)); err != nil {
		why = append(why, err.Error())
	} else {
		h.Load = &l
	}
	h.Unavailable = strings.Join(why, "; ")
	return h, raw
}

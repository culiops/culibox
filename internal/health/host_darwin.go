package health

import (
	"os"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/culiops/culibox/internal/procinfo"
)

// readHost reads the host's memory and load by sysctl and takes its CPU from
// the process samples. "Available" is approximate: free + purgeable +
// pageable-external pages (what macOS can hand back without swapping), and
// Method says so. CPU is the sum of every sampled process's rate over the
// cores, capped at 100 (100 = every core busy); cpuPct is nil (or empty) on the first
// sample, so CPUPercent stays nil (measuring). prev is unused (no tick
// counters); the returned hostRaw is zero.
func readHost(_ []procinfo.Proc, cpuPct map[int]float64, _ *hostRaw) (Host, hostRaw) {
	h := Host{At: time.Now(), Cores: runtime.NumCPU(), Method: hostMethodDarwin}
	var why []string

	if total, avail, ok := darwinMem(); ok {
		h.MemTotal, h.MemAvailable = &total, &avail
	} else {
		why = append(why, errMemBad.Error())
	}

	h.CPUPercent = sumCPU(cpuPct, h.Cores)

	if b, err := unix.SysctlRaw("vm.loadavg"); err != nil {
		why = append(why, errLoadBad.Error())
	} else if l, err := parseDarwinLoadavg(b); err != nil {
		why = append(why, err.Error())
	} else {
		h.Load = &l
	}
	h.Unavailable = strings.Join(why, "; ")
	return h, hostRaw{}
}

// darwinMem returns installed memory and the approximate available bytes.
// Any failed sysctl leaves both unmeasured.
func darwinMem() (total, avail int64, ok bool) {
	memsize, err := unix.SysctlUint64("hw.memsize")
	if err != nil || memsize == 0 || memsize > 1<<62 {
		return 0, 0, false
	}
	// hw.pagesize is a 64-bit sysctl on macOS (SysctlUint32 would fail); the
	// runtime reports the VM page size: 16384 on Apple silicon, 4096 on Intel.
	pagesize := os.Getpagesize()
	if pagesize <= 0 {
		return 0, 0, false
	}
	var pages uint64
	for _, name := range []string{"vm.page_free_count", "vm.page_purgeable_count", "vm.page_pageable_external_count"} {
		n, err := unix.SysctlUint32(name)
		if err != nil {
			return 0, 0, false
		}
		pages += uint64(n)
	}
	a := pages * uint64(pagesize)
	if a > memsize {
		a = memsize
	}
	return int64(memsize), int64(a), true
}

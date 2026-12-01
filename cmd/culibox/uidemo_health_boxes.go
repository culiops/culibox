//go:build uidemo

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/health"
)

// AB_UIDEMO_HEALTH=atcap: the mockup's three sessions (docs/handover/box/
// 256-130-mockup). The live sessions, ordered by id, are: the first boxed in
// ab-box-de01 at its memory cap (5.6 of 5.7 GiB, PSI 50, biggest process
// chromium 4.5 GB, 88 % of 2 CPUs), the second a host session, the third boxed
// in ab-box-de02 (1.2 of 5.7 GiB, 34 % of 2 CPUs). Box names are hex, as the
// service demands of a real one. Any further live session stays a host one.
const (
	demoBoxCapped = "ab-box-de01"
	demoBoxCalm   = "ab-box-de02"
)

// demoBoxLoad is a box's fixed cgroup numbers and its processes.
type demoBoxLoad struct {
	mem, memMax int64
	psi         float64
	cores       float64 // CPUs in use, of a 2-CPU cap
	procs       []demoProc
}

// demoProc is one `docker top` row: its CPU is cores of one CPU, and its TIME
// grows by that much every wall second, so the rates are steady.
type demoProc struct {
	pid, ppid int
	stat      string
	rssMB     int64
	cpu       float64
	ageSec    int
	comm      string
}

var demoLoads = map[string]demoBoxLoad{
	demoBoxCapped: {
		mem: 56 * demoGiB / 10, memMax: 57 * demoGiB / 10, psi: 50, cores: 1.76,
		procs: []demoProc{
			{91844, 91702, "D", 4500, 0.62, 6 * 60, "chromium"},
			{91702, 90377, "S", 410, 0.44, 7 * 60, "node"},
			{90377, 90370, "S", 380, 0.08, 48 * 60, "claude"},
			{90391, 90377, "S", 160, 0, 48 * 60, "node"},
			{91688, 91702, "S", 120, 0.02, 7 * 60, "playwright"},
			{91850, 91844, "S", 12, 0, 6 * 60, "chrome_crashpad"},
			{90370, 90301, "S", 4, 0, 52 * 60, "bash"},
			{90301, 0, "S", 1, 0, 2 * 3600, "tini"},
		},
	},
	demoBoxCalm: {
		mem: 12 * demoGiB / 10, memMax: 57 * demoGiB / 10, psi: 0, cores: 0.68,
		procs: []demoProc{
			{80377, 80370, "S", 900, 0.5, 31 * 60, "claude"},
			{80391, 80377, "S", 230, 0.16, 31 * 60, "node"},
			{80370, 80301, "S", 4, 0, 33 * 60, "bash"},
			{80301, 0, "S", 1, 0, 3600, "tini"},
		},
	},
}

// demoBoxes is the fake box reader and, through demoDocker, the fake docker's
// inspect and top answers for the demo boxes.
type demoBoxes struct{ start time.Time }

func newDemoBoxes() *demoBoxes { return &demoBoxes{start: time.Now()} }

func (d *demoBoxes) elapsed() float64 { return time.Since(d.start).Seconds() }

func demoPid(name string) int { return map[string]int{demoBoxCapped: 91000, demoBoxCalm: 81000}[name] }

// ReadBoxes implements health.BoxReader.
func (d *demoBoxes) ReadBoxes(_ context.Context, refs []health.BoxRef) (map[string]health.BoxRead, *health.VMRead, error) {
	out := make(map[string]health.BoxRead, len(refs))
	for _, r := range refs {
		l, ok := demoLoads[r.Name]
		if !ok {
			out[r.Name] = health.BoxRead{Unavailable: "box not running"}
			continue
		}
		usec := int64((60 + d.elapsed()) * l.cores * 1e6)
		out[r.Name] = health.BoxRead{Files: map[string]string{
			"memory.current": fmt.Sprint(l.mem),
			"memory.max":     fmt.Sprint(l.memMax),
			"memory.events":  "low 0\nhigh 0\nmax 12\noom 0\noom_kill 0\n",
			"memory.pressure": fmt.Sprintf("some avg10=0.00 avg60=0.00 avg300=0.00 total=0\n"+
				"full avg10=0.00 avg60=%.2f avg300=0.00 total=0\n", l.psi),
			"cpu.stat": fmt.Sprintf("usage_usec %d\nuser_usec 0\nsystem_usec 0\n", usec),
			"cpu.max":  "200000 100000",
		}}
	}
	return out, nil, nil
}

// inspect answers `docker inspect --type container --format ... <names>`.
func (d *demoBoxes) inspect(args []string) (string, error) {
	var b strings.Builder
	for _, n := range args[5:] {
		if _, ok := demoLoads[n]; !ok {
			return "", fmt.Errorf("uidemo docker: no box %q", n)
		}
		fmt.Fprintf(&b, "/%s %s %d\n", n, strings.Repeat(n[len(n)-1:], 64), demoPid(n))
	}
	return b.String(), nil
}

// top answers `docker top <box> -o pid,rss,comm` and `-o pid,ppid,stat,rss,
// etime,time,comm`.
func (d *demoBoxes) top(args []string) (string, error) {
	l, ok := demoLoads[args[1]]
	if !ok || len(args) != 4 {
		return "", fmt.Errorf("uidemo docker: unexpected top %q", args)
	}
	var b strings.Builder
	switch args[3] {
	case "pid,rss,comm":
		b.WriteString("PID RSS COMMAND\n")
		for _, p := range l.procs {
			fmt.Fprintf(&b, "%d %d %s\n", p.pid, p.rssMB*1024, p.comm)
		}
	case "pid,ppid,stat,rss,etime,time,comm":
		b.WriteString("PID PPID STAT RSS ELAPSED TIME COMMAND\n")
		el := d.elapsed()
		for _, p := range slices.Clone(l.procs) {
			fmt.Fprintf(&b, "%d %d %s %d %s %s %s\n", p.pid, p.ppid, p.stat, p.rssMB*1024,
				psClock(p.ageSec+int(el)), psClock(int((60+el)*p.cpu)), p.comm)
		}
	default:
		return "", fmt.Errorf("uidemo docker: unexpected top columns %q", args[3])
	}
	return b.String(), nil
}

// psClock is ps's [HH:]MM:SS.
func psClock(sec int) string {
	if sec >= 3600 {
		return fmt.Sprintf("%02d:%02d:%02d", sec/3600, sec/60%60, sec%60)
	}
	return fmt.Sprintf("%02d:%02d", sec/60, sec%60)
}

// demoSessionBoxes returns the demo's live sessions: base's (or pids') ids,
// sorted so "first" is the same every time, the first boxed capped, the second
// host, the third boxed calm, the rest host.
func demoSessionBoxes(base func() map[string]string, pids func() map[string]int) func() map[string]string {
	var mu sync.Mutex
	return func() map[string]string {
		mu.Lock()
		defer mu.Unlock()
		var ids []string
		if base != nil {
			for id := range base() {
				ids = append(ids, id)
			}
		} else if pids != nil {
			for id := range pids() {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
		out := make(map[string]string, len(ids))
		for i, id := range ids {
			switch i {
			case 0:
				out[id] = demoBoxCapped
			case 2:
				out[id] = demoBoxCalm
			default:
				out[id] = ""
			}
		}
		return out
	}
}

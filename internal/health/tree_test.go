package health

import (
	"testing"
	"time"

	"github.com/culiops/culibox/internal/procinfo"
)

func TestCPUPercents(t *testing.T) {
	prevAt := time.Unix(1000, 0)
	curAt := prevAt.Add(time.Second)
	prev := []procinfo.Proc{
		{PID: 10, StartUnix: 500, CPUTime: time.Second},
		{PID: 11, StartUnix: 500, CPUTime: 5 * time.Second},
		{PID: 12, StartUnix: 400, CPUTime: time.Second}, // reused below
	}
	cur := []procinfo.Proc{
		{PID: 10, StartUnix: 500, CPUTime: 1500 * time.Millisecond},
		{PID: 11, StartUnix: 500, CPUTime: 2 * time.Second},           // went down
		{PID: 12, StartUnix: 1000.5, CPUTime: 300 * time.Millisecond}, // reused, started after prevAt
		{PID: 13, StartUnix: 100, CPUTime: time.Second},               // old, missing from prev
		{PID: 14, StartUnix: 1000.2, CPUTime: 100 * time.Millisecond}, // new
	}
	got := CPUPercents(prev, cur, prevAt, curAt)
	if v := got[10]; v < 49.99 || v > 50.01 {
		t.Errorf("pid 10 = %v, want 50", v)
	}
	if _, ok := got[11]; ok {
		t.Errorf("pid 11 (counter went down) must be absent, got %v", got[11])
	}
	if v := got[12]; v < 29.99 || v > 30.01 {
		t.Errorf("pid 12 (reused) = %v, want 30", v)
	}
	if _, ok := got[13]; ok {
		t.Errorf("pid 13 (old, missing from prev) must be absent")
	}
	if v := got[14]; v < 9.99 || v > 10.01 {
		t.Errorf("pid 14 (new) = %v, want 10", v)
	}
	for pid, v := range got {
		if v < 0 {
			t.Errorf("pid %d negative: %v", pid, v)
		}
	}
	if CPUPercents(nil, cur, prevAt, curAt) != nil {
		t.Error("first sample must give a nil map")
	}
	if CPUPercents(prev, cur, curAt, curAt) != nil {
		t.Error("no wall time must give a nil map")
	}
	if CPUPercents(prev, cur, prevAt, prevAt.Add(500*time.Millisecond)) != nil {
		t.Error("under one second of wall time must give no rate")
	}
}

func TestDescendantsCycleSafe(t *testing.T) {
	ps := []procinfo.Proc{
		{PID: 1, PPID: 3}, {PID: 2, PPID: 1}, {PID: 3, PPID: 2}, {PID: 9, PPID: 8},
	}
	got := Descendants(ps, 1)
	if len(got) != 3 {
		t.Fatalf("got %d procs, want 3 (the loop, each once): %+v", len(got), got)
	}
	if got[0].PID != 1 {
		t.Errorf("root must come first, got %d", got[0].PID)
	}
	self := []procinfo.Proc{{PID: 5, PPID: 5}, {PID: 6, PPID: 5}}
	if got := Descendants(self, 5); len(got) != 2 {
		t.Errorf("a self-ppid root: got %d procs, want 2", len(got))
	}
	if n := len(Descendants(ps, 77)); n != 0 {
		t.Errorf("a root not in the table gives nothing, got %d", n)
	}
}

func TestKindOf(t *testing.T) {
	for comm, want := range map[string]string{
		"abduco": "abduco", "docker": "docker", "git": "git",
		"colima": "colima", "limactl": "colima", "ssh": "other",
		"claude": "other", "bash": "other", "": "other",
	} {
		if got := KindOf(comm); got != want {
			t.Errorf("KindOf(%q) = %q, want %q", comm, got, want)
		}
	}
}

func TestCountKindsSSH(t *testing.T) {
	underColima := []procinfo.Proc{
		{PID: 2, PPID: 1, Comm: "limactl"}, {PID: 3, PPID: 2, Comm: "ssh"},
		{PID: 4, PPID: 3, Comm: "ssh"}, // a deeper ssh still has a colima ancestor
	}
	hostPush := []procinfo.Proc{
		{PID: 2, PPID: 1, Comm: "git"}, {PID: 3, PPID: 2, Comm: "ssh"},
	}
	// The colima process is not in the counted set: the chain stops at pid 9.
	orphan := []procinfo.Proc{{PID: 3, PPID: 9, Comm: "ssh"}}
	loop := []procinfo.Proc{{PID: 5, PPID: 6, Comm: "ssh"}, {PID: 6, PPID: 5, Comm: "ssh"}}
	for _, c := range []struct {
		name string
		goos string
		ps   []procinfo.Proc
		want map[string]int
	}{
		{"mac, ssh under limactl", "darwin", underColima, map[string]int{"colima": 3}},
		{"mac, host git push over ssh", "darwin", hostPush, map[string]int{"git": 1, "other": 1}},
		{"mac, ssh with no colima in the tree", "darwin", orphan, map[string]int{"other": 1}},
		{"mac, ppid loop terminates", "darwin", loop, map[string]int{"other": 2}},
		{"linux, ssh under limactl is still other", "linux", underColima, map[string]int{"colima": 1, "other": 2}},
		{"linux, host git push over ssh", "linux", hostPush, map[string]int{"git": 1, "other": 1}},
	} {
		got := countKinds(c.ps, c.goos)
		if len(got) != len(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
			continue
		}
		for k, n := range c.want {
			if got[k] != n {
				t.Errorf("%s: got %v, want %v", c.name, got, c.want)
				break
			}
		}
	}
}

func TestSumUsageCapsCPUAtWholeHost(t *testing.T) {
	// A forward clock step made old processes look new: 10 cores' worth.
	ps := []procinfo.Proc{{PID: 1, RSS: 1}, {PID: 2, RSS: 1}}
	u := sumUsage(ps, map[int]float64{1: 800, 2: 800}, 4)
	if u.CPUPercent == nil || *u.CPUPercent != 100 {
		t.Errorf("CPUPercent = %v, want 100 (the whole host is the ceiling)", deref(u.CPUPercent))
	}
	u = sumUsage(ps, map[int]float64{1: 100, 2: 100}, 4)
	if u.CPUPercent == nil || *u.CPUPercent != 50 {
		t.Errorf("below the cap the value is untouched, got %v", deref(u.CPUPercent))
	}
}

func TestSumUsageSkipsUnmeasured(t *testing.T) {
	ps := []procinfo.Proc{
		{PID: 1, RSS: 100}, {PID: 2, RSS: -1}, {PID: 3, RSS: 50},
	}
	pct := map[int]float64{1: 100, 2: 100, 3: 100}
	u := sumUsage(ps, pct, 4)
	if u.RSS != 150 {
		t.Errorf("RSS = %d, want 150 (the unmeasured one is skipped, never subtracted)", u.RSS)
	}
	if u.Procs != 3 || !u.Partial {
		t.Errorf("Procs=%d Partial=%v, want 3 and partial", u.Procs, u.Partial)
	}
	if u.CPUPercent == nil || *u.CPUPercent < 74.99 || *u.CPUPercent > 75.01 {
		t.Errorf("CPUPercent = %v, want 75 (3 procs x 100 / 4 cores; CPU is kept when RSS is not measured)", u.CPUPercent)
	}
	if u := sumUsage(ps, nil, 4); u.CPUPercent != nil {
		t.Errorf("nil pct must give nil CPU, got %v", *u.CPUPercent)
	}
	if u := sumUsage(ps[:1], pct, 4); u.Partial {
		t.Error("a fully measured set is not partial")
	}
	// Memory and CPU are summed independently: an unmeasured RSS keeps its CPU.
	u = sumUsage([]procinfo.Proc{{PID: 1, RSS: -1}, {PID: 3, RSS: 50}}, map[int]float64{1: 40, 3: 40}, 1)
	if u.RSS != 50 || u.CPUPercent == nil || *u.CPUPercent != 80 || !u.Partial {
		t.Errorf("RSS -1 must still contribute CPU: %+v", u)
	}
	// A proc missing from pct has unknown CPU: skipped, partial.
	u = sumUsage([]procinfo.Proc{{PID: 1, RSS: 1}, {PID: 7, RSS: 1}}, pct, 1)
	if !u.Partial || u.CPUPercent == nil || *u.CPUPercent != 100 {
		t.Errorf("unknown CPU must be skipped and partial: %+v", u)
	}
}

// deref prints a *float64 in a failure message: the value, or "nil".
func deref(p *float64) any {
	if p == nil {
		return "nil"
	}
	return *p
}

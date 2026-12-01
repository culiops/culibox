package health

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/procinfo"
)

func TestChildrenUnionAbducoNotDescendant(t *testing.T) {
	const self = 100
	procs := []procinfo.Proc{
		{PID: self, PPID: 1, Comm: "culibox", RSS: 1000},
		{PID: 101, PPID: self, Comm: "git", RSS: 10},
		// session a: abduco -> claude -> bash, not under the server
		{PID: 200, PPID: 1, Comm: "abduco", RSS: 10},
		{PID: 201, PPID: 200, Comm: "claude", RSS: 10},
		{PID: 202, PPID: 201, Comm: "bash", RSS: 10},
		// session b
		{PID: 300, PPID: 1, Comm: "abduco", RSS: 10},
		{PID: 301, PPID: 300, Comm: "claude", RSS: 10},
		{PID: 302, PPID: 301, Comm: "bash", RSS: 10},
		{PID: 999, PPID: 1, Comm: "unrelated", RSS: 5000},
	}
	// 302 is named by both sessions: it must be counted once.
	_, ch := serverAndChildrenOf(procs, nil, time.Time{}, time.Unix(2000, 0), self,
		map[string]int{"a": 200, "b": 300, "c": 302}, time.Unix(1990, 0), "v1", 4)
	want := map[string]int{"abduco": 2, "git": 1, "other": 4}
	if len(ch.ByKind) != len(want) {
		t.Fatalf("ByKind = %v, want %v", ch.ByKind, want)
	}
	for k, n := range want {
		if ch.ByKind[k] != n {
			t.Errorf("ByKind[%s] = %d, want %d (all: %v)", k, ch.ByKind[k], n, ch.ByKind)
		}
	}
	if ch.All.Procs != 8 {
		t.Errorf("All.Procs = %d, want 8 (server + 7)", ch.All.Procs)
	}
	if ch.All.RSS != 1000+70 {
		t.Errorf("All.RSS = %d, want 1070", ch.All.RSS)
	}
	if ch.Sessions != 3 || ch.Method != "process-tree" {
		t.Errorf("Sessions=%d Method=%q", ch.Sessions, ch.Method)
	}
	if ch.All.CPUPercent != nil {
		t.Error("first sample: CPU must be nil (measuring)")
	}
}

func TestChildrenRSSUnavailableIsPartial(t *testing.T) {
	procs := []procinfo.Proc{
		{PID: 1, PPID: 0, Comm: "culibox", RSS: 100},
		{PID: 2, PPID: 1, Comm: "git", RSS: -1},
	}
	_, ch := serverAndChildrenOf(procs, nil, time.Time{}, time.Unix(2000, 0), 1, nil, time.Unix(1990, 0), "v", 1)
	if ch.All.RSS != 100 || !ch.All.Partial || ch.All.Procs != 2 {
		t.Errorf("All = %+v, want RSS 100, partial, 2 procs", ch.All)
	}
}

func TestServerStats(t *testing.T) {
	const self = 100
	start := time.Unix(1990, 0)
	at := time.Unix(2000, 0)
	procs := []procinfo.Proc{{PID: self, PPID: 1, Comm: "culibox", RSS: 4096, StartUnix: 1990, CPUTime: time.Second}}
	srv, ch := serverAndChildrenOf(procs, nil, time.Time{}, at, self, nil, start, "v1.2", 4)
	if srv.Goroutines <= 0 || srv.FDs == nil || *srv.FDs <= 0 {
		t.Errorf("Goroutines=%d FDs=%v, want > 0", srv.Goroutines, srv.FDs)
	}
	if srv.UptimeSec != 10 {
		t.Errorf("UptimeSec = %d, want 10", srv.UptimeSec)
	}
	if srv.RSS == nil || *srv.RSS != 4096 || srv.Version != "v1.2" || srv.Unavailable != "" {
		t.Errorf("srv = %+v", srv)
	}
	if srv.CPUPercent != nil {
		t.Error("CPU must be nil on the first sample")
	}
	if ch.All.Procs != 1 || len(ch.ByKind) != 0 {
		t.Errorf("a lone server has no children: %+v", ch)
	}

	// Second sample: 0.5 s of CPU over 2 s wall on 4 cores = 6.25 % of the host.
	procs2 := []procinfo.Proc{{PID: self, PPID: 1, Comm: "culibox", RSS: 4096, StartUnix: 1990, CPUTime: 1500 * time.Millisecond}}
	srv, _ = serverAndChildrenOf(procs2, procs, at, at.Add(2*time.Second), self, nil, start, "v1.2", 4)
	if srv.CPUPercent == nil || *srv.CPUPercent < 6.24 || *srv.CPUPercent > 6.26 {
		t.Errorf("CPUPercent = %v, want 6.25", srv.CPUPercent)
	}
	b, _ := json.Marshal(Server{})
	if strings.Contains(string(b), "cpu_percent") {
		t.Errorf("cpu_percent must be absent while measuring: %s", b)
	}
}

func TestServerCPUCappedAtWholeHost(t *testing.T) {
	const self = 100
	start := time.Unix(1990, 0)
	prevAt := time.Unix(2000, 0)
	at := prevAt.Add(2 * time.Second)
	prev := []procinfo.Proc{{PID: 7, PPID: 1, Comm: "other", StartUnix: 1, CPUTime: time.Second}}
	// Absent from prev and "started after prevAt" (a clock step): 10 s of CPU
	// over 2 s of wall time is 500 % of one core, more than a 1-core host.
	procs := []procinfo.Proc{
		{PID: self, PPID: 1, Comm: "culibox", RSS: 1, StartUnix: 2001, CPUTime: 10 * time.Second},
		{PID: 101, PPID: self, Comm: "git", RSS: 1, StartUnix: 2001, CPUTime: 10 * time.Second},
	}
	srv, ch := serverAndChildrenOf(procs, prev, prevAt, at, self, nil, start, "v", 1)
	if srv.CPUPercent == nil || *srv.CPUPercent != 100 {
		t.Errorf("Server CPUPercent = %v, want 100", deref(srv.CPUPercent))
	}
	if ch.All.CPUPercent == nil || *ch.All.CPUPercent != 100 {
		t.Errorf("Children CPUPercent = %v, want 100", deref(ch.All.CPUPercent))
	}
}

func TestServerNotInTableIsUnavailable(t *testing.T) {
	srv, ch := serverAndChildrenOf(nil, nil, time.Time{}, time.Unix(2000, 0), 100, nil, time.Unix(1990, 0), "v", 1)
	if srv.Unavailable == "" || ch.Unavailable == "" {
		t.Errorf("an empty process table must say unavailable: %+v %+v", srv, ch)
	}
	if srv.RSS != nil || srv.CPUPercent != nil {
		t.Errorf("unmeasured RSS/CPU must be nil, not 0: %+v", srv)
	}
	b, _ := json.Marshal(srv)
	if strings.Contains(string(b), `"rss"`) {
		t.Errorf("rss must be absent when not measured: %s", b)
	}
}

func TestServerRSSUnavailableIsNilNotZero(t *testing.T) {
	procs := []procinfo.Proc{{PID: 1, Comm: "culibox", RSS: -1, StartUnix: 1990, CPUTime: time.Second}}
	srv, _ := serverAndChildrenOf(procs, nil, time.Time{}, time.Unix(2000, 0), 1, nil, time.Unix(1990, 0), "v", 1)
	if srv.RSS != nil || srv.Unavailable == "" {
		t.Errorf("RSS -1 must be nil with a reason: %+v", srv)
	}
	if srv.FDs == nil {
		t.Error("FDs were measured and must be present")
	}
}

func TestChildrenSessionPidAlsoServerDescendantCountedOnce(t *testing.T) {
	procs := []procinfo.Proc{
		{PID: 1, PPID: 0, Comm: "culibox", RSS: 1},
		{PID: 2, PPID: 1, Comm: "abduco", RSS: 1},
		{PID: 3, PPID: 2, Comm: "claude", RSS: 1},
	}
	_, ch := serverAndChildrenOf(procs, nil, time.Time{}, time.Unix(2000, 0), 1,
		map[string]int{"a": 2}, time.Unix(1990, 0), "v", 1)
	if ch.ByKind["abduco"] != 1 || ch.ByKind["other"] != 1 || ch.All.Procs != 3 {
		t.Errorf("ByKind=%v All.Procs=%d, want each once", ch.ByKind, ch.All.Procs)
	}
}

// serverAndChildrenOf is serverAndChildren from raw tables, as one sample
// builds them: the index of procs and the rates since prev.
func serverAndChildrenOf(procs, prev []procinfo.Proc, prevAt, at time.Time, self int,
	sessions map[string]int, start time.Time, version string, cores int) (Server, Children) {
	return serverAndChildren(newProcIndex(procs), CPUPercents(prev, procs, prevAt, at), at, self, sessions, start, version, cores)
}

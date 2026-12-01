package health

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/procinfo"
)

// procRig is a Service on a fake clock whose process table is a fake: one
// reading per call, the server using cpu of CPU time more per reading.
type procRig struct {
	t     *testing.T
	clk   *manualClock
	svc   *Service
	mu    sync.Mutex
	calls int
	cpu   func(n int) time.Duration // CPU time of the server at reading n (1-based)
	err   error
	extra []procinfo.Proc
}

func newProcRig(t *testing.T, mod func(*Options)) *procRig {
	t.Helper()
	r := &procRig{t: t, clk: newManualClock()}
	r.cpu = func(n int) time.Duration { return time.Duration(n) * time.Second }
	o := Options{
		DataDir: t.TempDir(),
		Now:     r.clk.Now,
		Procs:   r.procs,
		Version: "v-test",
	}
	if mod != nil {
		mod(&o)
	}
	r.svc = newService(o, r.clk)
	r.svc.cores = 4
	return r
}

func (r *procRig) procs() ([]procinfo.Proc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	me := procinfo.Proc{PID: os.Getpid(), PPID: 1, Comm: "culibox", RSS: 50 << 20, CPUTime: r.cpu(r.calls)}
	return append([]procinfo.Proc{me}, r.extra...), nil
}

func (r *procRig) readings() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// settle waits until the sampler is parked on the clock or has exited.
func (r *procRig) settle() {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !(r.clk.blocked() || !r.svc.sampler.running()) {
		if time.Now().After(deadline) {
			r.t.Fatal("sampler never settled")
		}
		time.Sleep(100 * time.Microsecond)
	}
}

// step moves the clock by d and waits for the sampler to settle again.
func (r *procRig) step(d time.Duration) {
	r.t.Helper()
	r.clk.advance(d)
	r.settle()
}

func (r *procRig) json() string {
	b, err := json.Marshal(r.svc.Health())
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func TestHealthTouchesFastLease(t *testing.T) {
	r := newProcRig(t, nil)
	for i := 0; i < 3; i++ {
		r.svc.Touch(LeaseFast)
		r.clk.advance(300 * time.Millisecond)
	}
	r.settle()
	if n := r.readings(); n != 1 {
		t.Fatalf("3 touches within 1 s took %d samples, want 1", n)
	}
	// The clock is at 0.9 s, the last touch at 0.6 s: the lease lives to 15.6 s.
	r.step(5 * time.Second)
	r.step(5 * time.Second)
	if n := r.readings(); n != 3 {
		t.Errorf("readings = %d while the lease is live, want 3", n)
	}
	// No touch for 16 s: stopped, and it stays stopped.
	r.step(5 * time.Second)
	if r.svc.sampler.running() {
		t.Error("sampler still running after the lease lapsed")
	}
	n := r.readings()
	r.step(time.Minute)
	if got := r.readings(); got != n {
		t.Errorf("a stopped sampler read the table: %d -> %d", n, got)
	}
}

func TestHealthMeasuringFirst(t *testing.T) {
	r := newProcRig(t, nil)
	snap := r.svc.Health()
	if !snap.Measuring || snap.Server != nil || snap.Children != nil {
		t.Fatalf("before any sample: %+v", snap)
	}
	r.svc.Touch(LeaseFast)
	r.settle()
	if r.readings() != 1 {
		t.Fatalf("readings = %d", r.readings())
	}
	snap = r.svc.Health()
	if snap.Server == nil || snap.Children == nil {
		t.Fatalf("after one sample: %+v", snap)
	}
	if snap.Server.CPUPercent != nil || snap.Server.RSS == nil || *snap.Server.RSS != 50<<20 {
		t.Errorf("server after one sample = %+v, want RSS and no CPU yet", snap.Server)
	}
	if strings.Contains(r.json(), "cpu_percent") {
		t.Errorf("cpu_percent present after one sample: %s", r.json())
	}
	if snap.Server.Unavailable != "" {
		t.Errorf("a first sample is measuring, not unavailable: %q", snap.Server.Unavailable)
	}
	r.step(5 * time.Second)
	snap = r.svc.Health()
	if snap.Server.CPUPercent == nil {
		t.Fatalf("no CPU after two samples: %+v", snap.Server)
	}
	// 5 s of wall time, 1 s of CPU, 4 cores: 5 % of the host.
	if got := *snap.Server.CPUPercent; got < 4.9 || got > 5.1 {
		t.Errorf("cpu = %v, want 5", got)
	}
	if snap.Server.Unavailable != "" {
		t.Errorf("Unavailable = %q", snap.Server.Unavailable)
	}
	if snap.Server.Version != "v-test" || snap.Server.UptimeSec != 5 {
		t.Errorf("version/uptime = %q/%d", snap.Server.Version, snap.Server.UptimeSec)
	}
}

// A server CPU rate that never comes must say so after two samples.
func TestHealthCPUNeverMeasured(t *testing.T) {
	r := newProcRig(t, nil)
	r.cpu = func(n int) time.Duration { return time.Duration(100-n) * time.Second } // counter goes down
	r.svc.Touch(LeaseFast)
	r.settle()
	if u := r.svc.Health().Server.Unavailable; u != "" {
		t.Errorf("first sample Unavailable = %q, want measuring", u)
	}
	r.step(5 * time.Second)
	s := r.svc.Health().Server
	if s.CPUPercent != nil || s.Unavailable != "CPU not measured" {
		t.Errorf("after two samples: %+v, want CPU absent and %q", s, "CPU not measured")
	}
}

func TestHealthProcsFailure(t *testing.T) {
	r := newProcRig(t, nil)
	r.err = os.ErrPermission
	r.svc.Touch(LeaseFast)
	r.settle()
	snap := r.svc.Health()
	if snap.Server == nil || snap.Server.Unavailable != "process table not read" || snap.Server.RSS != nil {
		t.Errorf("server = %+v", snap.Server)
	}
	if snap.Children == nil || snap.Children.Unavailable == "" {
		t.Errorf("children = %+v", snap.Children)
	}
	if strings.Contains(r.json(), "permission") {
		t.Errorf("error text leaked: %s", r.json())
	}
}

func TestHealthCountsSessionTrees(t *testing.T) {
	r := newProcRig(t, func(o *Options) {
		o.SessionPids = func() map[string]int { return map[string]int{"s1": 900} }
	})
	r.extra = []procinfo.Proc{
		{PID: 900, PPID: 1, Comm: "abduco", RSS: 1 << 20},
		{PID: 901, PPID: 900, Comm: "claude", RSS: 100 << 20},
		{PID: 902, PPID: 901, Comm: "git", RSS: 2 << 20},
	}
	r.svc.Touch(LeaseFast)
	r.settle()
	c := r.svc.Health().Children
	if c.Sessions != 1 || c.ByKind[KindAbduco] != 1 || c.ByKind[KindGit] != 1 || c.All.Procs != 4 {
		t.Errorf("children = %+v", c)
	}
}

// A SessionPids that hangs must not wedge the sampler, and must not pile up
// one stuck goroutine per sample: while a call is still stuck, no new one starts.
func TestHealthSessionPidsBounded(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var entered atomic.Int64
	r := newProcRig(t, func(o *Options) {
		o.SessionPids = func() map[string]int { entered.Add(1); <-release; return nil }
	})
	r.svc.callMax = 20 * time.Millisecond
	r.svc.Touch(LeaseFast)
	r.settle()
	snap := r.svc.Health()
	if snap.Children == nil || snap.Children.Unavailable != "sessions not counted" || !snap.Children.All.Partial {
		t.Errorf("children = %+v", snap.Children)
	}
	r.step(5 * time.Second)
	r.step(5 * time.Second)
	if n := r.readings(); n != 3 {
		t.Fatalf("readings = %d, want 3 samples", n)
	}
	if n := entered.Load(); n != 1 {
		t.Errorf("SessionPids entered %d times over 3 samples, want 1 (single-flight)", n)
	}
	if c := r.svc.Health().Children; c == nil || c.Unavailable != "sessions not counted" {
		t.Errorf("children after a skipped call = %+v", c)
	}
}

// Once the stuck call returns, the next sample counts sessions again.
func TestHealthSessionPidsRecovers(t *testing.T) {
	release := make(chan struct{})
	var entered atomic.Int64
	r := newProcRig(t, func(o *Options) {
		o.SessionPids = func() map[string]int {
			if entered.Add(1) == 1 {
				<-release
			}
			return map[string]int{"s1": 900}
		}
	})
	r.svc.callMax = 20 * time.Millisecond
	r.svc.Touch(LeaseFast)
	r.settle()
	close(release)
	waitFor(t, "the stuck call to return", func() bool { return !r.svc.pidsBusy.Load() })
	r.step(5 * time.Second)
	if c := r.svc.Health().Children; c.Unavailable != "" || c.Sessions != 1 {
		t.Errorf("children = %+v, want sessions counted again", c)
	}
}

// A sample from before a long pause is not shown as current, and is no CPU
// baseline: a rate over an hour would be a lie.
func TestHealthStaleSampleIsMeasuring(t *testing.T) {
	r := newProcRig(t, nil)
	r.svc.Touch(LeaseFast)
	r.settle()
	r.step(5 * time.Second)
	if r.svc.Health().Server.CPUPercent == nil {
		t.Fatal("no CPU after two samples")
	}
	r.clk.advance(time.Hour) // the lease lapsed long ago
	r.settle()
	snap := r.svc.Health()
	if !snap.Measuring || snap.Server != nil || snap.Children != nil {
		t.Fatalf("an hour-old sample shown as current: %+v", snap)
	}
	r.svc.Touch(LeaseFast)
	r.settle()
	snap = r.svc.Health()
	if snap.Server == nil || snap.Server.CPUPercent != nil || snap.Server.Unavailable != "" {
		t.Errorf("first sample after the pause = %+v, want measuring (no CPU, not unavailable)", snap.Server)
	}
	r.step(5 * time.Second)
	if s := r.svc.Health().Server; s.CPUPercent == nil {
		t.Errorf("no CPU one interval after the restart: %+v", s)
	}
}

func TestTableNotReadKeepsEarlierReasons(t *testing.T) {
	srv := Server{Unavailable: "open files not counted; server not in the process table"}
	tableNotRead(&srv)
	if srv.Unavailable != "open files not counted; process table not read" {
		t.Errorf("Unavailable = %q", srv.Unavailable)
	}
	fds := 5
	srv = Server{FDs: &fds, Unavailable: "server not in the process table"}
	tableNotRead(&srv)
	if srv.Unavailable != "process table not read" {
		t.Errorf("Unavailable = %q", srv.Unavailable)
	}
}

func TestServiceWithoutProcsNeverSamples(t *testing.T) {
	s := New(Options{DataDir: t.TempDir()})
	s.Touch(LeaseFast) // no sampler: nothing to start
	snap := s.Health()
	if snap.Server != nil || snap.Children != nil {
		t.Errorf("snapshot = %+v", snap)
	}
}

func TestDiskNeverSamples(t *testing.T) {
	r := newProcRig(t, nil)
	for i := 0; i < 10; i++ {
		r.svc.Disk()
		r.svc.Banner()
	}
	if n := r.readings(); n != 0 || r.svc.sampler.running() {
		t.Errorf("Disk/Banner sampled: %d readings, running=%v", n, r.svc.sampler.running())
	}
	r.svc.Health() // reading the snapshot is not touching it either
	if n := r.readings(); n != 0 || r.svc.sampler.running() {
		t.Errorf("Health sampled: %d readings", n)
	}
}

// A SessionPids that panics is a failed lookup, never "0 sessions".
func TestHealthSessionPidsPanicIsNotZero(t *testing.T) {
	r := newProcRig(t, func(o *Options) {
		o.SessionPids = func() map[string]int { panic("boom") }
	})
	r.svc.Touch(LeaseFast)
	r.settle()
	c := r.svc.Health().Children
	if c == nil || c.Unavailable != "sessions not counted" || !c.All.Partial {
		t.Errorf("children = %+v, want sessions not counted", c)
	}
	waitFor(t, "the panicked call to finish", func() bool { return !r.svc.pidsBusy.Load() })
}

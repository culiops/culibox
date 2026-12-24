package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/procinfo"
)

// boxDocker is a docker that knows some boxes: inspect answers for them, top
// answers from canned output. Safe for the sampler's concurrent top calls.
type boxDocker struct {
	mu          sync.Mutex
	calls       [][]string
	pids        map[string]int    // box name -> init pid
	list        map[string]string // box name -> `top -o pid,ppid,...` output
	biggest     map[string]string // box name -> `top -o pid,rss,comm` output
	failInspect bool
	block       chan struct{} // non-nil: every call hangs until it closes
	onTop       func()        // non-nil: runs inside every top call
}

func (d *boxDocker) Stdout(ctx context.Context, args []string) (string, error) {
	d.mu.Lock()
	d.calls = append(d.calls, append([]string(nil), args...))
	block, fail, onTop := d.block, d.failInspect, d.onTop
	d.mu.Unlock()
	if onTop != nil && args[0] == "top" {
		onTop()
	}
	if _, ok := ctx.Deadline(); !ok {
		return "", errors.New("docker call without a timeout")
	}
	if block != nil {
		<-block // hung: deaf to its context too
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch args[0] {
	case "inspect":
		if fail {
			return "", errors.New("Error: No such object: /home/someone/secret")
		}
		var b strings.Builder
		for _, n := range args[5:] {
			fmt.Fprintf(&b, "/%s %s %d\n", n, strings.Repeat(n[len(n)-1:], 64), d.pids[n])
		}
		return b.String(), nil
	case "top":
		if args[3] == "pid,rss,comm" {
			return d.biggest[args[1]], nil
		}
		return d.list[args[1]], nil
	}
	return "", errors.New("unexpected docker call")
}

func (d *boxDocker) setList(box, out string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.list[box] = out
}

func (d *boxDocker) count(match func([]string) bool) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if match(c) {
			n++
		}
	}
	return n
}

func (d *boxDocker) all() [][]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

func isTop(box, cols string) func([]string) bool {
	return func(c []string) bool { return c[0] == "top" && c[1] == box && c[3] == cols }
}

const listCols = "pid,ppid,stat,rss,etime,time,comm"

// fakeBoxes is a BoxReader with canned cgroup files per box name.
type fakeBoxes struct {
	mu     sync.Mutex
	files  map[string]cgroupFiles
	vm     *VMRead
	reads  [][]BoxRef
	onRead func(n int) // non-nil: runs inside read n (1-based)
}

func (f *fakeBoxes) ReadBoxes(ctx context.Context, refs []BoxRef) (map[string]BoxRead, *VMRead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := ctx.Deadline(); !ok {
		return nil, nil, errors.New("box read without a timeout")
	}
	f.reads = append(f.reads, slices.Clone(refs))
	if f.onRead != nil {
		f.onRead(len(f.reads))
	}
	out := map[string]BoxRead{}
	for _, r := range refs {
		out[r.Name] = BoxRead{Files: f.files[r.Name]}
	}
	return out, f.vm, nil
}

func (f *fakeBoxes) set(name string, files cgroupFiles) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[name] = files
}

func (f *fakeBoxes) firstRefs() []BoxRef {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[0]
}

func (f *fakeBoxes) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reads)
}

func cgFiles(cur, max int64, psi float64, usageUsec int64) cgroupFiles {
	return cgroupFiles{
		"memory.current":  fmt.Sprint(cur),
		"memory.max":      fmt.Sprint(max),
		"memory.events":   "low 0\nhigh 0\nmax 3\noom 0\noom_kill 0\n",
		"memory.pressure": fmt.Sprintf("some avg10=0.00 avg60=0.00 avg300=0.00 total=0\nfull avg10=0.00 avg60=%.2f avg300=0.00 total=0\n", psi),
		"cpu.stat":        fmt.Sprintf("usage_usec %d\nuser_usec 0\nsystem_usec 0\n", usageUsec),
		"cpu.max":         "200000 100000",
	}
}

const (
	nearCap = 59 * gib / 10 // 5.9 GiB of a 6 GiB cap
)

// boxRig is a procRig with sessions, a docker and a box reader. Sessions are
// session id -> box name ("" = a host session); host session h* runs abduco
// pid 900 with a child.
type boxRig struct {
	*procRig
	docker *boxDocker
	boxes  *fakeBoxes
	mu     sync.Mutex
	live   map[string]string
}

func newBoxRig(t *testing.T, live map[string]string, mod func(*Options)) *boxRig {
	t.Helper()
	b := &boxRig{
		docker: &boxDocker{pids: map[string]int{}, list: map[string]string{}, biggest: map[string]string{}},
		boxes:  &fakeBoxes{files: map[string]cgroupFiles{}},
		live:   live,
	}
	b.procRig = newProcRig(t, func(o *Options) {
		o.Docker = b.docker
		o.Boxes = b.boxes
		o.SessionBoxes = func() map[string]string {
			b.mu.Lock()
			defer b.mu.Unlock()
			return maps(b.live)
		}
		o.SessionPids = func() map[string]int {
			b.mu.Lock()
			defer b.mu.Unlock()
			out := map[string]int{}
			for id := range b.live {
				out[id] = 900 // every session has an abduco; only host ones are measured by it
			}
			return out
		}
		if mod != nil {
			mod(o)
		}
		if o.Darwin && o.VMState == nil {
			o.VMState = func(context.Context) string { return "running" }
		}
	})
	b.extra = []procinfo.Proc{
		{PID: 900, PPID: 1, Comm: "abduco", RSS: 1 << 20, StartUnix: 1},
		{PID: 901, PPID: 900, Comm: "claude", RSS: 100 << 20, StartUnix: 1},
	}
	for id, box := range live {
		if box != "" {
			b.docker.pids[box] = 4000 + len(b.docker.pids)
			b.boxes.files[box] = cgFiles(1*gib, 6*gib, 0, 1_000_000)
		}
		_ = id
	}
	return b
}

func maps(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (b *boxRig) setExtra(ps []procinfo.Proc) {
	b.procRig.mu.Lock()
	defer b.procRig.mu.Unlock()
	b.extra = ps
}

// replanned runs touch (a fast Touch or a Procs call) and waits until the
// sampler has planned its next wait from it: a fast touch only wakes a parked
// sampler, so stepping the clock before that would race it.
func (b *boxRig) replanned(touch func()) {
	b.t.Helper()
	n := b.clk.afterCalls()
	touch()
	waitFor(b.t, "the sampler to plan its next wait", func() bool { return b.clk.afterCalls() > n })
}

func (b *boxRig) fast()           { b.replanned(func() { b.svc.Touch(LeaseFast) }) }
func (b *boxRig) watch(id string) { b.procs(id) }

// procs is Procs(id) for a known session id: it also renews the fast lease,
// so it waits for the sampler to re-plan, as watch does.
func (b *boxRig) procs(id string) (l ProcList, ok bool) {
	b.t.Helper()
	b.replanned(func() { l, ok = b.svc.Procs(id) })
	return l, ok
}

func (b *boxRig) resources() Resources {
	b.t.Helper()
	return b.svc.Resources()
}

func sessionByID(r Resources, id string) (SessionUsage, bool) {
	for _, s := range r.Sessions {
		if s.ID == id {
			return s, true
		}
	}
	return SessionUsage{}, false
}

func TestResourcesSkipsDockerWithoutBoxes(t *testing.T) {
	// The first call starts the sampler and does not wait for it, so the sample is
	// held until that call has answered (#478).
	answered := make(chan struct{})
	b := newBoxRig(t, map[string]string{"h1": ""}, func(o *Options) {
		procs := o.Procs
		o.Procs = func() ([]procinfo.Proc, error) { <-answered; return procs() }
	})
	r := b.resources()
	close(answered)
	if !r.Measuring || r.Schema != Schema {
		t.Fatalf("before a sample: %+v", r)
	}
	b.settle()
	b.step(30 * time.Second)
	r = b.resources()
	if r.Measuring {
		t.Fatalf("after a sample: %+v", r)
	}
	if n := len(b.docker.all()); n != 0 {
		t.Errorf("docker called %d times with only host sessions: %v", n, b.docker.all())
	}
	if n := b.boxes.readCount(); n != 0 {
		t.Errorf("box reader called %d times with only host sessions", n)
	}
	s, ok := sessionByID(r, "h1")
	if !ok || s.Box != "" || s.RSS == nil || *s.RSS != 101<<20 || s.Procs != 2 || s.Unavailable != "" || s.CPUPercent == nil {
		t.Errorf("host session = %+v", s)
	}
}

// The slow lease never asks the VM for its own line; the fast one does on
// macOS, even with no boxed session.
func TestResourcesDarwinVMLineOnlyFast(t *testing.T) {
	b := newBoxRig(t, map[string]string{"h1": ""}, func(o *Options) { o.Darwin = true })
	b.boxes.vm = &VMRead{Cores: 2, MemTotal: 8 * gib, MemAvailable: 5 * gib, MemConfigured: 8 * gib, DiskTotal: 100, DiskFree: 50}
	b.resources()
	b.settle()
	if n := b.boxes.readCount(); n != 0 {
		t.Errorf("slow lease, no boxes: reader called %d times", n)
	}
	b.fast()
	b.step(5 * time.Second)
	if n := b.boxes.readCount(); n == 0 {
		t.Fatal("fast lease on macOS: the VM was never read")
	}
	if refs := b.boxes.firstRefs(); len(refs) != 0 {
		t.Errorf("refs = %v, want none", refs)
	}
	if n := len(b.docker.all()); n != 0 {
		t.Errorf("docker called with no boxed session: %v", b.docker.all())
	}
	vm := b.svc.Health().VM
	if vm == nil || vm.MemUsed != 3*gib || vm.Unavailable != "" {
		t.Errorf("VM = %+v", vm)
	}
}

func TestBoxTopOnlyAtCap(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "ab-box-a", "b": "ab-box-b"}, nil)
	b.boxes.set("ab-box-a", cgFiles(nearCap, 6*gib, 50, 1_000_000))
	b.docker.biggest["ab-box-a"] = "PID RSS COMMAND\n10 100 sh\n11 4718592 chromium\n"
	b.docker.biggest["ab-box-b"] = "PID RSS COMMAND\n20 1 never\n"
	b.resources()
	b.settle()
	r := b.resources()
	if got := b.docker.count(func(c []string) bool { return c[0] == "top" }); got != 1 {
		t.Errorf("top calls = %d, want 1: %v", got, b.docker.all())
	}
	if b.docker.count(isTop("ab-box-a", "pid,rss,comm")) != 1 {
		t.Errorf("no biggest-process call for the box at its cap: %v", b.docker.all())
	}
	if len(r.BoxTop) != 1 || r.BoxTop[0] != (BoxTop{Box: "ab-box-a", Comm: "chromium", RSS: 4718592 * 1024}) {
		t.Errorf("BoxTop = %+v", r.BoxTop)
	}
	if len(r.Boxes) != 2 || !r.Boxes[0].AtCap || r.Boxes[1].AtCap || r.Boxes[0].Name != "ab-box-a" {
		t.Fatalf("Boxes = %+v", r.Boxes)
	}
	for _, bx := range r.Boxes {
		if !bx.At.Equal(b.clk.Now()) {
			t.Errorf("%s At = %v, want the sample time", bx.Name, bx.At)
		}
	}
	if b.docker.count(func(c []string) bool { return c[0] == "inspect" }) != 1 {
		t.Errorf("want one inspect: %v", b.docker.all())
	}
	s, _ := sessionByID(r, "a")
	if s.Box != "ab-box-a" || s.RSS == nil || *s.RSS != nearCap || s.Shared || s.Unavailable != "" {
		t.Errorf("session a = %+v", s)
	}
}

func TestSharedBox(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "ab-box-a", "b": "ab-box-a", "c": "ab-box-c"}, nil)
	b.docker.list["ab-box-a"] = topListOut
	b.resources()
	b.settle()
	r := b.resources()
	for id, want := range map[string]bool{"a": true, "b": true, "c": false} {
		if s, ok := sessionByID(r, id); !ok || s.Shared != want {
			t.Errorf("session %s = %+v, want shared %v", id, s, want)
		}
	}
	b.watch("a")
	b.step(5 * time.Second)
	if l, ok := b.procs("a"); !ok || !l.Shared || !l.Boxed || len(l.Procs) != 3 {
		t.Errorf("Procs(a) = %+v, %v", l, ok)
	}
}

func TestProcsUnknownSession(t *testing.T) {
	b := newBoxRig(t, map[string]string{"h1": ""}, nil)
	if l, ok := b.procs("h1"); !ok || !l.Measuring || l.ID != "h1" {
		t.Errorf("before any sample: %+v, %v; want measuring", l, ok)
	}
	b.settle()
	if _, ok := b.svc.Procs("nope"); ok {
		t.Error("an unknown session id was answered")
	}
	l, ok := b.procs("h1")
	if !ok || l.Boxed || len(l.Procs) != 2 || l.Procs[0].Comm != "abduco" {
		t.Errorf("Procs(h1) = %+v, %v", l, ok)
	}
}

func TestProcsWatchLapses(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "ab-box-a"}, nil)
	b.docker.list["ab-box-a"] = topListOut
	if l, ok := b.procs("a"); !ok || !l.Measuring {
		t.Fatalf("first Procs = %+v, %v", l, ok)
	}
	b.settle()
	lists := func() int { return b.docker.count(isTop("ab-box-a", listCols)) }
	if lists() != 1 {
		t.Fatalf("list calls = %d, want 1", lists())
	}
	l, _ := b.procs("a")
	if len(l.Procs) != 3 || !l.Measuring || l.Procs[0].Comm != "Web Content" {
		t.Errorf("first list = %+v", l)
	}
	b.step(5 * time.Second)
	if l, _ := b.procs("a"); l.Measuring {
		t.Errorf("second list still measuring: %+v", l)
	}
	// No Procs call from here on; the Health tab keeps the sampler fast.
	for i := 0; i < 4; i++ {
		b.fast()
		b.step(5 * time.Second)
	}
	n := lists()
	for i := 0; i < 3; i++ {
		b.fast()
		b.step(5 * time.Second)
	}
	if got := lists(); got != n {
		t.Errorf("docker top kept running after the watch lapsed: %d -> %d", n, got)
	}
	if !b.svc.sampler.running() {
		t.Fatal("the sampler stopped; the test proves nothing")
	}
}

func TestNoArgsEverRequested(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "ab-box-a", "e": "ab-box-e", "h": ""}, nil)
	b.boxes.set("ab-box-a", cgFiles(nearCap, 6*gib, 50, 1_000_000))
	// A docker that answers with args (the default CMD column) anyway.
	b.docker.biggest["ab-box-a"] = "PID RSS COMMAND CMD\n11 4718592 chromium chromium --token=PLANTED\n"
	b.docker.list["ab-box-e"] = "PID PPID STAT RSS ELAPSED TIME COMMAND CMD\n7 1 S 10 00:05 00:00:00 sh sh -c --token=PLANTED\n"
	b.docker.list["ab-box-a"] = topListOut
	for i := 0; i < 2; i++ {
		b.resources()
		b.watch("e")
		b.watch("a")
		b.watch("h")
		b.step(5 * time.Second)
	}
	var tops int
	for _, c := range b.docker.all() {
		if c[0] != "top" {
			continue
		}
		tops++
		if len(c) != 4 || c[2] != "-o" || !strings.HasSuffix(c[3], ",comm") {
			t.Errorf("top argv %q", c)
		}
		for _, col := range strings.Split(c[3], ",") {
			if col == "args" || col == "cmd" || col == "command" {
				t.Errorf("top argv asks for %q: %q", col, c)
			}
		}
	}
	if tops == 0 {
		t.Fatal("no top call: the test proves nothing")
	}
	var all strings.Builder
	for _, v := range []any{b.resources(), b.svc.Health()} {
		j, _ := json.Marshal(v)
		all.Write(j)
	}
	for _, id := range []string{"e", "a", "h"} {
		l, _ := b.procs(id)
		j, _ := json.Marshal(l)
		all.Write(j)
	}
	got := all.String()
	for _, bad := range []string{"cmdline", "environ", "CMD", "--token=PLANTED", "PLANTED"} {
		if strings.Contains(got, bad) {
			t.Errorf("%q reached a response: %s", bad, got)
		}
	}
	if l, _ := b.procs("e"); l.Unavailable == "" || len(l.Procs) != 0 {
		t.Errorf("a list with a CMD column must be refused whole: %+v", l)
	}
	if l, _ := b.procs("a"); len(l.Procs) != 3 {
		t.Errorf("the clean list is shown: %+v", l)
	}
	if r := b.resources(); len(r.BoxTop) != 0 {
		t.Errorf("BoxTop from a refused answer: %+v", r.BoxTop)
	}
}

// docker inspect fails whole when any named box vanished: every box says so
// for that sample, and the next sample recovers with a CPU rate from the
// reading before the failure.
func TestBoxesInspectFailsAll(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "ab-box-a", "c": "ab-box-c"}, nil)
	b.fast()
	b.settle()
	b.docker.mu.Lock()
	b.docker.failInspect = true
	b.docker.mu.Unlock()
	b.boxes.set("ab-box-a", cgFiles(gib, 6*gib, 0, 6_000_000))
	b.fast()
	b.step(5 * time.Second)
	r := b.resources()
	for _, bx := range r.Boxes {
		if bx.Unavailable != "docker did not answer about the boxes" || !bx.At.Equal(b.clk.Now()) {
			t.Errorf("box %+v, want unavailable with fixed text", bx)
		}
	}
	for _, s := range r.Sessions {
		if s.Unavailable == "" {
			t.Errorf("session %+v, want unavailable", s)
		}
	}
	if j, _ := json.Marshal(r); strings.Contains(string(j), "secret") {
		t.Errorf("docker's error text leaked: %s", j)
	}
	b.docker.mu.Lock()
	b.docker.failInspect = false
	b.docker.mu.Unlock()
	b.boxes.set("ab-box-a", cgFiles(gib, 6*gib, 0, 11_000_000))
	b.fast()
	b.step(5 * time.Second)
	r = b.resources()
	a := r.Boxes[0]
	// 10 s of usage over 10 s of wall on a 2-CPU cap: 50 %.
	if a.Unavailable != "" || a.CPUPercent == nil || *a.CPUPercent != 50 {
		t.Errorf("recovered box = %+v (cpu %v)", a, a.CPUPercent)
	}
	if s, _ := sessionByID(r, "a"); s.CPUPercent == nil || *s.CPUPercent != 50 {
		t.Errorf("session a = %+v", s)
	}
}

// A docker that hangs must not wedge the sampler, nor pile up one stuck call
// per sample.
func TestHungDockerDoesNotWedge(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "ab-box-a"}, nil)
	b.docker.block = make(chan struct{})
	defer close(b.docker.block)
	b.svc.callMax = 20 * time.Millisecond
	b.docker.list["ab-box-a"] = topListOut
	b.watch("a")
	b.settle()
	b.watch("a")
	b.step(5 * time.Second)
	b.watch("a")
	b.step(5 * time.Second)
	if n := b.readings(); n != 3 {
		t.Fatalf("readings = %d, want 3", n)
	}
	inspects := b.docker.count(func(c []string) bool { return c[0] == "inspect" })
	tops := b.docker.count(func(c []string) bool { return c[0] == "top" })
	// Each call runs to its own 5 s docker timeout; the fake clock does not
	// move real time, so the first calls are still in flight.
	if inspects != 1 || tops != 1 {
		t.Errorf("inspect %d, top %d over 3 samples; want 1 each (single-flight)", inspects, tops)
	}
	r := b.resources()
	if len(r.Boxes) != 1 || r.Boxes[0].Unavailable == "" {
		t.Errorf("boxes = %+v", r.Boxes)
	}
	if l, _ := b.procs("a"); l.Unavailable == "" {
		t.Errorf("list = %+v, want unavailable", l)
	}
}

func TestSessionUsageUnknownRSSIsPartial(t *testing.T) {
	b := newBoxRig(t, map[string]string{"h": ""}, nil)
	b.setExtra(append(b.extra, procinfo.Proc{PID: 902, PPID: 901, Comm: "git", RSS: -1, StartUnix: 1}))
	b.resources()
	b.settle()
	s, _ := sessionByID(b.resources(), "h")
	if s.RSS == nil || *s.RSS != 101<<20 || !s.Partial || s.Procs != 3 {
		t.Errorf("session = %+v, want the known RSS, partial", s)
	}
	b.setExtra([]procinfo.Proc{{PID: 900, PPID: 1, Comm: "abduco", RSS: -1, StartUnix: 1}})
	b.step(30 * time.Second)
	s, _ = sessionByID(b.resources(), "h")
	if s.Unavailable == "" || s.RSS != nil || strings.Contains(mustJSON(t, s), `"rss"`) {
		t.Errorf("no RSS measured at all = %+v, want unavailable, never 0", s)
	}
}

func TestSessionsWithBadBoxName(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "../../etc/passwd", "c": "ab-box-c"}, nil)
	b.resources()
	b.settle()
	r := b.resources()
	s, _ := sessionByID(r, "a")
	if s.Box != "" || s.Unavailable == "" {
		t.Errorf("session a = %+v", s)
	}
	if strings.Contains(mustJSON(t, r), "passwd") {
		t.Errorf("a bad box name reached the response: %s", mustJSON(t, r))
	}
	if c, _ := sessionByID(r, "c"); c.Unavailable != "" {
		t.Errorf("session c = %+v, want read", c)
	}
}

// A host read that fails leaves the last good tick counters as the base: the
// next good read still gets a CPU figure, never one from a zero base.
func TestHostKeepsPrevOnFailedRead(t *testing.T) {
	var mu sync.Mutex
	var got []*hostRaw
	n := 0
	b := newBoxRig(t, nil, nil)
	b.svc.readHost = func(_ []procinfo.Proc, _ map[int]float64, prev *hostRaw) (Host, hostRaw) {
		mu.Lock()
		defer mu.Unlock()
		n++
		got = append(got, prev)
		if n == 2 {
			return Host{Unavailable: "cpu not readable"}, hostRaw{}
		}
		return Host{Cores: 4}, hostRaw{busy: uint64(n), total: uint64(10 * n)}
	}
	b.fast()
	b.settle()
	b.step(5 * time.Second)
	b.step(5 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 || got[0] != nil || got[1] == nil || got[2] == nil || got[2].total != 10 {
		t.Errorf("prev per read = %v, want nil, the first, the first again", got)
	}
	if h := b.svc.Health().Host; h == nil || !h.At.Equal(b.clk.Now()) {
		t.Errorf("Host = %+v, want the sample's time", h)
	}
}

func TestResourcesHasNoProcList(t *testing.T) {
	forbidden := map[string]bool{"ProcList": true, "ProcRow": true}
	walkTypes(reflect.TypeOf(Resources{}), map[reflect.Type]bool{}, func(st reflect.Type, f reflect.StructField) {
		for _, ft := range leafTypes(f.Type) {
			if forbidden[ft.Name()] {
				t.Errorf("Resources reaches %s via %s.%s", ft.Name(), st.Name(), f.Name)
			}
		}
	})
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	j, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(j)
}

// A box's CPU rate is over the time between the two reads' answers, not
// between the starts of the samples they were part of.
func TestBoxRateFromWhenTheReadReturned(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "ab-box-a"}, nil)
	b.boxes.onRead = func(n int) {
		if n == 1 {
			b.clk.advance(2 * time.Second) // the first read answers 2 s into its sample
		}
	}
	b.resources()
	b.settle()
	// The next slow sample starts 30 s after the first one: 28 s after its
	// read answered. 28 s of CPU time on a 2-CPU cap over 28 s: 50 %.
	b.boxes.set("ab-box-a", cgFiles(gib, 6*gib, 0, 1_000_000+28_000_000))
	b.step(28 * time.Second)
	a := b.resources().Boxes[0]
	if a.CPUPercent == nil || *a.CPUPercent != 50 {
		t.Errorf("box = %+v, cpu %v; want 50 over the real 28 s window", a, deref(a.CPUPercent))
	}
}

// A box process's CPU is over the time between the two docker top answers.
func TestBoxListRateFromWhenTopReturned(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "ab-box-a"}, nil)
	b.docker.list["ab-box-a"] = "PID PPID STAT RSS ELAPSED TIME COMMAND\n7 1 S 10 01:00 00:00:00 sh\n"
	var once sync.Once
	b.docker.onTop = func() { once.Do(func() { b.clk.advance(2 * time.Second) }) }
	b.watch("a") // the first list answers 2 s into its sample
	b.docker.setList("ab-box-a", "PID PPID STAT RSS ELAPSED TIME COMMAND\n7 1 S 10 01:06 00:00:03 sh\n")
	b.watch("a")
	// That sample cost 2 s, so the next comes 8 s after its start: 6 s after
	// the first answer. 3 s of CPU on a 2-CPU cap over 6 s: 25 %.
	b.step(6 * time.Second)
	l, _ := b.procs("a")
	if len(l.Procs) != 1 || l.Procs[0].CPUPercent == nil || *l.Procs[0].CPUPercent != 25 {
		t.Errorf("list = %+v; want 25 %% over the real 6 s window", l)
	}
}

// While the session map cannot be read, a list is not "measuring" forever:
// after more than one sample it says why.
func TestProcsSessionsNotCountedAfterOneSample(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	b := newBoxRig(t, nil, func(o *Options) {
		o.SessionPids = nil
		o.SessionBoxes = func() map[string]string { <-release; return nil }
	})
	b.svc.callMax = 20 * time.Millisecond
	b.watch("a")
	if l, ok := b.procs("a"); !ok || !l.Measuring || l.Unavailable != "" {
		t.Errorf("after one sample: %+v, %v; want measuring", l, ok)
	}
	b.step(5 * time.Second)
	l, ok := b.procs("a")
	if !ok || l.Measuring || l.Unavailable != "sessions not counted" || l.ID != "a" {
		t.Errorf("after two samples: %+v, %v; want unavailable: sessions not counted", l, ok)
	}
}

// On macOS a box process's CPU basis, when the box itself was not read, is
// the VM's cores, not the Mac's.
func TestBoxListBasisVMCoresWhenBoxUnread(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "ab-box-a"}, func(o *Options) { o.Darwin = true })
	b.boxes.vm = &VMRead{Cores: 2, MemTotal: 8 * gib, MemAvailable: 4 * gib}
	b.boxes.set("ab-box-a", cgroupFiles{}) // unreadable: no cap known
	b.docker.list["ab-box-a"] = "PID PPID STAT RSS ELAPSED TIME COMMAND\n7 1 S 10 01:00 00:00:00 sh\n"
	b.watch("a")
	b.docker.setList("ab-box-a", "PID PPID STAT RSS ELAPSED TIME COMMAND\n7 1 S 10 01:05 00:00:05 sh\n")
	b.watch("a")
	b.step(5 * time.Second)
	if bx := b.resources().Boxes; len(bx) != 1 || bx[0].Unavailable == "" {
		t.Fatalf("boxes = %+v, want the box unread", bx)
	}
	// 5 s of CPU over 5 s on the VM's 2 cores: 50 % (the host's 4 would say 25).
	l, _ := b.procs("a")
	if len(l.Procs) != 1 || l.Procs[0].CPUPercent == nil || *l.Procs[0].CPUPercent != 50 {
		t.Errorf("list = %+v; want 50 %% of the VM's cores", l)
	}
}

// A call that has returned has left its flight: the next call starts, never
// "busy" because the previous goroutine had not cleared the flag yet.
func TestBoundedFreeOnReturn(t *testing.T) {
	var f flight
	for i := 0; i < 2000; i++ {
		if _, err := bounded(&f, "test", time.Second, func(context.Context) (int, error) { return i, nil }); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
}

// On macOS the banner and the Disks card see the free space inside the box VM:
// a vm-disk row from the sampler's latest VM, while it is under five minutes
// old. The callback is the disk checker's, called under its mutex, so it only
// reads a stored reading.
func TestDarwinVMDiskRowFromSample(t *testing.T) {
	b := newBoxRig(t, map[string]string{"h1": ""}, func(o *Options) {
		o.Darwin = true
		o.Stat = func(string) (int64, int64, uint64, error) { return 500 * gib, 1000 * gib, 1, nil } // the data disk is fine
	})
	b.boxes.vm = &VMRead{Cores: 2, MemTotal: 8 * gib, MemAvailable: 5 * gib, MemConfigured: 8 * gib, DiskTotal: 60 * gib, DiskFree: 3 * gib}
	vmRow := func() (Disk, bool) {
		for _, d := range b.svc.Disk().Disks {
			if hasRole(d, RoleVMDisk) {
				return d, true
			}
		}
		return Disk{}, false
	}
	if _, ok := vmRow(); ok {
		t.Fatal("vm-disk row before any sample")
	}
	b.fast()
	b.step(5 * time.Second)
	b.clk.advance(diskCacheTTL) // the disk report is cached
	d, ok := vmRow()
	if !ok || d.TotalBytes != 60*gib || d.FreeBytes != 3*gib || d.Level != DiskLow || d.Unavailable != "" {
		t.Fatalf("vm-disk row = %+v, %v; want 3 of 60 GiB, low", d, ok)
	}
	if bd, ok := b.svc.Banner(); !ok || !hasRole(bd, RoleVMDisk) || bd.Level != DiskLow {
		t.Errorf("Banner = %+v, %v; want the vm-disk row", bd, ok)
	}
	// Older than five minutes: no row, no banner from it.
	b.clk.advance(5*time.Minute + time.Second)
	if d, ok := vmRow(); ok {
		t.Errorf("stale vm-disk row kept: %+v", d)
	}
}

// A VM that did not give its disk numbers makes no vm-disk row (never a 0).
func TestDarwinVMDiskRowNeedsNumbers(t *testing.T) {
	b := newBoxRig(t, map[string]string{"h1": ""}, func(o *Options) { o.Darwin = true })
	b.boxes.vm = &VMRead{Cores: 2, MemTotal: 8 * gib, MemAvailable: 5 * gib, DiskUnavailable: unavailVMDisk}
	b.fast()
	b.step(5 * time.Second)
	b.clk.advance(diskCacheTTL)
	for _, d := range b.svc.Disk().Disks {
		if hasRole(d, RoleVMDisk) {
			t.Fatalf("vm-disk row without numbers: %+v", d)
		}
	}
}

// Linux has no VM: no vm-disk row even if a reader hands back VM numbers.
func TestLinuxHasNoVMDiskRow(t *testing.T) {
	b := newBoxRig(t, map[string]string{"h1": ""}, nil)
	b.boxes.vm = &VMRead{Cores: 2, MemTotal: 8 * gib, MemAvailable: 5 * gib, DiskTotal: 60 * gib, DiskFree: 3 * gib}
	b.fast()
	b.step(5 * time.Second)
	b.clk.advance(diskCacheTTL)
	for _, d := range b.svc.Disk().Disks {
		if hasRole(d, RoleVMDisk) {
			t.Fatalf("vm-disk row on Linux: %+v", d)
		}
	}
}

// On macOS no docker call about a box (inspect, top) is made while the box VM
// is not known to be running: docker on a Mac would meet a stopped VM. The
// boxes and the boxed sessions say why, and so does an open process list.
func TestDarwinNoDockerWhileVMNotRunning(t *testing.T) {
	for _, tc := range []struct{ state, want string }{
		{"stopped", "box VM stopped"},
		{"", "box VM state unknown"},
		{"starting", "box VM state unknown"},
	} {
		t.Run(tc.want+"/"+tc.state, func(t *testing.T) {
			b := newBoxRig(t, map[string]string{"a": "ab-box-a", "h1": ""}, func(o *Options) {
				o.Darwin = true
				o.VMState = func(context.Context) string { return tc.state }
			})
			b.boxes.set("ab-box-a", cgFiles(nearCap, 6*gib, 50, 1_000_000)) // at cap: a top would be asked
			b.watch("a")
			b.step(5 * time.Second)
			r := b.resources()
			if n := len(b.docker.all()); n != 0 {
				t.Errorf("docker called %d times with the VM %q: %v", n, tc.state, b.docker.all())
			}
			if len(r.Boxes) != 1 || r.Boxes[0].Unavailable != tc.want {
				t.Errorf("boxes = %+v, want unavailable %q", r.Boxes, tc.want)
			}
			if s, ok := sessionByID(r, "a"); !ok || s.Unavailable != tc.want || s.RSS != nil {
				t.Errorf("boxed session = %+v, want unavailable %q", s, tc.want)
			}
			if s, ok := sessionByID(r, "h1"); !ok || s.Unavailable != "" || s.RSS == nil {
				t.Errorf("host session = %+v, want measured", s)
			}
			l, ok := b.procs("a")
			if !ok || l.Unavailable != tc.want || !l.Boxed || len(l.Procs) != 0 {
				t.Errorf("list = %+v, want unavailable %q", l, tc.want)
			}
			if n := len(b.docker.all()); n != 0 {
				t.Errorf("docker called %d times after the list: %v", n, b.docker.all())
			}
		})
	}
}

// The same rig with the VM running does call docker: the gate is not a
// blanket skip.
func TestDarwinDockerWhenVMRunning(t *testing.T) {
	b := newBoxRig(t, map[string]string{"a": "ab-box-a"}, func(o *Options) {
		o.Darwin = true
		o.VMState = func(context.Context) string { return "running" }
	})
	b.docker.list["ab-box-a"] = "PID PPID STAT RSS ELAPSED TIME COMMAND\n7 1 S 10 01:00 00:00:00 sh\n"
	b.watch("a")
	b.step(5 * time.Second)
	if n := b.docker.count(func(c []string) bool { return c[0] == "inspect" }); n == 0 {
		t.Error("VM running: docker inspect never called")
	}
	if n := b.docker.count(isTop("ab-box-a", listCols)); n == 0 {
		t.Error("VM running: docker top never called")
	}
}

package health

import (
	"context"
	"runtime"
	"sync"
	"testing"
	"time"
)

// manualClock is a manual clock: time moves only in advance, and After
// channels fire when the clock passes their deadline.
type manualClock struct {
	mu      sync.Mutex
	start   time.Time
	now     time.Time
	waiters []*manualWaiter
	last    *manualWaiter // the most recent After call
	afters  int           // After calls so far
}

type manualWaiter struct {
	at    time.Time
	ch    chan time.Time
	fired bool
}

func newManualClock() *manualClock {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	return &manualClock{start: t0, now: t0}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := &manualWaiter{at: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.last = w
	c.afters++
	if d <= 0 {
		w.fired = true
		w.ch <- c.now
		return w.ch
	}
	c.waiters = append(c.waiters, w)
	return w.ch
}

func (c *manualClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	keep := c.waiters[:0]
	for _, w := range c.waiters {
		if w.at.After(c.now) {
			keep = append(keep, w)
			continue
		}
		w.fired = true
		w.ch <- c.now
	}
	c.waiters = keep
}

func (c *manualClock) afterCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.afters
}

// since is the clock's offset from its start.
func (c *manualClock) since() time.Duration { return c.Now().Sub(c.start) }

// blocked reports whether the newest After call is still pending: the
// sampler only ever waits on its newest After, so it is parked.
func (c *manualClock) blocked() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last != nil && !c.last.fired
}

func (c *manualClock) nextDeadline() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var next time.Time
	found := false
	for _, w := range c.waiters {
		if !found || w.at.Before(next) {
			next, found = w.at, true
		}
	}
	return next, found
}

// rig is one sampler on a fake clock that records when work ran.
type rig[T any] struct {
	t     *testing.T
	clk   *manualClock
	s     *Sampler[T]
	mu    sync.Mutex
	calls []time.Duration
}

func newRig(t *testing.T, work func(ctx context.Context, prev int, hasPrev bool) int) *rig[int] {
	t.Helper()
	r := &rig[int]{t: t, clk: newManualClock()}
	r.s = NewSampler(func(ctx context.Context, prev int, hasPrev bool) int {
		r.mu.Lock()
		r.calls = append(r.calls, r.clk.since())
		r.mu.Unlock()
		if work != nil {
			return work(ctx, prev, hasPrev)
		}
		return prev + 1
	}, r.clk)
	t.Cleanup(r.drain)
	return r
}

func (r *rig[T]) samples() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Duration(nil), r.calls...)
}

// settle waits until the sampler is parked on the clock or has exited.
func (r *rig[T]) settle() {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !(r.clk.blocked() || !r.s.running()) {
		if time.Now().After(deadline) {
			r.t.Fatalf("sampler never settled (running=%v)", r.s.running())
		}
		time.Sleep(100 * time.Microsecond)
	}
}

// touch renews a lease and waits for the sampler to act on it. A slow
// touch on a running sampler changes nothing until the next wake; any
// other touch makes the loop sample or re-plan, which ends in a new After
// call (or an exit).
func (r *rig[T]) touch(l Lease) {
	r.t.Helper()
	if l == LeaseSlow && r.s.running() {
		r.s.Touch(l)
		return
	}
	n := r.clk.afterCalls()
	r.s.Touch(l)
	deadline := time.Now().Add(5 * time.Second)
	for r.clk.afterCalls() == n && r.s.running() {
		if time.Now().After(deadline) {
			r.t.Fatal("sampler never acted on the touch")
		}
		time.Sleep(100 * time.Microsecond)
	}
}

// runTo moves the clock event by event up to offset `to` from the start.
func (r *rig[T]) runTo(to time.Duration) {
	r.t.Helper()
	limit := r.clk.start.Add(to)
	for {
		r.settle()
		next, ok := r.clk.nextDeadline()
		if !ok || next.After(limit) {
			if d := limit.Sub(r.clk.Now()); d > 0 {
				r.clk.advance(d)
			}
			r.settle()
			return
		}
		r.clk.advance(next.Sub(r.clk.Now()))
	}
}

// drain lets the leases lapse so no test leaves a sampler goroutine behind.
func (r *rig[T]) drain() {
	r.runTo(r.clk.since() + 10*time.Minute)
	if r.s.running() {
		r.t.Errorf("sampler still running after its leases lapsed")
	}
}

func secs(ss ...int) []time.Duration {
	out := make([]time.Duration, len(ss))
	for i, s := range ss {
		out[i] = time.Duration(s) * time.Second
	}
	return out
}

func sameDurations(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestNoSampleWithoutTouch(t *testing.T) {
	r := newRig(t, nil)
	r.runTo(10 * time.Minute)
	if got := r.samples(); len(got) != 0 {
		t.Fatalf("work ran without a lease: %v", got)
	}
	if r.s.running() {
		t.Fatal("sampler running without a lease")
	}
	if _, _, ok := r.s.Latest(); ok {
		t.Fatal("Latest reports a sample that was never taken")
	}
}

func TestOneGoroutineUnderManyTouches(t *testing.T) {
	r := newRig(t, nil)
	before := runtime.NumGoroutine()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r.s.Touch(LeaseSlow)
		}()
	}
	close(start)
	wg.Wait()
	r.settle()
	// The touchers have returned; wait for them to be gone too.
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before+1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before+1 {
		t.Fatalf("goroutines grew by %d under 50 touches, want <= 1", n-before)
	}
	if got := r.samples(); len(got) != 1 {
		t.Fatalf("work ran %d times, want 1", len(got))
	}
}

func TestFastBeatsSlow(t *testing.T) {
	r := newRig(t, nil)
	r.touch(LeaseSlow)
	r.runTo(3 * time.Second)
	r.touch(LeaseFast)
	r.runTo(5 * time.Second)
	if got, want := r.samples(), secs(0, 5); !sameDurations(got, want) {
		t.Fatalf("samples at %v, want %v (fast touch must not wait out the 30 s)", got, want)
	}
}

// F16: the fast touch reschedules from the last sample, using its cost.
func TestFastTouchUsesLastCost(t *testing.T) {
	var r *rig[int]
	r = newRig(t, func(ctx context.Context, prev int, hasPrev bool) int {
		r.clk.advance(2 * time.Second)
		return prev + 1
	})
	r.touch(LeaseSlow)
	r.runTo(3 * time.Second)
	r.touch(LeaseFast)
	r.runTo(9 * time.Second)
	if got, want := r.samples(), secs(0, 8); !sameDurations(got, want) {
		t.Fatalf("samples at %v, want %v", got, want)
	}
}

// A fast touch that arrives after the fast deadline has passed samples now.
func TestLateFastTouchSamplesNow(t *testing.T) {
	r := newRig(t, nil)
	r.touch(LeaseSlow)
	r.runTo(20 * time.Second)
	r.touch(LeaseFast)
	r.runTo(20 * time.Second)
	if got, want := r.samples(), secs(0, 20); !sameDurations(got, want) {
		t.Fatalf("samples at %v, want %v", got, want)
	}
}

func TestFastIntervalFollowsCost(t *testing.T) {
	var r *rig[int]
	r = newRig(t, func(ctx context.Context, prev int, hasPrev bool) int {
		r.clk.advance(2 * time.Second)
		return prev + 1
	})
	r.touch(LeaseFast)
	r.runTo(8 * time.Second)
	if got, want := r.samples(), secs(0, 8); !sameDurations(got, want) {
		t.Fatalf("samples at %v, want %v (4 x 2 s cost)", got, want)
	}
}

func TestLeaseLapseStops(t *testing.T) {
	r := newRig(t, nil)
	r.touch(LeaseFast)
	r.runTo(5 * time.Minute)
	if got, want := r.samples(), secs(0, 5, 10, 15); !sameDurations(got, want) {
		t.Fatalf("samples at %v, want %v", got, want)
	}
	if r.s.running() {
		t.Fatal("sampler still running after the fast lease lapsed")
	}
	v, _, ok := r.s.Latest()
	if !ok || v != 4 {
		t.Fatalf("Latest = %d, %v; want 4, true", v, ok)
	}
}

func TestSlowLeaseLapse(t *testing.T) {
	r := newRig(t, nil)
	r.touch(LeaseSlow)
	r.runTo(10 * time.Minute)
	if got, want := r.samples(), secs(0, 30, 60); !sameDurations(got, want) {
		t.Fatalf("samples at %v, want %v (a lapsed lease exits without sampling)", got, want)
	}
	if r.s.running() {
		t.Fatal("sampler still running after the slow lease lapsed")
	}
}

func TestTouchAfterLapseRestarts(t *testing.T) {
	r := newRig(t, nil)
	r.touch(LeaseFast)
	r.runTo(time.Minute)
	if r.s.running() {
		t.Fatal("sampler still running after the lease lapsed")
	}
	r.touch(LeaseFast)
	r.runTo(time.Minute)
	got := r.samples()
	if len(got) != 5 || got[4] != time.Minute {
		t.Fatalf("samples at %v, want a fifth at 1m0s", got)
	}
	if v, _, _ := r.s.Latest(); v != 5 {
		t.Fatalf("Latest = %d, want 5 (prev carried across the restart)", v)
	}
}

func TestLatestNeverBlocks(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	r := newRig(t, func(ctx context.Context, prev int, hasPrev bool) int {
		once.Do(func() { close(entered) })
		<-release
		return prev + 1
	})
	t.Cleanup(func() { close(release) }) // runs before the rig's drain
	r.s.Touch(LeaseFast)                 // work blocks: do not wait for the loop
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Touch never started a sample")
	}
	done := make(chan bool)
	go func() {
		_, _, ok := r.s.Latest()
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("Latest reports a sample while the first is still running")
		}
	case <-time.After(10 * time.Millisecond):
		t.Fatal("Latest blocked on a slow sample")
	}
	// Touch must not block on the slow sample either.
	touched := make(chan struct{})
	go func() {
		r.s.Touch(LeaseFast)
		r.s.Touch(LeaseSlow)
		close(touched)
	}()
	select {
	case <-touched:
	case <-time.After(time.Second):
		t.Fatal("Touch blocked on a slow sample")
	}
}

func TestPanickingWorkKeepsPrevious(t *testing.T) {
	var r *rig[int]
	n := 0
	r = newRig(t, func(ctx context.Context, prev int, hasPrev bool) int {
		n++
		if n == 2 {
			panic("boom")
		}
		return prev + 1
	})
	r.touch(LeaseFast)
	r.runTo(5 * time.Second)
	if r.s.running() {
		t.Fatal("sampler still running after work panicked")
	}
	v, at, ok := r.s.Latest()
	if !ok || v != 1 || !at.Equal(r.clk.start) {
		t.Fatalf("Latest = %d, %v, %v; want the first sample kept", v, at, ok)
	}
	// The next touch restarts it.
	r.touch(LeaseFast)
	r.runTo(5 * time.Second)
	if v, _, _ := r.s.Latest(); v != 2 {
		t.Fatalf("Latest = %d after the restart, want 2", v)
	}
}

func TestLatestCarriesPrev(t *testing.T) {
	var seen []bool
	r := newRig(t, func(ctx context.Context, prev int, hasPrev bool) int {
		seen = append(seen, hasPrev)
		return prev + 10
	})
	r.touch(LeaseFast)
	r.runTo(5 * time.Second)
	if len(seen) != 2 || seen[0] || !seen[1] {
		t.Fatalf("hasPrev per call = %v, want [false true]", seen)
	}
	v, at, ok := r.s.Latest()
	if !ok || v != 20 || !at.Equal(r.clk.start.Add(5*time.Second)) {
		t.Fatalf("Latest = %d, %v, %v; want 20 at +5s", v, at, ok)
	}
}

// The real clock derives from the one Options.Now seam.
func TestClockFromNow(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	c := clockFromNow(func() time.Time { return t0 })
	if !c.Now().Equal(t0) {
		t.Fatalf("Now = %v, want %v", c.Now(), t0)
	}
	select {
	case <-c.After(time.Millisecond):
	case <-time.After(5 * time.Second):
		t.Fatal("After never fired")
	}
	if !clockFromNow(nil).Now().After(t0) {
		t.Fatal("nil Now must fall back to time.Now")
	}
}

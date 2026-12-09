package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/clone"
)

// obTips returns n branch names mapped to distinct tips.
func obTips(n int) map[string]string {
	m := map[string]string{}
	for i := 0; i < n; i++ {
		m[fmt.Sprintf("b%d", i)] = fmt.Sprintf("%040x", i+1)
	}
	return m
}

func TestOnBaseJobsWaitThenFinishInBackground(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	j := newOnBaseJobs()
	j.check = func(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
		calls.Add(1)
		<-release
		return clone.OnBaseSame, nil
	}
	tips := obTips(2)
	done, pending := j.Verdicts(context.Background(), "/r", "base", tips, 50*time.Millisecond)
	if pending != 2 || len(done) != 0 {
		t.Fatalf("while blocked: done=%v pending=%d, want none decided and 2 pending", done, pending)
	}
	close(release)
	done, pending = j.Verdicts(context.Background(), "/r", "base", tips, 5*time.Second)
	if pending != 0 || len(done) != 2 || done["b0"] != clone.OnBaseSame || done["b1"] != clone.OnBaseSame {
		t.Fatalf("after release: done=%v pending=%d, want both decided", done, pending)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("check called %d times, want 2", n)
	}
}

func TestOnBaseJobsStopsWaitingWhenCtxEnds(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	j := newOnBaseJobs()
	j.check = func(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
		<-release
		return clone.OnBaseSame, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_, pending := j.Verdicts(ctx, "/r", "base", obTips(1), time.Minute)
	if pending != 1 || time.Since(start) > 5*time.Second {
		t.Fatalf("pending=%d after %v, want 1 pending right away", pending, time.Since(start))
	}
}

func TestOnBaseJobsSingleFlight(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	calls := map[string]int{}
	j := newOnBaseJobs()
	j.check = func(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
		mu.Lock()
		calls[tip]++
		mu.Unlock()
		<-release
		return clone.OnBaseSame, nil
	}
	tips := obTips(3)
	time.AfterFunc(40*time.Millisecond, func() { close(release) })
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			done, pending := j.Verdicts(context.Background(), "/r", "base", tips, 10*time.Second)
			if pending != 0 || len(done) != 3 {
				t.Errorf("done=%v pending=%d, want all 3 decided", done, pending)
			}
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 3 {
		t.Fatalf("checked %d distinct tips, want 3", len(calls))
	}
	for tip, n := range calls {
		if n != 1 {
			t.Errorf("tip %s checked %d times, want once", tip, n)
		}
	}
}

func TestOnBaseJobsErrorNotCached(t *testing.T) {
	var calls atomic.Int32
	j := newOnBaseJobs()
	j.check = func(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
		if calls.Add(1) == 1 {
			return clone.OnBaseWaiting, errors.New("boom")
		}
		return clone.OnBaseSame, nil
	}
	tips := obTips(1)
	done, pending := j.Verdicts(context.Background(), "/r", "base", tips, 5*time.Second)
	if pending != 1 || len(done) != 0 {
		t.Fatalf("after an error: done=%v pending=%d, want undecided", done, pending)
	}
	done, pending = j.Verdicts(context.Background(), "/r", "base", tips, 5*time.Second)
	if pending != 0 || done["b0"] != clone.OnBaseSame {
		t.Fatalf("second call: done=%v pending=%d, want decided same", done, pending)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("check called %d times, want 2", n)
	}
}

func TestOnBaseJobsTooLargeCached(t *testing.T) {
	var calls atomic.Int32
	j := newOnBaseJobs()
	j.check = func(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
		calls.Add(1)
		return clone.OnBaseTooLarge, nil
	}
	tips := obTips(1)
	for i := 0; i < 2; i++ {
		done, pending := j.Verdicts(context.Background(), "/r", "base", tips, 5*time.Second)
		if pending != 0 || done["b0"] != clone.OnBaseTooLarge {
			t.Fatalf("call %d: done=%v pending=%d, want decided too large", i, done, pending)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("check called %d times, want 1 (too large is a decision)", n)
	}
}

func TestOnBaseJobsKeyIncludesBaseAndRepo(t *testing.T) {
	var calls atomic.Int32
	j := newOnBaseJobs()
	j.check = func(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
		calls.Add(1)
		return clone.OnBaseWaiting, nil
	}
	tips := obTips(1)
	for _, c := range [][2]string{{"/r", "base1"}, {"/r", "base2"}, {"/other", "base1"}, {"/r", "base1"}} {
		if _, pending := j.Verdicts(context.Background(), c[0], c[1], tips, 5*time.Second); pending != 0 {
			t.Fatalf("%v: pending %d", c, pending)
		}
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("check called %d times, want 3 (repo and base are part of the key)", n)
	}
}

func TestOnBaseJobsCacheBound(t *testing.T) {
	j := newOnBaseJobs()
	j.check = func(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
		return clone.OnBaseSame, nil
	}
	// More keys than the cache holds: the overflow is evicted (so some read as
	// undecided afterwards), the bound holds.
	j.Verdicts(context.Background(), "/r", "base", obTips(600), 30*time.Second)
	j.mu.Lock()
	n := len(j.cache)
	j.mu.Unlock()
	if n > onBaseCacheMax || n == 0 {
		t.Fatalf("cache holds %d entries, want 1..%d", n, onBaseCacheMax)
	}
}

func TestOnBaseJobsAtMostFourWorkers(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 20)
	var inflight, maxSeen atomic.Int32
	j := newOnBaseJobs()
	j.check = func(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
		n := inflight.Add(1)
		for {
			m := maxSeen.Load()
			if n <= m || maxSeen.CompareAndSwap(m, n) {
				break
			}
		}
		started <- struct{}{}
		<-release
		inflight.Add(-1)
		return clone.OnBaseSame, nil
	}
	tips := obTips(10)
	_, pending := j.Verdicts(context.Background(), "/r", "base", tips, 10*time.Millisecond)
	if pending != 10 {
		t.Fatalf("pending %d, want 10", pending)
	}
	for i := 0; i < onBaseWorkers; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d checks started, want %d", i, onBaseWorkers)
		}
	}
	// Give a fifth check the chance to start wrongly.
	select {
	case <-started:
		t.Fatal("a fifth check started while four were blocked")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	done, pending := j.Verdicts(context.Background(), "/r", "base", tips, 10*time.Second)
	if pending != 0 || len(done) != 10 {
		t.Fatalf("done=%d pending=%d, want all 10 decided", len(done), pending)
	}
	if m := maxSeen.Load(); m > onBaseWorkers {
		t.Fatalf("%d checks in flight at once, want at most %d", m, onBaseWorkers)
	}
}

func TestOnBaseJobsLateKeysJoinRunningJob(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	j := newOnBaseJobs()
	j.check = func(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
		calls.Add(1)
		<-release
		return clone.OnBaseSame, nil
	}
	first := map[string]string{"a": obTips(1)["b0"]}
	both := map[string]string{"a": first["a"], "c": fmt.Sprintf("%040x", 99)}
	if _, p := j.Verdicts(context.Background(), "/r", "base", first, 10*time.Millisecond); p != 1 {
		t.Fatalf("pending %d, want 1", p)
	}
	time.AfterFunc(30*time.Millisecond, func() { close(release) })
	done, pending := j.Verdicts(context.Background(), "/r", "base", both, 10*time.Second)
	if pending != 0 || len(done) != 2 {
		t.Fatalf("done=%v pending=%d, want both decided", done, pending)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("check called %d times, want 2", n)
	}
}

func TestOnBaseJobsVerdictSingle(t *testing.T) {
	var calls atomic.Int32
	j := newOnBaseJobs()
	j.check = func(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
		calls.Add(1)
		return clone.OnBaseSame, nil
	}
	for i := 0; i < 2; i++ {
		v, err := j.Verdict(context.Background(), "/r", "base", "tip")
		if err != nil || v != clone.OnBaseSame {
			t.Fatalf("Verdict = %v, %v", v, err)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("check called %d times, want 1", n)
	}
}

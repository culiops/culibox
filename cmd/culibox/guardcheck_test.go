package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type fakeChecker struct{ n atomic.Int32 }

func (f *fakeChecker) CheckGuards(context.Context) { f.n.Add(1) }

func TestStartGuardCheckTicksAndStops(t *testing.T) {
	c := &fakeChecker{}
	stop := startGuardCheck(c, 10*time.Millisecond)
	deadline := time.Now().Add(3 * time.Second)
	for c.n.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d checks ran", c.n.Load())
		}
		time.Sleep(time.Millisecond)
	}
	stop()
	after := c.n.Load()
	time.Sleep(60 * time.Millisecond)
	if got := c.n.Load(); got != after {
		t.Fatalf("checks ran after stop returned: %d then %d", after, got)
	}
}

// stop waits for a pass that is running, and the pass's context is cancelled so
// it can end.
func TestStartGuardCheckStopCancelsAndWaitsForAPass(t *testing.T) {
	started := make(chan struct{})
	var ended atomic.Bool
	c := checkerFunc(func(ctx context.Context) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		ended.Store(true)
	})
	stop := startGuardCheck(c, time.Millisecond)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no pass started")
	}
	stop()
	if !ended.Load() {
		t.Fatal("stop returned before the running pass ended")
	}
}

type checkerFunc func(context.Context)

func (f checkerFunc) CheckGuards(ctx context.Context) { f(ctx) }

func TestGuardCheckEveryIsAboutFiveSeconds(t *testing.T) {
	if guardCheckEvery != 5*time.Second {
		t.Fatalf("guardCheckEvery = %v, want 5s", guardCheckEvery)
	}
}

type egressChecker struct{ n atomic.Int32 }

func (e *egressChecker) CheckEgress(context.Context) { e.n.Add(1) }

func TestStartEgressCheckTicksAndStops(t *testing.T) {
	c := &egressChecker{}
	stop := startEgressCheck(c, 10*time.Millisecond)
	deadline := time.Now().Add(3 * time.Second)
	for c.n.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d checks ran", c.n.Load())
		}
		time.Sleep(time.Millisecond)
	}
	stop()
	after := c.n.Load()
	time.Sleep(60 * time.Millisecond)
	if got := c.n.Load(); got != after {
		t.Fatalf("checks ran after stop returned: %d then %d", after, got)
	}
}

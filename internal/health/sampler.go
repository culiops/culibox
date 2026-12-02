package health

import (
	"context"
	"log"
	"sync"
	"time"
)

// Lease is a reader's claim on the sampler: the sampler runs only while
// some lease is live, at the cadence of the fastest live lease.
type Lease int

const (
	// LeaseSlow comes from the resource line (polled every 30 s).
	LeaseSlow Lease = 1
	// LeaseFast comes from the Health tab and the process panel (polled
	// every 5 s).
	LeaseFast Lease = 2
)

const (
	slowEvery = 30 * time.Second
	slowLease = 75 * time.Second
	fastFloor = 5 * time.Second
	fastLease = 15 * time.Second
)

// Clock is the sampler's view of time. Now must agree with Options.Now:
// build the real one with clockFromNow(o.Now).
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

// clockFromNow is the Clock of the one time seam: Now is the given
// function (time.Now when nil), waits are real timers.
func clockFromNow(now func() time.Time) Clock {
	if now == nil {
		now = time.Now
	}
	return nowClock{now: now}
}

type nowClock struct{ now func() time.Time }

func (c nowClock) Now() time.Time                         { return c.now() }
func (c nowClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Sampler runs work on one goroutine while a lease is live and keeps the
// latest result for every reader. However many readers touch it, there is
// at most one goroutine and one sample per interval.
type Sampler[T any] struct {
	work func(ctx context.Context, prev T, hasPrev bool) T
	clk  Clock
	// wake is buffered: a fast touch leaves a token for a waiting loop.
	wake chan struct{}

	mu        sync.Mutex
	slowUntil time.Time
	fastUntil time.Time
	run       bool
	latest    T
	latestAt  time.Time
	has       bool
}

// NewSampler returns a sampler that has not started: nothing runs until
// the first Touch.
func NewSampler[T any](work func(ctx context.Context, prev T, hasPrev bool) T, clk Clock) *Sampler[T] {
	return &Sampler[T]{work: work, clk: clk, wake: make(chan struct{}, 1)}
}

// Touch renews lease l and starts the sampler if it is not running. A fast
// touch wakes a loop that is waiting out a slow interval.
func (s *Sampler[T]) Touch(l Lease) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	if l == LeaseFast {
		s.fastUntil = now.Add(fastLease)
	} else {
		s.slowUntil = now.Add(slowLease)
	}
	if !s.run {
		s.run = true
		go s.loop()
		return
	}
	if l == LeaseFast {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// Latest is the newest sample and when it was taken; ok is false until
// the first sample. It never waits for work.
func (s *Sampler[T]) Latest() (v T, at time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest, s.latestAt, s.has
}

// fastLive reports whether the fast lease is live: someone looks at the
// Health tab or a process list.
func (s *Sampler[T]) fastLive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.clk.Now().After(s.fastUntil)
}

func (s *Sampler[T]) running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.run
}

func (s *Sampler[T]) loop() {
	for {
		// The lease is checked after every wake, before sampling: a
		// lapsed lease ends the loop without one more sample.
		s.mu.Lock()
		if s.clk.Now().After(later(s.slowUntil, s.fastUntil)) {
			s.run = false
			s.mu.Unlock()
			return
		}
		prev, hasPrev := s.latest, s.has
		s.mu.Unlock()

		start := s.clk.Now()
		v, ok := s.sample(prev, hasPrev)
		end := s.clk.Now()

		s.mu.Lock()
		if !ok {
			// Keep the previous value; the next Touch starts a new loop.
			s.run = false
			s.mu.Unlock()
			return
		}
		s.latest, s.latestAt, s.has = v, end, true
		s.mu.Unlock()

		s.waitNext(start, end.Sub(start))
	}
}

// sample runs work once; ok is false when it panicked.
func (s *Sampler[T]) sample(prev T, hasPrev bool) (v T, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("health: sampler work panicked: %v", r)
		}
	}()
	return s.work(context.Background(), prev, hasPrev), true
}

// waitNext waits until the next sample is due, counted from the start of
// the last one. A fast touch re-plans the wait, so it does not sit out a
// slow interval.
func (s *Sampler[T]) waitNext(last time.Time, cost time.Duration) {
	for {
		s.mu.Lock()
		now := s.clk.Now()
		every := slowEvery
		if !now.After(s.fastUntil) {
			every = max(fastFloor, 4*cost)
		}
		s.mu.Unlock()
		d := last.Add(every).Sub(now)
		if d <= 0 {
			return
		}
		select {
		case <-s.clk.After(d):
			return
		case <-s.wake:
		}
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

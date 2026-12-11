package mcpfwd

import (
	"context"
	"sync"
)

// gate hands out what its take functions take, to waiters in the order they
// came: at every release the queue is walked from the front and each waiter
// that can take now is served. A waiter that cannot (its box is at its share)
// does not hold up the ones behind it, and none waits behind later arrivals
// that ask for the same thing, so no waiter starves to its deadline.
type gate struct {
	mu sync.Mutex
	q  []*waiter
}

type waiter struct {
	take func() bool // runs under gate.mu
	ch   chan struct{}
	done bool
}

// wait queues take and returns once it has taken, or ctx's error. A waiter
// served at the moment ctx ends keeps what it took (nil).
func (g *gate) wait(ctx context.Context, take func() bool) error {
	w := &waiter{take: take, ch: make(chan struct{})}
	g.mu.Lock()
	g.q = append(g.q, w)
	g.serveLocked()
	done := w.done
	g.mu.Unlock()
	if done {
		return nil
	}
	select {
	case <-w.ch:
		return nil
	case <-ctx.Done():
		g.mu.Lock()
		defer g.mu.Unlock()
		if w.done {
			return nil
		}
		for i, x := range g.q {
			if x == w {
				g.q = append(g.q[:i], g.q[i+1:]...)
				break
			}
		}
		return ctx.Err()
	}
}

// give runs back under g.mu and serves the queue.
func (g *gate) give(back func()) {
	g.mu.Lock()
	back()
	g.serveLocked()
	g.mu.Unlock()
}

// serveLocked serves, front to back, every waiter that can take now.
func (g *gate) serveLocked() {
	kept := g.q[:0]
	for _, w := range g.q {
		if w.take() {
			w.done = true
			close(w.ch)
			continue
		}
		kept = append(kept, w)
	}
	clear(g.q[len(kept):])
	g.q = kept
}

// Budget bounds the request-line bytes held in memory: in all (total) and per
// key (a box), so one box cannot hold what every other box needs. Lines being
// read and lines waiting for, or in, their exchange count. A stream that
// cannot reserve waits and stops reading its body (backpressure).
type Budget struct {
	g             gate
	total, perKey int64
	held, peak    int64
	byKey         map[string]int64
}

// NewBudget is a budget of total bytes, at most perKey of them for one key.
// Neither is less than one whole line (maxLine), so a line can always be read
// once the others are released.
func NewBudget(total, perKey int64) *Budget {
	total = max(total, maxLine)
	return &Budget{total: total, perKey: min(max(perKey, maxLine), total), byKey: map[string]int64{}}
}

// Reserve takes n bytes for key, waiting while they are not free, until ctx
// ends.
func (b *Budget) Reserve(ctx context.Context, key string, n int64) error {
	return b.g.wait(ctx, func() bool {
		if b.held+n > b.total || b.byKey[key]+n > b.perKey {
			return false
		}
		b.held += n
		b.byKey[key] += n
		b.peak = max(b.peak, b.held)
		return true
	})
}

// Release gives n bytes of key back.
func (b *Budget) Release(key string, n int64) {
	if n <= 0 {
		return
	}
	b.g.give(func() {
		b.held -= n
		if b.byKey[key] -= n; b.byKey[key] <= 0 {
			delete(b.byKey, key)
		}
	})
}

// Held is the bytes reserved now; Peak the most ever reserved at once;
// HeldBy the bytes key holds now.
func (b *Budget) Held() int64 { b.g.mu.Lock(); defer b.g.mu.Unlock(); return b.held }
func (b *Budget) Peak() int64 { b.g.mu.Lock(); defer b.g.mu.Unlock(); return b.peak }
func (b *Budget) HeldBy(key string) int64 {
	b.g.mu.Lock()
	defer b.g.mu.Unlock()
	return b.byKey[key]
}

// Places bounds the exchanges in flight across every stream of the broker,
// and those of one key (a box) among them, so one box cannot hold them all.
type Places struct {
	g             gate
	total, perKey int
	used          int
	byKey         map[string]int
}

// NewPlaces is total places, at most perKey of them for one key.
func NewPlaces(total, perKey int) *Places {
	return &Places{total: max(total, 1), perKey: max(perKey, 1), byKey: map[string]int{}}
}

// Acquire takes a place for key, waiting until one is free, until ctx ends.
func (p *Places) Acquire(ctx context.Context, key string) error {
	return p.g.wait(ctx, func() bool {
		if p.used >= p.total || p.byKey[key] >= p.perKey {
			return false
		}
		p.used++
		p.byKey[key]++
		return true
	})
}

// Release gives key's place back.
func (p *Places) Release(key string) {
	p.g.give(func() {
		p.used--
		if p.byKey[key]--; p.byKey[key] <= 0 {
			delete(p.byKey, key)
		}
	})
}

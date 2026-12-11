package mcpfwd

import (
	"context"
	"sync"
)

// gate is a lock plus a channel closed at every release, so a waiter can wait
// for "something was given back" and for its ctx at once.
type gate struct {
	mu   sync.Mutex
	wake chan struct{}
}

// wait takes what take takes once take reports true, waiting between tries
// for a release or for ctx. take runs under g.mu.
func (g *gate) wait(ctx context.Context, take func() bool) error {
	for {
		g.mu.Lock()
		if take() {
			g.mu.Unlock()
			return nil
		}
		if g.wake == nil {
			g.wake = make(chan struct{})
		}
		ch := g.wake
		g.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// give runs back under g.mu and wakes every waiter.
func (g *gate) give(back func()) {
	g.mu.Lock()
	back()
	if g.wake != nil {
		close(g.wake)
		g.wake = nil
	}
	g.mu.Unlock()
}

// Budget bounds the request-line bytes every stream of the broker holds at
// once: lines being read and lines waiting for, or in, their exchange. A
// stream that cannot reserve waits and stops reading its body (backpressure).
type Budget struct {
	g          gate
	total      int64
	held, peak int64
}

// NewBudget is a budget of total bytes. It is never less than one whole line
// (maxLine), so a line can always be read once the others are released.
func NewBudget(total int64) *Budget {
	return &Budget{total: max(total, maxLine)}
}

// Reserve takes n bytes, waiting while they are not free, until ctx ends.
func (b *Budget) Reserve(ctx context.Context, n int64) error {
	return b.g.wait(ctx, func() bool {
		if b.held+n > b.total {
			return false
		}
		b.held += n
		b.peak = max(b.peak, b.held)
		return true
	})
}

// Release gives n bytes back.
func (b *Budget) Release(n int64) {
	if n <= 0 {
		return
	}
	b.g.give(func() { b.held -= n })
}

// Held is the bytes reserved now; Peak the most ever reserved at once.
func (b *Budget) Held() int64 { b.g.mu.Lock(); defer b.g.mu.Unlock(); return b.held }
func (b *Budget) Peak() int64 { b.g.mu.Lock(); defer b.g.mu.Unlock(); return b.peak }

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

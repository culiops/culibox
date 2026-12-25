package channel

import (
	"sync"
	"time"
)

// presence knows when somebody last used CuliBox.
type presence struct {
	mu   sync.Mutex
	last time.Time
}

func (p *presence) touch(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last = now
}

// away reports whether nobody has used CuliBox for that long.
func (p *presence) away(now time.Time, after time.Duration) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return now.Sub(p.last) >= after
}

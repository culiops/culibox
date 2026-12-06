package hostlogin

import (
	"sync"
	"time"
)

// Cache remembers one probe result for a TTL, so /api/meta (polled by every
// page) does not read the login files on each request.
type Cache struct {
	ttl   time.Duration
	now   func() time.Time
	probe func() []string

	mu    sync.Mutex
	at    time.Time
	kinds []string
	have  bool
}

// NewCache wraps probe with a ttl cache read against now.
func NewCache(ttl time.Duration, now func() time.Time, probe func() []string) *Cache {
	return &Cache{ttl: ttl, now: now, probe: probe}
}

// Kinds returns the cached kinds, probing again once the TTL has passed. The
// slice is fresh and never nil, so a caller may keep or change it.
func (c *Cache) Kinds() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := c.now(); !c.have || t.Sub(c.at) >= c.ttl {
		c.kinds, c.at, c.have = c.probe(), t, true
	}
	return append([]string{}, c.kinds...)
}

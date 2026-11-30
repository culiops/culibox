package main

import (
	"context"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/clone"
)

// How long a probe verdict is kept (#372). A git that honours
// GIT_NO_LAZY_FETCH is re-probed once a day, so a spawn never pays for a probe
// in practice. A git that does not, or a probe that failed, is re-probed after
// a minute, so updating git lifts the refusal without restarting CuliBox.
const (
	honouredTTL    = 24 * time.Hour
	notHonouredTTL = time.Minute
	lazyProbeLimit = 20 * time.Second // one probe is a few git calls in a scratch repo
)

// lazyGate caches whether the host git honours GIT_NO_LAZY_FETCH, for
// checkOf's old-git refusal (#372, founder option B). The probe runs only when
// a clone_of whose config declares a promisor remote or includes another file
// is checked, and at most once per TTL; concurrent callers wait for one probe.
type lazyGate struct {
	probe func(context.Context) (bool, error) // clone.LazyFetchHonoured on the host git
	now   func() time.Time                    // nil: time.Now

	mu    sync.Mutex
	until time.Time // the cached verdict holds before this; zero: none yet
	ok    bool
	err   error
}

// hostLazyGate is the gate of every cloneHooks without its own: the host git
// on PATH, the one NewExecGit gives the daemon and the CLI.
var hostLazyGate = &lazyGate{probe: func(ctx context.Context) (bool, error) {
	g, err := clone.NewExecGit()
	if err != nil {
		return false, err
	}
	return clone.LazyFetchHonoured(ctx, g)
}}

// honoured is the cached verdict, probing when there is none or it expired. A
// probe that fails is false with its error: fail closed.
func (g *lazyGate) honoured() (bool, error) {
	now := time.Now
	if g.now != nil {
		now = g.now
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if t := now(); g.until.IsZero() || !t.Before(g.until) {
		ctx, cancel := context.WithTimeout(context.Background(), lazyProbeLimit)
		ok, err := g.probe(ctx)
		cancel()
		g.ok, g.err = ok && err == nil, err
		ttl := notHonouredTTL
		if g.ok {
			ttl = honouredTTL
		}
		g.until = t.Add(ttl)
	}
	return g.ok, g.err
}

// lazyFetch is h's gate.
func (h *cloneHooks) lazyFetch() *lazyGate {
	if h.lazy != nil {
		return h.lazy
	}
	return hostLazyGate
}

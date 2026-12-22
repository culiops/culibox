package main

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/culiops/culibox/internal/analytics"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/datacompat"
	"github.com/culiops/culibox/internal/modelcatalog"
)

const (
	// modelCatalogFirst is the wait before the first pass, for the same reason as
	// imageCheckFirst: a daemon restarted in a loop must not ask each time.
	modelCatalogFirst = 2 * time.Minute
	// modelCatalogTick is how often the pass is offered the chance to run; the
	// cache decides whether a request is due (a day after a good answer, an hour
	// after a failed one).
	modelCatalogTick = time.Hour
	// modelCatalogPassTimeout bounds one pass; the checker has its own 10 s limit
	// per request.
	modelCatalogPassTimeout = 30 * time.Second
	// How long this process leaves the page alone after a request: the pace of
	// modelcatalog's cache rules (a day after a good answer, an hour after a failed
	// one), kept in memory too. The cache file alone cannot hold it: a cache that
	// cannot be saved, or is from a newer CuliBox and is never written, would be
	// due again on every tick.
	modelCatalogOkEvery   = 24 * time.Hour
	modelCatalogFailEvery = time.Hour
)

// catalogState is the prices section's latest state, kept in memory. The start-up
// load and every pass that records an answer set it; the web server reads it, so
// a request never reads the cache file and never asks the page. The zero value
// reads as "" (nothing known yet).
type catalogState struct{ v atomic.Pointer[string] }

func (c *catalogState) set(state string) { c.v.Store(&state) }

func (c *catalogState) get() string {
	if p := c.v.Load(); p != nil {
		return *p
	}
	return ""
}

// catalogStartState is the state the pricing endpoint reports from daemon start:
// "off" when the switch is off, whatever the cache file says (the first pass is
// minutes away), else the state the cache holds ("" with no cache yet).
func catalogStartState(cfg config.Config, c *modelcatalog.Cache) string {
	if !cfg.ModelCatalogCheckOn() {
		return modelcatalog.ClassOff
	}
	if c == nil {
		return ""
	}
	return c.Prices.State
}

// logCatalogLoad logs a cache that could not be read as a fixed text: never the
// error itself, which may carry a path or a value from the file.
func logCatalogLoad(err error, logf func(string, ...any)) {
	switch {
	case err == nil:
	case errors.Is(err, datacompat.ErrNewer):
		logf("model catalog: model-catalog.json is from a newer CuliBox, left as it is")
	default:
		logf("model catalog: model-catalog.json is unreadable, built-in prices stay in use")
	}
}

// applyCatalogPrices makes the prices the cache holds the ones in use. It applies
// whatever good entries the section has, whatever its state: a failed check or
// the off switch keeps the last good table. With no entries the built-in table
// stays. A table older than the built-in one, or dated in the future, is not
// used and is not an error; a table that does not pass the check is not used and
// is logged as one fixed line.
func applyCatalogPrices(c *modelcatalog.Cache, logf func(string, ...any)) {
	if c == nil || len(c.Prices.Entries) == 0 {
		return
	}
	if _, err := analytics.UseFetchedPrices(c.Prices.Entries, c.Prices.ReadAt); err != nil {
		logf("model catalog: the cached prices did not pass the check, built-in prices stay in use")
	}
}

// modelCatalogPass is one background pass of the daily read of the pricing
// page. With model_catalog_check false it still runs, so the cache says "off",
// but it makes no request. It logs a line only when the outcome differs from the
// last pass: a fixed text and a class, never an answer, an address or an error
// text. A pass that ends with the prices section ok makes it the table in use. A
// pass that records an answer also puts its state in st (nil: not kept).
func modelCatalogPass(cfg config.Config, dataDir string, k modelcatalog.Checker, st *catalogState, logf func(string, ...any)) func(context.Context) {
	now := k.Now
	if now == nil {
		now = time.Now
	}
	var lastClass string
	var nextAsk time.Time // no request before this, by the checker's clock
	return func(ctx context.Context) {
		on := cfg.ModelCatalogCheckOn()
		start := now()
		if on && start.Before(nextAsk) {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, modelCatalogPassTimeout)
		defer cancel()
		c, changed, err := modelcatalog.RunIfDue(ctx, k, dataDir, on)
		if errors.Is(err, context.Canceled) {
			return // shutdown cut the check short: nothing was learned or saved
		}
		if !changed && err == nil {
			return // not due
		}
		var parts []string
		switch {
		case errors.Is(err, datacompat.ErrNewer):
			parts = append(parts, "model-catalog.json is from a newer CuliBox, left as it is")
		case err != nil:
			parts = append(parts, "could not save model-catalog.json")
		}
		if changed {
			if st != nil {
				st.set(c.Prices.State)
			}
			if on {
				every := modelCatalogFailEvery
				if c.Prices.State == modelcatalog.ClassOK {
					every = modelCatalogOkEvery
				}
				nextAsk = start.Add(every)
			}
			parts = append(parts, "prices: "+c.Prices.State)
			if c.Prices.State == modelcatalog.ClassOK {
				applyCatalogPrices(c, logf)
			}
		}
		class := strings.Join(parts, "; ")
		// A first pass that is fine, or off, has nothing to say.
		quiet := lastClass == "" && (class == "prices: "+modelcatalog.ClassOK || class == "prices: "+modelcatalog.ClassOff)
		if class != lastClass && !quiet {
			logf("model catalog: %s", class)
		}
		lastClass = class
	}
}

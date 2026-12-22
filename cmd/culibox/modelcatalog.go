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
	// modelCatalogPassTimeout bounds one pass. A pass is one price request plus
	// at most five model pages, each with its own 10 s limit, so 6 x 10 s is the
	// longest it can honestly take; 70 s leaves a little over.
	modelCatalogPassTimeout = 70 * time.Second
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

// catalogModels is the models section's latest value, kept in memory like
// catalogState: the start-up load and every pass that records an answer set it,
// and the web server reads it, so a request never reads the cache file and never
// asks the provider. The zero value reads as an empty section (nothing known yet).
type catalogModels struct {
	v atomic.Pointer[modelcatalog.Models]
}

func (c *catalogModels) set(m modelcatalog.Models) { c.v.Store(&m) }

func (c *catalogModels) get() modelcatalog.Models {
	if p := c.v.Load(); p != nil {
		return *p
	}
	return modelcatalog.Models{}
}

// catalogStartModels is the models section the server holds from daemon start:
// what the cache has, with the state forced to "off" when the switch is off (the
// last good list stays), like catalogStartState.
func catalogStartModels(cfg config.Config, c *modelcatalog.Cache) modelcatalog.Models {
	var m modelcatalog.Models
	if c != nil {
		m = c.Models
	}
	if !cfg.ModelCatalogCheckOn() {
		m.State = modelcatalog.ClassOff
	}
	return m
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

// modelCatalogPass is one background pass of the daily read of the pricing page
// and of the provider's models list. With model_catalog_check false it still runs,
// so the cache says "off", but it makes no request of either kind. Each section has
// its own next ask in memory, so a failing models list is not asked every tick and
// a good prices answer does not hold off a models list that is due. It logs a line
// only when the outcome differs from the last pass: a fixed text and the two
// classes, never an answer, an address, a token or an error text. A pass that ends
// with the prices section ok makes it the table in use. A pass that records an
// answer also puts the prices state in st and the models section in ms (nil: not
// kept).
func modelCatalogPass(cfg config.Config, dataDir string, k modelcatalog.Checker, st *catalogState, ms *catalogModels, logf func(string, ...any)) func(context.Context) {
	now := k.Now
	if now == nil {
		now = time.Now
	}
	var lastClass string
	var nextPrices, nextModels time.Time // no request of that kind before this, by the checker's clock
	var lastPrices *modelcatalog.Prices  // what the last pass that recorded an answer left, per section
	var lastModels *modelcatalog.Models
	every := func(state string) time.Duration {
		if state == modelcatalog.ClassOK {
			return modelCatalogOkEvery
		}
		return modelCatalogFailEvery
	}
	return func(ctx context.Context) {
		on := cfg.ModelCatalogCheckOn()
		start := now()
		allow := modelcatalog.SectionAll
		if on {
			allow = 0
			if !start.Before(nextPrices) {
				allow |= modelcatalog.SectionPrices
			}
			if !start.Before(nextModels) {
				allow |= modelcatalog.SectionModels
			}
			if allow == 0 {
				return
			}
		}
		ctx, cancel := context.WithTimeout(ctx, modelCatalogPassTimeout)
		defer cancel()
		c, changed, err := modelcatalog.RunSections(ctx, k, dataDir, on, allow)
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
		pr, mo := c.Prices, c.Models
		if changed {
			// A section this pass asked (or recorded off) carries a stamp from this
			// pass. One it did not ask is what the last pass left in memory: a cache
			// that is never written (from a newer CuliBox) or cannot be saved would
			// otherwise show it as never asked.
			askedPrices := !on || (allow&modelcatalog.SectionPrices != 0 && !c.Prices.CheckedAt.Before(start))
			askedModels := !on || (allow&modelcatalog.SectionModels != 0 && !c.Models.CheckedAt.Before(start))
			if !askedPrices && lastPrices != nil {
				pr = *lastPrices
			}
			if !askedModels && lastModels != nil {
				mo = *lastModels
			}
			lastPrices, lastModels = &pr, &mo
			if askedPrices && st != nil {
				st.set(pr.State)
			}
			if askedModels && ms != nil {
				ms.set(mo)
			}
			if on {
				if askedPrices {
					nextPrices = start.Add(every(pr.State))
				}
				if askedModels {
					nextModels = start.Add(every(mo.State))
				}
			}
			parts = append(parts, "prices: "+pr.State+"; models: "+mo.State)
			if askedPrices && pr.State == modelcatalog.ClassOK {
				applyCatalogPrices(c, logf)
			}
		}
		class := strings.Join(parts, "; ")
		// A first pass that is fine, or off, in both sections has nothing to say.
		quiet := lastClass == "" && changed && err == nil && quietState(pr.State) && quietState(mo.State)
		if class != lastClass && !quiet {
			logf("model catalog: %s", class)
		}
		lastClass = class
	}
}

// quietState is a state a first pass need not report: the section is fine, or
// the switch is off.
func quietState(s string) bool { return s == modelcatalog.ClassOK || s == modelcatalog.ClassOff }

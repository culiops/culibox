// Package modelcatalog keeps what CuliBox learns from outside about models: the
// prices read from Anthropic's public pricing page. It describes; it never
// edits a profile or a price table by itself. The answer lives in one cache file
// under the data root, and every failure is stored as a fixed class, never as an
// error text, an address or a body.
package modelcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/analytics"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/datacompat"
)

// The only strings a section holds as its state: a class, never a raw error.
const (
	ClassOK             = "ok"
	ClassOff            = "off"
	ClassNoAccountToken = "no_account_token"
	ClassStoreLocked    = "store_locked"
	ClassUnreachable    = "unreachable"
	ClassRefused        = "refused"
	ClassBadAnswer      = "bad_answer"
	ClassFormatChanged  = "format_changed"
)

// CacheFile is the catalog's cache, under the data root. Only CuliBox writes it.
const CacheFile = "model-catalog.json"

const (
	cacheVersion = 1
	// maxCacheSize is far more than a cache holds; a bigger file is not ours and
	// is treated as unreadable.
	maxCacheSize = 1 << 20
	// okEvery is how long a good answer stands; failEvery how long a failed one,
	// so a flaky network is not asked every tick and a fix is noticed within an hour.
	okEvery   = 24 * time.Hour
	failEvery = time.Hour
	// maxFuture is how far ahead of the clock a stamp may be before it is not
	// believed (a clock that was wrong when the file was written).
	maxFuture = 24 * time.Hour
	// maxModels is the most models a list holds: five pages of a hundred. A cache
	// that holds more is not ours and is cut to it on load.
	maxModels = 500
)

// ErrCacheUnreadable is what LoadCache returns for a file that is garbage, empty,
// over the size cap or of a version this build cannot place. It is a fixed text so
// a caller can log it as it is.
var ErrCacheUnreadable = errors.New("model catalog cache unreadable")

// Prices is the prices section: when the page was last asked, how that went, and
// the last table read from it. After a failure ReadAt and Entries are still the
// last good ones. A section never asked has the empty string as its State.
type Prices struct {
	CheckedAt time.Time              `json:"checkedAt"`
	State     string                 `json:"state"`
	ReadAt    time.Time              `json:"readAt"` // when Entries were read; zero when none
	Entries   []analytics.PriceEntry `json:"entries,omitempty"`
}

// Model is one model the provider lists for an account: the id to pass to the
// agent, the name to show and when it was released. Nothing else of the answer
// is kept.
type Model struct {
	ID      string    `json:"id"`
	Label   string    `json:"label"`
	Created time.Time `json:"created"`
}

// Models is the models section: when the list was last asked, how that went, and
// the last list read. After a failure Models is still the last good list. A
// section never asked has the empty string as its State.
type Models struct {
	CheckedAt time.Time `json:"checkedAt"`
	State     string    `json:"state"`
	Models    []Model   `json:"models,omitempty"`
}

// Cache is the catalog's cache file, shared by the server and doctor
// (<dataDir>/model-catalog.json). The models section is an addition to version 1:
// an older file simply has none (never asked).
type Cache struct {
	Version int    `json:"version"`
	Prices  Prices `json:"prices"`
	Models  Models `json:"models"`
}

func emptyCache() *Cache { return &Cache{Version: cacheVersion} }

// pricesStates are the classes a prices section can be in. "" (never asked) is
// not one of them and is allowed separately.
var pricesStates = []string{ClassOK, ClassOff, ClassUnreachable, ClassRefused, ClassBadAnswer, ClassFormatChanged}

// modelsStates are the classes a models section can be in ("" allowed separately).
// format_changed is a pricing-page class: a models answer is bad_answer instead.
var modelsStates = []string{ClassOK, ClassOff, ClassNoAccountToken, ClassStoreLocked, ClassUnreachable, ClassRefused, ClassBadAnswer}

// LoadCache reads the cache. A missing file is an empty cache and no error. It
// never returns a nil cache: a file that is damaged is an empty cache with
// ErrCacheUnreadable, and a file from a newer CuliBox is an empty cache with
// datacompat.Newer (errors.Is(err, datacompat.ErrNewer)) and must be left as it is.
// What comes back from disk is checked before anyone uses it: a state that is not
// one of ours reads as bad_answer, and a readAt more than a day ahead of the clock
// drops the section's entries and stamps, so the section is due at once. The models
// section is judged the same way (its checkedAt is the stamp), and an id that is
// not the shape of a model id (config.ValidModelID) is dropped, so a hand-edited
// file cannot put a flag or a space into a picker.
func LoadCache(dataDir string) (*Cache, error) { return loadCache(dataDir, time.Now()) }

// loadCache is LoadCache judged against the clock now (RunIfDue's, so one run
// uses one notion of time).
func loadCache(dataDir string, now time.Time) (*Cache, error) {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return emptyCache(), nil
	}
	defer root.Close()
	f, err := root.Open(CacheFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return emptyCache(), nil
		}
		return emptyCache(), ErrCacheUnreadable
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxCacheSize+1))
	if err != nil || len(b) > maxCacheSize {
		return emptyCache(), ErrCacheUnreadable
	}
	// Probe the version before the typed decode: a newer CuliBox may have changed
	// the other fields' types, and that must read as "newer", not as garbage.
	var probe struct{ Version int }
	if json.Unmarshal(b, &probe) == nil && probe.Version > cacheVersion {
		return emptyCache(), datacompat.Newer(filepath.Join(dataDir, CacheFile), fmt.Sprintf("version %d, this build understands %d", probe.Version, cacheVersion))
	}
	var c Cache
	if err := json.Unmarshal(b, &c); err != nil || c.Version != cacheVersion {
		return emptyCache(), ErrCacheUnreadable
	}
	if s := c.Prices.State; s != "" && !slices.Contains(pricesStates, s) {
		c.Prices.State = ClassBadAnswer
	}
	if c.Prices.ReadAt.After(now.Add(maxFuture)) {
		c.Prices.Entries, c.Prices.ReadAt, c.Prices.CheckedAt = nil, time.Time{}, time.Time{}
	}
	if s := c.Models.State; s != "" && !slices.Contains(modelsStates, s) {
		c.Models.State = ClassBadAnswer
	}
	if c.Models.CheckedAt.After(now.Add(maxFuture)) {
		c.Models.Models, c.Models.CheckedAt = nil, time.Time{}
	}
	c.Models.Models = sanitizeModels(c.Models.Models)
	return &c, nil
}

// sanitizeModels keeps the entries whose id has the shape of a model id, at most
// maxModels of them. It returns nil for an empty result.
func sanitizeModels(in []Model) []Model {
	var out []Model
	for _, m := range in {
		if len(out) >= maxModels {
			break
		}
		if config.ValidModelID(m.ID) {
			out = append(out, m)
		}
	}
	return out
}

// SaveCache writes the cache atomically, through os.Root with an O_EXCL temp file
// so a symlink planted in the data dir is never followed (same pattern as
// boximagecheck and linktrust).
func SaveCache(dataDir string, c *Cache) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return err
	}
	defer root.Close()
	tmp := fmt.Sprintf("%s.tmp.%d", CacheFile, os.Getpid())
	_ = root.Remove(tmp) // leftover from a crashed write by this pid
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, CacheFile); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

// PricesDue reports whether the prices section should be asked again: at once when
// it was never asked, was off, has no stamp, is stamped in the future (it would
// park the check until then), or is an ok table read before analytics.BuiltinReadAt
// (a release shipped a newer hand-checked table, so it is ignored); otherwise
// a day after an ok answer and an hour after a failed one.
func PricesDue(c *Cache, now time.Time) bool {
	if c == nil {
		return true
	}
	p := c.Prices
	switch {
	case p.State == "", p.State == ClassOff, p.CheckedAt.IsZero(), now.Before(p.CheckedAt):
		return true
	case p.State == ClassOK:
		if p.ReadAt.UTC().Truncate(24 * time.Hour).Before(analytics.BuiltinReadAt) {
			return true
		}
		return now.Sub(p.CheckedAt) >= okEvery
	}
	return now.Sub(p.CheckedAt) >= failEvery
}

// ModelsDue reports whether the models section should be asked again, by the
// rules of PricesDue: at once when never asked, off, without a stamp or stamped in
// the future; otherwise a day after an ok answer and an hour after any other class
// (no_account_token and store_locked too, so an account added or a store unlocked
// shows its list within the hour).
func ModelsDue(c *Cache, now time.Time) bool {
	if c == nil {
		return true
	}
	m := c.Models
	switch {
	case m.State == "", m.State == ClassOff, m.CheckedAt.IsZero(), now.Before(m.CheckedAt):
		return true
	case m.State == ClassOK:
		return now.Sub(m.CheckedAt) >= okEvery
	}
	return now.Sub(m.CheckedAt) >= failEvery
}

// Sections names the cache sections a run may ask.
type Sections uint8

const (
	SectionPrices Sections = 1 << iota
	SectionModels
	SectionAll = SectionPrices | SectionModels
)

// RunIfDue is RunSections for every section. A caller whose Checker has no Token
// records the models section as no_account_token, overwriting an ok state and
// keeping the old list; such a caller (a future doctor, say) should use
// RunSections with SectionPrices only.
func RunIfDue(ctx context.Context, k Checker, dataDir string, on bool) (c *Cache, changed bool, err error) {
	return RunSections(ctx, k, dataDir, on, SectionAll)
}

// RunSections asks for what is due, among the sections in allow, and saves the
// answer. Each section is judged on its own due time, prices first and then models.
// With on == false it makes no request of either kind: it only records state "off"
// in both sections, keeping the last good data. With on == true it fetches a section
// when it is allowed and its Due says so. changed is true when a section was
// replaced (a check ran, or the switch was recorded); the returned cache is then the
// new one, saved unless the save failed (the error says so and the cache on disk is
// the old one, so the section is due again on the next call). Otherwise it returns
// the cache as loaded. A cache file from a newer CuliBox is never written: the work
// is done in memory, the fresh cache is returned, and err is the datacompat.ErrNewer
// error. A damaged file is replaced by the fresh answer. A check cut short by a
// cancelled context returns the cache as loaded with context.Canceled and writes
// nothing, even when the other section had already been asked. Callers that call
// repeatedly (the server's tick) must rate-limit themselves; allow is how they keep
// one section's pace apart from the other's.
func RunSections(ctx context.Context, k Checker, dataDir string, on bool, allow Sections) (c *Cache, changed bool, err error) {
	c, loadErr := loadCache(dataDir, k.now())
	newer := errors.Is(loadErr, datacompat.ErrNewer)
	if newer {
		err = loadErr
	}
	if !on {
		if c.Prices.State != ClassOff {
			c.Prices.State, changed = ClassOff, true
		}
		if c.Models.State != ClassOff {
			c.Models.State, changed = ClassOff, true
		}
	} else {
		// Work on a copy: a cancelled context returns the cache as loaded.
		loaded := *c
		if allow&SectionPrices != 0 && PricesDue(c, k.now()) {
			c.Prices = k.CheckPrices(ctx, c.Prices)
			changed = true
		}
		if allow&SectionModels != 0 && ModelsDue(c, k.now()) {
			c.Models = k.CheckModels(ctx, c.Models)
			changed = true
		}
		// A cancelled context is shutdown, not a page that failed: saving the
		// "unreachable" it produced would hold the check off for an hour.
		if changed && errors.Is(ctx.Err(), context.Canceled) {
			return &loaded, false, ctx.Err()
		}
	}
	if !changed {
		return c, false, err
	}
	if newer {
		return c, true, err
	}
	if saveErr := SaveCache(dataDir, c); saveErr != nil {
		return c, true, saveErr
	}
	return c, true, nil
}

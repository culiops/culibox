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

// Cache is the catalog's cache file, shared by the server and doctor
// (<dataDir>/model-catalog.json).
type Cache struct {
	Version int    `json:"version"`
	Prices  Prices `json:"prices"`
}

func emptyCache() *Cache { return &Cache{Version: cacheVersion} }

// pricesStates are the classes a prices section can be in. "" (never asked) is
// not one of them and is allowed separately.
var pricesStates = []string{ClassOK, ClassOff, ClassUnreachable, ClassRefused, ClassBadAnswer, ClassFormatChanged}

// LoadCache reads the cache. A missing file is an empty cache and no error. It
// never returns a nil cache: a file that is damaged is an empty cache with
// ErrCacheUnreadable, and a file from a newer CuliBox is an empty cache with
// datacompat.Newer (errors.Is(err, datacompat.ErrNewer)) and must be left as it is.
// What comes back from disk is checked before anyone uses it: a state that is not
// one of ours reads as bad_answer, and a readAt more than a day ahead of the clock
// drops the section's entries and stamps, so the section is due at once.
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
	return &c, nil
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

// RunIfDue asks for what is due and saves the answer. With on == false it makes no
// request: it only records state "off", keeping the last good ReadAt and Entries.
// With on == true it fetches the prices when PricesDue says so. changed is true when
// the section was replaced (a check ran, or the switch was recorded); the returned
// cache is then the new one, saved unless the save failed (the error says so and the
// cache on disk is the old one, so the section is due again on the next call).
// Otherwise it returns the cache as loaded. A cache file from a newer CuliBox is never
// written: the work is done in memory, the fresh cache is returned, and err is the
// datacompat.ErrNewer error. A damaged file is replaced by the fresh answer. A check
// cut short by a cancelled context returns the cache as loaded with context.Canceled
// and writes nothing. Callers that call repeatedly (the server's tick) must
// rate-limit themselves.
func RunIfDue(ctx context.Context, k Checker, dataDir string, on bool) (c *Cache, changed bool, err error) {
	c, loadErr := loadCache(dataDir, k.now())
	newer := errors.Is(loadErr, datacompat.ErrNewer)
	if newer {
		err = loadErr
	}
	switch {
	case !on:
		if c.Prices.State == ClassOff {
			return c, false, err
		}
		c.Prices.State = ClassOff
	case !PricesDue(c, k.now()):
		return c, false, err
	default:
		p := k.CheckPrices(ctx, c.Prices)
		// A cancelled context is shutdown, not a page that failed: saving the
		// "unreachable" it produced would hold the check off for an hour.
		if errors.Is(ctx.Err(), context.Canceled) {
			return c, false, ctx.Err()
		}
		c.Prices = p
	}
	if newer {
		return c, true, err
	}
	if saveErr := SaveCache(dataDir, c); saveErr != nil {
		return c, true, saveErr
	}
	return c, true, nil
}

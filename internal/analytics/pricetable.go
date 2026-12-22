package analytics

import (
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// PriceEntry is one exact-key row of a price table: USD per 1,000,000 tokens.
// Key is a model id reduced by PriceKey ("opus-5-6"). The Tier fields are all
// set or all zero: a message whose prompt exceeds TierAbove tokens is priced
// at the Tier rates.
type PriceEntry struct {
	Key           string  `json:"key"` // "opus-5-6"
	Input         float64 `json:"input"`
	Output        float64 `json:"output"`
	CacheRead     float64 `json:"cacheRead"`
	TierAbove     int64   `json:"tierAbove,omitempty"`
	TierInput     float64 `json:"tierInput,omitempty"`
	TierOutput    float64 `json:"tierOutput,omitempty"`
	TierCacheRead float64 `json:"tierCacheRead,omitempty"`
}

// Pricing says which table prices messages now.
type Pricing struct {
	Source string    // "page" or "builtin"
	ReadAt time.Time // UTC date the table in use was read
}

// BuiltinReadAt is the date the built-in table in pricing.go was last checked
// by hand against the pricing page. A fetched table older than this is ignored.
var BuiltinReadAt = time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

// priceTable is immutable once built: it is swapped whole through `current`,
// never edited, so a reader that loaded it once sees one consistent table.
// Lookup order: exact (fetched keys, then built-in keys the page lacks), then
// the substring list familyRates, which is shared and never written.
type priceTable struct {
	source string
	readAt time.Time
	exact  map[string]modelRate
}

var current atomic.Pointer[priceTable]

func init() { UseBuiltinPrices() }

func builtinTable() *priceTable {
	t := &priceTable{source: "builtin", readAt: BuiltinReadAt, exact: make(map[string]modelRate, len(builtinExact))}
	for _, e := range builtinExact {
		t.exact[e.key] = e.rate
	}
	return t
}

// UseBuiltinPrices makes the built-in table the one in use.
func UseBuiltinPrices() { current.Store(builtinTable()) }

// PricingNow reports which table is in use.
func PricingNow() Pricing {
	t := current.Load()
	return Pricing{Source: t.source, ReadAt: t.readAt}
}

// UseFetchedPrices makes a table read from the pricing page the one in use:
// its exact keys, then the built-in exact keys it lacks, then the substring
// fallback. It returns used == false, with no error and no change, when readAt
// is before BuiltinReadAt (a release shipped a newer hand-checked table) or
// more than 24 h in the future. Otherwise every entry is checked again, and a
// bad one is an error and changes nothing.
func UseFetchedPrices(entries []PriceEntry, readAt time.Time) (used bool, err error) {
	day := readAt.UTC().Truncate(24 * time.Hour)
	if day.Before(BuiltinReadAt) || readAt.After(time.Now().Add(24*time.Hour)) {
		return false, nil
	}
	t := builtinTable()
	t.source, t.readAt = "page", day
	for _, e := range entries {
		r, err := e.rate()
		if err != nil {
			return false, err
		}
		t.exact[e.Key] = r
	}
	current.Store(t)
	return true, nil
}

// keyShape is a lower-case family word followed by one or more dash-separated
// numbers: "opus-5-6", "mythos-5-2". Not tied to today's families.
var keyShape = regexp.MustCompile(`^[a-z]+(-[0-9]+)+$`)

func rowOK(input, output, cacheRead float64) bool {
	// Written so a NaN fails.
	return 0 < cacheRead && cacheRead < input && input < output && output <= 1000
}

// rate checks one entry (key shape, 0 < CacheRead < Input < Output <= 1000,
// tier fields all set or all zero) and returns its rate. It copies every
// value, so the caller's slice is not kept.
func (e PriceEntry) rate() (modelRate, error) {
	if !keyShape.MatchString(e.Key) {
		return modelRate{}, fmt.Errorf("analytics: price key %q has the wrong shape", e.Key)
	}
	if !rowOK(e.Input, e.Output, e.CacheRead) {
		return modelRate{}, fmt.Errorf("analytics: price row %s: rates must satisfy 0 < cache read < input < output <= 1000", e.Key)
	}
	r := modelRate{input: e.Input, output: e.Output, cacheRead: e.CacheRead}
	tierSet := e.TierAbove != 0 || e.TierInput != 0 || e.TierOutput != 0 || e.TierCacheRead != 0
	if !tierSet {
		return r, nil
	}
	if e.TierAbove <= 0 || !rowOK(e.TierInput, e.TierOutput, e.TierCacheRead) {
		return modelRate{}, fmt.Errorf("analytics: price row %s: tier fields must be all set and valid, or all zero", e.Key)
	}
	r.tierAbove = e.TierAbove
	r.tier = &modelRate{input: e.TierInput, output: e.TierOutput, cacheRead: e.TierCacheRead}
	return r, nil
}

var (
	reBracketSuffix = regexp.MustCompile(`\[[^\]]*\]$`)
	reVersionSuffix = regexp.MustCompile(`-v[0-9]+(:[0-9]+)?$`)
	reDateSuffix    = regexp.MustCompile(`[-@][0-9]{8}$`)
)

// PriceKey reduces a model id to its family-version key: it drops a provider
// prefix ("us.anthropic."), "claude-", a "[...]" suffix, a "-v1:0" suffix and
// a "-YYYYMMDD" or "@YYYYMMDD" date, so "claude-opus-5-6[1m]" is "opus-5-6".
// It returns "" when what is left is not a family word followed by numbers:
// an old-style id such as "claude-3-5-haiku-20241022", "<synthetic>", "" or
// another vendor's id.
func PriceKey(model string) string {
	s := model
	if i := strings.Index(s, "anthropic."); i >= 0 {
		s = s[i+len("anthropic."):]
	}
	s, ok := strings.CutPrefix(s, "claude-")
	if !ok {
		return ""
	}
	s = reBracketSuffix.ReplaceAllString(s, "")
	s = reVersionSuffix.ReplaceAllString(s, "")
	s = reDateSuffix.ReplaceAllString(s, "")
	if !keyShape.MatchString(s) {
		return ""
	}
	return s
}

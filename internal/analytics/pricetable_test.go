package analytics

import (
	"sync"
	"testing"
	"time"
)

func TestPriceKey(t *testing.T) {
	for id, want := range map[string]string{
		"claude-opus-5-6":                   "opus-5-6",
		"claude-opus-5":                     "opus-5",
		"claude-opus-5-6[1m]":               "opus-5-6",
		"claude-haiku-4-5-20251001":         "haiku-4-5",
		"us.anthropic.claude-opus-5-6-v1:0": "opus-5-6",
		"claude-opus-4-5@20251101":          "opus-4-5",
		"claude-3-5-haiku-20241022":         "",
		"<synthetic>":                       "",
		"":                                  "",
		"gpt-4o":                            "",
	} {
		if got := PriceKey(id); got != want {
			t.Errorf("PriceKey(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestMessageCostExactVsEstimated(t *testing.T) {
	t.Cleanup(UseBuiltinPrices)
	UseBuiltinPrices()
	in := MsgUsage{Input: M}
	cases := []struct {
		name    string
		model   string
		wantUSD float64
		wantEst bool
	}{
		{"exact opus-5-6", "claude-opus-5-6", 4, false},
		{"opus-5-7 has no exact key: generic opus", "claude-opus-5-7", 5, true},
		{"sonnet-5-7 takes sonnet-5 by substring", "claude-sonnet-5-7", 2, true},
		{"opus-5-60 is not the exact match opus-5-6", "claude-opus-5-60", 4, true},
		{"old-style id takes the haiku family", "claude-3-5-haiku-20241022", 1, true},
		{"unknown model", "gpt-4o", 0, false},
	}
	for _, c := range cases {
		usd, est := MessageCost(c.model, in)
		if !approx(usd, c.wantUSD) {
			t.Errorf("%s: usd = %v, want %v", c.name, usd, c.wantUSD)
		}
		wantEst := 0.0
		if c.wantEst {
			wantEst = usd
		}
		if est != wantEst {
			t.Errorf("%s: est = %v, want %v", c.name, est, wantEst)
		}
		if got := MessageCostUSD(c.model, in); got != usd {
			t.Errorf("%s: MessageCostUSD = %v, want %v", c.name, got, usd)
		}
	}
	if usd, est := MessageCost("gpt-4o", MsgUsage{Input: M, Output: M}); usd != 0 || est != 0 {
		t.Errorf("gpt-4o = %v, %v, want 0, 0", usd, est)
	}
}

func TestBuiltinExactKeysAreExact(t *testing.T) {
	t.Cleanup(UseBuiltinPrices)
	UseBuiltinPrices()
	for _, k := range []string{"opus-5-6", "opus-5-5", "opus-5", "opus-4-8", "opus-4-7", "opus-4-6",
		"sonnet-5-6", "sonnet-5-5", "sonnet-5", "sonnet-4-6", "haiku-5-5", "haiku-4-5",
		"fable-5-2", "fable-5-1", "fable-5"} {
		if _, est := MessageCost("claude-"+k, MsgUsage{Input: M}); est != 0 {
			t.Errorf("%s: priced as an estimate, want an exact built-in key", k)
		}
	}
}

func TestExactStepIsEquality(t *testing.T) {
	t.Cleanup(UseBuiltinPrices)
	used, err := UseFetchedPrices([]PriceEntry{{Key: "opus-5", Input: 5, Output: 25, CacheRead: 0.5}}, time.Now())
	if err != nil || !used {
		t.Fatalf("UseFetchedPrices = %v, %v", used, err)
	}
	// opus-5-6 must take the built-in opus-5-6 ($4), not the page's opus-5 ($5).
	if usd, est := MessageCost("claude-opus-5-6", MsgUsage{Input: M}); !approx(usd, 4) || est != 0 {
		t.Errorf("claude-opus-5-6 = %v, %v, want 4, 0", usd, est)
	}
}

func TestUseFetchedPrices(t *testing.T) {
	t.Cleanup(UseBuiltinPrices)
	UseBuiltinPrices()
	in := MsgUsage{Input: M}
	page := []PriceEntry{{Key: "opus-5-6", Input: 3, Output: 15, CacheRead: 0.15}}

	used, err := UseFetchedPrices(page, time.Now())
	if err != nil || !used {
		t.Fatalf("fresh table: used=%v err=%v", used, err)
	}
	if got := MessageCostUSD("claude-opus-5-6", in); !approx(got, 3) {
		t.Errorf("page opus-5-6 input = %v, want 3", got)
	}
	if got := PricingNow().Source; got != "page" {
		t.Errorf("Source = %q, want page", got)
	}
	UseBuiltinPrices()
	if got := PricingNow(); got.Source != "builtin" || !got.ReadAt.Equal(BuiltinReadAt) {
		t.Errorf("after UseBuiltinPrices: %+v", got)
	}

	// Older than the built-in table: ignored, nothing changes.
	used, err = UseFetchedPrices(page, BuiltinReadAt.AddDate(0, 0, -1))
	if err != nil || used {
		t.Errorf("stale table: used=%v err=%v, want false, nil", used, err)
	}
	// More than a day in the future: ignored.
	used, err = UseFetchedPrices(page, time.Now().AddDate(0, 0, 2))
	if err != nil || used {
		t.Errorf("future table: used=%v err=%v, want false, nil", used, err)
	}
	if got := MessageCostUSD("claude-opus-5-6", in); !approx(got, 4) || PricingNow().Source != "builtin" {
		t.Errorf("ignored tables changed the prices: %v %+v", got, PricingNow())
	}

	// A bad row is an error and changes nothing.
	bad := []PriceEntry{{Key: "opus-5-6", Input: 3, Output: 15, CacheRead: 3}}
	if used, err = UseFetchedPrices(bad, time.Now()); err == nil || used {
		t.Errorf("CacheRead >= Input: used=%v err=%v, want an error", used, err)
	}
	if got := MessageCostUSD("claude-opus-5-6", in); !approx(got, 4) || PricingNow().Source != "builtin" {
		t.Errorf("a refused table changed the prices: %v %+v", got, PricingNow())
	}

	// A key the built-in table lacks is priced exactly.
	if used, err = UseFetchedPrices([]PriceEntry{{Key: "opus-6", Input: 6, Output: 30, CacheRead: 0.3}}, time.Now()); err != nil || !used {
		t.Fatalf("opus-6 table: used=%v err=%v", used, err)
	}
	usd, est := MessageCost("claude-opus-6", MsgUsage{Input: M, Output: M, CacheRead: M})
	if !approx(usd, 6+30+0.3) || est != 0 {
		t.Errorf("claude-opus-6 = %v, %v, want %v, 0", usd, est, 6+30+0.3)
	}
}

func TestUseFetchedPricesRefusesBadRows(t *testing.T) {
	t.Cleanup(UseBuiltinPrices)
	ok := PriceEntry{Key: "mythos-5-2", Input: 8, Output: 40, CacheRead: 0.2}
	if used, err := UseFetchedPrices([]PriceEntry{ok}, time.Now()); err != nil || !used {
		t.Fatalf("a new family word must be accepted: used=%v err=%v", used, err)
	}
	with := func(f func(*PriceEntry)) []PriceEntry { e := ok; f(&e); return []PriceEntry{e} }
	for name, entries := range map[string][]PriceEntry{
		"upper-case key":      with(func(e *PriceEntry) { e.Key = "Opus-5-6" }),
		"no version":          with(func(e *PriceEntry) { e.Key = "opus" }),
		"empty key":           with(func(e *PriceEntry) { e.Key = "" }),
		"old-style key":       with(func(e *PriceEntry) { e.Key = "3-5-haiku" }),
		"zero cache read":     with(func(e *PriceEntry) { e.CacheRead = 0 }),
		"input >= output":     with(func(e *PriceEntry) { e.Input = 40 }),
		"output over 1000":    with(func(e *PriceEntry) { e.Output = 1001 }),
		"tier half set":       with(func(e *PriceEntry) { e.TierAbove = 100000 }),
		"tier missing above":  with(func(e *PriceEntry) { e.TierInput, e.TierOutput, e.TierCacheRead = 9, 45, 0.3 }),
		"tier bad cache read": with(func(e *PriceEntry) { e.TierAbove, e.TierInput, e.TierOutput, e.TierCacheRead = 1, 9, 45, 9 }),
		"one bad among good":  {ok, {Key: "opus-5", Input: 5, Output: 25, CacheRead: 5}},
	} {
		UseBuiltinPrices()
		if used, err := UseFetchedPrices(entries, time.Now()); err == nil || used {
			t.Errorf("%s: used=%v err=%v, want an error", name, used, err)
		}
		if PricingNow().Source != "builtin" {
			t.Errorf("%s: a refused table was installed", name)
		}
	}
}

func TestPriceTableSwapIsRaceFree(t *testing.T) {
	t.Cleanup(UseBuiltinPrices)
	// The page table differs from the built-in one in every field of the
	// tiered haiku-5-5 row (including where the tier starts), so a message
	// priced from a mix of the two tables gives a third number.
	page := []PriceEntry{
		{Key: "opus-5-6", Input: 3, Output: 15, CacheRead: 0.15},
		{Key: "haiku-5-5", Input: 0.2, Output: 0.9, CacheRead: 0.02,
			TierAbove: 200_000, TierInput: 0.7, TierOutput: 3.3, TierCacheRead: 0.07},
	}
	probes := []struct {
		model string
		u     MsgUsage
	}{
		{"claude-opus-5-6", MsgUsage{Input: M, Output: M, CacheRead: M}},
		{"claude-haiku-5-5", MsgUsage{Input: 50_000, Output: M, CacheRead: 10_000}},  // base tier in both
		{"claude-haiku-5-5", MsgUsage{Input: 150_000, Output: M, CacheRead: 10_000}}, // upper tier built-in, base tier page
		{"claude-haiku-5-5", MsgUsage{Input: 300_000, Output: M, CacheRead: 10_000}}, // upper tier in both
		{"claude-opus-5-7", MsgUsage{Input: M}},                                      // fallback in both
	}
	type pair struct{ usd, est float64 }
	var builtin, fetched []pair
	record := func(dst *[]pair) {
		for _, p := range probes {
			usd, est := MessageCost(p.model, p.u)
			*dst = append(*dst, pair{usd, est})
		}
	}
	UseBuiltinPrices()
	record(&builtin)
	if used, err := UseFetchedPrices(page, time.Now()); err != nil || !used {
		t.Fatalf("UseFetchedPrices: used=%v err=%v", used, err)
	}
	record(&fetched)
	UseBuiltinPrices()
	for i := range probes {
		if builtin[i] == fetched[i] && i != 4 {
			t.Fatalf("probe %d does not tell the two tables apart: %v", i, builtin[i])
		}
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan string, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				for i, p := range probes {
					usd, est := MessageCost(p.model, p.u)
					if got := (pair{usd, est}); got != builtin[i] && got != fetched[i] {
						select {
						case errs <- p.model:
						default:
						}
						return
					}
				}
			}
		}()
	}
	for i := 0; i < 2000; i++ {
		if i%2 == 0 {
			if _, err := UseFetchedPrices(page, time.Now()); err != nil {
				t.Error(err)
				break
			}
		} else {
			UseBuiltinPrices()
		}
	}
	close(stop)
	wg.Wait()
	select {
	case m := <-errs:
		t.Errorf("a message for %s was priced from neither whole table", m)
	default:
	}
}

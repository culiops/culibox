package analytics

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const priceHeader = "| Model | Base input tokens | 5m cache writes | 1h cache writes | Cache hits and refreshes | Output tokens |\n" +
	"| :---- | :---- | :---- | :---- | :---- | :---- |\n"

// priceRows is a short hand-made excerpt in the page's format. Every row here
// parses; the tests add, replace or remove rows around them.
var priceRows = []string{
	"| Claude Fable 5.2 | $8 / MTok | $10 / MTok | $16 / MTok | $0.20 / MTok<sup>1</sup> | $40 / MTok |",
	"| Claude Mythos 5.2 ([limited availability](https://support.example.com/articles/1)) | $8 / MTok | $10 / MTok | $16 / MTok | $0.20 / MTok<sup>1</sup> | $40 / MTok |",
	"| Claude Opus 5.6 | $4 / MTok | $5 / MTok | $8 / MTok | $0.20 / MTok<sup>2</sup> | $20 / MTok |",
	"| Claude Opus 5.5 | $4 / MTok | $5 / MTok | $8 / MTok | $0.20 / MTok<sup>2</sup> | $20 / MTok |",
	"| Claude Opus 4.1 ([retired, except on Some Cloud (managed)](https://example.com/deprecations)) | $15 / MTok | $18.75 / MTok | $30 / MTok | $1.50 / MTok | $75 / MTok |",
	"| Claude Sonnet 5.5 | $2 / MTok | $2.50 / MTok | $4 / MTok | $0.10 / MTok<sup>2</sup> | $10 / MTok |",
	"| Claude Sonnet 5 | $2 / MTok<sup>3</sup> | $2.50 / MTok | $4 / MTok | $0.20 / MTok | $10 / MTok<sup>3</sup> |",
	"| Claude Sonnet 4.6 | $3 / MTok | $3.75 / MTok | $6 / MTok | $0.30 / MTok | $15 / MTok |",
	"| Claude Haiku 5.5 (for prompts up to 100,000 tokens) | $0.10 / MTok | $0.125 / MTok | $0.20 / MTok | $0.01 / MTok | $0.50 / MTok |",
	"| Claude Haiku 5.5 (for prompts over 100,000 tokens) | $0.50 / MTok | $0.625 / MTok | $1 / MTok | $0.05 / MTok | $2.50 / MTok |",
	"| Claude Haiku 4.5 | $1 / MTok | $1.25 / MTok | $2 / MTok | $0.10 / MTok | $5 / MTok |",
}

const priceTail = "\n*<sup>1 Cache hits are priced at 0.025x the base input price.</sup>*\n\n" +
	"## Batch processing\n\n" +
	"| Model | Batch input | Batch output |\n| :---- | :---- | :---- |\n" +
	"| Claude Opus 5.6 | $2 / MTok | $10 / MTok |\n| Claude Opus 5.4 | $2 / MTok | $10 / MTok |\n"

func pricePage(rows ...string) []byte {
	return []byte("# Pricing\n\n## Model pricing\n\n" + priceHeader + strings.Join(rows, "\n") + "\n" + priceTail)
}

func withRows(extra ...string) []byte {
	return pricePage(append(append([]string{}, priceRows...), extra...)...)
}

func byKey(t *testing.T, es []PriceEntry) map[string]PriceEntry {
	t.Helper()
	m := map[string]PriceEntry{}
	for _, e := range es {
		if _, dup := m[e.Key]; dup {
			t.Fatalf("key %s returned twice", e.Key)
		}
		m[e.Key] = e
	}
	return m
}

func TestParsePricePage(t *testing.T) {
	es, err := ParsePricePage(withRows())
	if err != nil {
		t.Fatal(err)
	}
	m := byKey(t, es)
	want := map[string][3]float64{
		"opus-5-6":   {4, 20, 0.20},
		"opus-5-5":   {4, 20, 0.20},
		"sonnet-5-5": {2, 10, 0.10},
		"sonnet-5":   {2, 10, 0.20},
		"fable-5-2":  {8, 40, 0.20},
		"mythos-5-2": {8, 40, 0.20},
		"opus-4-1":   {15, 75, 1.50},
		"sonnet-4-6": {3, 15, 0.30},
		"haiku-4-5":  {1, 5, 0.10},
	}
	for k, w := range want {
		e, ok := m[k]
		if !ok {
			t.Errorf("%s missing", k)
			continue
		}
		if e.Input != w[0] || e.Output != w[1] || e.CacheRead != w[2] || e.TierAbove != 0 {
			t.Errorf("%s = %+v, want %v untiered", k, e, w)
		}
	}
	h, ok := m["haiku-5-5"]
	if !ok {
		t.Fatal("haiku-5-5 missing")
	}
	if h.Input != 0.10 || h.Output != 0.50 || h.CacheRead != 0.01 ||
		h.TierAbove != 100000 || h.TierInput != 0.50 || h.TierOutput != 2.50 || h.TierCacheRead != 0.05 {
		t.Errorf("haiku-5-5 = %+v", h)
	}
	if len(es) != len(want)+1 {
		t.Errorf("got %d entries, want %d", len(es), len(want)+1)
	}
	if _, ok := m["opus-5-4"]; ok {
		t.Error("an entry came from the batch table")
	}
}

func TestParsePricePageRefusesRows(t *testing.T) {
	good := func(name string) string {
		return "| Claude " + name + " | $4 / MTok | $5 / MTok | $8 / MTok | $0.20 / MTok | $20 / MTok |"
	}
	cases := []struct{ name, key, row string }{
		{"price cell with other text", "opus-9",
			"| Claude Opus 9 | $4 per MTok | $5 / MTok | $8 / MTok | $0.20 / MTok | $20 / MTok |"},
		{"cache read not below input", "opus-9",
			"| Claude Opus 9 | $4 / MTok | $5 / MTok | $8 / MTok | $4 / MTok | $20 / MTok |"},
		{"5m write not 1.25x input", "opus-9",
			"| Claude Opus 9 | $4 / MTok | $6 / MTok | $8 / MTok | $0.20 / MTok | $20 / MTok |"},
		{"1h write not 2x input", "opus-9",
			"| Claude Opus 9 | $4 / MTok | $5 / MTok | $9 / MTok | $0.20 / MTok | $20 / MTok |"},
		{"output above 1000", "opus-9",
			"| Claude Opus 9 | $4 / MTok | $5 / MTok | $8 / MTok | $0.20 / MTok | $1001 / MTok |"},
		{"unknown parenthetical", "opus-9", strings.Replace(good("Opus 9"), "Opus 9", "Opus 9 (preview pricing)", 1)},
		{"Haiku up-to row with no over row", "haiku-9",
			"| Claude Haiku 9 (for prompts up to 100,000 tokens) | $0.10 / MTok | $0.125 / MTok | $0.20 / MTok | $0.01 / MTok | $0.50 / MTok |"},
		{"over row with no up-to row", "haiku-9",
			"| Claude Haiku 9 (for prompts over 100,000 tokens) | $0.50 / MTok | $0.625 / MTok | $1 / MTok | $0.05 / MTok | $2.50 / MTok |"},
		{"up-to and over rows disagree on N", "haiku-9",
			"| Claude Haiku 9 (for prompts up to 100,000 tokens) | $0.10 / MTok | $0.125 / MTok | $0.20 / MTok | $0.01 / MTok | $0.50 / MTok |\n" +
				"| Claude Haiku 9 (for prompts over 200,000 tokens) | $0.50 / MTok | $0.625 / MTok | $1 / MTok | $0.05 / MTok | $2.50 / MTok |"},
		{"wrong number of cells", "opus-9", "| Claude Opus 9 | $4 / MTok | $5 / MTok | $8 / MTok | $0.20 / MTok |"},
		{"name not family and version", "opus-9", good("Opus Nine")},
	}
	base, err := ParsePricePage(withRows())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			es, err := ParsePricePage(withRows(strings.Split(c.row, "\n")...))
			if err != nil {
				t.Fatal(err)
			}
			m := byKey(t, es)
			if _, ok := m[c.key]; ok {
				t.Errorf("%s was used", c.key)
			}
			for _, b := range base {
				if m[b.Key] != b {
					t.Errorf("%s = %+v, want %+v", b.Key, m[b.Key], b)
				}
			}
			if len(es) != len(base) {
				t.Errorf("got %d entries, want %d", len(es), len(base))
			}
		})
	}

	t.Run("two rows with one key", func(t *testing.T) {
		dup := "| Claude Opus 5.6 | $5 / MTok | $6.25 / MTok | $10 / MTok | $0.50 / MTok | $25 / MTok |"
		es, err := ParsePricePage(withRows(dup))
		if err != nil {
			t.Fatal(err)
		}
		m := byKey(t, es)
		if _, ok := m["opus-5-6"]; ok {
			t.Error("a key on two rows was used")
		}
		for _, b := range base {
			if b.Key != "opus-5-6" && m[b.Key] != b {
				t.Errorf("%s = %+v, want %+v", b.Key, m[b.Key], b)
			}
		}
		if len(es) != len(base)-1 {
			t.Errorf("got %d entries, want %d", len(es), len(base)-1)
		}
	})
}

func TestParsePricePageRefusesPage(t *testing.T) {
	bad := func(i int) string {
		return "| Claude Opus 9." + strconv.Itoa(i) + " | $4 per MTok | $5 / MTok | $8 / MTok | $0.20 / MTok | $20 / MTok |"
	}
	ok := func(i int) string {
		return "| Claude Opus " + strconv.Itoa(i+1) + " | $4 / MTok | $5 / MTok | $8 / MTok | $0.20 / MTok | $20 / MTok |"
	}
	rowsOf := func(good, refused int) []string {
		var r []string
		for i := 0; i < good; i++ {
			r = append(r, ok(i))
		}
		for i := 0; i < refused; i++ {
			r = append(r, bad(i))
		}
		return r
	}
	cases := []struct {
		name string
		page []byte
	}{
		{"html document", []byte("<!DOCTYPE html><html><body><h1>Sign in to continue</h1></body></html>")},
		{"empty body", nil},
		{"renamed column", []byte(strings.Replace(string(withRows()), "Output tokens", "Output price", 1))},
		{"7 usable rows", pricePage(rowsOf(7, 0)...)},
		{"12 Claude rows, 5 refused", pricePage(rowsOf(7, 5)...)},
		{"16 Claude rows, 6 refused", pricePage(rowsOf(10, 6)...)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			es, err := ParsePricePage(c.page)
			if !errors.Is(err, ErrPriceFormat) {
				t.Errorf("err = %v, want ErrPriceFormat", err)
			}
			if es != nil {
				t.Errorf("got %d entries with an error", len(es))
			}
		})
	}
	// Exactly a third refused is not "more than a third".
	if es, err := ParsePricePage(pricePage(rowsOf(8, 4)...)); err != nil || len(es) != 8 {
		t.Errorf("12 rows, 4 refused: %d entries, err %v; want 8 and nil", len(es), err)
	}
}

// Whatever the parser returns from the excerpt, the validator that installs a
// fetched table accepts, so the two cannot drift apart.
func TestParsePricePageOutputPassesUseFetchedPrices(t *testing.T) {
	t.Cleanup(UseBuiltinPrices)
	es, err := ParsePricePage(withRows())
	if err != nil {
		t.Fatal(err)
	}
	used, err := UseFetchedPrices(es, time.Now())
	if err != nil || !used {
		t.Fatalf("UseFetchedPrices = %v, %v; want true, nil", used, err)
	}
}

func TestParsePricePageFile(t *testing.T) {
	path := os.Getenv("PRICE_PAGE_FILE")
	if path == "" {
		t.Skip("PRICE_PAGE_FILE not set")
	}
	md, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	es, err := ParsePricePage(md)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) < 8 {
		t.Fatalf("got %d entries, want at least 8", len(es))
	}
	var keys []string
	found := false
	for _, e := range es {
		keys = append(keys, e.Key)
		found = found || e.Key == "opus-5-6"
	}
	t.Logf("%d entries: %s", len(es), strings.Join(keys, " "))
	if !found {
		t.Error("opus-5-6 missing")
	}
}

// A page cut off anywhere is either refused or gives only prices the whole page
// gives: a half-read table must never produce a changed price or a new key.
func TestParsePricePageEveryPrefix(t *testing.T) {
	full := withRows()
	want, err := ParsePricePage(full)
	if err != nil {
		t.Fatal(err)
	}
	wantBy := byKey(t, want)
	for n := 0; n < len(full); n++ {
		es, err := ParsePricePage(full[:n])
		if err != nil {
			if !errors.Is(err, ErrPriceFormat) {
				t.Fatalf("prefix %d: error %v, want ErrPriceFormat", n, err)
			}
			continue
		}
		for _, e := range es {
			w, ok := wantBy[e.Key]
			if !ok {
				t.Fatalf("prefix %d: key %s is not in the full parse", n, e.Key)
			}
			if e != w {
				t.Fatalf("prefix %d: %s = %+v, the full page gives %+v", n, e.Key, e, w)
			}
		}
	}
}

// A second table with the same header could be a regional or other variant
// whose rows pass every check, so the page is refused.
func TestParsePricePageRefusesTheHeaderTwice(t *testing.T) {
	page := string(withRows())
	second := priceHeader +
		"| Claude Opus 5.6 | $5 / MTok | $6.25 / MTok | $10 / MTok | $0.25 / MTok | $25 / MTok |\n" +
		"| Claude Sonnet 5.5 | $3 / MTok | $3.75 / MTok | $6 / MTok | $0.15 / MTok | $15 / MTok |\n"
	if _, err := ParsePricePage([]byte(page + "\n## Another region\n\n" + second)); !errors.Is(err, ErrPriceFormat) {
		t.Fatalf("a page with the header twice: err = %v, want ErrPriceFormat", err)
	}
	if _, err := ParsePricePage([]byte(page)); err != nil {
		t.Fatalf("the page with the header once: %v", err)
	}
}

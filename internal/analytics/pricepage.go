package analytics

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// ErrPriceFormat says the page is not the pricing page in the form this parser
// knows, so none of it may be used.
var ErrPriceFormat = errors.New("analytics: pricing page format not recognised")

// The price table's columns, exactly. A renamed or reordered column means the
// page changed shape, and a price read from it could be the wrong column.
var priceColumns = []string{
	"Model", "Base input tokens", "5m cache writes", "1h cache writes",
	"Cache hits and refreshes", "Output tokens",
}

var (
	// "$0.20 / MTok", optionally followed by a footnote mark "<sup>1</sup>".
	rePriceCell = regexp.MustCompile(`^\$([0-9]+(?:\.[0-9]+)?) / MTok(?:<sup>[^<]*</sup>)?$`)
	// A trailing "([retired ...](https://...))" note. The link text may hold
	// parentheses of its own; the URL may not.
	reNameNote = regexp.MustCompile(`\s*\(\[[^\]]*\]\([^)\s]*\)\)$`)
	// "(for prompts up to 100,000 tokens)" or "(... over ...)".
	reNameTier = regexp.MustCompile(`\s*\(for prompts (up to|over) ([0-9][0-9,]*) tokens\)$`)
	// "Claude Opus 5.6": one family word and a dotted version. Anything else
	// left in the name (another parenthetical, more words) is not this form.
	reModelName   = regexp.MustCompile(`^Claude ([A-Za-z]+) ([0-9]+(?:\.[0-9]+)*)$`)
	reTableDivide = regexp.MustCompile(`^\|[\s:|-]+\|$`)
)

const (
	cacheWrite5mTimes  = 1.25 // the multipliers MessageCostUSD applies
	cacheWrite1hTimes  = 2.0
	minUsablePriceRows = 8
)

// priceRow is one parsed table row; tier is "" for an ordinary row, else
// "up to" or "over" with tierAt tokens.
type priceRow struct {
	key                      string
	input, output, cacheRead float64
	tier                     string
	tierAt                   int64
}

// ParsePricePage reads the model price table out of the pricing page's
// markdown. A row is used only when it is in the known form; any other row is
// left out and the rest still parse. A page that does not look like the
// pricing page, has the price header more than once, or has too few good rows,
// returns ErrPriceFormat: a changed page must never produce a wrong price.
func ParsePricePage(md []byte) ([]PriceEntry, error) {
	lines := strings.Split(string(md), "\n")
	start, headers := -1, 0
	for i := 0; i < len(lines); i++ {
		if !headerIs(lines[i]) {
			continue
		}
		headers++
		if headers > 1 {
			// The exact header twice: the second table could be a regional or
			// other variant whose rows would pass every check below.
			return nil, ErrPriceFormat
		}
		if start < 0 && i+1 < len(lines) && reTableDivide.MatchString(strings.TrimSpace(lines[i+1])) {
			start = i + 2
		}
	}
	if start < 0 {
		return nil, ErrPriceFormat
	}

	var rows []priceRow
	claudeRows, refused := 0, 0
	for _, ln := range lines[start:] {
		ln = strings.TrimSpace(ln)
		if !strings.HasPrefix(ln, "|") {
			break // the table ends at its first non-table line
		}
		cells := splitRow(ln)
		if len(cells) == 0 || !strings.HasPrefix(cells[0], "Claude ") {
			continue
		}
		claudeRows++
		r, ok := parsePriceRow(cells)
		if !ok {
			refused++
			continue
		}
		rows = append(rows, r)
	}

	entries, dropped := joinPriceRows(rows)
	refused += dropped
	if len(entries) < minUsablePriceRows || refused*3 > claudeRows {
		return nil, ErrPriceFormat
	}
	return entries, nil
}

func headerIs(line string) bool {
	cells := splitRow(strings.TrimSpace(line))
	if len(cells) != len(priceColumns) {
		return false
	}
	for i, c := range cells {
		if c != priceColumns[i] {
			return false
		}
	}
	return true
}

// splitRow returns the trimmed cells of a "| a | b |" line.
func splitRow(line string) []string {
	if !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") || len(line) < 2 {
		return nil
	}
	cells := strings.Split(line[1:len(line)-1], "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

func parsePriceRow(cells []string) (priceRow, bool) {
	var r priceRow
	if len(cells) != len(priceColumns) {
		return r, false
	}
	name := reNameNote.ReplaceAllString(cells[0], "")
	if m := reNameTier.FindStringSubmatch(name); m != nil {
		n, err := strconv.ParseInt(strings.ReplaceAll(m[2], ",", ""), 10, 64)
		if err != nil || n <= 0 {
			return r, false
		}
		r.tier, r.tierAt = m[1], n
		name = name[:len(name)-len(m[0])]
	}
	m := reModelName.FindStringSubmatch(name)
	if m == nil {
		return r, false
	}
	r.key = strings.ToLower(m[1]) + "-" + strings.ReplaceAll(m[2], ".", "-")

	var p [5]float64
	for i := range p {
		c := rePriceCell.FindStringSubmatch(cells[i+1])
		if c == nil {
			return r, false
		}
		v, err := strconv.ParseFloat(c[1], 64)
		if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
			return r, false
		}
		p[i] = v
	}
	input, w5m, w1h, cacheRead, output := p[0], p[1], p[2], p[3], p[4]
	if !near(w5m, cacheWrite5mTimes*input) || !near(w1h, cacheWrite1hTimes*input) || !rowOK(input, output, cacheRead) {
		return r, false
	}
	r.input, r.output, r.cacheRead = input, output, cacheRead
	return r, true
}

func near(got, want float64) bool { return math.Abs(got-want) <= 1e-6*math.Max(1, math.Abs(want)) }

// joinPriceRows turns rows into entries in page order. An "up to" row and an
// "over" row of one key with the same N become one tiered entry. Two rows with
// one key that are not exactly that pair are not the known form: both are
// dropped. It returns how many rows were dropped.
func joinPriceRows(rows []priceRow) (entries []PriceEntry, dropped int) {
	byKey := map[string][]priceRow{}
	var order []string
	for _, r := range rows {
		if _, seen := byKey[r.key]; !seen {
			order = append(order, r.key)
		}
		byKey[r.key] = append(byKey[r.key], r)
	}
	for _, k := range order {
		g := byKey[k]
		switch {
		case len(g) == 1 && g[0].tier == "":
			e := g[0]
			entries = append(entries, PriceEntry{Key: k, Input: e.input, Output: e.output, CacheRead: e.cacheRead})
		case len(g) == 2 && g[0].tier == "up to" && g[1].tier == "over" && g[0].tierAt == g[1].tierAt:
			lo, hi := g[0], g[1]
			entries = append(entries, PriceEntry{
				Key: k, Input: lo.input, Output: lo.output, CacheRead: lo.cacheRead,
				TierAbove: lo.tierAt, TierInput: hi.input, TierOutput: hi.output, TierCacheRead: hi.cacheRead,
			})
		default:
			dropped += len(g)
		}
	}
	return entries, dropped
}

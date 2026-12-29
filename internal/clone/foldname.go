package clone

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Two names can be one file. A disk that ignores letter case (macOS by default,
// ext4 with case folding) folds more than letters one by one: one character can
// fold to two letters, a letter and its accent are the same as one character or
// as two, and some characters are not compared at all (#477; the folding and the
// skipped characters are in Apple's published kernel source and, for ext4, in
// Linux' utf8 tables, where it was measured). Every rule here that holds back a
// file by its name therefore compares with foldEq or foldKey, on every system: a
// pair that is two files on this disk is only held back too often, and the repo
// may be checked out on another one.

// foldKey is the same for two names that some such disk treats as one: canonical
// decomposition with full case folding, less the characters a comparison skips.
// A slash and the signs of a path.Match pattern stay as they are, so a whole path
// or a pattern can be keyed too.
func foldKey(s string) string {
	if isASCII(s) {
		return strings.ToLower(s)
	}
	s = strings.Map(func(r rune) rune {
		if skippedInNames(r) {
			return -1
		}
		return r
	}, s)
	// Folding can leave a character that decomposes. For Cherokee, cases.Fold swaps
	// the two cases (measured, x/text v0.44.0); the last step picks one.
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cherokee, r) {
			return unicode.ToUpper(r)
		}
		return r
	}, norm.NFD.String(cases.Fold().String(norm.NFD.String(s))))
}

// FoldKey is foldKey, for a caller that asks whether two paths can be one
// folder.
func FoldKey(s string) string { return foldKey(s) }

// skippedInNames is a superset of Unicode's Default_Ignorable_Code_Point: format
// characters (zero width joiners, direction marks, soft hyphen, BOM) and variation
// selectors.
func skippedInNames(r rune) bool {
	return r >= 0x80 && unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// foldEq reports whether a and b can be one name.
func foldEq(a, b string) bool {
	return strings.EqualFold(a, b) || (!isASCII(a) || !isASCII(b)) && foldKey(a) == foldKey(b)
}

// foldComps is the path p as the keys of its components. Rules asked about every
// path of a range take it in this form (hostRules.fold keys it once for all of
// them) and hold their own paths so: a key costs far more than a comparison when a
// name is not plain ASCII.
func foldComps(p string) []string { return strings.Split(foldKey(p), "/") }

// foldedPaths is a list of paths, each as its foldComps.
type foldedPaths [][]string

func foldPaths(list []string) foldedPaths {
	f := make(foldedPaths, len(list))
	for i, p := range list {
		f[i] = foldComps(p)
	}
	return f
}

// touches reports whether the path of pc (its foldComps) is at, under or a parent
// of a path of the list.
func (f foldedPaths) touches(pc []string) bool {
	for _, tc := range f {
		if n := min(len(pc), len(tc)); slices.Equal(pc[:n], tc[:n]) {
			return true
		}
	}
	return false
}

// foldPrefix reports whether the path components pre are the first components
// of p (or all of them), each compared with foldEq.
func foldPrefix(pre, p []string) bool {
	if len(pre) > len(p) {
		return false
	}
	for i := range pre {
		if !foldEq(pre[i], p[i]) {
			return false
		}
	}
	return true
}

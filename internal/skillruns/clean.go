package skillruns

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/mask"
	"github.com/culiops/culibox/internal/secretshape"
)

// Clean makes a text fit to be in a record and keeps its first max characters.
// A text with a credential anywhere in it, also past the cut, is left out whole
// (leftOut). It is a net, not a promise: the rest goes through mask.Display.
func Clean(s string, max int) (text string, leftOut bool) {
	s, leftOut = tidy(s)
	n := 0
	for i := range s {
		if n == max {
			return s[:i], leftOut
		}
		n++
	}
	return s, leftOut
}

// cleanTail is Clean, keeping the last max characters.
func cleanTail(s string, max int) (text string, leftOut bool) {
	s, leftOut = tidy(s)
	skip := utf8.RuneCountInString(s) - max
	for i := range s {
		if skip <= 0 {
			return s[i:], leftOut
		}
		skip--
	}
	return "", leftOut
}

// tidy is Clean without the cut. The credential is looked for in the text as it
// came, without the characters that cannot be seen (which can split one) and
// with its lines joined (a wrapped token, a value under its name).
func tidy(s string) (string, bool) {
	s = strings.ToValidUTF8(s, "")
	seen := strings.Map(func(r rune) rune {
		if unseen(r) {
			return -1
		}
		return r
	}, s)
	if hasCredential(s) || hasCredential(seen) || hasCredential(strings.ReplaceAll(seen, "\n", "")) {
		return "", true
	}
	return strings.TrimSpace(mask.Display(seen)), false
}

// unseen reports a character that draws nothing or changes the direction of
// what follows it. A new line and a tab are part of the words.
func unseen(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	return unicode.IsControl(r) ||
		unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// tokenTail is what follows the word token when a value is given to it, as in
// secretshape's rule for the other names of a credential.
var tokenTail = regexp.MustCompile(`^["']?[ \t]*[:=][ \t]*["']?[^\s"']`)

// hasCredential is secretshape.Find, and "token: value", which a person writes
// more often than a program's name for it.
func hasCredential(s string) bool {
	if _, ok := secretshape.Find([]byte(s)); ok {
		return true
	}
	// Looked for by hand: a regexp that ignores case reads every byte slowly.
	rest := strings.ToLower(s)
	for {
		i := strings.Index(rest, "token")
		if i < 0 {
			return false
		}
		rest = rest[i+len("token"):]
		if tokenTail.MatchString(rest) {
			return true
		}
	}
}

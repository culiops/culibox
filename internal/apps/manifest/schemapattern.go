package manifest

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// The agent CLI compiles a pattern as JavaScript (new RegExp(p, "u")) and the
// engine's own output check (D6) compiles it as Go RE2. The two read many
// spellings differently ((?i), \pL, \z, [[:alpha:]], a lone ] or {, ...), so
// Validate accepts only the grammar below, which both read the same way. The Go
// compile still runs afterwards and refuses what RE2 does not take (lookahead,
// \cA, \u0041), so a pattern must pass both.
//
// Outside a class: a character that is not a syntax character is a literal;
// ^ $ . | are themselves; ( is followed by ?: or by anything but ?; a
// quantifier is * + ? {n} {n,} {n,m}, optionally followed by ?; an escape is a
// backslash before one of ^ $ \ . * + ? ( ) [ ] { } | /, or d D w W s S b B n r
// t f v, or xHH, or p{Xx} / P{Xx}. A class is [ ... ] with an optional leading
// ^, literal members other than \ ] [, and escapes like the above except b B
// and plus a backslash before - . A lone ), the order of quantifiers and
// ranges are left to the Go compile, which refuses them as JavaScript does.
//
// Also refused: a quantifier right after ^ $ \b \B (JavaScript refuses "nothing
// to repeat", Go takes it; inferred from the language rules, not measured on the
// CLI), and a class that opens with ] (empty in JavaScript, a literal ] in Go).

const patternFix = `use only literal characters, . ^ $ | ( ) (?: ) [ ] classes, * + ? {n} {n,} {n,m} (optionally followed by ?), and the escapes \d \D \w \W \s \S \b \B \n \r \t \f \v \xHH \p{Xx} and a backslash before one of ^ $ \ . * + ? ( ) [ ] { } | /`

// patternWords is the refusal for a pattern at JSON pointer at, naming the
// first piece frag the two engines read differently.
func patternWords(at, frag string) string {
	return fmt.Sprintf("pattern at %s uses %s which the agent (JavaScript) and the engine (Go) read differently: %s", at, quoteFrag(frag), patternFix)
}

func quoteFrag(s string) string {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return strconv.Quote(s)
		}
	}
	return `"` + s + `"`
}

const (
	escPunct      = `^$\.*+?()[]{}|/`
	escClassExtra = `-`
	escLetters    = "dDwWsSbBnrtfv"
	escClassLett  = "dDwWsSnrtfv"
)

// patternProblem returns the first piece of p outside the shared grammar.
func patternProblem(p string) (frag string, bad bool) {
	r := []rune(p)
	piece := func(i, n int) string { return string(r[i:min(i+n, len(r))]) }
	assertAt := -1 // where the previous token began when it was ^ $ \b \B, else -1
	i := 0
	for i < len(r) {
		c := r[i]
		switch c {
		case '\\':
			n, ok := escapeEnd(r, i, false)
			if !ok {
				return piece(i, 3), true
			}
			if e := r[i+1]; e == 'b' || e == 'B' {
				assertAt = i
			} else {
				assertAt = -1
			}
			i = n
		case '[':
			n, bad := classEnd(r, i)
			if bad != "" {
				return bad, true
			}
			assertAt = -1
			i = n
		case '(':
			if i+1 < len(r) && r[i+1] == '?' {
				if i+2 < len(r) && r[i+2] == ':' {
					i += 3
					assertAt = -1
					continue
				}
				return piece(i, 3), true
			}
			assertAt = -1
			i++
		case '^', '$':
			assertAt = i
			i++
		case '*', '+', '?', '{':
			n, ok := quantifierEnd(r, i)
			if !ok {
				return piece(i, 1), true
			}
			if assertAt >= 0 {
				return string(r[assertAt : i+1]), true
			}
			i = n
		case ']', '}':
			return piece(i, 1), true
		default: // . | ) and every literal
			assertAt = -1
			i++
		}
	}
	return "", false
}

// quantifierEnd returns the index after the quantifier that starts at r[i] and
// its optional lazy ?.
func quantifierEnd(r []rune, i int) (int, bool) {
	j := i + 1
	if r[i] == '{' {
		d := j
		for j < len(r) && isDigit(r[j]) {
			j++
		}
		if j == d {
			return 0, false
		}
		if j < len(r) && r[j] == ',' {
			j++
			for j < len(r) && isDigit(r[j]) {
				j++
			}
		}
		if j >= len(r) || r[j] != '}' {
			return 0, false
		}
		j++
	}
	if j < len(r) && r[j] == '?' {
		j++
	}
	return j, true
}

func isDigit(c rune) bool { return c >= '0' && c <= '9' }

func isHex(c rune) bool {
	return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isASCIILetter(c rune) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

// escapeEnd returns the index after the escape that starts at r[i] (a
// backslash), or false when the escape is outside the grammar.
func escapeEnd(r []rune, i int, inClass bool) (int, bool) {
	if i+1 >= len(r) {
		return 0, false
	}
	e := r[i+1]
	letters := escLetters
	punct := escPunct
	if inClass {
		letters, punct = escClassLett, escPunct+escClassExtra
	}
	switch {
	case strings.ContainsRune(punct, e), strings.ContainsRune(letters, e):
		return i + 2, true
	case e == 'x':
		if i+3 < len(r) && isHex(r[i+2]) && isHex(r[i+3]) {
			return i + 4, true
		}
	case e == 'p' || e == 'P':
		if i+2 < len(r) && r[i+2] == '{' {
			j := i + 3
			for j < len(r) && isASCIILetter(r[j]) {
				j++
			}
			if n := j - (i + 3); (n == 1 || n == 2) && j < len(r) && r[j] == '}' {
				return j + 1, true
			}
		}
	}
	return 0, false
}

// classEnd returns the index after the class that starts at r[i] (a [), or the
// piece that is outside the grammar.
func classEnd(r []rune, i int) (int, string) {
	piece := func(from, n int) string { return string(r[from:min(from+n, len(r))]) }
	j := i + 1
	if j < len(r) && r[j] == '^' {
		j++
	}
	start := j
	for j < len(r) {
		switch r[j] {
		case ']':
			if j == start {
				return 0, piece(i, j+1-i) // an empty class
			}
			return j + 1, ""
		case '[':
			return 0, piece(j, 2)
		case '\\':
			n, ok := escapeEnd(r, j, true)
			if !ok {
				return 0, piece(j, 3)
			}
			j = n
		default:
			j++
		}
	}
	return 0, piece(i, 12) // never closed
}

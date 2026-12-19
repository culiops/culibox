package manifest

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// The agent CLI compiles a pattern as JavaScript (new RegExp(p, "u")) and the
// engine's own output check (D6) as Go RE2. The two read many spellings
// differently ((?i), \pL, \z, [[:alpha:]], a lone ] or {, ...), so Validate
// accepts only the grammar below, which both read the same way, and the engine
// compiles it through translatePattern, which makes the three tokens Go reads
// differently (., \s, \S) match what JavaScript matches. The Go compile still
// runs afterwards and refuses what RE2 does not take (lookahead, \cA, \u0041),
// so a pattern must pass both.
//
// Outside a class: a character that is not a syntax character is a literal;
// ^ $ . | are themselves; ( is followed by ?: or by anything but ?; a
// quantifier is * + ? {n} {n,} {n,m}, optionally followed by ?; an escape is a
// backslash before one of ^ $ \ . * + ? ( ) [ ] { } | /, or d D w W s S b B n r
// t f v, or xHH, or p{Xx} / P{Xx} with one of the General_Category names below.
// A class is [ ... ] with an optional leading ^, literal members other than
// \ ] [, and escapes like the above except b B and with a backslash before -
// too; \S is refused inside a class; a class escape (\d \D \w \W \s \S \p \P)
// is not the end of a range. A lone ), the order of quantifiers and of range
// ends are left to the Go compile, which refuses them as JavaScript does.
//
// Also refused: a quantifier right after ^ $ \b \B (JavaScript says "nothing to
// repeat", Go takes it; measured by the controller on the CLI and with node on
// 2026-12-19), and a class that opens with ] (empty in JavaScript, a literal ]
// in Go).
//
// Measured with node (u flag) and Go on 2026-12-19: every name in
// generalCategories is accepted by both for \p and \P (LC and Cn are too, and
// are left out on purpose); \p{Yi}, \p{l}, \p{lu} and \p{Greek} are refused by
// JavaScript and taken by Go, as is any case variant.

const patternFix = `use only literal characters, . ^ $ | ( ) (?: ) [ ] classes, * + ? {n} {n,} {n,m} (optionally followed by ?), and the escapes \d \D \w \W \s \S \b \B \n \r \t \f \v \xHH \p{Xx} and a backslash before one of ^ $ \ . * + ? ( ) [ ] { } | /`

// generalCategories are the \p{..} / \P{..} names accepted, case-sensitive.
const generalCategories = "L Lu Ll Lt Lm Lo M Mn Mc Me N Nd Nl No P Pc Pd Ps Pe Pi Pf Po S Sm Sc Sk So Z Zs Zl Zp C Cc Cf Co Cs"

const (
	rangeFix    = `put the - first or last in the class, or escape it as \-`
	classSFix   = `\S inside a [...] class is read differently; use a negated class instead`
	categoryFix = `only these General_Category names are read the same way, and they are case-sensitive: ` + generalCategories
)

// The JavaScript whitespace set (what \s matches in u mode), measured with node
// over 0..0x10FFFF, as the members of a Go class; and the Go spelling of the
// three tokens Go reads differently.
const (
	jsSpaceMembers = `\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`
	jsSpaceClass   = `[` + jsSpaceMembers + `]`
	jsNotSpace     = `[^` + jsSpaceMembers + `]`
	jsDot          = `[^\n\r\x{2028}\x{2029}]`
)

var categories = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range strings.Fields(generalCategories) {
		m[n] = true
	}
	return m
}()

// patternIssue is the first piece of a pattern outside the shared grammar, and
// the fix to name (patternFix unless set).
type patternIssue struct {
	frag, fix string
}

// words is the refusal for a pattern at JSON pointer at.
func (i *patternIssue) words(at string) string {
	fix := i.fix
	if fix == "" {
		fix = patternFix
	}
	return fmt.Sprintf("pattern at %s uses %s which the agent (JavaScript) and the engine (Go) read differently: %s", at, quoteFrag(i.frag), fix)
}

func quoteFrag(s string) string {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return strconv.Quote(s)
		}
	}
	return `"` + s + `"`
}

// jsRegexpEngine is the regexp engine of CompileSchema: it reads a pattern the
// way translatePattern says and compiles the Go form.
func jsRegexpEngine(s string) (jsonschema.Regexp, error) {
	g, iss := translatePattern(s)
	if iss != nil {
		return nil, errors.New(iss.words("this position"))
	}
	return regexp.Compile(g)
}

const (
	escPunct     = `^$\.*+?()[]{}|/`
	escLetters   = "dDwWsSbBnrtfv"
	escClassLett = "dDwWsSnrtfv"
)

func isDigit(c rune) bool { return c >= '0' && c <= '9' }

func isHex(c rune) bool {
	return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// translatePattern checks p against the grammar and returns the Go pattern that
// matches what JavaScript matches for it: ., \s and \S rewritten, every other
// token copied as it is. It returns the first issue instead when p is outside
// the grammar.
func translatePattern(p string) (string, *patternIssue) {
	r := []rune(p)
	piece := func(i, n int) string { return string(r[i:min(i+n, len(r))]) }
	var out strings.Builder
	assertAt := -1 // where the previous token began when it was ^ $ \b \B, else -1
	i := 0
	for i < len(r) {
		switch c := r[i]; c {
		case '\\':
			n, iss := escapeEnd(r, i, false)
			if iss != nil {
				return "", iss
			}
			e := r[i+1]
			switch e {
			case 's':
				out.WriteString(jsSpaceClass)
			case 'S':
				out.WriteString(jsNotSpace)
			default:
				out.WriteString(string(r[i:n]))
			}
			if e == 'b' || e == 'B' {
				assertAt = i
			} else {
				assertAt = -1
			}
			i = n
		case '[':
			n, body, iss := classEnd(r, i)
			if iss != nil {
				return "", iss
			}
			out.WriteString(body)
			assertAt = -1
			i = n
		case '(':
			if i+1 < len(r) && r[i+1] == '?' {
				if i+2 < len(r) && r[i+2] == ':' {
					out.WriteString("(?:")
					i += 3
					assertAt = -1
					continue
				}
				return "", &patternIssue{frag: piece(i, 3)}
			}
			out.WriteRune(c)
			assertAt = -1
			i++
		case '^', '$':
			out.WriteRune(c)
			assertAt = i
			i++
		case '*', '+', '?', '{':
			n, ok := quantifierEnd(r, i)
			if !ok {
				return "", &patternIssue{frag: piece(i, 1)}
			}
			if assertAt >= 0 {
				return "", &patternIssue{frag: string(r[assertAt : i+1])}
			}
			out.WriteString(string(r[i:n]))
			i = n
		case '.':
			out.WriteString(jsDot)
			assertAt = -1
			i++
		case ']', '}':
			return "", &patternIssue{frag: piece(i, 1)}
		default: // | ) and every literal
			out.WriteRune(c)
			assertAt = -1
			i++
		}
	}
	return out.String(), nil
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

// escapeEnd returns the index after the escape that starts at r[i] (a
// backslash), or the issue when the escape is outside the grammar.
func escapeEnd(r []rune, i int, inClass bool) (int, *patternIssue) {
	piece := func(n int) string { return string(r[i:min(i+n, len(r))]) }
	if i+1 >= len(r) {
		return 0, &patternIssue{frag: `\`}
	}
	e := r[i+1]
	letters, punct := escLetters, escPunct
	if inClass {
		letters, punct = escClassLett, escPunct+"-"
	}
	switch {
	case strings.ContainsRune(punct, e), strings.ContainsRune(letters, e):
		return i + 2, nil
	case e == 'x':
		if i+3 < len(r) && isHex(r[i+2]) && isHex(r[i+3]) {
			return i + 4, nil
		}
		return 0, &patternIssue{frag: piece(3)}
	case e == 'p' || e == 'P':
		if i+2 < len(r) && r[i+2] == '{' {
			j := i + 3
			for j < len(r) && r[j] != '}' && j-(i+3) < 40 {
				j++
			}
			if j < len(r) && r[j] == '}' {
				if categories[string(r[i+3:j])] {
					return j + 1, nil
				}
				return 0, &patternIssue{frag: string(r[i : j+1]), fix: categoryFix}
			}
		}
		return 0, &patternIssue{frag: piece(3)}
	}
	return 0, &patternIssue{frag: piece(2)}
}

// isClassEscape: \d \D \w \W \s \S \p{..} \P{..}.
func isClassEscape(r []rune, i int) bool {
	if r[i] != '\\' || i+1 >= len(r) {
		return false
	}
	return strings.ContainsRune("dDwWsSpP", r[i+1])
}

// classEnd returns the index after the class that starts at r[i] (a [), and
// the Go class that matches what JavaScript matches, or the issue.
func classEnd(r []rune, i int) (int, string, *patternIssue) {
	piece := func(from, to int) string { return string(r[from:min(to, len(r))]) }
	var out strings.Builder
	out.WriteByte('[')
	j := i + 1
	if j < len(r) && r[j] == '^' {
		out.WriteByte('^')
		j++
	}
	start := j
	// atom reads one member at r[j]: its Go text and where it ends.
	atom := func(j int) (string, int, *patternIssue) {
		switch r[j] {
		case '[':
			return "", 0, &patternIssue{frag: piece(j, j+2)}
		case '\\':
			n, iss := escapeEnd(r, j, true)
			if iss != nil {
				return "", 0, iss
			}
			switch r[j+1] {
			case 's':
				return jsSpaceMembers, n, nil
			case 'S':
				return "", 0, &patternIssue{frag: `\S`, fix: classSFix}
			}
			return string(r[j:n]), n, nil
		}
		return string(r[j]), j + 1, nil
	}
	for j < len(r) {
		if r[j] == ']' {
			if j == start {
				return 0, "", &patternIssue{frag: piece(i, j+1)} // an empty class
			}
			out.WriteByte(']')
			return j + 1, out.String(), nil
		}
		from := j
		a, n, iss := atom(j)
		if iss != nil {
			return 0, "", iss
		}
		j = n
		if j+1 < len(r) && r[j] == '-' && r[j+1] != ']' { // a range: atom - atom
			b, m, iss := atom(j + 1)
			if iss != nil {
				return 0, "", iss
			}
			if isClassEscape(r, from) || isClassEscape(r, j+1) {
				return 0, "", &patternIssue{frag: piece(from, m), fix: rangeFix}
			}
			out.WriteString(a + "-" + b)
			j = m
			continue
		}
		out.WriteString(a)
	}
	return 0, "", &patternIssue{frag: piece(i, i+12)} // never closed
}

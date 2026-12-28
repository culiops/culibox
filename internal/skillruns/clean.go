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
			s = s[:i]
			break
		}
		n++
	}
	// A copy: a part of a string holds all of it in memory.
	return strings.Clone(s), leftOut
}

// cleanTail is Clean, keeping the last max characters.
func cleanTail(s string, max int) (text string, leftOut bool) {
	s, leftOut = tidy(s)
	if skip := utf8.RuneCountInString(s) - max; skip > 0 {
		for i := range s {
			if skip == 0 {
				// An emoji's mark is nothing without the emoji.
				s = strings.TrimLeft(s[i:], "\ufe0e\ufe0f")
				break
			}
			skip--
		}
		if skip > 0 { // max < 0 keeps nothing
			s = ""
		}
	}
	return strings.Clone(s), leftOut
}

// tidy is Clean without the cut.
func tidy(s string) (string, bool) {
	s = strings.ToValidUTF8(s, "")
	seen := visible(s)
	if credentialIn(s, seen) {
		return "", true
	}
	return strings.TrimSpace(mask.Display(seen)), false
}

// safeText reports whether s can be kept as it is: all of it can be seen, and
// there is no credential in it to leave out or to mask.
func safeText(s string) bool {
	return visible(s) == s && !credential(s) && mask.Display(s) == s
}

func credential(s string) bool { return credentialIn(s, visible(s)) }

// credentialIn looks for a credential in s as it came, in seen (s without what
// cannot be seen, which can split one) and with the lines of seen joined (a
// wrapped token, a value under its name).
func credentialIn(s, seen string) bool {
	s, seen = unplaced(s), unplaced(seen) // before lines are joined: a next line is not part of a value
	if hasCredential(s) || seen != s && hasCredential(seen) {
		return true
	}
	if !strings.Contains(seen, "\n") {
		return false
	}
	var joined strings.Builder
	for line := range strings.SplitSeq(seen, "\n") {
		joined.WriteString(strings.Trim(line, " \t")) // a wrapped line may be indented
	}
	return hasCredential(joined.String())
}

// placeholderAt is a separator with a value behind it that only stands for one:
// $VAR, ${VAR}, <x>, {{x}}, ..., *** or xxx, and nothing more. A variable's name
// is all capitals or none, as they are written: $Pa55 is taken for a password.
var placeholderAt = regexp.MustCompile("^[:=][ \t\r\n*_\"'`]*(?:(?i:bearer|basic|token|apikey)[ \t]+[*_\"'`]*)?" +
	`(?:\$(?:[A-Z_][A-Z0-9_]*|[a-z_][a-z0-9_]*)|\$\{(?:[A-Z_][A-Z0-9_]*|[a-z_][a-z0-9_]*)\}|<[A-Za-z][A-Za-z0-9 _.-]{0,39}>|` +
	`\{\{[ A-Za-z0-9_.-]{1,60}\}\}|\.{3,}|…|\*{3,}|[xX]{3,})` +
	"[*_\"'`]*(?:$|[\\s,;)\\]}@|\\\\]|\\.(?:\\s|$))")

// unplaced is s without the separators that give a placeholder, so that no
// rule reads one as a value given to a name.
func unplaced(s string) string {
	if !strings.ContainsAny(s, "$<{*…") && !strings.Contains(s, "...") && !strings.Contains(s, "xxx") && !strings.Contains(s, "XXX") {
		return s
	}
	var out []byte
	for i := 0; i < len(s); i++ {
		if (s[i] == ':' || s[i] == '=') && placeholderAt.MatchString(s[i:]) {
			if out == nil {
				out = []byte(s)
			}
			out[i] = ' '
		}
	}
	if out == nil {
		return s
	}
	return string(out)
}

// visible is s without what cannot be seen. The mark that makes an emoji of a
// pictograph stays right after one.
func visible(s string) string {
	var prev rune
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\ufe0e' || r == '\ufe0f':
			if !unicode.Is(unicode.So, prev) {
				return -1
			}
		case unseen(r):
			return -1
		}
		prev = r
		return r
	}, s)
}

// unseen reports a character that draws nothing or changes the direction of
// what follows it. A new line and a tab are part of the words.
func unseen(r rune) bool {
	if r >= ' ' && r < 0x7f || r == '\n' || r == '\t' { // most of any text
		return false
	}
	return r == '\u2800' || unicode.IsControl(r) || // U+2800: the empty Braille pattern
		unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// What follows the name of a credential when a value is given to it. Marks of
// Markdown or code may stand around the name and the value.
var (
	givenTail = regexp.MustCompile("^[*_\"'`]*[ \t]*[:=][ \t*_\"'`]*[^\\s*_\"'`]")
	// "the secret: ask first" is a sentence, secret=... is not.
	setTail    = regexp.MustCompile("^[*_\"'`]*[ \t]*=[ \t*_\"'`]*[^\\s*_\"'`=]")
	headerTail = regexp.MustCompile("^[*_\"'`]*[ \t]*:[ \t*_\"'`]*(?:bearer|basic|token|apikey)[ \t]+[^\\s*_\"'`]")
	// A name and a password before the host of an address.
	loginTail = regexp.MustCompile("^[^\\s/?#@:\"'<>]*:[^\\s/?#@\"'<>]+@")
)

// credentialMarks are looked for in lower case, each with what has to follow.
var credentialMarks = []struct {
	name string
	tail *regexp.Regexp
}{
	{"token", givenTail},
	{"password", givenTail},
	{"passwd", givenTail},
	{"api_key", givenTail},
	{"apikey", givenTail},
	{"access_key", givenTail},
	{"accesskey", givenTail},
	{"secret", setTail},
	{"authorization", headerTail},
	{"://", loginTail},
}

// hasCredential is secretshape.Find, and the forms a person or a page writes
// more often than a program does.
func hasCredential(s string) bool {
	if _, ok := secretshape.Find([]byte(s)); ok {
		return true
	}
	// Looked for by hand: a regexp that ignores case reads every byte slowly.
	low := strings.ToLower(s)
	for _, m := range credentialMarks {
		for rest := low; ; {
			i := strings.Index(rest, m.name)
			if i < 0 {
				break
			}
			rest = rest[i+len(m.name):]
			if m.tail.MatchString(rest) {
				return true
			}
		}
	}
	return false
}

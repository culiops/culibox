package skillruns

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/hidden"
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

// safeReadText is safeText for a skill text, which is only read: it may also hold
// a keycap or a joined emoji (hidden.Unjoined). Words that become an edit may not.
func safeReadText(s string) bool { return safeText(hidden.Unjoined(s)) }

func credential(s string) bool { return credentialIn(s, visible(s)) }

// credentialIn looks for a credential in s as it came, in seen (s without what
// cannot be seen, which can split one) and with the lines of seen joined (a
// wrapped token, a value under its name).
func credentialIn(s, seen string) bool {
	// Before lines are joined: a next line is not part of a variable's name.
	if plain := unvaried(s); seen == s {
		s, seen = plain, plain
	} else {
		s, seen = plain, unvaried(seen)
	}
	if hasCredential(s) || seen != s && hasCredential(seen) {
		return true
	}
	if !strings.Contains(seen, "\n") {
		return false
	}
	var joined strings.Builder
	var starts []int
	for line := range strings.SplitSeq(seen, "\n") {
		starts = append(starts, joined.Len())
		joined.WriteString(strings.Trim(line, " \t")) // a wrapped line may be indented
	}
	all := joined.String()
	if hasCredential(all) {
		return true
	}
	// A wrapped token that began a line now stands right behind the last word of
	// the line before, where no token is looked for. A list with one sk-SK or
	// sk-learn a line reads the same way: behind sk- alone a key is told from such
	// a list by the digit in it.
	b := []byte(all)
	return slices.ContainsFunc(starts, func(at int) bool {
		token := secretshape.TokenAt(b[at:])
		return closeTokenAt(all[at:]) ||
			token != nil && (!bytes.HasPrefix(token, []byte("sk-")) || bytes.ContainsAny(token, "0123456789"))
	})
}

// The one value that is no credential is the name of a variable in capitals,
// $NAME or ${NAME}, as a whole: quotes or backticks may stand around it, and it
// ends there (variableEnds). What only looks like it stands for a value (<x>,
// ***, $name) can be a password all the same.
const (
	variable   = `\$(?:[A-Z_][A-Z0-9_]*|\{[A-Z_][A-Z0-9_]*\})`
	quoteMarks = "\"'`"
	// closingMarks close or part things; at most maxClosing of them may stand
	// behind a variable, its own closing quote counted.
	closingMarks = quoteMarks + ")]},;"
	maxClosing   = 8
	spaces       = " \t\r\n\f"
)

// variableAt is a separator behind a credential's name, and the variable it
// gives; what follows is for variableEnds.
var variableAt = regexp.MustCompile("^[:=][ \t]*" +
	"(?:[\"'`]?(?i:bearer|basic|token|apikey)[ \t]+)?" +
	"(?:\"" + variable + "\"|'" + variable + "'|`" + variable + "`|" + variable + ")")

// variableEnds reports that nothing more of a value stands in rest, what
// follows a variable and its own quote, when it had one: a run of closing
// marks, then white space, a \ at a line's end, or the end.
func variableEnds(rest string, quoted bool) bool {
	run := 0
	if quoted {
		run = 1
	}
	i := 0
	for i < len(rest) && run <= maxClosing && strings.IndexByte(closingMarks, rest[i]) >= 0 {
		i, run = i+1, run+1
	}
	if run > maxClosing {
		return false
	}
	rest = rest[i:]
	if after, ok := strings.CutPrefix(rest, `\`); ok {
		return after == "" || strings.HasPrefix(after, "\n") || strings.HasPrefix(after, "\r\n")
	}
	return rest == "" || strings.IndexByte(spaces, rest[0]) >= 0
}

// unvaried is s with the separator of every name that is given only a variable
// turned into a full stop, so that no rule reads the variable as a value. It
// looks only where a credential's name stands: a text of a box's choosing must
// not cost more than finding the names in it.
func unvaried(s string) string {
	if !strings.Contains(s, "$") {
		return s
	}
	low := []byte(s) // the same length, so that offsets hold in s
	for i, c := range low {
		if 'A' <= c && c <= 'Z' {
			low[i] = c + 'a' - 'A'
		}
	}
	var out []byte
	for _, name := range givenNames {
		for from := 0; ; {
			i := bytes.Index(low[from:], []byte(name))
			if i < 0 {
				break
			}
			from += i + len(name)
			sep := from // the marks of Markdown or code may stand before it
			for sep < len(s) && strings.IndexByte("*_\"'` \t", s[sep]) >= 0 {
				sep++
			}
			if sep == len(s) || s[sep] != ':' && s[sep] != '=' {
				continue
			}
			at := variableAt.FindStringIndex(s[sep:])
			if at == nil || !variableEnds(s[sep+at[1]:], strings.IndexByte(quoteMarks, s[sep+at[1]-1]) >= 0) {
				continue
			}
			if out == nil {
				out = []byte(s)
			}
			out[sep] = '.'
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
	headerTail = regexp.MustCompile("^[*_\"'`]*[ \t]*[:=][ \t*_\"'`]*(?:bearer|basic|token|apikey)[ \t]+[^\\s*_\"'`]")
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

// givenNames are the names a value can be given to with ":" or "=", in lower
// case. No variable stands for a part of an address.
var givenNames = func() []string {
	out := []string{"_pass"}
	for _, m := range credentialMarks {
		out = append(out, m.name)
	}
	for _, m := range closeMarks {
		out = append(out, m.name)
	}
	slices.Sort(out)
	return slices.DeleteFunc(slices.Compact(out), func(name string) bool { return name == "://" })
}()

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
	return hasCloseCredential(s)
}

// Package hidden finds the characters of a text that the person cannot see, for
// words a person approves by reading them and then gives to an agent or a shell:
// saved prompts, and the words a finding would change.
package hidden

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// In reports a character in s that the person cannot see, or that changes how
// the text around it reads: a control, format character (bidi, zero width, tag),
// line or paragraph separator, variation selector, blank filler or any other
// character that is drawn as nothing. The controls in except pass, and so does
// one U+FE0E or U+FE0F right after an emoji, which is part of it. This is what
// the Library's View marks (librarypage.js libpHidden), and a little more.
func In(s, except string) bool {
	emoji := false
	for _, r := range s {
		if r < utf8.RuneSelf {
			if (r < ' ' || r == 0x7f) && !strings.ContainsRune(except, r) {
				return true
			}
			emoji = false
			continue
		}
		if emoji && (r == 0xfe0e || r == 0xfe0f) {
			emoji = false
			continue
		}
		if r == 0x2800 || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp,
			unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return true
		}
		emoji = unicode.Is(pictographic, r)
	}
	return false
}

// Unjoined is s without what only makes one emoji of its neighbours: a joiner
// between two pictographs (either side's selector and skin tone may stand
// there), and the selector of a keycap on a digit. It is for judging a text that
// is only read. Words a person approves are held to In, which takes neither.
func Unjoined(s string) string {
	if !strings.ContainsRune(s, '\u200d') && !strings.ContainsRune(s, '\u20e3') {
		return s
	}
	var out strings.Builder
	var before, base rune // base: before, past a selector and a skin tone
	kept := 0             // s[:kept] is dealt with
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		next, _ := utf8.DecodeRuneInString(s[i+n:])
		if r == 0x200d && unicode.Is(pictographic, base) && unicode.Is(pictographic, next) ||
			r == 0xfe0f && '0' <= before && before <= '9' && next == 0x20e3 {
			out.WriteString(s[kept:i]) // by bytes: what is not UTF-8 stays as it is
			kept = i + n
		}
		if r != 0xfe0f && (r < 0x1f3fb || r > 0x1f3ff) {
			base = r
		}
		before, i = r, i+n
	}
	out.WriteString(s[kept:])
	return out.String()
}

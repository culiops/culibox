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

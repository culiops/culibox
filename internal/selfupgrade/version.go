// Package selfupgrade lets a release install of CuliBox replace itself with a
// newer release. This file holds the tag rules every other part relies on.
package selfupgrade

import (
	"regexp"
	"strings"
)

// tagRE is the only tag shape ever offered or installed: vMAJOR.MINOR.PATCH,
// no leading zeros, no suffix. A `git describe` string such as
// v0.61.0-3-gabc123-dirty is a dev build, not a release.
var tagRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// ValidTag reports whether s is a release tag. Go's $ (RE2, no m flag) matches
// only at the end of the text, so a trailing newline is refused by the regexp.
func ValidTag(s string) bool {
	return tagRE.MatchString(s)
}

// Newer reports whether latest is a later release than current. It is false
// unless both are valid tags, so a dev build or a stray name is never upgraded
// by a comparison.
func Newer(current, latest string) bool {
	if !ValidTag(current) || !ValidTag(latest) {
		return false
	}
	c := strings.Split(current[1:], ".")
	l := strings.Split(latest[1:], ".")
	for i := range c {
		if c[i] != l[i] {
			return numLess(c[i], l[i])
		}
	}
	return false
}

// numLess compares two canonical decimals (no leading zeros) without parsing
// them, so a huge component cannot overflow.
func numLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

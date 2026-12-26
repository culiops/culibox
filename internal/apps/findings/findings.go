// Package findings is the findings contract v1: an app writes findings into its
// report.json and CuliBox reads only this. Anything the contract refuses makes
// the whole list unreadable: there are never partial buttons.
package findings

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxBytes is the largest report.json that is read for its findings (4 MiB).
const MaxBytes = 4 << 20

const (
	maxReportFindings = 500
	maxFindingOptions = 4
	maxFindingTitle   = 200 // runes
	maxOptionLabel    = 24  // runes
)

var (
	findingIDRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	findingGroupRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	findingOptRe   = findingGroupRe
)

// Option is one button of a finding.
type Option struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Finding is one finding of a report.json.
type Finding struct {
	ID        string   `json:"id"`
	Group     string   `json:"group"`
	Title     string   `json:"title"`
	Collapsed bool     `json:"collapsed"`
	Options   []Option `json:"options"`
	// NeedsYou: only the person can move this one. Parse clears it on a
	// collapsed finding.
	NeedsYou bool `json:"needs_you"`
}

// ErrBad is a report.json whose findings cannot be taken.
var ErrBad = errors.New("the findings do not follow the contract")

// optionList is a finding's options as decoded: more than maxFindingOptions
// is refused while reading, so a hostile list is never held whole.
type optionList []Option

func (o *optionList) UnmarshalJSON(b []byte) error {
	*o = (*o)[:0] // a repeated key replaces the list, as json.Unmarshal's last key does
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return ErrBad
	}
	for dec.More() {
		if len(*o) == maxFindingOptions {
			return ErrBad
		}
		var x Option
		if err := dec.Decode(&x); err != nil {
			return ErrBad
		}
		*o = append(*o, x)
	}
	return nil
}

// streamFinding is Finding as decoded (options bounded as they are read).
type streamFinding struct {
	ID        string     `json:"id"`
	Group     string     `json:"group"`
	Title     string     `json:"title"`
	Collapsed bool       `json:"collapsed"`
	Options   optionList `json:"options"`
	NeedsYou  bool       `json:"needs_you"`
}

// Parse reads the findings of a report.json. No "findings" key is an empty
// list; a list that is not an array, or any entry the contract refuses, is
// ErrBad. Unknown keys are ignored. The document is read as a stream: the
// "findings" array is checked entry by entry, and the 501st entry is refused
// before it is decoded, so a hostile document costs what its first 500 entries
// do. Every "findings" key must hold a valid list
// (a second one does not rescue a bad first); anything after the closing
// brace is an error.
func Parse(r io.Reader) ([]Finding, error) {
	list, _, err := ParseListed(r)
	return list, err
}

// ParseListed is Parse that also says whether the document has a "findings"
// key, for a caller that must not take no list for an empty one.
func ParseListed(r io.Reader) (list []Finding, listed bool, err error) {
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false, ErrBad
	}
	out := []Finding{}
	for dec.More() {
		kt, err := dec.Token()
		key, ok := kt.(string)
		if err != nil || !ok {
			return nil, false, ErrBad
		}
		if !strings.EqualFold(key, "findings") {
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return nil, false, ErrBad
			}
			continue
		}
		next, err := decodeFindingsArray(dec)
		if err != nil {
			return nil, false, err
		}
		out, listed = next, true
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, false, ErrBad
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false, ErrBad
	}
	return out, listed, nil
}

// decodeFindingsArray reads the value of a "findings" key: an array of at most
// maxReportFindings valid, distinct findings.
func decodeFindingsArray(dec *json.Decoder) ([]Finding, error) {
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return nil, ErrBad
	}
	out := []Finding{}
	seen := map[string]bool{}
	for dec.More() {
		if len(out) == maxReportFindings {
			return nil, ErrBad // the 501st, not decoded
		}
		var sf streamFinding
		if dec.Decode(&sf) != nil {
			return nil, ErrBad
		}
		f := Finding{ID: sf.ID, Group: sf.Group, Title: sf.Title, Collapsed: sf.Collapsed, Options: sf.Options,
			NeedsYou: sf.NeedsYou && !sf.Collapsed}
		if !validFinding(f) || seen[f.ID] {
			return nil, ErrBad
		}
		seen[f.ID] = true
		out = append(out, f)
	}
	if t, err := dec.Token(); err != nil || t != json.Delim(']') {
		return nil, ErrBad
	}
	return out, nil
}

func validFinding(f Finding) bool {
	if !findingIDRe.MatchString(f.ID) || !findingGroupRe.MatchString(f.Group) || !plainText(f.Title, maxFindingTitle) ||
		len(f.Options) < 1 || len(f.Options) > maxFindingOptions {
		return false
	}
	ids := map[string]bool{}
	for _, o := range f.Options {
		if !findingOptRe.MatchString(o.ID) || ids[o.ID] || !plainText(o.Label, maxOptionLabel) {
			return false
		}
		ids[o.ID] = true
	}
	return true
}

// plainText: valid UTF-8, 1..max runes, with no control (Cc), format (Cf: zero-width, bidi, tag characters, the byte order mark) or
// line and paragraph separator (Zl, Zp) character, which could hide, reorder or break up what a title or a button says.
func plainText(s string, max int) bool {
	n := utf8.RuneCountInString(s)
	if !utf8.ValidString(s) || n < 1 || n > max {
		return false
	}
	for _, r := range s {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}

// OpenCount is the findings that are not set aside.
func OpenCount(list []Finding) int {
	n := 0
	for _, f := range list {
		if !f.Collapsed {
			n++
		}
	}
	return n
}

// NeedsYou is the ids of the findings that need the person.
func NeedsYou(list []Finding) []string {
	var out []string
	for _, f := range list {
		if f.NeedsYou {
			out = append(out, f.ID)
		}
	}
	return out
}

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

	"github.com/culiops/culibox/internal/hidden"
)

// MaxBytes is the largest report.json that is read for its findings (4 MiB).
const MaxBytes = 4 << 20

const (
	maxReportFindings = 500
	maxFindingOptions = 4
	maxFindingTitle   = 200 // runes
	maxOptionLabel    = 24  // runes

	maxEditChanges = 4
	maxEditLines   = 8
	maxEditTarget  = 80   // runes
	maxEditText    = 4000 // runes, of a change's old and of its new
	maxEditLine    = 200  // runes, of a line and of the warn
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
	// Edit is the exact words the finding would change; nil: it changes none.
	Edit *Edit `json:"edit,omitempty"`
}

// Edit is shown to the person, to copy. CuliBox writes it only with Apply, and only on the person's click.
type Edit struct {
	Target  string   `json:"target"`
	Changes []Change `json:"changes"`
	Lines   []string `json:"lines,omitempty"`
	// Warn stands above the Copy button and leads what it copies.
	Warn string `json:"warn,omitempty"`
	// Apply names the file the words are for; nil: they are only shown.
	Apply *Apply `json:"apply,omitempty"`
}

// Change replaces Old with New. An empty Old: New is an addition.
type Change struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// ErrBad is a report.json whose findings cannot be taken.
var ErrBad = errors.New("the findings do not follow the contract")

// decodeAtMost decodes the array b into list, emptied first: a repeated key replaces the list, as json.Unmarshal's last key does. More
// than max entries is refused while reading, so a hostile list is never held whole. Anything but an array is refused.
func decodeAtMost[T any](b []byte, list []T, max int) ([]T, error) {
	list = list[:0]
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return nil, ErrBad
	}
	for dec.More() {
		if len(list) == max {
			return nil, ErrBad
		}
		var x T
		if err := dec.Decode(&x); err != nil {
			return nil, ErrBad
		}
		list = append(list, x)
	}
	return list, nil
}

// optionList, changeList and lineList are the lists of a finding as decoded, each bounded by decodeAtMost.
type optionList []Option

func (o *optionList) UnmarshalJSON(b []byte) (err error) {
	*o, err = decodeAtMost(b, *o, maxFindingOptions)
	return err
}

type changeList []Change

func (c *changeList) UnmarshalJSON(b []byte) (err error) {
	*c, err = decodeAtMost(b, *c, maxEditChanges)
	return err
}

type lineList []string

func (l *lineList) UnmarshalJSON(b []byte) (err error) {
	*l, err = decodeAtMost(b, *l, maxEditLines)
	return err
}

// streamEdit is a finding's edit as decoded. A pointer field would take null for no edit at all; this takes nothing but an object.
type streamEdit struct{ edit *Edit }

func (e *streamEdit) UnmarshalJSON(b []byte) error {
	var x struct {
		Target  string      `json:"target"`
		Changes changeList  `json:"changes"`
		Lines   lineList    `json:"lines"`
		Warn    string      `json:"warn"`
		Apply   streamApply `json:"apply"`
	}
	if len(b) == 0 || b[0] != '{' || json.Unmarshal(b, &x) != nil {
		return ErrBad
	}
	e.edit = &Edit{Target: x.Target, Changes: x.Changes, Lines: x.Lines, Warn: x.Warn, Apply: x.Apply.apply}
	return nil
}

// streamFinding is Finding as decoded (its lists bounded as they are read).
type streamFinding struct {
	ID        string     `json:"id"`
	Group     string     `json:"group"`
	Title     string     `json:"title"`
	Collapsed bool       `json:"collapsed"`
	Options   optionList `json:"options"`
	NeedsYou  bool       `json:"needs_you"`
	Edit      streamEdit `json:"edit"`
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
			NeedsYou: sf.NeedsYou && !sf.Collapsed, Edit: sf.Edit.edit}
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
		len(f.Options) < 1 || len(f.Options) > maxFindingOptions || f.Edit != nil && !validEdit(f.Edit) {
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

// validEdit: the limits of an edit. Its words may be hostile, and the person pastes them to an agent: nothing in them may be hidden.
func validEdit(e *Edit) bool {
	if blank(e.Target) || !allSeen(e.Target, maxEditTarget, "") || len(e.Changes) < 1 {
		return false
	}
	if e.Warn != "" && blank(e.Warn) || !allSeen(e.Warn, maxEditLine, "") { // an empty warn is no warn
		return false
	}
	for _, c := range e.Changes {
		if blank(c.Old) && blank(c.New) || !allSeen(c.Old, maxEditText, "\n\t") || !allSeen(c.New, maxEditText, "\n\t") {
			return false
		}
	}
	for _, l := range e.Lines {
		if blank(l) || !allSeen(l, maxEditLine, "") {
			return false
		}
	}
	return e.Apply == nil || validApply(e.Apply, e.Changes)
}

// blank: nothing but white space.
func blank(s string) bool { return strings.TrimSpace(s) == "" }

// allSeen: valid UTF-8, at most max runes, and no character the person cannot see (hidden.In, stricter than plainText), but for the
// controls in except.
func allSeen(s string, max int, except string) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= max && !hidden.In(s, except)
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

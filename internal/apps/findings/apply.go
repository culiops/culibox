package findings

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/culiops/culibox/internal/bundle"
)

var applyBaseRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Apply names the file an edit's words are for, so that CuliBox can write them into it on the person's click. It names no
// place: CuliBox finds the file itself.
type Apply struct {
	Skill string `json:"skill"`
	// Whose says which skill of that name: "project" or "person". The digest alone could lead from the one to the other.
	Whose string `json:"whose"`
	// Base is the SHA-256 of the file's bytes as the app read it (skillruns.Skill.FileSHA).
	Base string `json:"base"`
}

// streamApply is an edit's apply as decoded: nothing but an object, as streamEdit.
type streamApply struct{ apply *Apply }

func (a *streamApply) UnmarshalJSON(b []byte) error {
	var x Apply
	if len(b) == 0 || b[0] != '{' || json.Unmarshal(b, &x) != nil {
		return ErrBad
	}
	a.apply = &x
	return nil
}

// validApply: the skill that is written is the target the page names (so it keeps the target's rule), and words that are
// written are written over old words, so every change has some.
func validApply(e *Edit) bool {
	a := e.Apply
	return a.Skill == e.Target && (a.Whose == "project" || a.Whose == "person") && applyBaseRe.MatchString(a.Base) &&
		!slices.ContainsFunc(e.Changes, func(c Change) bool { return blank(c.Old) })
}

// ErrDoesNotFit is words that cannot be put into the text they are for.
var ErrDoesNotFit = errors.New("the words do not fit this text")

// ApplyEdit is text, a whole SKILL.md byte for byte, with the changes made in its body; no byte outside the old words
// differs. ErrDoesNotFit unless every old words are there exactly once, after the header, apart from each other, and the
// result is another text with the same header that runs nothing while it loads. A text with a BOM or a CR is not taken:
// the words were shown without them. The rules are those of the app's check.py and, where they differ, stricter.
func ApplyEdit(text string, changes []Change) (string, error) {
	after, err := Splice(text, changes)
	if err != nil || !Writable(text) || !Writable(after) {
		return "", ErrDoesNotFit
	}
	return after, nil
}

// Splice is ApplyEdit without Writable, which is the long part on a long text: for one that asks Writable of text and of
// the result itself, or that knows both were.
func Splice(text string, changes []Change) (string, error) {
	start := bodyStart(text)
	if start < 0 {
		return "", ErrDoesNotFit
	}
	type span struct {
		at, end int
		words   string
	}
	spans := make([]span, 0, len(changes))
	for _, c := range changes {
		at := strings.Index(text, c.Old)
		// The whole text is searched, overlapping places too: words that are in the header as well do not fit.
		if strip(c.Old) == "" || at < start || strings.Contains(text[at+1:], c.Old) {
			return "", ErrDoesNotFit
		}
		// As the app's check.py: new words hold no mark that a command which runs while a skill loads begins with, wherever
		// it stands.
		if strings.Contains(c.New, "!`") || strings.Contains(c.New, "!$") {
			return "", ErrDoesNotFit
		}
		// Old words that are only there inside the new ones: the addition has been made already.
		if strings.Contains(c.New, c.Old) && !strings.Contains(strings.ReplaceAll(text, c.New, ""), c.Old) {
			return "", ErrDoesNotFit
		}
		spans = append(spans, span{at, at + len(c.Old), c.New})
	}
	slices.SortFunc(spans, func(a, b span) int { return a.at - b.at })
	var out strings.Builder
	done := 0
	for _, s := range spans {
		if s.at < done {
			return "", ErrDoesNotFit // over the one before
		}
		out.WriteString(text[done:s.at])
		out.WriteString(s.words)
		done = s.end
	}
	out.WriteString(text[done:])
	after := out.String()
	// No span starts before the body, so the header's bytes are kept; what is left is where an agent sees it end.
	if bodyStart(after) != start || after == text {
		return "", ErrDoesNotFit
	}
	return after, nil
}

// Writable reports that text has no BOM, no CR and nothing that runs while it loads. Both sides of an edit must: a reason
// code cannot tell whether a command that was there before is still the same one.
func Writable(text string) bool {
	return !strings.HasPrefix(text, "\ufeff") && !strings.Contains(text, "\r") && bundle.LoadCommand([]byte(text)) == ""
}

// minAddedWords is how many words put inside a line are looked for by themselves: fewer stand in any text.
const minAddedWords = 3

// WordsStand reports that what c put in stands in text, a later text of the same SKILL.md: its body is searched. false
// also where that cannot be told. The same rule as stands in the app's scripts/sk_text.py; testdata/words_in.json holds
// the cases both are held to.
//
//   - c puts no words in, only takes some out: its old words are not there. Asked first, as what is left of them stands
//     in them before anything was done.
//   - its new words are there whole.
//   - its new words hold the old ones: what was put beside them is there, each side by itself, when it is whole lines or at
//     least minAddedWords words.
func WordsStand(c Change, text string) bool { return WordsStandSince(c, "", text) }

// WordsStandSince is WordsStand for a caller that has own, the text as the write of c left it: words that stood there
// more than once must stand as often, as one of them cannot stand for another that was written over.
func WordsStandSince(c Change, own, text string) bool {
	body := text[max(bodyStart(text), 0):]
	if onlyTakesOut(c) {
		return !strings.Contains(body, c.Old)
	}
	before := own[max(bodyStart(own), 0):]
	stands := func(words string) bool { return strings.Count(body, words) >= max(1, strings.Count(before, words)) }
	if stands(c.New) {
		return true
	}
	// Where the old words are among the new ones: at the start, else at the end, else at the first place.
	at := strings.Index(c.New, c.Old)
	switch {
	case at < 0 || c.Old == "":
		return false
	case at > 0 && strings.HasSuffix(c.New, c.Old):
		at = len(c.New) - len(c.Old)
	}
	found := false
	for _, side := range [][2]int{{0, at}, {at + len(c.Old), len(c.New)}} {
		from, to := side[0], side[1]
		added := strip(c.New[from:to])
		if added == "" {
			continue // nothing, or the end of a line
		}
		// Whole lines: a line break parts them from the old words, on whichever side of it they are.
		lines := from > 0 && (c.New[from-1] == '\n' || c.New[from] == '\n') ||
			to < len(c.New) && (c.New[to-1] == '\n' || c.New[to] == '\n')
		if !lines && len(strings.FieldsFunc(added, space)) < minAddedWords || !stands(added) {
			return false
		}
		found = true
	}
	return found
}

// onlyTakesOut reports that the new words of c are a part of its old words, none at all with it, or its old words with
// one stretch left out.
func onlyTakesOut(c Change) bool {
	if len(c.New) >= len(c.Old) {
		return false
	}
	head := 0
	for head < min(len(c.Old), len(c.New)) && c.Old[head] == c.New[head] {
		head++
	}
	tail := 0
	for tail < min(len(c.Old), len(c.New))-head && c.Old[len(c.Old)-1-tail] == c.New[len(c.New)-1-tail] {
		tail++
	}
	return strings.Contains(c.Old, c.New) || head+tail == len(c.New)
}

// bodyStart is where the body of a SKILL.md begins, as the app's body_start reads it: 0 with no header, -1 for a header that
// never closes. A line of exactly --- closes it; one with spaces around counts only when there is no such line.
func bodyStart(text string) int {
	first, rest, _ := strings.Cut(text, "\n")
	if strip(first) != "---" {
		return 0
	}
	loose, at := -1, len(first)+1
	for line := range strings.SplitSeq(rest, "\n") {
		at += len(line) + 1
		if line == "---" {
			return min(at, len(text))
		}
		if loose < 0 && strip(line) == "---" {
			loose = min(at, len(text))
		}
	}
	return loose
}

// space is unicode.IsSpace with the four separators U+001C to U+001F, which Python takes for white space too.
func space(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f }

// strip is strings.TrimSpace by space.
func strip(s string) string { return strings.TrimFunc(s, space) }

package skillruns

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
)

// What an answer of a question dialog is: the agent's words that the person
// chose, or the person's own, typed in place of an option.

// The options of a question that are compared. Real ones are a few of some
// words.
const (
	maxOptions     = 16
	maxOptionBytes = 512
)

// claudeOffer is the options of a question.
type claudeOffer struct {
	labels []string // without the white space around them; none when they could not all be read
	reach  int      // how long an answer of all of them once is, at most
	multi  bool     // several can be chosen
}

// claudeDialog is what is read of the result of a question dialog.
type claudeDialog struct {
	answers json.RawMessage
	offers  map[string]claudeOffer // by the question
	noted   map[string]bool        // by the question: claudeNoted
	// other says that the result holds something that is not known here, such as
	// that nobody answered: the agent's program then writes the answers.
	other bool
}

// readClaudeDialog reads the result of a question dialog; ok is false when it
// is none.
func readClaudeDialog(raw json.RawMessage) (d claudeDialog, ok bool) {
	ok = claudeFields(raw, maxBlocks, func(key string, value json.RawMessage) bool {
		switch key {
		case "answers":
			d.answers = value
		case "questions":
			d.offers = claudeOffers(value)
		case "annotations":
			noted, ok := claudeNoted(value)
			d.noted, d.other = noted, d.other || !ok
		default:
			d.other = d.other || !claudeEmpty(value)
		}
		return true
	})
	return d, ok
}

// claudeOffers is the options of each question; nil when the questions cannot
// all be read.
func claudeOffers(raw json.RawMessage) map[string]claudeOffer {
	offers, unread := map[string]claudeOffer{}, map[string]bool{}
	ok := claudeParts(raw, maxAnswers, func(one json.RawMessage) bool {
		var q struct {
			Question    string          `json:"question"`
			MultiSelect bool            `json:"multiSelect"`
			Options     json.RawMessage `json:"options"`
		}
		bad := json.Unmarshal(one, &q) != nil
		offer := offers[q.Question] // two questions of the same words are one
		offer.multi = offer.multi || q.MultiSelect
		n := len(offer.labels)
		bad = bad || !claudeParts(q.Options, maxOptions, func(o json.RawMessage) bool {
			var option struct {
				Label string `json:"label"`
			}
			err := json.Unmarshal(o, &option)
			label := strings.TrimSpace(option.Label)
			offer.labels = append(offer.labels, label)
			offer.reach += len(option.Label) + len(", ")
			return err == nil && label != "" && len(option.Label) <= maxOptionBytes
		}) || len(offer.labels) == n
		unread[q.Question] = unread[q.Question] || bad
		if unread[q.Question] {
			offer.labels = nil
		}
		offers[q.Question] = offer
		return true
	})
	if !ok {
		return nil
	}
	return offers
}

// claudeParts hands on the parts of a list one at a time, so that a line of
// millions of empty ones does not cost many times its own size. It is false for
// anything but a list of at most limit parts that take all took.
func claudeParts(raw json.RawMessage, limit int, take func(json.RawMessage) bool) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return false
	}
	for n := 0; dec.More(); n++ {
		var part json.RawMessage
		if n == limit || dec.Decode(&part) != nil || !take(part) {
			return false
		}
	}
	return true
}

// claudeNoted is the questions that have a note which is not known here, such
// as that the person did not answer; ok is false when that cannot be told.
func claudeNoted(raw json.RawMessage) (noted map[string]bool, ok bool) {
	if claudeEmpty(raw) {
		return nil, true
	}
	noted = map[string]bool{}
	ok = claudeFields(raw, maxAnswers, func(question string, note json.RawMessage) bool {
		return claudeFields(note, maxAnswers, func(key string, value json.RawMessage) bool {
			if key != "preview" && key != "notes" && !claudeEmpty(value) {
				noted[question] = true
			}
			return true
		})
	})
	return noted, ok
}

// claudeFields is claudeParts for the fields of an object.
func claudeFields(raw json.RawMessage, limit int, take func(string, json.RawMessage) bool) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	for n := 0; dec.More(); n++ {
		key, err := dec.Token()
		name, ok := key.(string)
		var value json.RawMessage
		if n == limit || err != nil || !ok || dec.Decode(&value) != nil || !take(name, value) {
			return false
		}
	}
	return true
}

// claudeEmpty reports a value that says nothing.
func claudeEmpty(raw json.RawMessage) bool {
	return slices.Contains([]string{"", "null", "{}", "[]", `""`, "false"}, string(raw))
}

// claudePrefilled reports a call of a question dialog that brings answers with
// it: they are the agent's.
func claudePrefilled(input json.RawMessage) bool {
	var in struct {
		Answers json.RawMessage `json:"answers"`
	}
	return json.Unmarshal(input, &in) == nil && !claudeEmpty(in.Answers)
}

// split tells the options chosen in an answer from what the person typed; one
// of the two is "" when all of it is the other. What cannot be told is chosen:
// words of the agent's must never count as the person's.
func (d claudeDialog) split(question, answer string) (picked, typed string) {
	answer = strings.TrimSpace(answer)
	offer := d.offers[question]
	if d.other || d.noted[question] || len(offer.labels) == 0 || claudeNoAnswer(answer) {
		return answer, ""
	}
	answer = strings.TrimSpace(strings.TrimSuffix(answer, claudeImage))
	from := offer.chosen(answer)
	switch {
	case from == len(answer):
		return answer, ""
	case !offer.multi:
		return "", answer
	}
	// Options and the person's own words, in one answer.
	picked, typed = strings.TrimRight(answer[:from], ", \t\r\n"), answer[from:]
	var last []string
	for range offer.labels {
		for _, label := range offer.labels {
			rest, ok := strings.CutSuffix(strings.TrimSpace(typed), label)
			if rest = strings.TrimSpace(rest); ok && strings.HasSuffix(rest, ",") {
				typed, last = strings.TrimSuffix(rest, ","), append([]string{label}, last...)
				break
			}
		}
	}
	if picked != "" {
		last = append([]string{picked}, last...)
	}
	if typed = strings.TrimSpace(typed); claudeNoAnswer(typed) {
		typed = ""
	}
	return strings.Join(last, ", "), typed
}

// chosen is how far answer is options alone, one after another with a comma
// between them: its length when it is nothing else. An option can hold a comma,
// or begin like another, so every way to lay them out is tried, as far as all of
// them once could reach.
func (o claudeOffer) chosen(answer string) int {
	far, seen := 0, map[int]bool{0: true}
	for todo := []int{0}; len(todo) > 0; {
		at := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, label := range o.labels {
			rest, ok := strings.CutPrefix(answer[at:], label)
			if !ok {
				continue
			}
			if rest == "" {
				return len(answer)
			}
			// The white space around a label was cut off it, and is in the answer.
			if rest, ok = strings.CutPrefix(strings.TrimLeftFunc(rest, unicode.IsSpace), ","); !ok {
				continue
			}
			next := len(answer) - len(strings.TrimLeftFunc(rest, unicode.IsSpace))
			if next <= o.reach && !seen[next] {
				seen[next], far, todo = true, max(far, next), append(todo, next)
			}
		}
	}
	return far
}

// claudeImage is what Claude Code writes for an image pasted into an answer.
const claudeImage = "(Image attached)"

// claudeNoAnswer reports what Claude Code itself writes in place of an answer
// ("[No preference]", "[User dismissed …").
func claudeNoAnswer(answer string) bool {
	return strings.HasPrefix(answer, "[") || strings.HasPrefix(answer, "The user did not answer") ||
		answer == claudeImage || answer == "__other__"
}

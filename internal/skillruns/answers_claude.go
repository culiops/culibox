package skillruns

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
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
	labels []string // none when they could not all be read
	multi  bool     // several can be chosen
}

// claudeDialog is what is read of the result of a question dialog.
type claudeDialog struct {
	answers json.RawMessage
	offers  map[string]claudeOffer // by the question
	// other says that the result holds something that is not known here, such as
	// that nobody answered: the agent's program then writes the answers.
	other bool
}

// readClaudeDialog reads the result of a question dialog; ok is false when it
// is none.
func readClaudeDialog(raw json.RawMessage) (d claudeDialog, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return d, false
	}
	for dec.More() {
		key, err := dec.Token()
		var value json.RawMessage
		if err != nil || dec.Decode(&value) != nil {
			return d, false
		}
		switch key {
		case "answers":
			d.answers = value
		case "questions":
			d.offers = claudeOffers(value)
		case "annotations":
		default:
			d.other = d.other || !slices.Contains([]string{"null", "{}", "[]", `""`, "false"}, string(value))
		}
	}
	return d, true
}

func claudeOffers(raw json.RawMessage) map[string]claudeOffer {
	var questions []json.RawMessage
	if json.Unmarshal(raw, &questions) != nil || len(questions) > maxAnswers {
		return nil
	}
	offers, unread := map[string]claudeOffer{}, map[string]bool{}
	for _, one := range questions {
		var q struct {
			Question    string            `json:"question"`
			MultiSelect bool              `json:"multiSelect"`
			Options     []json.RawMessage `json:"options"`
		}
		bad := json.Unmarshal(one, &q) != nil || len(q.Options) == 0 || len(q.Options) > maxOptions
		offer := offers[q.Question] // two questions of the same words are one
		offer.multi = offer.multi || q.MultiSelect
		if !bad {
			for _, o := range q.Options {
				var option struct {
					Label string `json:"label"`
				}
				bad = bad || json.Unmarshal(o, &option) != nil
				label := strings.TrimSpace(option.Label)
				bad = bad || label == "" || len(label) > maxOptionBytes
				offer.labels = append(offer.labels, label)
			}
		}
		unread[q.Question] = unread[q.Question] || bad
		if unread[q.Question] {
			offer.labels = nil
		}
		offers[q.Question] = offer
	}
	return offers
}

// split tells the options chosen in an answer from what the person typed; one
// of the two is "" when all of it is the other. What cannot be told is chosen:
// words of the agent's must never count as the person's.
func (d claudeDialog) split(question, answer string) (picked, typed string) {
	answer = strings.TrimSpace(answer)
	offer := d.offers[question]
	if d.other || len(offer.labels) == 0 || claudeNoAnswer(answer) {
		return answer, ""
	}
	from := offer.chosen(answer)
	switch {
	case from == len(answer):
		return answer, ""
	case !offer.multi:
		return "", answer
	}
	// Options and the person's own words, in one answer.
	picked, typed = strings.TrimRight(answer[:from], ", "), answer[from:]
	var last []string
	for range offer.labels {
		for _, label := range offer.labels {
			rest, ok := strings.CutSuffix(typed, label)
			if rest = strings.TrimRight(rest, " "); ok && strings.HasSuffix(rest, ",") {
				typed, last = strings.TrimSuffix(rest, ","), append([]string{label}, last...)
				break
			}
		}
	}
	if picked != "" {
		last = append([]string{picked}, last...)
	}
	return strings.Join(last, ", "), strings.TrimSpace(typed)
}

// chosen is how far answer is options alone, one after another with a comma
// between them: its length when it is nothing else. An option can hold a comma,
// or begin like another, so every way to lay them out is tried, as far as all of
// them once could reach.
func (o claudeOffer) chosen(answer string) int {
	reach := 0
	for _, label := range o.labels {
		reach += len(label) + 2
	}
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
			if rest, ok = strings.CutPrefix(rest, ","); !ok {
				continue
			}
			next := len(answer) - len(strings.TrimPrefix(rest, " "))
			if next <= reach && !seen[next] {
				seen[next], far, todo = true, max(far, next), append(todo, next)
			}
		}
	}
	return far
}

// claudeNoAnswer reports what Claude Code itself writes in place of an answer
// ("[No preference]", "[User dismissed …").
func claudeNoAnswer(answer string) bool {
	return strings.HasPrefix(answer, "[") || strings.HasPrefix(answer, "The user did not answer")
}

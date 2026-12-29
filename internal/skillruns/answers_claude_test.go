package skillruns

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// answered is an answered question dialog: the call and its result, as two lines. more is put into the result beside
// its questions, answers and annotations.
func answered(id string, questions []any, answers, more map[string]any) string {
	result := map[string]any{"questions": questions, "answers": answers, "annotations": map[string]any{}}
	for k, v := range more {
		result[k] = v
	}
	return line(map[string]any{"type": "assistant", "sessionId": testSession, "message": map[string]any{"role": "assistant",
		"content": []any{map[string]any{"type": "tool_use", "id": id, "name": "AskUserQuestion", "input": map[string]any{}}}}}) +
		line(map[string]any{"type": "user", "sessionId": testSession, "message": map[string]any{"role": "user",
			"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "x"}}}, "toolUseResult": result})
}

func question(text string, multi bool, labels ...string) map[string]any {
	options := []any{}
	for _, l := range labels {
		options = append(options, map[string]any{"label": l, "description": "d"})
	}
	return map[string]any{"question": text, "header": "h", "multiSelect": multi, "options": options}
}

func TestAnAnswerThatIsNoOptionIsTyped(t *testing.T) {
	ports := question("Which?", false, "8080", "Stop, and ask", "Stop")
	many := question("Which?", true, "Unit tests", "Lint", "Lint, all of it", "Docs")
	type said struct{ how, text string }
	for name, c := range map[string]struct {
		question any
		answer   string
		more     map[string]any
		want     []said
	}{
		"an option":                     {ports, "8080", nil, []said{{HowPicked, "8080"}}},
		"an option with a comma":        {ports, "Stop, and ask", nil, []said{{HowPicked, "Stop, and ask"}}},
		"an option, spaces around it":   {ports, " 8080 ", nil, []said{{HowPicked, "8080"}}},
		"own words":                     {ports, "neither, use the one from the config", nil, []said{{HowTyped, "neither, use the one from the config"}}},
		"own words that start as one":   {ports, "Stop, never do that", nil, []said{{HowTyped, "Stop, never do that"}}},
		"several options":               {many, "Unit tests, Docs", nil, []said{{HowPicked, "Unit tests, Docs"}}},
		"several, no space":             {many, "Unit tests,Docs", nil, []said{{HowPicked, "Unit tests,Docs"}}},
		"several, a comma in one":       {many, "Lint, all of it, Docs", nil, []said{{HowPicked, "Lint, all of it, Docs"}}},
		"many, own words alone":         {many, "only what I changed", nil, []said{{HowTyped, "only what I changed"}}},
		"options, then own words":       {many, "Unit tests, Docs, and never the slow ones", nil, []said{{HowPicked, "Unit tests, Docs"}, {HowTyped, "and never the slow ones"}}},
		"own words, then an option":     {many, "never the slow ones, Docs", nil, []said{{HowPicked, "Docs"}, {HowTyped, "never the slow ones"}}},
		"own words between options":     {many, "Lint, not the slow ones, Docs", nil, []said{{HowPicked, "Lint, Docs"}, {HowTyped, "not the slow ones"}}},
		"no options":                    {question("Which?", false), "own words", nil, []said{{HowPicked, "own words"}}},
		"another question's options":    {question("What else?", false, "a", "b"), "own words", nil, []said{{HowPicked, "own words"}}},
		"options that are no list":      {map[string]any{"question": "Which?", "options": "a"}, "own words", nil, []said{{HowPicked, "own words"}}},
		"an option without a label":     {map[string]any{"question": "Which?", "options": []any{map[string]any{"label": "a"}, map[string]any{}}}, "own words", nil, []said{{HowPicked, "own words"}}},
		"an option too long to compare": {question("Which?", false, "a", strings.Repeat("b", maxOptionBytes+1)), "own words", nil, []said{{HowPicked, "own words"}}},
		"too many options":              {question("Which?", false, strings.Split(strings.Repeat("a ", maxOptions+1), " ")...), "own words", nil, []said{{HowPicked, "own words"}}},
		// The agent's program writes these, not the person.
		"no preference":           {ports, "[No preference]", nil, []said{{HowPicked, "[No preference]"}}},
		"dismissed":               {ports, "[User dismissed the card]", nil, []said{{HowPicked, "[User dismissed the card]"}}},
		"not answered":            {ports, "The user did not answer this question.", nil, []said{{HowPicked, "The user did not answer this question."}}},
		"nobody was there":        {ports, "Go on as you think best", map[string]any{"afkTimeoutMs": 60000}, []said{{HowPicked, "Go on as you think best"}}},
		"a field nobody knows":    {ports, "Go on as you think best", map[string]any{"unanswered": map[string]any{"Which?": "skipped"}}, []said{{HowPicked, "Go on as you think best"}}},
		"such a field, but empty": {ports, "own words", map[string]any{"a": nil, "b": map[string]any{}, "c": []any{}, "d": "", "e": false}, []said{{HowTyped, "own words"}}},
	} {
		t.Run(name, func(t *testing.T) {
			r := oneRun(t, readText(t, skillCall("ship")+answered("t2", []any{c.question}, map[string]any{"Which?": c.answer}, c.more)))
			var got []said
			for _, m := range r.Messages {
				got = append(got, said{m.How, m.Text})
				if m.Before != "Which?" {
					t.Errorf("before %q", m.Before)
				}
			}
			if !reflect.DeepEqual(got, c.want) || r.Unread != 0 {
				t.Errorf("got %q, want %q (unread %d)", got, c.want, r.Unread)
			}
		})
	}
}

// Two questions of the same words: an option of either is the agent's.
func TestTwoQuestionsOfTheSameWords(t *testing.T) {
	r := oneRun(t, readText(t, skillCall("ship")+answered("t2",
		[]any{question("Which?", false, "a"), question("Which?", false, "b")}, map[string]any{"Which?": "a"}, nil)))
	if len(r.Messages) != 1 || r.Messages[0].How != HowPicked {
		t.Errorf("%+v", r.Messages)
	}
}

// Options that overlap can be laid out in many ways: the time stays small whatever a box writes.
func TestAnswersOfABoxTakeNoTime(t *testing.T) {
	labels := []string{}
	for i := range maxOptions {
		labels = append(labels, strings.TrimSuffix(strings.Repeat("a, ", i+1), ", "))
	}
	questions, answers := []any{}, map[string]any{}
	for i := range maxAnswers {
		q := fmt.Sprint("Q", i)
		questions = append(questions, question(q, true, labels...))
		answers[q] = strings.Repeat("a, ", 300_000) + "b"
	}
	text := skillCall("ship") + answered("t2", questions, answers, nil)
	start := time.Now()
	readText(t, text)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
	if !json.Valid([]byte(strings.Split(text, "\n")[1])) {
		t.Fatal("the test's own line is no JSON")
	}
}

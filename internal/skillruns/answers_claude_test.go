package skillruns

import (
	"reflect"
	"runtime"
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
	note := func(key, value string) map[string]any {
		return map[string]any{"annotations": map[string]any{"Which?": map[string]any{key: value}}}
	}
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
		"an option with a space behind": {question("Which?", true, "Unit tests ", "Docs "), "Unit tests , Docs ", nil, []said{{HowPicked, "Unit tests , Docs"}}},
		"such options and own words":    {question("Which?", true, "Unit tests ", "Docs "), "Unit tests , mine, Docs ", nil, []said{{HowPicked, "Unit tests, Docs"}, {HowTyped, "mine"}}},
		"other white space around them": {question("Which?", true, "Lint\t", "  CI", "Docs         "), "Lint\t,   CI, Docs         ", nil, []said{{HowPicked, "Lint\t,   CI, Docs"}}},
		"the same with own words":       {question("Which?", true, "Lint\t", "  CI"), "Lint\t, mine,   CI", nil, []said{{HowPicked, "Lint, CI"}, {HowTyped, "mine"}}},
		"an option and an empty other":  {many, "Docs, __other__", nil, []said{{HowPicked, "Docs"}}},
		"own words between options":     {many, "Lint, not the slow ones, Docs", nil, []said{{HowPicked, "Lint, Docs"}, {HowTyped, "not the slow ones"}}},
		"no options":                    {question("Which?", false), "own words", nil, []said{{HowPicked, "own words"}}},
		"another question's options":    {question("What else?", false, "a", "b"), "own words", nil, []said{{HowPicked, "own words"}}},
		"options that are no list":      {map[string]any{"question": "Which?", "options": "a"}, "own words", nil, []said{{HowPicked, "own words"}}},
		"an option without a label":     {map[string]any{"question": "Which?", "options": []any{map[string]any{"label": "a"}, map[string]any{}}}, "own words", nil, []said{{HowPicked, "own words"}}},
		"an option too long to compare": {question("Which?", false, "a", strings.Repeat("b", maxOptionBytes+1)), "own words", nil, []said{{HowPicked, "own words"}}},
		"too many options":              {question("Which?", false, strings.Split(strings.Repeat("a ", maxOptions+1), " ")...), "own words", nil, []said{{HowPicked, "own words"}}},
		// The agent's program writes these, not the person.
		"no preference":                {ports, "[No preference]", nil, []said{{HowPicked, "[No preference]"}}},
		"dismissed":                    {ports, "[User dismissed the card]", nil, []said{{HowPicked, "[User dismissed the card]"}}},
		"not answered":                 {ports, "The user did not answer this question.", nil, []said{{HowPicked, "The user did not answer this question."}}},
		"nobody was there":             {ports, "Go on as you think best", map[string]any{"afkTimeoutMs": 60000}, []said{{HowPicked, "Go on as you think best"}}},
		"a field nobody knows":         {ports, "Go on as you think best", map[string]any{"unanswered": map[string]any{"Which?": "skipped"}}, []said{{HowPicked, "Go on as you think best"}}},
		"skipped, as it is written":    {ports, "Go on as you think best", note("unanswered", "skipped"), []said{{HowPicked, "Go on as you think best"}}},
		"dismissed, as it is written":  {ports, "Go on as you think best", note("unanswered", "dismissed"), []said{{HowPicked, "Go on as you think best"}}},
		"a note and a preview":         {ports, "own words", map[string]any{"annotations": map[string]any{"Which?": map[string]any{"preview": "p", "notes": "n"}}}, []said{{HowTyped, "own words"}}},
		"another question's note":      {ports, "own words", map[string]any{"annotations": map[string]any{"What else?": map[string]any{"unanswered": "skipped"}}}, []said{{HowTyped, "own words"}}},
		"annotations nobody knows":     {ports, "own words", map[string]any{"annotations": "x"}, []said{{HowPicked, "own words"}}},
		"an annotation nobody knows":   {ports, "own words", map[string]any{"annotations": map[string]any{"Which?": "x"}}, []said{{HowPicked, "own words"}}},
		"an image alone":               {ports, "(Image attached)", nil, []said{{HowPicked, "(Image attached)"}}},
		"own words and an image":       {ports, "like this (Image attached)", nil, []said{{HowTyped, "like this"}}},
		"the mark of the other choice": {ports, "__other__", nil, []said{{HowPicked, "__other__"}}},
		"such a field, but empty":      {ports, "own words", map[string]any{"a": nil, "b": map[string]any{}, "c": []any{}, "d": "", "e": false}, []said{{HowTyped, "own words"}}},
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

// A call that brings its answers with it: the agent wrote them.
func TestAnswersOfTheAgentsOwnCall(t *testing.T) {
	for input, how := range map[string]string{`{}`: HowTyped, `{"answers":{}}`: HowTyped, `{"answers":null}`: HowTyped,
		`{"answers":{"Which?":"own words"}}`: HowPicked, `{"answers":"x"}`: HowPicked} {
		text := strings.Replace(answered("t2", []any{question("Which?", false, "a")}, map[string]any{"Which?": "own words"}, nil),
			`"input":{}`, `"input":`+input, 1)
		if r := oneRun(t, readText(t, skillCall("ship")+text)); len(r.Messages) != 1 || r.Messages[0].How != how {
			t.Errorf("%s: %+v", input, r.Messages)
		}
	}
}

// Options that overlap can be laid out in many ways: the work stays small whatever a box writes.
func TestAnswersOfABoxTakeNoTime(t *testing.T) {
	offer := claudeOffer{multi: true}
	for i := range maxOptions {
		offer.labels = append(offer.labels, strings.TrimSuffix(strings.Repeat("a, ", i*10+1), ", "))
		offer.reach += len(offer.labels[i]) + 2
	}
	d := claudeDialog{offers: map[string]claudeOffer{"Q": offer}}
	answer := strings.Repeat("a, ", maxMessageBytes/3-1) + "b"
	start := time.Now()
	for range 5 {
		d.split("Q", answer)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("took %s", took)
	}
}

// A list of millions of parts is not decoded whole.
func TestDialogOfABoxTakesLittleMemory(t *testing.T) {
	zeros := "[" + strings.Repeat("0,", 2_000_000) + "0]"
	for name, raw := range map[string]string{
		"questions": `{"answers":{},"questions":` + zeros + `}`,
		"options":   `{"answers":{},"questions":[{"question":"Q","options":` + zeros + `}]}`,
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if d, ok := readClaudeDialog([]byte(raw)); !ok || len(d.offers["Q"].labels) != 0 {
			t.Errorf("%s: %v %+v", name, ok, d.offers)
		}
		runtime.ReadMemStats(&after)
		if got := (after.TotalAlloc - before.TotalAlloc) / uint64(len(raw)); got > 12 {
			t.Errorf("%s: %d times its size", name, got)
		}
	}
}

package skillruns

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// wanted keeps the skill named ship.
func wanted(skill string) bool { return skill == "ship" }

func readText(t *testing.T, text string) Transcript {
	t.Helper()
	tr, err := ReadClaude(strings.NewReader(text), TierHost, wanted)
	if err != nil {
		t.Fatalf("ReadClaude: %v", err)
	}
	return tr
}

func readFixture(t *testing.T, name string) Transcript {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return readText(t, string(b))
}

func oneRun(t *testing.T, tr Transcript) Run {
	t.Helper()
	if len(tr.Runs) != 1 {
		t.Fatalf("got %d runs, want 1: %+v", len(tr.Runs), tr.Runs)
	}
	return tr.Runs[0]
}

func texts(r Run) []string {
	var out []string
	for _, m := range r.Messages {
		out = append(out, m.Text)
	}
	return out
}

func at(hms string) time.Time {
	t, err := time.Parse(time.RFC3339, "2026-01-05T"+hms+"Z")
	if err != nil {
		panic(err)
	}
	return t
}

func shaOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestRunStartsAndEnds(t *testing.T) {
	tr := readFixture(t, "ends.jsonl")
	type got struct {
		id, ended  string
		start, end time.Time
		texts      []string
	}
	var have []got
	for _, r := range tr.Runs {
		if r.Skill != "ship" || r.Agent != "claude" || r.Session != "s1" || r.Tier != TierHost {
			t.Errorf("run %s: skill %q agent %q session %q tier %q", r.ID, r.Skill, r.Agent, r.Session, r.Tier)
		}
		have = append(have, got{r.ID, r.Ended, r.Start, r.End, texts(r)})
	}
	want := []got{
		{"s1.1", EndedNextSkill, at("10:00:00"), at("10:02:00"), []string{"first run"}},
		{"s1.3", EndedClear, at("10:04:00"), at("10:05:00"), nil},
		{"s1.4", EndedSessionEnd, at("10:07:00"), at("10:08:00"), []string{"last words"}},
	}
	if !reflect.DeepEqual(have, want) {
		t.Errorf("runs:\n got %+v\nwant %+v", have, want)
	}
}

func TestRunEndsAfterTwentyMessages(t *testing.T) {
	r := oneRun(t, readFixture(t, "messages.jsonl"))
	if len(r.Messages) != 20 || r.Ended != EndedMessages || r.Messages[19].Text != "message 20" || !r.End.Equal(at("10:20:00")) {
		t.Errorf("messages %d, ended %q, end %v", len(r.Messages), r.Ended, r.End)
	}
	if r.Interrupts != 0 {
		t.Errorf("an interrupt after the end was counted")
	}
}

func TestTierIsTheCallers(t *testing.T) {
	line := `{"type":"assistant","tier":"host","message":{"role":"assistant","content":[{"type":"tool_use","name":"Skill","input":{"skill":"ship"}}]}}`
	tr, err := ReadClaude(strings.NewReader(line+"\n"), TierBox, wanted)
	if err != nil {
		t.Fatal(err)
	}
	if r := oneRun(t, tr); r.Tier != TierBox {
		t.Errorf("tier %q, want box", r.Tier)
	}
}

func TestSlashCommandStartsARun(t *testing.T) {
	tr := readFixture(t, "slash.jsonl")
	if len(tr.Runs) != 2 {
		t.Fatalf("got %d runs, want 2: %+v", len(tr.Runs), tr.Runs)
	}
	first, second := tr.Runs[0], tr.Runs[1]
	if !first.Start.Equal(at("10:00:00")) || first.Ended != EndedNextSkill || !first.End.Equal(at("10:03:00")) {
		t.Errorf("first: start %v ended %q end %v", first.Start, first.Ended, first.End)
	}
	if got := texts(first); !slices.Equal(got, []string{"still the first run"}) {
		t.Errorf("first: messages %q (/model is no skill)", got)
	}
	if first.TextSHA != shaOf("# Ship\n\nRun the tests.") || first.BaseDir != "/home/u/.claude/skills/ship" {
		t.Errorf("first: sha %q dir %q", first.TextSHA, first.BaseDir)
	}
	if second.ID != "s1.3" || second.TextSHA != "" || second.Ended != EndedClear {
		t.Errorf("second: id %q sha %q ended %q", second.ID, second.TextSHA, second.Ended)
	}
	if got := texts(second); !slices.Equal(got, []string{"the text was not recorded"}) {
		t.Errorf("second: messages %q", got)
	}
	if len(tr.Texts) != 1 {
		t.Errorf("texts of skills that are not wanted are kept: %q", tr.Texts)
	}
}

func TestTextVersionIgnoresArguments(t *testing.T) {
	tr := readFixture(t, "arguments.jsonl")
	if len(tr.Runs) != 2 {
		t.Fatalf("got %d runs, want 2", len(tr.Runs))
	}
	body := "# Ship\n\nRun the tests, then stop."
	for _, r := range tr.Runs {
		if r.TextSHA != shaOf(body) {
			t.Errorf("run %s: sha %q", r.ID, r.TextSHA)
		}
	}
	// Neither the arguments nor the folder of the machine are part of the text.
	if len(tr.Texts) != 1 || tr.Texts[shaOf(body)] != body {
		t.Errorf("texts: %q", tr.Texts)
	}
	if tr.Runs[1].BaseDir != "/home/u/copy/.claude/skills/ship" {
		t.Errorf("dir %q", tr.Runs[1].BaseDir)
	}
}

// Two calls, then their texts: the first call's is not the second run's.
func TestTextOfAnotherCallNotTaken(t *testing.T) {
	second := strings.Replace(skillCall("ship"), `"t1"`, `"t2"`, 1)
	tr := readText(t, skillCall("ship")+second+loadedText("/home/u/s", "the first call's"))
	if len(tr.Runs) != 2 || tr.Runs[0].TextSHA != "" || tr.Runs[1].TextSHA != "" || len(tr.Texts) != 0 {
		t.Errorf("runs %+v", tr.Runs)
	}
}

func TestHowAMessageWasSent(t *testing.T) {
	r := oneRun(t, readFixture(t, "how.jsonl"))
	want := []Message{
		{at("10:01:00"), HowTyped, "The tests pass.\nShall I merge?", "one typed"},
		{at("10:02:00"), HowQueued, "The tests pass.\nShall I merge?", "two queued"},
		{at("10:03:00"), HowAccepted, "Merged.", "three accepted"},
		{at("10:04:00"), HowUnknown, "Merged.", "four unknown"},
		{at("10:05:00"), HowQueued, "Merged.", "five sent while the agent was at work"},
		{at("10:07:00"), HowTyped, "Merged.", "six beside a result"},
	}
	if !reflect.DeepEqual(r.Messages, want) {
		t.Errorf("messages:\n got %+v\nwant %+v", r.Messages, want)
	}
}

func TestPickedAnswer(t *testing.T) {
	r := oneRun(t, readFixture(t, "picked.jsonl"))
	want := []Message{
		{at("10:01:00"), HowPicked, "Which port?", "8080"},
		{at("10:01:00"), HowPicked, "Run the tests first?", "Yes, all of them"},
	}
	if !reflect.DeepEqual(r.Messages, want) {
		t.Errorf("messages:\n got %+v\nwant %+v", r.Messages, want)
	}
	if r.Refused != 1 || r.Unread != 0 {
		t.Errorf("refused %d unread %d", r.Refused, r.Unread)
	}
}

func TestAnswerThatCannotBeReadIsCounted(t *testing.T) {
	ask := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"AskUserQuestion","input":{}}]}}`
	for _, result := range []string{``, `,"toolUseResult":"words"`, `,"toolUseResult":{"answers":{"Q?":["a","b"]}}`} {
		r := oneRun(t, readText(t, skillCall("ship")+ask+"\n"+
			`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"x"}]}`+result+"}\n"))
		if r.Unread != 1 || len(r.Messages) != 0 {
			t.Errorf("result %q: unread %d, messages %+v", result, r.Unread, r.Messages)
		}
	}
}

func TestNoToolOutputInARecord(t *testing.T) {
	tr := readFixture(t, "output.jsonl")
	r := oneRun(t, tr)
	if len(r.Messages) != 1 || r.Messages[0].Before != "Done." {
		t.Fatalf("messages %+v", r.Messages)
	}
	b, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	all := string(b) + fmt.Sprint(tr.Texts)
	if strings.Contains(all, "planted-marker") {
		t.Errorf("tool output, thinking or a file is in the records: %s", all)
	}
}

func TestSidechainAndSummariesSkipped(t *testing.T) {
	r := oneRun(t, readFixture(t, "skipped.jsonl"))
	want := []Message{
		{at("10:02:00"), HowTyped, "Ready.", "the only one"},
		{at("10:03:00"), HowTyped, "Ready.", "Base directory for this skill: is something I typed"},
	}
	if !reflect.DeepEqual(r.Messages, want) {
		t.Errorf("messages:\n got %+v\nwant %+v", r.Messages, want)
	}
	if r.ID != "s1.1" || r.TextSHA != "" {
		t.Errorf("id %q sha %q", r.ID, r.TextSHA)
	}
}

func TestInterruptAndRefusal(t *testing.T) {
	r := oneRun(t, readFixture(t, "interrupt.jsonl"))
	if r.Interrupts != 2 || r.Refused != 2 || len(r.Messages) != 0 {
		t.Errorf("interrupts %d refused %d messages %+v", r.Interrupts, r.Refused, r.Messages)
	}
}

func TestDuplicateRecordCountedOnce(t *testing.T) {
	r := oneRun(t, readFixture(t, "duplicate.jsonl"))
	if len(r.Messages) != 1 || r.Interrupts != 1 || r.Unread != 0 {
		t.Errorf("messages %+v interrupts %d unread %d", r.Messages, r.Interrupts, r.Unread)
	}
}

func TestBadLinesCounted(t *testing.T) {
	tr := readFixture(t, "bad.jsonl")
	r := oneRun(t, tr)
	// Before the run: two lines. In it: a message that is no object, a content
	// of an unknown shape and the half line at the end.
	if tr.Unread != 2 || r.Unread != 3 {
		t.Errorf("unread: transcript %d, run %d", tr.Unread, r.Unread)
	}
	if got := texts(r); !slices.Equal(got, []string{"still read"}) {
		t.Errorf("messages %q", got)
	}
}

func TestReadErrorIsReturned(t *testing.T) {
	broken := errors.New("disk")
	_, err := ReadClaude(io.MultiReader(strings.NewReader(skillCall("ship")), iotest.ErrReader(broken)), TierHost, wanted)
	if !errors.Is(err, broken) {
		t.Errorf("err %v", err)
	}
}

// skillCall, loadedText and typed make one line each, for the tests that need
// many or very long ones.
func skillCall(skill string) string {
	return line(map[string]any{"type": "assistant", "sessionId": "s1", "message": map[string]any{"role": "assistant",
		"content": []any{map[string]any{"type": "tool_use", "id": "t1", "name": "Skill", "input": map[string]any{"skill": skill}}}}})
}

func loadedText(dir, body string) string {
	return line(map[string]any{"type": "user", "isMeta": true, "sourceToolUseID": "t1", "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "text", "text": "Base directory for this skill: " + dir + "\n\n" + body}}}})
}

func typed(text string) string {
	return line(map[string]any{"type": "user", "sessionId": "s1", "promptSource": "typed",
		"message": map[string]any{"role": "user", "content": text}})
}

func said(text string) string {
	return line(map[string]any{"type": "assistant", "sessionId": "s1", "message": map[string]any{"role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": text}}}})
}

func line(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b) + "\n"
}

func TestLongLineSkipped(t *testing.T) {
	long := typed(strings.Repeat("a", 17<<20))
	r := oneRun(t, readText(t, skillCall("ship")+long+typed("after it")))
	if r.Unread != 1 || !slices.Equal(texts(r), []string{"after it"}) {
		t.Errorf("unread %d messages %d", r.Unread, len(r.Messages))
	}
}

func TestMessagesAreCut(t *testing.T) {
	before := strings.Repeat("é", 800) + "the end"
	r := oneRun(t, readText(t, skillCall("ship")+said(before)+typed("the start "+strings.Repeat("ü", 2000))))
	m := r.Messages[0]
	if want := strings.Repeat("é", 693) + "the end"; m.Before != want {
		t.Errorf("before: %d bytes, ends %q", len(m.Before), m.Before[len(m.Before)-8:])
	}
	if want := "the start " + strings.Repeat("ü", 1490); m.Text != want {
		t.Errorf("text: %d bytes", len(m.Text))
	}
}

func TestCredentialLeftOutOfARun(t *testing.T) {
	cred := "pass" + "word=" + "hunter" + "2abc"
	ask := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"AskUserQuestion","input":{}}]}}` + "\n"
	answer := line(map[string]any{"type": "user", "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t2", "content": "x"}}},
		"toolUseResult": map[string]any{"answers": map[string]any{"Which?": cred, "Keep " + cred + "?": "yes"}}})
	text := skillCall("ship") + typed("first\n"+cred) + said(strings.Repeat("x", 900)+" "+cred+" "+strings.Repeat("y", 900)) +
		typed("second") + ask + answer
	for i := range 20 {
		text += typed(fmt.Sprint("more ", i))
	}
	tr := readText(t, text)
	r := oneRun(t, tr)
	// Left out: the first message, the agent's words before the second and
	// each later one, and both answers. A message left out is still one of the
	// person's 20.
	if r.Ended != EndedMessages || len(r.Messages) != 17 || r.Messages[0].Text != "second" || r.Messages[0].Before != "" {
		t.Errorf("ended %q, %d messages, first %+v", r.Ended, len(r.Messages), r.Messages[0])
	}
	if r.LeftOut != 3+17 {
		t.Errorf("left out %d", r.LeftOut)
	}
	b, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "hunter") {
		t.Errorf("the credential is in the records")
	}
}

func TestRunLimit(t *testing.T) {
	tr := readText(t, strings.Repeat(skillCall("ship"), maxRuns+3))
	if len(tr.Runs) != maxRuns || tr.Unread != 3 {
		t.Errorf("runs %d unread %d", len(tr.Runs), tr.Unread)
	}
	if last := tr.Runs[maxRuns-1]; last.Ended != EndedNextSkill {
		t.Errorf("last kept run ended %q", last.Ended)
	}
}

func TestLoadedTextLimits(t *testing.T) {
	big := readText(t, skillCall("ship")+loadedText("/home/u/s", strings.Repeat("a", maxLoadedBytes+1)))
	if r := oneRun(t, big); r.TextSHA != "" || r.Unread != 1 || len(big.Texts) != 0 {
		t.Errorf("too long: sha %q unread %d texts %d", r.TextSHA, r.Unread, len(big.Texts))
	}
	full := readText(t, skillCall("ship")+loadedText("/home/u/s", strings.Repeat("a", maxLoadedBytes)))
	if r := oneRun(t, full); r.TextSHA == "" || r.Unread != 0 {
		t.Errorf("at the limit: sha %q unread %d", r.TextSHA, r.Unread)
	}
	var many string
	for i := range maxTexts + 1 {
		many += skillCall("ship") + loadedText("/home/u/s", fmt.Sprint("version ", i))
	}
	many += skillCall("ship") + loadedText("/home/u/s", "version 0")
	tr := readText(t, many)
	over, again := tr.Runs[maxTexts], tr.Runs[maxTexts+1]
	if len(tr.Texts) != maxTexts || over.TextSHA != "" || over.Unread != 1 || again.TextSHA == "" || again.Unread != 0 {
		t.Errorf("too many: texts %d, over %q/%d, again %q/%d", len(tr.Texts), over.TextSHA, over.Unread, again.TextSHA, again.Unread)
	}
}

func TestNameLimits(t *testing.T) {
	long := strings.Repeat("s", maxNameBytes+1)
	for _, skill := range []string{long, "../ship", "a b", "", ".hidden"} {
		tr, err := ReadClaude(strings.NewReader(skillCall("ship")+skillCall(skill)+typed("whose")), TierHost, func(string) bool { return true })
		if err != nil {
			t.Fatal(err)
		}
		// It still ends the run before it: what is said next is not ship's.
		if r := oneRun(t, tr); r.Ended != EndedNextSkill || len(r.Messages) != 0 || tr.Unread != 1 {
			t.Errorf("skill %q: ended %q messages %d unread %d", skill, r.Ended, len(r.Messages), tr.Unread)
		}
	}
	for _, session := range []string{long, "a sentence, not an id"} {
		tr := readText(t, strings.Replace(skillCall("ship"), `"s1"`, `"`+session+`"`, 1))
		if r := oneRun(t, tr); r.Session != "" || r.ID != ".1" || r.Unread != 1 {
			t.Errorf("session %q: %q id %q unread %d", session, r.Session, r.ID, r.Unread)
		}
	}
	for _, dir := range []string{"/" + strings.Repeat("d", maxFolderBytes), "/home/u/\x1b[2J"} {
		tr := readText(t, skillCall("ship")+loadedText(dir, "body"))
		if r := oneRun(t, tr); r.BaseDir != "" || r.Unread != 1 || r.TextSHA != shaOf("body") {
			t.Errorf("dir of %d bytes: %d kept, unread %d", len(dir), len(r.BaseDir), r.Unread)
		}
	}
}

func TestPartLimits(t *testing.T) {
	parts := func(n int) string {
		p := strings.TrimSuffix(strings.Repeat(`{"type":"text","text":"p"},`, n), ",")
		return `{"type":"user","promptSource":"typed","message":{"role":"user","content":[` + p + "]}}\n"
	}
	r := oneRun(t, readText(t, skillCall("ship")+parts(maxBlocks+1)+parts(maxBlocks)))
	if r.Unread != 1 || len(r.Messages) != 1 {
		t.Errorf("parts: unread %d messages %d", r.Unread, len(r.Messages))
	}

	long := said(strings.Repeat("a", maxAgentBytes+1))
	r = oneRun(t, readText(t, skillCall("ship")+long+typed("hm")))
	if r.Unread != 1 || len(r.Messages) != 1 || r.Messages[0].Before != "" {
		t.Errorf("agent's message: unread %d, %d messages", r.Unread, len(r.Messages))
	}

	var asks, answers string
	for i := range maxAsks + 1 {
		asks += fmt.Sprintf(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"q%d","name":"AskUserQuestion"}]}}`+"\n", i)
	}
	many := map[string]string{}
	for i := range maxAnswers + 1 {
		many[fmt.Sprintf("Q%02d?", i)] = "yes"
	}
	answers = line(map[string]any{"type": "user", "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "q0", "content": "x"}}},
		"toolUseResult": map[string]any{"answers": many}})
	r = oneRun(t, readText(t, skillCall("ship")+asks+answers))
	// One dialog too many to wait for, one answer too many.
	if r.Unread != 2 || len(r.Messages) != maxAnswers {
		t.Errorf("dialogs: unread %d messages %d", r.Unread, len(r.Messages))
	}
}

func TestRecordIDLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(skillCall("ship"))
	for i := range maxSeen + 2 {
		fmt.Fprintf(&b, `{"type":"assistant","uuid":"x%d"}`+"\n", i)
	}
	if r := oneRun(t, readText(t, b.String())); r.Unread != 2 {
		t.Errorf("unread %d", r.Unread)
	}
	long := strings.Replace(typed("hi"), `"type"`, `"uuid":"`+strings.Repeat("u", maxNameBytes+1)+`","type"`, 1)
	if r := oneRun(t, readText(t, skillCall("ship")+long)); r.Unread != 1 || len(r.Messages) != 1 {
		t.Errorf("long id: unread %d messages %d", r.Unread, len(r.Messages))
	}
}

// A small hostile file must not make the reader do one long text's work again
// for every message after it. Bytes allocated stand for the work: a clock is
// not to be trusted on a loaded machine.
func TestCostFollowsTheFileSize(t *testing.T) {
	long := said(strings.Repeat("some words here ", 16000))
	grow := `{"type":"assistant","message":{"id":"m","role":"assistant","content":[{"type":"text","text":"."}]}}` + "\n"
	for name, between := range map[string]string{"one long message": "", "a message that keeps growing": grow} {
		text := strings.Replace(long, `"role"`, `"id":"m","role"`, 1)
		for range 10 {
			text += skillCall("ship")
			for range maxRunMessages {
				text += between + typed("x")
			}
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		tr := readText(t, text)
		runtime.ReadMemStats(&after)
		if got := len(tr.Runs); got != 10 || len(tr.Runs[0].Messages) != maxRunMessages || tr.Runs[0].Messages[1].Before == "" {
			t.Fatalf("%s: %d runs", name, got)
		}
		if used := after.TotalAlloc - before.TotalAlloc; used > 40<<20 {
			t.Errorf("%s: %d MB allocated for a file of %d KB", name, used>>20, len(text)>>10)
		}
	}
}

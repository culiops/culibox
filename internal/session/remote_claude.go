package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// What remote.go needs to know about Claude Code: how its conversation says what
// it waits for, and what its prompt takes. The conversation file is a claim, not
// a fact: a boxed agent writes its own, and so can another box of the project.

// Measured on Claude Code 2.1.358 in a terminal of its own (2026-12-25):
//   - a question on screen is silent, so silence alone never says that the agent
//     is at an empty prompt; a permission prompt draws every 0.6 s;
//   - at a permission prompt a paste and one Enter run nothing, but with Ctrl+U
//     before the paste the same Enter says yes (twice of two). So no Enter goes in
//     before the terminal shows the paste and is silent (remoteType);
//   - Esc at a question writes a rejected result and "[Request interrupted ...",
//     and the live status goes from waiting to idle within a second;
//   - Ctrl+U clears one line at the prompt, does nothing on an empty one, and
//     leaves the shell mode a typed ! has opened;
//   - a paste keeps its line breaks and is in the conversation word for word, a
//     long one between two marks (claudePasted).
var (
	claudeEsc        = []byte{0x1b}
	claudeClear      = []byte(strings.Repeat("\x15", 20))
	claudePasteStart = "\x1b[200~"
	claudePasteEnd   = "\x1b[201~"
	claudeEnter      = []byte("\r")
)

const (
	claudeQuestionTool = "AskUserQuestion"
	claudeCommandTool  = "Bash"
	// A question or an option longer than this is cut in the answer: the agent
	// knows its question, and its words must not fill the person's message.
	claudeWordsMax = 300
)

// claudeWaitsFor reads the live status' word for what a waiting agent waits for.
// Measured on 2.1.358: "permission prompt", "input needed" for a question, and
// "dialog open" for a menu its person opened (/model, /config), which nobody has
// to answer. "" is an older version's. fits is false when the word is another, or
// says that the pending call is not what stands on screen: then its person is told,
// and only the terminal can answer it.
func claudeWaitsFor(word, tool string) (asks, fits bool) {
	switch word {
	case "":
		return true, true
	case "permission prompt":
		return true, tool != claudeQuestionTool
	case "input needed":
		return true, tool == claudeQuestionTool
	case "dialog open":
		return false, false
	}
	return true, false
}

// claudePaste is text as one paste. The text holds no control character but line
// breaks (remoteMessage), so it cannot end the paste itself.
func claudePaste(text string) []byte {
	return []byte(claudePasteStart + text + claudePasteEnd)
}

// claudeEnds is text so that the Enter after it sends it: behind a \ it would be a
// line break. With a space between, the message arrives as it was written
// (measured).
func claudeEnds(text string) string {
	if strings.HasSuffix(text, `\`) {
		return text + " "
	}
	return text
}

// claudeShowsPaste reports whether the output since a paste shows it at the
// agent's prompt: a stretch of its text, or the stand-in for a long one. The
// screen is redrawn cell by cell, so a cell that keeps its character is not in the
// output, and one stretch has to do. Measured on 2.1.358 with and without a
// placeholder, over a draft, in shell mode, with 1 to 12 lines and 900
// characters: always there. It is no proof alone: a question takes the text as an
// answer of its own, and so can a permission prompt (claudeShowsPrompt).
func claudeShowsPaste(output []byte, text string) bool {
	out, want := string(drawn(string(output))), drawn(text)
	if strings.Contains(out, "[Pastedtext#") {
		return true
	}
	n := min(len(want), 12)
	for i := 0; n > 0 && i+n <= len(want); i++ {
		if strings.Contains(out, string(want[i:i+n])) {
			return true
		}
	}
	return false
}

// claudePromptEnd is how every prompt that waits for a choice ends, as drawn.
const claudePromptEnd = "esctocancel"

// claudeShowsPrompt reports whether text or the terminal's output holds
// claudePromptEnd, also with up to three characters left out, one of them in "esc"
// (a text may well say "to cancel"): those that stood in their places before are
// not drawn again.
func claudeShowsPrompt(output string) bool {
	out := []rune(strings.ToLower(string(drawn(output))))
	for i := range out {
		n, esc := 0, 0
		for k, r := range claudePromptEnd {
			if i+n < len(out) && out[i+n] == r {
				n++
			}
			if k < len("esc") {
				esc = n
			}
		}
		if esc >= 2 && n >= len(claudePromptEnd)-3 {
			return true
		}
	}
	return false
}

// claudeEscapes matches the terminal's control sequences: OSC, CSI, a charset, and
// any other of two characters.
var claudeEscapes = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-?]*[ -/]*[@-~]|\x1b[()*+].|\x1b.`)

// drawn is what of s is a character on the screen, without frames and spaces.
func drawn(s string) []rune {
	var out []rune
	for _, r := range norm.NFC.String(claudeEscapes.ReplaceAllString(s, "")) {
		if !unseen(r) && (r < 0x2500 || r > 0x259f) {
			out = append(out, r)
		}
	}
	return out
}

// claudeRunsAsCommand reports whether Claude Code would run text instead of
// reading it: a ! or / at the start, also behind what cannot be seen.
func claudeRunsAsCommand(text string) bool {
	for _, r := range text {
		if unseen(r) {
			continue
		}
		return r == '!' || r == '/'
	}
	return false
}

// unseen reports whether r is white space or draws nothing.
func unseen(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\u2800' ||
		unicode.In(r, unicode.Cf, unicode.Zs, unicode.Zl, unicode.Zp, unicode.Mn, unicode.Me, unicode.Other_Default_Ignorable_Code_Point)
}

// claudeRec is what remote.go reads of one record of a conversation.
type claudeRec struct {
	Type        string `json:"type"`
	UUID        string `json:"uuid"`
	PromptID    string `json:"promptId"` // one for each message of the person's, on every user record of its turn
	Timestamp   string `json:"timestamp"`
	IsSidechain bool   `json:"isSidechain"`
	IsMeta      bool   `json:"isMeta"` // written by Claude Code itself, as the user
	Subtype     string `json:"subtype"`
	refusedLogin
	Message struct {
		Role    string          `json:"role"`
		ID      string          `json:"id"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// spoken reports whether the record is part of the conversation. Other records
// carry messages too: a request to the service holds the whole talk again.
func (r claudeRec) spoken(sidechain bool) bool {
	role := r.Message.Role
	return (role == "user" || role == "assistant") && (r.Type == role || r.Type == "") && r.IsSidechain == sidechain
}

// words is the text of the record: a bare string, or its text blocks.
func (r claudeRec) words() string {
	var s string
	if json.Unmarshal(r.Message.Content, &s) == nil {
		return s
	}
	var out []string
	for _, b := range contentBlocks(r.Message.Content) {
		if b.Type == "text" {
			out = append(out, b.Text)
		}
	}
	return strings.Join(out, "\n")
}

// claudeLocalMarks start the user records of a command Claude Code ran by itself
// (/clear, a line in shell mode) and what it printed: no turn of the agent's.
// Newer versions write some of them as system records.
var claudeLocalMarks = []string{"<command-name>", "<local-command-", "<bash-input>", "<bash-stdout>", "<bash-stderr>"}

const claudeInterrupted = "[Request interrupted by user"

func startsWithAny(s string, marks []string) bool {
	return slices.ContainsFunc(marks, func(m string) bool { return strings.HasPrefix(s, m) })
}

// claudeIDRe is what an id of a record or a call may look like in a prompt's name.
var claudeIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// claudeRecordID names a record: its own id, else a print of its line.
func claudeRecordID(rec claudeRec, line string) string {
	if claudeIDRe.MatchString(rec.UUID) {
		return rec.UUID
	}
	return "r" + shortPrint(line)
}

// claudeCallID names a call together with what it asks: a file rewritten under
// the id that was shown is another prompt.
func claudeCallID(b contentBlock) string {
	p := shortPrint(b.Name + "\x00" + string(b.Input))
	if claudeIDRe.MatchString(b.ID) {
		return b.ID + "." + p
	}
	return "c" + p
}

func shortPrint(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// parseClaudeTail reads the end of a conversation. cut and created are
// parsePeekTailCut's: the bytes start inside the file; a call made before
// created was an earlier run's.
func parseClaudeTail(b []byte, cut bool, created time.Time) (remoteTail, bool) {
	return parseClaudeRecords(b, cut, created, false)
}

func parseClaudeRecords(b []byte, cut bool, created time.Time, sidechain bool) (remoteTail, bool) {
	var t remoteTail
	var ok, whole bool
	var own *claudeRec // a turn Claude Code began itself, once the agent speaks in it
	var ownLine, run, turn string
	gap := cut // something between the last record read and this one is not known
	done := map[string]bool{}
	var stale bool
	var spoke string // what the agent said in the turn before it could not sign in
	over := func() { // a refusal that Peek.LoginRefused does not count either
		if t.login {
			t.login, t.text = false, spoke
		}
	}
	begin := func(rec claudeRec, line string) {
		t = remoteTail{turn: claudeRecordID(rec, line), at: claudeTime(rec)}
		run, whole, own = "", true, nil
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		var rec claudeRec
		if json.Unmarshal([]byte(line), &rec) != nil {
			gap = true
			continue
		}
		if !rec.spoken(sidechain) {
			if rec.Type == "system" && rec.Subtype == "local_command" {
				over() // the person can have signed in again
			}
			continue
		}
		blocks := contentBlocks(rec.Message.Content)
		if rec.Message.Role == "user" {
			ok = true
			results := 0
			for _, bl := range blocks {
				if bl.Type == "tool_result" {
					results++
					done[bl.ToolUseID] = true
				}
			}
			t.calls = slices.DeleteFunc(t.calls, func(c remoteCall) bool { return done[c.toolID] })
			said := rec.words()
			switch {
			case results > 0:
				turn = rec.PromptID
			case startsWithAny(said, claudeLocalMarks):
				over()
			case strings.HasPrefix(said, claudeInterrupted):
				t.at = claudeTime(rec)
			case rec.IsMeta:
				if rec.PromptID != "" && rec.PromptID != turn {
					own, ownLine = &rec, line
				}
			default:
				begin(rec, line)
				turn = rec.PromptID
			}
			gap = false
			continue
		}
		ok = true
		if own != nil {
			turn = own.PromptID
			begin(*own, ownLine)
		}
		switch {
		case rec.Message.ID != run || run == "":
			// The first record of a message: its calls are all to come, unless
			// something is missing before it.
			whole = !gap
			run = rec.Message.ID
		case gap:
			whole = false
		}
		gap = false
		t.turn, t.at = claudeRecordID(rec, line), claudeTime(rec)
		if !t.login {
			spoke = t.text
		}
		t.login = rec.how(rec.words()) != ""
		for _, bl := range blocks {
			switch {
			case bl.Type == "text" && strings.TrimSpace(bl.Text) != "":
				t.text, stale = bl.Text, t.login
			case bl.Type == "tool_use" && !done[bl.ID]:
				c := remoteCall{id: claudeCallID(bl), toolID: bl.ID, name: bl.Name, input: bl.Input, at: t.at}
				if !slices.ContainsFunc(t.calls, func(o remoteCall) bool { return o.id == c.id }) {
					t.calls = append(t.calls, c)
				}
			}
		}
	}
	if !t.at.IsZero() && !created.IsZero() && t.at.Before(created) {
		over() // of an earlier run, before the session was started again on another sign-in
	}
	t.whole, t.stale = whole, stale
	t.calls = slices.DeleteFunc(t.calls, func(c remoteCall) bool {
		return !c.at.IsZero() && !created.IsZero() && c.at.Before(created)
	})
	return t, ok
}

func claudeTime(rec claudeRec) time.Time {
	at, err := time.Parse(time.RFC3339, rec.Timestamp)
	if err != nil {
		return time.Time{}
	}
	return at
}

// claudePasted matches the two marks Claude Code writes around a paste it showed
// as "[Pasted text ...]" (four lines or more, or a long one).
var claudePasted = regexp.MustCompile(`</?pasted_content id="[^"<>]*">`)

// claudeHeard reports whether the person's message with this print came into the
// conversation after the record or call named after.
func claudeHeard(b []byte, after, print string) bool {
	var past bool
	for line := range strings.SplitSeq(string(b), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		var rec claudeRec
		if json.Unmarshal([]byte(line), &rec) != nil || !rec.spoken(false) {
			continue
		}
		if !past {
			past = claudeRecordID(rec, line) == after || slices.ContainsFunc(contentBlocks(rec.Message.Content), func(bl contentBlock) bool {
				return bl.Type == "tool_use" && claudeCallID(bl) == after
			})
			continue
		}
		if rec.Message.Role == "user" && !rec.IsMeta && receiptOf(claudePasted.ReplaceAllString(rec.words(), "")) == print {
			return true
		}
	}
	return false
}

// claudeQuestions is the questions of a call, in the agent's own words; false
// when it is no question or not one this can show.
func claudeQuestions(c remoteCall) ([]RemoteQuestion, bool) {
	if c.name != claudeQuestionTool {
		return nil, false
	}
	var in struct {
		Questions []struct {
			Question    string `json:"question"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(c.input, &in) != nil || len(in.Questions) == 0 || len(in.Questions) > 10 {
		return nil, false
	}
	out := make([]RemoteQuestion, 0, len(in.Questions))
	for _, q := range in.Questions {
		if cleanArg(q.Question) == "" || len(q.Options) == 0 || len(q.Options) > 20 {
			return nil, false
		}
		rq := RemoteQuestion{Text: q.Question, Multi: q.MultiSelect}
		for _, o := range q.Options {
			if cleanArg(o.Label) == "" {
				return nil, false
			}
			rq.Options = append(rq.Options, RemoteOption{Label: o.Label, Description: o.Description})
		}
		out = append(out, rq)
	}
	return out, true
}

// claudeAnswerHead is the first line of an answer to a closed question. With it
// the message never starts with words of the person's or the agent's.
const claudeAnswerHead = "Answer to your questions:"

// claudeAnswerLine is one answered question: its words and the ones picked, each
// on one line and cut to a length.
func claudeAnswerLine(q RemoteQuestion, p RemotePick) string {
	said := strings.TrimSpace(p.Own)
	if said == "" {
		labels := make([]string, len(p.Options))
		for i, o := range p.Options {
			labels[i] = cutWords(q.Options[o].Label)
		}
		said = strings.Join(labels, ", ")
	}
	return cutWords(q.Text) + " " + said
}

func cutWords(s string) string {
	s = cleanArg(s)
	if r := []rune(s); len(r) > claudeWordsMax {
		return string(r[:claudeWordsMax-1]) + "…"
	}
	return s
}

// claudeCommand is the command of a permission prompt as a person can read it
// (askFullClean); whole is false when there is none or it is too long to show.
// plain means that nothing but this text is asked for: the reading changed no
// character of the command, and the call has no field the person would not see.
func claudeCommand(c remoteCall) (shown string, plain, whole bool) {
	if c.name != claudeCommandTool {
		return "", false, false
	}
	var in map[string]json.RawMessage
	var cmd string
	if json.Unmarshal(c.input, &in) != nil || json.Unmarshal(in["command"], &cmd) != nil ||
		strings.TrimSpace(cmd) == "" || len(cmd) > askFullMax {
		return "", false, false
	}
	plain = true
	for k := range in {
		if k != "command" && k != "description" && k != "timeout" {
			plain = false
		}
	}
	shown = askFullClean(cmd)
	return shown, plain && shown == cmd, true
}

// claudeAsksFor reports whether the screen shows Claude Code's prompt for exactly
// this command, with 1 for yes. The conversation cannot say it: a hook of the
// person's own may have changed the command after it was written there (measured).
// warned: the prompt says more about the command, which only the screen shows.
//
// The prompt, measured on 2.1.358 (a line of the frame between dashes):
//
//	 Bash command
//	 <description>
//	╌╌╌╌╌╌
//	 │ <command, wrapped; the bar only when it takes more than one row>
//	╌╌╌╌╌╌
//	 <warning, if any>
//	 Do you want to proceed?
//	 ❯ 1. Yes
//
// A command that does not fit on the screen has lost its top, and is not seen.
func claudeAsksFor(rows []string, cols int, command string) (seen, warned bool) {
	is := func(i int, text string) bool { return i >= 0 && i < len(rows) && strings.TrimSpace(rows[i]) == text }
	above := func(i int, want func(string) bool) int {
		for i--; i >= 0 && !want(strings.TrimSpace(rows[i])); i-- {
		}
		return i
	}
	dashes := func(row string) bool { return len(row) > 0 && strings.Trim(row, "╌") == "" }
	q := above(len(rows), func(row string) bool { return row == "Do you want to proceed?" })
	if q < 0 || !is(q+1, "❯ 1. Yes") && !is(q+1, "1. Yes") ||
		!slices.ContainsFunc(rows[q:], func(row string) bool { return strings.Contains(strings.ToLower(row), "esc to cancel") }) {
		return false, false
	}
	bottom := above(q, dashes)
	top := above(bottom, dashes)
	if top < 0 || above(top, func(row string) bool { return row == "Bash command" }) < 0 {
		return false, false
	}
	for _, row := range rows[bottom+1 : q] {
		warned = warned || strings.TrimSpace(row) != ""
	}
	block := slices.Clone(rows[top+1 : bottom])
	if len(block) > 1 {
		for i, row := range block {
			in, bar := strings.CutPrefix(row, " │")
			if !bar {
				return false, false
			}
			block[i] = "  " + in
		}
	}
	return wrapsTo(command, block, cols), warned
}

// wrapsTo reports whether rows are text as a terminal of cols columns wraps it.
// The white space where a row ends is not on the screen: there the text has a line
// break, or its next word did not fit.
func wrapsTo(text string, rows []string, cols int) bool {
	rest, end := norm.NFC.String(text), 0
	for i, row := range rows {
		if strings.TrimSpace(row) == "" {
			continue // an empty line, or the space the next row begins with
		}
		next := strings.TrimLeftFunc(rest, unicode.IsSpace)
		if word, _, _ := strings.Cut(strings.Join(strings.Fields(next), " "), " "); i > 0 && next != "" &&
			!strings.Contains(rest[:len(rest)-len(next)], "\n") && end+columns(word) < cols-wrapMargin {
			return false
		}
		var ok bool
		if rest, ok = strings.CutPrefix(next, strings.TrimSpace(row)); !ok {
			return false
		}
		end = columns(row)
	}
	return strings.TrimSpace(rest) == ""
}

// wrapMargin is the most columns a frame leaves free at the right.
const wrapMargin = 8

// claudeHelpersMax bounds the entries claudeHelperAsks looks at.
const claudeHelpersMax = 2000

// claudeHelperLog is the one folder Claude Code keeps beside the conversations of
// its helpers: a log, no conversation.
const claudeHelperLog = "model-calls"

// claudeHelperAsks reports whether another agent that the conversation started
// may stand at a prompt: the prompt on screen could then be that one's, which the
// conversation does not show. Host only: it reads the folder beside the
// conversation. Whatever it does not know counts as yes: another folder, a link,
// too many entries, a file that cannot be read.
//
// seen is what an earlier call gave: a file with the same size and time is not
// read again.
func claudeHelperAsks(conversation string, since time.Time, seen map[string]helperSeen) (asks bool, now map[string]helperSeen) {
	dir := filepath.Join(strings.TrimSuffix(conversation, ".jsonl"), "subagents")
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return !os.IsNotExist(err), nil
	}
	defer f.Close()
	es, err := f.ReadDir(claudeHelpersMax + 1)
	if err != nil && err != io.EOF || len(es) > claudeHelpersMax {
		return true, seen
	}
	now = map[string]helperSeen{}
	for _, e := range es {
		if e.IsDir() && e.Name() == claudeHelperLog {
			continue
		}
		if !e.Type().IsRegular() {
			asks = true
			continue
		}
		if !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		h, hit := seen[path]
		if fi, err := e.Info(); err != nil || !hit || h.size != fi.Size() || !h.mtime.Equal(fi.ModTime()) {
			if h, hit = helperFileAsks(path, since); !hit {
				asks = true // not known: asked again the next time
				continue
			}
		}
		now[path] = h
		asks = asks || h.asks
	}
	return asks, now
}

// helperSeen is what one helper's conversation said.
type helperSeen struct {
	size  int64
	mtime time.Time
	asks  bool
}

// helperFileAsks reports whether the conversation of one helper ends in a call
// without a result; known is false when it cannot be read. One that was not
// written since the session began is an earlier run's.
func helperFileAsks(path string, since time.Time) (h helperSeen, known bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return h, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return h, false
	}
	h = helperSeen{size: fi.Size(), mtime: fi.ModTime()}
	if fi.ModTime().Before(since) {
		return h, true
	}
	b, cut, err := readUsageTail(f, fi)
	if err != nil {
		return h, false
	}
	t, ok := parseClaudeRecords(b, cut, since, true)
	h.asks = !ok || len(t.calls) > 0
	return h, true
}

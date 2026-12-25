package channel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// What CuliBox says in a chat. Sentences for the person; none holds a word of
// an agent's.
const (
	sayPaused      = "CuliBox is paused."
	sayPausedNow   = "Paused. Only CuliBox can turn it on again."
	sayNoPause     = "That did not work. Open CuliBox to pause."
	sayOff         = "This project is Off for this chat."
	sayChanged     = "This message is not the one CuliBox sent. Open CuliBox to answer."
	sayGone        = "It is not waiting for this any more."
	sayAnswersOff  = "Answers are off for this project."
	sayHostOff     = "Answers to Host sessions are off."
	sayNotRead     = "That message does not show what it says. Send /status to read it first."
	sayNoText      = "This one takes no text. Use its buttons, or open CuliBox."
	sayTextOnly    = "I can only take text you write yourself."
	sayNoRecord    = "CuliBox could not write its record, so nothing was sent."
	sayNotWhole    = "This message does not show the whole command. Open CuliBox to answer."
	sayOtherStep   = "That question is answered already. Answer the one shown now."
	sayReview      = "Tap Send or Start over."
	sayLookAgain   = "The choice changed. Look again."
	sayChooseOne   = "Choose at least one."
	sayOwnLost     = "Your own words were not kept over a restart. Please start again."
	sayMoved       = "It has moved on. Open CuliBox to read it."
	sayStatusAgain = "Send /status again."
	sayWriteAgain  = "Write it again, please."
	sayWhich       = "For which one?"
	sayNoneWait    = "Nothing waits for you."
	sayNoSession   = "No session to show."
	saySending     = "Sending…"
	sayNotSeen     = "Not seen by the agent yet. Open CuliBox to look."
	sayDropped     = "Messages sent while CuliBox was locked or paused were not used."
	sayConnected   = "Connected to CuliBox."
	sayBye         = "Disconnected from CuliBox."
	sayTest        = "This is a test from CuliBox."
	sayCommands    = "I know /status and /pause."
	sayHelp        = "Reply to a message to answer it.\n/status lists your sessions, /pause stops everything."
	sayOpen        = "Open CuliBox"
	sayAnswered    = "Answered in CuliBox"
	sayEnded       = "Session ended"
	footReply      = "Reply to this message to answer."
)

// How much of a long text a message shows, in characters as chat products
// count them (UTF-16).
const (
	quoteMax  = 3400
	quoteHead = 1200
	quoteTail = 2000
	lineReach = 200 // a cut moves this far to the end of a line
	moreParts = 4   // messages "Show all" may send
	titleMax  = 200
	lineMax   = 60 // a title in a list
)

// What a button brings back: the operation, then an item id and more.
const (
	opNone  = "-" // says something, does nothing
	opPick  = "o" // o:<item>:<question>:<option>
	opNext  = "n" // n:<item>:<question>:<stamp>
	opSend  = "s" // s:<item>:<stamp>
	opAgain = "r" // r:<item>
	opDeny  = "d"
	opAllow = "a"
	opMore  = "m" // the whole text
	opView  = "v" // show an item of a summary
	opList  = "l" // l:<n>: show a line of /status
	opWhich = "w" // the held text is for this item
)

// Which buttons a message has.
const (
	modeAnswer  = "answer"
	modePlain   = "plain"   // nothing that answers
	modeCulibox = "culibox" // "Answered in CuliBox"
	modeEnded   = "ended"   // "Session ended"
	modeNone    = "none"    // never changed
)

// progress is how far the person is with the questions of an item. It holds
// numbers only; their own words are in memory (Service.own).
type progress struct {
	Shape []shape `json:"q,omitempty"`
	Step  int     `json:"step"` // the question on screen; len(Shape) = all answered, look at it and send
	Picks []mark  `json:"picks,omitempty"`
}

type shape struct {
	N     int  `json:"n"`
	Multi bool `json:"multi"`
}

type mark struct {
	Options []int `json:"o,omitempty"`
	Own     bool  `json:"own,omitempty"`
}

// newProgress is the start of these questions.
func newProgress(qs []Question) progress {
	p := progress{Picks: make([]mark, len(qs))}
	for _, q := range qs {
		p.Shape = append(p.Shape, shape{N: len(q.Options), Multi: q.Multi})
	}
	return p
}

// again is the same questions with nothing chosen.
func (p progress) again() progress {
	return progress{Shape: p.Shape, Picks: make([]mark, len(p.Shape))}
}

// stamp names these choices and the person's own words among them. A button that
// sends carries it, so what is sent is what that message showed.
func (p progress) stamp(own map[int]string) string {
	b, _ := json.Marshal(struct {
		P   progress
		Own map[int]string `json:",omitempty"` // none and an empty one are the same
	}{p, own})
	return hashOf(string(b))[:8]
}

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// contentHash names what a source said. It is never empty.
func contentHash(c Content) string {
	b, _ := json.Marshal(c)
	return hashOf(string(b))
}

// draft is everything a message about one entry is made of.
type draft struct {
	id      string // the item's; "" for a session that works
	open    bool   // the item can still be answered
	entry   Entry
	content Content
	read    bool // content is what the source said; false: it could not be read
	level   Level
	caps    Caps
	address string
	prog    progress
	own     map[int]string
}

func (d draft) shows() bool { return d.read && d.level.AtLeast(LevelRead) }

// answers reports whether this message may be answered at all.
func (d draft) answers() bool {
	return d.shows() && d.open && d.level.AtLeast(LevelAnswer) && (d.takesText() || d.takesTaps())
}

func (d draft) takesText() bool { return d.entry.Can.Text && d.caps.Text }

func (d draft) takesTaps() bool {
	return d.caps.Buttons && (d.entry.Can.Choose || d.entry.Can.Deny || d.entry.Can.Allow)
}

func (d draft) questions() []Question {
	if d.entry.Kind != KindQuestion {
		return nil
	}
	return d.content.Questions
}

// reviews: every question has its answer, only Send is left.
func (d draft) reviews() bool {
	n := len(d.questions())
	return n > 1 && d.answers() && d.prog.Step >= n
}

func (d draft) mode() string {
	switch {
	case d.id == "" || !d.entry.Kind.Waits() || !d.caps.Buttons:
		return modeNone
	case d.answers():
		return modeAnswer
	}
	return modePlain
}

// contentMark is contentHash for the record of this message, "" when it shows
// nothing of the content.
func (d draft) contentMark() string {
	if !d.shows() {
		return ""
	}
	return contentHash(d.content)
}

func (d draft) message() Message {
	m := Message{Title: titleOf(d.entry), Line: d.line(), Buttons: d.buttons()}
	if d.shows() {
		m.Quote, _ = cut(d.body(), d.budget())
	}
	if d.answers() && d.takesText() && !d.reviews() {
		m.Foot = append(m.Foot, footReply)
	}
	if d.entry.Note != "" {
		m.Foot = append(m.Foot, d.entry.Note)
	}
	return m
}

// titleOf is "culipulse · probe rollout". Both are names the person gave.
func titleOf(e Entry) string {
	t := oneLine(e.Project)
	if n := oneLine(e.Title); n != "" {
		t += " · " + n
	}
	return t
}

// listOf is a numbered list with a button for each line. It holds at most most
// lines and no more than fit one message of the channel; the rest is counted.
func listOf(caps Caps, title string, lines, data []string, most int) Message {
	room := quoteMax
	if caps.MaxText > 0 {
		room = min(room, caps.MaxText)
	}
	room -= units(title) + 20 // the line that counts the rest
	m := Message{Title: title}
	var buttons []Button
	for i, line := range lines {
		line = fmt.Sprintf("%d %s", i+1, line)
		if room -= units(line) + 1; i == most || room < 0 {
			m.Foot = append(m.Foot, fmt.Sprintf("and %d more", len(lines)-i))
			break
		}
		m.Foot = append(m.Foot, line)
		buttons = append(buttons, Button{Text: fmt.Sprint(i + 1), Data: data[i]})
	}
	if caps.Buttons {
		m.Buttons = inRows(buttons)
	}
	return m
}

// listed is a title as a line of a list.
func listed(e Entry) string {
	t := titleOf(e)
	if units(t) > lineMax {
		t = t[:within(t, lineMax-1)] + "…"
	}
	return t
}

func (d draft) line() string {
	switch d.entry.Kind {
	case KindNotice:
		return "For your information"
	case KindWorking:
		return "Working"
	}
	if !d.shows() {
		return "Waits for you"
	}
	switch d.entry.Kind {
	case KindQuestion:
		n := len(d.questions())
		switch {
		case d.reviews():
			return "Your answers"
		case n > 1 && d.answers():
			return fmt.Sprintf("Asks you, %d of %d", d.prog.Step+1, n)
		}
		return "Asks you"
	case KindPermission:
		return "Asks to run a command"
	}
	if strings.TrimSpace(d.content.Text) == "" {
		return "Finished its turn without a message"
	}
	return "Finished its turn"
}

// body is the whole of what the quote is about, before it is cut to size.
func (d draft) body() string {
	qs := d.questions()
	switch {
	case d.entry.Kind == KindPermission && d.content.Command != "":
		cmd := clean(d.content.Command)
		fence := fenceFor(cmd)
		return fence + "\n" + cmd + "\n" + fence
	case len(qs) == 0:
		return strings.TrimSpace(clean(d.content.Text))
	case d.reviews():
		return d.reviewBody(qs)
	case d.answers():
		return questionBody(qs[min(d.prog.Step, len(qs)-1)])
	}
	all := make([]string, len(qs))
	for i, q := range qs {
		all[i] = questionBody(q)
	}
	return strings.Join(all, "\n\n")
}

// fenceFor is a code fence with more backticks than any in s.
func fenceFor(s string) string {
	fence := "```"
	for strings.Contains(s, fence) {
		fence += "`"
	}
	return fence
}

func questionBody(q Question) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(closeFence(clean(q.Text))))
	for i, o := range q.Options {
		fmt.Fprintf(&b, "\n%d %s", i+1, oneLine(o.Label))
		if s := oneLine(o.Description); s != "" {
			b.WriteString(": " + s)
		}
	}
	return b.String()
}

func (d draft) reviewBody(qs []Question) string {
	out := make([]string, len(qs))
	for i, q := range qs {
		out[i] = oneLine(q.Text) + "\n→ " + oneLine(d.chosen(i, q))
	}
	return strings.Join(out, "\n\n")
}

// chosen is the answer to question i in words.
func (d draft) chosen(i int, q Question) string {
	if i >= len(d.prog.Picks) {
		return ""
	}
	p := d.prog.Picks[i]
	if p.Own {
		return d.own[i]
	}
	var words []string
	for _, o := range p.Options {
		if o < len(q.Options) {
			words = append(words, q.Options[o].Label)
		}
	}
	return strings.Join(words, ", ")
}

// budget is how long the quote may be on this channel.
func (d draft) budget() int {
	if d.caps.MaxText <= 0 {
		return quoteMax
	}
	return min(quoteMax, max(300, d.caps.MaxText-600))
}

// allowable: the message shows the whole command, exactly as it is.
func (d draft) allowable() bool {
	cmd := d.content.Command
	if !d.entry.Can.Allow || !d.entry.Host || strings.TrimSpace(cmd) == "" || clean(cmd) != cmd {
		return false
	}
	_, was := cut(d.body(), d.budget())
	return !was
}

func (d draft) buttons() [][]Button {
	if !d.caps.Buttons {
		return nil
	}
	var rows [][]Button
	if d.answers() {
		switch d.entry.Kind {
		case KindQuestion:
			rows = d.questionButtons()
		case KindPermission:
			var row []Button
			if d.entry.Can.Deny {
				row = append(row, Button{Text: "Deny", Data: opDeny + ":" + d.id})
			}
			if d.allowable() {
				row = append(row, Button{Text: "Allow once", Data: opAllow + ":" + d.id})
			}
			if row != nil {
				rows = append(rows, row)
			}
		}
	}
	if d.shows() && d.id != "" {
		if _, was := cut(d.body(), d.budget()); was {
			rows = append(rows, []Button{{Text: "Show all", Data: opMore + ":" + d.id}})
		}
	}
	return append(rows, openRow(d.address, d.entry.Path)...)
}

func (d draft) stamp() string { return d.prog.stamp(d.own) }

func (d draft) questionButtons() [][]Button {
	n := len(d.questions())
	if n == 0 || len(d.prog.Picks) != n {
		return nil
	}
	if d.reviews() {
		return [][]Button{{
			{Text: "Send", Data: opSend + ":" + d.id + ":" + d.stamp()},
			{Text: "Start over", Data: opAgain + ":" + d.id},
		}}
	}
	if !d.entry.Can.Choose {
		return nil
	}
	step := min(d.prog.Step, n-1)
	q := d.questions()[step]
	var all []Button
	for i := range q.Options {
		text := fmt.Sprint(i + 1)
		if slices.Contains(d.prog.Picks[step].Options, i) {
			text = "✓" + text
		}
		all = append(all, Button{Text: text, Data: fmt.Sprintf("%s:%s:%d:%d", opPick, d.id, step, i)})
	}
	rows := inRows(all)
	if q.Multi && len(q.Options) > 0 {
		text := "Next"
		if n == 1 {
			text = "Send"
		}
		rows = append(rows, []Button{{Text: text, Data: fmt.Sprintf("%s:%s:%d:%s", opNext, d.id, step, d.stamp())}})
	}
	return rows
}

// inRows puts small buttons five to a row.
func inRows(all []Button) [][]Button {
	var rows [][]Button
	for row := range slices.Chunk(all, 5) {
		rows = append(rows, row)
	}
	return rows
}

// openRow is the button that opens CuliBox at path; none without an address.
func openRow(address, path string) [][]Button {
	if address == "" {
		return nil
	}
	if path == "" {
		path = "/"
	}
	return [][]Button{{{Text: sayOpen, URL: address + path}}}
}

// closedRow is the one button left when the wait ended somewhere else.
func closedRow(text, address, path string) [][]Button {
	if rows := openRow(address, path); rows != nil {
		rows[0][0].Text = text
		return rows
	}
	return [][]Button{{{Text: text, Data: opNone}}}
}

// waited is a duration in the words of the list: "12 min".
func waited(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours())/24)
}

// --- text ---

const zwj = '\u200d'

// clean replaces what cannot be seen or changes the direction of the text, so a
// message says what it seems to say. Line breaks and tabs stay, and the joiner
// inside an emoji.
func clean(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	b.Grow(len(s))
	var last rune // the last visible rune
	for i, r := range s {
		switch {
		case r == '\u2028' || r == '\u2029':
			r = '\n'
		case r == zwj:
			next, _ := utf8.DecodeRuneInString(s[i+utf8.RuneLen(zwj):])
			if !isEmoji(last) || !isEmoji(next) {
				r = utf8.RuneError
			}
		case r != '\n' && r != '\t' && unicode.In(r, unicode.Cc, unicode.Cf):
			r = utf8.RuneError
		}
		if r != '\ufe0f' { // an emoji's own style mark
			last = r
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isEmoji(r rune) bool {
	return r >= 0x1F000 && r <= 0x1FAFF || r >= 0x2190 && r <= 0x2BFF
}

// oneLine is clean text on one line, of a length that fits a title.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(clean(s)), " ")
	if units(s) > titleMax {
		s = s[:within(s, titleMax-1)] + "…"
	}
	return s
}

// units is the length of s as chat products count it.
func units(s string) int {
	n := 0
	for _, r := range s {
		n += unitsOf(r)
	}
	return n
}

func unitsOf(r rune) int {
	if r > 0xFFFF {
		return 2
	}
	return 1
}

// within is the byte length of the longest start of s with at most n units.
func within(s string, n int) int {
	for i, r := range s {
		if n -= unitsOf(r); n < 0 {
			return i
		}
	}
	return len(s)
}

// cut shortens a text over budget: its start, how much is left out, its end. It
// cuts at the end of a line when one is near, and closes and opens a code fence
// it goes through.
func cut(s string, budget int) (string, bool) {
	if units(s) <= budget {
		return s, false
	}
	from := lineEndBefore(s, within(s, budget*quoteHead/quoteMax))
	to := within(s, units(s)-budget*quoteTail/quoteMax)
	if i := strings.IndexByte(s[to:], '\n'); i >= 0 && i < lineReach && units(s[to:to+i]) < lineReach {
		to += i + 1
	}
	mid := fmt.Sprintf("… %s characters left out …", thousands(utf8.RuneCountInString(s[from:to])))
	return closeFence(strings.TrimRight(s[:from], "\n")) + "\n\n" + mid + "\n\n" + openFence(s[:to]) + s[to:], true
}

// lineEndBefore moves a cut at i back to the end of a line that is near.
func lineEndBefore(s string, i int) int {
	if j := strings.LastIndexByte(s[:i], '\n'); j > 0 && i-j < lineReach {
		return j + 1
	}
	return i
}

// parts is the whole text in at most n pieces; what does not fit is counted at
// the end of the last one.
func parts(s string, budget, n int) []string {
	var out []string
	open := ""
	for s != "" && len(out) < n {
		piece := s
		if units(open+s) > budget {
			piece = s[:lineEndBefore(s, within(s, budget-units(open)-40))]
		}
		s = s[len(piece):]
		whole := open + piece
		open = openFence(whole)
		out = append(out, closeFence(strings.TrimRight(whole, "\n")))
	}
	if s != "" {
		out[len(out)-1] += fmt.Sprintf("\n\n… %s characters left out …", thousands(utf8.RuneCountInString(s)))
	}
	return out
}

// thousands writes 5300 as "5,300".
func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// fenceAt gives the line that opened the code fence s ends in, and its marker;
// both are "" outside of one.
func fenceAt(s string) (opener, marker string) {
	for line := range strings.Lines(s) {
		line = strings.TrimRight(line, "\r\n")
		t := strings.TrimLeft(line, " ")
		if len(line)-len(t) > 3 {
			continue
		}
		run := len(t) - len(strings.TrimLeft(t, "`"))
		if run == 0 {
			run = len(t) - len(strings.TrimLeft(t, "~"))
		}
		switch {
		case run < 3:
		case marker == "":
			opener, marker = t, t[:run]
		case t[0] == marker[0] && run >= len(marker) && strings.TrimSpace(t[run:]) == "":
			opener, marker = "", ""
		}
	}
	return opener, marker
}

// closeFence ends the code fence s leaves open.
func closeFence(s string) string {
	if _, marker := fenceAt(s); marker != "" {
		return s + "\n" + marker
	}
	return s
}

// openFence is the line that goes on with the fence s leaves open, or "".
func openFence(s string) string {
	opener, marker := fenceAt(s)
	if marker == "" {
		return ""
	}
	if len(opener) > 40 {
		opener = marker
	}
	return opener + "\n"
}

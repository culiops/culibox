package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/mask"
)

// Sessions read and answered from outside CuliBox's own page: what waits for
// its person, what it said, and an answer typed into it. The callers carry it to
// a chat product; this file is what stands between that and a live terminal,
// sometimes one of an agent that runs without asking.
//
// The rules every answer keeps:
//   - It is for one prompt, named by RemoteWait.Prompt, and refused for any other.
//   - Words go in as one paste and one Enter. No typed digit, but the one key of
//     Allow, on Host only.
//   - What a boxed agent writes (its conversation, its live status) may make an
//     answer be refused, and is never enough to have one typed. The terminal must
//     be silent too, before the paste and again before the Enter: an Enter at a
//     permission prompt says yes (measured), and such a prompt is never silent.
//   - A command is allowed only while the terminal shows exactly it.
//   - A prompt is acted on once. After the first key it is over, whatever came
//     of it.

// RemoteKind is what a session waits for.
type RemoteKind string

const (
	RemoteKindWorking    RemoteKind = "working"
	RemoteKindFinished   RemoteKind = "finished"   // its turn ended
	RemoteKindQuestion   RemoteKind = "question"   // it asks, with choices
	RemoteKindPermission RemoteKind = "permission" // it stands at any other prompt
)

// RemoteWait is one session a person can be told about. It holds no word of the
// agent's.
type RemoteWait struct {
	ID, Project, Name, Box string
	Host                   bool // its agent is not in a box
	Kind                   RemoteKind
	// Prompt names what it waits for: the conversation and the pending call or the
	// last message. Another prompt has another name. "" while it works.
	Prompt string
	Since  time.Time
	// Need is what else is in the way: "sso", "store_locked", "login" or "".
	Need string
	// What can be answered now, by RemoteAnswer.
	Text, Choose, Deny, Allow bool
}

// RemoteOption is one choice of a question.
type RemoteOption struct{ Label, Description string }

// RemoteQuestion is one question of a prompt.
type RemoteQuestion struct {
	Text    string
	Options []RemoteOption
	Multi   bool
}

// RemoteContent is what a session says, masked. Command is a permission's whole
// command as it reads, "" when it is something else or cannot be shown whole;
// Text then says in a line what it asks for.
type RemoteContent struct {
	Text      string
	Questions []RemoteQuestion
	Command   string
}

// RemotePick answers one question: options by index, or the person's own words.
type RemotePick struct {
	Options []int
	Own     string
}

// Verdicts of a permission.
const (
	RemoteDeny  = "deny"
	RemoteAllow = "allow"
)

// RemoteAnswer is one of Text, Picks (one for each question) and Verdict.
// Command goes with RemoteAllow: the command that was shown.
type RemoteAnswer struct {
	Text    string
	Picks   []RemotePick
	Verdict string
	Command string
}

// ErrRemoteGone: the session does not wait for that prompt (any more).
var ErrRemoteGone = errors.New("it is not waiting for this any more")

// RemoteRefusal is an answer that was not delivered: why, for the person, and
// whether a key had reached the terminal by then.
type RemoteRefusal struct {
	Reason  string
	Touched bool
}

func (r *RemoteRefusal) Error() string { return r.Reason }

func refuse(reason string) error  { return &RemoteRefusal{Reason: reason} }
func tooLate(reason string) error { return &RemoteRefusal{Reason: reason, Touched: true} }

const (
	sayRunsCommand  = "Text that starts with ! or / would run a command, so it was not sent."
	sayEmpty        = "There is nothing to send."
	sayTooLong      = "That is too long to send: at most 8,000 characters."
	sayControl      = "The text holds control characters, so it was not sent."
	sayLikePrompt   = "The answer or its question holds the words \"esc to cancel\", which CuliBox looks for in the terminal, so it was not sent. Open CuliBox to answer."
	sayBusy         = "The session is not at its prompt right now, so nothing was sent. Try again in a moment."
	sayTerminalOnly = "This can only be answered in CuliBox."
	sayBadPick      = "The answer does not fit the question, so nothing was sent."
	sayOtherCommand = "It is not the command you were shown, so it was not allowed."
	sayNoLogin      = "Its agent is not signed in, so nothing was sent. Open CuliBox."
	sayNeverStill   = "Its terminal keeps changing by itself, so CuliBox cannot type safely. Open CuliBox to answer."
	sayNotSeen      = "CuliBox does not see this command in the terminal. Open CuliBox to answer it."
	sayWarned       = "The terminal shows a warning about this command. Open CuliBox to read it and answer."
	sayStopped      = "Sending was stopped, so nothing was sent."
	sayWait         = "Another key was just sent to it. Try again in a moment."
	sayClosed       = "The question was closed, your answer was not sent."
	sayMoved        = "The session went on by itself, so your answer was not sent."
	sayTyped        = "Your answer is typed at its prompt but was not sent. Open CuliBox to look."
	sayNotShown     = "The terminal did not show your answer at its prompt, so it was not sent. Open CuliBox to look."
	sayWriteFailed  = "Its terminal does not take the answer. Open CuliBox to look."
)

// remoteTextMax is the longest message, in characters.
const remoteTextMax = 8000

// Waits of RemoteAnswer. Vars for the tests.
var (
	// remoteQuiet is how long the terminal must be silent before an answer goes in,
	// remoteReadyWait how long the answer waits for that, and remoteCloseWait the
	// same after a question was closed.
	remoteQuiet     = idleThreshold
	remoteReadyWait = 20 * time.Second
	remoteCloseWait = 30 * time.Second
	// remoteRestless: a terminal that was not silent once for so long is not
	// offered an answer to type (a status line that draws itself every second).
	remoteRestless = time.Minute
	remotePoll     = 250 * time.Millisecond
	remoteClearGap = 300 * time.Millisecond // between clearing the prompt and the paste (measured)
	// remoteStill is the silence between the paste and the Enter: longer than the
	// longest pause in the drawing of a permission prompt (measured: under a second).
	remoteStill     = 2 * time.Second
	remoteStillWait = 10 * time.Second // for it to come
	remoteSeeWait   = 5 * time.Second  // for a prompt to be drawn again
	remoteWriteMax  = 5 * time.Second  // a write the agent does not read is given up
)

// remoteShows is a var for the tests.
var remoteShows = claudeShowsPaste

// RemoteCapable reports whether sessions of this program can be told about.
func RemoteCapable(bin string) bool { return saysItWaits(bin) }

// remoteCall is a tool call of the agent's with no result yet.
type remoteCall struct {
	id     string // as in a prompt's name: with a print of what is asked
	toolID string // the agent's own id of it, "" when it has none
	name   string
	input  []byte
	at     time.Time
}

// remoteTail is what the end of a conversation says about its current turn.
type remoteTail struct {
	turn  string       // names the last record of the turn
	at    time.Time    // when it was written, zero when not known
	text  string       // the last words of the agent's in this turn, "" for none
	login bool         // they say that it could not sign in
	stale bool         // so did its last words of all, in this turn or an earlier one
	calls []remoteCall // made in this session and without a result
	whole bool         // no call can be missing from calls
}

// remoteLook is one reading of a session.
type remoteLook struct {
	kind   RemoteKind // "" when it is not known to wait or work
	prompt string
	conv   string
	reg    string
	path   string // of the conversation
	peek   Peek
	tail   remoteTail
	call   *remoteCall // the one pending call; nil when there is none, or it is not certain which
	end    int64       // of the terminal's output, before anything else was read
	still  bool        // the terminal is silent (remoteQuiet)
	ready  bool        // and SendMessage's guard would type now
}

type remoteCached struct {
	path  string
	mtime time.Time
	size  int64
	tail  remoteTail
}

// remoteTailOf reads the end of the session's own conversation, or gives the last
// reading while the file is the same.
func (m *Manager) remoteTailOf(id string) (t remoteTail, l located, ok bool) {
	l, bound := m.boundTranscript(id)
	if !bound {
		return remoteTail{}, l, false
	}
	f, fi, ok := l.openTranscript()
	if !ok {
		return remoteTail{}, l, false
	}
	defer f.Close()
	m.remoteMu.Lock()
	c, hit := m.remoteCache[id]
	m.remoteMu.Unlock()
	if hit && c.path == l.path && c.size == fi.Size() && c.mtime.Equal(fi.ModTime()) {
		return c.tail, l, true
	}
	b, cut, err := readUsageTail(f, fi)
	if err != nil {
		return remoteTail{}, l, false
	}
	if t, ok = parseClaudeTail(b, cut, l.created); !ok {
		return remoteTail{}, l, false
	}
	m.remoteMu.Lock()
	defer m.remoteMu.Unlock()
	if m.remoteCache == nil {
		m.remoteCache = map[string]remoteCached{}
	}
	m.remoteCache[id] = remoteCached{l.path, fi.ModTime(), fi.Size(), t}
	return t, l, true
}

// boxed reports whether the session's agent runs in a box: its conversation and
// its live status are then the box's to write. A session that is not clearly on
// Host counts as neither for Allow (onHost) and as Host for a warning.
func (s *Session) boxed() bool  { return s.Box != "" || s.Runtime == config.RuntimeBox }
func (s *Session) onHost() bool { return s.Box == "" && s.Runtime == config.RuntimeHost }

// remoteLookAt reads what s waits for. The kind is List's: the same readings
// through the same functions, without what List adds from the credential broker.
func (m *Manager) remoteLookAt(s *Session) remoteLook {
	info := s.Info()
	if info.Status != statusLive || info.AppOpen {
		return remoteLook{}
	}
	p, havePeek, reg := m.peekAndReg(s.ID)
	t, l, ok := m.remoteTailOf(s.ID)
	quiet, silent := s.quietActivity()
	unmoved, _, end := s.terminalNow()
	act, _ := regActivity(info.Activity, quiet, reg, silent)
	act, need, _ := needOf(act, true, p, havePeek, reg == regStatusWaiting)
	lk := remoteLook{reg: reg, path: l.path, end: end, peek: p, tail: t, conv: strings.TrimSuffix(filepath.Base(l.path), ".jsonl")}
	if len(t.calls) == 1 && t.whole && t.calls[0].toolID != "" {
		lk.call = &t.calls[0]
	}
	asks := true
	if reg == regStatusWaiting && l.reg != nil {
		var tool string
		var fits bool
		if len(t.calls) > 0 {
			tool = t.calls[0].name
		}
		if asks, fits = claudeWaitsFor(l.reg.WaitingFor, tool); !fits {
			lk.call = nil // told, but only the terminal can answer it
		}
	}
	lk.still = unmoved >= remoteQuiet
	lk.ready, _ = replyGate(true, info.Activity, reg, silent, p, havePeek)
	lk.ready = lk.ready && lk.still
	switch {
	case !havePeek || !ok:
		if act == "working" {
			lk.kind = RemoteKindWorking
		}
		return lk
	case !asks: // a menu is open
	case reg == regStatusWaiting && len(t.calls) == 0: // a prompt the conversation does not show
		lk.kind, lk.prompt = RemoteKindPermission, lk.conv+":p"+t.turn
	case reg == regStatusWaiting:
		lk.kind, lk.prompt = RemoteKindPermission, lk.conv+":"+t.calls[0].id
		if t.calls[0].name == claudeQuestionTool {
			lk.kind = RemoteKindQuestion
		}
	case act == "working", act == "waiting" && len(t.calls) > 0, backgroundTurn(reg, need):
		// A call without a prompt runs: only the live status says it waits.
		lk.kind = RemoteKindWorking
	case act == "waiting":
		lk.kind, lk.prompt = RemoteKindFinished, lk.conv+":"+t.turn
	}
	return lk
}

// terminalNow is what the terminal itself says: how long nothing came from it or
// went to it, how many writes and resizes it got, and where its output ends.
// Unlike quietActivity it leaves nothing out, our own keys included: right after
// the Esc that closes a question nothing is known yet.
func (s *Session) terminalNow() (silent time.Duration, inputs, end int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rb != nil {
		end = s.rb.end()
	}
	last := s.stirredAt
	if s.lastActivityAt.After(last) {
		last = s.lastActivityAt
	}
	return time.Since(last), s.inputs, end
}

// restless reports whether the terminal was never silent for remoteQuiet in the
// last minute of the wait that began at since.
func (s *Session) restless(since time.Time) bool {
	silent, _, _ := s.terminalNow()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stillAt.After(since) {
		since = s.stillAt
	}
	return silent < remoteQuiet && time.Since(since) > remoteRestless
}

// printedSince is a copy of the terminal's output from offset on.
func (s *Session) printedSince(offset int64) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rb == nil {
		return nil
	}
	return s.rb.bytesFrom(offset)
}

// takesText: a finished turn that a message can follow. A live status is asked
// for: the agent's question is silent, so without one an empty prompt and a
// question look the same.
func (lk remoteLook) takesText() bool {
	return lk.kind == RemoteKindFinished && !lk.tail.login && !lk.peek.Pending && lk.reg != ""
}

// command is the command of a permission prompt (claudeCommand).
func (lk remoteLook) command() (shown string, plain, whole bool) {
	if lk.kind != RemoteKindPermission || lk.call == nil {
		return "", false, false
	}
	return claudeCommand(*lk.call)
}

// allowable: the prompt is one command and a person who reads it has read all of
// it. Whether it is the one on screen is claudeHelperAsks' to say.
func (s *Session) allowable(lk remoteLook) bool {
	shown, plain, whole := lk.command()
	return s.onHost() && whole && plain && mask.Display(shown) == shown && lk.peek.AskFull != ""
}

// helperAsks is claudeHelperAsks with what the last call for s has read: there can
// be hundreds of helpers, and RemoteWaits asks every few seconds.
func (m *Manager) helperAsks(s *Session, conversation string) bool {
	m.remoteMu.Lock()
	seen := m.remoteHelpers[s.ID]
	m.remoteMu.Unlock()
	asks, seen := claudeHelperAsks(conversation, s.Created, seen)
	m.remoteMu.Lock()
	defer m.remoteMu.Unlock()
	if m.remoteHelpers == nil {
		m.remoteHelpers = map[string]map[string]helperSeen{}
	}
	m.remoteHelpers[s.ID] = seen
	return asks
}

// remoteSession is a live session whose agent can say it waits.
func (m *Manager) remoteSession(id string) (s *Session, bin string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s = m.sessions[id]; s == nil || !saysItWaits(s.Bin) {
		return nil, "", false
	}
	return s, s.Bin, true
}

// RemoteWaits is every session that works or waits, oldest first. Left out are
// shells and agents CuliBox cannot read, ended sessions, an app's, and one that
// never had a turn.
func (m *Manager) RemoteWaits() []RemoteWait {
	var out []RemoteWait
	listed := map[string]bool{}
	for _, in := range m.List() {
		s, bin, ok := m.remoteSession(in.ID)
		if !ok || in.Exited {
			continue
		}
		listed[in.ID] = true
		lk := m.remoteLookAt(s)
		if lk.kind == "" {
			continue
		}
		w := RemoteWait{ID: in.ID, Project: in.Agent, Name: in.Name, Box: in.Box, Host: !s.boxed(),
			Kind: lk.kind, Prompt: lk.prompt, Since: remoteSince(in, lk)}
		switch in.Need {
		case "sso", "store_locked", "login":
			w.Need = in.Need
		}
		if lk.kind == RemoteKindFinished && lk.tail.login {
			w.Need = "login"
		}
		if w.Need != "login" {
			w.Text = takesPastedText(bin) && (lk.takesText() || lk.kind == RemoteKindQuestion && lk.call != nil && closesPrompt(bin)) && !s.restless(w.Since)
			if w.Text && lk.kind == RemoteKindQuestion {
				_, w.Choose = claudeQuestions(*lk.call)
			}
			w.Deny = lk.kind == RemoteKindPermission && lk.call != nil && closesPrompt(bin)
			w.Allow = w.Deny && allowsOnce(bin) && s.allowable(lk) && !m.helperAsks(s, lk.path)
		}
		out = append(out, w)
	}
	m.remoteMu.Lock()
	defer m.remoteMu.Unlock()
	for id := range m.remoteCache {
		if !listed[id] {
			delete(m.remoteCache, id)
		}
	}
	for id := range m.remoteHelpers {
		if !listed[id] {
			delete(m.remoteHelpers, id)
		}
	}
	return out
}

// remoteSince is since when it waits: the later of what List saw and what the
// conversation says, since a new prompt can follow within one state. The
// conversation's time can only be in the past and in this session.
func remoteSince(in Info, lk remoteLook) time.Time {
	var at time.Time
	if in.StateSince != nil {
		at = *in.StateSince
	}
	if t := lk.tail.at; t.After(at) && t.After(in.Created) && !t.After(time.Now()) {
		at = t
	}
	if at.IsZero() {
		at = in.Created
	}
	return at
}

// RemoteRead is what the session says at this prompt; for a working one (prompt
// "") its last words. ErrRemoteGone when the prompt is another one by now.
func (m *Manager) RemoteRead(id, prompt string) (RemoteContent, error) {
	s, _, ok := m.remoteSession(id)
	if !ok {
		return RemoteContent{}, ErrRemoteGone
	}
	lk := m.remoteLookAt(s)
	if lk.kind == "" || lk.prompt != prompt {
		return RemoteContent{}, ErrRemoteGone
	}
	c := RemoteContent{Text: mask.Display(lk.tail.text)}
	switch lk.kind {
	case RemoteKindWorking:
		if c.Text == "" && !lk.tail.stale {
			c.Text = lk.peek.Text // masked already
		}
	case RemoteKindQuestion:
		qs, _ := claudeQuestions(lk.tail.calls[0])
		for _, q := range qs {
			mq := RemoteQuestion{Text: mask.Display(q.Text), Multi: q.Multi}
			for _, o := range q.Options {
				mq.Options = append(mq.Options, RemoteOption{mask.Display(o.Label), mask.Display(o.Description)})
			}
			c.Questions = append(c.Questions, mq)
		}
	case RemoteKindPermission:
		if shown, _, whole := lk.command(); whole {
			c.Command = mask.Display(shown)
		} else if len(lk.tail.calls) > 0 {
			c.Text = askLine(lk.tail.calls[0].name, lk.tail.calls[0].input)
		}
	}
	return c, nil
}

// remoteMessage is text as it is typed, or why it is not.
func remoteMessage(text string) (string, error) {
	text = norm.NFC.String(strings.ReplaceAll(text, "\r\n", "\n")) // as the agent draws and stores it (measured)
	text = strings.TrimSpace(strings.ReplaceAll(text, "\t", "    "))
	switch {
	case blank(text):
		return "", refuse(sayEmpty)
	case utf8.RuneCountInString(text) > remoteTextMax:
		return "", refuse(sayTooLong)
	case !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return r != '\n' && unicode.IsControl(r) }):
		return "", refuse(sayControl)
	case claudeShowsPrompt(text): // an agent's question can hold it too
		return "", refuse(sayLikePrompt)
	case claudeRunsAsCommand(text):
		return "", refuse(sayRunsCommand)
	}
	return claudeEnds(text), nil
}

// blank reports whether text shows nothing.
func blank(text string) bool {
	return !strings.ContainsFunc(text, func(r rune) bool { return !unseen(r) })
}

// remoteAnswerText is the message that answers a closed question.
func remoteAnswerText(lk remoteLook, a RemoteAnswer) (string, error) {
	lines := []string{claudeAnswerHead}
	if a.Text != "" {
		if blank(a.Text) {
			return "", refuse(sayEmpty)
		}
		return remoteMessage(claudeAnswerHead + "\n" + strings.TrimSpace(a.Text))
	}
	qs, ok := claudeQuestions(*lk.call)
	if !ok || len(a.Picks) != len(qs) {
		return "", refuse(sayBadPick)
	}
	for i, p := range a.Picks {
		if p.Own != "" && blank(p.Own) {
			return "", refuse(sayEmpty)
		}
		own := p.Own != ""
		if own == (len(p.Options) > 0) || len(p.Options) > 1 && !qs[i].Multi {
			return "", refuse(sayBadPick)
		}
		for j, o := range p.Options {
			if o < 0 || o >= len(qs[i].Options) || slices.Contains(p.Options[:j], o) {
				return "", refuse(sayBadPick)
			}
		}
		lines = append(lines, claudeAnswerLine(qs[i], p))
	}
	return remoteMessage(strings.Join(lines, "\n"))
}

// receiptOf is a print of a message that does not depend on its white space.
func receiptOf(text string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(norm.NFC.String(text)), " ")))
	return hex.EncodeToString(sum[:])
}

// RemoteAnswer delivers an answer to exactly this prompt, or refuses:
// ErrRemoteGone, or a *RemoteRefusal that says whether the terminal was touched.
// It holds the session's answer lock from the first check to the last key, so no
// two answers mix (Answer and SendMessage take it too). It can take half a
// minute. The receipt is for RemoteArrived.
func (m *Manager) RemoteAnswer(ctx context.Context, id, prompt string, a RemoteAnswer) (receipt string, err error) {
	s, bin, ok := m.remoteSession(id)
	if !ok || prompt == "" {
		return "", ErrRemoteGone
	}
	s.answerMu.Lock()
	defer s.answerMu.Unlock()
	lk := m.remoteLookAt(s)
	if lk.prompt != prompt || s.remoteActed == prompt {
		return "", ErrRemoteGone
	}
	given := 0
	for _, is := range []bool{a.Text != "", len(a.Picks) > 0, a.Verdict != ""} {
		if is {
			given++
		}
	}
	switch {
	case given == 0:
		return "", refuse(sayEmpty)
	case given > 1:
		return "", refuse(sayBadPick)
	case lk.kind == RemoteKindPermission:
		return "", m.remoteVerdict(ctx, s, bin, lk, a)
	case a.Verdict != "":
		return "", refuse(sayBadPick)
	case lk.kind == RemoteKindFinished && lk.tail.login:
		return "", refuse(sayNoLogin)
	case !takesPastedText(bin):
		return "", refuse(sayTerminalOnly)
	case lk.kind == RemoteKindFinished:
		return m.remoteText(ctx, s, lk, a)
	case lk.kind == RemoteKindQuestion && lk.call != nil && closesPrompt(bin):
		return m.remoteChoice(ctx, s, lk, a)
	}
	return "", refuse(sayTerminalOnly)
}

// remoteText answers a finished turn. s.answerMu is held.
func (m *Manager) remoteText(ctx context.Context, s *Session, lk remoteLook, a RemoteAnswer) (string, error) {
	if len(a.Picks) > 0 {
		return "", refuse(sayBadPick)
	}
	text, err := remoteMessage(a.Text)
	if err != nil {
		return "", err
	}
	if !lk.takesText() {
		return "", refuse(sayTerminalOnly)
	}
	at, err := m.remoteReady(ctx, s, remoteReadyWait, func(now remoteLook) (bool, error) {
		if now.prompt != lk.prompt {
			return false, ErrRemoteGone
		}
		return now.takesText() && now.ready, nil
	})
	if err != nil {
		return "", err
	}
	s.remoteActed = lk.prompt
	return m.remoteType(ctx, s, at, text, sayMoved)
}

// remoteChoice answers a question: it closes it, and only at the empty prompt
// after it does the answer go in, as a message. s.answerMu is held.
func (m *Manager) remoteChoice(ctx context.Context, s *Session, lk remoteLook, a RemoteAnswer) (string, error) {
	text, err := remoteAnswerText(lk, a)
	if err != nil {
		return "", err
	}
	// The paste will need a silent terminal. A question is silent, so what draws
	// now goes on after it, and the answer would be lost with the question.
	if _, err := m.remoteReady(ctx, s, remoteReadyWait, func(now remoteLook) (bool, error) {
		if now.prompt != lk.prompt || now.call == nil {
			return false, ErrRemoteGone
		}
		return now.still, nil
	}); err != nil {
		return "", err
	}
	if s.escGate() != nil {
		return "", refuse(sayWait)
	}
	s.remoteActed = lk.prompt
	if s.remoteWrite(claudeEsc) != nil {
		return "", tooLate(sayWriteFailed)
	}
	asked := lk.call.toolID
	at, err := m.remoteReady(ctx, s, remoteCloseWait, func(now remoteLook) (bool, error) {
		open := slices.ContainsFunc(now.tail.calls, func(c remoteCall) bool { return c.toolID == asked })
		return now.takesText() && now.ready && now.conv == lk.conv && !open, nil
	})
	if err != nil {
		return "", tooLate(sayClosed)
	}
	return m.remoteType(ctx, s, at, text, sayClosed)
}

// remoteReady waits up to max until want holds. want ends the wait with its error.
func (m *Manager) remoteReady(ctx context.Context, s *Session, max time.Duration, want func(remoteLook) (bool, error)) (remoteLook, error) {
	for end := time.Now().Add(max); ; {
		lk := m.remoteLookAt(s)
		ok, err := want(lk)
		if err != nil {
			return lk, err
		}
		if ok && ctx.Err() == nil {
			return lk, nil
		}
		if !time.Now().Before(end) {
			if !lk.still {
				return lk, refuse(sayNeverStill)
			}
			return lk, refuse(sayBusy)
		}
		select {
		case <-ctx.Done():
			return lk, refuse(sayStopped)
		case <-time.After(remotePoll):
		}
	}
}

// remoteType clears the prompt, pastes text and presses Enter. at is the reading
// the guard passed on. An Enter at a permission prompt can say yes, so it needs
// the terminal's own word that the text stands at the agent's prompt: it shows
// the paste and, since that reading, no other prompt, and then it is silent, which
// a permission prompt is not. Nothing may
// have changed since the guard, and nobody may have typed or resized since the
// first key. From here on the terminal is touched; moved is what is said when
// nothing was pasted.
func (m *Manager) remoteType(ctx context.Context, s *Session, at remoteLook, text, moved string) (string, error) {
	same := func() bool {
		now := m.remoteLookAt(s)
		return now.conv == at.conv && now.reg == at.reg && now.tail.turn == at.tail.turn && len(now.tail.calls) == 0 && !now.peek.Pending
	}
	// A prompt that opened since the guard's reading, the first key included.
	prompted := func() bool { return claudeShowsPrompt(string(s.printedSince(at.end))) }
	_, inputs, _ := s.terminalNow()
	if s.remoteWrite(claudeClear) != nil {
		return "", tooLate(sayWriteFailed)
	}
	time.Sleep(remoteClearGap)
	_, _, from := s.terminalNow()
	if !same() || prompted() || ctx.Err() != nil {
		return "", tooLate(moved)
	}
	if s.remoteWrite(claudePaste(text)) != nil {
		return "", tooLate(sayWriteFailed)
	}
	pasted := time.Now()
	for {
		time.Sleep(min(remotePoll, remoteStill))
		shown := remoteShows(s.printedSince(from), text) && !prompted()
		unchanged := same()
		silent, sent, _ := s.terminalNow() // last: nothing else is asked before the Enter
		still := silent >= remoteStill
		if !unchanged || ctx.Err() != nil || sent != inputs+2 || !still && time.Since(pasted) >= remoteStillWait {
			return "", tooLate(sayTyped)
		}
		if still && !shown {
			return "", tooLate(sayNotShown)
		}
		if still {
			break
		}
	}
	if s.remoteWrite(claudeEnter) != nil {
		return "", tooLate(sayTyped)
	}
	return receiptOf(text), nil
}

// remoteWrite is writeAction, given up after remoteWriteMax: an agent that does
// not read its terminal holds a long write, and the answer lock with it. What was
// held goes in if it ever reads again; the Enter does not.
func (s *Session) remoteWrite(b []byte) error {
	done := make(chan error, 1)
	go func() {
		_, err := s.writeAction(b)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(remoteWriteMax):
		return errors.New("the terminal does not take input")
	}
}

// remoteVerdict answers a permission prompt with one key: Esc, or on Host the
// one for "yes, this once". s.answerMu is held.
func (m *Manager) remoteVerdict(ctx context.Context, s *Session, bin string, lk remoteLook, a RemoteAnswer) error {
	var choice string
	switch {
	case a.Verdict == RemoteDeny && lk.call != nil && closesPrompt(bin):
		choice = "no"
	case a.Verdict == RemoteAllow && lk.call != nil && allowsOnce(bin) && s.allowable(lk):
		if shown, _, _ := lk.command(); a.Command != shown {
			return refuse(sayOtherCommand)
		}
		choice = "yes"
	default:
		return refuse(sayTerminalOnly)
	}
	same := func(p Peek) bool { return p.askID == lk.call.toolID }
	if ctx.Err() != nil {
		return refuse(sayStopped)
	}
	var err error
	if choice == "no" {
		err = m.answerPrompt(s, choice, same)
	} else if m.helperAsks(s, lk.path) { // first: it can take seconds
		return refuse(sayTerminalOnly)
	} else {
		err = m.remoteAllow(ctx, s, a.Command, same)
	}
	var refused *RemoteRefusal
	switch {
	case errors.As(err, &refused):
		return err
	case err == nil:
		s.remoteActed = lk.prompt
		return nil
	case errors.Is(err, ErrNotBlocked), errors.Is(err, ErrPromptChanged):
		return ErrRemoteGone
	case errors.Is(err, ErrTooSoon):
		return refuse(sayWait)
	}
	return tooLate(sayWriteFailed)
}

// remoteAllow types the key for yes while the terminal shows the prompt for
// exactly this command. It has the agent draw its screen again (a resize, no key)
// and reads it last, after the live status and the conversation, right before the
// key. s.answerMu is held.
func (m *Manager) remoteAllow(ctx context.Context, s *Session, command string, same func(Peek) bool) error {
	_, inputs, from := s.terminalNow()
	s.ForceRedraw()
	for end := time.Now().Add(remoteSeeWait); ; {
		why := ""
		err := m.answerPrompt(s, "yes", func(p Peek) bool {
			if !same(p) {
				return false
			}
			if why = s.showsCommand(command, from, inputs+1); why == "" && ctx.Err() != nil {
				why = sayStopped
			}
			return why == ""
		})
		if why == "" {
			return err
		}
		if why == sayWarned || ctx.Err() != nil || !time.Now().Before(end) {
			return refuse(why)
		}
		time.Sleep(remotePoll)
	}
}

// showsCommand is "" when the screen, as it was drawn since from, shows the prompt
// for exactly this command, and nobody typed or resized since (inputs); else why
// it is not allowed.
func (s *Session) showsCommand(command string, from, inputs int64) string {
	s.mu.Lock()
	rows, cols := int(s.rows), int(s.cols)
	s.mu.Unlock()
	screen, ok := screenAfter(s.printedSince(from), rows, cols)
	seen, warned := false, false
	if ok {
		seen, warned = claudeAsksFor(screen, cols, command)
	}
	switch _, now, _ := s.terminalNow(); {
	case !seen || now != inputs:
		return sayNotSeen
	case warned:
		return sayWarned
	}
	return ""
}

// RemoteArrived reports whether the agent has what the receipt is for: the
// message is in the conversation after the prompt, or for "" (a verdict) the call
// has its result. A boxed agent can fake either; it decides one line in a chat.
func (m *Manager) RemoteArrived(id, prompt, receipt string) bool {
	s, _, ok := m.remoteSession(id)
	conv, after, named := strings.Cut(prompt, ":")
	if !ok || !named {
		return false
	}
	if receipt == "" {
		lk := m.remoteLookAt(s)
		return lk.conv == conv && !slices.ContainsFunc(lk.tail.calls, func(c remoteCall) bool { return c.id == after })
	}
	l, bound := m.boundTranscript(id)
	if !bound || strings.TrimSuffix(filepath.Base(l.path), ".jsonl") != conv {
		return false
	}
	f, fi, ok := l.openTranscript()
	if !ok {
		return false
	}
	defer f.Close()
	b, _, err := readUsageTail(f, fi)
	return err == nil && claudeHeard(b, after, receipt)
}

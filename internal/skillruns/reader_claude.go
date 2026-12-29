package skillruns

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/boxread"
)

// What Claude Code writes in a transcript (measured 2026-12-28). The format is
// its own and may change with any release.
const (
	claudeAgent     = "claude"
	claudeSkillTool = "Skill"
	claudeAskTool   = "AskUserQuestion"
	claudeWriteTool = "Write"
	claudeMemoryDir = "memory"                          // the folder a memory note is saved in
	claudeBaseDir   = "Base directory for this skill: " // starts the text a skill loads
	claudeArguments = "\nARGUMENTS:"                    // what follows is this run's, not the skill's
	claudeSkillDir  = "${CLAUDE_SKILL_DIR}"             // how a skill's file names its folder
	claudeStopped   = "[Request interrupted by user"
)

// claudeRefusals start the result of a tool call the person did not allow.
var claudeRefusals = []string{
	"The user doesn't want to proceed with this tool use",
	"The user doesn't want to take this action right now",
}

// claudeLine is what is read of one record. What is not named here, as most of
// what a tool gave back, is never decoded.
type claudeLine struct {
	Type             string        `json:"type"`
	Subtype          string        `json:"subtype"`
	UUID             string        `json:"uuid"`
	SessionID        string        `json:"sessionId"`
	Timestamp        string        `json:"timestamp"`
	IsSidechain      bool          `json:"isSidechain"` // a subagent's
	IsMeta           bool          `json:"isMeta"`      // written by Claude Code itself, as the user
	IsCompactSummary bool          `json:"isCompactSummary"`
	PromptSource     string        `json:"promptSource"`
	Origin           *claudeOrigin `json:"origin"`
	SourceToolUseID  string        `json:"sourceToolUseID"`
	Message          *struct {
		ID      string          `json:"id"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	// Attachment is how a message sent while the agent was at work is kept: it
	// has no record of its own as the user.
	Attachment *struct {
		Type        string          `json:"type"`
		CommandMode string          `json:"commandMode"`
		Origin      *claudeOrigin   `json:"origin"`
		IsMeta      bool            `json:"isMeta"`
		Prompt      json.RawMessage `json:"prompt"`
	} `json:"attachment"`
	ToolUseResult json.RawMessage `json:"toolUseResult"` // read only for a question dialog
	Content       json.RawMessage `json:"content"`       // of a system record
}

type claudeOrigin struct {
	Kind string `json:"kind"`
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// claudeStart is where a skill or a command was started. A command the person
// typed is a skill when the loaded text follows, or when it is wanted by name:
// /model and /compact look the same and are no skills.
type claudeStart struct {
	name, session, uuid string
	at                  time.Time
	// n counts every Skill call and command of the file, wanted or not, so that
	// a run's id does not depend on what is wanted.
	n       int
	started bool // a command that is a run already
	typed   bool // the person typed it as a command
}

type claudeReader struct {
	tier Tier
	want func(skill string) bool
	// only, when set, says which lines are read at all.
	only func(line []byte) bool
	// look, with only, asks just whether a wanted run is in the file: reading
	// ends at the first, and a line that is passed by is counted as unread when
	// it is no record.
	look bool
	// stop, when set, says the time for reading ran out.
	stop func() bool
	out  Transcript
	seen map[string]struct{} // record ids
	asks map[string]bool     // question dialogs without an answer yet; true: the call brought answers (claudePrefilled)
	last time.Time           // of the latest record

	saving map[string]SavedNote // memory notes being written, by the call's id

	open    *Run // the run under way, when its skill is wanted
	starts  int  // Skill calls and commands so far
	said    int  // messages of the person in the open run
	loadID  string
	command claudeStart // the latest command, until its loaded text or a turn

	agentID   string // the agent's latest message with words
	agentText []byte
	agentOver bool
	// The end of agentText, cleaned once: many messages can follow one of the
	// agent's, and it may be long.
	before                  string
	beforeMade, beforeIsOut bool
}

// ReadClaude reads one Claude Code transcript. tier is where the caller found
// it; want says which skills are kept. A line that cannot be read is counted,
// never an error: an error means r failed.
func ReadClaude(r io.Reader, tier Tier, want func(skill string) bool) (Transcript, error) {
	return newClaudeReader(tier, want).read(r)
}

// readClaudeStarts is ReadClaude for a list of what ran: only the lines that
// can start a run are decoded, which is many times faster. Its runs have no
// messages, counts or times of their end.
func readClaudeStarts(r io.Reader, tier Tier) (Transcript, error) {
	return newClaudeStartsReader(tier).read(r)
}

func newClaudeStartsReader(tier Tier) *claudeReader {
	c := newClaudeReader(tier, func(string) bool { return true })
	c.only = claudeMayStart
	return c
}

// claudeMayStart reports a line that may hold a Skill call, a command or the
// text a skill loaded.
func claudeMayStart(line []byte) bool {
	return bytes.Contains(line, []byte(`"`+claudeSkillTool+`"`)) || bytes.Contains(line, []byte("command-name")) ||
		bytes.Contains(line, []byte(claudeBaseDir))
}

func newClaudeReader(tier Tier, want func(skill string) bool) *claudeReader {
	return &claudeReader{
		tier: tier, want: want,
		out:  Transcript{Runs: []Run{}, Texts: map[string]string{}},
		seen: map[string]struct{}{},
		asks: map[string]bool{},

		saving: map[string]SavedNote{},
	}
}

func (c *claudeReader) read(r io.Reader) (Transcript, error) {
	lines := boxread.NewLineReader(r, boxread.MaxLineBytes)
	for {
		line, _, over, err := lines.Next()
		switch {
		case over:
			c.unread()
		case c.only != nil && !c.only(line):
			if rec := bytes.TrimSpace(line); c.look && len(rec) > 0 && (rec[0] != '{' || !json.Valid(rec)) {
				c.unread()
			}
		case len(bytes.TrimSpace(line)) > 0:
			c.record(line)
		}
		if c.look && c.open != nil {
			return c.out, nil
		}
		if err == nil {
			continue
		}
		c.end(EndedSessionEnd, c.last)
		if errors.Is(err, io.EOF) {
			err = nil
		}
		return c.out, err
	}
}

func (c *claudeReader) unread() {
	if c.open != nil {
		c.open.Unread++
		return
	}
	c.out.Unread++
}

func (c *claudeReader) record(line []byte) {
	var l claudeLine
	if json.Unmarshal(line, &l) != nil {
		c.unread()
		return
	}
	switch l.Type {
	case "user", "assistant", "attachment", "system":
	default:
		return
	}
	if l.IsSidechain || c.again(l.UUID) {
		return
	}
	if !safeID(l.UUID) {
		l.UUID = "" // records carry it
	}
	at := claudeTime(l.Timestamp)
	if !at.IsZero() {
		c.last = at
	}
	switch l.Type {
	case "user":
		c.user(&l, at)
	case "assistant":
		c.assistant(&l, at)
	case "attachment":
		c.queued(&l, at)
	case "system":
		var s string
		if l.Subtype == "local_command" && json.Unmarshal(l.Content, &s) == nil {
			if name, ok := claudeCommandName(s); ok {
				c.starts++
				if name == "clear" {
					c.clear(at)
				}
			}
		}
	}
}

// again reports a record that was already read, and remembers this one.
func (c *claudeReader) again(uuid string) bool {
	if uuid == "" {
		return false
	}
	if _, ok := c.seen[uuid]; ok {
		return true
	}
	if !safeID(uuid) || len(c.seen) >= maxSeen {
		c.unread() // it is read, but cannot be told from a second copy
		return false
	}
	c.seen[uuid] = struct{}{}
	return false
}

func (c *claudeReader) user(l *claudeLine, at time.Time) {
	if l.Message == nil || l.Message.Role != "user" || l.IsCompactSummary {
		return
	}
	blocks, ok := claudeBlocks(l.Message.Content)
	if !ok {
		c.unread()
		return
	}
	if l.IsMeta {
		c.loaded(l, blocks)
		return
	}
	c.command = claudeStart{} // its text comes first, or not at all

	var texts []string
	results := 0
	for _, b := range blocks {
		if b.Type == "tool_result" {
			results++
		}
	}
	for _, b := range blocks {
		switch {
		case b.Type == "tool_result":
			c.result(l, b, results == 1, at)
		case b.Type != "text":
		case strings.HasPrefix(b.Text, claudeStopped):
			if c.open != nil {
				c.open.Interrupts++
			}
		default:
			texts = append(texts, b.Text)
		}
	}
	if !claudeFromPerson(l.PromptSource, l.Origin) {
		return
	}
	if len(texts) > 0 {
		if name, ok := claudeCommandName(texts[0]); ok {
			c.slash(claudeStart{name: name, session: l.SessionID, uuid: l.UUID, at: at})
			return
		}
	}
	c.message(claudeHow(l.PromptSource), texts, at, l.UUID)
}

// claudeFromPerson reports a record of the person's: not a program's, the
// harness's or another agent's.
func claudeFromPerson(promptSource string, origin *claudeOrigin) bool {
	return promptSource != "sdk" && promptSource != "system" && (origin == nil || origin.Kind == "human")
}

func claudeHow(promptSource string) string {
	switch promptSource {
	case "typed":
		return HowTyped
	case "queued":
		return HowQueued
	case "suggestion_accepted":
		return HowAccepted
	}
	return HowUnknown
}

// claudeCommandName is the command of a record of a slash command.
func claudeCommandName(text string) (string, bool) {
	if !strings.HasPrefix(text, "<command-name>") && !strings.HasPrefix(text, "<command-message>") {
		return "", false
	}
	_, rest, ok := strings.Cut(text, "<command-name>")
	if !ok {
		return "", false
	}
	name, _, ok := strings.Cut(rest, "</command-name>")
	// A copy: the name can be held after the record, which may be long.
	return strings.Clone(strings.TrimPrefix(strings.TrimSpace(name), "/")), ok
}

// queued takes a message the person sent while the agent was at work.
func (c *claudeReader) queued(l *claudeLine, at time.Time) {
	a := l.Attachment
	if a == nil || a.Type != "queued_command" || a.CommandMode != "prompt" {
		return
	}
	// The record and what it carries both have to be the person's. An
	// attachment without an origin is not known to be.
	if l.IsMeta || a.IsMeta || l.IsCompactSummary || !claudeFromPerson(l.PromptSource, l.Origin) ||
		a.Origin == nil || !claudeFromPerson("", a.Origin) {
		return
	}
	blocks, ok := claudeBlocks(a.Prompt)
	if !ok {
		c.unread()
		return
	}
	var texts []string
	for _, b := range blocks {
		if b.Type == "text" {
			texts = append(texts, b.Text)
		}
	}
	c.message(HowQueued, texts, at, l.UUID)
}

// message adds what the person wrote. A part that starts with < was put there
// by the harness or an editor.
func (c *claudeReader) message(how string, parts []string, at time.Time, uuid string) {
	var own []string
	for _, p := range parts {
		if !strings.HasPrefix(p, "<") {
			own = append(own, p)
		}
	}
	if c.open == nil || len(own) == 0 {
		return
	}
	if c.agentOver {
		c.open.Unread++ // the agent's words before this one were not read
	}
	if !c.beforeMade {
		c.before, c.beforeIsOut = cleanTail(string(c.agentText), maxBeforeRunes)
		c.beforeMade = true
	}
	// Words of the agent's after this one begin anew, so that no text is
	// cleaned more often than it was read.
	c.agentID = ""
	c.add(Message{At: at, How: how, Before: c.before, Text: strings.Join(own, "\n"), UUID: uuid}, c.beforeIsOut)
}

// add cleans one message of the person's and ends the run at its last one.
// m.Before is clean already; beforeOut says a credential left it out.
func (c *claudeReader) add(m Message, beforeOut bool) {
	r := c.open
	if r == nil {
		return
	}
	out := len(m.Text) > maxMessageBytes
	if !out {
		if m.Text, out = Clean(m.Text, maxTextRunes); !out && m.Text == "" {
			return
		}
	}
	if out || beforeOut {
		r.LeftOut++
	}
	// A picked answer is its question and its choice: one is nothing alone.
	if !out && !(beforeOut && m.How == HowPicked) {
		r.Messages = append(r.Messages, m)
	}
	if c.said++; c.said == maxRunMessages {
		c.end(EndedMessages, m.At)
	}
}

func (c *claudeReader) assistant(l *claudeLine, at time.Time) {
	if l.Message == nil || l.Message.Role != "assistant" {
		return
	}
	c.command = claudeStart{}
	blocks, ok := claudeBlocks(l.Message.Content)
	if !ok {
		c.unread()
		return
	}
	for _, b := range blocks {
		switch {
		case b.Type == "text":
			c.heard(l.Message.ID, b.Text)
		case b.Type == "tool_use" && b.Name == claudeSkillTool:
			var in struct {
				Skill string `json:"skill"`
			}
			if json.Unmarshal(b.Input, &in) != nil {
				in.Skill = ""
			}
			c.starts++
			c.start(claudeStart{name: strings.TrimPrefix(in.Skill, "/"), session: l.SessionID, uuid: l.UUID, at: at, n: c.starts})
			c.loadID = b.ID
		case b.Type == "tool_use" && b.Name == claudeAskTool:
			if !safeID(b.ID) || len(c.asks) >= maxAsks {
				c.unread()
				continue
			}
			c.asks[b.ID] = claudePrefilled(b.Input)
		case b.Type == "tool_use" && b.Name == claudeWriteTool && c.tier == TierHost && c.only == nil:
			c.saves(l.SessionID, b)
		}
	}
}

// maxSaving bounds the writes of notes that wait for their result, maxSaved
// the notes kept of one transcript: real ones hold a few.
const (
	maxSaving = 64
	maxSaved  = 2000
)

// saves takes note of a Write of a memory note: a file directly in a folder
// named memory. Not an Edit: that may be of a note a box wrote.
func (c *claudeReader) saves(session string, b claudeBlock) {
	var in struct {
		FilePath string `json:"file_path"`
	}
	if !safeID(b.ID) || len(c.saving) >= maxSaving || !claudeSession.MatchString(session) ||
		json.Unmarshal(b.Input, &in) != nil || !path.IsAbs(in.FilePath) {
		return
	}
	file := path.Clean(in.FilePath)
	name := path.Base(file)
	if dir := path.Dir(file); path.Base(dir) == claudeMemoryDir && len(dir) <= maxFolderBytes &&
		strings.HasSuffix(name, ".md") && len(name) <= maxNoteName {
		c.saving[b.ID] = SavedNote{Session: session, Dir: strings.Clone(path.Dir(file)), Name: strings.Clone(name)}
	}
}

// heard keeps the agent's latest words. One message of the agent's is written
// as one record for each part of it.
func (c *claudeReader) heard(id, text string) {
	if id == "" || id != c.agentID {
		c.agentID, c.agentText, c.agentOver = id, c.agentText[:0], false
	}
	c.beforeMade = false
	switch {
	case c.agentOver:
	case len(c.agentText)+1+len(text) > maxAgentBytes:
		c.agentText, c.agentOver = nil, true
	default:
		if len(c.agentText) > 0 {
			c.agentText = append(c.agentText, '\n')
		}
		c.agentText = append(c.agentText, text...)
	}
}

// start ends the run under way and begins the next one, when its skill is
// wanted.
func (c *claudeReader) start(s claudeStart) {
	c.end(EndedNextSkill, s.at)
	c.loadID = ""
	switch {
	case !safeSkill(s.name):
		c.out.Unread++
		return
	case !c.want(s.name):
		return
	}
	r := &Run{Skill: s.name, Agent: claudeAgent, Session: s.session, Tier: c.tier, Start: s.at, Messages: []Message{}, UUID: s.uuid,
		Command: s.typed}
	if !claudeSession.MatchString(s.session) {
		r.Session = noSession
		if s.session != "" {
			r.Unread = 1
		}
	}
	r.ID = r.Session + "." + strconv.Itoa(s.n)
	c.open, c.said = r, 0
}

func (c *claudeReader) end(why string, at time.Time) {
	if c.open == nil {
		return
	}
	c.open.Ended, c.open.End = why, at
	c.out.Runs = append(c.out.Runs, *c.open)
	c.open = nil
	// The newest are kept: they are the ones not looked at yet.
	if len(c.out.Runs) > maxRuns {
		c.out.Unread += 1 + c.out.Runs[0].Unread
		c.out.Runs[0] = Run{} // the array under the slice would still hold it
		c.out.Runs = c.out.Runs[1:]
	}
}

// slash takes a command the person typed.
func (c *claudeReader) slash(cmd claudeStart) {
	c.loadID = ""
	c.starts++
	cmd.n, cmd.typed = c.starts, true
	if cmd.name == "clear" {
		c.clear(cmd.at)
		return
	}
	if safeSkill(cmd.name) && c.want(cmd.name) {
		c.start(cmd)
		cmd.started = true
	}
	c.command = cmd
}

func (c *claudeReader) clear(at time.Time) {
	c.end(EndedClear, at)
	c.command, c.loadID = claudeStart{}, ""
	c.agentID, c.agentText, c.agentOver, c.beforeMade = "", nil, false, false
}

// claudeForm is a skill's text as a run of it is compared: what follows
// ARGUMENTS belongs to that run and is cut, and the folder the skill was loaded
// from, which is written where the text used it, is put back as the
// placeholder. Arguments put into the middle of the text cannot be undone. A
// text and its sha are of the normalised form, see claudeNormal.
func claudeForm(body, dir string) string {
	body, _, _ = strings.Cut(claudeNormal(body), claudeArguments)
	body = strings.TrimSpace(body)
	// "/" or a name alone is no folder that could be cut out of a text. Not for
	// a text over the limit: the placeholder can make it many times longer.
	if folder := strings.TrimRight(dir, "/"); strings.HasPrefix(folder, "/") && len(body) <= maxLoadedBytes {
		body = strings.ReplaceAll(body, folder, claudeSkillDir)
	}
	return body
}

// claudeNormal is a skill's file or loaded text without what an editor or a
// checkout may put in: a byte-order mark and CRLF line ends. Both sides are
// compared, hashed and handed on in this form.
func claudeNormal(s string) string {
	return strings.ReplaceAll(strings.TrimPrefix(s, "\ufeff"), "\r\n", "\n")
}

// loaded takes the text a skill loads: the result of the Skill call, or what
// follows the command that named it. The first line is a folder of the machine
// and no part of the skill's text.
func (c *claudeReader) loaded(l *claudeLine, blocks []claudeBlock) {
	if len(blocks) == 0 || blocks[0].Type != "text" {
		return
	}
	rest, ok := strings.CutPrefix(blocks[0].Text, claudeBaseDir)
	if !ok {
		return
	}
	switch {
	case l.SourceToolUseID != "":
		if l.SourceToolUseID != c.loadID {
			return
		}
	case c.command.name != "":
		if !c.command.started {
			c.start(c.command)
		}
	default:
		return
	}
	c.loadID, c.command = "", claudeStart{}
	if c.open == nil {
		return
	}
	dir, body, _ := strings.Cut(rest, "\n")
	if len(dir) > maxFolderBytes || visible(dir) != dir || strings.ContainsRune(dir, '\t') {
		c.unread()
	} else {
		c.open.BaseDir = strings.Clone(dir)
	}
	body = claudeForm(body, dir)
	switch {
	case body == "":
		return
	case len(body) > maxLoadedBytes:
		c.unread()
		return
	}
	sum := sha256.Sum256([]byte(body))
	sha := hex.EncodeToString(sum[:])
	_, known := c.out.Texts[sha]
	switch {
	case known:
	case !safeReadText(body):
		c.open.LeftOut++ // the sha stays: it says which version ran, and no more
	case len(c.out.Texts) >= maxTexts:
		c.unread()
		return
	default:
		c.out.Texts[sha] = strings.Clone(body)
	}
	c.open.TextSHA = sha
}

// result looks at what came back from a call for three things only: a note was
// written, the person did not allow the call, or it is a dialog the person
// answered.
func (c *claudeReader) result(l *claudeLine, b claudeBlock, alone bool, at time.Time) {
	if note, ok := c.saving[b.ToolUseID]; ok {
		delete(c.saving, b.ToolUseID)
		if !b.IsError && len(c.out.Saved) < maxSaved {
			if c.out.Saved == nil {
				c.out.Saved = map[SavedNote]bool{}
			}
			c.out.Saved[note] = true
		}
	}
	prefilled, asked := c.asks[b.ToolUseID]
	delete(c.asks, b.ToolUseID)
	switch {
	case c.open == nil:
	case b.IsError:
		parts, _ := claudeBlocks(b.Content)
		for _, p := range claudeRefusals {
			if len(parts) > 0 && strings.HasPrefix(parts[0].Text, p) {
				c.open.Refused++
				break
			}
		}
	case asked:
		// The answers are beside the result, not in it, and the record holds
		// one such: with a second result they could be either's.
		dialog, ok := readClaudeDialog(l.ToolUseResult)
		if !alone || !ok {
			c.unread()
			return
		}
		dialog.other = dialog.other || prefilled
		pairs, whole := claudeAnswers(dialog.answers)
		if !whole {
			c.unread()
		}
		for _, p := range pairs {
			// One line can hold seconds of work here, and reading it is over.
			if c.stop != nil && c.stop() {
				return
			}
			question, out := "", len(p[0]) > maxMessageBytes
			if !out {
				question, out = cleanTail(p[0], maxBeforeRunes)
			}
			// Whatever is too long is left out whole, so it is not looked into.
			picked, typed := p[1], ""
			if len(p[1]) <= maxMessageBytes {
				picked, typed = dialog.split(p[0], p[1])
			}
			if picked != "" || typed == "" {
				c.add(Message{At: at, How: HowPicked, Before: question, Text: picked, UUID: l.UUID}, out)
			}
			if typed != "" {
				c.add(Message{At: at, How: HowTyped, Before: question, Text: typed, UUID: l.UUID}, out)
			}
		}
	}
}

// claudeAnswers reads the question and choice pairs of an answered dialog, in
// their order. whole is false when not all of them were read.
func claudeAnswers(raw json.RawMessage) (pairs [][2]string, whole bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	for dec.More() {
		if len(pairs) == maxAnswers {
			return pairs, false
		}
		key, err := dec.Token()
		question, ok := key.(string)
		var choice string
		if err != nil || !ok || dec.Decode(&choice) != nil {
			return pairs, false
		}
		pairs = append(pairs, [2]string{question, choice})
	}
	return pairs, true
}

// claudeBlocks reads the content of a message: a bare string, or a list of
// parts, one at a time so that no list can cost more than maxBlocks of them.
func claudeBlocks(raw json.RawMessage) ([]claudeBlock, bool) {
	switch {
	case len(raw) == 0 || string(raw) == "null":
		return nil, true
	case raw[0] == '"':
		b := claudeBlock{Type: "text"}
		err := json.Unmarshal(raw, &b.Text)
		return []claudeBlock{b}, err == nil
	case raw[0] != '[':
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	var out []claudeBlock
	for dec.More() {
		var b claudeBlock
		if len(out) == maxBlocks || dec.Decode(&b) != nil {
			return nil, false
		}
		out = append(out, b)
	}
	return out, true
}

// claudeTime is the time of a record, in UTC; zero when it has none that can be
// written out again.
func claudeTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if t = t.UTC(); err != nil || t.Year() < 1 || t.Year() > 9999 {
		return time.Time{}
	}
	return t
}

// claudeSession is a session's id. Anything else in its place could be words or
// a credential, and a run's id is written out.
var claudeSession = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// safeID reports whether s looks like the id of a record or a call.
func safeID(s string) bool { return safeName(s, "_-") }

// safeSkill reports whether s can be a skill's name. It may carry its plugin's
// (plugin:skill); it is never a path.
func safeSkill(s string) bool { return safeName(s, "_-.:") && s[0] != '.' }

func safeName(s, marks string) bool {
	if s == "" || len(s) > maxNameBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte(marks, c) >= 0) {
			return false
		}
	}
	return true
}

// Package skillruns turns an agent's records of past conversations into neutral
// records of how a skill ran: what the person said, how they sent it, and where
// they stopped the agent. It never carries what a tool printed (the answers to a
// question dialog are the one exception), what a file holds or what the agent
// thought. The skill texts beside the records are different: see
// Transcript.Texts. A box writes its own transcripts, so every byte read here
// can be hostile: everything a record holds has a limit.
//
// The types here are the same for every agent. Only the files with an agent's
// name in theirs know its format.
package skillruns

import "time"

// Tier is where a transcript was found. The caller says it; a transcript never
// does.
type Tier string

const (
	TierHost Tier = "host"
	TierBox  Tier = "box"
)

// How a message was sent.
const (
	HowTyped    = "typed"    // also in a question dialog, in place of an option
	HowQueued   = "queued"   // sent while the agent was at work
	HowAccepted = "accepted" // a suggestion of the agent's, taken as it was
	HowPicked   = "picked"   // an answer chosen in a question dialog
	HowUnknown  = "unknown"
)

// Why a run ended.
const (
	EndedNextSkill  = "next_skill"
	EndedClear      = "clear"
	EndedMessages   = "messages"
	EndedSessionEnd = "session_end"
)

// noSession is the Session of a run whose record names none that can be kept.
const noSession = "unknown"

// The limits. A transcript is read on the Host and may be written by a box, so
// nothing it says may grow without one. What goes over a limit is counted in
// Unread, so a report can say it did not read everything.
const (
	// maxRunMessages ends a run: after that many messages the talk has left the
	// skill's work behind (the noise of the first trial).
	maxRunMessages = 20
	// maxBeforeRunes keeps the end of what the agent said before a message: its
	// question or its offer is at the end.
	maxBeforeRunes = 700
	// maxTextRunes keeps the start of a person's message; more is most often a
	// pasted log or page.
	maxTextRunes = 1500
	// maxRuns is far above the runs of one real conversation; the newest are
	// kept. With the two limits above it, and since a record keeps a copy of
	// what it takes from a line, the words of one transcript's records stay
	// under 36 MB.
	maxRuns = 200
	// maxLoadedBytes is the longest skill text kept, the same as the longest
	// SKILL.md read from disk.
	maxLoadedBytes = 256 << 10
	// maxTexts is the number of different skill texts kept from one transcript
	// (16 MB at most); a real conversation loads a handful.
	maxTexts = 64
	// maxAgentBytes is the longest message of the agent held for Before. It has
	// to be read whole, so that a credential anywhere in it is seen.
	maxAgentBytes = 256 << 10
	// maxMessageBytes is the longest message of the person's that is read
	// through. A longer one is left out whole: one line must not cost seconds.
	maxMessageBytes = 1 << 20
	// maxSeen is the number of record ids remembered, to count each record
	// once: far above the few thousand of a 24 MB transcript.
	maxSeen = 100_000
	// maxNameBytes bounds a session id, a record id, a call id and a skill's
	// name. Real ones are under 80 bytes.
	maxNameBytes = 128
	// maxFolderBytes bounds the folder a skill was loaded from: PATH_MAX.
	maxFolderBytes = 4096
	// maxBlocks bounds the parts of one message: a line of millions of empty
	// parts would cost many times its own size to decode. Real ones hold a few.
	maxBlocks = 256
	// maxAnswers and maxAsks bound a question dialog's answers (real dialogs
	// ask up to four) and the dialogs that wait for theirs.
	maxAnswers = 16
	maxAsks    = 64
)

// Message is one thing the person said during a run.
type Message struct {
	At  time.Time `json:"at"`
	How string    `json:"how"` // typed|queued|accepted|picked|unknown
	// Before is the end of what the agent said before it; for an answer of a
	// question dialog, the question. These are the agent's words, never the person's.
	Before string `json:"before"`
	// Text is what the person said; for a picked answer, the choice.
	Text string `json:"text"`
	// UUID is the id of the message's record; the answers of one dialog share it.
	UUID string `json:"-"`
}

// Run is one use of a skill. A conversation that was resumed is in two files:
// a copied record keeps its UUID and its time and gets a new session id, so
// whoever reads many files counts by UUID.
type Run struct {
	Skill   string `json:"skill"`
	Agent   string `json:"agent"`
	Session string `json:"session"`
	ID      string `json:"id"`       // session + "." + the number of the run in it
	TextSHA string `json:"text_sha"` // of the loaded text; "" when it was not read

	Tier  Tier      `json:"tier"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	Ended string    `json:"ended"` // next_skill|clear|messages|session_end

	Messages   []Message `json:"messages"`
	Interrupts int       `json:"interrupts"`
	Refused    int       `json:"refused"`
	LeftOut    int       `json:"left_out"` // texts left out: a credential, too long a message, a skill text
	Unread     int       `json:"unread"`   // what could not be read, or went over a limit

	// BaseDir is the folder the skill was loaded from. It is a path of the
	// machine the agent ran on, so it is never written out.
	BaseDir string `json:"-"`
	UUID    string `json:"-"` // of the record that started the run
	// Command says the person typed the run's start as a command. Without a
	// loaded text it cannot be told from a command that is no skill.
	Command bool `json:"-"`
}

// Transcript is what one file holds about the skills that are wanted.
type Transcript struct {
	Runs []Run `json:"runs"`
	// Texts holds each loaded skill text once, under its sha256, with the
	// skill's folder written as a placeholder. A run's TextSHA is missing here
	// when the text had a credential or something that cannot be seen. A loaded
	// text is not the skill's file: it may hold the arguments of the call and
	// what commands printed while the skill loaded. It must not be given to an
	// app unless it equals the file on disk.
	Texts map[string]string `json:"texts"`
	// Unread counts what could not be read and is in no run of Runs, the runs
	// over the limit included.
	Unread int `json:"unread"`
	// Saved is, for a transcript of the Host's, the memory notes its agent wrote
	// whole: the proof that such a note is not a box's. It is in no record.
	Saved map[SavedNote]bool `json:"-"`
}

// SavedNote is a memory note an agent wrote: the session, the folder as the
// write named it, and the file's name.
type SavedNote struct{ Session, Dir, Name string }

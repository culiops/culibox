// Package channel carries what waits for a person to a chat product, and the
// person's answer back. Sources (sessions, apps) say what waits; channels
// (Telegram) show it and bring answers; the core in between decides what goes
// out, checks who answered what, and keeps the record.
//
// The core knows no channel, no coding agent and no cloud by name. A source and
// a channel each say what they can do; what one cannot do is left out of the
// message.
package channel

import (
	"context"
	"errors"
	"time"
)

// Kind is what a person is told about.
type Kind string

const (
	KindWorking    Kind = "working"    // nothing to answer; listed by /status only
	KindFinished   Kind = "finished"   // the turn ended, it waits for the next message
	KindQuestion   Kind = "question"   // it asks, with choices
	KindPermission Kind = "permission" // it wants to run something
	KindNotice     Kind = "notice"     // told once, nothing to answer
)

// Waits reports whether something of this kind waits for the person.
func (k Kind) Waits() bool { return k == KindFinished || k == KindQuestion || k == KindPermission }

// Can is what a person may answer. A capability the agent lacks is false, and
// its button is not drawn.
type Can struct {
	Text   bool // words of the person's own
	Choose bool // one of the choices of a question
	Deny   bool
	Allow  bool // allow once
}

// Entry is one thing a source has now. It holds no word of an agent's.
type Entry struct {
	Ref     string // the source's id of what waits (a session id), stable while it lives
	Prompt  string // the source's name for exactly this prompt; another prompt has another name
	Kind    Kind
	Project string
	Title   string    // the session's name; the person's or the folder's words
	Host    bool      // an answer runs with the user's rights on this machine
	Group   string    // entries of one non-empty group can read each other's text (one box): the lowest level counts
	Switch  string    // non-empty: sent only while the project's switch of this name is on (an app)
	Since   time.Time // since when it waits; for a notice, when it happened
	Note    string    // one more line in CuliBox's words ("Its AWS sign-in has expired."), or ""
	Path    string    // where it is in CuliBox, after the address: "/#session=12"
	Can     Can
}

// Option is one choice of a question. Its words are the agent's.
type Option struct{ Label, Description string }

// Question is one question of an entry. Its words are the agent's.
type Question struct {
	Text    string
	Options []Option
	Multi   bool // several options may be chosen
}

// Content is what an entry says. Secrets are masked already.
type Content struct {
	Text      string // markdown; "" when the turn said nothing
	Questions []Question
	Command   string // a permission: the whole command, or "" when it cannot be shown whole
}

// Pick answers one question: options by index, or the person's own words.
type Pick struct {
	Options []int
	Own     string
}

// Verdicts of a permission.
const (
	VerdictDeny  = "deny"
	VerdictAllow = "allow"
)

// Answer is what the person said: Text, or one Pick for each question, or a
// Verdict. Command is, with VerdictAllow, the command they were shown.
type Answer struct {
	Text    string
	Picks   []Pick
	Verdict string
	Command string
}

// ErrGone: the prompt an answer or a read is for is not there any more.
var ErrGone = errors.New("it is not waiting for this any more")

// Refusal is an answer a source did not deliver. Reason is a sentence for the
// chat, in CuliBox's words. Touched says the session was already acted on, so
// the item stays closed; otherwise it opens again.
type Refusal struct {
	Reason  string
	Touched bool
}

func (r *Refusal) Error() string { return r.Reason }

// Source is something that waits for a person or has something to tell. Every
// method is safe for concurrent use.
type Source interface {
	Name() string
	// Entries is what there is now. It is asked every few seconds: cached
	// readings, no network.
	Entries() []Entry
	// Read gives the words of an entry while its prompt is still the same one,
	// else ErrGone.
	Read(ref, prompt string) (Content, error)
	// Answer delivers an answer to exactly this prompt. It may take half a
	// minute. The receipt is for Arrived. Errors: ErrGone, *Refusal, or another
	// one, which counts as touched.
	Answer(ctx context.Context, ref, prompt string, a Answer) (receipt string, err error)
	// Arrived reports whether the agent has got what the receipt is for.
	Arrived(ref, prompt, receipt string) bool
}

// Caps is what a channel can do.
type Caps struct {
	Buttons bool
	Edit    bool // change a message it sent: its text and its buttons
	Text    bool // brings the person's words back
	MaxText int  // the longest message, in characters
}

// Button is one button: Data comes back with a tap (64 bytes at most), or URL
// opens a page.
type Button struct{ Text, Data, URL string }

// Message is what a channel shows. Every word of an agent's is in Quote; the
// other fields are CuliBox's words and names the person gave. The channel
// escapes all of them.
type Message struct {
	Title   string // first line, bold: "culipulse · probe rollout"
	Line    string // second line: "Asks you, 1 of 2"
	Quote   string // markdown, cut to size by the core
	Foot    []string
	Buttons [][]Button
	ReplyTo string // a message of the same chat this one answers, or ""
}

// Sent is a message as the channel says it was sent. Text is what the channel
// would give back with a tap on it.
type Sent struct{ ID, Text string }

// Unsent is what an error of Send can say about itself: true when the message
// certainly did not go out, so sending it again cannot double it. An error that
// does not say so counts as "it may have arrived".
type Unsent interface{ Unsent() bool }

// Person is who the chat product says it is. Chat is where to write to them.
type Person struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Chat string `json:"-"`
}

// Event kinds.
type EventKind string

const (
	EventPair    EventKind = "pair"    // Text is the one-time code
	EventTap     EventKind = "tap"     // Data of a button on message ID
	EventReply   EventKind = "reply"   // Text, as a reply to message ID
	EventText    EventKind = "text"    // Text on its own
	EventCommand EventKind = "command" // Text is the command without its slash: "status"
)

// Event is one thing a person did in the chat.
type Event struct {
	Kind    EventKind
	From    Person
	Private bool   // a chat of this person and the bot only
	ID      string // the message tapped or replied to
	Shown   string // that message's text as the channel holds it now
	HasText bool   // Shown came with the event
	OwnID   string // the person's own message, to reply to; "" for a tap
	Data    string
	Text    string
}

// Inbox takes what a channel brings. Take returns at once: the channel shows
// the returned words beside a tap ("" for none).
type Inbox interface {
	Take(ctx context.Context, e Event) (toast string)
	// Trouble says the channel cannot reach its service, nil that it can again.
	Trouble(err error)
}

var (
	// ErrToken: the service does not take the token.
	ErrToken = errors.New("the token was refused")
	// ErrTaken: another program reads this bot's messages.
	ErrTaken = errors.New("another program uses this bot")
)

// Channel is one connection to a chat product.
type Channel interface {
	Caps() Caps
	About() About
	// PairLink is the address that brings code to the bot as an EventPair.
	PairLink(code string) string
	Send(ctx context.Context, chat string, m Message) (Sent, error)
	// Edit replaces a sent message.
	Edit(ctx context.Context, chat, id string, m Message) (Sent, error)
	// SetButtons replaces the buttons of a sent message and leaves its text.
	SetButtons(ctx context.Context, chat, id string, rows [][]Button) error
	// Drop throws away what people did that Run has not brought yet.
	Drop(ctx context.Context) error
	// Run brings events until ctx ends. It retries by itself; it returns early
	// only with ErrToken.
	Run(ctx context.Context, in Inbox) error
}

// About is the bot as the person sees it.
type About struct {
	Name string `json:"name"` // "@my_culibox_bot"
	URL  string `json:"url"`
}

// Cursor is a channel's place in its queue of events, kept over a restart. It
// is saved before an event is handled, so none is handled twice.
type Cursor interface {
	Cursor() (int64, error)
	SetCursor(int64) error
}

// Driver makes connections to one chat product. Open checks the token with the
// service and errors with ErrToken when it is refused. No error holds the token.
type Driver struct {
	Name  string // "telegram"
	Title string // "Telegram"
	Open  func(ctx context.Context, token string, c Cursor) (Channel, error)
}

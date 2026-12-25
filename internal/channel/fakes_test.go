package channel

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Everything here is made up: a chat product, a source and an agent CuliBox
// does not have.

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

func (c *clock) add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }

type given struct {
	ref, prompt string
	a           Answer
}

type fakeSource struct {
	name string

	mu      sync.Mutex
	entries []Entry
	content map[string]Content // by prompt
	answers []given
	answer  func(given) (string, error) // nil: taken
	wait    func(context.Context) error // before that, as a session waits for its prompt
	arrived bool
	asked   int
}

func (f *fakeSource) Name() string { return f.name }

func (f *fakeSource) Entries() []Entry {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	return slices.Clone(f.entries)
}

func (f *fakeSource) Read(ref, prompt string) (Content, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.content[prompt]
	if !ok {
		return Content{}, ErrGone
	}
	return c, nil
}

func (f *fakeSource) Answer(ctx context.Context, ref, prompt string, a Answer) (string, error) {
	g := given{ref, prompt, a}
	f.mu.Lock()
	hook, wait := f.answer, f.wait
	f.mu.Unlock()
	if wait != nil {
		if err := wait(ctx); err != nil {
			return "", err
		}
	}
	if hook != nil {
		if receipt, err := hook(g); err != nil {
			return receipt, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, g)
	return "receipt", nil
}

func (f *fakeSource) Arrived(_, _, receipt string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.arrived && receipt == "receipt"
}

// put sets what one ref does now; a prompt of "" takes it away.
func (f *fakeSource) put(e Entry, c Content) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = slices.DeleteFunc(f.entries, func(o Entry) bool { return o.Ref == e.Ref })
	if e.Prompt != "" || e.Kind == KindWorking {
		f.entries = append(f.entries, e)
		f.content[e.Prompt] = c
	}
}

func (f *fakeSource) given() []given {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.answers)
}

type fakeMsg struct {
	id, text string
	m        Message
	edits    int
}

type fakeChan struct {
	caps    Caps
	started chan struct{}

	mu     sync.Mutex
	in     Inbox
	sent   []*fakeMsg
	fail   error         // every call that sends
	lost   bool          // a message arrives, but the answer to the call does not
	noDrop error         // the next Drop
	at     chan struct{} // with hold: a Send has begun
	hold   chan struct{} // a Send waits for this
	tried  int
	drops  int
	opened int
	openIt func() error
}

func (f *fakeChan) Caps() Caps                  { return f.caps }
func (f *fakeChan) About() About                { return About{Name: "@made_up", URL: "https://chat.example/made_up"} }
func (f *fakeChan) PairLink(code string) string { return "https://chat.example/made_up?start=" + code }

// textOf is how this made-up product shows a message.
func textOf(m Message) string {
	var parts []string
	for _, s := range append([]string{m.Title, m.Line, m.Quote}, m.Foot...) {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

func (f *fakeChan) Send(ctx context.Context, _ string, m Message) (Sent, error) {
	f.mu.Lock()
	at, hold := f.at, f.hold
	f.mu.Unlock()
	if hold != nil {
		at <- struct{}{}
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Sent{}, unsent{err}
	}
	f.tried++
	if f.fail != nil {
		return Sent{}, f.fail
	}
	msg := &fakeMsg{id: fmt.Sprint(100 + len(f.sent)), text: textOf(m), m: m}
	f.sent = append(f.sent, msg)
	if f.lost {
		return Sent{}, errors.New("the answer was lost")
	}
	return Sent{ID: msg.id, Text: msg.text}, nil
}

func (f *fakeChan) Edit(ctx context.Context, _, id string, m Message) (Sent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Sent{}, unsent{err}
	}
	if f.fail != nil {
		return Sent{}, f.fail
	}
	for _, msg := range f.sent {
		if msg.id == id {
			msg.m, msg.text, msg.edits = m, textOf(m), msg.edits+1
			return Sent{ID: id, Text: msg.text}, nil
		}
	}
	return Sent{}, errors.New("no such message")
}

func (f *fakeChan) SetButtons(_ context.Context, _, id string, rows [][]Button) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	for _, msg := range f.sent {
		if msg.id == id {
			msg.m.Buttons = rows
			return nil
		}
	}
	return errors.New("no such message")
}

func (f *fakeChan) Drop(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.noDrop; err != nil {
		f.noDrop = nil
		return err
	}
	f.drops++
	return nil
}

func (f *fakeChan) Run(ctx context.Context, in Inbox) error {
	f.mu.Lock()
	f.in = in
	f.mu.Unlock()
	f.started <- struct{}{}
	<-ctx.Done()
	return nil
}

// slow makes the next Sends wait; the first one tells when it has begun.
func (f *fakeChan) slow() (at, hold chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at, f.hold = make(chan struct{}, 32), make(chan struct{})
	return f.at, f.hold
}

func (f *fakeChan) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sent) }

func (f *fakeChan) setFail(err error) { f.mu.Lock(); defer f.mu.Unlock(); f.fail = err }

// unsent is an error that says the message did not go out.
type unsent struct{ error }

func (unsent) Unsent() bool { return true }

type memSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSecrets) Get(id string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.m[id]; ok {
		return []byte(v), nil
	}
	return nil, errors.New("no such value")
}
func (s *memSecrets) Set(id string, v []byte, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[id] = string(v)
	return nil
}
func (s *memSecrets) Remove(id, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
	return nil
}

var full = Caps{Buttons: true, Edit: true, Text: true, MaxText: 4096}

// me is the paired person.
var me = Person{ID: "77", Name: "Person", Chat: "77"}

const chat = "madeup"

func token() string { return "12345:" + strings.Repeat("A", 35) }

type rig struct {
	t        *testing.T
	s        *Service
	ch       *fakeChan
	src      *fakeSource
	clock    *clock
	d        Deps
	mu       sync.Mutex
	store    StoreState
	rows     []string // audit rows
	noAudit  string   // the action whose row cannot be written
	logs     []string
	projects []Project
}

// newRig is a service with a connected and paired channel and the project
// "shop" at Read and answer. Nobody is away yet.
func newRig(t *testing.T, caps Caps) *rig {
	r := &rig{t: t, clock: &clock{t: time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)},
		ch:       &fakeChan{caps: caps, started: make(chan struct{}, 16)},
		src:      &fakeSource{name: "things", content: map[string]Content{}, arrived: true},
		store:    StoreState{Ready: true, Locks: true},
		projects: []Project{{Name: "shop", MayHost: true, Known: true, Apps: []App{{Name: "bills", Title: "Bills"}}}, {Name: "blog", Known: true}},
	}
	r.d = Deps{
		Path: filepath.Join(t.TempDir(), "channels.db"), Sources: []Source{r.src},
		Drivers: []Driver{{Name: chat, Title: "Made up", Open: func(_ context.Context, tok string, _ Cursor) (Channel, error) {
			r.ch.mu.Lock()
			defer r.ch.mu.Unlock()
			r.ch.opened++
			if r.ch.openIt != nil {
				if err := r.ch.openIt(); err != nil {
					return nil, err
				}
			}
			return r.ch, nil
		}}},
		Secrets: &memSecrets{m: map[string]string{}},
		Store:   func() StoreState { r.mu.Lock(); defer r.mu.Unlock(); return r.store },
		Projects: func() []Project {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.projects
		},
		Audit: func(action, name, actor, detail string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			if action == r.noAudit {
				return errors.New("the disk is full")
			}
			r.rows = append(r.rows, strings.TrimSpace(action+" "+actor+" "+detail))
			return nil
		},
		Now: r.clock.now,
		Logf: func(f string, a ...any) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.logs = append(r.logs, fmt.Sprintf(f, a...))
		},
	}
	r.open()
	t.Cleanup(func() { r.s.Stop() })
	r.ok(r.s.Connect(t.Context(), chat, token(), "web"))
	<-r.ch.started
	r.ok(r.s.SetAddress(chat, "https://box.example/some/path", "web"))
	r.pair()
	r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelAnswer}, "web"))
	return r
}

// open makes the service on the rig's file, as a start of CuliBox does.
func (r *rig) open() {
	r.t.Helper()
	s, err := New(r.d)
	r.ok(err)
	s.sleep = func(ctx context.Context, d time.Duration) bool { r.clock.add(d); return ctx.Err() == nil }
	r.s = s
}

func (r *rig) ok(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) pair() {
	r.t.Helper()
	p, err := r.s.Pair(chat, "web")
	r.ok(err)
	r.take(Event{Kind: EventPair, From: me, Private: true, Text: codeOf(p)})
	if r.last().m.Line != sayConnected {
		r.t.Fatalf("not paired: %q", r.last().text)
	}
}

func codeOf(p PairCode) string { _, code, _ := strings.Cut(p.Link, "?start="); return code }

// take brings one event and waits until everything it started is done.
func (r *rig) take(e Event) (toast string) {
	r.ch.mu.Lock()
	in := r.ch.in
	r.ch.mu.Unlock()
	toast = in.Take(context.Background(), e)
	r.s.jobs.Wait()
	return toast
}

func (r *rig) tick() { r.s.tick(); r.s.jobs.Wait() }

// leave lets the person be away, with a look at everything on the way.
func (r *rig) leave() { r.clock.add(defaultAway * time.Minute); r.tick() }

func (r *rig) last() *fakeMsg {
	r.t.Helper()
	r.ch.mu.Lock()
	defer r.ch.mu.Unlock()
	if len(r.ch.sent) == 0 {
		r.t.Fatal("nothing was sent")
	}
	m := *r.ch.sent[len(r.ch.sent)-1]
	return &m
}

func (r *rig) msg(id string) *fakeMsg {
	r.t.Helper()
	r.ch.mu.Lock()
	defer r.ch.mu.Unlock()
	for _, m := range r.ch.sent {
		if m.id == id {
			c := *m
			return &c
		}
	}
	r.t.Fatalf("no message %s", id)
	return nil
}

// reply answers a message with text, as the product tells it.
func (r *rig) reply(id, text string) string {
	return r.take(Event{Kind: EventReply, From: me, Private: true, ID: id, Shown: r.msg(id).text, HasText: true, OwnID: "own", Text: text})
}

func (r *rig) say(text string) {
	r.take(Event{Kind: EventText, From: me, Private: true, OwnID: "own", Text: text})
}

func (r *rig) command(name string) {
	r.take(Event{Kind: EventCommand, From: me, Private: true, OwnID: "own", Text: name})
}

func (r *rig) tapEvent(id, label string) Event {
	r.t.Helper()
	m := r.msg(id)
	for _, row := range m.m.Buttons {
		for _, b := range row {
			if b.Text == label {
				if len(b.Data) > 64 {
					r.t.Fatalf("button data of %d bytes", len(b.Data))
				}
				return Event{Kind: EventTap, From: me, Private: true, ID: id, Shown: m.text, HasText: true, Data: b.Data}
			}
		}
	}
	r.t.Fatalf("message %s has no button %q: %v", id, label, m.m.Buttons)
	return Event{}
}

func (r *rig) tap(id, label string) string { r.t.Helper(); return r.take(r.tapEvent(id, label)) }

func labels(m *fakeMsg) string {
	var rows []string
	for _, row := range m.m.Buttons {
		var l []string
		for _, b := range row {
			l = append(l, b.Text)
		}
		rows = append(rows, strings.Join(l, " "))
	}
	return strings.Join(rows, " | ")
}

func (r *rig) audited(prefix string) (out []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.rows {
		if strings.HasPrefix(row, prefix) {
			out = append(out, row)
		}
	}
	return out
}

func (r *rig) set(fn func()) { r.mu.Lock(); defer r.mu.Unlock(); fn() }

// finished is a session of "shop" that ended its turn just now.
func (r *rig) finished(ref, prompt, text string) Entry {
	e := Entry{Ref: ref, Prompt: prompt, Kind: KindFinished, Project: "shop", Title: "session " + ref,
		Since: r.clock.now(), Path: "/#session=" + ref, Can: Can{Text: true}}
	r.src.put(e, Content{Text: text})
	return e
}

// sent leaves and gives the message about one entry that waits.
func (r *rig) sent(e Entry, c Content) *fakeMsg {
	r.t.Helper()
	r.src.put(e, c)
	r.leave()
	return r.last()
}

func equal[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

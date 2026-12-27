package telegram

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/channel"
	"github.com/culiops/culibox/internal/channel/telegram/faketg"
)

// secret is the part of the made-up token that must never show.
var secret = strings.Repeat("Ab1_-", 7)

var token = "12345:" + secret

const ann = 7 // the person

// place in the queue, in memory.
type memCursor struct {
	mu   sync.Mutex
	at   int64
	fail error
}

func (m *memCursor) Cursor() (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.at, m.fail
}

func (m *memCursor) SetCursor(n int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail == nil {
		m.at = n
	}
	return m.fail
}

func (m *memCursor) set(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = err
}

type inbox struct {
	take    func(channel.Event) string
	mu      sync.Mutex
	events  []channel.Event
	trouble []error
}

func (in *inbox) Take(_ context.Context, e channel.Event) string {
	in.mu.Lock()
	in.events = append(in.events, e)
	in.mu.Unlock()
	if in.take != nil {
		return in.take(e)
	}
	return ""
}

func (in *inbox) Trouble(err error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.trouble = append(in.trouble, err)
}

func (in *inbox) texts() []string {
	in.mu.Lock()
	defer in.mu.Unlock()
	var out []string
	for _, e := range in.events {
		out = append(out, e.Text)
	}
	return out
}

func (in *inbox) troubles() []error {
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]error{}, in.trouble...)
}

// naps are the pauses a connection took; none is slept for real.
type naps struct {
	mu  sync.Mutex
	all []time.Duration
}

func (n *naps) sleep(ctx context.Context, d time.Duration) error {
	n.mu.Lock()
	n.all = append(n.all, d)
	n.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Millisecond):
		return nil
	}
}

func (n *naps) list() []time.Duration {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]time.Duration{}, n.all...)
}

type rig struct {
	*testing.T
	fake *faketg.Server
	base string
	c    *conn
	cur  *memCursor
	naps *naps
	in   *inbox
}

func quick(n *naps) pace {
	p := usual
	p.sleep = n.sleep
	return p
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{T: t, fake: faketg.New(token), cur: &memCursor{}, naps: &naps{}, in: &inbox{}}
	var err error
	if r.base, err = r.fake.Start("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.fake.Close)
	if r.c, err = open(t.Context(), Options{Base: r.base}, quick(r.naps), token, r.cur); err != nil {
		t.Fatal(err)
	}
	return r
}

// hello makes the chat of the person known to the bot, and takes that message
// out of the queue.
func (r *rig) hello() {
	r.Helper()
	r.fake.Say(ann, "Ann", "hello")
	if err := r.c.Drop(r.Context()); err != nil {
		r.Fatal(err)
	}
}

// run polls until the test ends or stop is called.
func (r *rig) run() (stop func() error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.c.Run(ctx, r.in) }()
	stop = sync.OnceValue(func() error { cancel(); return <-done })
	r.Cleanup(func() { _ = stop() })
	return stop
}

func (r *rig) wait(what string, ok func() bool) {
	r.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); {
		if time.Now().After(end) {
			r.Fatalf("not in 10 s: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *rig) events(n int) []channel.Event {
	r.Helper()
	r.wait(fmt.Sprintf("%d events", n), func() bool { return len(r.in.texts()) >= n })
	r.in.mu.Lock()
	defer r.in.mu.Unlock()
	return append([]channel.Event{}, r.in.events...)
}

func (r *rig) send(m channel.Message) channel.Sent {
	r.Helper()
	s, err := r.c.Send(r.Context(), "7", m)
	if err != nil {
		r.Fatal(err)
	}
	return s
}

func TestWholeConversation(t *testing.T) {
	r := newRig(t)
	if a := r.c.About(); a.Name != "@culibox_test_bot" || a.URL != "https://t.me/culibox_test_bot" {
		t.Fatalf("about: %+v", a)
	}
	if got := r.c.PairLink("a_B-1"); got != "https://t.me/culibox_test_bot?start=a_B-1" {
		t.Fatalf("link: %s", got)
	}
	if got := r.fake.Commands(); !reflect.DeepEqual(got, []string{"status", "pause", "help"}) {
		t.Fatalf("menu: %v", got)
	}
	r.in.take = func(e channel.Event) string {
		if e.Kind == channel.EventTap {
			return "Sending…"
		}
		return ""
	}
	r.run()
	r.fake.Say(ann, "Ann", "/start a_B-1")
	e := r.events(1)[0]
	want := channel.Event{Kind: channel.EventPair, From: channel.Person{ID: "7", Name: "Ann", Chat: "7"}, Private: true, OwnID: "1", Text: "a_B-1"}
	if e != want {
		t.Fatalf("pair: %+v", e)
	}

	sent, err := r.c.Send(t.Context(), e.From.Chat, channel.Message{
		Title: "web <1> & co", Line: "Asks you", Quote: "Which **region**?\n1 `eu`: <near>", Foot: []string{"Reply to this message to answer."},
		Buttons: [][]channel.Button{{{Text: "1", Data: "id:1"}, {Text: "2", Data: "id:2"}}, {{Text: "Open CuliBox", URL: "https://box.example/#session=3"}}},
		ReplyTo: e.OwnID,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := r.fake.Messages()[0]
	if sent.ID != "2" || sent.Text != m.Text || m.Text != "web <1> & co\nAsks you\nWhich region?\n1 eu: <near>\nReply to this message to answer." {
		t.Fatalf("sent %+v, there %+v", sent, m)
	}
	if m.HTML != "<b>web &lt;1&gt; &amp; co</b>\nAsks you\n<blockquote>Which <b>region</b>?\n1 <code>eu</code>: &lt;near&gt;</blockquote>\nReply to this message to answer." {
		t.Fatalf("html: %s", m.HTML)
	}
	if m.ReplyTo != 1 || len(m.Buttons) != 2 || m.Buttons[0][1].Data != "id:2" || m.Buttons[1][0].URL != "https://box.example/#session=3" {
		t.Fatalf("message: %+v", m)
	}

	r.fake.Tap(ann, 2, "id:2")
	e = r.events(2)[1]
	want = channel.Event{Kind: channel.EventTap, From: want.From, Private: true, ID: "2", Shown: sent.Text, HasText: true, Data: "id:2"}
	if e != want {
		t.Fatalf("tap: %+v", e)
	}
	r.wait("the toast", func() bool { return len(r.fake.Toasts()) == 1 })
	if got := r.fake.Toasts()[0]; got != "Sending…" {
		t.Fatalf("toast %q", got)
	}

	sent, err = r.c.Edit(t.Context(), "7", "2", channel.Message{Title: "web", Line: "Asks you, 2 of 2", Quote: "When?"})
	if m = r.fake.Messages()[0]; err != nil || sent.ID != "2" || sent.Text != m.Text || m.Text != "web\nAsks you, 2 of 2\nWhen?" || m.Buttons != nil {
		t.Fatalf("edit: %v, %+v, %+v", err, sent, m)
	}
	// The same once more is fine, and gives the same text.
	if again, err := r.c.Edit(t.Context(), "7", "2", channel.Message{Title: "web", Line: "Asks you, 2 of 2", Quote: "When?"}); err != nil || again != sent {
		t.Fatalf("the same edit: %v, %+v", err, again)
	}
	done := [][]channel.Button{{{Text: "Answered in CuliBox", URL: "https://box.example/"}}}
	for range 2 {
		if err := r.c.SetButtons(t.Context(), "7", "2", done); err != nil {
			t.Fatal(err)
		}
	}
	if m = r.fake.Messages()[0]; m.Text != sent.Text || m.Buttons[0][0].Text != "Answered in CuliBox" {
		t.Fatalf("buttons: %+v", m)
	}
	r.fake.Reply(ann, 2, "tomorrow\nmorning")
	e = r.events(3)[2]
	if e.Kind != channel.EventReply || e.ID != "2" || e.Shown != sent.Text || !e.HasText || e.OwnID != "3" || e.Text != "tomorrow\nmorning" {
		t.Fatalf("reply: %+v", e)
	}

	texts := 0
	for _, c := range r.fake.Calls() {
		if strings.Contains(string(c.Body), secret) {
			t.Errorf("%s has the token in its body", c.Method)
		}
		if c.Method == "sendmessage" || c.Method == "editmessagetext" {
			texts++
			if !strings.Contains(string(c.Body), `"link_preview_options":{"is_disabled":true}`) {
				t.Errorf("%s leaves link previews on: %s", c.Method, c.Body)
			}
		}
	}
	if texts != 3 {
		t.Errorf("%d texts sent", texts)
	}
}

func TestEvents(t *testing.T) {
	r := newRig(t)
	r.hello()
	r.send(channel.Message{Title: "one"})   // 2
	r.send(channel.Message{Title: "two"})   // 3
	r.send(channel.Message{Title: "three"}) // 4
	r.fake.Forget(3)
	r.fake.Tamper(4, "something else")
	r.run()
	n := 0
	for _, c := range []struct {
		name string
		do   func()
		want channel.Event // without From and OwnID
	}{
		{"start alone", func() { r.fake.Say(ann, "Ann", "/start") }, channel.Event{Kind: channel.EventCommand, Text: "start", Private: true}},
		{"command", func() { r.fake.Say(ann, "Ann", "/status") }, channel.Event{Kind: channel.EventCommand, Text: "status", Private: true}},
		{"command for this bot", func() { r.fake.Say(ann, "Ann", "/Pause@CuliBox_test_bot now") }, channel.Event{Kind: channel.EventCommand, Text: "pause", Private: true}},
		{"command as a reply", func() { r.fake.Reply(ann, 2, "/pause") }, channel.Event{Kind: channel.EventCommand, Text: "pause", Private: true}},
		{"for another bot", func() { r.fake.Say(ann, "Ann", "/pause@other_bot") }, channel.Event{Kind: channel.EventText, Text: "/pause@other_bot", Private: true}},
		{"a path", func() { r.fake.Reply(ann, 2, "/etc/hosts is wrong") }, channel.Event{Kind: channel.EventReply, ID: "2", Shown: "one", HasText: true, Text: "/etc/hosts is wrong", Private: true}},
		{"words", func() { r.fake.Say(ann, "Ann", "go on") }, channel.Event{Kind: channel.EventText, Text: "go on", Private: true}},
		{"reply to their own", func() { r.fake.Reply(ann, 1, "me") }, channel.Event{Kind: channel.EventText, Text: "me", Private: true}},
		{"a photo", func() { r.fake.Photo(ann, "Ann") }, channel.Event{Kind: channel.EventText, Private: true}},
		{"a tap on a message that is gone", func() { r.fake.Tap(ann, 3, "x") }, channel.Event{Kind: channel.EventTap, ID: "3", Data: "x", Private: true}},
		{"a reply to a changed message", func() { r.fake.Reply(ann, 4, "yes") }, channel.Event{Kind: channel.EventReply, ID: "4", Shown: "something else", HasText: true, Text: "yes", Private: true}},
		{"in a group", func() { r.fake.SayIn(-5, "group", ann, "Ann", "/start code") }, channel.Event{Kind: channel.EventPair, Text: "code"}},
	} {
		r.fake.Edit(ann, "Ann", "an edited message is never brought")
		c.do()
		n++
		got := r.events(n)[n-1]
		if got.From.ID != "7" || got.From.Name != "Ann" || (got.OwnID == "") != (c.want.Kind == channel.EventTap) {
			t.Errorf("%s: from %+v, own %q", c.name, got.From, got.OwnID)
		}
		got.From, got.OwnID = channel.Person{}, ""
		if got != c.want {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
}

func TestSenderAndNotes(t *testing.T) {
	c := &conn{name: "b", id: 1}
	for in, want := range map[string]string{
		`{"message_id":1,"from":{"id":7,"first_name":"Ann\n\u202eX","last_name":"B","username":"annb"},"chat":{"id":7,"type":"private"},"text":"x"}`: "Ann \ufffdX B (@annb) true true",
		`{"message_id":1,"from":{"id":7,"first_name":""},"chat":{"id":8,"type":"private"},"text":"x"}`:                                               " false true",
		`{"message_id":1,"from":{"id":7},"chat":{"id":7,"type":"private"},"business_connection_id":"z","text":"x"}`:                                  " false true",
		`{"message_id":1,"from":{"id":7},"chat":{"id":7,"type":"private"},"pinned_message":{}}`:                                                      " true false",
	} {
		var m message
		if err := jsonUnmarshal(in, &m); err != nil {
			t.Fatal(err)
		}
		e, ok := c.event(&m, []byte(in))
		if got := fmt.Sprint(e.From.Name, " ", e.Private, " ", ok); got != want {
			t.Errorf("%s:\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestBreakAndNoDouble(t *testing.T) {
	r := newRig(t)
	saved := true
	r.in.take = func(e channel.Event) string {
		own, _ := strconv.ParseInt(e.OwnID, 10, 64) // message 1 is update 1000
		if at, _ := r.cur.Cursor(); at != 1000+own {
			saved = false
		}
		return ""
	}
	stop := r.run()
	r.fake.Say(ann, "Ann", "one")
	r.events(1)
	r.wait("the poll", r.fake.Polling)
	r.fake.Fail("getUpdates", 0, "", 6)
	r.fake.Fail("getUpdates", 502, "Bad Gateway", 2)
	r.fake.Lose("getUpdates", 1) // at last updates are fetched, but the answer never comes
	r.fake.Say(ann, "Ann", "two")
	r.fake.Say(ann, "Ann", "three")
	r.events(3)
	lost := 0
	for _, c := range r.fake.Calls() {
		if c.Method == "getupdates" && c.Status == 0 {
			lost++
		}
	}
	if lost != 7 {
		t.Errorf("%d polls were cut, want 7", lost)
	}
	r.wait("the end of the trouble", func() bool { return len(r.in.troubles()) == 2 })
	if got := r.in.troubles(); got[0] == nil || got[1] != nil {
		t.Fatalf("trouble: %v", got)
	}
	var want []time.Duration
	for _, s := range []int{1, 2, 4, 8, 16, 32, 60, 60} {
		want = append(want, time.Duration(s)*time.Second)
	}
	if got := r.naps.list(); len(got) < 8 || !reflect.DeepEqual(got[:8], want) {
		t.Errorf("pauses: %v", got)
	}
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("after the end: %v", err)
	}
	// Another run, as after a restart of CuliBox, goes on where this one was.
	r.run()
	r.fake.Say(ann, "Ann", "four")
	r.events(4)
	if got := r.in.texts(); !reflect.DeepEqual(got, []string{"one", "two", "three", "four"}) {
		t.Errorf("brought: %v", got)
	}
	if !saved {
		t.Error("an update was handed over before its place was saved")
	}
}

// TestTooLargeUpdates: what a stranger sends must not block the queue.
func TestTooLargeUpdates(t *testing.T) {
	r := newRig(t)
	r.c.api.most = 8000
	big := strings.Repeat("x", 3000)
	alone := strings.Repeat("y", 8000)
	for _, s := range []string{big, big, alone, big} { // too large together, and one alone
		r.fake.Say(666, "Stranger", s)
	}
	r.fake.Say(ann, "Ann", "pause it")
	r.run()
	got := r.events(4)
	if len(got) != 4 || len(got[2].Text) != len(big) || got[3].Text != "pause it" {
		t.Fatalf("%d events, the last says %.20q", len(got), got[len(got)-1].Text)
	}
	r.wait("the poll", r.fake.Polling)
	if tr := r.in.troubles(); len(tr) != 0 {
		t.Errorf("trouble: %v", tr)
	}
	if n := r.fake.Waiting(); n != 0 {
		t.Errorf("%d updates are left in the queue", n)
	}

	// The last one in the queue is too large when the queue is thrown away.
	r = newRig(t)
	r.c.api.most = 8000
	r.fake.Say(666, "Stranger", alone)
	if err := r.c.Drop(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.fake.Say(ann, "Ann", "new")
	r.run()
	if got := r.events(1); got[0].Text != "new" {
		t.Errorf("after the queue was thrown away: %.20q", got[0].Text)
	}
	if id := firstUpdate([]byte(`{"ok":true,"result":[{"message":{"text":"\"update_id\":5,"},"update_id":7,`)); id != 0 {
		t.Errorf("a number is read out of a message: %d", id)
	}
}

// TestWhoseWords: another bot is no person, and what somebody else wrote is
// never an answer or a command.
func TestWhoseWords(t *testing.T) {
	r := newRig(t)
	const head = `"message_id":5,"date":1,"chat":{"id":7,"type":"private"},`
	const person = `"from":{"id":7,"is_bot":false,"first_name":"Ann"},`
	const reply = `,"reply_to_message":{"message_id":2,"date":1,"from":{"id":12345},"chat":{"id":7,"type":"private"},"text":"q"}`
	for name, c := range map[string]struct {
		in   string
		want string // the kind and the text, "" for no event
	}{
		"own words":         {`{"message":{` + head + person + `"text":"/pause"}}`, "command pause"},
		"own reply":         {`{"message":{` + head + person + `"text":"yes"` + reply + `}}`, "reply yes"},
		"forwarded":         {`{"message":{` + head + person + `"forward_origin":{"type":"user"},"text":"/pause"}}`, "text "},
		"forwarded pairing": {`{"message":{` + head + person + `"forward_origin":{"type":"hidden_user"},"text":"/start code"}}`, "text "},
		"over another bot":  {`{"message":{` + head + person + `"via_bot":{"id":9,"is_bot":true},"text":"yes"` + reply + `}}`, "text "},
		"a bot writes":      {`{"message":{` + head + `"from":{"id":7,"is_bot":true},"text":"/pause"}}`, ""},
		"a bot taps":        {`{"callback_query":{"id":"1","from":{"id":7,"is_bot":true},"data":"d"}}`, ""},
	} {
		in := &inbox{}
		r.c.hand(t.Context(), in, []byte(c.in))
		got := ""
		if len(in.events) > 0 {
			got = string(in.events[0].Kind) + " " + in.events[0].Text
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// TestSameTextAfterNoChange: Telegram trims the end of a message, and the text
// kept after "message is not modified" must be the one it holds.
func TestSameTextAfterNoChange(t *testing.T) {
	r := newRig(t)
	r.hello()
	m := channel.Message{Title: "t", Quote: "ends in code `a  `"}
	sent := r.send(m)
	again, err := r.c.Edit(t.Context(), "7", sent.ID, m)
	if err != nil || again != sent || sent.Text != r.fake.Messages()[0].Text || strings.HasSuffix(again.Text, " ") {
		t.Fatalf("%v: first %q, then %q", err, sent.Text, again.Text)
	}
}

func TestCursor(t *testing.T) {
	r := newRig(t)
	r.cur.at = 700000 // from before a quiet week: the service counts from another number now
	r.run()
	r.fake.Say(ann, "Ann", "one")
	r.events(1)
	r.wait("the poll", r.fake.Polling)
	if at, _ := r.cur.Cursor(); at != 1001 {
		t.Fatalf("the place is %d", at)
	}
	// A place that cannot be saved: the update is not handed over until it can.
	r.cur.set(errors.New("the disk is full"))
	r.fake.Say(ann, "Ann", "two")
	r.wait("the trouble", func() bool { return len(r.in.troubles()) == 1 })
	if got := r.in.texts(); len(got) != 1 {
		t.Fatalf("handed over without a saved place: %v", got)
	}
	r.cur.set(nil)
	r.events(2)
}

func TestSecondReader(t *testing.T) {
	r := newRig(t)
	r.run()
	r.wait("the first reader", r.fake.Polling)
	other := &conn{api: newAPI(Options{Base: r.base}, token), pace: usual, cursor: &memCursor{}, lines: map[int64]*line{}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _, _ = other.round(ctx, &inbox{}, 50*time.Second) }()
	r.wait("the trouble", func() bool { return len(r.in.troubles()) > 0 })
	cancel()
	<-done
	if got := r.in.troubles()[0]; !errors.Is(got, channel.ErrTaken) {
		t.Fatalf("trouble: %v", got)
	}
	if got := r.naps.list(); got[len(got)-1] != 30*time.Second {
		t.Fatalf("pauses: %v", got)
	}
	r.fake.Say(ann, "Ann", "back")
	r.events(1)
	r.wait("the end of the trouble", func() bool { got := r.in.troubles(); return got[len(got)-1] == nil })
}

func TestToken(t *testing.T) {
	r := newRig(t)
	if _, err := open(t.Context(), Options{Base: r.base}, usual, "12345:other", r.cur); !errors.Is(err, channel.ErrToken) {
		t.Errorf("another token: %v", err)
	}
	for _, bad := range []string{"", "x", "12345", "12345:a b", "12345:%zz", "12345:a/../b", "12345:a\n", ":a"} {
		if _, err := open(t.Context(), Options{Base: r.base}, usual, bad, r.cur); !errors.Is(err, channel.ErrBadToken) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	ch, err := Driver(Options{Base: r.base}).Open(t.Context(), "12345:other", r.cur)
	if err == nil || ch != nil {
		t.Errorf("the driver: %v, %v", ch, err)
	}
	// It is revoked while Run polls.
	done := make(chan error, 1)
	go func() { done <- r.c.Run(t.Context(), r.in) }()
	r.wait("the poll", r.fake.Polling)
	r.fake.Fail("getUpdates", 401, "Unauthorized", 1)
	if err := <-done; err != channel.ErrToken {
		t.Fatalf("run: %v", err)
	}
	if got := r.in.troubles(); len(got) != 0 {
		t.Fatalf("trouble: %v", got)
	}
}

func TestSendOnceAndInLine(t *testing.T) {
	r := newRig(t)
	r.hello()

	// The service says when to come back.
	r.fake.Fail("sendMessage", 429, "Too Many Requests: retry after 17", 1)
	r.send(channel.Message{Title: "a"})
	if got := r.naps.list(); !reflect.DeepEqual(got, []time.Duration{17 * time.Second}) {
		t.Fatalf("pauses: %v", got)
	}
	// Longer than the caller has: at once.
	r.fake.Fail("sendMessage", 429, "Too Many Requests: retry after 17", 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := r.c.Send(ctx, "7", channel.Message{Title: "b"}); !unsent(err) {
		t.Fatalf("a wait that is too long: %v", err)
	}

	// The next ones keep a second between them, in order.
	before := len(r.naps.list())
	for i := range 3 {
		r.send(channel.Message{Title: fmt.Sprint("line ", i)})
	}
	for _, d := range r.naps.list()[before:] {
		if d < 300*time.Millisecond || d > time.Second {
			t.Errorf("a pause of %v between two messages", d)
		}
	}
	if n := len(r.naps.list()) - before; n != 3 {
		t.Errorf("%d pauses for 3 messages", n)
	}

	// The answer is lost: the message may be there, so it is not sent again.
	n := len(r.fake.Messages())
	r.fake.Lose("sendMessage", 1)
	if _, err := r.c.Send(t.Context(), "7", channel.Message{Title: "c"}); err == nil || unsent(err) {
		t.Fatalf("a lost answer: %v", err)
	}
	if got := len(r.fake.Messages()); got != n+1 {
		t.Fatalf("%d messages after a lost answer", got-n)
	}
	r.fake.Close()
	if _, err := r.c.Send(t.Context(), "7", channel.Message{Title: "d"}); !unsent(err) {
		t.Fatalf("no connection: %v", err)
	}
}

func unsent(err error) bool {
	var u interface{ Unsent() bool }
	return errors.As(err, &u) && u.Unsent()
}

func TestSimplerForms(t *testing.T) {
	r := newRig(t)
	r.hello()
	calls := func() (n int) {
		for _, c := range r.fake.Calls() {
			if c.Method == "sendmessage" || c.Method == "editmessagetext" || c.Method == "editmessagereplymarkup" {
				n++
			}
		}
		return n
	}
	last := func() faketg.Message { m := r.fake.Messages(); return m[len(m)-1] }

	r.fake.Fail("sendMessage", 400, "Bad Request: can't parse entities: Unsupported start tag \"x\" at byte offset 3", 1)
	r.send(channel.Message{Title: "t", Quote: "**a** <b>"})
	if m := last(); m.HTML != "<b>t</b>\n<blockquote>**a** &lt;b&gt;</blockquote>" {
		t.Errorf("plain: %s", m.HTML)
	}

	// The service takes no address without a dot. It is learned once.
	m := channel.Message{Title: "t", Foot: []string{"foot"}, Buttons: [][]channel.Button{{{Text: "1", Data: "d"}}, {{Text: "Open CuliBox", URL: "http://culibox:8899/#session=3"}}}}
	before := calls()
	r.send(m)
	r.send(m)
	if got := calls() - before; got != 3 {
		t.Errorf("%d calls for two messages with a refused address", got)
	}
	if got := last(); got.Text != "t\nfoot\nOpen CuliBox: http://culibox:8899/#session=3" || len(got.Buttons) != 1 || got.Buttons[0][0].Data != "d" {
		t.Errorf("without the address button: %+v", got)
	}
	r.c.badHost = ""
	id := strconv.FormatInt(last().ID, 10)
	if err := r.c.SetButtons(t.Context(), "7", id, [][]channel.Button{{{Text: "Answered", URL: "http://culibox/"}}}); err != nil || last().Buttons != nil {
		t.Errorf("buttons with a refused address: %v, %+v", err, last().Buttons)
	}

	r.fake.Fail("sendMessage", 400, "Bad Request: message is too long", 1)
	r.send(channel.Message{Title: "t", Quote: strings.Repeat("word ", 780)})
	if got := units(last().Text); got > lessText || got < lessText-400 {
		t.Errorf("shorter: %d characters", got)
	}

	// What stays refused comes back as an error, after a few tries at most.
	before = calls()
	r.fake.Fail("sendMessage", 400, "Bad Request: can't parse entities: x", -1)
	if _, err := r.c.Send(t.Context(), "7", m); err == nil || calls()-before > 2 {
		t.Errorf("always refused: %v after %d calls", err, calls()-before)
	}
	r.fake.Heal()
	r.fake.Fail("editMessageText", 429, "Too Many Requests: retry after 1", -1)
	if _, err := r.c.Edit(t.Context(), "7", id, m); err == nil {
		t.Error("an edit that always has to wait ends without an error")
	}
	if _, err := r.c.Send(t.Context(), "7", channel.Message{Title: "t", Buttons: [][]channel.Button{{{Text: "1", Data: strings.Repeat("d", 65)}}}}); err == nil {
		t.Error("65 bytes of data are taken")
	}
}

func TestDrop(t *testing.T) {
	r := newRig(t)
	if err := r.c.Drop(t.Context()); err != nil { // nothing there
		t.Fatal(err)
	}
	for _, s := range []string{"old 1", "old 2", "old 3"} {
		r.fake.Say(ann, "Ann", s)
	}
	if err := r.c.Drop(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.fake.Say(ann, "Ann", "new")
	stop := r.run()
	r.events(1)
	r.wait("the poll", r.fake.Polling)
	if got := r.in.texts(); !reflect.DeepEqual(got, []string{"new"}) {
		t.Fatalf("brought: %v", got)
	}
	if err := stop(); err == nil {
		t.Fatal("run ended without a reason")
	}

	// Run has three in its hand when the queue is thrown away.
	r = newRig(t)
	r.in.take = func(e channel.Event) string {
		if e.Text == "first" {
			if err := r.c.Drop(t.Context()); err != nil {
				t.Error(err)
			}
		}
		return ""
	}
	for _, s := range []string{"first", "second", "third"} {
		r.fake.Say(ann, "Ann", s)
	}
	r.run()
	r.events(1)
	r.wait("the poll", r.fake.Polling)
	r.fake.Say(ann, "Ann", "after")
	r.events(2)
	if got := r.in.texts(); !reflect.DeepEqual(got, []string{"first", "after"}) {
		t.Fatalf("brought: %v", got)
	}
}

// TestServerWithHTTP2 calls a server that speaks HTTP/2 to whoever offers it, as
// the real service does. The made-up one of the other tests has no TLS, where
// nobody offers anything.
func TestServerWithHTTP2(t *testing.T) {
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"result":%q}`, r.Proto)
	}))
	s.EnableHTTP2 = true
	s.StartTLS()
	defer s.Close()

	a := newAPI(Options{Base: s.URL}, token)
	tr := a.client.Transport.(*http.Transport)
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = new(tls.Config)
	}
	tr.TLSClientConfig.RootCAs = x509.NewCertPool()
	tr.TLSClientConfig.RootCAs.AddCert(s.Certificate())

	var proto string
	if err := a.call(t.Context(), "getMe", 10*time.Second, struct{}{}, &proto); err != nil {
		t.Fatal(err)
	}
	if proto != "HTTP/1.1" {
		t.Errorf("spoke %s, want HTTP/1.1 (see transport)", proto)
	}
}

// TestNoTokenAnywhere breaks every method in every way and looks for the token
// in what comes out.
func TestNoTokenAnywhere(t *testing.T) {
	var strayed []string
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		strayed = append(strayed, r.URL.Path+" "+r.Header.Get("Referer"))
	}))
	defer elsewhere.Close()
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, strings.ReplaceAll(body, "PATH", r.URL.Path))
		}
	}
	broken := map[string]http.HandlerFunc{
		"redirect": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, elsewhere.URL+r.URL.Path, 307) },
		"cut":      func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"slow": func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body) // only then does the server see the caller leave
			<-r.Context().Done()
		},
		"another's page": answer(200, "<html>PATH</html>"),
		"another's 401":  answer(401, "PATH"),
		"echo 400":       answer(400, `{"ok":false,"error_code":400,"description":"Bad Request: PATH"}`),
		"echo 500":       answer(500, `{"ok":false,"error_code":500,"description":"PATH"}`),
		"echo 403":       answer(403, `{"ok":false,"description":"PATH"}`),
		"a 404":          answer(404, `{"ok":false,"description":"PATH"}`),
		"wrong result":   answer(200, `{"ok":true,"result":"PATH"}`),
		"too large":      answer(200, strings.Repeat(" ", maxBody+1)),
	}
	bases := map[string]string{"closed port": "http://127.0.0.1:1", "no such name": "http://no-such-host.invalid", "bad address": "http://[::1"}
	for name, h := range broken {
		s := httptest.NewServer(h)
		defer s.Close()
		s.Config.ErrorLog = nil
		bases[name] = s.URL
	}
	for name, base := range bases {
		p := quick(&naps{})
		p.call, p.poll, p.slack = 50*time.Millisecond, 20*time.Millisecond, 30*time.Millisecond
		if name == "too large" {
			p.call = 5 * time.Second
		}
		c := &conn{api: newAPI(Options{Base: base}, token), pace: p, cursor: &memCursor{}, lines: map[int64]*line{}, name: "b"}
		in := &inbox{}
		_, openErr := open(t.Context(), Options{Base: base}, p, token, &memCursor{})
		_, sendErr := c.Send(t.Context(), "7", channel.Message{Title: "x"})
		_, editErr := c.Edit(t.Context(), "7", "1", channel.Message{Title: "x"})
		buttonErr := c.SetButtons(t.Context(), "7", "1", nil)
		dropErr := c.Drop(t.Context())
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
		runErr := c.Run(ctx, in)
		cancel()
		all := append(in.troubles(), openErr, sendErr, editErr, dropErr, runErr)
		if name != "wrong result" { // SetButtons does not read it
			all = append(all, buttonErr)
		}
		for i, err := range all {
			if err == nil {
				t.Errorf("%s: no error (%d)", name, i)
			}
			for ; err != nil; err = errors.Unwrap(err) {
				for _, s := range []string{fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
					if strings.Contains(s, secret) || strings.Contains(s, "12345:") {
						t.Errorf("%s: the token is in %q", name, s)
					}
				}
			}
		}
		if name == "another's 401" && (errors.Is(openErr, channel.ErrToken) || errors.Is(runErr, channel.ErrToken)) {
			t.Error("a page of a network counts as the service refusing the token")
		}
		if s := fmt.Sprintf("%v %+v %#v %+v", c, c, c, *c.api); strings.Contains(s, secret) {
			t.Errorf("the token is in a print of the connection")
		}
	}
	if len(strayed) > 0 {
		t.Errorf("a redirect was followed: %d requests", len(strayed))
	}
}

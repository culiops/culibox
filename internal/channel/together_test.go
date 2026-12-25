package channel_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/channel"
	"github.com/culiops/culibox/internal/channel/telegram"
	"github.com/culiops/culibox/internal/channel/telegram/faketg"
)

// one is a source with one session.
type one struct {
	mu  sync.Mutex
	e   channel.Entry
	c   channel.Content
	got chan channel.Answer
}

func (o *one) set(e channel.Entry, c channel.Content) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.e, o.c = e, c
}
func (o *one) Name() string { return "things" }
func (o *one) Entries() []channel.Entry {
	o.mu.Lock()
	defer o.mu.Unlock()
	return []channel.Entry{o.e}
}
func (o *one) Read(_, prompt string) (channel.Content, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if prompt != o.e.Prompt {
		return channel.Content{}, channel.ErrGone
	}
	return o.c, nil
}
func (o *one) Answer(_ context.Context, _, _ string, a channel.Answer) (string, error) {
	o.got <- a
	return "receipt", nil
}
func (o *one) Arrived(_, _, _ string) bool { return true }

type box map[string]string

func (b box) Get(id string) ([]byte, error) {
	if v, ok := b[id]; ok {
		return []byte(v), nil
	}
	return nil, errors.New("no such value")
}
func (b box) Set(id string, v []byte, _ string) error { b[id] = string(v); return nil }
func (b box) Remove(id, _ string) error               { delete(b, id); return nil }

// The core and the Telegram driver against a made-up Bot API: pair, a message
// and a reply, a tap, and a command that is allowed. What the driver makes of a
// text must still pass the core's comparison with what it sent.
func TestWithTelegram(t *testing.T) {
	const person = 77
	token := "12345:" + strings.Repeat("A", 35)
	srv := faketg.New(token)
	base, err := srv.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	src := &one{got: make(chan channel.Answer, 1)}
	var mu sync.Mutex
	now := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	later := func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
	s, err := channel.New(channel.Deps{
		Path: filepath.Join(t.TempDir(), "channels.db"), Sources: []channel.Source{src},
		Drivers: []channel.Driver{telegram.Driver(telegram.Options{Base: base})}, Secrets: box{},
		Store:    func() channel.StoreState { return channel.StoreState{Ready: true} },
		Projects: func() []channel.Project { return []channel.Project{{Name: "shop", MayHost: true, Known: true}} },
		Audit:    func(_, _, _, _ string) error { return nil },
		Now:      func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		Logf:     t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// message waits until the bot's last message holds a text; it comes over HTTP.
	message := func(text string) faketg.Message {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if all := srv.Messages(); len(all) > 0 && strings.Contains(all[len(all)-1].Text, text) {
				return all[len(all)-1]
			}
		}
		t.Fatalf("no message %q in %+v", text, srv.Messages())
		return faketg.Message{}
	}
	answer := func() channel.Answer {
		t.Helper()
		select {
		case a := <-src.got:
			return a
		case <-time.After(20 * time.Second):
			t.Fatalf("no answer; the last message is %+v", srv.Messages()[len(srv.Messages())-1])
			return channel.Answer{}
		}
	}
	show := func(prompt string, kind channel.Kind, can channel.Can, c channel.Content) {
		mu.Lock()
		since := now
		mu.Unlock()
		src.set(channel.Entry{Ref: "1", Prompt: prompt, Kind: kind, Project: "shop", Title: "fix <b>&", Host: true, Since: since, Path: "/#session=1", Can: can}, c)
		later(time.Minute)
		s.Tick()
	}

	ok(s.Connect(t.Context(), "telegram", token, "web"))
	ok(s.SetAddress("telegram", "https://box.example", "web"))
	for !srv.Polling() {
		time.Sleep(5 * time.Millisecond)
	}
	p, err := s.Pair("telegram", "web")
	ok(err)
	_, code, _ := strings.Cut(p.Link, "?start=")
	srv.Say(person, "Person", "/start "+code)
	message("Connected to CuliBox.")
	ok(s.SetLevels("telegram", map[string]channel.Level{"shop": channel.LevelAnswer}, "web"))
	ok(s.SetHostOK("telegram", true, "web"))
	later(10 * time.Minute)

	show("p1", channel.KindFinished, channel.Can{Text: true}, channel.Content{Text: "**Fixed** `a < b`:\n\n```go\nif a < b {\n\tx()\n}\n```\n- see [this](https://a.example)\n\n| a | b |\n|---|---|\n| 1 | 2 |"})
	srv.Reply(person, message("Finished its turn").ID, "file it,\n  go on")
	if a := answer(); a.Text != "file it,\n  go on" {
		t.Errorf("reply: %+v", a)
	}
	message("✓ Sent to fix <b>&")

	show("p2", channel.KindQuestion, channel.Can{Text: true, Choose: true}, channel.Content{Questions: []channel.Question{
		{Text: "Which *region* first?", Options: []channel.Option{{Label: "Singapore", Description: "most users"}, {Label: "Frankfurt"}}}}})
	m := message("Asks you")
	srv.Tap(person, m.ID, m.Buttons[0][1].Data)
	if a := answer(); len(a.Picks) != 1 || len(a.Picks[0].Options) != 1 || a.Picks[0].Options[0] != 1 {
		t.Errorf("tap: %+v", a)
	}
	message("✓ Sent")

	cmd := "cat > notes.md <<'X'\n```sh\n  a <b> && c\n```\nX\n\nmake   deploy"
	show("p3", channel.KindPermission, channel.Can{Deny: true, Allow: true}, channel.Content{Command: cmd})
	m = message("Asks to run a command")
	srv.Tap(person, m.ID, m.Buttons[0][1].Data)
	if a := answer(); a.Verdict != channel.VerdictAllow || a.Command != cmd {
		t.Errorf("allow: %+v", a)
	}
	message("✓ Sent")
}

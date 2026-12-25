package channel

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNothingIsSentWhileSomebodyIsHere(t *testing.T) {
	r := newRig(t, full)
	n := r.ch.count()
	r.finished("1", "p1", "Done.")
	for range 30 {
		r.clock.add(time.Minute)
		r.s.Touch()
		r.tick()
	}
	equal(t, "messages", r.ch.count(), n)
	r.leave()
	equal(t, "messages", r.ch.count(), n+1)
	r.tick()
	equal(t, "once", r.ch.count(), n+1)
	equal(t, "rows", strings.Join(r.audited(AuditSent), ";"), AuditSent+" culibox finished 1")
}

func TestAWaitMustLast(t *testing.T) {
	r := newRig(t, full)
	r.leave()
	n := r.ch.count()
	r.finished("1", "p1", "Done.")
	r.clock.add(29 * time.Second)
	r.tick()
	equal(t, "after 29 s", r.ch.count(), n)
	r.clock.add(time.Second)
	r.tick()
	equal(t, "after 30 s", r.ch.count(), n+1)
}

func TestWhatWaitedIsOneMessage(t *testing.T) {
	r := newRig(t, full)
	r.finished("1", "p1", "Done.")
	r.clock.add(time.Minute)
	r.finished("2", "p2", "Also done.")
	old := r.finished("3", "p3", "Yesterday.")
	old.Since = r.clock.now().Add(-25 * time.Hour)
	r.src.put(old, Content{Text: "Yesterday."})
	n := r.ch.count()
	r.leave()
	m := r.last()
	equal(t, "messages", r.ch.count(), n+1)
	equal(t, "text", m.text, "2 sessions wait for you\n1 shop · session 1\n2 shop · session 2")
	equal(t, "buttons", labels(m), "1 2 | Open CuliBox")
	r.tick()
	r.tick()
	equal(t, "not again", r.ch.count(), n+1)
	r.tap(m.id, "2")
	equal(t, "shown", r.last().m.Quote, "Also done.")
	r.reply(r.last().id, "go on")
	equal(t, "answers", len(r.src.given()), 1)
	// A new one while he is away comes as itself.
	r.finished("1", "p4", "Next.")
	r.clock.add(time.Minute)
	r.tick()
	equal(t, "new", r.last().m.Quote, "Next.")
}

func TestNameOnlySaysOnlyNames(t *testing.T) {
	for kind, c := range map[Kind]Content{
		KindFinished:   {Text: "SECRET"},
		KindQuestion:   {Text: "SECRET", Questions: []Question{{Text: "SECRET", Options: []Option{{"SECRET", "SECRET"}}}}},
		KindPermission: {Command: "SECRET"},
	} {
		t.Run(string(kind), func(t *testing.T) {
			r := newRig(t, full)
			r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelName}, "web"))
			e := r.finished("1", "p1", "")
			e.Kind, e.Host, e.Note, e.Can = kind, true, "Its sign-in has expired.", Can{true, true, true, true}
			m := r.sent(e, c)
			want := Message{Title: "shop · session 1", Line: "Waits for you", Foot: []string{"Its sign-in has expired."},
				Buttons: [][]Button{{{Text: sayOpen, URL: "https://box.example/#session=1"}}}}
			if !reflect.DeepEqual(m.m, want) {
				t.Errorf("got %+v\nwant %+v", m.m, want)
			}
		})
	}
}

func TestReadShowsButTakesNothing(t *testing.T) {
	r := newRig(t, full)
	r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelRead}, "web"))
	m := r.sent(r.question("1", "q1"), twoQuestions)
	equal(t, "text", m.text, "shop · session 1\nAsks you\nWhich region first?\n1 Singapore: most users\n2 Frankfurt: least traffic\n\nWhich days?\n1 Monday\n2 Tuesday\n3 Friday")
	equal(t, "buttons", labels(m), sayOpen)
}

func TestTheCap(t *testing.T) {
	r := newRig(t, full)
	r.leave()
	n := r.ch.count()
	turn := func(i int) {
		r.finished("1", fmt.Sprint("p", i), fmt.Sprint("Turn ", i))
		r.clock.add(time.Minute)
		r.tick()
	}
	for i := range 25 {
		turn(i)
	}
	equal(t, "messages", r.ch.count(), n+21)
	equal(t, "the last", r.last().text, "shop · session 1\n20 messages in an hour. Nothing more from it for an hour.")
	r.finished("2", "x", "Another session.")
	r.clock.add(time.Minute)
	r.tick()
	equal(t, "another session", r.last().m.Quote, "Another session.")
	r.clock.add(time.Hour)
	turn(99)
	equal(t, "an hour later", r.last().m.Quote, "Turn 99")
}

func TestGoneAndBack(t *testing.T) {
	for name, tc := range map[string]struct {
		now  Entry // what the session does instead
		want string
	}{
		"answered at the desk": {Entry{Ref: "1", Kind: KindWorking, Project: "shop"}, sayAnswered},
		"ended":                {Entry{Ref: "1"}, sayEnded},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, full)
			e := r.permission(false)
			m := r.sent(e, Content{Command: "make"})
			r.src.put(tc.now, Content{})
			r.tick()
			equal(t, "after one look", labels(r.msg(m.id)), "Deny | Open CuliBox")
			r.tick()
			equal(t, "after two", labels(r.msg(m.id)), tc.want)
			n := r.ch.count()
			r.src.put(e, Content{Command: "make"})
			r.tick()
			equal(t, "back", labels(r.msg(m.id)), "Deny | Open CuliBox")
			equal(t, "no new message", r.ch.count(), n)
			r.tap(m.id, "Deny")
			equal(t, "answers", len(r.src.given()), 1)
		})
	}
}

func TestAnItemExpires(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.permission(false), Content{Command: "make"})
	r.clock.add(7 * 24 * time.Hour)
	r.tick()
	equal(t, "buttons", labels(r.msg(m.id)), sayOpen)
	r.clock.add(31 * 24 * time.Hour)
	r.tick()
	var n int
	r.ok(r.s.db.db.QueryRow(`SELECT (SELECT count(*) FROM items) + (SELECT count(*) FROM messages) + (SELECT count(*) FROM counts)`).Scan(&n))
	equal(t, "rows after 30 days", n, 0)
}

func TestALowerLevelTakesTheButtonsAway(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.permission(false), Content{Command: "make"})
	r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelRead}, "web"))
	r.tick()
	equal(t, "at Read", labels(r.msg(m.id)), sayOpen)
	r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelAnswer}, "web"))
	r.tick()
	equal(t, "back", labels(r.msg(m.id)), "Deny | Open CuliBox")
}

func TestNotice(t *testing.T) {
	r := newRig(t, full)
	note := func(prompt string) {
		r.clock.add(time.Minute)
		r.src.put(Entry{Ref: "app", Prompt: prompt, Kind: KindNotice, Project: "shop", Title: "Bills · run failed", Switch: "bills", Since: r.clock.now(), Path: "/"}, Content{Text: "No sign-in."})
		r.clock.add(time.Second)
		r.tick()
	}
	n := r.ch.count()
	note("run1")
	equal(t, "switch off", r.ch.count(), n)
	r.clock.add(time.Second)
	r.ok(r.s.SetSwitch(chat, "shop", "bills", true, "web"))
	r.tick()
	equal(t, "from before the switch", r.ch.count(), n)
	note("run2") // somebody is here: a notice does not wait for that
	equal(t, "sent", r.last().text, "shop · Bills · run failed\nFor your information\nNo sign-in.")
	r.tick()
	equal(t, "once", r.ch.count(), n+1)
	r.reply(r.last().id, "hm")
	equal(t, "nothing to answer", r.last().text, sayGone)
	r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelName}, "web"))
	note("run3")
	equal(t, "at Name only", r.last().text, "shop · Bills · run failed\nFor your information")
	equal(t, "no such app", r.s.SetSwitch(chat, "blog", "bills", true, "web"), ErrBadProject)
}

func TestOffAsksNoSource(t *testing.T) {
	r := newRig(t, full)
	r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelOff}, "web"))
	r.src.asked = 0
	r.leave()
	equal(t, "asked", r.src.asked, 0)
}

// The network is away for an hour: no log flood, nothing lost, nothing doubled.
func TestNoNetwork(t *testing.T) {
	for name, says := range map[string]bool{"the channel says so": true, "only the sends fail": false} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, full)
			r.leave()
			n, tried := r.ch.count(), r.ch.tried
			r.ch.setFail(unsent{errors.New("dial: " + token())})
			if says {
				r.ch.in.Trouble(errors.New("dial"))
			}
			r.finished("1", "p1", "Done.")
			for range 12 * 60 {
				r.clock.add(5 * time.Second)
				r.tick()
			}
			equal(t, "messages", r.ch.count(), n)
			if says {
				equal(t, "tries", r.ch.tried, tried)
				equal(t, "trouble", r.s.View().Channels[0].Trouble, troubleNetwork)
			} else if got := r.ch.tried - tried; got < 5 || got > 12 {
				t.Errorf("%d tries", got)
			}
			if len(r.logs) > 2 || strings.Contains(strings.Join(r.logs, ""), token()) {
				t.Errorf("log: %q", r.logs)
			}
			equal(t, "rows", len(r.audited(AuditSent)), map[bool]int{true: 0, false: 1}[says])
			r.ch.setFail(nil)
			r.ch.in.Trouble(nil)
			for range 3 {
				r.tick()
			}
			equal(t, "messages", r.ch.count(), n+1)
			equal(t, "trouble", r.s.View().Channels[0].Trouble, "")
		})
	}
}

func TestSummaryWaitsForTheNetwork(t *testing.T) {
	r := newRig(t, full)
	r.finished("1", "p1", "Done.")
	r.finished("2", "p2", "Done.")
	r.ch.setFail(unsent{errors.New("dial")})
	n := r.ch.count()
	r.leave()
	r.ch.setFail(nil)
	r.tick()
	r.clock.add(time.Minute)
	r.tick()
	r.tick()
	equal(t, "messages", r.ch.count(), n+1)
	equal(t, "it", r.last().m.Title, "2 sessions wait for you")
}

// The message arrived, but CuliBox never heard so: it is not sent again, also
// not after a restart. /status still shows it.
func TestAMessageThatMayHaveArrived(t *testing.T) {
	for name, waits := range map[string]int{"one": 1, "a summary": 2} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, full)
			n := r.ch.count()
			for i := range waits {
				r.finished(fmt.Sprint(i), fmt.Sprint("p", i), "Done.")
			}
			r.ch.lost = true
			r.leave()
			r.ch.lost = false
			more := func() {
				for range 20 {
					r.clock.add(time.Minute)
					r.tick()
				}
			}
			more()
			r.s.Stop()
			r.open()
			r.tick()
			<-r.ch.started
			more()
			equal(t, "messages", r.ch.count(), n+1)
			r.command("status")
			r.tap(r.last().id, "1")
			r.reply(r.last().id, "go on")
			equal(t, "answers", len(r.src.given()), 1)
		})
	}
}

// Many sessions with long names still make a list that is sent.
func TestLongLists(t *testing.T) {
	for _, limit := range []int{4096, 700} {
		r := newRig(t, full)
		r.ch.caps.MaxText = limit
		for i := range 30 {
			e := r.finished(fmt.Sprint(i), fmt.Sprint("p", i), "Done.")
			e.Title = strings.Repeat("a long name ", 30)
			r.src.put(e, Content{Text: "Done."})
		}
		check := func(what string, most int) *fakeMsg {
			t.Helper()
			m := r.last()
			lines, buttons := len(m.m.Foot), strings.Count(labels(m), " ")
			more := strings.HasPrefix(m.m.Foot[lines-1], "and ")
			if units(m.text) > limit || lines > most+1 || lines < 5 || !more && what != "which" || buttons == 0 {
				t.Errorf("%s at %d: %d characters, %d lines, %s\n%s", what, limit, units(m.text), lines, labels(m), m.text)
			}
			return m
		}
		r.leave()
		m := check("summary", 20)
		equal(t, "title", m.m.Title, "30 sessions wait for you")
		equal(t, "a line", units(m.m.Foot[0]), len("1 ")+lineMax)
		r.tick()
		equal(t, "not again", r.last().id, m.id)
		r.command("status")
		m = check("status", 20)
		for i := range len(m.m.Foot) - 1 {
			r.tap(m.id, fmt.Sprint(i+1)) // now they are open messages
		}
		r.say("hello")
		equal(t, "which", check("which", 8).m.Title, sayWhich)
	}
}

// A channel that can only send: no buttons, no word about answering.
func TestAChannelThatOnlySends(t *testing.T) {
	r := newRig(t, full)
	r.ch.caps = Caps{MaxText: 900}
	e := r.question("1", "q1")
	e.Can.Deny = true
	m := r.sent(e, Content{Questions: []Question{{Text: strings.Repeat("Long. ", 200), Options: twoQuestions.Questions[0].Options}}})
	if m.m.Buttons != nil || m.m.Foot != nil || units(m.text) > 900 {
		t.Errorf("%d characters, %+v", units(m.text), m.m)
	}
	r.src.put(Entry{Ref: "1"}, Content{})
	r.tick()
	r.tick() // it cannot change what it sent, so nothing is tried
	equal(t, "log", strings.Join(r.logs, ""), "")
}

// An agent that lacks a capability gets no button for it.
func TestCapabilities(t *testing.T) {
	base := draft{id: "x", open: true, read: true, level: LevelAnswer, caps: full, entry: Entry{Kind: KindQuestion}, content: Content{Questions: twoQuestions.Questions[:1]}}
	base.prog = newProgress(base.content.Questions)
	with := func(c Can) *fakeMsg { d := base; d.entry.Can = c; return &fakeMsg{m: d.message()} }
	equal(t, "all", labels(with(Can{Text: true, Choose: true})), "1 2")
	equal(t, "text only", labels(with(Can{Text: true})), "")
	equal(t, "text only", with(Can{Text: true}).m.Foot[0], footReply)
	if m := with(Can{Choose: true}); len(m.m.Foot) != 0 || labels(m) != "1 2" {
		t.Errorf("choices only: %+v", m.m)
	}
	if m := with(Can{}); len(m.m.Foot) != 0 || labels(m) != "" {
		t.Errorf("nothing: %+v", m.m)
	}
}

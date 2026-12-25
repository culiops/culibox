package channel

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var twoQuestions = Content{Questions: []Question{
	{Text: "Which region first?", Options: []Option{{"Singapore", "most users"}, {"Frankfurt", "least traffic"}}},
	{Text: "Which days?", Options: []Option{{"Monday", ""}, {"Tuesday", ""}, {"Friday", ""}}, Multi: true},
}}

func (r *rig) question(ref, prompt string) Entry {
	return Entry{Ref: ref, Prompt: prompt, Kind: KindQuestion, Project: "shop", Title: "session " + ref,
		Since: r.clock.now(), Path: "/#session=" + ref, Can: Can{Text: true, Choose: true}}
}

func (r *rig) permission(host bool) Entry {
	return Entry{Ref: "1", Prompt: "p1", Kind: KindPermission, Project: "shop", Title: "session 1", Host: host,
		Since: r.clock.now(), Path: "/#session=1", Can: Can{Deny: true, Allow: true}}
}

func TestAnAnswerReachesItsSession(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Fixed 3 of 4."})
	equal(t, "message", m.text, "shop · session 1\nFinished its turn\nFixed 3 of 4.\n"+footReply)
	equal(t, "link", m.m.Buttons[0][0], Button{Text: sayOpen, URL: "https://box.example/#session=1"})
	r.reply(m.id, "file it,\ngo on")
	if got := r.src.given(); len(got) != 1 || !reflect.DeepEqual(got[0], given{"1", "p1", Answer{Text: "file it,\ngo on"}}) {
		t.Fatalf("answers: %+v", got)
	}
	equal(t, "result", r.last().text, "✓ Sent to session 1")
	equal(t, "reply to", r.last().m.ReplyTo, "own")
	equal(t, "audit", strings.Join(r.audited(AuditAnswered), ";"), AuditAnswered+" madeup:77 finished 1 text")
}

// Every check of spec §8 fails alone: nothing reaches the source.
func TestAnswerChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(r *rig, m *fakeMsg)
		event  func(e *Event)
		say    string
		why    string
	}{
		"1 paused":                       {before: func(r *rig, _ *fakeMsg) { r.ok(r.s.db.exec(`UPDATE channels SET paused = 1, drop_queue = 0`)) }, say: sayPaused, why: "paused"},
		"1 the queue is not dropped yet": {before: func(r *rig, _ *fakeMsg) { r.ok(r.s.db.setDrop(chat, true)) }, say: sayPaused, why: "paused"},
		"2 somebody else":                {event: func(e *Event) { e.From.ID = "78" }},
		"2 somebody without an id":       {event: func(e *Event) { e.From.ID = "" }},
		"2 in a group":                   {event: func(e *Event) { e.Private = false }},
		"2 somebody else while paused": {before: func(r *rig, _ *fakeMsg) { r.ok(r.s.Pause(chat, "web")) },
			event: func(e *Event) { e.From.ID = "78" }},
		"3 another text":     {event: func(e *Event) { e.Shown += "." }, say: sayChanged, why: "changed"},
		"3 no text":          {event: func(e *Event) { e.HasText = false }, say: sayChanged, why: "changed"},
		"3 unknown message":  {event: func(e *Event) { e.ID = "999" }, say: sayChanged, why: "changed"},
		"3 the item expired": {before: func(r *rig, _ *fakeMsg) { r.ok(r.s.db.exec(`UPDATE items SET state = 'expired'`)) }, say: sayGone, why: "closed 1"},
		"4 the level went down": {before: func(r *rig, _ *fakeMsg) {
			r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelRead}, "web"))
		}, say: sayAnswersOff, why: "level 1"},
		"4 the project is gone": {before: func(r *rig, _ *fakeMsg) { r.set(func() { r.projects = nil }) }, say: sayAnswersOff, why: "level 1"},
		"4 a Host session, not confirmed": {before: func(r *rig, _ *fakeMsg) {
			e := r.finished("1", "p1", "Done.")
			e.Host = true
			r.src.put(e, Content{Text: "Done."})
		}, say: sayHostOff, why: "host 1"},
		"4 a box shared with a lower project": {before: func(r *rig, _ *fakeMsg) {
			e := r.finished("1", "p1", "Done.")
			e.Group = "box"
			r.src.put(e, Content{Text: "Done."})
			r.src.put(Entry{Ref: "2", Kind: KindWorking, Project: "blog", Group: "box"}, Content{})
		}, say: sayAnswersOff, why: "level 1"},
		"5 another prompt": {before: func(r *rig, _ *fakeMsg) { r.finished("1", "p2", "Something new.") }, say: sayGone, why: "gone 1"},
		"5 it works": {before: func(r *rig, _ *fakeMsg) {
			r.src.put(Entry{Ref: "1", Prompt: "p1", Kind: KindWorking, Project: "shop"}, Content{})
		}, say: sayGone, why: "gone 1"},
		"5 it takes no text now": {before: func(r *rig, _ *fakeMsg) {
			e := r.finished("1", "p1", "Done.")
			e.Can = Can{}
			r.src.put(e, Content{Text: "Done."})
		}, say: sayNoText, why: "cannot 1"},
		"6 answered already": {before: func(r *rig, _ *fakeMsg) { r.ok(r.s.db.exec(`UPDATE items SET state = 'answered'`)) }, say: sayGone, why: "closed 1"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, full)
			m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
			e := Event{Kind: EventReply, From: me, Private: true, ID: m.id, Shown: m.text, HasText: true, OwnID: "own", Text: "go on"}
			if tc.before != nil {
				tc.before(r, m)
			}
			if tc.event != nil {
				tc.event(&e)
			}
			n := r.ch.count()
			r.take(e)
			if got := r.src.given(); len(got) != 0 {
				t.Fatalf("it reached the session: %+v", got)
			}
			if tc.say == "" { // a stranger
				equal(t, "messages", r.ch.count(), n)
				equal(t, "rows", strings.Join(r.audited(AuditStrangers), ";"), AuditStrangers+" madeup 1")
				return
			}
			equal(t, "said", r.last().text, tc.say)
			equal(t, "rows", strings.Join(r.audited(AuditRefused), ";"), AuditRefused+" madeup:77 "+tc.why)
		})
	}
}

func TestTwoAnswersAtOnce(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			r.ch.in.Take(context.Background(), Event{Kind: EventReply, From: me, Private: true, ID: m.id, Shown: m.text, HasText: true, Text: "go on"})
		})
	}
	wg.Wait()
	r.s.jobs.Wait()
	equal(t, "answers", len(r.src.given()), 1)
}

// Step 6 alone: of two answers that passed the first five, one is delivered.
func TestOnlyOneMarksTheItem(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	e := Event{Kind: EventReply, From: me, Private: true, ID: m.id, Shown: m.text, HasText: true, OwnID: "own", Text: "go on"}
	r.s.mu.Lock()
	c := r.s.conns[chat]
	a, n := r.s.check(c, e, "", false, canText)
	if n != nil {
		t.Fatal(n)
	}
	r.s.finish(c, e, a, Answer{Text: "one"}, "text")
	r.s.finish(c, e, a, Answer{Text: "two"}, "text")
	r.s.mu.Unlock()
	r.s.jobs.Wait()
	if got := r.src.given(); len(got) != 1 || got[0].a.Text != "one" {
		t.Errorf("answers: %+v", got)
	}
}

// Step 3 alone: a choice on an item that is closed changes nothing.
func TestAChoiceOnAClosedItem(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.question("1", "q1"), twoQuestions)
	r.ok(r.s.db.exec(`UPDATE items SET state = 'expired'`))
	equal(t, "toast", r.tap(m.id, "1"), sayGone)
	it, _, _ := r.s.db.itemOf("things", "1", "q1")
	equal(t, "step", it.prog.Step, 0)
}

// stops are the ways a person takes power away, for what is on its way then.
var stops = map[string]func(r *rig){
	"pause":      func(r *rig) { r.ok(r.s.Pause(chat, "web")) },
	"lock":       func(r *rig) { r.set(func() { r.store = StoreState{Ready: true, Locked: true, Locks: true} }) },
	"off":        func(r *rig) { r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelOff}, "web")) },
	"disconnect": func(r *rig) { r.ok(r.s.Disconnect(chat, "web")) },
}

// An answer that waits for its turn is not delivered after any of them.
func TestAnAnswerThatWaitsIsStopped(t *testing.T) {
	stops := maps.Clone(stops)
	stops["read"] = func(r *rig) { r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelRead}, "web")) }
	stops["host"] = func(r *rig) { r.ok(r.s.SetHostOK(chat, false, "web")) }
	for name, stop := range stops {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, full)
			r.ok(r.s.SetHostOK(chat, true, "web"))
			e := r.finished("1", "p1", "")
			e.Host = true
			first := r.sent(e, Content{Text: "Done."})
			at, release := make(chan struct{}, 2), make(chan struct{})
			r.src.mu.Lock()
			r.src.answer = func(given) (string, error) { at <- struct{}{}; <-release; return "", nil }
			r.src.mu.Unlock()
			reply := func(m *fakeMsg) {
				r.ch.in.Take(context.Background(), Event{Kind: EventReply, From: me, Private: true, ID: m.id, Shown: m.text, HasText: true, Text: "go on"})
			}
			reply(first)
			<-at // the first is being delivered
			e.Prompt = "p2"
			r.src.put(e, Content{Text: "Next."})
			r.ok(r.s.sendItem(t.Context(), r.s.conns[chat], snapshot{list: []seen{{e, r.src}}, projects: r.projects}, seen{e, r.src}, sending{asked: true}))
			reply(r.last())
			stop(r)
			close(release)
			r.s.jobs.Wait()
			if got := r.src.given(); len(got) != 1 || got[0].prompt != "p1" {
				t.Errorf("answers: %+v", got)
			}
			if it, _, _ := r.s.db.itemOf("things", "1", "p2"); it.state == itemAnswered {
				t.Error("the item is not open again")
			}
		})
	}
}

// An answer the source holds already, because the session is not silent yet, is
// stopped too, and the person hears why. By then the prompt may be gone: a key
// closed the question.
func TestAnAnswerTheSourceHoldsIsStopped(t *testing.T) {
	level := func(l Level) func(r *rig) {
		return func(r *rig) { r.ok(r.s.SetLevels(chat, map[string]Level{"shop": l}, "web")) }
	}
	for name, tc := range map[string]struct {
		stop     func(r *rig)
		why, say string // say "": the chat cannot be reached any more
	}{
		"off":        {level(LevelOff), "level", sayAnswersOff},
		"read":       {level(LevelRead), "level", sayAnswersOff},
		"host":       {func(r *rig) { r.ok(r.s.SetHostOK(chat, false, "web")) }, "host", sayHostOff},
		"forget":     {func(r *rig) { r.s.Forget("shop") }, "level", sayAnswersOff},
		"pause":      {stops["pause"], "paused", sayPaused},
		"lock":       {func(r *rig) { stops["lock"](r); r.s.tick() }, "paused", ""},
		"disconnect": {stops["disconnect"], "paused", ""},
	} {
		for _, touched := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, touched %v", name, touched), func(t *testing.T) {
				r := newRig(t, full)
				r.s.watchEvery = time.Millisecond
				r.ok(r.s.SetHostOK(chat, true, "web"))
				e := r.finished("1", "p1", "")
				e.Host = true
				m := r.sent(e, Content{Text: "Done."})
				at := make(chan struct{})
				r.src.wait = func(ctx context.Context) error {
					if touched {
						r.src.put(Entry{Ref: "1"}, Content{})
					}
					close(at)
					select {
					case <-ctx.Done():
						return &Refusal{Reason: "Not at its prompt.", Touched: touched}
					case <-time.After(5 * time.Second): // only when nothing stops it
						return nil
					}
				}
				r.ch.in.Take(t.Context(), Event{Kind: EventReply, From: me, Private: true, ID: m.id, Shown: m.text, HasText: true, Text: "go on"})
				<-at
				tc.stop(r)
				r.s.jobs.Wait()
				equal(t, "answers", len(r.src.given()), 0)
				equal(t, "row", strings.Join(r.audited(AuditRefused), ";"), AuditRefused+" madeup:77 "+tc.why+" 1")
				say := tc.say
				if touched {
					say += " Not at its prompt."
				}
				if tc.say != "" {
					equal(t, "said", r.last().m.Line, say)
				}
				if it, _, _ := r.s.db.itemOf("things", "1", "p1"); it.state == itemAnswered != touched {
					t.Errorf("the item is %q", it.state)
				}
			})
		}
	}
}

// Only the rights stop it: the prompt goes away when the answer is typed.
func TestAnAnswerIsNotStoppedByItsOwnKeys(t *testing.T) {
	r := newRig(t, full)
	r.s.watchEvery = time.Millisecond
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	looks := func() int { r.src.mu.Lock(); defer r.src.mu.Unlock(); return r.src.asked }
	r.src.wait = func(ctx context.Context) error {
		r.src.put(Entry{Ref: "1"}, Content{})
		for n := looks(); looks() < n+3; {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Millisecond):
			}
		}
		return ctx.Err()
	}
	r.reply(m.id, "go on")
	equal(t, "said", r.last().text, "✓ Sent to session 1")
	equal(t, "answers", len(r.src.given()), 1)
}

// What an agent said does not leave after any of them, also when it stood in
// line already: a new message, the next part of a long one, a drawn question.
func TestTextThatWaitsIsStopped(t *testing.T) {
	for name, stop := range stops {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, full)
			m := r.sent(r.finished("1", "p1", ""), Content{Text: strings.Repeat("SECRET line\n", 900)})
			q := r.question("2", "q1")
			r.src.put(q, twoQuestions)
			r.command("status")
			r.tap(r.last().id, "1")
			question := r.last()
			if question.m.Line == "Working" || len(question.m.Buttons) < 2 {
				t.Fatalf("not the question: %+v", question.m)
			}
			more, pick := r.tapEvent(m.id, "Show all"), r.tapEvent(question.id, "1")
			at, hold := r.ch.slow()
			r.ch.in.Take(context.Background(), more)
			<-at // the first part is on its way
			r.ch.in.Take(context.Background(), pick)
			r.finished("3", "p3", "SECRET")
			r.clock.add(time.Minute)
			r.s.tick()
			n := r.ch.count()
			stop(r)
			close(hold)
			r.s.jobs.Wait()
			r.ch.mu.Lock()
			defer r.ch.mu.Unlock()
			quotes := 0
			for _, m := range r.ch.sent[n:] {
				if m.m.Quote != "" {
					quotes++
				}
			}
			if quotes > 1 { // the one that had left already
				t.Errorf("%d messages with the agent's words left", quotes)
			}
			for _, m := range r.ch.sent {
				if m.id == question.id && m.edits > 0 {
					t.Error("the question was drawn again")
				}
			}
		})
	}
}

// Step 6: the item is closed in the database before the source is asked.
func TestAnswerIsMarkedFirst(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	r.src.answer = func(given) (string, error) {
		it, _, err := r.s.db.itemOf("things", "1", "p1")
		equal(t, "state", it.state, itemAnswered)
		equal(t, "rows", len(r.audited(AuditAnswered)), 1)
		return "", err
	}
	r.reply(m.id, "go on")
	equal(t, "answers", len(r.src.given()), 1)
}

func TestAnAnswerNeedsItsAuditRow(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	r.set(func() { r.noAudit = AuditAnswered })
	r.reply(m.id, "go on")
	equal(t, "said", r.last().text, sayNoRecord)
	equal(t, "answers", len(r.src.given()), 0)
	r.set(func() { r.noAudit = "" })
	r.reply(m.id, "go on") // it is still open
	equal(t, "answers", len(r.src.given()), 1)
}

// Step 7: only a refusal before anything was touched opens the item again.
func TestRefusalOfTheSource(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		say  string
		open bool
		why  string
	}{
		"before a key": {&Refusal{Reason: "Somebody types there."}, "Somebody types there.", true, "source"},
		"after a key":  {&Refusal{Reason: "The question was closed.", Touched: true}, "The question was closed.", false, "source_touched"},
		"gone":         {ErrGone, sayGone, true, "gone"},
		"unknown":      {errors.New("a secret word"), sayNotSeen, false, "source_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, full)
			m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
			r.src.answer = func(given) (string, error) { return "", tc.err }
			r.reply(m.id, "go on")
			equal(t, "said", r.last().m.Line, tc.say)
			it, _, _ := r.s.db.itemOf("things", "1", "p1")
			equal(t, "open", it.state == itemOpen, tc.open)
			equal(t, "rows", strings.Join(append(r.audited(AuditAnswered), r.audited(AuditRefused)...), ";"),
				AuditAnswered+" madeup:77 finished 1 text;"+AuditRefused+" madeup:77 "+tc.why+" 1")
			if strings.Contains(strings.Join(r.logs, "\n"), "secret word") {
				t.Error("the log holds the error's words")
			}
		})
	}
}

func TestNotSeenByTheAgent(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	r.src.arrived = false
	r.reply(m.id, "go on")
	equal(t, "said", r.last().m.Line, sayNotSeen)
	equal(t, "buttons", labels(r.last()), sayOpen)
}

func TestRestartBetweenMessageAndAnswer(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	r.s.Stop()
	r.open()
	r.tick()
	<-r.ch.started
	r.leave()
	n := r.ch.count()
	equal(t, "drops", r.ch.drops, 1) // only the one of the first connection
	r.reply(m.id, "go on")
	equal(t, "answers", len(r.src.given()), 1)
	r.finished("1", "p2", "Next.")
	r.clock.add(time.Minute)
	r.tick()
	equal(t, "messages after it", r.ch.count(), n+2) // the result and the next turn, not the first one again
}

func TestQuestionsOneAfterTheOther(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.question("1", "q1"), twoQuestions)
	equal(t, "first", m.text, "shop · session 1\nAsks you, 1 of 2\nWhich region first?\n1 Singapore: most users\n2 Frankfurt: least traffic\n"+footReply)
	equal(t, "buttons", labels(m), "1 2 | Open CuliBox")
	first := r.tapEvent(m.id, "2")
	r.take(first)
	m = r.msg(m.id)
	equal(t, "second", m.m.Line, "Asks you, 2 of 2")
	equal(t, "buttons", labels(m), "1 2 3 | Next | Open CuliBox")
	// The same tap again is for a question that is done.
	first.Shown = m.text
	r.take(first)
	equal(t, "still", r.msg(m.id).m.Line, "Asks you, 2 of 2")
	equal(t, "nothing chosen", r.tap(m.id, "Next"), sayChooseOne)
	r.tap(m.id, "3")
	r.tap(m.id, "1")
	r.tap(m.id, "2")
	r.tap(m.id, "✓2")
	equal(t, "buttons", labels(r.msg(m.id)), "✓1 2 ✓3 | Next | Open CuliBox")
	r.tap(m.id, "Next")
	m = r.msg(m.id)
	equal(t, "look", m.text, "shop · session 1\nYour answers\nWhich region first?\n→ Frankfurt\n\nWhich days?\n→ Monday, Friday")
	equal(t, "buttons", labels(m), "Send Start over | Open CuliBox")
	equal(t, "nothing before Send", len(r.src.given()), 0)
	send := r.tapEvent(m.id, "Send")

	r.tap(m.id, "Start over")
	equal(t, "again", r.msg(m.id).m.Line, "Asks you, 1 of 2")
	r.tap(m.id, "1")
	r.reply(m.id, "only on weekends") // own words for the question on screen
	m = r.msg(m.id)
	equal(t, "look", m.m.Quote, "Which region first?\n→ Singapore\n\nWhich days?\n→ only on weekends")
	// A Send button that showed other answers sends nothing.
	send.Shown = m.text
	equal(t, "old Send", r.take(send), sayLookAgain)
	equal(t, "nothing", len(r.src.given()), 0)
	r.tap(m.id, "Send")
	got := r.src.given()
	if len(got) != 1 || !reflect.DeepEqual(got[0].a, Answer{Picks: []Pick{{Options: []int{0}}, {Own: "only on weekends"}}}) {
		t.Fatalf("answers: %+v", got)
	}
	equal(t, "result", r.last().text, "✓ Sent to session 1")
	equal(t, "it was Sending… first", r.last().edits, 1)
	equal(t, "buttons after", labels(r.msg(m.id)), sayOpen)
}

// Two copies of a question: Send on the one with the older words sends nothing.
func TestSendOnAnOlderCopy(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.question("1", "q1"), twoQuestions)
	r.reply(m.id, "the old words")
	r.reply(m.id, "days")
	old := r.tapEvent(m.id, "Send")
	r.command("status")
	r.tap(r.last().id, "1")
	other := r.last()
	r.tap(other.id, "Start over")
	r.reply(other.id, "the new words")
	r.reply(other.id, "days")
	equal(t, "toast", r.take(old), sayLookAgain)
	equal(t, "answers", len(r.src.given()), 0)
	equal(t, "the old copy", r.msg(m.id).m.Quote, "Which region first?\n→ the new words\n\nWhich days?\n→ days")
	r.tap(m.id, "Send")
	if got := r.src.given(); len(got) != 1 || got[0].a.Picks[0].Own != "the new words" {
		t.Errorf("answers: %+v", got)
	}
}

func TestOneQuestionIsSentAtTheTap(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.question("1", "q1"), Content{Questions: twoQuestions.Questions[:1]})
	equal(t, "line", m.m.Line, "Asks you")
	equal(t, "toast", r.tap(m.id, "2"), saySending)
	if got := r.src.given(); len(got) != 1 || !reflect.DeepEqual(got[0].a, Answer{Picks: []Pick{{Options: []int{1}}}}) {
		t.Fatalf("answers: %+v", got)
	}
}

func TestOneQuestionWithSeveralChoices(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.question("1", "q1"), Content{Questions: twoQuestions.Questions[1:]})
	r.tap(m.id, "1")
	r.src.answer = func(given) (string, error) { return "", &Refusal{Reason: "Not now."} }
	r.tap(m.id, "Send")
	r.src.answer = nil
	equal(t, "buttons after a refusal", labels(r.msg(m.id)), "✓1 2 3 | Send | Open CuliBox")
	r.tap(m.id, "Send")
	if got := r.src.given(); len(got) != 1 || !reflect.DeepEqual(got[0].a, Answer{Picks: []Pick{{Options: []int{0}}}}) {
		t.Fatalf("answers: %+v", got)
	}
}

func TestOwnWordsAreLostWithARestart(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.question("1", "q1"), twoQuestions)
	r.reply(m.id, "the fast one")
	r.s.Stop()
	r.open()
	r.tick()
	<-r.ch.started
	equal(t, "toast", r.tap(m.id, "1"), sayOwnLost)
	equal(t, "line", r.msg(m.id).m.Line, "Asks you, 1 of 2")
	equal(t, "answers", len(r.src.given()), 0)
}

// The prompt has the same name, but it says something else than the message.
func TestTheQuestionSaysSomethingElse(t *testing.T) {
	r := newRig(t, full)
	e := r.question("1", "q1")
	m := r.sent(e, Content{Questions: twoQuestions.Questions[:1]})
	changed := twoQuestions.Questions[0]
	changed.Options = []Option{{"Delete everything", ""}, {"Frankfurt", ""}}
	r.src.put(e, Content{Questions: []Question{changed}})
	r.tap(m.id, "1")
	equal(t, "answers", len(r.src.given()), 0)
	equal(t, "said", r.last().m.Line, sayGone)
}

func TestPermission(t *testing.T) {
	cmd := Content{Command: "make deploy\n\techo done"}
	host := func(t *testing.T) (*rig, *fakeMsg) {
		r := newRig(t, full)
		r.ok(r.s.SetHostOK(chat, true, "web"))
		return r, r.sent(r.permission(true), cmd)
	}
	t.Run("allow once", func(t *testing.T) {
		r, m := host(t)
		equal(t, "text", m.text, "shop · session 1\nAsks to run a command\n```\n"+cmd.Command+"\n```")
		equal(t, "buttons", labels(m), "Deny Allow once | Open CuliBox")
		r.tap(m.id, "Allow once")
		if got := r.src.given(); len(got) != 1 || !reflect.DeepEqual(got[0].a, Answer{Verdict: VerdictAllow, Command: cmd.Command}) {
			t.Fatalf("answers: %+v", got)
		}
	})
	t.Run("deny", func(t *testing.T) {
		r, m := host(t)
		r.tap(m.id, "Deny")
		if got := r.src.given(); len(got) != 1 || !reflect.DeepEqual(got[0].a, Answer{Verdict: VerdictDeny}) {
			t.Fatalf("answers: %+v", got)
		}
	})
	t.Run("text is not an answer", func(t *testing.T) {
		r, m := host(t)
		r.reply(m.id, "yes")
		equal(t, "said", r.last().text, sayNoText)
		equal(t, "answers", len(r.src.given()), 0)
	})
	t.Run("the command changed", func(t *testing.T) {
		r, m := host(t)
		r.src.put(r.permission(true), Content{Command: "rm -r /"})
		equal(t, "toast", r.tap(m.id, "Allow once"), sayGone)
		equal(t, "answers", len(r.src.given()), 0)
	})
	t.Run("the channel shortened the message", func(t *testing.T) {
		r, m := host(t)
		short := "shop · session 1\nAsks to run a command\nmake"
		r.ok(r.s.db.exec(`UPDATE messages SET print = ? WHERE msg_id = ?`, hashOf(short), m.id))
		e := r.tapEvent(m.id, "Allow once")
		e.Shown = short
		equal(t, "toast", r.take(e), sayNotWhole)
		equal(t, "answers", len(r.src.given()), 0)
	})
	for name, c := range map[string]Content{
		"too long":        {Command: strings.Repeat("echo a; ", 600)},
		"unseen letters":  {Command: "echo a\u202e; rm b"},
		"cannot be shown": {Text: "A command."},
	} {
		t.Run("no Allow: "+name, func(t *testing.T) {
			r := newRig(t, full)
			r.ok(r.s.SetHostOK(chat, true, "web"))
			if l := labels(r.sent(r.permission(true), c)); strings.Contains(l, "Allow") || !strings.Contains(l, "Deny") {
				t.Errorf("buttons: %s", l)
			}
		})
	}
	t.Run("a command with a fence in it", func(t *testing.T) {
		r := newRig(t, full)
		r.ok(r.s.SetHostOK(chat, true, "web"))
		m := r.sent(r.permission(true), Content{Command: "cat <<X\n```\nX\nmake"})
		equal(t, "quote", m.m.Quote, "````\ncat <<X\n```\nX\nmake\n````")
		equal(t, "buttons", labels(m), "Deny Allow once | Open CuliBox")
	})
	t.Run("no Allow in a box", func(t *testing.T) {
		r := newRig(t, full)
		equal(t, "buttons", labels(r.sent(r.permission(false), cmd)), "Deny | Open CuliBox")
	})
}

// A button counts only on the message it is for: one that somebody with the
// token put under a list answers nothing.
func TestButtonsOnAnotherMessage(t *testing.T) {
	r := newRig(t, full)
	r.finished("1", "p1", "Done.")
	q := r.question("2", "q1")
	r.src.put(q, Content{Questions: twoQuestions.Questions[:1]})
	r.leave() // a summary of two
	summary := r.last()
	r.tap(summary.id, "2")
	question := r.last()
	pick := r.tapEvent(question.id, "1")
	r.say("hello")
	for _, on := range []*fakeMsg{summary, r.last()} {
		e := pick
		e.ID, e.Shown = on.id, on.text
		equal(t, "toast", r.take(e), sayChanged)
	}
	equal(t, "answers", len(r.src.given()), 0)
}

func TestForWhichOne(t *testing.T) {
	r := newRig(t, full)
	r.say("hello")
	equal(t, "nothing open", r.last().text, sayNoneWait)
	first := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	r.finished("2", "p2", "Also done.")
	r.clock.add(time.Minute)
	r.tick()
	r.say("go on")
	list := r.last()
	equal(t, "list", list.text, sayWhich+"\n1 shop · session 2\n2 shop · session 1")
	r.tap(list.id, "2")
	if got := r.src.given(); len(got) != 1 || !reflect.DeepEqual(got[0], given{"1", "p1", Answer{Text: "go on"}}) {
		t.Fatalf("answers: %+v", got)
	}
	equal(t, "second tap", r.tap(list.id, "1"), sayWriteAgain) // the text was used
	r.say("later")
	r.clock.add(11 * time.Minute)
	equal(t, "too late", r.tap(r.last().id, "1"), sayWriteAgain)
	equal(t, "answers", len(r.src.given()), 1)
	_ = first
}

// An item the person knows only by name cannot be answered: he has not read it.
func TestNameOnlyIsNotRead(t *testing.T) {
	r := newRig(t, full)
	r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelName}, "web"))
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelAnswer}, "web"))
	r.reply(m.id, "go on")
	equal(t, "said", r.last().text, sayNotRead)
	r.say("go on")
	equal(t, "said", r.tap(r.last().id, "1"), sayNotRead)
	equal(t, "answers", len(r.src.given()), 0)
	r.command("status")
	r.tap(r.last().id, "1")
	r.reply(r.last().id, "go on")
	equal(t, "answers", len(r.src.given()), 1)
}

// A reply to one of CuliBox's own sentences is text like any other.
func TestReplyToASentence(t *testing.T) {
	r := newRig(t, full)
	r.reply(r.last().id, "hello") // "Connected to CuliBox."
	equal(t, "to a greeting", r.last().text, sayNoneWait)
	for _, kind := range []string{"text", "tap"} {
		if kind == "text" {
			r.reply(r.sent(r.finished("1", "p1", ""), Content{Text: "Done."}).id, "go on")
		} else {
			// Its result is an edited "Sending…".
			r.tap(r.sent(r.question("1", "q1"), Content{Questions: twoQuestions.Questions[:1]}).id, "1")
		}
		result := r.last()
		if !strings.HasPrefix(result.text, "✓") {
			t.Fatalf("no result: %q", result.text)
		}
		r.finished("2", "after "+kind, "Also done.")
		r.clock.add(time.Minute)
		r.tick()
		r.reply(result.id, "and this")
		equal(t, kind, r.last().m.Title, sayWhich)
	}
}

func TestOnlyText(t *testing.T) {
	r := newRig(t, full)
	r.say("")
	equal(t, "said", r.last().text, sayTextOnly)
	n := r.ch.count()
	r.take(Event{Kind: EventText, From: Person{ID: "78"}, Private: true})
	equal(t, "to a stranger", r.ch.count(), n)
}

func TestCommands(t *testing.T) {
	r := newRig(t, full)
	r.command("dance")
	equal(t, "unknown", r.last().text, sayCommands)
	r.command("help")
	equal(t, "help", r.last().text, sayHelp)
	equal(t, "lines", len(r.last().m.Foot), 1)
	r.command("status")
	equal(t, "nothing", r.last().text, sayNoSession)
	r.finished("1", "p1", "Done.")
	r.clock.add(12 * time.Minute)
	r.src.put(Entry{Ref: "2", Kind: KindWorking, Project: "shop", Title: "session 2", Since: r.clock.now()}, Content{Text: "Reading the code."})
	r.src.put(Entry{Ref: "3", Prompt: "p3", Kind: KindFinished, Project: "blog", Title: "private"}, Content{Text: "x"})
	r.command("status")
	list := r.last()
	equal(t, "list", list.text, "Your sessions\n1 shop · session 1 · waits, 12 min\n2 shop · session 2 · working")
	r.tap(list.id, "2")
	equal(t, "working", r.last().text, "shop · session 2\nWorking\nReading the code.")
	r.tap(list.id, "1")
	r.reply(r.last().id, "go on")
	equal(t, "answers", len(r.src.given()), 1)

	r.command("pause")
	equal(t, "paused", r.last().text, sayPausedNow)
	equal(t, "rows", strings.Join(r.audited(AuditPaused), ";"), AuditPaused+" madeup:77")
	equal(t, "state", r.s.View().Channels[0].State, StatePaused)
	r.command("status")
	equal(t, "after it", r.last().text, sayPaused)
}

func TestShowAll(t *testing.T) {
	r := newRig(t, full)
	text := strings.Repeat("a line of twenty-one\n", 300) + "```go\n" + strings.Repeat("x := 1\n", 200) + "```\nThe end."
	m := r.sent(r.finished("1", "p1", ""), Content{Text: text})
	if !strings.Contains(m.text, "characters left out …") || !strings.HasSuffix(m.m.Quote, "The end.") || units(m.text) > 4096 {
		t.Fatalf("not cut well: %d %s", units(m.text), m.text)
	}
	n := r.ch.count()
	r.tap(m.id, "Show all")
	equal(t, "parts", r.ch.count()-n, 3)
	r.reply(r.last().id, "go on") // a part can be answered
	equal(t, "answers", len(r.src.given()), 1)
	r.finished("1", "p2", "Next.")
	equal(t, "moved on", r.tapMore(m), sayMoved)
}

// tapMore taps a button the message does not have any more.
func (r *rig) tapMore(m *fakeMsg) string {
	return r.take(Event{Kind: EventTap, From: me, Private: true, ID: m.id, Shown: m.text, HasText: true, Data: opMore + ":" + m.m.Buttons[0][0].Data[2:]})
}

// What the agent says and what the person writes is in no file.
func TestNoTextInTheDatabase(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.question("1", "q1"), Content{Text: "PINEAPPLE", Questions: []Question{
		{Text: "PINEAPPLE?", Options: []Option{{"PINEAPPLE", "PINEAPPLE"}, {"b", "c"}}}, twoQuestions.Questions[1]}})
	r.reply(m.id, "PINEAPPLE")
	r.say("PINEAPPLE")
	r.finished("2", "p2", "PINEAPPLE")
	r.clock.add(time.Minute)
	r.tick()
	r.reply(r.last().id, "PINEAPPLE")
	equal(t, "answers", len(r.src.given()), 1)
	read := 0
	for _, f := range []string{r.d.Path, r.d.Path + "-wal"} {
		b, err := os.ReadFile(f)
		r.ok(err)
		read += len(b)
		if strings.Contains(string(b), "PINEAPPLE") {
			t.Errorf("%s holds a word of a message", f)
		}
		if strings.Contains(string(b), strings.Repeat("A", 35)) {
			t.Errorf("%s holds the token", f)
		}
	}
	if read < 4096 {
		t.Fatal("the files are empty")
	}
	rows := strings.Join(slices.Concat(r.rows, r.logs), "\n")
	if strings.Contains(rows, "PINEAPPLE") {
		t.Error("an audit row or a log line holds a word of a message")
	}
}

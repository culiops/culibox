package channel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
)

func TestPairing(t *testing.T) {
	r := newRig(t, full)
	_, err := r.s.Pair(chat, "web")
	equal(t, "paired already", err, ErrConnected)
	r.ok(r.s.Disconnect(chat, "web"))
	r.s.jobs.Wait()
	equal(t, "goodbye", r.last().text, sayBye)
	equal(t, "state", r.s.View().Channels[0].State, StateOff)
	if _, err := r.d.Secrets.Get(SecretID(chat)); err == nil {
		t.Error("the token is still in the store")
	}
	r.ok(r.s.Connect(t.Context(), chat, "  "+token()+"\n", "web"))
	<-r.ch.started

	n := r.ch.count()
	open := func(p PairCode, from Person, private bool) {
		r.take(Event{Kind: EventPair, From: from, Private: private, Text: codeOf(p)})
	}
	p, err := r.s.Pair(chat, "web")
	r.ok(err)
	equal(t, "length", len(codeOf(p)), 32)
	open(PairCode{Link: "?start=wrong"}, me, true)
	open(PairCode{Link: "?start="}, me, true)
	open(p, me, false)
	r.clock.add(10 * time.Minute)
	open(p, me, true)
	equal(t, "wrong, empty, in a group, too late", r.ch.count(), n)
	equal(t, "state", r.s.View().Channels[0].State, StateUnpaired)

	old := p
	p, err = r.s.Pair(chat, "web")
	r.ok(err)
	open(old, me, true)
	equal(t, "an older code", r.ch.count(), n)
	open(p, me, true)
	equal(t, "paired", r.last().text, sayConnected)
	n = r.ch.count()
	open(p, Person{ID: "78", Name: "Other", Chat: "78"}, true)
	equal(t, "used twice", r.ch.count(), n)
	equal(t, "person", r.s.View().Channels[0].Person.Name, "Person")
	equal(t, "levels are forgotten", len(r.s.View().Channels[0].Levels), 0)
}

func TestConnectErrors(t *testing.T) {
	r := newRig(t, full)
	ctx := t.Context()
	equal(t, "twice", r.s.Connect(ctx, chat, token(), "web"), ErrConnected)
	equal(t, "unknown", r.s.Connect(ctx, "other", token(), "web"), ErrNoChannel)
	r.ok(r.s.Disconnect(chat, "web"))
	equal(t, "not connected", r.s.Test(ctx, chat), ErrNotConnected)
	equal(t, "space", r.s.Connect(ctx, chat, "a b", "web"), ErrBadToken)
	equal(t, "empty", r.s.Connect(ctx, chat, " ", "web"), ErrBadToken)
	equal(t, "long", r.s.Connect(ctx, chat, strings.Repeat("a", 257), "web"), ErrBadToken)
	r.set(func() { r.store = StoreState{} })
	equal(t, "no store", r.s.Connect(ctx, chat, token(), "web"), ErrNoStore)
	r.set(func() { r.store = StoreState{Ready: true, Locked: true} })
	equal(t, "locked", r.s.Connect(ctx, chat, token(), "web"), ErrStoreLocked)
	r.set(func() { r.store = StoreState{Ready: true} })
	r.ch.openIt = func() error { return errors.New("Get https://chat.example/bot" + token() + "/me: refused") }
	if err := r.s.Connect(ctx, chat, token(), "web"); err == nil || strings.Contains(err.Error(), token()) {
		t.Errorf("error: %v", err)
	}
	r.ch.openIt = nil
	r.set(func() { r.noAudit = AuditConnected })
	if r.s.Connect(ctx, chat, token(), "web") == nil {
		t.Error("connected without an audit row")
	}
	if _, err := r.d.Secrets.Get(SecretID(chat)); err == nil {
		t.Error("the token is in the store")
	}
}

func TestResumeDropsTheQueue(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	r.ok(r.s.Pause(chat, "web"))
	r.finished("2", "p2", "While paused.")
	r.clock.add(time.Minute)
	n, drops := r.ch.count(), r.ch.drops
	r.tick()
	equal(t, "nothing goes out", r.ch.count(), n)
	// The first try to clear the queue fails: nobody is heard before it works.
	r.ch.noDrop = errors.New("dial")
	r.ok(r.s.Resume(chat, "web"))
	<-r.ch.started
	r.s.jobs.Wait()
	equal(t, "drops", r.ch.drops, drops+1)
	equal(t, "runs", len(r.ch.started), 0)
	equal(t, "said", r.last().text, sayDropped)
	r.reply(m.id, "go on")
	equal(t, "answers", len(r.src.given()), 1)
	equal(t, "rows", strings.Join(r.audited("channel_resumed"), ";"), AuditResumed+" web")
}

func TestTheStoreCloses(t *testing.T) {
	for name, tc := range map[string]struct {
		until time.Duration // from the start; 0: it stays open
		at    time.Duration // when it is seen closed
		drop  bool
	}{
		"by its time":           {until: 10 * time.Minute, at: 10 * time.Minute},
		"a moment early":        {until: 10 * time.Minute, at: 10*time.Minute - 4*time.Second},
		"by hand":               {until: 10 * time.Minute, at: 5 * time.Minute, drop: true},
		"by hand, without time": {at: 5 * time.Minute, drop: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, full)
			m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
			open := StoreState{Ready: true, Locks: true}
			if tc.until > 0 {
				open.Until = r.clock.now().Add(tc.until)
			}
			r.set(func() { r.store = open })
			r.tick()
			r.clock.add(tc.at)
			r.set(func() { r.store = StoreState{Ready: true, Locked: true, Locks: true} })
			drops := r.ch.drops
			// The first thing that happens is an answer: it counts only when
			// nobody locked the store.
			r.reply(m.id, "go on")
			equal(t, "answers", len(r.src.given()), map[bool]int{true: 0, false: 1}[tc.drop])
			equal(t, "state", r.s.View().Channels[0].State, map[bool]string{true: StateStore, false: StateOn}[tc.drop])
			if !tc.drop || t.Failed() {
				return // without a new connection there is nothing to wait for
			}
			_, err := r.s.Pair(chat, "web")
			if !errors.Is(err, ErrConnected) {
				t.Error(err)
			}
			r.set(func() { r.store = open })
			r.tick()
			<-r.ch.started
			r.s.jobs.Wait()
			equal(t, "drops", r.ch.drops, drops+1)
			equal(t, "said", r.last().text, sayDropped)
			r.reply(m.id, "go on")
			equal(t, "answers", len(r.src.given()), 1)
		})
	}
}

func TestAStartWithALockedStore(t *testing.T) {
	r := newRig(t, full)
	r.s.Stop()
	drops := r.ch.drops
	r.set(func() { r.store = StoreState{Ready: true, Locked: true, Locks: true} })
	r.open()
	r.tick()
	equal(t, "state", r.s.View().Channels[0].State, StateStore)
	r.set(func() { r.store = StoreState{Ready: true, Locks: true} })
	// The service is not there yet: the bot opens at the third try.
	r.ch.openIt = func() error {
		if r.ch.opened < 4 {
			return errors.New("dial")
		}
		return nil
	}
	r.tick()
	<-r.ch.started
	r.s.jobs.Wait()
	equal(t, "drops", r.ch.drops, drops+1)
	equal(t, "trouble", r.s.View().Channels[0].Trouble, "")
	equal(t, "state", r.s.View().Channels[0].State, StateOn)
}

func TestNoAnswerFromTheServiceYet(t *testing.T) {
	r := newRig(t, full)
	r.s.Stop()
	r.open()
	hold := make(chan struct{})
	defer close(hold)
	d := r.s.d.Drivers[0]
	d.Open = func(ctx context.Context, _ string, _ Cursor) (Channel, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	r.s.d.Drivers = []Driver{d}
	r.s.tick()
	if err := r.s.Test(t.Context(), chat); !errors.Is(err, ErrUnreachable) {
		t.Errorf("Test: %v", err)
	}
	r.ok(r.s.db.pair(chat, Person{}, time.Time{}))
	if _, err := r.s.Pair(chat, "web"); !errors.Is(err, ErrUnreachable) {
		t.Errorf("Pair: %v", err)
	}
}

func TestATokenThatIsRefusedLater(t *testing.T) {
	r := newRig(t, full)
	r.ch.in.Trouble(ErrTaken)
	equal(t, "taken", r.s.View().Channels[0].Trouble, troubleTaken)
	r.ch.in.Trouble(ErrToken)
	equal(t, "refused", r.s.View().Channels[0].Trouble, troubleToken)
	n := r.ch.count()
	r.finished("1", "p1", "Done.")
	r.leave()
	equal(t, "messages", r.ch.count(), n)
}

func TestStrangersAreCounted(t *testing.T) {
	r := newRig(t, full)
	n := r.ch.count()
	for range 5 {
		equal(t, "toast", r.take(Event{Kind: EventTap, From: Person{ID: "78"}, Private: true, Data: "s:x"}), "")
		r.take(Event{Kind: EventCommand, From: Person{ID: "78"}, Private: true, Text: "status"})
	}
	equal(t, "messages", r.ch.count(), n)
	r.clock.add(time.Hour)
	r.s.Touch()
	r.tick()
	equal(t, "rows", strings.Join(r.audited(AuditStrangers), ";"), AuditStrangers+" madeup 1;"+AuditStrangers+" madeup 9")
}

func TestSettings(t *testing.T) {
	r := newRig(t, full)
	equal(t, "level", r.s.SetLevels(chat, map[string]Level{"shop": "all"}, "web"), ErrBadLevel)
	equal(t, "project", r.s.SetLevels(chat, map[string]Level{"nope": LevelRead}, "web"), ErrBadProject)
	equal(t, "away", r.s.SetAway(0), ErrBadAway)
	equal(t, "away", r.s.SetAway(241), ErrBadAway)
	r.ok(r.s.SetAway(30))
	r.set(func() { r.noAudit = AuditHost })
	if r.s.SetHostOK(chat, true, "web") == nil || r.s.View().Channels[0].HostOK {
		t.Error("Host was confirmed without an audit row")
	}
	for in, want := range map[string]string{
		"https://box.example:8443/a?b#c": "https://box.example:8443", " http://box.example ": "http://box.example", "": "",
	} {
		got, err := cleanAddress(in)
		r.ok(err)
		equal(t, in, got, want)
	}
	for _, in := range []string{"box.example", "ftp://box.example", "https://", "https://me@box.example", "javascript:alert(1)", "https://" + strings.Repeat("a", 200)} {
		if _, err := cleanAddress(in); !errors.Is(err, ErrBadAddress) {
			t.Errorf("%q: %v", in, err)
		}
	}
	r.s.Stop()
	r.s.Stop() // safe twice
	r.open()
	v := r.s.View()
	equal(t, "away minutes", v.AwayMinutes, 30)
	equal(t, "level", v.Channels[0].Levels["shop"], LevelAnswer)
	equal(t, "rows", strings.Join(r.audited(AuditLevel), ";"), AuditLevel+" web shop answer")
}

// Two projects in one box: the page names the one whose level counts, and it is
// the level the engine uses.
func TestLowered(t *testing.T) {
	r := newRig(t, full)
	lowered := func() map[string]string { return r.s.View().Channels[0].Lowered }
	in := func(ref, project, group string) {
		e := r.finished(ref, "p"+ref, "Done.")
		e.Project, e.Group = project, group
		r.src.put(e, Content{Text: "Done."})
	}
	in("1", "shop", "box")
	in("2", "blog", "other")
	equal(t, "apart", len(lowered()), 0)
	in("2", "blog", "box")
	r.ok(r.s.SetLevels(chat, map[string]Level{"blog": LevelRead}, "web"))
	equal(t, "together", fmt.Sprint(lowered()), "map[shop:blog]")
	in("3", "shop", "") // a session of its own does not hide it
	equal(t, "together", fmt.Sprint(lowered()), "map[shop:blog]")
	r.ok(r.s.SetLevels(chat, map[string]Level{"blog": LevelAnswer}, "web"))
	equal(t, "the same level", len(lowered()), 0)
	r.ok(r.s.Disconnect(chat, "web"))
	if lowered() == nil {
		t.Error("nil")
	}
}

// A deleted project: its rights end at once, and a new one of the same name has
// none. Forget is called under the lock that Projects takes, so it waits for
// nothing.
func TestForgetAProject(t *testing.T) {
	r := newRig(t, full)
	r.ok(r.s.SetSwitch(chat, "shop", "bills", true, "web"))
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})

	r.s.mu.Lock() // the service is busy, and may be waiting for Projects
	r.mu.Lock()
	r.s.Forget("shop") // hangs here if it waits for either
	r.mu.Unlock()
	rt, err := r.s.rights(channelRow{name: chat})
	r.ok(err)
	equal(t, "at once", rt.project(r.s.snap(), "shop"), LevelOff)
	r.s.mu.Unlock()

	r.reply(m.id, "go on")
	equal(t, "answers", len(r.src.given()), 0)
	v := r.s.View().Channels[0]
	equal(t, "levels and switches", len(v.Levels)+len(v.Switches), 0)

	// Its name is used again right away, and Off is not its fate for ever.
	r.s.Forget("shop")
	r.ok(r.s.SetLevels(chat, map[string]Level{"shop": LevelRead}, "web"))
	r.tick()
	r.tick()
	v = r.s.View().Channels[0]
	equal(t, "the new one", v.Levels["shop"], LevelRead)
	equal(t, "its switches", len(v.Switches), 0)

	// Forgotten right before a stop: also after the next start.
	r.s.mu.Lock()
	r.s.Forget("shop")
	r.s.closed = true // as Stop does first
	r.s.mu.Unlock()
	r.s.Stop()
	r.open()
	equal(t, "after a restart", len(r.s.View().Channels[0].Levels), 0)
	r.set(func() { r.projects = nil }) // an empty list cleans up nothing
	r.ok(r.s.db.setLevels(chat, map[string]Level{"blog": LevelRead}, r.clock.now()))
	r.tick()
	have, err := r.s.db.levels(chat)
	r.ok(err)
	equal(t, "kept", have["blog"], LevelRead)
}

// A service may start its numbers again, so the place can go down.
func TestCursor(t *testing.T) {
	r := newRig(t, full)
	c := cursor{r.s.db, chat}
	for _, n := range []int64{900, 3} {
		r.ok(c.SetCursor(n))
		got, err := c.Cursor()
		r.ok(err)
		equal(t, "cursor", got, n)
	}
}

func TestStats(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.finished("1", "p1", ""), Content{Text: "Done."})
	r.reply(m.id, "go on")
	r.reply(m.id, "go on")
	equal(t, "stats", r.s.View().Channels[0].Stats, Stats{Sent: 1, Answered: 1, Refused: 1})
	r.clock.add(29 * 24 * time.Hour)
	equal(t, "stats later", r.s.View().Channels[0].Stats, Stats{})
}

func TestStartAndStop(t *testing.T) {
	r := newRig(t, full)
	r.s.Stop()
	r.open()
	r.s.sleep = sleepReal
	ctx, cancel := context.WithCancel(t.Context())
	r.s.Start(ctx)
	<-r.ch.started
	cancel()
	r.s.runs.Wait()
}

// CuliBox stops while an answer is delivered: the chat does not say "Sending…"
// for ever.
func TestStopDuringADelivery(t *testing.T) {
	r := newRig(t, full)
	m := r.sent(r.question("1", "q1"), Content{Questions: twoQuestions.Questions[:1]})
	at := make(chan struct{})
	ctx := r.s.ctx
	r.src.mu.Lock()
	r.src.answer = func(given) (string, error) {
		for r.last().m.Line != saySending {
			time.Sleep(time.Millisecond)
		}
		close(at)
		<-ctx.Done()
		return "", &Refusal{Reason: "CuliBox stopped.", Touched: true}
	}
	r.src.mu.Unlock()
	r.ch.in.Take(t.Context(), r.tapEvent(m.id, "1"))
	<-at
	r.s.Stop()
	equal(t, "the last word", r.last().text, "CuliBox stopped.")
}

func TestTheFile(t *testing.T) {
	r := newRig(t, full)
	for _, f := range []string{r.d.Path, r.d.Path + "-wal"} {
		fi, err := os.Stat(f)
		r.ok(err)
		equal(t, f, fi.Mode().Perm(), 0o600)
	}
	r.s.Stop()
	db, err := sql.Open("sqlite", r.d.Path)
	r.ok(err)
	_, err = db.Exec(`PRAGMA user_version = 2`)
	r.ok(err)
	r.ok(db.Close())
	if _, err := New(r.d); !errors.Is(err, datacompat.ErrNewer) {
		t.Errorf("a newer file: %v", err)
	}
}

package channel

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	seenWithin = 15 // seconds the agent has to show that it got an answer
	heldFor    = 10 * time.Minute
	heldMax    = 20
	listsMax   = 5
	whichMax   = 8
	toastMax   = 190
)

// no is an answer that is refused: why for the audit log, say for the person.
// An empty say is silence.
type no struct{ why, say string }

func (n *no) Error() string { return n.why }

// asked is what an answer is for, after the checks.
type asked struct {
	r    channelRow
	msg  message // the message that shows what is answered
	item item
	e    seen
}

type heldText struct {
	text, own string // own is the person's message, to reply to
	at        time.Time
}

// statusList is what the numbers of one /status message stand for.
type statusList struct {
	id   string
	refs []seen
}

// Take is one thing a person did. It decides at once; what takes time is done
// beside it.
func (c *conn) Take(_ context.Context, e Event) string {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.conns[c.drv.Name] != c {
		return ""
	}
	if s.lookAtStore(); s.conns[c.drv.Name] != c {
		return "" // locked by hand a moment ago
	}
	switch e.Kind {
	case EventPair:
		if !s.paired(c, e.From) {
			s.takePair(c, e)
			return ""
		}
		e.Kind, e.Text = EventCommand, "start" // the person opened a link again
	case EventTap:
		return s.takeTap(c, e)
	case EventReply:
		return s.takeReply(c, e)
	}
	r, n := s.gate(c, e)
	switch {
	case n != nil:
		return s.refuse(c, e, n, "")
	case e.Kind == EventCommand:
		s.takeCommand(c, r, e)
	case e.Kind == EventText:
		s.takeText(c, r, e)
	}
	return ""
}

// --- the checks ---

// gate is the first two checks: is anybody heard, and who is it.
func (s *Service) gate(c *conn, e Event) (channelRow, *no) {
	r, ok, err := s.db.channel(c.drv.Name)
	if err != nil {
		s.report("read the channel", err)
		return r, &no{why: "failed"}
	}
	known := e.Private && r.person.ID != "" && e.From.ID == r.person.ID
	// 1. The channel is connected and not paused, and its queue from before a
	// pause or a lock is cleared.
	if !ok || r.paused || r.drop {
		if !known {
			return r, &no{why: "stranger"}
		}
		return r, &no{"paused", sayPaused}
	}
	// 2. The sender is the paired person, in a private chat.
	if !known {
		return r, &no{why: "stranger"}
	}
	return r, nil
}

// check says whether an answer may reach what it is for: steps 1 to 5. id is the
// item a button names, "" for a reply. fromList: it is a button of "For which
// one?". can picks the capability the answer needs.
func (s *Service) check(c *conn, e Event, id string, fromList bool, can func(Can) bool) (asked, *no) {
	// 1 and 2.
	r, n := s.gate(c, e)
	if n != nil {
		return asked{}, n
	}
	a := asked{r: r}
	// 3. It belongs to a message CuliBox sent, the text of that message is still
	// what CuliBox sent, and its item is open.
	msg, ok, err := s.db.message(r.name, e.ID, "")
	if err != nil || !ok || !e.HasText || hashOf(e.Shown) != msg.print {
		return a, &no{"changed", sayChanged}
	}
	switch {
	case fromList && msg.kind == msgWhich:
		// The person picked from a list; the answer is for the message that
		// shows the item itself.
		if msg, ok, err = s.db.shown(r.name, id); err != nil || !ok {
			return a, &no{"not_read", sayNotRead}
		}
	case fromList || msg.kind != msgItem || id != "" && id != msg.item:
		return a, &no{"changed", sayChanged}
	case msg.content == "":
		return a, &no{"not_read", sayNotRead}
	}
	a.msg = msg
	if a.item, ok, err = s.db.item(msg.item); err != nil || !ok || a.item.state != itemOpen {
		return a, &no{"closed", sayGone}
	}
	sn := s.snap()
	e5, waits := sn.waiting(a.item.source, a.item.ref, a.item.prompt)
	if !waits {
		e5 = seen{Entry: Entry{Ref: a.item.ref, Project: a.item.project}, src: s.source(a.item.source)}
	}
	a.e = e5
	// 4. The level is still Read and answer.
	rt, err := s.rights(r)
	if err != nil {
		return a, &no{"level", sayAnswersOff}
	}
	if n := rt.mayAnswer(sn, a.e); n != nil {
		return a, n
	}
	// 5. The source says the same prompt still waits, and takes such an answer.
	if !waits {
		return a, &no{"gone", sayGone}
	}
	if !can(a.e.Can) {
		return a, &no{"cannot", sayGone}
	}
	return a, nil
}

// mayAnswer is step 4: Read and answer, and for Host its confirmation.
func (rt rights) mayAnswer(sn snapshot, e seen) *no {
	if l, _ := rt.shared(sn, e); !l.AtLeast(LevelAnswer) {
		return &no{"level", sayAnswersOff}
	}
	if !rt.of(sn, e).AtLeast(LevelAnswer) {
		return &no{"host", sayHostOff}
	}
	return nil
}

// still asks again, right before an answer is delivered, what may have changed
// while it waited for its turn. s.mu is held.
func (s *Service) still(c *conn, a asked) *no {
	s.lookAtStore()
	r, ok, err := s.db.channel(c.drv.Name)
	if err != nil || !ok || r.paused || r.drop || s.conns[c.drv.Name] != c || r.person.ID != a.r.person.ID {
		return &no{"paused", sayPaused}
	}
	sn := s.snap()
	e, waits := sn.waiting(a.item.source, a.item.ref, a.item.prompt)
	if !waits {
		return &no{"gone", sayGone}
	}
	rt, err := s.rights(r)
	if err != nil {
		return &no{"level", sayAnswersOff}
	}
	return rt.mayAnswer(sn, e)
}

// finish is steps 6 and 7: the item is marked first, in one step of the
// database, then the answer goes to the source.
func (s *Service) finish(c *conn, e Event, a asked, ans Answer, how string) string {
	now := s.d.Now()
	mine, err := s.db.move(a.item.id, itemOpen, itemAnswered, now)
	if err != nil || !mine {
		return s.refuse(c, e, &no{"closed", sayGone}, a.item.ref)
	}
	if err := s.audit(AuditAnswered, a.r.name, a.r.actor(), string(a.item.kind)+" "+a.item.ref+" "+how); err != nil {
		s.reopen(a)
		return s.refuse(c, e, &no{"no_record", sayNoRecord}, a.item.ref)
	}
	turn := s.refs[a.e.key()]
	if turn == nil {
		turn = &sync.Mutex{}
		s.refs[a.e.key()] = turn
	}
	s.dressAll()
	s.bg(func(ctx context.Context) { s.deliver(ctx, c, e, a, ans, turn) })
	if e.Kind == EventTap {
		return saySending
	}
	return ""
}

func (s *Service) reopen(a asked) {
	_, err := s.db.move(a.item.id, itemAnswered, itemOpen, s.d.Now())
	s.report("open an item again", err)
}

func (r channelRow) actor() string { return r.name + ":" + r.person.ID }

// deliver gives an answer to its source and says in the chat what became of it.
func (s *Service) deliver(ctx context.Context, c *conn, e Event, a asked, ans Answer, turn *sync.Mutex) {
	reply := cmp.Or(e.OwnID, e.ID)
	// "Sending…" goes out beside the answer: a slow chat must not hold it up.
	sending := make(chan string, 1)
	if a.item.kind == KindQuestion && c.ch.Caps().Edit {
		go func() {
			sent, _ := c.sentence(ctx, a.r, Message{Line: saySending, ReplyTo: reply})
			sending <- sent.ID
		}()
	} else {
		sending <- ""
	}
	say, n, opened := s.hand(ctx, c, a, ans, turn)
	progress := <-sending
	s.mu.Lock()
	if n != nil {
		// The answer has its row already; without this one the log would say
		// that it was delivered.
		_ = s.audit(AuditRefused, a.r.name, a.r.actor(), n.why+" "+a.item.ref)
		s.tally(a.r.name, "refused")
	} else {
		s.tally(a.r.name, "answered")
	}
	if !opened {
		delete(s.own, a.item.id)
	}
	s.dressAll()
	m := Message{Line: say, ReplyTo: reply}
	if !strings.HasPrefix(say, "✓") {
		m.Buttons = c.open(a.r.address, a.e.Path)
	}
	s.mu.Unlock()
	ctx, cancel := outlive(ctx, 3*time.Second)
	defer cancel()
	if progress != "" {
		if _, err := c.edit(ctx, a.r, progress, m, may{paused: true}); err == nil {
			return
		}
	}
	_, _ = c.sentence(ctx, a.r, m)
}

// outlive is ctx, but it goes on for d after ctx ends: when CuliBox stops, the
// last word about an answer still leaves.
func outlive(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	out, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(d, cancel) })
	return out, func() { stop(); cancel() }
}

// hand is step 7, then a look whether the agent got it. It returns the sentence
// for the person, why it was not delivered if so, and whether the item is open
// again because nothing was touched.
func (s *Service) hand(ctx context.Context, c *conn, a asked, ans Answer, turn *sync.Mutex) (say string, n *no, opened bool) {
	receipt, n, opened := s.give(ctx, c, a, ans, turn)
	if n != nil {
		return n.say, n, opened
	}
	for i := 0; !a.e.src.Arrived(a.item.ref, a.item.prompt, receipt); i++ {
		if i == seenWithin || !s.sleep(ctx, time.Second) {
			return sayNotSeen, nil, false
		}
	}
	return "✓ Sent to " + a.e.name(), nil, false
}

// give delivers one answer, one at a time for each ref. n is nil when the source
// took it.
func (s *Service) give(ctx context.Context, c *conn, a asked, ans Answer, turn *sync.Mutex) (receipt string, n *no, opened bool) {
	turn.Lock()
	defer turn.Unlock()
	undo := func(n *no) (string, *no, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.reopen(a)
		return "", n, true
	}
	s.mu.Lock()
	n = s.still(c, a)
	heard := c.heard()
	s.mu.Unlock()
	if n != nil {
		return undo(n)
	}
	// A source may wait most of a minute before it types. A pause or a right that
	// is taken away in that time ends the delivery, and is the cause ctx keeps.
	ctx, stop := context.WithCancelCause(ctx)
	defer context.AfterFunc(heard, func() {
		if s.ctx.Err() == nil { // else CuliBox stops, and nobody paused it
			stop(&no{"paused", sayPaused})
		}
	})()
	watched := make(chan struct{})
	go func() { defer close(watched); s.watch(ctx, a, stop) }()
	defer func() { stop(nil); <-watched }()
	src, ref, prompt := a.e.src, a.item.ref, a.item.prompt
	if a.item.kind != KindFinished {
		// What waits must say exactly what the answered message said.
		now, err := src.Read(ref, prompt)
		if err != nil || contentHash(now) != a.msg.content {
			return undo(&no{"changed", sayGone})
		}
		if ans.Verdict == VerdictAllow {
			ans.Command = now.Command
		}
	}
	receipt, err := src.Answer(ctx, ref, prompt, ans)
	var refusal *Refusal
	touched := true
	switch {
	case err == nil:
		return receipt, nil, false
	case errors.Is(err, ErrGone):
		return undo(&no{"gone", sayGone})
	case !errors.As(err, &refusal):
		s.d.Logf("channels: an answer for %s was not delivered (%T)", a.e.key(), err)
		n = &no{"source_failed", sayNotSeen}
	case refusal.Touched:
		n = &no{"source_touched", refusal.Reason}
	default:
		n, touched = &no{"source", refusal.Reason}, false
	}
	var stopped *no
	if errors.As(context.Cause(ctx), &stopped) {
		say := stopped.say
		if touched {
			say += " " + n.say // what is left in the session
		}
		n = &no{stopped.why, say}
	}
	if touched {
		return "", n, false
	}
	return undo(n)
}

// watch stops a delivery when the level or the Host confirmation it needs is
// taken away. It looks only at the rights: the prompt goes away by itself when
// the answer is typed. It returns when ctx ends.
func (s *Service) watch(ctx context.Context, a asked, stop context.CancelCauseFunc) {
	t := time.NewTicker(s.watchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if n := s.lostRight(a); n != nil {
			stop(n)
			return
		}
	}
}

func (s *Service) lostRight(a asked) *no {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok, err := s.db.channel(a.r.name)
	if err == nil && !ok {
		return nil // disconnected, which ends the delivery itself
	}
	rt, err2 := s.rights(r)
	if err != nil || err2 != nil {
		return &no{"level", sayAnswersOff}
	}
	return rt.mayAnswer(s.snap(), a.e)
}

// refuse says no: beside the tap, or as a reply to the person's message.
func (s *Service) refuse(c *conn, e Event, n *no, ref string) (toast string) {
	if n.why == "stranger" {
		c.stranger++
		s.countStrangers(s.d.Now())
		return ""
	}
	if n.say == "" {
		return ""
	}
	r, ok, err := s.db.channel(c.drv.Name)
	if err != nil || !ok {
		return ""
	}
	_ = s.audit(AuditRefused, r.name, r.actor(), strings.TrimSpace(n.why+" "+ref))
	s.tally(r.name, "refused")
	return s.tell(c, r, e, n.say)
}

// tell answers one thing the person did with a sentence.
func (s *Service) tell(c *conn, r channelRow, e Event, say string) (toast string) {
	if e.Kind == EventTap && units(say) <= toastMax {
		return say
	}
	line, more, _ := strings.Cut(say, "\n")
	m := Message{Line: line}
	if more != "" {
		m.Foot = strings.Split(more, "\n")
	}
	if strings.Contains(say, sayOpen) {
		m.Buttons = c.open(r.address, "/")
	}
	c.say(r, cmp.Or(e.OwnID, e.ID), m)
	return ""
}

// countStrangers writes at most one audit row an hour about people who are not
// the paired one.
func (s *Service) countStrangers(now time.Time) {
	for _, c := range s.conns {
		if c.stranger > 0 && (c.strangAt.IsZero() || now.Sub(c.strangAt) >= time.Hour) {
			if s.audit(AuditStrangers, c.drv.Name, c.drv.Name, strconv.Itoa(c.stranger)) == nil {
				c.stranger = 0
			}
			c.strangAt = now
		}
	}
}

// --- pairing ---

func (s *Service) paired(c *conn, p Person) bool {
	r, ok, err := s.db.channel(c.drv.Name)
	return err == nil && ok && p.ID != "" && p.ID == r.person.ID
}

// takePair pairs the first private chat that brings the code. Everything else
// is a stranger.
func (s *Service) takePair(c *conn, e Event) {
	r, ok, err := s.db.channel(c.drv.Name)
	if err != nil || !ok {
		return
	}
	now := s.d.Now()
	p, waits := s.codes[r.name]
	same := subtle.ConstantTimeCompare([]byte(hashOf(p.code)), []byte(hashOf(e.Text))) == 1
	if !waits || !same || !now.Before(p.expires) || !e.Private || e.From.ID == "" || r.person.ID != "" {
		s.refuse(c, e, &no{why: "stranger"}, "")
		return
	}
	delete(s.codes, r.name) // one use, whatever comes of it
	r.person = e.From
	r.person.Name = oneLine(e.From.Name)
	if s.audit(AuditPaired, r.name, r.actor(), "") != nil {
		return
	}
	if err := s.db.pair(r.name, r.person, now); err != nil {
		s.d.Logf("channels: pair %s: %v", r.name, err)
		return
	}
	c.say(r, "", Message{Line: sayConnected, Buttons: c.open(r.address, "/")})
}

// --- text and commands ---

func (s *Service) takeCommand(c *conn, r channelRow, e Event) {
	switch strings.ToLower(e.Text) {
	case "status":
		s.sendStatus(c, r, e)
	case "pause":
		if err := s.pause(r, r.actor()); err != nil {
			s.d.Logf("channels: pause %s: %v", r.name, err)
			s.tell(c, r, e, sayNoPause)
			return
		}
		s.tell(c, r, e, sayPausedNow)
	case "start":
		s.tell(c, r, e, sayConnected+"\n"+sayHelp)
	case "help":
		s.tell(c, r, e, sayHelp)
	default:
		s.tell(c, r, e, sayCommands)
	}
}

// takeText is text that answers no message: ask which one it is for.
func (s *Service) takeText(c *conn, r channelRow, e Event) {
	if strings.TrimSpace(e.Text) == "" {
		s.tell(c, r, e, sayTextOnly)
		return
	}
	open, err := s.db.openShown(r.name)
	if err != nil {
		s.report("read the open items", err)
		return
	}
	rt, err := s.rights(r)
	if err != nil {
		s.report("read the levels", err)
		return
	}
	sn := s.snap()
	open = slices.DeleteFunc(open, func(it item) bool {
		o, ok := sn.waiting(it.source, it.ref, it.prompt)
		return !ok || !rt.of(sn, o).AtLeast(LevelName)
	})
	if len(open) == 0 {
		s.tell(c, r, e, sayNoneWait)
		return
	}
	var lines, data []string
	for _, it := range open {
		lines = append(lines, listed(Entry{Project: it.project, Title: it.title}))
		data = append(data, opWhich+":"+it.id)
	}
	m := listOf(c.ch.Caps(), sayWhich, lines, data, whichMax)
	m.ReplyTo = e.OwnID
	held := heldText{text: e.Text, own: e.OwnID, at: s.d.Now()}
	s.bg(func(ctx context.Context) {
		sent, err := c.send(ctx, r, m, may{})
		if err != nil {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.report("record a message", s.db.addMessage(message{channel: r.name, id: sent.ID, kind: msgWhich, print: hashOf(sent.Text), sentAt: s.d.Now(), buttons: modeNone}))
		c.hold(sent.ID, held)
	})
}

// hold keeps text until the person says which one it is for. Only in memory.
func (c *conn) hold(id string, t heldText) {
	oldest := ""
	for k, h := range c.held {
		if t.at.Sub(h.at) >= heldFor {
			delete(c.held, k)
		} else if oldest == "" || h.at.Before(c.held[oldest].at) {
			oldest = k
		}
	}
	if len(c.held) >= heldMax {
		delete(c.held, oldest)
	}
	c.held[id] = t
}

func (s *Service) takeReply(c *conn, e Event) string {
	r, n := s.gate(c, e)
	if n != nil {
		return s.refuse(c, e, n, "")
	}
	if strings.TrimSpace(e.Text) == "" {
		return s.tell(c, r, e, sayTextOnly)
	}
	// A reply to a list answers nothing that was shown: ask which one.
	if m, ok, err := s.db.message(r.name, e.ID, ""); err == nil && ok && m.kind != msgItem {
		s.takeText(c, r, e)
		return ""
	}
	a, n := s.check(c, e, "", false, canText)
	if n != nil {
		return s.refuseText(c, e, a, n)
	}
	return s.words(c, e, a, e.Text)
}

func canText(can Can) bool   { return can.Text }
func canChoose(can Can) bool { return can.Choose }
func canDeny(can Can) bool   { return can.Deny }
func canAllow(can Can) bool  { return can.Allow }

// refuseText names the buttons when only text is what cannot be taken.
func (s *Service) refuseText(c *conn, e Event, a asked, n *no) string {
	if n.why == "cannot" {
		n = &no{n.why, sayNoText}
	}
	return s.refuse(c, e, n, a.item.ref)
}

// words takes the person's own words: the next message for the agent, or the
// answer to the question on screen.
func (s *Service) words(c *conn, e Event, a asked, text string) string {
	p := a.item.prog
	n := len(p.Shape)
	if a.item.kind != KindQuestion || n == 0 {
		return s.finish(c, e, a, Answer{Text: text}, "text")
	}
	if n == 1 {
		return s.finish(c, e, a, Answer{Picks: []Pick{{Own: text}}}, "text")
	}
	switch {
	case s.lost(a.item):
		return s.startOver(c, e, a, sayOwnLost)
	case p.Step >= n:
		return s.tell(c, a.r, e, sayReview)
	case a.msg.step != p.Step:
		return s.refuse(c, e, &no{"step", sayOtherStep}, a.item.ref)
	}
	if s.own[a.item.id] == nil {
		s.own[a.item.id] = map[int]string{}
	}
	s.own[a.item.id][p.Step] = text
	return s.step(c, e, a, mark{Own: true})
}

// --- buttons ---

func (s *Service) takeTap(c *conn, e Event) string {
	op, rest, _ := strings.Cut(e.Data, ":")
	id, rest, _ := strings.Cut(rest, ":")
	can := canChoose
	switch op {
	case opDeny:
		can = canDeny
	case opAllow:
		can = canAllow
	case opWhich:
		can = canText
	case opSend, opAgain:
		// Answers in the person's own words need no choices.
		can = func(k Can) bool { return k.Choose || k.Text }
	case opPick, opNext:
	default:
		return s.takeLook(c, e, op, id)
	}
	if id == "" {
		id = "?" // never "any item"
	}
	a, n := s.check(c, e, id, op == opWhich, can)
	if n != nil {
		if op == opWhich {
			return s.refuseText(c, e, a, n)
		}
		return s.refuse(c, e, n, a.item.ref)
	}
	switch op {
	case opDeny:
		return s.finish(c, e, a, Answer{Verdict: VerdictDeny}, VerdictDeny)
	case opAllow:
		return s.allow(c, e, a)
	case opWhich:
		h, ok := c.held[e.ID]
		if !ok || s.d.Now().Sub(h.at) >= heldFor {
			return sayWriteAgain
		}
		delete(c.held, e.ID)
		e.OwnID = h.own
		return s.words(c, e, a, h.text)
	}
	return s.choose(c, e, a, op, rest)
}

// allow: the message must show the whole command, and only a session on this
// machine itself can be allowed something from here.
func (s *Service) allow(c *conn, e Event, a asked) string {
	now, err := a.e.src.Read(a.item.ref, a.item.prompt)
	if err != nil || contentHash(now) != a.msg.content {
		return s.refuse(c, e, &no{"gone", sayGone}, a.item.ref)
	}
	bare := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	d := draft{id: a.item.id, open: true, read: true, entry: a.e.Entry, content: now, level: LevelAnswer, caps: c.ch.Caps()}
	if !d.allowable() || !strings.Contains(bare(e.Shown), bare(now.Command)) {
		return s.refuse(c, e, &no{"not_whole", sayNotWhole}, a.item.ref)
	}
	return s.finish(c, e, a, Answer{Verdict: VerdictAllow}, VerdictAllow)
}

// choose is a tap on the buttons of a question.
func (s *Service) choose(c *conn, e Event, a asked, op, rest string) string {
	p := a.item.prog
	n := len(p.Shape)
	if a.item.kind != KindQuestion || n == 0 || len(p.Picks) != n {
		return s.refuse(c, e, &no{"gone", sayGone}, a.item.ref)
	}
	if s.lost(a.item) {
		return s.startOver(c, e, a, sayOwnLost)
	}
	switch op {
	case opAgain:
		return s.startOver(c, e, a, "")
	case opSend:
		if p.Step < n || rest != p.stamp(s.own[a.item.id]) {
			return s.redraw(c, a, sayLookAgain)
		}
		return s.finish(c, e, a, Answer{Picks: s.picks(a.item)}, "choice")
	}
	step, arg, _ := strings.Cut(rest, ":")
	if q, err := strconv.Atoi(step); err != nil || q != p.Step || q >= n {
		return s.redraw(c, a, "") // a second tap on a question that is done
	}
	now := p.Picks[p.Step]
	if op == opNext {
		switch {
		case arg != p.stamp(s.own[a.item.id]):
			return s.redraw(c, a, sayLookAgain)
		case len(now.Options) == 0:
			return sayChooseOne
		}
		return s.step(c, e, a, now)
	}
	o, err := strconv.Atoi(arg)
	if err != nil || o < 0 || o >= p.Shape[p.Step].N {
		return s.refuse(c, e, &no{"changed", sayChanged}, a.item.ref)
	}
	if !p.Shape[p.Step].Multi {
		return s.step(c, e, a, mark{Options: []int{o}})
	}
	if i := slices.Index(now.Options, o); i >= 0 {
		now.Options = slices.Delete(slices.Clone(now.Options), i, i+1)
	} else {
		now.Options = append(slices.Clone(now.Options), o)
		slices.Sort(now.Options)
	}
	p.Picks = slices.Clone(p.Picks)
	p.Picks[p.Step] = now
	return s.keep(c, a, p)
}

// step answers the question on screen and goes to the next. One question alone
// is sent at once; with several the person looks at all of them first.
func (s *Service) step(c *conn, e Event, a asked, m mark) string {
	p := a.item.prog
	p.Picks = slices.Clone(p.Picks)
	p.Picks[p.Step] = m
	p.Step++
	last := p.Step == len(p.Shape)
	if last && (len(p.Shape) == 1 || !c.ch.Caps().Buttons) {
		a.item.prog = p
		how := "choice"
		if m.Own {
			how = "text"
		}
		return s.finish(c, e, a, Answer{Picks: s.picks(a.item)}, how)
	}
	return s.keep(c, a, p)
}

// keep writes down the choices and shows them.
func (s *Service) keep(c *conn, a asked, p progress) string {
	if err := s.db.setProgress(a.item.id, p); err != nil {
		s.report("record a choice", err)
		return sayNoRecord
	}
	return s.redraw(c, a, "")
}

func (s *Service) startOver(c *conn, e Event, a asked, say string) string {
	delete(s.own, a.item.id)
	s.keep(c, a, a.item.prog.again())
	if say == "" {
		return ""
	}
	return s.tell(c, a.r, e, say)
}

// picks is the answer to every question.
func (s *Service) picks(it item) []Pick {
	out := make([]Pick, len(it.prog.Picks))
	for i, m := range it.prog.Picks {
		if m.Own {
			out[i].Own = s.own[it.id][i]
		} else {
			out[i].Options = m.Options
		}
	}
	return out
}

// lost: the person's own words are not in memory any more, after a restart.
func (s *Service) lost(it item) bool {
	for i, m := range it.prog.Picks {
		if m.Own && s.own[it.id][i] == "" {
			return true
		}
	}
	return false
}

// progress gives how far an item's questions are, and starts them when they are
// new or were lost. s.mu is held.
func (s *Service) progress(it item, qs []Question) (progress, map[int]string, error) {
	if len(qs) == 0 {
		return progress{}, nil, nil
	}
	p := newProgress(qs)
	if slices.Equal(p.Shape, it.prog.Shape) && len(it.prog.Picks) == len(qs) && !s.lost(it) {
		own := map[int]string{}
		for i, text := range s.own[it.id] {
			own[i] = text
		}
		return it.prog, own, nil
	}
	delete(s.own, it.id)
	return p, nil, s.db.setProgress(it.id, p)
}

// redraw shows the message of an item as it is now. toast goes back to the tap.
func (s *Service) redraw(c *conn, a asked, toast string) string {
	s.bg(func(ctx context.Context) {
		ct, err := a.e.src.Read(a.item.ref, a.item.prompt)
		same := err == nil && contentHash(ct) == a.msg.content
		// One at a time from the choices to the message, so the last one drawn is
		// the last one chosen.
		c.draw.Lock()
		defer c.draw.Unlock()
		s.mu.Lock()
		it, ok, err := s.db.item(a.item.id)
		if err != nil || !ok || it.state != itemOpen || s.conns[c.drv.Name] != c {
			s.mu.Unlock()
			return
		}
		if !same {
			c.say(a.r, a.msg.id, Message{Line: sayMoved, Buttons: c.open(a.r.address, a.e.Path)})
			s.mu.Unlock()
			return
		}
		d := draft{id: it.id, open: true, entry: a.e.Entry, content: ct, read: true, level: LevelAnswer, caps: c.ch.Caps(), address: a.r.address}
		d.prog, d.own, err = s.progress(it, d.questions())
		s.mu.Unlock()
		if err != nil {
			return
		}
		var sent Sent
		if d.caps.Edit {
			sent, err = c.edit(ctx, a.r, a.msg.id, d.message(), may{about: &a.e})
		} else {
			sent, err = c.send(ctx, a.r, d.message(), may{about: &a.e})
		}
		if err != nil {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.record(a.r, d, a.e.key(), Sent{ID: cmp.Or(sent.ID, a.msg.id), Text: sent.Text}, d.mode())
	})
	return toast
}

// --- reading ---

// takeLook is a tap that asks to see something.
func (s *Service) takeLook(c *conn, e Event, op, id string) string {
	r, n := s.gate(c, e)
	if n != nil {
		return s.refuse(c, e, n, "")
	}
	switch op {
	case opView, opMore:
		it, ok, err := s.db.item(id)
		if err != nil || !ok {
			return sayMoved
		}
		if op == opMore {
			return s.showAll(c, r, e, it)
		}
		return s.show(c, r, e, it.source, it.ref)
	case opList:
		i := slices.IndexFunc(c.lists, func(l statusList) bool { return l.id == e.ID })
		k, err := strconv.Atoi(id)
		if i < 0 || err != nil || k < 0 || k >= len(c.lists[i].refs) {
			return sayStatusAgain
		}
		o := c.lists[i].refs[k]
		return s.show(c, r, e, o.src.Name(), o.Ref)
	}
	return ""
}

// show sends what a session says now, as a message that can be answered when it
// waits.
func (s *Service) show(c *conn, r channelRow, e Event, source, ref string) string {
	sn := s.snap()
	o, ok := sn.first(func(o seen) bool {
		return o.src.Name() == source && o.Ref == ref && (o.Kind.Waits() || o.Kind == KindWorking)
	})
	if !ok {
		return sayGone
	}
	if rt, err := s.rights(r); err != nil || !rt.of(sn, o).AtLeast(LevelName) {
		return sayOff
	}
	s.bg(func(ctx context.Context) {
		if o.Kind == KindWorking {
			s.sendWorking(ctx, c, sn, o, e.ID)
			return
		}
		_ = s.sendItem(ctx, c, sn, o, sending{asked: true, replyTo: e.ID})
	})
	return ""
}

// sendWorking shows the last message of a session that works. Nothing in it can
// be answered.
func (s *Service) sendWorking(ctx context.Context, c *conn, sn snapshot, e seen, replyTo string) {
	s.mu.Lock()
	r, ch, level, err := s.ready(c, sn, e)
	if err == nil && level.AtLeast(LevelRead) {
		err = s.audit(AuditSent, r.name, ownActor, string(e.Kind)+" "+e.Ref)
	}
	s.mu.Unlock()
	if err != nil || !level.AtLeast(LevelName) {
		return
	}
	d := draft{entry: e.Entry, level: level, caps: ch.Caps(), address: r.address}
	if level.AtLeast(LevelRead) {
		d.content, err = e.src.Read(e.Ref, e.Prompt)
		d.read = err == nil
	}
	m := d.message()
	m.ReplyTo = replyTo
	sent, err := c.send(ctx, r, m, may{about: &e})
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordStatus(r, e.key(), sent)
}

// showAll sends the whole text of a message that was cut. Its parts can be
// answered like the message itself.
func (s *Service) showAll(c *conn, r channelRow, e Event, it item) string {
	sn := s.snap()
	o, ok := sn.first(func(o seen) bool {
		return o.src.Name() == it.source && o.Ref == it.ref && o.Prompt == it.prompt && o.Kind != KindWorking
	})
	if !ok {
		return sayMoved
	}
	s.bg(func(ctx context.Context) {
		s.mu.Lock()
		_, ch, level, err := s.ready(c, sn, o)
		if err == nil && level.AtLeast(LevelRead) {
			err = s.audit(AuditSent, r.name, ownActor, string(o.Kind)+" "+o.Ref)
		}
		s.mu.Unlock()
		if err != nil || !level.AtLeast(LevelRead) {
			return
		}
		d := draft{id: it.id, open: it.state == itemOpen, entry: o.Entry, level: level, caps: ch.Caps(), address: r.address, read: true}
		if d.content, err = o.src.Read(o.Ref, o.Prompt); err == nil {
			s.mu.Lock()
			d.prog, d.own, err = s.progress(it, d.questions())
			s.mu.Unlock()
		}
		if err != nil {
			_, _ = c.sentence(ctx, r, Message{Line: sayMoved, ReplyTo: e.ID, Buttons: c.open(r.address, o.Path)})
			return
		}
		all := parts(d.body(), d.budget(), moreParts)
		for i, part := range all {
			m := Message{Title: titleOf(o.Entry), Line: fmt.Sprintf("Part %d of %d", i+1, len(all)), Quote: part, ReplyTo: e.ID}
			sent, err := c.send(ctx, r, m, may{about: &o})
			if err != nil {
				return
			}
			s.mu.Lock()
			s.record(r, d, o.key(), sent, modeNone)
			s.mu.Unlock()
		}
	})
	return ""
}

// sendStatus lists the sessions of the projects at Name only or above.
func (s *Service) sendStatus(c *conn, r channelRow, e Event) {
	rt, err := s.rights(r)
	if err != nil {
		s.report("read the levels", err)
		return
	}
	sn, now := s.snap(), s.d.Now()
	var refs []seen
	for _, o := range sn.list {
		if (o.Kind.Waits() || o.Kind == KindWorking) && rt.of(sn, o).AtLeast(LevelName) {
			refs = append(refs, o)
		}
	}
	if len(refs) == 0 {
		s.tell(c, r, e, sayNoSession)
		return
	}
	slices.SortStableFunc(refs, func(a, b seen) int {
		if a.Kind.Waits() != b.Kind.Waits() {
			if a.Kind.Waits() {
				return -1
			}
			return 1
		}
		return b.Since.Compare(a.Since)
	})
	var lines, data []string
	for i, o := range refs {
		state := "working"
		if o.Kind.Waits() {
			state = "waits, " + waited(now.Sub(o.Since))
		}
		lines = append(lines, listed(o.Entry)+" · "+state)
		data = append(data, opList+":"+strconv.Itoa(i))
	}
	m := listOf(c.ch.Caps(), "Your sessions", lines, data, summaryMax)
	m.ReplyTo = e.OwnID
	m.Buttons = append(m.Buttons, c.open(r.address, "/")...)
	s.bg(func(ctx context.Context) {
		sent, err := c.send(ctx, r, m, may{})
		if err != nil {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.recordStatus(r, "", sent)
		c.lists = append(c.lists, statusList{sent.ID, refs})
		if len(c.lists) > listsMax {
			c.lists = c.lists[1:]
		}
	})
}

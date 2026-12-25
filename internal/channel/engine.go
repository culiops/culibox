package channel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	ripeAfter   = 30 * time.Second // a wait shorter than this may end by itself
	freshFor    = 24 * time.Hour   // an older wait is not told any more
	expireAfter = 7 * 24 * time.Hour
	capMessages = 20 // for one ref in capFor, then silence for capFor
	capFor      = time.Hour
	summaryMax  = 20 // lines of a list

	trySummary = "summary" // its key in conn.retry
)

// seen is an entry with the source it came from.
type seen struct {
	Entry
	src Source
}

// key names the ref in the messages table.
func (e seen) key() string { return e.src.Name() + ":" + e.Ref }

// name is a sentence's word for it: the session's own, else the project's.
func (e seen) name() string { return cmp.Or(oneLine(e.Title), oneLine(e.Project)) }

// snapshot is everything the sources have, read once.
type snapshot struct {
	list     []seen
	projects []Project
}

func (s *Service) snap() snapshot {
	sn := snapshot{projects: s.d.Projects()}
	for _, src := range s.d.Sources {
		for _, e := range src.Entries() {
			sn.list = append(sn.list, seen{e, src})
		}
	}
	return sn
}

// waiting finds the entry that still waits with exactly this prompt.
func (sn snapshot) waiting(source, ref, prompt string) (seen, bool) {
	return sn.first(func(e seen) bool {
		return e.src.Name() == source && e.Ref == ref && e.Prompt == prompt && e.Kind.Waits()
	})
}

// lists reports whether the ref is still there, whatever it does.
func (sn snapshot) lists(source, ref string) bool {
	_, ok := sn.first(func(e seen) bool { return e.src.Name() == source && e.Ref == ref })
	return ok
}

func (sn snapshot) first(is func(seen) bool) (seen, bool) {
	if i := slices.IndexFunc(sn.list, is); i >= 0 {
		return sn.list[i], true
	}
	return seen{}, false
}

// rights is what a channel may do for the projects.
type rights struct {
	levels map[string]Level
	hostOK bool
}

func (s *Service) rights(r channelRow) (rights, error) {
	l, err := s.db.levels(r.name)
	return rights{levels: l, hostOK: r.hostOK}, err
}

// anyOn: some project is not Off.
func (rt rights) anyOn() bool {
	for _, l := range rt.levels {
		if l.AtLeast(LevelName) {
			return true
		}
	}
	return false
}

// project is the level of one project. One CuliBox does not know is Off.
func (rt rights) project(sn snapshot, name string) Level {
	if l := rt.levels[name]; l.Valid() && projectOf(sn.projects, name) != nil {
		return l
	}
	return LevelOff
}

// shared is the lowest level of the projects whose sessions can read each
// other's text. by is the project it comes from, "" when it is the entry's own.
func (rt rights) shared(sn snapshot, e seen) (l Level, by string) {
	l = rt.project(sn, e.Project)
	if e.Group == "" {
		return l, ""
	}
	for _, o := range sn.list {
		if o.Group != e.Group || o.src.Name() != e.src.Name() {
			continue
		}
		if other := rt.project(sn, o.Project); !other.AtLeast(l) {
			l, by = other, o.Project
		}
	}
	return l, by
}

// lowered names the projects for which the lower level of another one counts.
func (rt rights) lowered(sn snapshot) map[string]string {
	out, lowest := map[string]string{}, map[string]Level{}
	for _, e := range sn.list {
		l, by := rt.shared(sn, e)
		if was, ok := lowest[e.Project]; by != "" && (!ok || !l.AtLeast(was)) {
			out[e.Project], lowest[e.Project] = by, l
		}
	}
	return out
}

// of is the level that counts for an entry.
func (rt rights) of(sn snapshot, e seen) Level {
	l, _ := rt.shared(sn, e)
	if e.Host && !rt.hostOK {
		l = lower(l, LevelRead)
	}
	return l
}

func lower(a, b Level) Level {
	if a.AtLeast(b) {
		return b
	}
	return a
}

// tick is one look at everything. It only decides; the sending is done beside it.
func (s *Service) tick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	now := s.d.Now()
	s.lookAtStore()
	s.countStrangers(now)
	if now.Sub(s.purged) >= 24*time.Hour {
		s.purged = now
		s.report("remove old records", s.db.purge(now))
	}
	s.report("look at what waits", s.look(now))
}

// report logs an error of something that is done again and again, once for as
// long as it lasts. s.mu is held.
func (s *Service) report(what string, err error) {
	switch {
	case err == nil:
		delete(s.said, what)
	case s.said[what] != err.Error():
		s.said[what] = err.Error()
		s.d.Logf("channels: %s: %v", what, err)
	}
}

func (s *Service) look(now time.Time) error {
	open, err := s.db.openItems()
	if err != nil {
		return err
	}
	busy := len(open) > 0
	for name := range s.conns {
		r, ok, err := s.db.channel(name)
		if err != nil {
			return err
		}
		if !ok || r.person.ID == "" || r.paused {
			continue
		}
		lv, err := s.db.levels(name)
		if err != nil {
			return err
		}
		busy = busy || rights{levels: lv}.anyOn()
	}
	if !busy {
		return nil // every project is Off: the sources are not even asked
	}
	sn := s.snap()
	if err := s.settle(sn, open, now); err != nil {
		return err
	}
	away := s.isAway(now)
	for _, c := range s.conns {
		if !away {
			c.left = false
		}
		if err := s.plan(c, sn, now, away); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) isAway(now time.Time) bool {
	return s.here.away(now, time.Duration(s.away)*time.Minute)
}

// settle closes the items that do not wait any more and opens again those whose
// prompt came back. A prompt must be missing twice: a reading can be late.
func (s *Service) settle(sn snapshot, open []item, now time.Time) error {
	missing := map[string]int{}
	for _, it := range open {
		to := ""
		if _, ok := sn.waiting(it.source, it.ref, it.prompt); !ok {
			if missing[it.id] = s.misses[it.id] + 1; missing[it.id] >= 2 {
				to = itemGone
			}
		}
		if now.Sub(it.created) >= expireAfter {
			to = itemExpired
		}
		if to == "" {
			continue
		}
		delete(missing, it.id)
		if _, err := s.db.move(it.id, itemOpen, to, now); err != nil {
			return err
		}
	}
	s.misses = missing
	for _, e := range sn.list {
		if !e.Kind.Waits() {
			continue
		}
		it, ok, err := s.db.itemOf(e.src.Name(), e.Ref, e.Prompt)
		if err != nil {
			return err
		}
		if ok && it.state == itemGone {
			if _, err := s.db.move(it.id, itemGone, itemOpen, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// plan decides what one channel is told now and starts sending it. s.mu is held.
func (s *Service) plan(c *conn, sn snapshot, now time.Time, away bool) error {
	r, ok, err := s.db.channel(c.drv.Name)
	if _, up := c.usable(); err != nil || !ok || !up || c.busy || r.paused || r.drop || r.person.ID == "" {
		return err
	}
	if away && !c.left && now.Before(c.retry[trySummary].next) {
		return nil
	}
	rt, err := s.rights(r)
	if err != nil {
		return err
	}
	sw, err := s.db.switches(r.name)
	if err != nil {
		return err
	}
	var single, waits []seen
	for _, e := range sn.list {
		due, err := s.due(c, r, rt, sw, sn, e, now, away)
		if err != nil {
			return err
		}
		switch {
		case !due:
		case e.Kind.Waits():
			waits = append(waits, e)
		default:
			single = append(single, e)
		}
	}
	slices.SortStableFunc(waits, func(a, b seen) int { return a.Since.Compare(b.Since) })
	var summary []seen
	if away && !c.left {
		// The person has just left: what waited already comes as one message.
		if len(waits) >= 2 {
			summary, waits = waits, nil
		} else {
			c.left = true
		}
	}
	single = append(single, waits...)
	c.busy = true
	s.bg(func(ctx context.Context) {
		s.pass(ctx, c, sn, summary, single)
		s.mu.Lock()
		c.busy = false
		s.mu.Unlock()
	})
	return nil
}

// due reports whether a channel has to be told about an entry now.
func (s *Service) due(c *conn, r channelRow, rt rights, sw map[string]map[string]time.Time, sn snapshot, e seen, now time.Time, away bool) (bool, error) {
	age := now.Sub(e.Since)
	switch {
	case e.Kind == KindWorking, age >= freshFor, !rt.of(sn, e).AtLeast(LevelName):
		return false, nil
	case e.Kind.Waits() && (!away || age < ripeAfter):
		return false, nil
	}
	if e.Switch != "" {
		if on, ok := sw[e.Project][e.Switch]; !ok || !e.Since.After(on) {
			return false, nil
		}
	}
	if !e.Kind.Waits() && !e.Since.After(r.pairedAt) {
		return false, nil
	}
	it, ok, err := s.db.itemOf(e.src.Name(), e.Ref, e.Prompt)
	if err != nil || !ok {
		return err == nil, err
	}
	if e.Kind.Waits() && it.state != itemOpen || c.told[it.id] || now.Before(c.retry[it.id].next) {
		return false, nil
	}
	told, err := s.db.told(r.name, it.id)
	return !told, err
}

// pass sends what was planned and corrects the buttons. It stops at the first
// message that cannot be sent; the next tick goes on.
func (s *Service) pass(ctx context.Context, c *conn, sn snapshot, summary, single []seen) {
	if len(summary) > 0 && s.sendSummary(ctx, c, sn, summary) != nil {
		return
	}
	for _, e := range single {
		if s.sendItem(ctx, c, sn, e, sending{}) != nil {
			return
		}
	}
	s.dress(ctx, c, sn)
}

// sending says how a message about an item goes out.
type sending struct {
	asked   bool   // the person asked for it, so "away" and the cap do not count
	replyTo string // as an answer to this message
}

// errNotNow: a pause, a lock or a lower level. Nothing left the machine.
var errNotNow error = notNow{}

type notNow struct{}

func (notNow) Error() string { return "nothing can be sent now" }
func (notNow) Unsent() bool  { return true }

// ready reads what a send needs, at the moment of the send: a pause, a lock or
// a lowered level since the plan counts. s.mu is held.
func (s *Service) ready(c *conn, sn snapshot, e seen) (channelRow, Channel, Level, error) {
	r, ok, err := s.db.channel(c.drv.Name)
	if err != nil {
		return r, nil, LevelOff, err
	}
	ch, up := c.usable()
	if !ok || !up || r.paused || r.drop || r.person.ID == "" {
		return r, nil, LevelOff, errNotNow
	}
	rt, err := s.rights(r)
	return r, ch, rt.of(sn, e), err
}

// sendItem sends the message about one entry and keeps the record of it. An
// error means the channel cannot send now.
func (s *Service) sendItem(ctx context.Context, c *conn, sn snapshot, e seen, how sending) error {
	now := s.d.Now()
	s.mu.Lock()
	r, ch, level, err := s.ready(c, sn, e)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if !level.AtLeast(LevelName) || !how.asked && e.Kind.Waits() && !s.isAway(now) {
		s.mu.Unlock()
		return nil
	}
	if !how.asked {
		if quiet, err := s.capped(c, r, e, now); quiet || err != nil {
			s.mu.Unlock()
			return err
		}
	}
	it, err := s.db.ensureItem(e.src.Name(), e.Entry, now)
	s.mu.Unlock()
	if err != nil {
		return err
	}

	d := draft{id: it.id, open: it.state == itemOpen, entry: e.Entry, level: level, caps: ch.Caps(), address: r.address}
	if level.AtLeast(LevelRead) {
		d.content, err = e.src.Read(e.Ref, e.Prompt)
		if errors.Is(err, ErrGone) {
			return nil // the next tick sees it too
		}
		d.read = err == nil // else the message says only that it waits
	}

	s.mu.Lock()
	if d.prog, d.own, err = s.progress(it, d.questions()); err == nil && (how.asked || !c.audited[it.id]) {
		if err = s.audit(AuditSent, r.name, ownActor, string(e.Kind)+" "+e.Ref); err == nil {
			c.audited[it.id] = true
		}
	}
	if err != nil {
		c.failed(it.id, now)
		s.mu.Unlock()
		return err
	}
	c.told[it.id] = true // in memory first: a record that fails must not send it again
	s.mu.Unlock()

	m := d.message()
	m.ReplyTo = how.replyTo
	sent, err := c.send(ctx, r, m, may{about: &e})

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil && mayRetry(err) {
		delete(c.told, it.id)
		if !errors.Is(err, errNotNow) {
			c.failed(it.id, now)
		}
		return err
	}
	delete(c.retry, it.id)
	if err != nil {
		s.unsure(r, msgItem, e.key(), it.id)
		return err
	}
	s.record(r, d, e.key(), sent, d.mode())
	s.tally(r.name, "sent")
	return nil
}

// unsure keeps that an item may have reached the chat, over a restart too: it is
// not sent again, and as nobody knows that message nothing in it answers. /status
// shows the item. s.mu is held.
func (s *Service) unsure(r channelRow, kind, key, id string) {
	s.report("record a message", s.db.addMessage(message{channel: r.name, id: "unsure:" + id, item: id, ref: key, kind: kind, sentAt: s.d.Now(), buttons: modeNone}))
}

// failed puts off the next try: 1, 2, 4, 8, then every 10 minutes.
func (c *conn) failed(id string, now time.Time) {
	n := c.retry[id].n + 1
	c.retry[id] = retry{n: n, next: now.Add(min(time.Minute<<min(n-1, 4), 10*time.Minute))}
}

// record keeps which message was sent about an item. s.mu is held.
func (s *Service) record(r channelRow, d draft, key string, sent Sent, mode string) {
	err := s.db.addMessage(message{channel: r.name, id: sent.ID, item: d.id, ref: key, kind: msgItem,
		print: hashOf(sent.Text), content: d.contentMark(), step: d.prog.Step, sentAt: s.d.Now(), buttons: mode})
	if err != nil {
		s.d.Logf("channels: a message to %s was sent but not recorded: %v", r.name, err)
	}
}

// recordStatus keeps a message that shows nothing to answer. s.mu is held.
func (s *Service) recordStatus(r channelRow, key string, sent Sent) {
	s.report("record a message", s.db.addMessage(message{channel: r.name, id: sent.ID, ref: key, kind: msgStatus, print: hashOf(sent.Text), sentAt: s.d.Now(), buttons: modeNone}))
}

func (s *Service) tally(channel, what string) {
	s.report("count", s.db.count(channel, what, s.d.Now()))
}

// capped keeps one session from filling the chat: after capMessages in an hour
// one line says so, then nothing for an hour. s.mu is held.
func (s *Service) capped(c *conn, r channelRow, e seen, now time.Time) (bool, error) {
	n, at, err := s.db.sentSince(r.name, e.key(), now.Add(-capFor))
	if err != nil || !at.IsZero() {
		return true, err
	}
	if n < capMessages {
		return false, nil
	}
	m := Message{Title: titleOf(e.Entry), Buttons: c.open(r.address, e.Path),
		Line: fmt.Sprintf("%d messages in an hour. Nothing more from it for an hour.", capMessages)}
	// Recorded before it is sent: said once, whatever happens.
	if err := s.db.addMessage(message{channel: r.name, id: "cap:" + e.key(), ref: e.key(), kind: msgCap, sentAt: now, buttons: modeNone}); err != nil {
		return true, err
	}
	c.say(r, "", m)
	return true, nil
}

// sendSummary sends "3 sessions wait for you" with a button for each.
func (s *Service) sendSummary(ctx context.Context, c *conn, sn snapshot, all []seen) error {
	now := s.d.Now()
	s.mu.Lock()
	if !s.isAway(now) {
		s.mu.Unlock()
		return nil
	}
	var r channelRow
	var items []item
	var lines, data []string
	var rows []message
	for _, e := range all {
		var level Level
		var err error
		if r, _, level, err = s.ready(c, sn, e); err != nil {
			s.mu.Unlock()
			return err
		}
		if !level.AtLeast(LevelName) {
			continue
		}
		it, err := s.db.ensureItem(e.src.Name(), e.Entry, now)
		if err == nil && !c.audited[it.id] {
			if err = s.audit(AuditSent, r.name, ownActor, string(e.Kind)+" "+e.Ref); err == nil {
				c.audited[it.id] = true
			}
		}
		if err != nil {
			s.mu.Unlock()
			return err
		}
		items = append(items, it)
		lines = append(lines, listed(e.Entry))
		data = append(data, opView+":"+it.id)
		rows = append(rows, message{channel: r.name, item: it.id, ref: e.key(), kind: msgSummary, sentAt: now, buttons: modeNone})
	}
	if len(items) == 0 {
		s.mu.Unlock()
		return nil
	}
	title := fmt.Sprintf("%d sessions wait for you", len(items))
	if len(items) == 1 {
		title = "1 session waits for you"
	}
	m := listOf(c.ch.Caps(), title, lines, data, summaryMax)
	m.Buttons = append(m.Buttons, c.open(r.address, "/")...)
	for _, it := range items {
		c.told[it.id] = true
	}
	s.mu.Unlock()

	sent, err := c.send(ctx, r, m, may{})

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil && mayRetry(err) {
		for _, it := range items {
			delete(c.told, it.id)
		}
		if !errors.Is(err, errNotNow) {
			c.failed(trySummary, now)
		}
		return err
	}
	c.left = true
	delete(c.retry, trySummary)
	if err != nil {
		for _, row := range rows {
			s.unsure(r, msgSummary, row.ref, row.item)
		}
		return err
	}
	for i := range rows {
		rows[i].id, rows[i].print = sent.ID, hashOf(sent.Text)
	}
	if err := s.db.addMessage(rows...); err != nil {
		s.d.Logf("channels: a message to %s was sent but not recorded: %v", r.name, err)
	}
	s.tally(r.name, "sent")
	return nil
}

// dress gives every message the buttons its item has now.
func (s *Service) dress(ctx context.Context, c *conn, sn snapshot) {
	s.mu.Lock()
	ms, err := s.db.dressable(c.drv.Name)
	s.report("read the messages", err)
	s.mu.Unlock()
	for _, m := range ms {
		if !s.dressOne(ctx, c, sn, m) {
			return
		}
	}
}

// dressOne corrects one message. It reports false when the channel cannot do
// that now.
func (s *Service) dressOne(ctx context.Context, c *conn, sn snapshot, m message) bool {
	// One at a time from the state to the buttons, else an older state could be
	// drawn over a newer one.
	c.draw.Lock()
	defer c.draw.Unlock()
	now := s.d.Now()
	s.mu.Lock()
	m, ok, err := s.db.message(m.channel, m.id, m.item)
	if err != nil || !ok {
		s.mu.Unlock()
		return err == nil
	}
	it, ok, err := s.db.item(m.item)
	if err != nil || !ok || now.Before(c.retry["dress:"+m.id].next) {
		s.mu.Unlock()
		return err == nil
	}
	e, waits := sn.waiting(it.source, it.ref, it.prompt)
	if !waits {
		// Only its project is known now; that is enough to read or to close.
		e = seen{Entry: Entry{Project: it.project, Kind: it.kind}, src: s.source(it.source)}
		if o, ok := sn.first(func(o seen) bool { return o.src.Name() == it.source && o.Ref == it.ref }); ok {
			e.Path = o.Path
		}
	}
	r, ch, level, err := s.ready(c, sn, e)
	s.mu.Unlock()
	if err != nil || e.src == nil || !ch.Caps().Edit {
		return err == nil
	}

	want := modePlain
	d := draft{id: it.id, open: it.state == itemOpen, entry: e.Entry, level: level, caps: ch.Caps(), address: r.address}
	switch {
	case it.state == itemGone && sn.lists(it.source, it.ref):
		want = modeCulibox
	case it.state == itemGone:
		want = modeEnded
	case it.state == itemOpen && !waits:
		return true // missing once: wait for the next look
	case it.state == itemOpen && m.content != "":
		d.read = true // for the mode; the words are read only when it changes
		want = d.mode()
	}
	if want == m.buttons {
		return true
	}

	var buttons [][]Button
	switch {
	case want == modeCulibox:
		buttons = closedRow(sayAnswered, r.address, e.Path)
	case want == modeEnded:
		buttons = closedRow(sayEnded, r.address, "/")
	case it.state != itemOpen || m.content == "":
		buttons = openRow(r.address, e.Path)
	default:
		if d.content, err = e.src.Read(e.Ref, e.Prompt); err != nil {
			return true
		}
		s.mu.Lock()
		d.prog, d.own, err = s.progress(it, d.questions())
		s.mu.Unlock()
		if err != nil {
			return true
		}
		if d.contentMark() != m.content || d.prog.Step != m.step {
			d.open = false // it says something else now: nothing here answers it
		}
		buttons = d.buttons()
	}
	err = c.setButtons(ctx, r, m.id, buttons)

	s.mu.Lock()
	defer s.mu.Unlock()
	if errors.Is(err, errNotNow) {
		return false
	}
	key := "dress:" + m.id
	if err != nil {
		if c.failed(key, now); c.retry[key].n < 5 {
			return false
		}
		// The person deleted that message, most likely. It is let go.
	}
	delete(c.retry, key)
	err = s.db.setButtons(m, want)
	s.report("record the buttons", err)
	return err == nil
}

func (s *Service) source(name string) Source {
	for _, src := range s.d.Sources {
		if src.Name() == name {
			return src
		}
	}
	return nil
}

// dressAll corrects the messages of every channel beside the caller, after an
// answer. s.mu is held.
func (s *Service) dressAll() {
	for _, c := range s.conns {
		if _, up := c.usable(); up {
			s.bg(func(ctx context.Context) {
				s.mu.Lock()
				sn := s.snap()
				s.mu.Unlock()
				s.dress(ctx, c, sn)
			})
		}
	}
}

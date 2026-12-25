package channel

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Why a channel does not work now, for the settings page.
const (
	troubleNetwork = "The service cannot be reached. CuliBox keeps trying."
	troubleTaken   = "Another program uses this bot. Give CuliBox a bot of its own."
	troubleToken   = "The token was refused. Disconnect, then connect with a new one."
	troubleSecret  = "The token cannot be read from the encrypted store. Disconnect, then connect again."
)

// conn is one connection with its token in memory. It is the Inbox its channel
// writes to.
type conn struct {
	s     *Service
	drv   Driver
	token string
	ctx   context.Context
	end   context.CancelFunc
	done  chan struct{}
	after <-chan struct{} // the connection before this one: two readers would end each other

	io   sync.Mutex // one message at a time
	draw sync.Mutex // one change of a sent message at a time; taken before Service.mu

	// The rest is guarded by Service.mu.
	ch       Channel // nil until the service has taken the token
	stopRun  context.CancelFunc
	trouble  string
	offline  bool // the channel says it cannot reach its service
	refused  bool // the token does not work any more
	busy     bool // a pass is running
	left     bool // what waited when the person left has been told
	told     map[string]bool
	audited  map[string]bool
	retry    map[string]retry
	logged   bool // the failure to send is in the log already
	held     map[string]heldText
	lists    []statusList
	stranger int
	strangAt time.Time // the last audit row about strangers
}

// retry is when to try something again that did not work.
type retry struct {
	n    int
	next time.Time
}

// launch starts a connection. ch is nil when the token was not tried yet. s.mu
// is held.
func (s *Service) launch(drv Driver, token string, ch Channel) {
	if s.closed {
		return
	}
	c := &conn{s: s, drv: drv, token: token, ch: ch, after: s.ending[drv.Name], done: make(chan struct{}),
		told: map[string]bool{}, audited: map[string]bool{}, retry: map[string]retry{}, held: map[string]heldText{}}
	c.ctx, c.end = context.WithCancel(s.ctx)
	s.conns[drv.Name] = c
	delete(s.wrong, drv.Name)
	s.runs.Go(c.loop)
}

// drop ends a connection and forgets its token. s.mu is held.
func (s *Service) drop(c *conn) {
	c.end()
	s.ending[c.drv.Name] = c.done
	delete(s.conns, c.drv.Name)
	delete(s.codes, c.drv.Name)
}

// lookAtStore follows the encrypted store: it closes every connection when the
// store was locked by hand, and opens what is missing when it is open. A store
// that closed because its time was over changes nothing, since that happens
// while the person is away. s.mu is held.
func (s *Service) lookAtStore() {
	st := s.d.Store()
	if st.Ready && !st.Locked {
		s.storeOpen, s.storeUntil = true, st.Until
		s.launchMissing()
		return
	}
	if !s.storeOpen {
		return
	}
	s.storeOpen = false
	byTime := st.Ready && !s.storeUntil.IsZero() && !s.storeUntil.After(s.d.Now().Add(5*time.Second))
	if byTime {
		return
	}
	for _, c := range s.conns {
		s.drop(c)
	}
	if err := s.db.setDropAll(); err != nil {
		s.d.Logf("channels: %v", err)
	}
}

func (s *Service) launchMissing() {
	for _, d := range s.d.Drivers {
		if s.conns[d.Name] != nil {
			continue
		}
		if _, ok, err := s.db.channel(d.Name); err != nil || !ok {
			continue
		}
		token, err := s.d.Secrets.Get(SecretID(d.Name))
		if err != nil {
			if s.wrong[d.Name] == "" {
				s.wrong[d.Name] = troubleSecret
				s.d.Logf("channels: the token of %s cannot be read: %v", d.Name, err)
			}
			continue
		}
		s.launch(d, string(token), nil)
	}
}

// loop keeps one channel running: open, clear the queue, listen.
func (c *conn) loop() {
	defer close(c.done)
	if c.after != nil {
		<-c.after
	}
	wait := time.Second
	for c.ctx.Err() == nil {
		run, stop := context.WithCancel(c.ctx)
		err := c.once(run, stop)
		again := run.Err() != nil // a Resume asked for a new start
		stop()
		switch {
		case errors.Is(err, ErrToken):
			c.Trouble(ErrToken)
			return
		case c.ctx.Err() != nil:
			return
		case again:
			wait = time.Second
			continue
		case err != nil:
			c.Trouble(err)
		}
		if !c.s.sleep(c.ctx, wait) {
			return
		}
		wait = min(2*wait, time.Minute)
	}
}

func (c *conn) once(ctx context.Context, stop context.CancelFunc) error {
	c.s.mu.Lock()
	c.stopRun = stop // before the queue is looked at, so a Resume is never missed
	ch := c.ch
	c.s.mu.Unlock()
	if ch == nil {
		var err error
		if ch, err = c.drv.Open(ctx, c.token, cursor{c.s.db, c.drv.Name}); err != nil {
			return err
		}
		c.s.mu.Lock()
		c.ch = ch
		c.s.mu.Unlock()
	}
	if err := c.clearQueue(ctx, ch); err != nil {
		return err
	}
	c.Trouble(nil) // from here on the channel itself says when it is in trouble
	return ch.Run(ctx, c)
}

// clearQueue throws away what people sent while nobody was allowed to be heard,
// and says so. Until that is done no event is accepted (check, step 1).
func (c *conn) clearQueue(ctx context.Context, ch Channel) error {
	c.s.mu.Lock()
	r, ok, err := c.s.db.channel(c.drv.Name)
	c.s.mu.Unlock()
	if err != nil || !ok || !r.drop || r.paused {
		return err
	}
	if err := ch.Drop(ctx); err != nil {
		return err
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if ctx.Err() != nil || c.s.conns[c.drv.Name] != c {
		return ctx.Err()
	}
	if r, ok, err = c.s.db.channel(c.drv.Name); err != nil || !ok || r.paused {
		return err
	}
	if err := c.s.db.setDrop(c.drv.Name, false); err != nil {
		return err
	}
	if r.person.ID != "" {
		c.say(r, "", Message{Line: sayDropped})
	}
	return nil
}

// again makes the connection start over. Text held for "For which one?" is
// from before the pause, so it goes too. s.mu is held.
func (c *conn) again() {
	clear(c.held)
	if c.stopRun != nil {
		c.stopRun()
	}
}

// Trouble is what the channel says about its service; nil: it works.
func (c *conn) Trouble(err error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	was := c.trouble
	c.offline = false
	switch {
	case err == nil:
		c.trouble = ""
		clear(c.retry) // what could not be sent goes out now
	case errors.Is(err, ErrToken):
		c.trouble, c.refused = troubleToken, true
	case errors.Is(err, ErrTaken):
		c.trouble = troubleTaken
	default:
		c.trouble, c.offline = troubleNetwork, true
	}
	if c.trouble != was {
		c.s.d.Logf("channels: %s: %s", c.drv.Name, orWorks(c.trouble))
	}
}

func orWorks(trouble string) string {
	if trouble == "" {
		return "works again"
	}
	return trouble
}

// usable gives the channel when something can be sent now. s.mu is held.
func (c *conn) usable() (Channel, bool) {
	return c.ch, c.ch != nil && !c.offline && !c.refused && c.s.conns[c.drv.Name] == c
}

// callFor is how long one message may take: a service can ask for long waits.
const callFor = time.Minute

// mayRetry: the message certainly did not go out. Anything else may have
// arrived, and a second one would be worse than none.
func mayRetry(err error) bool {
	var u Unsent
	return errors.As(err, &u) && u.Unsent()
}

// send, edit and setButtons work on one message at a time, in turn.
func (c *conn) send(ctx context.Context, chat string, m Message) (Sent, error) {
	c.io.Lock()
	defer c.io.Unlock()
	ctx, cancel := context.WithTimeout(ctx, callFor)
	defer cancel()
	sent, err := c.ch.Send(ctx, chat, m)
	return sent, c.note(err)
}

func (c *conn) edit(ctx context.Context, chat, id string, m Message) (Sent, error) {
	c.io.Lock()
	defer c.io.Unlock()
	ctx, cancel := context.WithTimeout(ctx, callFor)
	defer cancel()
	sent, err := c.ch.Edit(ctx, chat, id, m)
	return sent, c.note(err)
}

func (c *conn) setButtons(ctx context.Context, chat, id string, rows [][]Button) error {
	c.io.Lock()
	defer c.io.Unlock()
	ctx, cancel := context.WithTimeout(ctx, callFor)
	defer cancel()
	return c.note(c.ch.SetButtons(ctx, chat, id, rows))
}

// note writes the first failure of a row to the log. The error itself may quote
// the message, so only its kind is named.
func (c *conn) note(err error) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if err != nil && !c.logged && c.ctx.Err() == nil {
		what := "the service did not take it"
		if !mayRetry(err) {
			what = "it is not known whether it arrived, so it is not sent again"
		}
		if errors.Is(err, ErrToken) {
			what = ErrToken.Error()
		}
		c.s.d.Logf("channels: %s: a message failed: %s", c.drv.Name, what)
	}
	c.logged = err != nil
	if errors.Is(err, ErrToken) {
		c.trouble, c.refused = troubleToken, true
	}
	return err
}

// say sends a sentence of CuliBox's beside the caller. s.mu is held.
func (c *conn) say(r channelRow, replyTo string, m Message) {
	m.ReplyTo = replyTo
	c.s.bg(func(ctx context.Context) { _, _ = c.send(ctx, r.person.Chat, m) })
}

// open is the button that opens CuliBox, when this channel has buttons.
func (c *conn) open(address, path string) [][]Button {
	if c.ch == nil || !c.ch.Caps().Buttons {
		return nil
	}
	return openRow(address, path)
}

package session

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// A session under a Backend is seen through an attach client. When that client
// ends and the agent does not, the session is "detached", and it gets a new
// client on the same record (#484): its box, broker socket, scrollback, size and
// name are the session's, not the client's, so none of them is taken again.
//
// One goroutine per session does all of it (watchRetention, through reconnect),
// so there is never a second attempt at the same time.

// What Info.Reattach says of a detached session.
const (
	ReattachTrying = "trying" // an attempt will come by itself
	ReattachFailed = "failed" // none will: Manager.Reattach asks for one
)

// ErrReattachFailed: the agent runs and could not be attached to.
var ErrReattachFailed = errors.New("could not reattach the session; its agent is still running")

// reattachIn is how long after a loss, or after the attempt before, each attempt
// of a new Manager comes.
func reattachIn() []time.Duration {
	return []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 15 * time.Second}
}

const (
	// clientSettle is how long a new client must run before the session is live
	// on it. One that cannot reach the session ends within milliseconds; without
	// the wait the page would flash "live" and its error would be scrollback.
	clientSettle = 300 * time.Millisecond
	// clientStable is how long a client must have lasted for its loss to get all
	// the attempts again. Longer than any wait, so clients that keep ending soon
	// use the attempts up.
	clientStable = 30 * time.Second
	// agentCheck is how often a session nobody is attached to any more is asked
	// whether its agent still runs.
	agentCheck = 30 * time.Second
	// reattachWait bounds how long Manager.Reattach waits for its attempt.
	reattachWait = 10 * time.Second
)

// client is the process a session is seen through, with its PTY: the abduco
// attach client, or the agent itself in an ephemeral session.
type client struct {
	cmd  *exec.Cmd
	ptmx *os.File
	// out is where pump reads the child's output: a reader started before the
	// child (ptyrun, #415), or ptmx itself in tests that build a Session directly.
	out io.Reader
	// trim removes abduco's attach preamble; nil for an ephemeral session,
	// which has no abduco in front of it. Only pump touches it.
	trim  *preambleTrimmer
	since time.Time
	// gone closes when the process has been waited for; err is Wait's answer.
	gone chan struct{}
	err  error
}

func newClient(cmd *exec.Cmd, ptmx *os.File, out io.Reader, abduco bool) *client {
	c := &client{cmd: cmd, ptmx: ptmx, out: out, since: time.Now(), gone: make(chan struct{})}
	if abduco {
		c.trim = &preambleTrimmer{}
	}
	go func() {
		c.err = cmd.Wait()
		close(c.gone)
	}()
	return c
}

// ended reports that the process has been waited for, so its pid may be another's.
func (c *client) ended() bool {
	select {
	case <-c.gone:
		return true
	default:
		return false
	}
}

// signal sends sig to the client's whole process group. creack/pty forces Setsid,
// so the child leads its own group: this reaches its children (e.g. claude's MCP
// subprocesses) without ever touching the daemon.
func (c *client) signal(sig syscall.Signal) error {
	if c.ended() {
		return os.ErrProcessDone
	}
	return syscall.Kill(-c.cmd.Process.Pid, sig)
}

// drop ends a client that never became the session's. Its output is read to the
// end: ptyrun's reader waits for a consumer once it is far enough ahead.
func (c *client) drop() {
	_ = c.signal(syscall.SIGKILL)
	_ = c.ptmx.Close()
	go func() { _, _ = io.Copy(io.Discard, c.out) }()
}

// tty is the PTY to write to and size, nil while there is none (a session
// restored from a record, or a detached one).
func (s *Session) tty() *os.File {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ptmx
}

func (s *Session) setReattach(word string) {
	s.mu.Lock()
	s.reattach = word
	s.mu.Unlock()
}

// noMoreClients makes the session refuse every later client, and ends one an
// attempt has started but not handed over yet.
func (s *Session) noMoreClients() {
	s.mu.Lock()
	s.ending = true
	c := s.trying
	s.mu.Unlock()
	if c != nil {
		c.drop()
	}
}

// adopt makes c the session's client: the one place a session goes from detached
// to live. False when the session is ending.
func (s *Session) adopt(c *client) bool {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	s.mu.Lock()
	s.trying = nil
	if s.ending {
		s.mu.Unlock()
		return false
	}
	s.markGap(c)
	s.client, s.cmd, s.ptmx = c, c.cmd, c.ptmx
	s.status, s.reattach = statusLive, ""
	s.pumpFinished = false
	now := time.Now()
	s.settleUntil = now.Add(stateSettle) // as after a restart: our own repaint can read as work
	s.muteActivity(now)
	rows, cols := s.rows, s.cols
	s.mu.Unlock()
	_ = setPTYSize(c.ptmx, rows, cols) // the page can have been resized since the attempt began
	go s.pump(c)
	go s.reap(c)
	return true
}

// markGap ends the scrollback of the last client and says what is missing before
// c's: abduco keeps nothing of what the agent prints with no client on it. CAN
// ends a sequence that the loss cut in half. The caller holds mu.
func (s *Session) markGap(c *client) {
	s.rb.append([]byte("\x18\x1b[0m\r\n[CuliBox lost this terminal for " + lostFor(c.since.Sub(s.lostAt)) +
		". Anything printed in that time is not shown.]\r\n"))
}

// lostFor is a duration for a person, at least "1 s".
func lostFor(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", max(1, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d%time.Hour < time.Minute:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
}

// lastWords keeps what c read of an agent that ended before c was the session's.
// A client that never reached the session has only its own error to say.
func (s *Session) lastWords(c *client) {
	defer c.ptmx.Close()
	said := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(c.out)
		said <- b
	}()
	var b []byte
	select {
	case b = <-said: // at once: c has ended, and abduco's client has no children
	case <-time.After(time.Second): // something else holds the terminal: the session ends without them
	}
	rest, ok := bytes.CutPrefix(b, []byte(attachPreamble))
	if !ok {
		return
	}
	s.mu.Lock()
	s.markGap(c)
	s.rb.append(bytes.TrimPrefix(rest, []byte(attachHome)))
	s.cond.Broadcast()
	s.mu.Unlock()
}

// askAttach is one request for an attempt (Manager.Reattach); reply has room for
// its answer.
type askAttach struct{ reply chan error }

// Reattach asks for one attempt now, and waits for it: nil when the session is
// live, ErrReattachFailed when the agent runs and there is still no client,
// ErrNotLive when the agent has ended.
func (m *Manager) Reattach(id string) error {
	m.mu.Lock()
	s := m.sessions[id]
	m.mu.Unlock()
	switch {
	case s == nil:
		return ErrNoSession
	case s.Exited():
		return ErrNotLive
	case s.asks == nil || s.isLive():
		return nil
	}
	ask := askAttach{reply: make(chan error, 1)}
	late := time.After(reattachWait)
	select {
	case s.asks <- ask:
	case <-s.done:
		return ErrNotLive
	case <-late:
		return ErrReattachFailed
	}
	select {
	case err := <-ask.reply:
		return err
	case <-s.done:
		return ErrNotLive
	case <-late:
		return ErrReattachFailed
	}
}

// stopping reports that the daemon releases its clients: no new one from here on.
func (m *Manager) stopping() bool { return m.shuttingDown.Load() || m.detaching.Load() }

// watchClient keeps the session on a client until it is over: it returns once
// Done is closed.
func (m *Manager) watchClient(s *Session) {
	tries := 0
	var logged *client // whose end the log has
	for {
		select {
		case <-s.done:
			s.mu.Lock()
			c := s.client
			s.mu.Unlock()
			switch {
			case m.backend == nil || c == nil || !c.ended() || !m.unexpected(s):
			case c == logged:
				log.Printf("session %s: its agent has ended while no terminal client was attached", s.ID)
			default:
				m.logLost(s, c, "the agent has ended")
			}
			return
		case a := <-s.asks:
			a.reply <- nil
		case c := <-s.lost:
			if s.appOpen != nil { // G6: a restart cannot recover an app's Open session, so it ends now
				_ = m.KillAs(s.ID, "culibox")
				continue
			}
			if m.unexpected(s) {
				m.logLost(s, c, "the agent is still running")
				logged = c
			}
			m.reconnect(s, c, &tries)
		}
	}
}

// unexpected reports that CuliBox itself did not end the session or its client:
// with an End, or on its own way out.
func (m *Manager) unexpected(s *Session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.ending && !m.stopping()
}

func (m *Manager) logLost(s *Session, c *client, agent string) {
	log.Printf("session %s: its terminal client ended (%s); %s", s.ID, c.cmd.ProcessState, agent)
}

// reconnect gives a session that lost client c a new one. It returns when the
// session is live again or over; tries counts the attempts since the last client
// that lasted clientStable.
func (m *Manager) reconnect(s *Session, c *client, tries *int) {
	if time.Since(c.since) >= m.clientStable {
		*tries = 0
	}
	first := *tries
	var last error
	said := false
	for {
		var next, check <-chan time.Time
		switch {
		case m.stopping():
			// Only the end of the session is waited for; an ask is refused by attachAgain.
		case *tries < len(m.reattachIn):
			s.setReattach(ReattachTrying)
			next = time.After(m.reattachIn[*tries])
		default:
			s.setReattach(ReattachFailed)
			if !said {
				said = true
				log.Printf("session %s: not attached again after %s (%v); its agent is still running", s.ID, attempts(*tries), last)
			}
			check = time.After(m.agentCheck)
		}
		var ask *askAttach
		select {
		case <-s.done:
			return
		case <-check:
			if m.backend.InnerGone(s.ID) {
				s.agentEnded()
				return
			}
			continue
		case <-next:
			*tries++
		case a := <-s.asks:
			ask = &a
		}
		err := m.attachAgain(s)
		switch {
		case err == nil && ask == nil:
			log.Printf("session %s: attached again after %s", s.ID, attempts(*tries-first))
		case err == nil:
			log.Printf("session %s: attached again on request", s.ID)
		case errors.Is(err, ErrNotLive):
		default:
			last, err = err, ErrReattachFailed
		}
		if ask != nil {
			ask.reply <- err
		}
		if err == nil || errors.Is(err, ErrNotLive) {
			return
		}
	}
}

func attempts(n int) string {
	if n == 1 {
		return "1 attempt"
	}
	return fmt.Sprintf("%d attempts", n)
}

// attachAgain makes one attempt: nil when the session is live on a new client,
// ErrNotLive when it is over, anything else when the agent runs on without one.
func (m *Manager) attachAgain(s *Session) error {
	c, err := m.startClient(s)
	if err != nil {
		return err
	}
	settled := time.NewTimer(m.clientSettle)
	defer settled.Stop()
	select {
	case <-settled.C:
	case <-s.done:
		c.drop()
		return ErrNotLive
	case <-c.gone:
	}
	if c.ended() { // also when both were ready
		s.mu.Lock()
		s.trying = nil
		s.mu.Unlock()
		if m.backend.InnerGone(s.ID) {
			s.lastWords(c)
			s.agentEnded()
			return ErrNotLive
		}
		c.drop()
		return fmt.Errorf("the client ended at once (%s)", c.cmd.ProcessState)
	}
	if !s.adopt(c) {
		c.drop()
		return ErrNotLive
	}
	s.ForceRedraw()
	return nil
}

// startClient starts an attach client and records it as the session's s.trying,
// so that an End or a shutdown from then on ends it. attachMu holds a shutdown
// back until that record is there: DetachAll must find every client.
func (m *Manager) startClient(s *Session) (*client, error) {
	m.attachMu.RLock()
	defer m.attachMu.RUnlock()
	if m.stopping() {
		return nil, errors.New("CuliBox is stopping")
	}
	s.mu.Lock()
	ending, rows, cols := s.ending, s.rows, s.cols
	s.mu.Unlock()
	if ending {
		return nil, ErrNotLive
	}
	if m.backend.InnerGone(s.ID) {
		s.agentEnded()
		return nil, ErrNotLive
	}
	cmd, ptmx, out, err := m.backend.Attach(s.ID, rows, cols)
	if err != nil {
		return nil, err
	}
	c := newClient(cmd, ptmx, out, true)
	c.trim.home = true // the page still shows the screen (attachHome)
	s.mu.Lock()
	ending = s.ending
	if !ending {
		s.trying = c
	}
	s.mu.Unlock()
	if ending {
		c.drop()
		return nil, ErrNotLive
	}
	return c, nil
}

// agentEnded finishes a session whose agent ended while nothing was attached to
// it. When that was is not known, so the row shows no age.
func (s *Session) agentEnded() {
	s.mu.Lock()
	s.status, s.exited, s.reattach = statusExited, true, ""
	s.exitAt, s.exitGuessed = time.Now(), true
	s.mu.Unlock()
	s.finalize()
}

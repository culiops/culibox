package session

import (
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/launcher"
)

// ErrReopenRunning refuses a second "Reopen all" while one is still going.
var ErrReopenRunning = errors.New("stopped sessions are already being reopened")

// reopenParallel is how many sessions reopen at once after the first. The first
// runs alone. A single VM start does not depend on that: the lock in
// vm.EnsureRunning (internal/boxvm/vm.go) guarantees it, whichever boxed item
// is reached first.
const reopenParallel = 2

// ReopenStatus is the state of the current or last "Reopen all" run. Every row
// counts once: a top-level session and each stopped shell that comes back with
// it. A row that drops out of the run (the user restarted or removed it
// meanwhile, the daemon is shutting down, or its parent failed so it was never
// tried) leaves Total, so a finished run has Total == Reopened + Failed + Waiting.
// Waiting are the rows that open by themselves later (Info.ReopenAt).
type ReopenStatus struct {
	Running  bool `json:"running"`
	Total    int  `json:"total"`
	Reopened int  `json:"reopened"`
	Failed   int  `json:"failed"`
	Waiting  int  `json:"waiting,omitempty"`
}

// ReopenState is the state of the current or last run (zero before the first).
func (m *Manager) ReopenState() ReopenStatus {
	m.reopenMu.Lock()
	defer m.reopenMu.Unlock()
	return m.reopen
}

// ReopenStopped restarts every stopped session, oldest first, in the
// background, and returns how many it queued (0 is not an error). Only the
// top-level stopped sessions are queued: the stopped shells of a stopped parent
// come back with it (see reopenShells), and ended rows are left alone. It
// refuses while the store is locked (nothing spawned, nothing marked) and while
// an earlier run is still going. actor is who asked, as Restart takes it: every
// restart of the run (shells included) audits it.
func (m *Manager) ReopenStopped(actor string) (int, error) {
	m.mu.Lock()
	locked := m.storeLocked
	m.mu.Unlock()
	if locked != nil && locked() {
		return 0, launcher.ErrStoreLocked
	}

	m.reopenMu.Lock()
	defer m.reopenMu.Unlock()
	if m.reopen.Running {
		return 0, ErrReopenRunning
	}
	items := m.queueStopped()
	if len(items) == 0 {
		return 0, nil
	}
	for i := range items {
		items[i].actor = actor
	}
	total := 0
	for _, it := range items {
		total += 1 + it.shells
	}
	m.reopen = ReopenStatus{Running: true, Total: total}
	go m.runReopen(items)
	return len(items), nil
}

// reopenItem is one queued stopped session; shells is how many of its stopped
// shells were found at queue time (they come back with it and count in Total).
type reopenItem struct {
	id      string
	s       *Session
	created time.Time
	shells  int
	actor   string // who asked for the run, for each restart's audit rows
}

// queueStopped marks and returns the top-level stopped sessions, oldest first.
// reopenMu is held; m.mu is taken inside it.
func (m *Manager) queueStopped() []reopenItem {
	var items []reopenItem
	m.mu.Lock()
	for id, s := range m.sessions {
		s.mu.Lock()
		stopped, created := s.stopped, s.Created
		s.mu.Unlock()
		if !stopped {
			continue
		}
		if p := m.parentLocked(s.parentOf()); p != nil {
			p.mu.Lock()
			shell := p.stopped
			p.mu.Unlock()
			if shell {
				continue // comes back with its parent
			}
		}
		s.mu.Lock()
		s.reopening, s.reopenErr = true, nil
		s.dropWaitLocked() // this run tries it now
		s.mu.Unlock()
		items = append(items, reopenItem{id: id, s: s, created: created})
	}
	// A stopped shell of a queued item comes back with it: count it.
	for i := range items {
		for _, c := range m.sessions {
			c.mu.Lock()
			stopped := c.stopped
			c.mu.Unlock()
			if stopped && m.parentLocked(c.parentOf()) == items[i].s {
				items[i].shells++
			}
		}
	}
	m.mu.Unlock()
	slices.SortFunc(items, func(a, b reopenItem) int {
		if c := a.created.Compare(b.created); c != 0 {
			return c
		}
		return strings.Compare(a.id, b.id)
	})
	return items
}

// runReopen is the background run: the first item alone, then the rest at most
// reopenParallel at a time, in order.
func (m *Manager) runReopen(items []reopenItem) {
	defer func() {
		m.reopenMu.Lock()
		m.reopen.Running = false
		m.reopenMu.Unlock()
	}()
	m.reopenOne(items[0])
	var wg sync.WaitGroup
	sem := make(chan struct{}, reopenParallel)
	for _, it := range items[1:] {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			m.reopenOne(it)
		}()
	}
	wg.Wait()
}

// reopenOne restarts one queued session and records the outcome. A session
// restarted by hand at the same moment, already gone, or not started because
// the daemon is shutting down, drops out of Total (with its shells) rather than
// count as a success or a failure. The shells that come back with it are
// counted by what reopenShells did; a failed session's shells were never tried
// and drop out.
func (m *Manager) reopenOne(it reopenItem) {
	if m.shuttingDown.Load() {
		m.reopenSkip(it)
		return
	}
	_, kids, err := m.restartCounted(it.id, nil, it.actor, nil)
	if err == nil {
		// The old row is gone; its flags went with it.
		m.reopenCount(func(st *ReopenStatus) {
			st.Reopened += 1 + kids.reopened
			st.Failed += kids.failed
			st.Waiting += kids.waiting
			st.Total += kids.reopened + kids.failed + kids.waiting - it.shells
		})
		return
	}
	if notThisReopens(err) {
		m.reopenSkip(it)
		return
	}
	waits := m.setReopenFailed(it.id, it.s, it.actor, err)
	m.reopenCount(func(st *ReopenStatus) {
		if waits {
			st.Waiting++
		} else {
			st.Failed++
		}
		st.Total -= it.shells
	})
}

// notThisReopens: someone else is restarting the row or has, or it is gone.
func notThisReopens(err error) bool {
	return errors.Is(err, ErrRestarting) || errors.Is(err, ErrNoSession) || errors.Is(err, ErrNotExited)
}

// ReopenWaitError is Restart's answer for a stopped session whose folder is closed
// until At: it is not started now, and opens by itself then.
type ReopenWaitError struct {
	At  time.Time
	Err error // the refusal
}

func (e *ReopenWaitError) Error() string {
	return e.Err.Error() + " This session opens by itself then."
}
func (e *ReopenWaitError) Unwrap() error { return e.Err }

// setReopenFailed records on a stopped row why it could not be reopened, and logs
// the raw error: the row keeps the error value, the web layer decides what of it
// may be shown.
//
// When the folder is only closed until write credentials expire (box.HeldError), the
// person has nothing to do and has asked for the session already: the row is opened
// then (reopenHeld), and waits is true. The wait is in memory: after a restart of
// CuliBox the row is a stopped one like any other.
func (m *Manager) setReopenFailed(id string, s *Session, actor string, err error) (waits bool) {
	log.Printf("reopen %s: %v", id, err)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reopening, s.reopenErr = false, err
	s.dropWaitLocked()
	var held *box.HeldError
	if !errors.As(err, &held) || s.ended {
		return false
	}
	s.reopenAt = held.Until
	m.waitLocked(id, s, actor, held.Until)
	return true
}

// waitLocked calls reopenHeld when `at` is near, or after reopenHeldStep to look again.
// s.mu is held.
func (m *Manager) waitLocked(id string, s *Session, actor string, at time.Time) {
	d := min(max(time.Until(at), reopenHeldMin), reopenHeldStep)
	s.reopenTimer = time.AfterFunc(d, func() { m.reopenHeld(id, s, actor, at) })
}

// reopenHeldStep: a timer does not go on while the machine sleeps, so a long wait looks
// at the clock on the way. A var for its test.
var reopenHeldStep = 30 * time.Second

// wallEnd is `at` as the clock on the wall will show it, with `left` still to go by the
// machine's own clock: after a sleep that one is behind, and what is held until `at`
// goes by it.
func wallEnd(at, now time.Time, left time.Duration) time.Time {
	if end := now.Round(0).Add(left); end.Sub(at.Round(0)).Abs() > time.Second {
		return end
	}
	return at
}

// reopenHeldMin is the shortest wait for the end of a hold, so an end that has
// passed already cannot make the tries follow each other without a pause.
const reopenHeldMin = 200 * time.Millisecond

// dropWaitLocked: the row no longer opens by itself. s.mu is held.
func (s *Session) dropWaitLocked() {
	if s.reopenTimer != nil {
		s.reopenTimer.Stop()
	}
	s.reopenAt, s.reopenTimer = time.Time{}, nil
}

// notReopening: what marked the row as reopening leaves it to somebody else.
func (s *Session) notReopening() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reopening = false
}

// reopenHeld opens a row that waited until `at`, by the same way and past the same
// checks as any reopen: a folder that is closed again makes it wait again. Rows that
// wait for the same moment go reopenParallel at a time.
func (m *Manager) reopenHeld(id string, s *Session, actor string, at time.Time) {
	s.mu.Lock()
	mine := s.reopenAt.Equal(at) && !s.reopening // else a later wait, a run, or nobody
	early := mine && time.Until(at) > 0
	switch {
	case early:
		m.waitLocked(id, s, actor, at)
	case mine:
		// reopenAt stays: the row still opens by itself, now.
		s.reopenTimer, s.reopening, s.reopenErr = nil, true, nil
	}
	s.mu.Unlock()
	if !mine || early {
		return
	}
	m.heldSem <- struct{}{}
	defer func() { <-m.heldSem }()
	if m.stopping() {
		return
	}
	_, _, err := m.restartCounted(id, nil, actor, nil)
	switch {
	case err == nil:
	case notThisReopens(err):
		s.mu.Lock()
		s.reopening = false
		s.dropWaitLocked()
		s.mu.Unlock()
	default:
		m.setReopenFailed(id, s, actor, err)
	}
}

// reopenSkip takes an item that will not be tried (or was not this run's to
// try) out of the run: not reopening, no error, not counted.
func (m *Manager) reopenSkip(it reopenItem) {
	it.s.notReopening()
	m.reopenCount(func(st *ReopenStatus) { st.Total -= 1 + it.shells })
}

func (m *Manager) reopenCount(f func(*ReopenStatus)) {
	m.reopenMu.Lock()
	f(&m.reopen)
	m.reopenMu.Unlock()
}

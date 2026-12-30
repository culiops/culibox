package session

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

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
// tried) leaves Total, so a finished run has Total == Reopened + Failed.
type ReopenStatus struct {
	Running  bool `json:"running"`
	Total    int  `json:"total"`
	Reopened int  `json:"reopened"`
	Failed   int  `json:"failed"`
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
			st.Total += kids.reopened + kids.failed - it.shells
		})
		return
	}
	if errors.Is(err, ErrRestarting) || errors.Is(err, ErrNoSession) || errors.Is(err, ErrNotExited) {
		m.reopenSkip(it)
		return
	}
	m.setReopenFailed(it.id, it.s, err)
	m.reopenCount(func(st *ReopenStatus) {
		st.Failed++
		st.Total -= it.shells
	})
}

// reopenSkip takes an item that will not be tried (or was not this run's to
// try) out of the run: not reopening, no error, not counted.
func (m *Manager) reopenSkip(it reopenItem) {
	it.s.mu.Lock()
	it.s.reopening = false
	it.s.mu.Unlock()
	m.reopenCount(func(st *ReopenStatus) { st.Total -= 1 + it.shells })
}

func (m *Manager) reopenCount(f func(*ReopenStatus)) {
	m.reopenMu.Lock()
	f(&m.reopen)
	m.reopenMu.Unlock()
}

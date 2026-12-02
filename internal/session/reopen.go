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
// runs alone: on a Mac it is the one that starts the VM.
const reopenParallel = 2

// ReopenStatus is the state of the current or last "Reopen all" run. A session
// that drops out of the run (the user restarted or removed its row meanwhile)
// leaves Total, so a finished run has Total == Reopened + Failed.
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
// come back with it (see carryShellsTo), and ended rows are left alone. It
// refuses while the store is locked (nothing spawned, nothing marked) and while
// an earlier run is still going.
func (m *Manager) ReopenStopped() (int, error) {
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
	m.reopen = ReopenStatus{Running: true, Total: len(items)}
	go m.runReopen(items)
	return len(items), nil
}

// reopenItem is one queued stopped session.
type reopenItem struct {
	id      string
	s       *Session
	created time.Time
}

// queueStopped marks and returns the top-level stopped sessions, oldest first.
// reopenMu is held; m.mu is taken inside it.
func (m *Manager) queueStopped() []reopenItem {
	var items []reopenItem
	m.mu.Lock()
	for id, s := range m.sessions {
		s.mu.Lock()
		stopped, parent, created := s.stopped, s.ParentID, s.Created
		s.mu.Unlock()
		if !stopped {
			continue
		}
		if p := m.sessions[parent]; parent != "" && p != nil {
			p.mu.Lock()
			shell := p.stopped
			p.mu.Unlock()
			if shell {
				continue // comes back with its parent
			}
		}
		s.mu.Lock()
		s.reopening, s.reopenErr = true, ""
		s.mu.Unlock()
		items = append(items, reopenItem{id, s, created})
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
// restarted by hand at the same moment, or already gone, drops out of Total
// rather than count as a success or a failure.
func (m *Manager) reopenOne(it reopenItem) {
	_, err := m.restart(it.id, "")
	if err == nil {
		// The old row is gone; its flags went with it.
		m.reopenCount(func(st *ReopenStatus) { st.Reopened++ })
		return
	}
	skipped := errors.Is(err, ErrRestarting) || errors.Is(err, ErrNoSession) || errors.Is(err, ErrNotExited)
	it.s.mu.Lock()
	it.s.reopening = false
	if !skipped {
		it.s.reopenErr = err.Error()
	}
	it.s.mu.Unlock()
	if skipped {
		m.reopenCount(func(st *ReopenStatus) { st.Total-- })
		return
	}
	m.reopenCount(func(st *ReopenStatus) { st.Failed++ })
}

func (m *Manager) reopenCount(f func(*ReopenStatus)) {
	m.reopenMu.Lock()
	f(&m.reopen)
	m.reopenMu.Unlock()
}

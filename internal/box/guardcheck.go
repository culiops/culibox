package box

import (
	"context"
	"log"
	"slices"
)

// CheckGuards is one pass of the host-side check of #400: for each box that has
// sessions, it compares the host path of each checked mount nested in the box's
// workspace with the identity the box's bind was made on, and records the paths
// that no longer show that file (DroppedGuards). On Linux the kernel detaches a
// read-only bind nested in the workspace once its host path is replaced, moved
// aside or deleted, and the agent then writes the host's current file through
// the workspace. A mount outside the workspace (a context path) is not looked
// at: its bind keeps the old file whatever happens to the host path, so a save
// by rename there is routine and the box is still read-only (nestedBorn). A box is
// never stopped or changed here: it holds sessions, and ending them is not this
// check's call. Off Linux no identity is read on the host, so nothing is flagged.
//
// It makes no docker call, except one InspectMounts for a box with sessions that
// ensure did not create or reuse in this process (one adopted after a restart),
// to read its record; it is read once. A failed read is logged and retried on
// the next pass; a box the read shows has no record is not asked again.
// Nothing is statted or called while mu is held. Boxes are not re-listed: only
// those the manager counts sessions for are looked at, so an idle box costs
// nothing.
func (m *Manager) CheckGuards(ctx context.Context) {
	type job struct {
		name string
		ids  []bornID
		prev []string // what the last pass flagged for this box
	}
	var jobs []job
	var unread []string

	m.mu.Lock()
	ver := m.bornVer
	for name, n := range m.active {
		if n <= 0 {
			continue
		}
		if ids, ok := m.born[name]; ok {
			jobs = append(jobs, job{name, ids, slices.Clone(m.dropped[name])})
		} else {
			unread = append(unread, name)
		}
	}
	// A box without sessions is not flagged: its next spawn compares it and
	// recreates it.
	for name := range m.dropped {
		if m.active[name] <= 0 {
			delete(m.dropped, name)
		}
	}
	m.mu.Unlock()

	for _, name := range unread {
		if ctx.Err() != nil {
			return
		}
		// A failed read is logged and not stored: the next pass asks again. A
		// read that succeeds stores what it found, an empty record for a box with
		// none (an old box, no LabelFileIDs), so it is not asked again.
		_, _, labels, err := m.opts.Client.InspectMounts(ctx, name)
		if err != nil {
			log.Printf("box: %s: could not read its guard record, will retry: %v", name, err)
			continue
		}
		ids := nestedBorn(labels.FileIDs, labels.Workspace)
		m.mu.Lock()
		_, has := m.born[name]
		if !has && m.active[name] > 0 {
			m.born[name] = ids
		}
		m.mu.Unlock()
		if !has {
			jobs = append(jobs, job{name, ids, nil})
		}
	}

	for _, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		var dropped []string
		for _, b := range j.ids {
			changed, known := hostChanged(b.Host, b.ID)
			// A path that cannot be read now (permission, I/O) keeps what the last
			// pass said of it. An agent that makes the workspace unreadable must
			// not clear a warning by it, and an unreadable path is not a change.
			if (known && changed) || (!known && slices.Contains(j.prev, b.Host)) {
				dropped = append(dropped, b.Host)
			}
		}
		slices.Sort(dropped)
		dropped = slices.Compact(dropped)
		m.mu.Lock()
		// The box was remade, or its sessions ended, since this pass read it: the
		// answer is for a box that is gone, and the next pass asks again.
		if m.bornVer == ver && m.active[j.name] > 0 {
			if len(dropped) == 0 {
				delete(m.dropped, j.name)
			} else {
				m.dropped[j.name] = dropped
			}
		}
		m.mu.Unlock()
	}
}

// DroppedGuards is the host paths, sorted, that the last CheckGuards found no
// longer show the file box's bind was made on: nil when there are none. A copy.
func (m *Manager) DroppedGuards(box string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.dropped[box])
}

// setBorn records what box's checked binds were made on (see Manager.born).
func (m *Manager) setBorn(box string, ids []bornID) {
	if ids == nil {
		ids = []bornID{}
	}
	m.mu.Lock()
	m.born[box] = ids
	m.bornVer++
	m.mu.Unlock()
}

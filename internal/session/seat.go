package session

import (
	"slices"
	"strconv"
	"time"
)

// A session that is started again is a new one, with a new id: audit rows, broker
// tokens and the box are filed under the id, and an id is never issued twice
// (idfloor.go). What stays the same is its seat: the id and start time of the first
// session on it, handed on to each one that takes its place. A shell names its
// session by id and seat, and a page finds by the seat which session took whose place.

// seatOf is the seat of a session that takes nobody's place.
func seatOf(id string, created time.Time) string {
	return id + "@" + strconv.FormatInt(created.UnixMilli(), 10)
}

// metaSeat is a record's seat; one from before seats has its session's own.
func metaSeat(md sessionMeta, id string) string {
	if md.Seat != "" {
		return md.Seat
	}
	created, _ := metaCreated(md)
	return seatOf(id, created)
}

// parentLocked is the session that a shell with this link belongs to: the one with
// that id when it is on that seat, else the one that is on the seat now. A link from
// before seats is the id alone. m.mu is held.
func (m *Manager) parentLocked(id, seat string) *Session {
	if id == "" {
		return nil
	}
	if p := m.sessions[id]; p != nil && (seat == "" || p.seat == seat) {
		return p
	}
	if seat == "" {
		return nil
	}
	for _, p := range m.sessions {
		if p.seat == seat {
			return p
		}
	}
	return nil
}

// linkLocked is the link as it is now: what a caller read before its session was
// replaced leads to the new one. One that leads nowhere stays. m.mu is held.
func (m *Manager) linkLocked(id, seat string) (string, string) {
	if p := m.parentLocked(id, seat); p != nil {
		return p.ID, p.seat
	}
	return id, seat
}

// parentOf is s's link to the session it is a companion shell of.
func (s *Session) parentOf() (id, seat string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ParentID, s.parentSeat
}

// linkTo makes s a companion shell of the session with this id and seat.
func (s *Session) linkTo(id, seat string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ParentID, s.parentSeat = id, seat
}

// replaced is a session that another one took the place of. left: its record stays,
// without a row (keepLeftLocked).
type replaced struct {
	id          string
	left, asked bool
}

// handOverLocked gives sess, which the caller lists in this same critical section,
// the place of the ended sessions olds, the newest first: the seat, what they spent,
// and the shells beside them, running or not. Their rows are gone with it, so no list
// shows a shell without its session, or two sessions on one seat. It answers what the
// record is to be told (sidecar.handOver). m.mu is held; sess is not published yet.
func (m *Manager) handOverLocked(sess *Session, olds []*Session) (gone []replaced, shells []string) {
	for i, old := range olds {
		if i == 0 {
			sess.seat = old.seat
		}
		for id, c := range m.sessions {
			if pid, seat := c.parentOf(); c != old && pid == old.ID && (seat == "" || seat == old.seat) {
				c.linkTo(sess.ID, sess.seat)
				shells = append(shells, id)
			}
		}
		old.mu.Lock()
		ids, complete := slices.Clone(old.claudeSessionIDs), old.costComplete
		old.mu.Unlock()
		sess.inheritConversations(ids, complete)
		if m.sessions[old.ID] == old { // the person can have ended it meanwhile
			delete(m.sessions, old.ID)
		}
		r := replaced{id: old.ID, left: m.keepLeftLocked(old)}
		old.mu.Lock()
		r.asked = old.endAsked
		old.mu.Unlock()
		gone = append(gone, r)
	}
	return gone, shells
}

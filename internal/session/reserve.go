package session

import (
	"cmp"
	"errors"
	"log"
	"path/filepath"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/pastsessions"
)

// One conversation, one agent. A start that resumes a conversation claims it
// before anything slow happens and holds it until its session is published,
// which says itself what it is on from then on. Resume, Restart and Reopen all
// share this, since each goes through spawn.
//
// A box writes the conversation id CuliBox reads for it, so an id counts only in
// the place its session works in, and only while that session runs. Ids are
// compared without their case: a disk that ignores it has one transcript for both.

// ErrConversationBusy refuses a start of a conversation that another start has
// claimed and not published yet.
var ErrConversationBusy = errors.New("This conversation is being started already. Wait a moment, then try again.")

// OpenError refuses a start of a conversation that an agent is on already.
// SessionID is the session it is open in, "" when that is no session of this
// CuliBox: a terminal, or another CuliBox. The page links to the one it names.
// Left: that session has ended, and its agent may still run in its box
// (leftagent.go); SessionID is "" when its row is gone.
type OpenError struct {
	SessionID string
	Left      bool
}

func (e *OpenError) Error() string {
	switch {
	case e.Left && e.SessionID != "":
		return "The last session of this conversation has ended, but CuliBox cannot tell whether its agent still runs in the box. End that session, then resume it from Past sessions."
	case e.Left:
		return "CuliBox cannot tell whether the last agent of this conversation still runs in its box. Try again in a moment. If this stays, end the other sessions in that box: it stops when it is not used."
	}
	if e.SessionID != "" {
		return "This conversation is open in another CuliBox session. End it there, then try again."
	}
	return "This conversation is open in another window or terminal. End it there, then try again."
}

// claim is one start's hold on conversation id at places. m.mu guards places,
// moving and membership in m.claims. A nil claim, a new conversation's, holds nothing.
type claim struct {
	m      *Manager
	id     string
	places []pastsessions.Place
	moving bool // its chat is on the way to another folder, for this very start
}

// at reports whether the claim covers p.
func (c *claim) at(p pastsessions.Place) bool {
	if c == nil {
		return false
	}
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	return slices.Contains(c.places, p)
}

// placesOf is every place a conversation of project in cwd can be in under
// account: both names of the combined account are one. For a box that is where a
// box of the project's own keeps it; what the box really mounts is known after
// Wrap (claim.extend). It resolves cwd, so not under m.mu.
func (m *Manager) placesOf(runtime, cwd, acct, project string) []pastsessions.Place {
	names := []string{m.canonicalAccount(acct)}
	if alias := m.personalAlias(); alias != "" && (names[0] == "" || names[0] == account.Default) {
		names = append(names, alias)
	}
	var places []pastsessions.Place
	if runtime != config.RuntimeBox {
		for _, n := range names {
			places = append(places, pastsessions.HostPlace(n))
		}
		return places
	}
	m.mu.Lock()
	boxes := m.boxes
	m.mu.Unlock()
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	ws := boxMountOf(cwd)
	for _, n := range names {
		if key := derivedTranscriptKey(boxes, ws, n, project); key != "" {
			places = append(places, pastsessions.BoxPlace(key))
		}
	}
	return places
}

// place is where the session's conversations are kept; "" for a box from before
// the conversations folders, which keeps them in its home. m.mu or s.mu is held
// once the session is published.
func (s *Session) place() pastsessions.Place {
	if s.Runtime == config.RuntimeBox {
		if s.transcriptKey == "" {
			return ""
		}
		return pastsessions.BoxPlace(s.transcriptKey)
	}
	acct := s.Account
	if s.canonAccount != nil {
		acct = s.canonAccount(acct)
	}
	return pastsessions.HostPlace(acct)
}

// mountPlace is what box name's agent keeps its conversations in, for a claim:
// the folder of key, or without one the box's own home, which is no place of the
// record.
func mountPlace(name, key string) pastsessions.Place {
	if key == "" {
		return pastsessions.Place("home:" + name)
	}
	return pastsessions.BoxPlace(key)
}

// conversationLocked is the conversation the session is on now: the one its
// agent's registry named last, and until it names one what the session was
// started on. s.mu is held.
func (s *Session) conversationLocked() string {
	return cmp.Or(s.claudeSessionID, s.resumeAsked, s.givenID)
}

// lastConversationLocked is the conversation a Restart of the session goes on
// with: the one its agent named last, or without one, as when it ended first, the
// one the host started it on. s.mu is held.
func (s *Session) lastConversationLocked() string { return cmp.Or(s.claudeSessionID, s.givenID) }

func (s *Session) lastConversation() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastConversationLocked()
}

// claimConversation reserves conversation id at places for one start. An
// OpenError or ErrConversationBusy says who has it. configDir is the config
// folder a Host start reads as far as it is known, whose registry then has a say
// too. The files are read after the claim is in place, with no lock held.
func (m *Manager) claimConversation(places []pastsessions.Place, id, configDir string) (*claim, error) {
	c := &claim{m: m, id: id}
	if err := c.extend(places...); err != nil {
		return nil, err
	}
	dirs := []string{configDir}
	if slices.Contains(places, pastsessions.HostPlace("")) {
		dirs = append(dirs, m.personalDir())
	}
	if err := m.openElsewhere(id, dirs...); err != nil {
		c.release()
		return nil, err
	}
	return c, nil
}

// extend adds places to the claim, the one Wrap really mounted for a box: two
// projects can share a live box, which mounts the first one's folder. An error
// leaves the claim as it was, and the start must not go on.
func (c *claim) extend(places ...pastsessions.Place) error {
	if c == nil {
		return nil
	}
	c.m.askAgents(places)
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	if err := c.m.inUseLocked(places, c.id, c); err != nil {
		return err
	}
	c.places = append(c.places, places...)
	if !slices.Contains(c.m.claims, c) {
		c.m.claims = append(c.m.claims, c)
	}
	return nil
}

// askAgents reads what the live sessions at places are on now: an agent moves to
// another conversation by itself (its own /resume), which is otherwise seen at the
// next poll only.
func (m *Manager) askAgents(places []pastsessions.Place) {
	var live []string
	m.mu.Lock()
	for id, s := range m.sessions {
		s.mu.Lock()
		at := cmp.Or(s.place(), mountPlace(s.Box, ""))
		if s.status != statusExited && slices.Contains(places, at) {
			live = append(live, id)
		}
		s.mu.Unlock()
	}
	m.mu.Unlock()
	for _, id := range live {
		m.locate(id)
	}
}

// inUseLocked is why conversation id cannot start at one of places: an OpenError
// for a session that is on it, ErrConversationBusy for a claim other than self,
// nil when it is free. m.mu is held. What Claude Code's registry says of Host is
// openElsewhere's.
func (m *Manager) inUseLocked(places []pastsessions.Place, id string, self *claim) error {
	for sid, s := range m.sessions {
		s.mu.Lock()
		has := s.status != statusExited && strings.EqualFold(s.conversationLocked(), id)
		at := s.place()
		if at == "" {
			at = mountPlace(s.Box, "")
		}
		s.mu.Unlock()
		if has && slices.Contains(places, at) {
			return &OpenError{SessionID: sid}
		}
	}
	for _, o := range m.claims {
		if o != self && strings.EqualFold(o.id, id) && slices.ContainsFunc(places, func(p pastsessions.Place) bool { return slices.Contains(o.places, p) }) {
			return ErrConversationBusy
		}
	}
	return nil
}

// release gives the conversation back. Only the first call does anything.
func (c *claim) release() {
	if c == nil {
		return
	}
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	c.releaseLocked()
}

// releaseLocked is release under m.mu: at publication, so that the session has
// the conversation at the moment the claim no longer does.
func (c *claim) releaseLocked() {
	if c != nil {
		c.m.claims = slices.DeleteFunc(c.m.claims, func(o *claim) bool { return o == c })
	}
}

// openElsewhere is an OpenError when a live process has conversation id open in
// one of configDirs, as Claude Code's own registry there says: a terminal,
// another CuliBox, or a session of this one that moved to it since the last poll.
// An entry that cannot be read is logged and stops nothing. Not under m.mu.
func (m *Manager) openElsewhere(id string, configDirs ...string) error {
	m.mu.Lock()
	procStart := m.procStart
	m.mu.Unlock()
	for _, dir := range configDirs {
		if dir == "" {
			continue
		}
		byPid, known := registrySessions(dir, procStart)
		if !known {
			log.Printf("session: Claude Code's list of open conversations in %q cannot be read in full: one open in a terminal may not be seen", dir)
		}
		for _, sid := range byPid {
			if strings.EqualFold(sid, id) {
				return &OpenError{}
			}
		}
	}
	return nil
}

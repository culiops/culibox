package session

import (
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/pastsessions"
)

// What CuliBox sees of a boxed session is its docker client, and the agent can
// outlive that one: a crash, a kill or a restart of docker ends the client and
// not always the agent. So an ended boxed session keeps its conversation until
// its agent is known to have ended (Session.agentGone). Its exit ends the agent.
// Where that got no answer, the next start of the conversation asks again, and is
// refused as long as there is none.

// endAgentLimit bounds one try to end an agent. The script in the box needs about
// 3 seconds for an agent that listens to no signal.
const endAgentLimit = 10 * time.Second

// endAgent ends the agent of boxed session s and reports whether it is known to
// have ended. asked: the user ends the session, so an agent that cannot be proven
// to be this session's is ended too, now and at every later try. Tries for one
// session wait for each other, and one that knows asks docker nothing. It takes
// up to twice endAgentLimit, so no lock may be held.
func (m *Manager) endAgent(s *Session, asked bool) bool {
	s.mu.Lock()
	s.endAsked = s.endAsked || asked
	s.mu.Unlock()
	s.endMu.Lock()
	defer s.endMu.Unlock()
	s.mu.Lock()
	gone, asked := s.agentGone, s.endAsked
	s.mu.Unlock()
	if gone {
		return true
	}
	m.mu.Lock()
	boxes := m.boxes
	m.mu.Unlock()
	if boxes == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), endAgentLimit)
	defer cancel()
	var err error
	if asked {
		err = boxes.KillSession(ctx, s.Box, s.ID)
		gone = err == nil
	} else {
		gone, err = boxes.EndSession(ctx, s.Box, s.ID)
	}
	if !gone {
		log.Printf("session %s: its agent may still run in box %s, so its conversation stays in use: %v", s.ID, s.Box, err)
		return false
	}
	s.mu.Lock()
	s.agentGone = true
	s.mu.Unlock()
	m.mu.Lock()
	m.left = slices.DeleteFunc(m.left, func(o *Session) bool { return o == s })
	m.mu.Unlock()
	return true
}

// endAgentAtExit is endAgent for a session whose process has ended. Host's agent
// is that process, and a shell has no conversation that a second one could join.
func (m *Manager) endAgentAtExit(s *Session) {
	s.mu.Lock()
	boxed := s.Runtime == config.RuntimeBox && s.Box != "" && s.agentKind
	s.mu.Unlock()
	if boxed {
		m.endAgent(s, false)
	}
}

// leftOnLocked reports whether ended session s was on conversation id at one of
// places and its agent may still run. s.mu is held.
func (s *Session) leftOnLocked(places []pastsessions.Place, id string) bool {
	if s.agentGone || s.Runtime != config.RuntimeBox || !s.agentKind || !strings.EqualFold(s.conversationLocked(), id) {
		return false
	}
	at := s.place()
	if at == "" {
		at = mountPlace(s.Box, "")
	}
	return slices.Contains(places, at)
}

// keepLeftLocked keeps s, which has just gone from m.sessions, while its agent may
// still run on a conversation. m.mu is held.
func (m *Manager) keepLeftLocked(s *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.boxes != nil && s.Runtime == config.RuntimeBox && s.agentKind && !s.agentGone && s.conversationLocked() != "" {
		m.left = append(m.left, s)
	}
}

// extendInBox is extend with the place box name really mounts, for a start that
// is about to run its agent there: an agent that an ended session left on the
// conversation is ended first, and an OpenError says that this is not known. The
// box is up by now, so docker answers if it ever does. Not under m.mu.
func (c *claim) extendInBox(place pastsessions.Place) error {
	if c == nil {
		return nil
	}
	if err := c.extend(place); err != nil {
		return err
	}
	for _, s := range c.leftAgents() {
		if c.m.endAgent(s, false) {
			continue
		}
		e := &OpenError{Left: true}
		if _, listed := c.m.Get(s.ID); listed {
			e.SessionID = s.ID
		}
		return e
	}
	return nil
}

// leftAgents is every ended session whose agent may still be on the claimed
// conversation. One that runs is never among them: its agent is not to be ended.
func (c *claim) leftAgents() []*Session {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	var left []*Session
	look := func(s *Session, ended bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if (ended || s.status == statusExited) && s.leftOnLocked(c.places, c.id) {
			left = append(left, s)
		}
	}
	for _, s := range c.m.sessions {
		look(s, false)
	}
	for _, s := range c.m.left { // ended or dropped, whatever their status last was
		look(s, true)
	}
	return left
}

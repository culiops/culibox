package session

import (
	"cmp"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
)

// The host's record of past conversations. An entry with launch facts starts
// again with one click, so the facts must be those of the start that made the
// conversation. The host knows them for a conversation that a person picked to
// resume. For any other it has only the id that the agent's own registry names,
// which a boxed agent writes: such an id never changes how a conversation that
// is recorded already was started, and takes its facts away when they are not
// the reporting session's. One without facts opens the form.
//
// Nothing here can stop a start, but for a resume that expects something.

// errResumeChanged refuses a resume whose project is not what the person saw.
var errResumeChanged = errors.New("The project changed while the session started. Try again.")

// SetPastSessions sets the record; nil records nothing. Before Reconcile.
func (m *Manager) SetPastSessions(st *pastsessions.Store) {
	m.pastMu.Lock()
	defer m.pastMu.Unlock()
	m.pastStore = st
}

// withPast runs f on the record, when there is one, with nobody else changing it.
// The combined account's Host entries are the default account's by then. f does no
// file work. The caller holds neither m.mu nor a session's mu; f may take both.
func (m *Manager) withPast(f func(*pastsessions.Store)) {
	m.pastMu.Lock()
	defer m.pastMu.Unlock()
	if m.pastStore == nil {
		return
	}
	if alias := m.personalAlias(); alias != "" {
		m.pastStore.Rekey(pastsessions.HostPlace(alias), pastsessions.HostPlace(""))
	}
	f(m.pastStore)
}

// listsConversations reports whether the sessions of program bin are past
// sessions one day: their conversation can be found and resumed.
func listsConversations(bin string) bool { return resumesConversation(bin) && keepsTranscript(bin) }

// startFacts is what a start of spec can reach, asked before the start reads
// anything of the project; nil when nobody will ask for it. A project saved while
// the session starts is then recorded as it was before, which can only open the
// form once too often. The error is a refusal: of a resume that expects other
// facts, or that has none to go by.
func (m *Manager) startFacts(spec launcher.SpawnSpec, plan resumePlan) (*LaunchFacts, error) {
	if !plan.demands() {
		m.pastMu.Lock()
		off := m.pastStore == nil
		m.pastMu.Unlock()
		br, ok := m.launcher.(BinResolver)
		if off || !ok || spec.Login || spec.ParentID != "" {
			return nil, nil
		}
		if bin, err := br.BinFor(spec); err != nil || !listsConversations(bin) {
			return nil, nil
		}
	}
	f, err := m.launchFacts(spec)
	switch {
	case err != nil && plan.demands():
		return nil, err
	case err != nil:
		return nil, nil // the start meets the same refusal, or goes on without facts
	case plan.Expect != nil && !plan.Expect.same(f):
		return nil, errResumeChanged
	}
	return &f, nil
}

// factsHold is the second look of a resume, right before it is audited and
// started: the project is still what startFacts said it was.
func (m *Manager) factsHold(spec launcher.SpawnSpec, plan resumePlan, was *LaunchFacts) error {
	if !plan.demands() {
		return nil
	}
	if now, err := m.launchFacts(spec); err != nil || !now.same(*was) {
		return errResumeChanged
	}
	return nil
}

// pastEntry is conversation sid of s for the record. ok is false when it is none
// that is listed: an app's, a login's, a companion shell's, a program's that
// resumes nothing, or one in an old box home.
func (m *Manager) pastEntry(s *Session, sid string) (e pastsessions.Entry, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.appOpen != nil || s.Login || s.ParentID != "" || !listsConversations(s.Bin) || s.place() == "" || sid == "" {
		return e, false
	}
	e = pastsessions.Entry{
		Place: s.place(), AgentSessionID: sid, Project: s.Agent, Cwd: s.Cwd, Workspace: s.workspace, Runtime: metaRuntime(sessionMeta{Runtime: s.Runtime}),
		CloneOf: s.CloneOf, Account: cmp.Or(m.canonicalAccount(s.Account), account.Default), Options: s.options,
		HostOwnLogin: s.HostOwnLogin, HostOwnActor: s.hostOwnActor, Launch: launchJSON(s.launch),
		Started: s.KnownStart(), LastActivity: s.lastActivityAt,
	}
	if s.nameGiven {
		e.Name = s.name
	}
	if len(s.claudeSessionIDs) > 1 {
		e.Started = time.Now() // not the session's first
	}
	if s.restoredEnded {
		e.LastActivity = s.exitAt
	}
	return e, true
}

func launchJSON(f *LaunchFacts) json.RawMessage {
	if f == nil || f.V != launchFactsV {
		return nil
	}
	b, err := json.Marshal(f)
	if err != nil {
		return nil
	}
	return b
}

// sameLaunch reports whether two entries were started with the same facts; no
// facts are the same as nothing.
func sameLaunch(a, b json.RawMessage) bool {
	var x, y LaunchFacts
	return len(a) > 0 && len(b) > 0 && json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && x.same(y)
}

// putPast records e, which is s's. Under withPast.
func putPast(st *pastsessions.Store, s *Session, e pastsessions.Entry) {
	if !st.Put(e) && !s.pastRefused {
		s.pastRefused = true
		log.Printf("past sessions: a conversation of session %s is not recorded: something of it is malformed or too large", s.ID)
	}
}

// recordReported records conversation sid, which the agent's registry names for
// s. New to its place, it is the session's own (a first one, /clear).
func (m *Manager) recordReported(s *Session, sid string) {
	m.withPast(func(st *pastsessions.Store) {
		e, ok := m.pastEntry(s, sid)
		if !ok {
			return
		}
		if old, known := st.Get(e.Place, sid); known {
			if sameLaunch(old.Launch, e.Launch) {
				return
			}
			old.Launch = nil
			e = old
		}
		putPast(st, s, e)
	})
}

// recordResumed records conversation sid that s was started to resume, where its
// transcript was seen. A person who picked it gave it s's facts. A Restart
// resumes what the ended row's agent reported (resumePlan.Row): it passes new
// facts on only from the facts of that row, so that restarting a session does not
// make another one's conversation its own.
func (m *Manager) recordResumed(s *Session, sid string, row *Session) {
	m.withPast(func(st *pastsessions.Store) {
		e, ok := m.pastEntry(s, sid)
		if !ok {
			return
		}
		if old, known := st.Get(e.Place, sid); known && row != nil && !sameLaunch(old.Launch, launchJSON(row.launch)) {
			old.Launch = nil
			e = old
		}
		e.Seen = true
		putPast(st, s, e)
	})
}

// recordRestored records the conversations that sessions.json knows and the
// record does not: from before there was a record, or lost with it. Whose they
// are is only what an agent once reported, so they get no facts.
func (m *Manager) recordRestored() {
	var restored []*Session
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.restored {
			restored = append(restored, s)
		}
	}
	m.mu.Unlock()
	m.withPast(func(st *pastsessions.Store) {
		for _, s := range restored {
			e, ok := m.pastEntry(s, s.claudeSID())
			if !ok {
				continue
			}
			if _, known := st.Get(e.Place, e.AgentSessionID); !known {
				e.Launch, e.Started = nil, s.KnownStart()
				putPast(st, s, e)
			}
		}
	})
}

// changePast runs f on the entry s's current conversation has, if any.
func (m *Manager) changePast(s *Session, f func(st *pastsessions.Store, p pastsessions.Place, sid string)) {
	m.withPast(func(st *pastsessions.Store) {
		s.mu.Lock()
		p, sid := s.place(), s.claudeSessionID
		s.mu.Unlock()
		if p != "" && sid != "" {
			f(st, p, sid)
		}
	})
}

// touchPast moves the last activity of s's conversation to the session's own.
func (m *Manager) touchPast(s *Session) {
	s.mu.Lock()
	at := s.lastActivityAt
	s.mu.Unlock()
	m.changePast(s, func(st *pastsessions.Store, p pastsessions.Place, sid string) { st.Touch(p, sid, at) })
}

// namePast gives s's conversation the name a person just gave s.
func (m *Manager) namePast(s *Session, name string) {
	m.changePast(s, func(st *pastsessions.Store, p pastsessions.Place, sid string) { st.SetName(p, sid, name) })
}

// seenPast records that the transcript of s's conversation is on disk.
func (m *Manager) seenPast(s *Session) {
	m.changePast(s, func(st *pastsessions.Store, p pastsessions.Place, sid string) { st.MarkSeen(p, sid) })
}

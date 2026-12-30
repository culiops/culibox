package session

import (
	"cmp"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
)

// The host's record of past conversations. An entry with launch facts starts
// again with one click, so the facts must be those of the start that made the
// conversation. The host knows them for a conversation it started a session on
// itself: one it gave its id, or one a person picked to resume (Session.givenID).
// Any other id is what the agent's own registry says. On Host that is good
// enough: such an agent runs as the person. A boxed agent can write any id
// there, so what it names is recorded as reported, without how it was started,
// and changes nothing that is recorded already. One without facts opens the form.
//
// Nothing here can stop a start, but for a resume that expects something.

// ErrResumeChanged refuses a resume whose project is not what the person saw.
// Nothing was started.
var ErrResumeChanged = errors.New("The project changed while the session started. Try again.")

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
		m.logNoFacts(spec.Agent)
		return nil, nil // the start meets the same refusal, or goes on without facts
	case plan.Expect != nil && !plan.Expect.same(f):
		return nil, ErrResumeChanged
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
		return ErrResumeChanged
	}
	return nil
}

// logNoFacts says once for each project that its conversations are recorded
// without facts. The cause can carry a path or a name: it is not in the line.
func (m *Manager) logNoFacts(project string) {
	m.pastMu.Lock()
	defer m.pastMu.Unlock()
	if !m.pastNoFacts[project] {
		if m.pastNoFacts == nil {
			m.pastNoFacts = map[string]bool{}
		}
		m.pastNoFacts[project] = true
		log.Printf("past sessions: what project %q can reach is not known, so its conversations ask before they go on", project)
	}
}

// vouched reports whether the host knows that s was started on conversation sid,
// or can believe its agent.
func (s *Session) vouched(sid string) bool { return s.Runtime != config.RuntimeBox || sid == s.givenID }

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
		CloneOf: s.CloneOf, Account: cmp.Or(m.canonicalAccount(s.Account), account.Default),
		Started: s.KnownStart(), LastActivity: s.lastActivityAt, Reported: !s.vouched(sid),
	}
	if !e.Reported {
		on := s.replyable
		e.Options, e.Replyable, e.HostOwnLogin, e.HostOwnActor, e.Launch = s.options, &on, s.HostOwnLogin, s.hostOwnActor, launchJSON(s.launch)
		e.HostAckSaved, e.HostAckKinds = s.hostAckSaved, s.hostAckKinds
	}
	if s.nameGiven {
		e.Name = s.name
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

// putPast records e, which is s's. Under withPast.
func putPast(st *pastsessions.Store, s *Session, e pastsessions.Entry) {
	if !st.Put(e) && !s.pastRefused {
		s.pastRefused = true
		log.Printf("past sessions: a conversation of session %s is not recorded: something of it is malformed or too large", s.ID)
	}
}

// addPast is putPast for what is only known from an agent, or from sessions.json:
// an entry that is there stays, unless it was reported and e was not.
func addPast(st *pastsessions.Store, s *Session, e pastsessions.Entry) {
	if old, known := st.Get(e.Place, e.AgentSessionID); !known || old.Reported {
		putPast(st, s, e)
	}
}

// recordStart records the conversation s was just started on. found says that its
// transcript was seen.
func (m *Manager) recordStart(s *Session, found bool) {
	m.withPast(func(st *pastsessions.Store) {
		if e, ok := m.pastEntry(s, s.givenID); ok {
			e.Seen = found
			putPast(st, s, e)
		}
	})
}

// recordReported records conversation sid, which the agent's registry names for s.
func (m *Manager) recordReported(s *Session, sid string) {
	s.mu.Lock()
	first := s.givenID == "" && len(s.claudeSessionIDs) < 2
	s.mu.Unlock()
	m.withPast(func(st *pastsessions.Store) {
		if e, ok := m.pastEntry(s, sid); ok {
			if sid != s.givenID && !first {
				e.Started = time.Now() // the session was on another one before
			}
			addPast(st, s, e)
		}
	})
}

// recordRestored records the conversations that sessions.json knows and the
// record does not: from before there was a record, or lost with it. Of two
// sessions started on one the later start counts.
func (m *Manager) recordRestored() {
	var restored []*Session
	m.mu.Lock()
	for _, s := range m.sessions {
		if s.restored {
			restored = append(restored, s)
		}
	}
	m.mu.Unlock()
	slices.SortFunc(restored, func(a, b *Session) int { return b.Created.Compare(a.Created) })
	m.withPast(func(st *pastsessions.Store) {
		for _, s := range restored {
			for _, sid := range []string{s.givenID, s.claudeSID()} {
				e, ok := m.pastEntry(s, sid)
				if !ok {
					continue
				}
				addPast(st, s, e)
				// The entry can be from when the name was not known to be given.
				if old, known := st.Get(e.Place, sid); known && old.Name == "" && e.Name != "" && (old.Reported || !e.Reported) {
					st.SetName(e.Place, sid, e.Name)
				}
			}
		}
	})
}

// changePast runs f on the entry of the conversation s is on, if it has one that
// is s's to change: a boxed agent can name another session's.
func (m *Manager) changePast(s *Session, f func(st *pastsessions.Store, p pastsessions.Place, sid string)) {
	m.withPast(func(st *pastsessions.Store) {
		s.mu.Lock()
		p, sid := s.place(), s.lastConversationLocked()
		s.mu.Unlock()
		if e, known := st.Get(p, sid); known && (e.Reported || s.vouched(sid)) {
			f(st, p, sid)
		}
	})
}

// unseen reports whether the ended Host session s was given conversation sid and
// no transcript of it was ever found: it may be one nobody wrote in, which Claude
// Code refuses to resume. The start looks for one (noTranscript); a box always
// does (boxedTranscriptPresent).
func (m *Manager) unseen(s *Session, sid string) bool {
	if s.Runtime == config.RuntimeBox || sid == "" || sid != s.givenID {
		return false
	}
	s.mu.Lock()
	p := s.place()
	s.mu.Unlock()
	seen := false
	m.withPast(func(st *pastsessions.Store) {
		e, _ := st.Get(p, sid)
		seen = e.Seen
	})
	return !seen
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

// replyPast records whether s's conversation takes replies from now on.
func (m *Manager) replyPast(s *Session, on bool) {
	m.changePast(s, func(st *pastsessions.Store, p pastsessions.Place, sid string) { st.SetReplyable(p, sid, on) })
}

// seenPast records that the transcript of s's conversation is on disk.
func (m *Manager) seenPast(s *Session) {
	m.changePast(s, func(st *pastsessions.Store, p pastsessions.Place, sid string) { st.MarkSeen(p, sid) })
}

package session

import (
	"errors"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
)

// PastChoice is what a person chose in New session for a past conversation. Where it
// ran (folder, tier, copy, account) is the server's: a request cannot say it.
// What is missing here is off, never as it was recorded: the form did not show it.
type PastChoice struct {
	Project      string // read when the conversation has no project of its own; else that one or ""
	Name         string
	Options      map[string]any
	Replyable    *bool
	HostDropsAck bool
	HostOwnLogin []string
}

// NeedsFormError refuses a start with one click: a person looks first. Reason is
// the row's.
type NeedsFormError struct{ Reason string }

func (e *NeedsFormError) Error() string { return e.Reason }

// PastOffError refuses a conversation that cannot go on. It is an ErrResumeGone.
type PastOffError struct{ Reason string }

func (e *PastOffError) Error() string { return e.Reason }
func (e *PastOffError) Unwrap() error { return ErrResumeGone }

// ErrPastProject refuses a form whose project is not the conversation's.
var ErrPastProject = errors.New("this conversation belongs to another project")

// ResumePast goes on with conversation id of place p in a new session. Without a
// form it starts exactly as it was recorded or not at all: what it could reach
// then is compared with what it would reach now, at the start and again right
// before the process. With one, the person's choices count and nothing recorded
// but where it ran. actor is who asked, as the audit names it.
//
// Its errors besides those of a start: ErrPastNotListed, ErrPastSlow, OpenError,
// ErrConversationBusy, PastOffError, NeedsFormError, ErrResumeChanged,
// ErrPastProject.
func (m *Manager) ResumePast(p pastsessions.Place, id string, form *PastChoice, actor string) (*Session, error) {
	for range 2 {
		it, err := m.pastFind(p, id)
		if err != nil {
			return nil, err
		}
		switch {
		case it.State == PastOpen:
			return nil, it.inUse
		case it.State == PastOff:
			return nil, &PastOffError{it.Reason}
		case form != nil:
			return m.resumeByForm(it, *form, actor)
		case it.State != PastReady:
			return nil, &NeedsFormError{it.Reason}
		}
		plan := resumePlan{Must: true, Expect: it.facts, From: p}
		replies := it.entry.Replyable
		if replies == nil {
			replies = boolPtr(false) // not known, and the project's default can have been turned on since
		}
		if it.SessionID == "" {
			spec := it.start
			spec.Resume, spec.Name, spec.Replyable, spec.Actor = id, it.entry.Name, replies, actor
			// What was confirmed then is what plan.Expect holds this start to. A
			// start that relied on the project being saved as Host confirmed
			// nothing: the gate asks whether it still is.
			spec.HostDropsAck = spec.Runtime == config.RuntimeHost && !it.entry.HostAckSaved
			if !it.entry.HostAckSaved {
				plan.Acked = it.entry.HostAckKinds
			}
			return m.spawnResume(spec, plan)
		}
		s, _, err := m.restartCounted(it.SessionID, nil, actor, &restartPick{id: id, plan: plan, replies: replies})
		switch {
		case errors.Is(err, ErrRestarting):
			return nil, ErrConversationBusy
		case errors.Is(err, ErrEndedMeanwhile):
			return nil, err
		case errors.Is(err, ErrNoSession), errors.Is(err, ErrNotExited), errors.Is(err, errRowMoved):
			continue // the row went on while this looked
		}
		return s, err
	}
	return nil, ErrConversationBusy
}

func (m *Manager) resumeByForm(it pastItem, form PastChoice, actor string) (*Session, error) {
	spec := launcher.SpawnSpec{Agent: it.entry.Project, Cwd: it.start.Cwd, Runtime: it.start.Runtime, Clone: it.start.Clone, Account: it.start.Account,
		Resume: it.ID, Name: form.Name, Options: form.Options, Replyable: form.Replyable, Actor: actor}
	switch {
	case spec.Agent == "" && form.Project == "":
		return nil, &NeedsFormError{"Pick a project"}
	case spec.Agent == "":
		if !m.pastProject(form.Project) {
			return nil, launcher.ErrUnknownAgent
		}
		spec.Agent = form.Project
	case form.Project != "" && form.Project != spec.Agent:
		return nil, ErrPastProject
	}
	if spec.Replyable == nil {
		spec.Replyable = boolPtr(false)
	}
	if spec.Runtime == config.RuntimeHost {
		spec.HostDropsAck, spec.HostOwnLogin = form.HostDropsAck, slices.Clone(form.HostOwnLogin)
	}
	var olds []*Session
	s, err := m.spawnResume(spec, resumePlan{Must: true, From: it.entry.Place, Over: func() []*Session {
		olds = m.endedRowsLocked(it)
		return olds
	}})
	if err != nil {
		return nil, err
	}
	for _, old := range olds {
		m.replaceRow(old, s, actor)
	}
	return s, nil
}

// endedRowsLocked is the rows of ended sessions that were on the conversation of it,
// the newest first: a new session goes on with it now, so a Restart of one can only be
// refused. A box can name any conversation of its place, so when the host knows whose
// it is, the rows that only say so stay. m.mu is held.
func (m *Manager) endedRowsLocked(it pastItem) []*Session {
	hosts := it.known && !it.entry.Reported
	var out []*Session
	for _, o := range m.sessions {
		o.mu.Lock()
		sid := o.lastConversationLocked()
		if o.status == statusExited && !o.restarting && o.appOpen == nil && !o.Login && o.ParentID == "" &&
			strings.EqualFold(sid, it.ID) && slices.Contains(it.places, o.place()) && (!hosts || o.vouched(sid)) {
			out = append(out, o)
		}
		o.mu.Unlock()
	}
	slices.SortFunc(out, func(a, b *Session) int { return b.Created.Compare(a.Created) })
	return out
}

// pastProject reports whether name is a project now.
func (m *Manager) pastProject(name string) bool {
	m.past.mu.Lock()
	known := m.past.known
	m.past.mu.Unlock()
	if known == nil {
		return false
	}
	projects, _, _ := known()
	return slices.ContainsFunc(projects, func(p config.AgentConfig) bool { return p.Name == name })
}

package session

import (
	"context"
	"log"
	"slices"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// One personal account: once the box token's old account is combined into the
// default one, two names are kept apart. The session's account, in its record
// and on every screen, is the canonical one. Its state account is only the name
// that the box layer's keys are hashed with: a project used under the old name
// keeps it there, since another name would be an empty box.

// PersonalHooks is what the account store tells the session layer about the
// combined account. A nil hook, like no hooks at all, means "not combined".
// None may call back into the Manager, except MoveNow, which ends in ChatsInUse
// and ChatMoved. All but MoveNow may be called with the Manager's lock held.
type PersonalHooks struct {
	// Alias is the account name that was combined into the default one.
	Alias func() (name string, combined bool)
	// Canonical is the account a recorded name means now.
	Canonical func(string) string
	// Dir is the config folder Host sessions of the old name ran in, "" when
	// not combined.
	Dir func() string
	// MoveNow moves the chat sid out of Dir into the default config folder.
	MoveNow func(ctx context.Context, sid string) error
}

// SetPersonal sets the hooks.
func (m *Manager) SetPersonal(h PersonalHooks) { m.personal.Store(&h) }

// personalAlias is the combined name, "" when nothing is combined.
func (m *Manager) personalAlias() string {
	h := m.personal.Load()
	if h == nil || h.Alias == nil {
		return ""
	}
	if name, combined := h.Alias(); combined {
		return name
	}
	return ""
}

// personalDir is PersonalHooks.Dir, "" when nothing is combined.
func (m *Manager) personalDir() string {
	h := m.personal.Load()
	if h == nil || h.Dir == nil {
		return ""
	}
	return h.Dir()
}

// canonicalAccount is the account name to show and record for name. A name that
// means the default account now becomes "", as a default session records it.
func (m *Manager) canonicalAccount(name string) string {
	h := m.personal.Load()
	if name == "" || h == nil || h.Canonical == nil {
		return name
	}
	c := h.Canonical(name)
	if c != name && c == account.Default {
		return ""
	}
	return c
}

// stateAccountOf is the name a session's box state is keyed with. A record from
// before the state account was kept ran under the account it names.
func stateAccountOf(stateAccount, acct string) string {
	if stateAccount != "" {
		return stateAccount
	}
	return acct
}

// stateBoxes is the part of the box layer that knows whose state is on disk.
// Optional, like the other probes on Boxes: without it every project of the
// default account keeps the default name.
type stateBoxes interface {
	BoxName(cwd string, key box.BoxKey) (string, error)
	ConversationsKeyFor(workspace, account, profile string) string
	HasState(workspace, account, profile string) bool
	HomeHasConversations(name string) bool
	FoldConversations(ctx context.Context, workspace, from, to, profile string) error
}

// stateAccountFor picks the state account of a boxed spawn on the default
// account: the combined name when the project has state under it, else "". key
// holds what named a box before the conversations folders existed; ownBox is a
// box of the session's own, which no older one can be.
//
// It is asked once per spawn, before the clone is prepared, and the answer goes
// to both the clone's memory and the box: the notes ledger and the box's
// conversations share one key. It may wait up to 10 s to bring the default
// name's chats over. Not under m.mu.
func (m *Manager) stateAccountFor(boxes Boxes, spec launcher.SpawnSpec, key box.BoxKey, ownBox bool) string {
	alias := m.personalAlias()
	if alias == "" || spec.Cwd == "" {
		return ""
	}
	if name, ok := m.parentStateAccount(spec.ParentID); ok {
		if name == alias {
			return alias
		}
		return ""
	}
	sb, ok := boxes.(stateBoxes)
	if !ok {
		return ""
	}
	ws := boxMountOf(spec.Cwd)
	if !sb.HasState(ws, alias, spec.Agent) {
		if ownBox {
			return ""
		}
		key.Account = alias
		name, err := sb.BoxName(spec.Cwd, key)
		if err != nil || !sb.HomeHasConversations(name) {
			return "" // a folder that cannot be named has no box yet
		}
	}
	m.foldPersonal(sb, ws, alias, spec.Agent)
	if spec.Resume != "" && m.chatOnlyUnder(sb, ws, spec, alias) {
		// Its chat could not come over (a live session holds that folder):
		// the box that has it is the one to start.
		return ""
	}
	return alias
}

// parentStateAccount is the state account of the boxed default-account session a
// companion shell belongs to: a shell joins its session's box, whatever state
// its own profile has.
func (m *Manager) parentStateAccount(parentID string) (string, bool) {
	if parentID == "" {
		return "", false
	}
	m.mu.Lock()
	p := m.sessions[parentID]
	m.mu.Unlock()
	if p == nil || p.Runtime != config.RuntimeBox || p.Box == "" || p.appOpen != nil || m.canonicalAccount(p.Account) != "" {
		return "", false
	}
	return stateAccountOf(p.stateAccount, p.Account), true
}

// foldPersonal brings the chats a project has under the default name into its
// folder under alias, so /resume lists both, unless a live session writes in the
// default one. A failure is logged and the next spawn tries again.
func (m *Manager) foldPersonal(sb stateBoxes, ws, alias, profile string) {
	from, to := sb.ConversationsKeyFor(ws, "", profile), sb.ConversationsKeyFor(ws, alias, profile)
	if from == "" || from == to {
		return
	}
	m.mu.Lock()
	for _, s := range m.sessions {
		s.mu.Lock()
		live := s.status != statusExited && s.transcriptKey == from
		s.mu.Unlock()
		if live {
			m.mu.Unlock()
			return
		}
	}
	stateDir := m.stateDir
	m.mu.Unlock()
	err := sb.FoldConversations(context.Background(), ws, account.Default, alias, profile)
	if err != nil {
		log.Printf("session: chats of profile %s in %s stay in the default account's folder for now: %v", profile, ws, err)
	}
	if stateDir != "" {
		m.rekeyEnded(stateDir, from, to, err == nil)
	}
}

// rekeyEnded points the ended sessions whose chat went from conversations folder
// from to folder to at the new one. done says the whole folder was handled; else
// only a session whose chat is seen in to changes.
func (m *Manager) rekeyEnded(stateDir, from, to string, done bool) {
	m.mu.Lock()
	var ended []*Session
	for _, s := range m.sessions {
		s.mu.Lock()
		if s.status == statusExited && s.transcriptKey == from {
			ended = append(ended, s)
		}
		s.mu.Unlock()
	}
	sc := m.sidecar
	m.mu.Unlock()
	in := func(key string, s *Session) bool {
		_, ok := transcriptPathIn([]transcriptRoot{{box.ConversationsDir(stateDir, key), "."}}, s.cwdForms(), s.claudeSID())
		return ok
	}
	for _, s := range ended {
		if done && in(from, s) || !done && !in(to, s) {
			continue // its chat stayed: the name is taken, or it did not move yet
		}
		m.mu.Lock()
		s.mu.Lock()
		s.transcriptKey = to
		s.mu.Unlock()
		m.mu.Unlock()
		if sc != nil {
			sc.setTranscriptKey(s.ID, to)
		}
		m.transcriptMoved(s.ID, box.ConversationsDir(stateDir, from), box.ConversationsDir(stateDir, to))
	}
}

// chatOnlyUnder reports whether the chat spec resumes is in the default name's
// conversations folder and not in alias's.
func (m *Manager) chatOnlyUnder(sb stateBoxes, ws string, spec launcher.SpawnSpec, alias string) bool {
	m.mu.Lock()
	stateDir := m.stateDir
	m.mu.Unlock()
	if stateDir == "" {
		return false
	}
	cwds := cwdFormsOf(spec.Cwd)
	in := func(acct string) bool {
		dir := box.ConversationsDir(stateDir, sb.ConversationsKeyFor(ws, acct, spec.Agent))
		return boxedTranscriptPresent(transcriptRoot{dir, "."}, spec.Resume, cwds)
	}
	return !in(alias) && in("")
}

// oldBoxKey is what named a box before the conversations folders existed: the
// later parts of a key (Library, Tools) are in no such name.
func oldBoxKey(bs config.Bindings, cl *config.Clone, ctxPaths []string, noImports bool) box.BoxKey {
	key := box.BoxKey{Context: config.ContextHash(ctxPaths), NoImports: noImports}
	if bs.Any() {
		key.Binding = bs.Hash()
	}
	if cl != nil {
		key.Clone = &box.CloneMounts{Hash: cl.Hash()}
	}
	return key
}

// hasElevate reports whether a binding can be raised to write access: such a
// session gets a box of its own (BoxKey.Session).
func hasElevate(binding *config.AWSBinding, conns []config.AWSConnection) bool {
	return binding != nil && binding.Elevate != nil ||
		slices.ContainsFunc(conns, func(c config.AWSConnection) bool { return c.Elevate != nil })
}

package session

import (
	"context"
	"log"
	"path/filepath"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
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
	// Default is the default config folder, where the mover brings the chats: not
	// ~/.claude when serve runs with a CLAUDE_CONFIG_DIR of its own. nil or "" is
	// ~/.claude.
	Default func() string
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

// defaultClaudeDir is PersonalHooks.Default, else ~/.claude in home; "" when
// neither is known.
func (m *Manager) defaultClaudeDir(home string) string {
	if h := m.personal.Load(); h != nil && h.Default != nil {
		if d := h.Default(); d != "" {
			return d
		}
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".claude")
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
	FoldHome(ctx context.Context, name, workspace, to, profile string, except map[string]bool) error
}

// accountNameResolver is implemented by launchers that can say which account name
// a profile stores (launcher.AccountNameFor). Optional: without it only the
// spawn's own account can name the combined one.
type accountNameResolver interface {
	AccountNameFor(agent string) string
}

// asksForAlias reports whether the spawn or its profile still names the combined
// account. Combine keeps that name in a profile on purpose, but the account a
// spawn resolves to no longer has it.
func (m *Manager) asksForAlias(spec launcher.SpawnSpec, alias string) bool {
	if spec.Account == alias {
		return true
	}
	r, ok := m.launcher.(accountNameResolver)
	return ok && r.AccountNameFor(spec.Agent) == alias
}

// An assertion that fails would only keep the default name, without a word.
var (
	_ stateBoxes          = (*box.Manager)(nil)
	_ accountNameResolver = (*launcher.AgentLauncher)(nil)
)

// foldBudget bounds what a spawn waits for the chats of the default name.
const foldBudget = 10 * time.Second

// stateAccountFor picks the state account of a boxed spawn on the default
// account, and the profile whose folders the box is made with, which is the
// spawn's own but for one case (joinedBox). The account is the combined name when
// the project has state under it, else "". A folder of the profile's own is such
// state; an old box home is one for every profile, so it counts only for a spawn
// that still asks for that name. key is what names the box as far as it is known
// here: all but the grants of its Library entries. ownBox is a box of the
// session's own, which no other session has or had.
//
// It is asked once per spawn, before the clone is prepared, and the answer goes
// to both the clone's memory and the box: the notes ledger and the box's
// conversations share one key. It may wait up to foldBudget to bring the default
// name's chats over. Not under m.mu.
func (m *Manager) stateAccountFor(boxes Boxes, spec launcher.SpawnSpec, key box.BoxKey, bin string, ownBox bool) (acct, profile string) {
	alias := m.personalAlias()
	sb, ok := boxes.(stateBoxes)
	if alias == "" || spec.Cwd == "" || !ok {
		return "", spec.Agent
	}
	// Grants name the box too, and which load is only known later.
	mayGrant := m.takesLibraryPicks(spec.Agent, bin)
	ws := boxMountOf(spec.Cwd)
	if !ownBox && !mayGrant {
		if acct, profile, ok := m.joinedBox(sb, ws, spec, key, alias); ok {
			return acct, profile
		}
	}
	// A box from before the conversations folders is from before tools, too.
	old := key
	old.Tools = ""
	oldName := func(acct string) string {
		old.Account = acct
		name, err := sb.BoxName(spec.Cwd, old)
		if err != nil || ownBox {
			return "" // a folder that cannot be named has no box yet
		}
		return name
	}
	if !sb.HasState(ws, alias, spec.Agent) && !(m.asksForAlias(spec, alias) && sb.HomeHasConversations(oldName(alias))) {
		return "", spec.Agent
	}
	home := oldName("")
	m.foldPersonal(sb, ws, alias, spec.Agent, home)
	if key.Tools != "" || mayGrant {
		home = "" // the default name gives another box now, which has no such home
	}
	if spec.Resume != "" && m.chatOnlyUnder(sb, ws, spec, alias, home) {
		// Its chat could not come over (a live session holds that folder):
		// the box that has it is the one to start.
		return "", spec.Agent
	}
	return alias, spec.Agent
}

// joinedBox answers stateAccountFor for a companion shell that joins the box of
// its session, whatever state its own profile has. It joins only when its whole
// key names that box: next to a session with a clone, a binding or tools of its
// own, the shell is in another box, which only its own profile's state can choose.
//
// Joining must not look like state of the shell's profile under the combined
// name afterwards, or the profile's own box would be left behind: the profile is
// then the session's. A clone keeps the shell's own, as its notes ledger does.
func (m *Manager) joinedBox(sb stateBoxes, ws string, spec launcher.SpawnSpec, key box.BoxKey, alias string) (acct, profile string, ok bool) {
	if spec.ParentID == "" {
		return "", "", false
	}
	m.mu.Lock()
	p := m.parentLocked(spec.ParentID, spec.ParentSeat)
	m.mu.Unlock()
	if p == nil || p.Runtime != config.RuntimeBox || p.Box == "" || p.appOpen != nil || m.canonicalAccount(p.Account) != "" {
		return "", "", false
	}
	for _, acct := range []string{alias, ""} {
		key.Account = acct
		if name, err := sb.BoxName(spec.Cwd, key); err != nil || name != p.Box {
			continue
		}
		if acct != "" && key.Clone == nil && !sb.HasState(ws, alias, spec.Agent) {
			return acct, p.Agent, true
		}
		return acct, spec.Agent, true
	}
	return "", "", false
}

// foldPersonal brings the chats a project has under the default name into its
// folder under alias, so /resume lists both: those of its default folder, and
// those of the home of oldBox, the default account's box from before such folders
// ("" for none). That home is one for every profile that ran there, so a chat
// that a session gives to another profile stays. A place a live session writes in
// is left alone. A failure is logged and the next spawn tries again.
func (m *Manager) foldPersonal(sb stateBoxes, ws, alias, profile, oldBox string) {
	from, to := sb.ConversationsKeyFor(ws, "", profile), sb.ConversationsKeyFor(ws, alias, profile)
	if from == "" || from == to {
		return
	}
	folderLive, homeLive := false, false
	others := map[string]bool{} // the chats of other profiles' sessions
	m.mu.Lock()
	for _, s := range m.sessions {
		s.mu.Lock()
		if s.status != statusExited {
			folderLive = folderLive || s.transcriptKey == from
			homeLive = homeLive || s.Box == oldBox
		}
		if s.Agent != profile {
			others[s.claudeSessionID] = true
			for _, sid := range s.claudeSessionIDs {
				others[sid] = true
			}
		}
		s.mu.Unlock()
	}
	stateDir := m.stateDir
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), foldBudget)
	defer cancel()
	done := false
	if !folderLive {
		err := sb.FoldConversations(ctx, ws, account.Default, alias, profile)
		if done = err == nil; !done {
			log.Printf("session: chats of profile %s in %s stay in the default account's folder for now: %v", profile, ws, err)
		}
	}
	if oldBox != "" && !homeLive {
		if err := sb.FoldHome(ctx, oldBox, ws, alias, profile, others); err != nil {
			log.Printf("session: chats of profile %s in %s stay in the old box %s for now: %v", profile, ws, oldBox, err)
		}
	}
	if stateDir != "" {
		m.rekeyEnded(stateDir, from, to, oldBox, done)
	}
	if done {
		m.withPast(func(st *pastsessions.Store) { st.Rekey(pastsessions.BoxPlace(from), pastsessions.BoxPlace(to)) })
	}
}

// rekeyEnded points the ended sessions whose chat went into conversations folder
// to at it: those of folder from, and those of oldBox, which mounted none. done
// says all of from was handled; else, and always for oldBox, only a session whose
// chat is seen in to changes.
func (m *Manager) rekeyEnded(stateDir, from, to, oldBox string, done bool) {
	type row struct {
		s    *Session
		home bool
	}
	var ended []row
	m.mu.Lock()
	for _, s := range m.sessions {
		s.mu.Lock()
		home := oldBox != "" && s.Box == oldBox && s.transcriptKey == ""
		if s.status == statusExited && (home || s.transcriptKey == from) {
			ended = append(ended, row{s, home})
		}
		s.mu.Unlock()
	}
	sc := m.sidecar
	m.mu.Unlock()
	in := func(key string, s *Session) bool {
		_, ok := transcriptPathIn([]transcriptRoot{{box.ConversationsDir(stateDir, key), "."}}, s.cwdForms(), s.lastConversation())
		return ok
	}
	for _, r := range ended {
		s, all := r.s, done && !r.home
		if all && in(from, s) || !all && !in(to, s) {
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
		dst := box.ConversationsDir(stateDir, to)
		m.transcriptMoved(s.ID, box.ConversationsDir(stateDir, from), dst)
		if oldBox != "" && s.Box == oldBox {
			m.transcriptMoved(s.ID, filepath.Join(boxHome(stateDir, oldBox), ".claude", "projects"), dst)
		}
	}
}

// chatOnlyUnder reports whether the chat spec resumes is in the default name's
// conversations folder, or in the home of its box oldBox, and not in alias's
// folder.
func (m *Manager) chatOnlyUnder(sb stateBoxes, ws string, spec launcher.SpawnSpec, alias, oldBox string) bool {
	m.mu.Lock()
	stateDir := m.stateDir
	m.mu.Unlock()
	if stateDir == "" {
		return false
	}
	cwds := cwdFormsOf(spec.Cwd)
	in := func(tr transcriptRoot) bool { return boxedTranscriptPresent(tr, spec.Resume, cwds) }
	folder := func(acct string) transcriptRoot {
		return transcriptRoot{box.ConversationsDir(stateDir, sb.ConversationsKeyFor(ws, acct, spec.Agent)), "."}
	}
	if in(folder(alias)) {
		return false
	}
	return in(folder("")) || oldBox != "" && in(boxTranscriptRoots(stateDir, oldBox, "")[0])
}

// recordedStateAccount is the state account of a record. An older build that
// rewrites the records drops the one it does not know, and the session would
// show, and restart, as one of the default name's: what the record says of its
// conversations folder or of its box still names it. Tools are not in a record,
// so a box with those is told by its folder only. Not under m.mu.
func (m *Manager) recordedStateAccount(id string, md sessionMeta) string {
	alias := m.personalAlias()
	if md.StateAccount != "" || md.Account != "" || alias == "" || md.Box == "" || metaRuntime(md) != config.RuntimeBox {
		return md.StateAccount
	}
	m.mu.Lock()
	sb, ok := m.boxes.(stateBoxes)
	m.mu.Unlock()
	if !ok {
		return ""
	}
	ws := md.Workspace
	if ws == "" {
		ws = boxMountOf(md.Cwd)
	}
	if md.TranscriptKey != "" && md.TranscriptKey == sb.ConversationsKeyFor(ws, alias, md.Agent) {
		return alias
	}
	var cl *config.Clone
	if r, ok := m.launcher.(CloneResolver); ok && md.CloneOf != "" {
		if c, err := r.CloneFor(md.Agent); err == nil && c != nil && c.Of == md.CloneOf {
			cl = c
		}
	}
	bs := config.Bindings{AWS: md.AWS, AWSConns: md.AWSConns, GitHub: md.GitHub, Tokens: md.Tokens, PATs: md.PATs,
		EgressAllow: md.EgressAllow, EgressOpen: md.EgressOpen}
	for _, noImports := range []bool{false, true} {
		key := oldBoxKey(bs, cl, md.ContextPaths, noImports)
		key.Account, key.Library = alias, libraryKey(md.Library)
		if md.Exclusive {
			key.Session = id
		}
		if name, err := sb.BoxName(md.Cwd, key); err == nil && name == md.Box {
			return alias
		}
	}
	return ""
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

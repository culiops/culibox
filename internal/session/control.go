package session

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
)

// Operator control actions: restart an exited session, interrupt a running
// one, answer a permission prompt. Each is gated here, in the session layer,
// so no caller can reach the PTY around the checks.

var (
	ErrNotExited     = errors.New("session has not exited")
	ErrRestarting    = errors.New("session is already being restarted")
	ErrNotLive       = errors.New("session is not running")
	ErrNotBlocked    = errors.New("session is not waiting on a prompt")
	ErrPromptChanged = errors.New("the prompt changed")
	ErrBadChoice     = errors.New("choice must be yes or no")
	// ErrBoxedYes is Answer's refusal of a yes for a boxed session. The command a
	// person reads comes from the conversation, which the box writes, and the boxes
	// of one project share the folder it is in: one could show a harmless command
	// over another's real one. "no" stays: it approves nothing.
	ErrBoxedYes = errors.New("open the terminal to allow this: the prompt of a boxed session can be changed by another session of the project")
	// ErrAnswerBusy is the refusal of Answer and SendMessage while another answer
	// is on its way: one from outside the page can take a minute (RemoteAnswer).
	ErrAnswerBusy = errors.New("Another answer is being sent to this session. Try again in a moment.") //nolint:staticcheck // shown as it is
	// ErrTooSoon is escGate's refusal: a second Esc to the same session
	// within escDebounceWindow of the previous one. Shared by Interrupt and
	// Answer("no") — see escGate.
	ErrTooSoon = errors.New("wait a moment before sending another Esc")
	// ErrBinUnresolved is Interrupt's refusal when a session's Bin has not
	// been backfilled yet (ResolveBins runs post-reconcile). Interrupt picks
	// its key from isAgentBin(bin); an unresolved "" bin must never be
	// treated as "not an agent" and fall through to Ctrl+C — the session
	// could be a claude whose SECOND Ctrl+C exits it rather than merely
	// interrupting it. Refuse instead of guessing; nothing is written.
	ErrBinUnresolved = errors.New("session's agent is not yet known")
	// ErrParentStopped refuses restarting a stopped companion shell on its own
	// while its parent is stopped too: a shell reopened alone would run with no
	// parent to attach to (or, worse, under whatever later takes the old id).
	ErrParentStopped = errors.New("this shell comes back with its parent session: restart the parent")
	// ErrResumeGone refuses a start that must resume (resumePlan.Must) when the
	// conversation cannot be found where the agent would read it. The log has the
	// folder and the cause (resumeGone).
	ErrResumeGone = errors.New("CuliBox could not find this conversation where the agent would read it, so no agent was started.")
)

// resumeFor is the conversation a restart continues, or "" for a fresh start: an
// agent that resumes by id, with a known id. An exclusive (elevate-bound) session
// restarts in a new box, which still mounts the project's one conversations
// folder (#330). It gets the conversation and never a write window: a window
// belongs to the id of the session it was granted to. For a boxed session this
// only says resume may be tried: spawn still checks that the transcript is in the
// target box before the flag is passed.
func resumeFor(bin, sid string) string {
	if !resumesConversation(bin) || !sessionIDRe.MatchString(sid) {
		return ""
	}
	return sid
}

// restartResume is the conversation Restart asks for: resumeFor, and only when
// the program it will start can continue one too. A restart runs what the
// project runs now, which an edit since may have changed; the launcher refuses
// a conversation for a program that has none. A project that is unknown (deleted,
// or not registered yet) leaves the answer to the program the session had. m.mu
// is held, as for ResolveBins.
func (m *Manager) restartResume(agent, bin, sid string) string {
	sid = resumeFor(bin, sid)
	if sid == "" {
		return ""
	}
	if br, ok := m.launcher.(BinResolver); ok {
		if now, err := br.BinFor(launcher.SpawnSpec{Agent: agent}); err == nil {
			return resumeFor(now, sid)
		}
	}
	return sid
}

// resumePlan is what a start demands of the conversation in spec.Resume. The
// zero value demands nothing: every caller of Spawn has it, so no request can
// ask for or switch off a demand.
type resumePlan struct {
	// Must: no transcript, no start (ErrResumeGone). Without it a box starts a
	// new conversation instead (resumeSkippedNote), and Host starts all the same:
	// its agent says itself that the conversation is gone.
	Must bool
	// Expect is what the person saw the conversation could reach: a start that
	// reaches anything else is refused (ErrResumeChanged). nil: nobody compared.
	Expect *LaunchFacts
	// Reported: a boxed agent named the conversation, and no person picked it. The
	// start goes on with it, but the host does not vouch for it (Session.givenID).
	Reported bool
	// From is the place of a conversation a person picked in the list of past ones
	// (ResumePast): the start writes a row that says so.
	From pastsessions.Place
	// Unseen: nobody ever saw a transcript of the conversation. With none in the
	// folder the agent will read either, a Host start begins a new one.
	Unseen bool
	// Over answers, right before the new session is listed and with m.mu held, the
	// ended sessions it takes the place of, the newest first (handOverLocked). nil: none.
	Over func() []*Session
	// Acked is the credential kinds covered by the acknowledgement this start
	// carries from an earlier session (Session.hostAckKinds): it covers no other
	// kind. nil: it carries none, or they are not known.
	Acked []string
}

// demands reports whether a person picked the conversation to resume: such a
// start keeps to what they were shown, or does not happen.
func (p resumePlan) demands() bool { return p.Must || p.Expect != nil }

// dropResume is argv with instead's flags in place of the first adjacent
// `--resume <sid>` pair that comes before any "--" token (what follows "--" is the
// prompt, never a flag). instead is asked with the arguments that are left. The
// result is always a fresh slice; the input is not touched. ok is false, and the
// result an unchanged copy, when there was no such pair.
func dropResume(argv []string, sid string, instead func(args []string) []string) ([]string, bool) {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "--" {
			break
		}
		if argv[i] == "--resume" && argv[i+1] == sid {
			rest := slices.Concat(argv[:i], argv[i+2:])
			return slices.Insert(rest, i, instead(rest[1:])...), true
		}
	}
	return slices.Clone(argv), false
}

// resumeSkippedNote is Info.ResumeSkipped's text.
const resumeSkippedNote = "the previous conversation is not in this box's home"

// Restart replaces an exited session (still in retention) with a new one
// spawned from the same profile, cwd, runtime, options and name — resuming the
// same conversation where restartResume allows — then drops the old one from the
// list. Replies start at the profile default, never inherited: an opt-in was
// given to that run.
//
// A stopped session (its agent died while CuliBox was down) also brings its
// companion shells: a stopped shell is restarted under the new parent, a live or
// ended one is re-pointed at it. A stopped shell whose parent is stopped is
// refused (ErrParentStopped) when restarted alone.
//
// actor is who asked for the restart, as the audit names it ("web" for the
// signed-in browser, "bearer" for a token; "" means "web"): the new session's
// spawn_env row carries it, while its host_own_login row keeps naming whoever
// chose the machine login.
//
// A stopped session whose folder is closed until write credentials expire is opened
// by itself then, as after "Reopen all": the answer is a ReopenWaitError.
func (m *Manager) Restart(id, actor string) (*Session, error) {
	ns, err := m.restart(id, nil, actor)
	var held *box.HeldError
	if !errors.As(err, &held) {
		return ns, err
	}
	m.mu.Lock()
	s := m.sessions[id]
	m.mu.Unlock()
	if s == nil {
		return nil, err
	}
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	if !stopped || !m.setReopenFailed(id, s, actor, err) {
		return nil, err
	}
	return nil, &ReopenWaitError{At: held.Until, Err: err}
}

// restartPick is a Restart that a person asked for by picking a past conversation:
// it goes on with conversation id under plan, or not at all, and replies are as
// they were in it.
type restartPick struct {
	id      string
	plan    resumePlan
	replies *bool
}

// ErrEndedMeanwhile is the end of a start whose session the user ended while it ran.
// The row is gone (ErrNoSession), and nobody wants the conversation again.
var ErrEndedMeanwhile error = endedMeanwhile{}

type endedMeanwhile struct{}

func (endedMeanwhile) Error() string {
	return "This session was ended while it was being started, so it does not run."
}
func (endedMeanwhile) Unwrap() error { return ErrNoSession }

// errRowMoved refuses a restartPick whose row goes on with another conversation.
var errRowMoved = errors.New("session: the row is on another conversation")

// restart is Restart; `under`, when set, is the session the new one belongs to (a
// shell coming back under its restarted parent). It lifts the ErrParentStopped
// refusal, which only guards a shell restarted by itself.
func (m *Manager) restart(id string, under *Session, actor string) (*Session, error) {
	ns, _, err := m.restartCounted(id, under, actor, nil)
	return ns, err
}

// restartConsent refuses to start s again when the project no longer carries what
// its start was let through with: it relied on the project being saved as Host,
// or the project has a credential kind not covered by the acknowledgement. The
// gate would refuse such a start too; asked here, the answer comes before
// anything is ended or taken from s, and says what to do. A deleted project is
// said to be unknown. A record that says neither is from before: nil.
func (m *Manager) restartConsent(s *Session) error {
	dr, ok := m.launcher.(HostDropsResolver)
	if !ok || s.Runtime != config.RuntimeHost || (!s.hostAckSaved && s.hostAckKinds == nil) {
		return nil
	}
	// Where no start at all can go ahead, that is the answer: what follows would
	// send the person to fix a file or to New session, and neither helps (#291).
	if err := m.spawnRefusal(); err != nil {
		return err
	}
	guard, err := dr.HostGuardrailFor(s.Agent)
	if err != nil {
		return err
	}
	saved := m.savedAsHost(s.Agent)
	switch {
	case !s.hostAckSaved:
		// Saved as Host, the risk was taken in the project, whatever it gains.
		if !saved && addsKinds(guard, s.hostAckKinds) {
			return hostKindsRefusal(s.Agent)
		}
		return nil
	case !saved:
		if why := m.unknownSaved(s.Agent); why != "" {
			return m.unknownSavedRefusal(why)
		}
		return refusal(s.Agent + " is no longer saved as Host, so it does not start there with its credentials by itself. Start it from New session.")
	}
	drops, err := dr.HostDropsFor(s.Agent)
	if err != nil || len(drops) == 0 {
		return err
	}
	return refusal(s.Agent + " now runs on Host without its " + config.JoinKinds(drops) +
		", which you have not agreed to for this session. Start it from New session.")
}

// carried counts what reopenShells did with the stopped shells of a restarted
// stopped session: restarted, failed (the shell stays a stopped row), or waiting (it
// stays one until it opens by itself).
type carried struct{ reopened, failed, waiting int }

// restartCounted is restart, also answering for the stopped shells it brought back.
// pick is nil for a plain Restart.
func (m *Manager) restartCounted(id string, under *Session, actor string, pick *restartPick) (*Session, carried, error) {
	m.mu.Lock()
	s := m.sessions[id]
	var bin, acct string
	var blocked, unlink bool
	if s != nil {
		bin = s.Bin // guarded by m.mu: ResolveBins backfills it post-reconcile
		acct = s.Account
		blocked = under == nil && m.restartBlockedLocked(s) != ""
		unlink = under == nil && !blocked && m.parentNotLiveLocked(s)
	}
	m.mu.Unlock()
	if s == nil {
		return nil, carried{}, ErrNoSession
	}
	if s.appOpen != nil { // G3: its box and principal are gone; it is opened again from the run
		return nil, carried{}, ErrNotRestartable
	}
	s.mu.Lock()
	switch {
	case s.ended:
		s.mu.Unlock()
		return nil, carried{}, ErrNoSession
	case s.status != statusExited:
		s.mu.Unlock()
		return nil, carried{}, ErrNotExited
	case blocked:
		s.mu.Unlock()
		return nil, carried{}, ErrParentStopped
	case s.restarting:
		s.mu.Unlock()
		return nil, carried{}, ErrRestarting
	}
	s.restarting = true
	name, sid, nameAuto, endMode := s.name, s.lastConversationLocked(), !s.nameGiven, s.endMode
	parent, seat := s.ParentID, s.parentSeat
	if under != nil {
		// With its seat: it can have been started again itself by now.
		parent, seat = under.ID, under.seat
	} else if unlink {
		// Nothing alive is left to belong to: the shell opens unlinked, as
		// handleSpawnShell does, so its exit scan of the folder still runs
		// (handbackEligible skips any session that has a parent).
		parent, seat = "", ""
	}
	s.mu.Unlock()
	if err := m.restartConsent(s); err != nil {
		s.mu.Lock()
		s.restarting = false
		s.mu.Unlock()
		return nil, carried{}, err
	}

	// Always explicit: "" would fall back to the profile's CURRENT account, and
	// a resume under another account has the wrong credentials and cannot find
	// the transcript. A default session says so by name.
	if acct == "" {
		acct = account.Default
	}

	var opts map[string]any
	if len(s.options) > 0 {
		opts = make(map[string]any, len(s.options))
		for k, v := range s.options {
			opts[k] = v
		}
	}
	if endMode != "" && pick == nil { // a picked row shows the recorded mode, and starts in that
		if opts == nil {
			opts = map[string]any{}
		}
		opts[config.PermissionModeKey] = endMode
	}
	// The persisted CloneOf is the original spawn's clone choice: empty means it
	// ran in place, so the restart must not be re-resolved into the profile's
	// clone (and refused for its cwd). A clone session passes nil, as today.
	var clone *bool
	if s.CloneOf == "" {
		clone = boolPtr(false)
	}
	// A host session keeps its machine-login choice (#375), minus any kind its
	// profile no longer binds; a box session carries neither field.
	var ownLogin []string
	ownActor := ""
	if s.Runtime == config.RuntimeHost {
		ownLogin = m.ownLoginStillBound(s.Agent, s.HostOwnLogin)
		if len(ownLogin) > 0 {
			ownActor = s.hostOwnActor
		}
	}
	m.mu.Lock()
	resume := m.restartResume(s.Agent, bin, sid)
	m.mu.Unlock()
	plan := resumePlan{Reported: resume != "" && !s.vouched(resume), Unseen: m.unseen(s, resume)}
	var replies *bool // nil: the project's default
	if pick != nil {
		if !strings.EqualFold(resume, pick.id) || !s.vouched(resume) {
			s.mu.Lock()
			s.restarting = false
			s.mu.Unlock()
			return nil, carried{}, errRowMoved
		}
		plan, replies = pick.plan, pick.replies
	}
	plan.Over = func() []*Session { return []*Session{s} }
	if !s.hostAckSaved {
		plan.Acked = s.hostAckKinds // the acknowledgement carried below
	}
	ns, err := m.spawnResume(launcher.SpawnSpec{
		Agent: s.Agent, Name: name, NameAuto: nameAuto, Cwd: s.Cwd, Runtime: s.Runtime, Options: opts, Account: acct,
		Resume: resume, ParentID: parent, ParentSeat: seat, Clone: clone, Replyable: replies,
		// A host session was started with its drops and its bindings' guardrail
		// confirmed; the restart is that same session, so it carries the
		// confirmation (and gets its bindings through the broker again, on a new
		// id's socket). One that relied on the project being saved as Host
		// confirmed nothing: the gate asks whether it still is. A box session has
		// neither.
		HostDropsAck: s.Runtime == config.RuntimeHost && !s.hostAckSaved,
		// The recorded list is sent as the explicit choice, never as "pick for
		// me" (D8, #414): a session the server defaulted keeps what it used,
		// whatever this machine's logins are now, so a restart never flips it.
		// Empty OwnLoginActor (no list left, or a hand-edited sidecar that has a
		// list but no chooser) leaves the host_own_login row to Spawn's fallback:
		// the actor below.
		HostOwnLogin: ownLogin, HostOwnLoginDefault: false, OwnLoginActor: ownActor,
		// The audit names the restart's caller; the machine-login row, its chooser.
		Actor: actor,
		// A login session restarts as one, in the same account folder (#384).
		Login: s.Login,
	}, plan)
	if err != nil {
		s.mu.Lock()
		s.restarting = false
		s.mu.Unlock()
		return nil, carried{}, err
	}
	if s.endedMeanwhile() {
		_ = m.KillAs(ns.ID, actor)
		return nil, carried{}, ErrEndedMeanwhile
	}
	return ns, m.replaceRow(s, ns, actor), nil
}

// markEnded: the user ends s. Its row can stay for some seconds, until its agent is
// known to be gone, and nothing starts it again in that time.
func (s *Session) markEnded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = true
	s.dropWaitLocked()
}

// endedMeanwhile: the user ended s while it was being started again, which can take
// minutes, so what was started must not run on. KillAs marks the row while it is
// listed, and the start took it off the list: after a start the answer is final.
func (s *Session) endedMeanwhile() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

// replaceRow ends what is left of ended session s, whose place ns took when it was
// listed (handOverLocked), and starts its stopped shells again when it was stopped too.
func (m *Manager) replaceRow(s, ns *Session, actor string) (kids carried) {
	s.mu.Lock()
	wasStopped := s.stopped
	s.mu.Unlock()
	if wasStopped {
		kids = m.reopenShells(ns, actor)
	}
	m.mu.Lock()
	backend := m.backend
	m.mu.Unlock()
	if backend != nil {
		_ = backend.Kill(s.ID) // idempotent: the pidfile + socket of an agent that already exited
	}
	m.removeSession(s.ID, s)
	return kids
}

// restartBlockedLocked is ErrParentStopped's text when s is a stopped shell
// whose parent is stopped too, else "". m.mu is held (s.mu nests inside it).
func (m *Manager) restartBlockedLocked(s *Session) string {
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	p := m.parentLocked(s.parentOf())
	if !stopped || p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return ErrParentStopped.Error()
	}
	return ""
}

// parentNotLiveLocked is true when s names a parent that is not a live session:
// missing, exited, stopped or restored as ended. m.mu is held (s.mu and p.mu
// nest inside it).
func (m *Manager) parentNotLiveLocked(s *Session) bool {
	parent, seat := s.parentOf()
	if parent == "" {
		return false
	}
	p := m.parentLocked(parent, seat)
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status == statusExited || p.stopped
}

// reopenShells restarts the stopped companion shells of parent, which has just taken
// the place of a stopped session, oldest first. One that fails stays a stopped shell of
// parent, so the user can retry: it keeps its error (setReopenFailed) and is counted in
// the result. They are collected under m.mu and acted on after it is released: restart
// takes it again. At shutdown none is restarted.
func (m *Manager) reopenShells(parent *Session, actor string) (n carried) {
	type child struct {
		id      string
		s       *Session
		created time.Time
	}
	var kids []child
	m.mu.Lock()
	for cid, c := range m.sessions {
		c.mu.Lock()
		if c.ParentID == parent.ID && c.stopped {
			kids = append(kids, child{cid, c, c.Created})
			c.reopening, c.reopenErr = true, nil
		}
		c.mu.Unlock()
	}
	m.mu.Unlock()
	slices.SortFunc(kids, func(a, b child) int {
		if c := a.created.Compare(b.created); c != 0 {
			return c
		}
		return strings.Compare(a.id, b.id)
	})
	for _, k := range kids {
		if m.shuttingDown.Load() {
			k.s.notReopening()
			continue
		}
		_, err := m.restart(k.id, parent, actor)
		switch {
		case err == nil:
			n.reopened++
		case notThisReopens(err): // not this run's failure
			k.s.notReopening()
		case m.setReopenFailed(k.id, k.s, actor, err):
			n.waiting++
		default:
			n.failed++
		}
	}
	return n
}

// interruptKey is chosen here, never by a caller. Esc ends an agent's turn
// without exiting it (measured on Claude Code 2.1.284: the process stays, the
// turn is cancelled); Ctrl+C stops a shell's foreground command.
func interruptKey(agent bool) []byte {
	if agent {
		return []byte{0x1b}
	}
	return []byte{0x03}
}

// escDebounceWindow is the minimum spacing between two Esc sent to the same
// session, shared by Interrupt (agent Esc) and Answer("no") via escGate.
// Claude Code opens its rewind menu on a second Esc once a session has gone
// idle (P9) — how short its own double-press window actually is was NOT
// measured, so 1s is a deliberately conservative, unmeasured choice: long
// enough to absorb an interrupt immediately followed by declining a prompt,
// or two rapid declines, without risking that window; short enough not to
// block a deliberate second interrupt. Ctrl+C (shells) has no such hazard
// and is never debounced.
const escDebounceWindow = 1 * time.Second

// nowFunc is the clock escGate reads. A var so a test can inject the clock
// instead of sleeping escDebounceWindow.
var nowFunc = time.Now

// escGate reports whether s may be sent an Esc right now. On success it
// records the instant, so the session's NEXT Esc — from either Interrupt or
// Answer("no") — is debounced against this one.
func (s *Session) escGate() error {
	s.escMu.Lock()
	defer s.escMu.Unlock()
	now := nowFunc()
	if !s.lastEscAt.IsZero() && now.Sub(s.lastEscAt) < escDebounceWindow {
		return ErrTooSoon
	}
	s.lastEscAt = now
	return nil
}

// Interrupt stops what a live session is doing. It needs no reply opt-in: it
// can only stop work, never start it (End session is equally unguarded).
// writeAction (Session.Write minus the input mute) marks submitted only on \r,
// which neither key contains. An
// agent's Esc goes through escGate; a shell's Ctrl+C never does.
func (m *Manager) Interrupt(id string) error {
	m.mu.Lock()
	s := m.sessions[id]
	var bin string
	if s != nil {
		bin = s.Bin // guarded by m.mu: ResolveBins backfills it post-reconcile
	}
	m.mu.Unlock()
	if s == nil {
		return ErrNoSession
	}
	s.mu.Lock()
	live := s.status == statusLive
	s.mu.Unlock()
	if !live {
		return ErrNotLive
	}
	if bin == "" {
		return ErrBinUnresolved
	}
	key := interruptKey(isAgentBin(bin))
	if key[0] == 0x1b {
		if err := s.escGate(); err != nil {
			return err
		}
	}
	_, err := s.writeAction(key)
	return err
}

// answerKey maps an answer to the ONE key Claude Code's permission dialog reads
// (measured on 2.1.284: `1` alone selects Yes, Esc alone rejects). Never a \r:
// a stray Enter would land on whatever the agent shows next. There is no
// "always" — that is a standing grant, not an answer.
func answerKey(choice string) ([]byte, error) {
	switch choice {
	case "yes":
		return []byte("1"), nil
	case "no":
		return []byte{0x1b}, nil
	}
	return nil, ErrBadChoice
}

// askHashMatches compares a client's hex SHA-256 with the current AskFull's.
func askHashMatches(askFull, want string) bool {
	sum := sha256.Sum256([]byte(askFull))
	got := hex.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(strings.ToLower(want))) == 1
}

// answerState identifies one specific pending prompt: the transcript path
// plus the pending tool_use's own id (Peek.askID). A REAL id (the normal
// case — Claude Code always writes one) is unique on its own, so path+id
// alone is the call's identity; mtime/size are carried only for the rare
// synthetic-id fallback (see equal) and must never be required for a real
// id. Claude Code keeps appending role-less bookkeeping records
// (last-prompt, mode, ai-title, permission-mode, …) to the transcript while
// a call sits unresolved — parsePeekTailCut skips them (askID/AskFull don't
// move), but they still bump the file's mtime and size, so requiring those
// to match too used to make Answer's own successful write look like a
// changed prompt on the very next read. The zero value never matches a real
// prompt: askSrcPath is always non-empty whenever AskFull is (see
// peekAndBlocked).
type answerState struct {
	path  string
	id    string
	mtime time.Time
	size  int64
}

func stateOf(p Peek) answerState {
	return answerState{path: p.askSrcPath, id: p.askID, mtime: p.askSrcMTime, size: p.askSrcSize}
}

// syntheticAskID reports whether id is toolUseKey's positional fallback
// (peek.go: "\x00%d:%d", used only when a tool_use block carries no id of
// its own — not a shape Claude Code actually writes, but not assumed away
// either). Only that case falls back to the mtime/size read-snapshot in
// answerState.equal: a bare line/block position is not guaranteed to name
// the same call across two separate reads.
func syntheticAskID(id string) bool { return strings.HasPrefix(id, "\x00") }

// equal compares two answerStates as "the same pending call". path+id always
// have to match. For a REAL id that is the whole comparison — the id alone
// already names the call uniquely, and requiring mtime/size too would make
// the memo stop matching on every bookkeeping-record append that leaves the
// call itself untouched (see answerState's doc comment). Only a synthetic id
// also requires mtime+size, since a bare position isn't trustworthy alone.
// Not ==: time.Time carries an optional monotonic reading that plain
// equality can trip on even for the same instant, so mtime is compared with
// Equal.
func (a answerState) equal(b answerState) bool {
	if a.id != b.id || a.path != b.path {
		return false
	}
	if !syntheticAskID(a.id) {
		return true
	}
	return a.size == b.size && a.mtime.Equal(b.mtime)
}

// Answer types one key into a permission dialog. The gates run in this order,
// each with its own error, and all are required:
//  1. the choice is yes|no (checked first, so a malformed call probes nothing);
//  2. a claude session (ErrNotClaude);
//  3. the operator opted in to replies (ErrNotReplyable);
//  4. the session is live (ErrNotLive) — mirrors Interrupt — and, for a yes, not
//     in a box (ErrBoxedYes);
//  5. Claude Code's live registry says it is blocked on a prompt RIGHT NOW
//     (ErrNotBlocked) — never inferred from silence or the transcript alone;
//  6. the current AskFull exists (exactly one pending call, short enough) and
//     its SHA-256 is the one the operator reviewed (ErrPromptChanged);
//  7. that exact prompt has not already been answered (ErrPromptChanged) —
//     the per-session lastAnswered memo, below.
//
// Gate-check through Write is ONE critical section per session, under
// s.answerMu: two concurrent Answer calls, or a double-click that resubmits
// before the UI disables the button, both pass every gate above on an
// UNCHANGED prompt — AskFull only moves once the approved command's
// tool_result lands, which is after the first key is already written.
// Without answerMu + the memo, the worst case was a stray key landing after
// the dialog had already closed: a bare "1" typed as input text into
// whatever came next, or a second Esc opening Claude Code's rewind menu on a
// now-idle session (P9) — not a key reaching some *other*, replacement
// dialog, since the registry+AskFull gates already require a live, matching
// prompt. escGate closes the Esc half of that: Answer("no") shares Interrupt's
// debounce, so two Esc (from either action) within escDebounceWindow refuse
// as ErrTooSoon rather than risk the double-Esc rewind menu.
func (m *Manager) Answer(id, choice, askSHA256 string) error {
	if _, err := answerKey(choice); err != nil {
		return err
	}
	m.mu.Lock()
	s := m.sessions[id]
	var bin string
	if s != nil {
		bin = s.Bin
	}
	repliesOn := m.repliesOn
	m.mu.Unlock()
	if s == nil {
		return ErrNoSession
	}
	// Kill-switch first: remote Yes/No shares the reply opt-in, so a stale
	// replyable=true must not let a key reach the PTY while replies are off.
	if !repliesOn {
		return ErrRepliesDisabled
	}
	if !isClaudeBin(bin) {
		return ErrNotClaude
	}
	s.mu.Lock()
	replyable := s.replyable
	live := s.status == statusLive
	s.mu.Unlock()
	if !replyable {
		return ErrNotReplyable
	}
	if !live {
		return ErrNotLive
	}

	if choice == "yes" && s.boxed() {
		return ErrBoxedYes
	}

	if !s.answerMu.TryLock() {
		return ErrAnswerBusy
	}
	defer s.answerMu.Unlock()
	return m.answerPrompt(s, choice, func(p Peek) bool {
		return p.AskFull != "" && askHashMatches(p.AskFull, askSHA256)
	})
}

// answerPrompt is gates 5 to 7 of Answer and the key itself, shared with
// RemoteAnswer. same is gate 6: whether the pending call is the one that was
// shown. s.answerMu is held by the caller.
func (m *Manager) answerPrompt(s *Session, choice string, same func(Peek) bool) error {
	key, err := answerKey(choice)
	if err != nil {
		return err
	}
	p, havePeek, blocked := m.peekAndBlocked(s.ID)
	if !blocked {
		return ErrNotBlocked
	}
	if !havePeek || p.askID == "" || !same(p) {
		return ErrPromptChanged
	}
	cur := stateOf(p)
	if cur.equal(s.lastAnswered) {
		return ErrPromptChanged
	}
	if choice == "no" {
		if err := s.escGate(); err != nil {
			return err
		}
	}
	if _, err := s.writeAction(key); err != nil {
		return err
	}
	s.lastAnswered = cur
	return nil
}

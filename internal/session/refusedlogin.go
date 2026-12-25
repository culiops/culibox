package session

import (
	"cmp"
	"errors"
	"log"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/launcher"
)

// This file is what a Host session does when its agent's service refuses this
// machine's own sign-in. The agent keeps such a sign-in and still calls it usable
// (launcher.HostLogin), so no start sees it coming: the session's first message
// does, and the agent writes the refusal in the conversation (Peek.LoginRefused).
// The person then picks: the token saved for boxes, or a new sign-in.

// Which sign-in a Host session of the default account started with
// (Session.hostSignIn). "" is every other session.
const (
	hostSignInOwn   = "own"   // this machine's
	hostSignInToken = "token" // the account's saved token, which stood in for it
)

// Info.SavedToken: what can stand in for a refused sign-in.
const (
	savedTokenReady   = "saved"
	savedTokenLocked  = "locked"  // once the store is unlocked
	savedTokenNone    = "none"    // nothing is saved, or it cannot be read
	savedTokenRefused = "refused" // the saved token is what was refused
)

// Info.SignedIn: what a session that UseSavedToken started signs in with.
const (
	signedInToken    = "token"
	signedInNewLogin = "new_login" // the person signed in again since the refusal
	signedInOwnLogin = "own_login" // the refused one still: the token could not be read
)

// signInSwitcher is the launcher's part: whether the saved token can be used now
// (nil, or why not), which sign-in a Host session of agent has (it asks the agent,
// which takes a while), and setting that one aside for the token.
type signInSwitcher interface {
	SavedToken() error
	SignIn(agent string) launcher.SignIn
	SetLoginAside(launcher.SignIn) error
}

var _ signInSwitcher = (*launcher.AgentLauncher)(nil)

var (
	// ErrLoginNotRefused: nothing says the session's sign-in was refused (any more).
	ErrLoginNotRefused = errors.New("this session's login was not refused, so nothing was changed")
	// ErrNotEnded: the agent did not end in time. It may still run, so no second one
	// is started on its conversation.
	ErrNotEnded = errors.New("the agent did not end in time; the saved token is used by the next session you start")
	// ErrLoginAsideAudit refuses to change the sign-in when the row that records it
	// cannot be written (or no auditor is wired): nothing is changed or ended.
	ErrLoginAsideAudit error = &spawnAuditError{
		msg:  "CuliBox could not record that this machine's login is set aside, so nothing was changed; retry shortly",
		base: ErrSpawnAudit,
	}
)

// LoginAsideRecord is what setting this machine's own sign-in aside for the saved
// token asks to have audited.
type LoginAsideRecord struct {
	SessionID, Profile, Actor string
}

func (m *Manager) auditLoginAside(r LoginAsideRecord) error {
	m.mu.Lock()
	a := m.spawnAudit
	m.mu.Unlock()
	if a == nil {
		return ErrLoginAsideAudit
	}
	if err := a.RecordLoginAside(r); err != nil {
		log.Printf("session %s: login_set_aside audit: %v", r.SessionID, err)
		return ErrLoginAsideAudit
	}
	return nil
}

// signInSwitcher is the launcher when it is one, else nil. Not to be called with
// m.mu held.
func (m *Manager) signInSwitcher() signInSwitcher {
	m.mu.Lock()
	defer m.mu.Unlock()
	sw, _ := m.launcher.(signInSwitcher)
	return sw
}

// savedTokenState is Info.SavedToken for a session that started with signIn, which
// was refused.
func (m *Manager) savedTokenState(signIn string) string {
	if signIn == hostSignInToken {
		return savedTokenRefused
	}
	sw := m.signInSwitcher()
	if sw == nil {
		return savedTokenNone
	}
	switch err := sw.SavedToken(); {
	case err == nil:
		return savedTokenReady
	case errors.Is(err, launcher.ErrStoreLocked):
		return savedTokenLocked
	}
	return savedTokenNone
}

// applyLoginNeed marks a session whose agent cannot work until the person deals
// with its sign-in: over "", "turn", "sso" and "store_locked", since the agent
// needs this one first. A prompt to answer ("ask") is not there with a refusal.
func applyLoginNeed(in *Info, saved string) {
	if in.Exited || in.Need == "ask" {
		return
	}
	in.Need, in.SavedToken = "login", saved
}

// refusedSignIn is which sign-in a session's refusal was about, asked when the
// refusal was first seen: another session's /login can change it while this one
// still shows the refusal. in is zero until the agent answered. Session.mu
// guards both.
type refusedSignIn struct {
	in launcher.SignIn
}

// noteRefusedSignIn asks once for each refusal of s, and forgets when it is over.
// It does not wait.
func (m *Manager) noteRefusedSignIn(s *Session, refused bool) {
	s.mu.Lock()
	was := s.refused
	switch {
	case !refused:
		s.refused = nil
	case was == nil:
		s.refused = &refusedSignIn{}
	}
	now := s.refused
	s.mu.Unlock()
	if now == nil || now == was {
		return
	}
	if sw := m.signInSwitcher(); sw != nil {
		go func() {
			in := sw.SignIn(s.Agent)
			s.mu.Lock()
			now.in = in
			s.mu.Unlock()
		}()
	}
}

// signedInAgain reports whether in is another sign-in than the one s was refused
// with, as far as that is known.
func (s *Session) signedInAgain(in launcher.SignIn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused == nil || in.Login != launcher.HostLoginUsable {
		return false
	}
	switch was := s.refused.in; was.Login {
	case launcher.HostLoginUsable:
		return was.Mark != in.Mark
	case launcher.HostLoginEnded:
		return true
	}
	return false
}

// endForSignIn is how long UseSavedToken waits for the agent to be gone, once the
// backend was told to end it (which waits for the process itself).
const endForSignIn = 5 * time.Second

// UseSavedToken sets this machine's refused sign-in aside for the token saved on
// the default account, then ends the agent of session id and starts it again on
// the same conversation, with the token. Everything that can say no is asked
// first: a refusal leaves the session as it is. Later Host sessions get the token
// too, until the person signs in again (launcher.SetLoginAside). When they did
// since the refusal, nothing is set aside and the session starts on the new
// sign-in. signedIn is Info.SignedIn; actor is Restart's.
func (m *Manager) UseSavedToken(id, actor string) (ns *Session, signedIn string, err error) {
	m.mu.Lock()
	s, backend := m.sessions[id], m.backend
	m.mu.Unlock()
	if s == nil {
		return nil, "", ErrNoSession
	}
	s.mu.Lock()
	live := s.status == statusLive
	s.mu.Unlock()
	if !live {
		return nil, "", ErrNotLive
	}
	sw := m.signInSwitcher()
	refused := func() bool {
		p, ok, _ := m.peekAndReg(id)
		return ok && p.LoginRefused
	}
	if sw == nil || s.hostSignIn != hostSignInOwn || !refused() {
		return nil, "", ErrLoginNotRefused
	}
	if err := sw.SavedToken(); err != nil {
		return nil, "", err
	}
	in := sw.SignIn(s.Agent)
	if in.Login == launcher.HostLoginUnknown {
		return nil, "", launcher.ErrLoginUnknown
	}
	if !refused() { // it was a while: the person can have gone on in the session
		return nil, "", ErrLoginNotRefused
	}
	again := s.signedInAgain(in)
	if in.Login == launcher.HostLoginUsable && !again { // an ended one gives way to the token by itself
		if err := m.auditLoginAside(LoginAsideRecord{SessionID: id, Profile: s.Agent, Actor: cmp.Or(actor, "web")}); err != nil {
			return nil, "", err
		}
		if err := sw.SetLoginAside(in); err != nil {
			return nil, "", err
		}
	}

	// The row stays while the agent ends, as when it exits by itself: Restart
	// starts from it, and is still there to try again with when the start fails.
	if backend != nil {
		_ = backend.Kill(id)
	} else {
		_ = s.signal(syscall.SIGTERM)
	}
	select {
	case <-s.done:
	case <-time.After(endForSignIn):
		return nil, "", ErrNotEnded
	}
	if ns, err = m.Restart(id, actor); err != nil {
		return nil, "", err
	}
	m.carryShellsTo(id, ns.ID, actor) // they were beside a session that did not end for the person
	switch {
	case ns.hostSignIn == hostSignInToken:
		return ns, signedInToken, nil
	case again:
		return ns, signedInNewLogin, nil
	}
	return ns, signedInOwnLogin, nil
}

package session

import (
	"cmp"
	"errors"
	"log"
	"sync"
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

	savedTokenChecking = "checking" // not known yet
	savedTokenUnknown  = "unknown"  // nor is what was refused: the agent did not answer
	savedTokenOther    = "other"    // it is not for this session (Info.LoginOther)
)

// Info.SignedIn: what a session that UseSavedToken started signs in with.
const (
	signedInToken    = "token"
	signedInNewLogin = "new_login" // the person signed in again since the refusal
	signedInOwnLogin = "own_login" // the refused one still: the token could not be read
)

// signInSwitcher is the launcher's part: whether the saved token can be used now
// (nil, or why not; a keychain may take its time over it), which sign-in a Host
// session started as spec has (it asks the agent, which takes a while), and setting
// that one aside for the token.
type signInSwitcher interface {
	SavedToken() error
	SignIn(spec launcher.SpawnSpec) launcher.SignIn
	SetLoginAside(launcher.SignIn) error
}

var _ signInSwitcher = (*launcher.AgentLauncher)(nil)

var (
	// ErrLoginNotRefused: nothing says the session's sign-in was refused (any more).
	ErrLoginNotRefused = errors.New("this session's login was not refused, so nothing was changed")
	// ErrNotEnded: the agent did not end in time. It may still run, so no second one
	// is started on its conversation.
	ErrNotEnded = errors.New("the agent did not end in time; the saved token is used by the next session you start")
	// ErrSavedTokenSlow: the place the saved token is kept in did not answer in time.
	ErrSavedTokenSlow = errors.New("the place your token is saved in did not answer, so nothing was changed; try again in a moment")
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

var ( // a test lowers them
	// savedTokenFresh is how old the list's answer about the saved token may be
	// before it asks again, savedTokenKeep how old one it still shows meanwhile.
	savedTokenFresh = 2 * time.Second
	savedTokenKeep  = 30 * time.Second
	// savedTokenSlow is when a source that has not answered counts as one that
	// cannot be read: a keychain can wait for the person.
	savedTokenSlow = 5 * time.Second
	// signInRetry is when an agent that did not say which sign-in there is, is asked
	// again.
	signInRetry = time.Minute
)

// savedTokenLook is the list's answer about the saved token: one for all sessions,
// asked for beside the list, one question at a time.
type savedTokenLook struct {
	mu    sync.Mutex
	state string    // "" before the first answer
	at    time.Time // when it came
	began time.Time // when the question that runs began, zero when none does
}

// savedTokenNow is whether the saved token can be used, as far as that is known. It
// never waits: the list asks every second, and the source can be slow.
func (m *Manager) savedTokenNow() string {
	sw := m.signInSwitcher()
	if sw == nil {
		return savedTokenNone
	}
	l := &m.savedToken
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.began.IsZero() && time.Since(l.at) >= savedTokenFresh {
		l.began = time.Now()
		go func() {
			state := savedTokenWord(sw.SavedToken())
			l.mu.Lock()
			defer l.mu.Unlock()
			l.state, l.at, l.began = state, time.Now(), time.Time{}
		}()
	}
	switch {
	case l.state != "" && time.Since(l.at) < savedTokenKeep:
		return l.state
	case !l.began.IsZero() && time.Since(l.began) >= savedTokenSlow:
		return savedTokenNone
	}
	return savedTokenChecking
}

// savedTokenIn is the launcher's SavedToken, or ErrSavedTokenSlow after d.
func savedTokenIn(sw signInSwitcher, d time.Duration) error {
	said := make(chan error, 1)
	go func() { said <- sw.SavedToken() }()
	wait := time.NewTimer(d)
	defer wait.Stop()
	select {
	case err := <-said:
		return err
	case <-wait.C:
		return ErrSavedTokenSlow
	}
}

// savedTokenWord is what the launcher's SavedToken said, in Info.SavedToken's words.
func savedTokenWord(err error) string {
	switch {
	case err == nil:
		return savedTokenReady
	case errors.Is(err, launcher.ErrStoreLocked):
		return savedTokenLocked
	}
	return savedTokenNone
}

// loginCard is Info.SavedToken and Info.LoginOther.
type loginCard struct {
	saved string
	other *launcher.OtherSignIn
}

// loginCardOf is the card of a session that started with signIn, whose refusal was
// about was.
func (m *Manager) loginCardOf(signIn string, was refusedSignIn) loginCard {
	other := was.in.Other
	if signIn == hostSignInToken && (other.Kind == launcher.OtherRoute || other.Kind == launcher.OtherUnknown) {
		other = launcher.OtherSignIn{} // the token is what signed it in, wherever that went
	}
	switch {
	case was.at.IsZero():
		return loginCard{saved: savedTokenChecking}
	case other.Kind != "":
		return loginCard{savedTokenOther, &other}
	case signIn == hostSignInToken:
		return loginCard{saved: savedTokenRefused}
	case was.in.Login == launcher.HostLoginUnknown:
		return loginCard{saved: savedTokenUnknown}
	}
	return loginCard{saved: m.savedTokenNow()}
}

// applyLoginNeed marks a session whose agent could not sign in (how: see
// Peek.LoginRefused) and cannot work until the person deals with it: over "",
// "turn", "sso" and "store_locked", since the agent needs this one first. A prompt
// to answer ("ask") is not there with a refusal.
func applyLoginNeed(in *Info, how string, c loginCard) {
	if in.Exited || in.Need == "ask" {
		return
	}
	in.Need, in.LoginRefused, in.SavedToken, in.LoginOther = "login", how, c.saved, c.other
}

// refusedSignIn is which sign-in a session's refusal was about, asked when the
// refusal was first seen: another session's /login can change it while this one
// still shows the refusal. at is when the agent answered, zero until then; asking
// is set while it is asked. Session.mu guards all of it.
type refusedSignIn struct {
	in     launcher.SignIn
	at     time.Time
	asking bool
}

// noteRefusedSignIn asks once for each refusal of s, again after signInRetry when
// the agent did not say, and forgets when the refusal is over. It gives what is
// known and does not wait.
func (m *Manager) noteRefusedSignIn(s *Session, refused bool) refusedSignIn {
	s.mu.Lock()
	if !refused {
		over := s.refused != nil
		s.refused = nil
		s.mu.Unlock()
		if over {
			m.saveRefusedSignIn(s)
		}
		return refusedSignIn{}
	}
	defer s.mu.Unlock()
	if s.refused == nil {
		s.refused = &refusedSignIn{}
	}
	now := s.refused
	if now.asking || !now.at.IsZero() && (now.in.Login != launcher.HostLoginUnknown || time.Since(now.at) < signInRetry) {
		return *now
	}
	now.asking = true
	go func() {
		in := launcher.SignIn{Login: launcher.HostLoginUnknown}
		if sw := m.signInSwitcher(); sw != nil {
			m.signInMu.Lock()
			in = sw.SignIn(s.signInSpec())
			m.signInMu.Unlock()
		}
		s.mu.Lock()
		now.in, now.at, now.asking = in, time.Now(), false
		s.mu.Unlock()
		m.saveRefusedSignIn(s)
	}()
	return *now
}

// saveRefusedSignIn records what the agent said of the refusal s shows, or that there
// is none: after a restart of CuliBox another login can be there, and asking then
// would take that one for the refused one.
func (m *Manager) saveRefusedSignIn(s *Session) {
	s.convMu.Lock()
	defer s.convMu.Unlock()
	var in *launcher.SignIn
	s.mu.Lock()
	if r := s.refused; r != nil && r.in.Login != launcher.HostLoginUnknown && !r.at.IsZero() {
		was := r.in
		in = &was
	}
	s.mu.Unlock()
	m.mu.Lock()
	sc := m.sidecar
	m.mu.Unlock()
	if sc != nil {
		sc.setRefusedSignIn(s.ID, in)
	}
}

// signInSpec is the start of s as far as it decides how its agent signs in.
func (s *Session) signInSpec() launcher.SpawnSpec {
	return launcher.SpawnSpec{Agent: s.Agent, Cwd: s.Cwd, Options: s.options}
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
// the same conversation, with the token. The sign-in, the token and the audit are
// asked about first: a no from one of them leaves the session as it is. The start
// itself (Restart) can still say no once the agent has ended, as after any exit:
// the row is there then, and Restart goes on from it. Later Host sessions get the
// token too, until the person signs in again (launcher.SetLoginAside). When they
// did since the refusal, nothing is set aside and the session starts on the new
// sign-in. signedIn is Info.SignedIn; actor is Restart's.
func (m *Manager) UseSavedToken(id, actor string) (ns *Session, signedIn string, err error) {
	m.mu.Lock()
	s, backend := m.sessions[id], m.backend
	m.mu.Unlock()
	if s == nil {
		return nil, "", ErrNoSession
	}
	s.mu.Lock()
	live, busy := s.status == statusLive, s.switching
	if live {
		s.switching = true
	}
	s.mu.Unlock()
	switch {
	case !live:
		return nil, "", ErrNotLive
	case busy: // pressed twice, or on two pages
		return nil, "", ErrRestarting
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.switching = false
	}()
	sw := m.signInSwitcher()
	refused := func() bool {
		p, ok, _ := m.peekAndReg(id)
		return ok && p.LoginRefused != ""
	}
	if sw == nil || s.hostSignIn != hostSignInOwn || !refused() {
		return nil, "", ErrLoginNotRefused
	}
	in := sw.SignIn(s.signInSpec())
	switch {
	case in.Other.Kind != "": // whatever the token is like
		return nil, "", launcher.ErrOtherSignIn
	case in.Login == launcher.HostLoginUnknown:
		return nil, "", launcher.ErrLoginUnknown
	}
	if err := savedTokenIn(sw, savedTokenSlow); err != nil {
		return nil, "", err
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

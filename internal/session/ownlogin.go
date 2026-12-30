package session

import (
	"errors"
	"log"
	"slices"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// boundOwnLoginKinds is the host_own_login kinds a profile binds, in the fixed
// order github, aws. AWS is bound by the legacy inline binding or any named
// connection; GitHub by its binding or any PAT (a machine login for GitHub
// drops both).
func boundOwnLoginKinds(aws *config.AWSBinding, conns []config.AWSConnection, gh *config.GitHubBinding, pats []config.StaticToken) []string {
	var out []string
	if gh != nil || len(pats) > 0 {
		out = append(out, launcher.OwnLoginGitHub)
	}
	if aws != nil || len(conns) > 0 {
		out = append(out, launcher.OwnLoginAWS)
	}
	return out
}

// ownLoginStillBound is the recorded host_own_login kinds the profile still
// binds, in order. A Restart keeps the choice only for those: a kind the
// profile lost has nothing left to override, and refusing the restart (or
// flipping the kind back to the broker) would both be wrong. A kind the
// profile gained is not in kinds, so it goes through the broker. It resolves
// through the same launcher interfaces as Spawn; on a resolver error it
// returns kinds unchanged so Spawn reports that error.
func (m *Manager) ownLoginStillBound(agent string, kinds []string) []string {
	if len(kinds) == 0 {
		return nil
	}
	var aws *config.AWSBinding
	var gh *config.GitHubBinding
	var conns []config.AWSConnection
	var pats []config.StaticToken
	if r, ok := m.launcher.(AWSResolver); ok {
		aws = r.AWSFor(agent)
	}
	if r, ok := m.launcher.(GitHubResolver); ok {
		gh = r.GitHubFor(agent)
	}
	if r, ok := m.launcher.(AWSConnResolver); ok {
		var err error
		if conns, err = r.AWSConnectionsFor(agent); err != nil {
			return kinds
		}
	}
	if r, ok := m.launcher.(TokenResolver); ok {
		var err error
		if _, pats, err = r.TokensFor(agent); err != nil {
			return kinds
		}
	}
	bound := boundOwnLoginKinds(aws, conns, gh, pats)
	var out []string
	for _, k := range kinds {
		if slices.Contains(bound, k) {
			out = append(out, k)
		}
	}
	return out
}

// defaultOwnLogin is the host_own_login a Host start that sent none gets (D8,
// #414): GitHub when the profile binds it (bound, boundOwnLoginKinds) and this
// machine has its own GitHub login (machine), else none. AWS is never chosen
// for the user (founder decision D8): it stays on the binding unless the start
// names it.
func defaultOwnLogin(bound, machine []string) []string {
	if slices.Contains(bound, launcher.OwnLoginGitHub) && slices.Contains(machine, launcher.OwnLoginGitHub) {
		return []string{launcher.OwnLoginGitHub}
	}
	return nil
}

// SetOwnLogins installs the source of the kinds this machine has its own login
// for (hostlogin.Cache.Kinds). It is called outside the Manager's lock. Without
// one a Host start that sent no host_own_login defaults to none.
func (m *Manager) SetOwnLogins(f func() []string) {
	m.mu.Lock()
	m.machineLogins = f
	m.mu.Unlock()
}

// ownLogins is the kinds this machine has its own login for; nil when no
// source is set.
func (m *Manager) ownLogins() []string {
	m.mu.Lock()
	f := m.machineLogins
	m.mu.Unlock()
	if f == nil {
		return nil
	}
	return f()
}

// HostOwnLoginRecord is what a Host spawn that takes GitHub and/or AWS from
// this machine's own login asks to have audited: who, for which profile, in
// which directory, which kinds. Kinds are the effective ones.
type HostOwnLoginRecord struct {
	SessionID, Profile, Cwd, Actor string
	Kinds                          []string
}

// SpawnEnvRecord is what a spawn that passes its profile's env or secrets, or
// an account token, asks to have audited (#414 D6): the names, never a value.
// Tier is "box" or "host"; Env is sorted, Secrets in profile order.
type SpawnEnvRecord struct {
	SessionID, Profile, Tier, Actor string
	Env, Secrets                    []string
	AccountToken                    bool
}

// HostAckRecord is what a Host start with bindings or drops asks to have audited
// (#427): who, which profile, what the run keeps as its default credentials
// (Keeps, the binding kinds: "AWS", "GitHub", "token") and what it drops (Drops,
// short noun phrases from config.HostDrops). Saved says where the consent came
// from: true when the profile is saved as Host and the run drops nothing, since
// the save never covers a drop; else the start picked it.
type HostAckRecord struct {
	SessionID, Profile, Actor string
	Saved                     bool
	Keeps, Drops              []string
}

// HostLoginRecord is what a login session on this machine (spec.Login on a
// non-default account, on Host) asks to have audited (#427).
type HostLoginRecord struct {
	SessionID, Profile, Account, Actor string
}

// ResumeRecord is what a start that goes on with a conversation a person picked in
// the list of past ones asks to have audited: which one, and where it is kept.
type ResumeRecord struct {
	SessionID, Profile, Actor string
	Place, AgentSessionID     string
}

// SessionEndRecord is what ending a clone session with work not home asks to
// have audited (#427): how many branches are not home, and how many files in
// the work tree no commit has (UncommittedCut: the count is a floor).
type SessionEndRecord struct {
	SessionID, Profile, Actor string
	Branches, Uncommitted     int
	UncommittedCut            bool
}

// SpawnAudit writes the audit rows of a spawn: host_bindings_ack, host_login,
// host_own_login, spawn_env and session_resume. All five are called before the process starts;
// login_set_aside is written before the sign-in changes (UseSavedToken);
// an error refuses the spawn, except a spawn_env row of env names only
// (auditSpawnEnv). RecordSessionEndNotHome is called by Kill from its own goroutine
// and is best-effort: an error is logged and the end never waits on it.
type SpawnAudit interface {
	RecordHostAck(HostAckRecord) error
	RecordHostLogin(HostLoginRecord) error
	RecordHostOwnLogin(HostOwnLoginRecord) error
	RecordSpawnEnv(SpawnEnvRecord) error
	RecordResume(ResumeRecord) error
	RecordLoginAside(LoginAsideRecord) error
	RecordSessionEndNotHome(SessionEndRecord) error
}

// ErrSpawnAudit refuses a Host spawn that uses this machine's login when its
// audit row cannot be written (or no auditor is wired): nothing is started.
var ErrSpawnAudit = errors.New("CuliBox could not audit this Host session's use of this machine's login, so it was not started; retry shortly")

// ErrSpawnEnvAudit refuses a spawn, on either tier, that passes a secret or an
// account token when its spawn_env row cannot be written (or no auditor is
// wired): nothing is started. It wraps ErrSpawnAudit, so the API answers it the
// same way, but it has words of its own: the Host own-login text would be wrong
// for a Box start.
var ErrSpawnEnvAudit error = &spawnAuditError{
	msg:  "CuliBox could not audit which secrets this session gets, so it was not started; retry shortly",
	base: ErrSpawnAudit,
}

// ErrHostAckAudit refuses a Host start whose acknowledgement (host_bindings_ack)
// cannot be written (or no auditor is wired): nothing is started. It wraps
// ErrSpawnAudit and has words of its own: the own-login text would be wrong.
var ErrHostAckAudit error = &spawnAuditError{
	msg:  "CuliBox could not record this Host start, so it was not started; retry shortly",
	base: ErrSpawnAudit,
}

// ErrHostLoginAudit refuses a login on this machine whose host_login row cannot
// be written (or no auditor is wired): nothing is started.
var ErrHostLoginAudit error = &spawnAuditError{
	msg:  "CuliBox could not record this login on this machine, so it was not started; retry shortly",
	base: ErrSpawnAudit,
}

// ErrResumeAudit refuses to go on with a picked conversation whose session_resume
// row cannot be written (or no auditor is wired): nothing is started.
var ErrResumeAudit error = &spawnAuditError{
	msg:  "CuliBox could not record that this conversation goes on, so it was not started; retry shortly",
	base: ErrSpawnAudit,
}

// spawnAuditError is an audit refusal with its own text that still matches
// errors.Is(err, base).
type spawnAuditError struct {
	msg  string
	base error
}

func (e *spawnAuditError) Error() string { return e.msg }
func (e *spawnAuditError) Unwrap() error { return e.base }

// SetSpawnAudit installs the auditor of host_own_login and spawn_env rows.
// Without one a spawn that needs a row is refused (fail closed); one with env
// names only goes on (auditSpawnEnv).
func (m *Manager) SetSpawnAudit(a SpawnAudit) {
	m.mu.Lock()
	m.spawnAudit = a
	m.mu.Unlock()
}

// auditHostOwnLogin writes the row for a Host spawn with a non-empty choice.
func (m *Manager) auditHostOwnLogin(r HostOwnLoginRecord) error {
	m.mu.Lock()
	a := m.spawnAudit
	m.mu.Unlock()
	if a == nil {
		return ErrSpawnAudit
	}
	if err := a.RecordHostOwnLogin(r); err != nil {
		log.Printf("session %s: host_own_login audit: %v", r.SessionID, err)
		return ErrSpawnAudit
	}
	return nil
}

// auditHostAck writes the host_bindings_ack row (#427). Fail closed: no row, no
// start.
func (m *Manager) auditHostAck(r HostAckRecord) error {
	m.mu.Lock()
	a := m.spawnAudit
	m.mu.Unlock()
	if a == nil {
		return ErrHostAckAudit
	}
	if err := a.RecordHostAck(r); err != nil {
		log.Printf("session %s: host_bindings_ack audit: %v", r.SessionID, err)
		return ErrHostAckAudit
	}
	return nil
}

// auditHostLogin writes the host_login row (#427). Fail closed.
func (m *Manager) auditHostLogin(r HostLoginRecord) error {
	m.mu.Lock()
	a := m.spawnAudit
	m.mu.Unlock()
	if a == nil {
		return ErrHostLoginAudit
	}
	if err := a.RecordHostLogin(r); err != nil {
		log.Printf("session %s: host_login audit: %v", r.SessionID, err)
		return ErrHostLoginAudit
	}
	return nil
}

// auditResume writes the session_resume row. Fail closed.
func (m *Manager) auditResume(r ResumeRecord) error {
	m.mu.Lock()
	a := m.spawnAudit
	m.mu.Unlock()
	if a == nil {
		return ErrResumeAudit
	}
	if err := a.RecordResume(r); err != nil {
		log.Printf("session %s: session_resume audit: %v", r.SessionID, err)
		return ErrResumeAudit
	}
	return nil
}

// auditSpawnEnv writes the spawn_env row (#414 D6). A spawn that passes a
// secret (a store value or the account token) is refused with ErrSpawnEnvAudit
// when the row cannot be written: no row, no start. With env names only the
// failure is logged and the start goes on: that row holds no secret, and
// refusing every start on an audit hiccup would cost more than it protects.
func (m *Manager) auditSpawnEnv(r SpawnEnvRecord) error {
	m.mu.Lock()
	a := m.spawnAudit
	m.mu.Unlock()
	err := errors.New("no auditor is set")
	if a != nil {
		err = a.RecordSpawnEnv(r)
	}
	if err == nil {
		return nil
	}
	if len(r.Secrets) > 0 || r.AccountToken {
		log.Printf("session %s: spawn_env audit: %v; not starting it", r.SessionID, err)
		return ErrSpawnEnvAudit
	}
	log.Printf("session %s: spawn_env audit: %v; starting it anyway (env names only)", r.SessionID, err)
	return nil
}

// ownLoginGuard is the Host guardrail without the kinds the user took from this
// machine's own login: they never went through a binding, so the node-missing
// item must not name them.
func ownLoginGuard(guard, own []string) []string {
	var out []string
	for _, g := range guard {
		if g == "GitHub binding" && slices.Contains(own, launcher.OwnLoginGitHub) ||
			g == "AWS binding" && slices.Contains(own, launcher.OwnLoginAWS) {
			continue
		}
		out = append(out, g)
	}
	return out
}

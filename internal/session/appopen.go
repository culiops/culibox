package session

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// An app's Open session (apps slice 1g, way B) is an interactive session over
// a copy of an agent step's conversation, in a box the apps layer prepared:
// its own egress principal, no credentials, a time limit. The session layer
// runs the box's docker CLI under the backend like any session and lists it
// under its project, but it never builds, wraps or binds anything for it, and
// it never comes back: the principal lives only in this process, so Reconcile
// ends such a session instead of reattaching it, and it cannot be restarted.
// The guards in shared code are keyed on Session.appOpen (G1-G6 in the design).

// ErrNotRestartable is Restart's refusal of an Open session, and the
// RestartBlocked text of its row.
var ErrNotRestartable = errors.New("an Open session from an app run cannot be restarted; open it again from the run")

// AppOpenRecord is what an Open session keeps in the sidecar (app_open). Its
// presence marks the record as never restartable: Reconcile ends the session
// and drops the record.
type AppOpenRecord struct {
	Instance string `json:"instance"` // the app instance's id
	Run      string `json:"run"`
	Step     string `json:"step"`
	OpenID   string `json:"open_id"` // the open folder's 16 hex
	Box      string `json:"box"`     // ab-step-<OpenID>
}

// AppOpenSpec is what the apps seam hands SpawnAppOpen: a prebuilt box.
type AppOpenSpec struct {
	// Project lists the session under it: Agent is Project and the id is
	// "<project>-<n>" (nextIDLocked).
	Project string
	// Name is the row's label ("<app> · <step> · run <8 hex>"), capped.
	Name string
	// Account is the agent account, for display only.
	Account string
	// WorkspaceRoot is the folder the page groups the row under (Info.WorkspaceRoot),
	// the project's own, as an ordinary session of it gets. Display only: Cwd stays
	// empty (BoxedCwds reads Cwd, and the boxed-workspace registry must not be seeded),
	// and it is not persisted (the record is dropped at boot).
	WorkspaceRoot string
	// Argv is the whole docker CLI argv, the absolute docker binary first.
	Argv []string
	// Env is the values of the argv's -e names (NAME=value), never in Argv.
	// The process runs under launcher.CuratedEnv plus these, as a boxed
	// session runs under the curated base Build composes from.
	Env []string
	// Record is persisted, and names what the session belongs to.
	Record AppOpenRecord
	// End removes the box, the principal and the copy. The session layer
	// calls it exactly once, on whichever end path comes first in this
	// process, never under a lock. It is not called when SpawnAppOpen fails:
	// the caller's error path owns the clean-up then.
	End func()
}

// appOpenAgentBin is in appopen_claude.go: the agent the open box runs.

// SpawnAppOpen starts an Open session from a prebuilt box argv. It is the
// publication tail of spawn and nothing before it: no launcher, no box layer,
// no egress, broker, Library, clone or Desk. If the backend cannot start the
// process, startProcess tears down what it made and the error is returned.
func (m *Manager) SpawnAppOpen(spec AppOpenSpec) (*Session, error) {
	if err := validAppOpen(spec); err != nil {
		return nil, err
	}
	m.mu.Lock()
	id := m.nextIDLocked(spec.Project)
	m.mu.Unlock()
	env := slices.Concat(launcher.CuratedEnv(), spec.Env)
	cmd, ptmx, out, err := m.startProcess(id, launcher.SpawnSpec{}, spec.Argv, env, false)
	if err != nil {
		return nil, err
	}
	created := time.Now()
	base := deriveName(spec.Name, "", id)
	rec := spec.Record
	acct := m.canonicalAccount(spec.Account)
	m.mu.Lock()
	// As in spawn: uniqueness in the critical section that publishes, and an
	// exited namesake does not count.
	name := uniqueName(base, func(n string) bool {
		for _, other := range m.sessions {
			other.mu.Lock()
			collide := other.name == n && other.status != statusExited
			other.mu.Unlock()
			if collide {
				return true
			}
		}
		return false
	})
	sess := newSessionFrom(id, spec.Project, name, "", created, cmd, ptmx, out, m.ringCap, m.backend)
	sess.Runtime = config.RuntimeBox
	sess.Bin = appOpenAgentBin
	sess.Account, sess.canonAccount = acct, m.canonicalAccount
	sess.WorkspaceRoot = spec.WorkspaceRoot
	sess.onSubmitted = m.submittedHook(id)
	sess.agentKind = isAgentBin(appOpenAgentBin) // before publication: no reader can see sess yet
	sess.appOpen = &rec
	sess.appOpenEnd = spec.End
	sess.seat = seatOf(id, created)
	m.sessions[id] = sess
	sc := m.sidecar
	m.mu.Unlock()
	if sc != nil {
		recCopy := rec
		sc.put(id, sessionMeta{Agent: spec.Project, Name: name, Created: created, Runtime: config.RuntimeBox, Account: acct, AppOpen: &recCopy})
	}
	m.watchRetention(id, sess)
	return sess, nil
}

// validAppOpen refuses a spec SpawnAppOpen cannot run: the project names the
// id (the abduco session and its pidfile), so it is one plain path element.
func validAppOpen(spec AppOpenSpec) error {
	p := spec.Project
	switch {
	case p == "" || p == "." || p == ".." || strings.HasPrefix(p, "-") || strings.ContainsAny(p, `/\`) ||
		strings.IndexFunc(p, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return errors.New("session: an Open session needs a project name")
	case len(spec.Argv) == 0 || !filepath.IsAbs(spec.Argv[0]):
		return errors.New("session: an Open session needs an absolute command")
	case spec.Record.OpenID == "":
		return errors.New("session: an Open session needs its open id")
	case spec.End == nil:
		return errors.New("session: an Open session needs its end")
	}
	return nil
}

// releaseAppOpen runs an Open session's End once, however the session ended
// (its exit, Kill, the retention prune, a detach). The second caller waits for
// the first to finish. Callers hold no lock: End may take tens of seconds.
func (m *Manager) releaseAppOpen(s *Session) {
	if s.appOpen == nil {
		return
	}
	s.appOpenOnce.Do(s.appOpenEnd)
}

// appOpenSessions is every listed Open session, live or retained.
func (m *Manager) appOpenSessions() []*Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Session
	for _, s := range m.sessions {
		if s.appOpen != nil {
			out = append(out, s)
		}
	}
	return out
}

// EndAppOpens ends every listed Open session (KillAs, in parallel) and returns
// how many it ended. A graceful stop calls it before egress stops, so each
// End can still remove its principal. It returns when every End has run.
func (m *Manager) EndAppOpens(actor string) int {
	var n atomic.Int32
	var wg sync.WaitGroup
	for _, s := range m.appOpenSessions() {
		wg.Go(func() {
			if m.KillAs(s.ID, actor) == nil {
				n.Add(1)
			}
			m.releaseAppOpen(s) // already removed by a racing path: wait for its End
		})
	}
	wg.Wait()
	return int(n.Load())
}

// LiveAppOpens is the OpenID of every listed Open session (live, or ended and
// still retained, whose End may still run): the folders the crash sweeper
// keeps.
func (m *Manager) LiveAppOpens() map[string]bool {
	out := map[string]bool{}
	for _, s := range m.appOpenSessions() {
		out[s.appOpen.OpenID] = true
	}
	return out
}

// endAppOpenRecords is Reconcile's G5: an Open session never comes back, since
// its principal died with the last process. A live one is ended (the box goes
// with the boot sweep), every such record is dropped, and none is left in meta
// or the alive set, so nothing adopts, reattaches or restores it. Counters are
// still seeded from every listed id by Reconcile.
func (m *Manager) endAppOpenRecords(sc *sidecar, meta map[string]sessionMeta, aliveSet map[string]bool, aliveIDs []string) []string {
	for id, md := range meta {
		if md.AppOpen == nil {
			continue
		}
		if aliveSet[id] {
			_ = m.backend.Kill(id)
			delete(aliveSet, id)
		}
		if sc != nil {
			sc.remove(id)
		}
		delete(meta, id)
	}
	return slices.DeleteFunc(aliveIDs, func(id string) bool { return !aliveSet[id] })
}

package session

import (
	"errors"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// An agent updates itself on disk while its sessions go on with the version they
// were started with. A Host session whose agent is older than the installed one can
// be started again on it, with its conversation (UpdateAgent). A box is not asked:
// its agent comes with the box image.

var (
	// ErrNoAgentUpdate refuses an UpdateAgent that would change nothing.
	ErrNoAgentUpdate = errors.New("no newer version of this session's agent is installed, so nothing was changed")
	// ErrAgentBusy refuses one that would cut the agent off.
	ErrAgentBusy = errors.New("the agent is working or waits for your answer; try again when its turn has ended")
	// ErrAgentNotEnded: it was told to end and did not in time. It may still.
	ErrAgentNotEnded = errors.New("the agent did not end in time; use Restart once the session shows as ended")
)

// agentVersionRe is a released version. Anything else is not known to be older or
// newer than another.
var agentVersionRe = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$`)

// newerVersion reports whether a is a later release than b; false unless both are releases.
func newerVersion(a, b string) bool {
	if !agentVersionRe.MatchString(a) || !agentVersionRe.MatchString(b) {
		return false
	}
	parts := func(v string) (n []int) {
		for _, p := range strings.Split(v, ".") {
			i, _ := strconv.Atoi(p)
			n = append(n, i)
		}
		return n
	}
	return slices.Compare(parts(a), parts(b)) > 0
}

const (
	versionFresh = 30 * time.Second // how old an answer may be
	versionRetry = 10 * time.Minute // after a program that did not say its version
)

// HostProgramResolver is implemented by launchers that say which program a Host start
// of a project runs. Optional, like BinResolver: without it no version is known.
type HostProgramResolver interface {
	HostProgram(agent string) (launcher.Program, bool)
}

var _ HostProgramResolver = (*launcher.AgentLauncher)(nil)

func hostProgramOf(l any) func(string) (launcher.Program, bool) {
	if r, ok := l.(HostProgramResolver); ok {
		return r.HostProgram
	}
	return func(string) (launcher.Program, bool) { return launcher.Program{}, false }
}

// installedVersions knows the version of the agent that a Host start of a project
// would run. It asks a program again only when its file is another one.
// The zero value knows none.
type installedVersions struct {
	program func(agent string) (launcher.Program, bool)
	ask     func(launcher.Program) string

	mu sync.Mutex
	of map[string]*installedVersion // by project
}

type installedVersion struct {
	program launcher.Program
	file    string // program.File, links followed
	size    int64
	mod     time.Time
	version string // "": it did not say
	looked  time.Time
	asked   time.Time
	busy    chan struct{} // closed when the look under way ends; nil: none
}

// get is the version for the project as last seen, "" when it is not known. It never
// waits: an answer that is not fresh is looked up for the next call.
func (v *installedVersions) get(agent string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	is := v.entry(agent)
	if is.busy == nil && time.Since(is.looked) > versionFresh {
		is.busy = make(chan struct{})
		go v.look(agent, is)
	}
	return is.version
}

// now is get with a look of its own, or the end of the one under way.
func (v *installedVersions) now(agent string) string {
	v.mu.Lock()
	is := v.entry(agent)
	wait := is.busy
	if wait == nil {
		is.busy = make(chan struct{})
	}
	v.mu.Unlock()
	if wait == nil {
		v.look(agent, is)
	} else {
		<-wait
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return is.version
}

// entry needs v.mu.
func (v *installedVersions) entry(agent string) *installedVersion {
	is := v.of[agent]
	if is == nil {
		if v.of == nil {
			v.of = map[string]*installedVersion{}
		}
		is = &installedVersion{}
		v.of[agent] = is
	}
	return is
}

// look is for the one that set is.busy.
func (v *installedVersions) look(agent string, is *installedVersion) {
	next := installedVersion{}
	defer func() { // also after a panic: others wait for the end
		v.mu.Lock()
		defer v.mu.Unlock()
		next.looked = time.Now()
		close(is.busy)
		*is = next
	}()
	if v.program == nil {
		return
	}
	if p, ok := v.program(agent); ok {
		if file, err := filepath.EvalSymlinks(p.File); err == nil {
			if fi, err := os.Stat(file); err == nil {
				next.program, next.file, next.size, next.mod = p, file, fi.Size(), fi.ModTime()
			}
		}
	}
	v.mu.Lock()
	was := *is
	v.mu.Unlock()
	next.asked = was.asked
	if next.program != was.program || next.file != was.file || next.size != was.size || !next.mod.Equal(was.mod) ||
		was.version == "" && time.Since(was.asked) >= versionRetry {
		if next.file != "" {
			next.version, next.asked = v.ask(next.program), time.Now()
		}
		return
	}
	next.version = was.version
}

// noteAgentVersion keeps the version that the agent of a Host session says it runs.
func (s *Session) noteAgentVersion(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentVersion = v
}

// agentUpdate is the version that a restart of live Host session s would run, when
// that is later than the one its agent runs and the restart goes on with the
// conversation; else "". installed says the version for a project (installedVersions).
func (m *Manager) agentUpdate(s *Session, installed func(agent string) string) string {
	m.mu.Lock()
	ok := s.onHost() && s.appOpen == nil && !s.Login && m.restartResume(s.Agent, s.Bin, s.lastConversation()) != ""
	m.mu.Unlock()
	s.mu.Lock()
	ok = ok && s.status == statusLive && s.ParentID == ""
	runs := s.agentVersion
	s.mu.Unlock()
	if !ok || !agentVersionRe.MatchString(runs) {
		return ""
	}
	if have := installed(s.Agent); newerVersion(have, runs) {
		return have
	}
	return ""
}

// UpdateAgent ends the idle agent of Host session id and starts it again on the same
// conversation, with the version that is installed now. What the agent was not
// writing down is gone, as after any exit: text at its prompt, a command in the
// background. So it is refused unless the turn has ended. The start itself can still
// say no once the agent has ended: the row is there then, and Restart goes on from it.
// note is what the person should know of the new session, "" for nothing.
func (m *Manager) UpdateAgent(id, actor string) (ns *Session, note string, err error) {
	s, release, err := m.switchLive(id)
	if err != nil {
		return nil, "", err
	}
	defer release()
	l := m.locate(id) // the agent's version as it is now, whether or not the list was read
	if m.agentUpdate(s, m.versions.now) == "" {
		return nil, "", ErrNoAgentUpdate
	}
	if !s.answerMu.TryLock() { // a message or an answer is being typed into it
		return nil, "", ErrAgentBusy
	}
	defer s.answerMu.Unlock()
	if _, _, reg := m.peekAndReg(id); reg != regStatusIdle {
		return nil, "", ErrAgentBusy
	}
	before := int64(math.MaxInt64) // not readable now: nothing in it is sure to be new
	if f, fi, there := l.openTranscript(); there {
		before = fi.Size()
		f.Close()
	}
	if err := m.endLive(s, ErrAgentNotEnded); err != nil {
		return nil, "", err
	}
	note = m.keepMode(s, l, before)
	ns, err = m.restartSwitched(s, actor)
	return ns, note, err
}

// keepMode has the next Restart of s, which has ended, start in the permission mode
// its agent was in at the end, when that lets it do less than the one s was started
// in. A wider one is not carried over, as nobody confirms it here. When the last mode
// is not known it may have been a stricter one, so the start is in Manual at most. The
// note says every mode that is not surely the one the agent was in. before is how long
// the transcript was when the agent was told to end.
func (m *Manager) keepMode(s *Session, l located, before int64) (note string) {
	r, ok := m.launcher.(ReachResolver)
	if !ok {
		return ""
	}
	last, sure := "", false
	if f, fi, there := l.openTranscript(); there {
		last, sure = claudeModeAtEnd(f, fi, before)
		f.Close()
	}
	spec := launcher.SpawnSpec{Agent: s.Agent, Cwd: s.Cwd, Runtime: s.Runtime, Account: s.Account, Options: maps.Clone(s.options)}
	start := r.PermissionModeFor(spec)
	known := slices.Contains(config.PermissionModes(), last)
	want := last
	if !known {
		want = config.ManualMode
	}
	now := start
	if start != want && !config.PermissionModeWider(start, want) {
		if spec.Options == nil {
			spec.Options = map[string]any{}
		}
		spec.Options[config.PermissionModeKey] = want
		if r.PermissionModeFor(spec) == want {
			s.mu.Lock()
			s.endMode = want
			s.mu.Unlock()
			now = want
		}
	}
	switch {
	case known && now == last && sure:
		return ""
	case known && now == last:
		return "Permission mode is " + config.PermissionModeLabel(now) + " now, the last one CuliBox saw."
	case known:
		return "Permission mode is " + config.PermissionModeLabel(now) + " now. The last one CuliBox saw before the restart was " + config.PermissionModeLabel(last) + "."
	}
	return "Permission mode is " + config.PermissionModeLabel(now) + " now. CuliBox could not tell which one it was before the restart."
}

// switchLive claims live session id for a change that ends it and starts it again.
// release gives the claim back.
func (m *Manager) switchLive(id string) (s *Session, release func(), err error) {
	m.mu.Lock()
	s = m.sessions[id]
	m.mu.Unlock()
	if s == nil {
		return nil, nil, ErrNoSession
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.status != statusLive:
		return nil, nil, ErrNotLive
	case s.switching: // pressed twice, or on two pages
		return nil, nil, ErrRestarting
	}
	s.switching = true
	return s, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.switching = false
	}, nil
}

// endLive ends the agent of s, which the caller claimed (switchLive); late is the
// error when it does not end in time. The row stays, as when it exits by itself:
// Restart starts from it, and is still there to try again with when the start fails.
func (m *Manager) endLive(s *Session, late error) error {
	m.mu.Lock()
	backend := m.backend
	m.mu.Unlock()
	if backend != nil {
		_ = backend.Kill(s.ID)
	} else {
		_ = s.signal(syscall.SIGTERM)
	}
	select {
	case <-s.done:
		return nil
	case <-time.After(endForSwitch):
		return late
	}
}

// restartSwitched restarts s after endLive, with the shells beside it: for the
// person the session did not end.
func (m *Manager) restartSwitched(s *Session, actor string) (*Session, error) {
	ns, err := m.Restart(s.ID, actor)
	if err != nil {
		return nil, err
	}
	m.carryShellsTo(s.ID, ns.ID, actor)
	return ns, nil
}

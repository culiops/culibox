package session

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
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
	ErrNoAgentUpdate = errors.New("this session already runs the installed version of its agent, so nothing was changed")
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
	versionWait  = 5 * time.Second  // for the program to say it
)

// installedVersions knows the version of the agents installed on this machine. It
// asks a program again only when its file is another one. The zero value is ready.
type installedVersions struct {
	ask func(file string) string // nil: askVersion

	mu sync.Mutex
	of map[string]*installedVersion // by the name or path a project has
}

type installedVersion struct {
	file    string // links followed
	size    int64
	mod     time.Time
	version string // "": it did not say
	looked  time.Time
	asked   time.Time
	busy    bool
}

// get is the version of program bin as last seen, "" when it is not known. It never
// waits: an answer that is not fresh is looked up for the next call.
func (v *installedVersions) get(bin string) string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.of == nil {
		v.of = map[string]*installedVersion{}
	}
	is := v.of[bin]
	if is == nil {
		is = &installedVersion{}
		v.of[bin] = is
	}
	if !is.busy && time.Since(is.looked) > versionFresh {
		is.busy = true
		go v.look(bin, is)
	}
	return is.version
}

func (v *installedVersions) look(bin string, is *installedVersion) {
	file, fi := "", os.FileInfo(nil)
	if p, err := exec.LookPath(bin); err == nil {
		if file, err = filepath.EvalSymlinks(p); err == nil {
			fi, _ = os.Stat(file)
		}
	}
	v.mu.Lock()
	same := fi != nil && file == is.file && fi.Size() == is.size && fi.ModTime().Equal(is.mod) &&
		(is.version != "" || time.Since(is.asked) < versionRetry)
	version, ask := is.version, v.ask
	v.mu.Unlock()
	now := time.Now()
	if !same {
		version = ""
		if fi != nil {
			if ask == nil {
				ask = askVersion
			}
			version = ask(file)
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !same {
		is.version, is.asked, is.file = version, now, file
		if fi != nil {
			is.size, is.mod = fi.Size(), fi.ModTime()
		}
	}
	is.looked, is.busy = time.Now(), false
}

// askVersion runs `file --version` and answers the first word that is a release. The
// program gets nothing of CuliBox's own environment but where things are.
func askVersion(file string) string {
	ctx, cancel := context.WithTimeout(context.Background(), versionWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, file, "--version")
	cmd.Dir = "/"
	cmd.WaitDelay = time.Second
	for _, k := range []string{"HOME", "PATH", "LANG", "TMPDIR"} {
		if val, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+val)
		}
	}
	out, _ := cmd.Output()
	for _, w := range strings.Fields(string(out[:min(len(out), 200)])) {
		if agentVersionRe.MatchString(w) {
			return w
		}
	}
	return ""
}

// noteAgentVersion keeps the version that the agent of a Host session says it runs.
func (s *Session) noteAgentVersion(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentVersion = v
}

// agentUpdate is the installed version of the agent of live Host session s, when that
// is later than the one it runs and a restart goes on with the conversation; else "".
func (m *Manager) agentUpdate(s *Session) string {
	m.mu.Lock()
	bin := s.Bin
	ok := s.onHost() && s.appOpen == nil && !s.Login && s.ParentID == "" && m.restartResume(s.Agent, bin, s.lastConversation()) != ""
	if br, has := m.launcher.(BinResolver); ok && has { // what a restart starts
		if now, err := br.BinFor(launcher.SpawnSpec{Agent: s.Agent}); err == nil {
			bin = now
		}
	}
	m.mu.Unlock()
	s.mu.Lock()
	live, runs := s.status == statusLive, s.agentVersion
	s.mu.Unlock()
	if !ok || !live || !agentVersionRe.MatchString(runs) {
		return ""
	}
	if have := m.versions.get(bin); newerVersion(have, runs) {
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
	if m.agentUpdate(s) == "" {
		return nil, "", ErrNoAgentUpdate
	}
	if !s.answerMu.TryLock() { // a message or an answer is being typed into it
		return nil, "", ErrAgentBusy
	}
	defer s.answerMu.Unlock()
	if _, _, reg := m.peekAndReg(id); reg != regStatusIdle {
		return nil, "", ErrAgentBusy
	}
	if err := m.endLive(s, ErrAgentNotEnded); err != nil {
		return nil, "", err
	}
	note = m.keepMode(s, l)
	ns, err = m.restartSwitched(s, actor)
	return ns, note, err
}

// keepMode has the next Restart of s, which has ended, start in the permission mode
// its agent was in at the end, when that asks for more than the one s was started
// in. A wider one is not carried over, as nobody confirms it here: the note says so.
func (m *Manager) keepMode(s *Session, l located) (note string) {
	r, ok := m.launcher.(ReachResolver)
	f, fi, there := l.openTranscript()
	if there {
		defer f.Close()
	}
	if !ok || !there {
		return ""
	}
	tail, _, err := readUsageTail(f, fi)
	if err != nil {
		return ""
	}
	last := claudeLastMode(tail)
	spec := launcher.SpawnSpec{Agent: s.Agent, Cwd: s.Cwd, Runtime: s.Runtime, Account: s.Account, Options: maps.Clone(s.options)}
	start := r.PermissionModeFor(spec)
	if last == "" || last == start || !slices.Contains(config.PermissionModes(), last) {
		return ""
	}
	if !config.PermissionModeWider(start, last) {
		if spec.Options == nil {
			spec.Options = map[string]any{}
		}
		spec.Options[config.PermissionModeKey] = last
		if r.PermissionModeFor(spec) == last {
			s.mu.Lock()
			s.endMode = last
			s.mu.Unlock()
			return ""
		}
	}
	return "Permission mode is " + config.PermissionModeLabel(start) + " again, as this session was started. It was " + config.PermissionModeLabel(last) + "."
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

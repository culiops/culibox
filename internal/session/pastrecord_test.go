package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
)

// pastLauncher is a mustLauncher whose project has a permission mode, which a
// test saves anew.
type pastLauncher struct {
	*mustLauncher
	mode string
	args []string // of the project
	err  error    // of ReachFor
}

// ReachFor is asked with the start as the person gave it: a flag the session
// layer adds later is no change of the project.
func (l *pastLauncher) ReachFor(spec launcher.SpawnSpec) (launcher.ReachFacts, error) {
	if len(spec.ExtraArgs) > 0 || spec.ConversationID != "" {
		return launcher.ReachFacts{}, errors.New("asked with what the start added")
	}
	return launcher.ReachFacts{Bin: "claude"}, l.err
}

// BuildNamed gives a new conversation its id, as the real launcher does.
func (l *pastLauncher) BuildNamed(spec launcher.SpawnSpec) ([]string, []string, launcher.SpawnEnvNames, error) {
	argv, env, names, err := l.mustLauncher.BuildNamed(spec)
	if spec.Resume == "" {
		argv = append(argv, launcher.ConversationIDFlags("claude", l.args, spec.ConversationID)...)
	}
	return argv, env, names, err
}

func (l *pastLauncher) PermissionModeFor(spec launcher.SpawnSpec) string {
	if m, ok := spec.Options[config.PermissionModeKey].(string); ok {
		return m
	}
	return l.mode
}

// pastRig is a mustRig with a record. Its sessions live on.
type pastRig struct {
	*mustRig
	l    *pastLauncher
	st   *pastsessions.Store
	file string
}

func newPastRig(t *testing.T, runtime string) *pastRig {
	t.Helper()
	r := &pastRig{mustRig: newMustRig(t, runtime), file: filepath.Join(t.TempDir(), "past-sessions.json")}
	r.mustRig.l.argv = shScript(t, "sleep 30")
	if err := os.MkdirAll(filepath.Join(r.home, ".claude"), 0o700); err != nil { // an agent that ran made it
		t.Fatal(err)
	}
	r.l = &pastLauncher{mustLauncher: r.mustRig.l, mode: "default"}
	r.m.launcher = r.l
	r.st = pastsessions.Open(r.file)
	r.m.SetPastSessions(r.st)
	if runtime == config.RuntimeBox {
		r.convDir(t)
	}
	return r
}

// begin starts a new conversation in permission mode mode. Its agent then reports
// sid: "" nothing yet, givenID the id CuliBox gave it.
func (r *pastRig) begin(t *testing.T, mode, sid string) *Session {
	t.Helper()
	spec := r.spec()
	spec.Resume, spec.Options = "", map[string]any{config.PermissionModeKey: mode}
	s, err := r.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	if sid == givenID {
		sid = s.givenID
	}
	if sid != "" {
		r.m.noteClaudeSessionID(s, s.ID, sid)
	}
	return s
}

const givenID = "given"

// entry is the record of sid where s keeps its conversations.
func (r *pastRig) entry(t *testing.T, s *Session, sid string) pastsessions.Entry {
	t.Helper()
	e, ok := r.st.Get(s.place(), sid)
	if !ok {
		t.Fatalf("%s is not recorded; the record has %+v", sid, r.st.List())
	}
	return e
}

// recordedMode is the permission mode in e's launch facts, "none" without facts.
func recordedMode(t *testing.T, e pastsessions.Entry) string {
	t.Helper()
	if e.Launch == nil {
		return "none"
	}
	var f LaunchFacts
	if err := json.Unmarshal(e.Launch, &f); err != nil || f.V != launchFactsV {
		t.Fatalf("facts %s: %v", e.Launch, err)
	}
	return f.Permission
}

func (r *pastRig) wantMode(t *testing.T, s *Session, sid, want string) {
	t.Helper()
	if got := recordedMode(t, r.entry(t, s, sid)); got != want {
		t.Fatalf("%s is recorded with mode %q, want %q", sid, got, want)
	}
}

// ends has the agent of s exit by itself.
func ends(t *testing.T, s *Session) {
	t.Helper()
	if err := s.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s, statusExited, 5*time.Second)
}

// Recorded when it starts, not when the agent says so: until then nothing else
// knows what the id was given to.
func TestRecordHowItStarted(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(runtime, func(t *testing.T) {
			r := newPastRig(t, runtime)
			s := r.begin(t, "auto", "")
			id := s.givenID
			if !uuidRe.MatchString(id) {
				t.Fatalf("given id %q", id)
			}
			check := func() {
				t.Helper()
				e := r.entry(t, s, id)
				if e.Project != "claude" || e.Cwd != r.cwd || e.Runtime != runtime || e.Account != account.Default || e.CloneOf != "" ||
					e.Options[config.PermissionModeKey] != "auto" || e.Name != "" || e.Seen || e.Reported || e.Workspace != s.workspace ||
					!e.Started.Equal(s.Created.Round(0)) || e.LastActivity.IsZero() || len(r.st.List()) != 1 {
					t.Fatalf("recorded %+v", r.st.List())
				}
				r.wantMode(t, s, id, "auto")
			}
			check()
			if err := r.m.inUse(s.place(), id); err == nil {
				t.Fatal("a second agent could start on it before the first reports it")
			}
			r.m.noteClaudeSessionID(s, s.ID, id)
			check()
			if md := sidecarEntry(t, r.sidecar, s.ID); md.Launch == nil || md.Launch.Permission != "auto" || md.GivenSessionID != id {
				t.Fatalf("sessions.json has facts %+v and id %q", md.Launch, md.GivenSessionID)
			}
		})
	}
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func (m *Manager) inUse(p pastsessions.Place, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inUseLocked([]pastsessions.Place{p}, id, nil)
}

// A project whose own arguments pick the conversation gets no id: on a box
// nothing then says how it was started.
func TestProjectPicksItsConversation(t *testing.T) {
	for runtime, want := range map[string]string{config.RuntimeHost: "auto", config.RuntimeBox: "none"} {
		r := newPastRig(t, runtime)
		r.l.args = []string{"--continue"}
		s := r.begin(t, "auto", "aaaa-1")
		if s.givenID != "" {
			t.Fatalf("%s: given %q", runtime, s.givenID)
		}
		r.wantMode(t, s, "aaaa-1", want)
	}
}

func TestRecordHasNoTextNoSecret(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	prof := config.AgentConfig{Name: "p", Bin: bin, Args: []string{"--append-system-prompt", "zz-arg"}, Runtime: config.RuntimeBox,
		Env: map[string]string{"STAGE": "zz-env"}, Secrets: []string{"API_KEY"}}
	r.m.launcher = launcher.New([]config.AgentConfig{prof}, &editingSecrets{vals: map[string]string{"API_KEY": "zz-secret"}}, nil)
	s, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: r.cwd, Prompt: "please read zz-prompt now"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	if err := r.st.Flush(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(r.file)
	if err != nil {
		t.Fatal(err)
	}
	if !uuidRe.MatchString(s.givenID) || !strings.Contains(string(b), s.givenID) || !strings.Contains(string(b), "API_KEY") {
		t.Fatalf("the start is not in the record: %s", b)
	}
	if strings.Contains(string(b), "zz-") {
		t.Fatalf("the record holds a value: %s", b)
	}
}

// In a box anybody can say /clear, or that somebody did: listed, and no more. On
// Host the agent runs as the person.
func TestClearMakesSecondEntry(t *testing.T) {
	for runtime, want := range map[string]string{config.RuntimeHost: "auto", config.RuntimeBox: "none"} {
		t.Run(runtime, func(t *testing.T) {
			r := newPastRig(t, runtime)
			s := r.begin(t, "auto", givenID)
			r.m.noteClaudeSessionID(s, s.ID, "aaaa-2")
			r.wantMode(t, s, s.givenID, "auto")
			r.wantMode(t, s, "aaaa-2", want)
			e := r.entry(t, s, "aaaa-2")
			if !e.Started.After(s.Created) {
				t.Fatalf("the second conversation started %v, its session %v", e.Started, s.Created)
			}
			if boxed := runtime == config.RuntimeBox; e.Reported != boxed || (len(e.Options) == 0) != boxed || e.Project != "claude" {
				t.Fatalf("recorded %+v", e)
			}
		})
	}
}

// A session that lives through a restart of CuliBox keeps what it was started
// with, also when the project is another one now.
func TestClearAfterRestartKeepsFacts(t *testing.T) {
	for runtime, want := range map[string]string{config.RuntimeHost: "auto", config.RuntimeBox: "none"} {
		t.Run(runtime, func(t *testing.T) {
			r := newPastRig(t, runtime)
			s := r.begin(t, "auto", givenID)
			md := sidecarEntry(t, r.sidecar, s.ID)
			r.l.mode = "plan"
			m, s2 := r.restarted(t, s.ID, md)
			r.wantMode(t, s2, s.givenID, "auto")
			m.noteClaudeSessionID(s2, s2.ID, "aaaa-2")
			r.wantMode(t, s2, "aaaa-2", want)
		})
	}
}

// CuliBox went away before the agent reported the id it was given, and before
// the record was written.
func TestGivenThenRestarted(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	s := r.begin(t, "auto", "")
	md := sidecarEntry(t, r.sidecar, s.ID)
	if md.ClaudeSessionID != "" || md.GivenSessionID != s.givenID {
		t.Fatalf("sessions.json: %+v", md)
	}
	r.st = pastsessions.Open(filepath.Join(t.TempDir(), "past-sessions.json"))
	m, s2 := r.restarted(t, s.ID, md)
	r.wantMode(t, s2, s.givenID, "auto")
	m.noteClaudeSessionID(s2, s2.ID, s.givenID)
	r.wantMode(t, s2, s.givenID, "auto")
	if len(r.st.List()) != 1 {
		t.Fatalf("the record has %+v", r.st.List())
	}
	md.GivenSessionID = "../x"
	if _, s3 := r.restarted(t, s.ID, md); s3.givenID != "" {
		t.Fatalf("given id %q", s3.givenID)
	}
}

// restarted is a new CuliBox over r's record that finds session id alive with
// record md.
func (r *pastRig) restarted(t *testing.T, id string, md sessionMeta) (*Manager, *Session) {
	t.Helper()
	fb := newFakeBackend()
	fb.seedLive(id)
	m := NewManager(r.l, fb, 1<<16, time.Minute)
	m.SetPaths(r.home, r.data)
	m.SetBoxes(r.boxes)
	m.SetPastSessions(r.st)
	if err := errors.Join(m.SetSidecarPath(writeSidecar(t, t.TempDir(), map[string]sessionMeta{id: md})), m.Reconcile()); err != nil {
		t.Fatal(err)
	}
	m.ResolveBins()
	s, ok := m.Get(id)
	if !ok {
		t.Fatal("the session did not come back")
	}
	t.Cleanup(func() { _ = m.Kill(id) })
	return m, s
}

// From before there was a record: listed with its project. Facts of another
// format are none.
func TestOldSessionNoFacts(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		for name, launch := range map[string]*LaunchFacts{"none": nil, "another format": {}} {
			t.Run(runtime+" "+name, func(t *testing.T) {
				r := newPastRig(t, runtime)
				old := sessionMeta{Agent: "claude", Name: "typed long ago", Cwd: r.cwd, Runtime: runtime, Created: time.Now().Add(-time.Hour),
					ClaudeSessionID: "aaaa-1", ClaudeSessionIDs: []string{"aaaa-1"}, Launch: launch, Options: map[string]any{config.PermissionModeKey: "auto"}}
				if runtime == config.RuntimeBox {
					old.Box, old.TranscriptKey = "ab-1", r.boxes.conv
				}
				m, s := r.restarted(t, "claude-1", old)
				e := r.entry(t, s, "aaaa-1")
				if e.Launch != nil || e.Project != "claude" || e.Cwd != r.cwd || e.Name != "typed long ago" || (len(e.Options) == 0) != (runtime == config.RuntimeBox) {
					t.Fatalf("recorded %+v", e)
				}
				m.noteClaudeSessionID(s, s.ID, "aaaa-2")
				r.wantMode(t, s, "aaaa-1", "none")
				r.wantMode(t, s, "aaaa-2", "none")
			})
		}
	}
}

// What sessions.json knows and the record does not is recorded at the start. Of
// two sessions on one conversation the later start counts; what is recorded
// already stays.
func TestRestoredConversations(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	at := time.Now().Add(-3 * time.Hour).Round(0)
	ended := func(hours int, mode string) sessionMeta {
		end := at.Add(time.Duration(hours) * time.Hour)
		return sessionMeta{Agent: "claude", Cwd: r.cwd, Runtime: config.RuntimeBox, Box: "ab-1", TranscriptKey: r.boxes.conv, Created: end.Add(-time.Hour), EndedAt: &end,
			ClaudeSessionID: "cleared", ClaudeSessionIDs: []string{"gggg", "cleared"}, GivenSessionID: "gggg", Launch: &LaunchFacts{V: launchFactsV, Permission: mode}}
	}
	for range 10 { // the sessions are in a map
		st := pastsessions.Open(filepath.Join(t.TempDir(), "past-sessions.json"))
		for i := range 2 {
			m := NewManager(r.l, newFakeBackend(), 1<<16, time.Minute)
			m.SetPastSessions(st)
			late := "auto"
			if i > 0 {
				late = config.BypassMode
			}
			if err := errors.Join(m.SetSidecarPath(writeSidecar(t, t.TempDir(), map[string]sessionMeta{"claude-1": ended(0, "plan"), "claude-2": ended(1, late)})), m.Reconcile()); err != nil {
				t.Fatal(err)
			}
			m.ResolveBins()
		}
		p := pastsessions.BoxPlace(r.boxes.conv)
		given, _ := st.Get(p, "gggg")
		cleared, ok := st.Get(p, "cleared")
		if recordedMode(t, given) != "auto" || !given.LastActivity.Equal(at.Add(time.Hour)) || !ok || !cleared.Reported || cleared.Launch != nil || cleared.Started.After(at.Add(time.Hour)) {
			t.Fatalf("recorded %+v", st.List())
		}
	}
}

func TestEntryStaysAfterEndAndRetention(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	r.m.retention = 10 * time.Millisecond
	ended, expired := r.begin(t, "auto", givenID), r.begin(t, "auto", givenID)
	if err := r.m.Kill(ended.ID); err != nil {
		t.Fatal(err)
	}
	ends(t, expired)
	for deadline := time.Now().Add(5 * time.Second); len(r.m.List()) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the rows did not go")
		}
	}
	r.wantMode(t, ended, ended.givenID, "auto")
	r.wantMode(t, expired, expired.givenID, "auto")
}

func TestNameOnlyWhenGiven(t *testing.T) {
	r := newPastRig(t, config.RuntimeHost)
	restart := func(s *Session) *Session {
		t.Helper()
		ends(t, s)
		ns, err := r.m.Restart(s.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
		return ns
	}
	s := r.begin(t, "auto", "aaaa-1")
	if e := r.entry(t, s, "aaaa-1"); e.Name != "" {
		t.Fatalf("a made up name is recorded: %q", e.Name)
	}
	s = restart(s)
	r.m.noteClaudeSessionID(s, s.ID, "aaaa-2")
	if e := r.entry(t, s, "aaaa-2"); e.Name != "" {
		t.Fatalf("a made up name is recorded after a Restart: %q", e.Name)
	}
	if err := r.m.Rename(s.ID, "the release"); err != nil {
		t.Fatal(err)
	}
	if e := r.entry(t, s, "aaaa-2"); e.Name != "the release" {
		t.Fatalf("name %q after Rename", e.Name)
	}
	if md := sidecarEntry(t, r.sidecar, s.ID); !md.NameGiven {
		t.Fatal("sessions.json does not say that the name was given")
	}
	s = restart(s)
	r.m.noteClaudeSessionID(s, s.ID, "aaaa-3")
	if e := r.entry(t, s, "aaaa-3"); e.Name != "the release" {
		t.Fatalf("name %q after a Restart", e.Name)
	}
	_, back := r.restarted(t, s.ID, sidecarEntry(t, r.sidecar, s.ID))
	if !back.nameGiven {
		t.Fatal("a restart of CuliBox forgets that the name was given")
	}

	spec := r.spec()
	spec.Resume, spec.Name = "", "typed"
	named, err := r.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(named.ID) })
	if e := r.entry(t, named, named.givenID); e.Name != "typed" {
		t.Fatalf("name %q", e.Name)
	}
	if err := r.m.Rename(named.ID, "typed at once"); err != nil { // before its agent reported anything
		t.Fatal(err)
	}
	if e := r.entry(t, named, named.givenID); e.Name != "typed at once" {
		t.Fatalf("name %q", e.Name)
	}
}

func TestNotRecorded(t *testing.T) {
	for _, tc := range []struct {
		name, runtime string
		change        func(*Session)
	}{
		{"an app's session", config.RuntimeBox, func(s *Session) { s.appOpen = &AppOpenRecord{} }},
		{"a login", config.RuntimeHost, func(s *Session) { s.Login = true }},
		{"a companion shell", config.RuntimeHost, func(s *Session) { s.ParentID = "claude-9" }},
		{"another program", config.RuntimeHost, func(s *Session) { s.Bin = "/usr/bin/codex" }},
		{"a program not known yet", config.RuntimeHost, func(s *Session) { s.Bin = "" }},
		{"a box without a conversations folder", config.RuntimeBox, func(s *Session) { s.transcriptKey = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPastRig(t, tc.runtime)
			s := &Session{ID: "claude-1", Agent: "claude", Cwd: r.cwd, Runtime: tc.runtime, Bin: "/usr/bin/claude", Box: "ab-1", transcriptKey: r.boxes.conv,
				launch: &LaunchFacts{V: launchFactsV}, status: statusLive}
			tc.change(s)
			r.m.noteClaudeSessionID(s, s.ID, "aaaa-1")
			if got := r.st.List(); len(got) != 0 {
				t.Fatalf("recorded %+v", got)
			}
		})
	}
}

// A box writes the ids CuliBox reads. What its agent says of a conversation that
// the host gave its id changes nothing about it: before it is recorded, after, or
// while CuliBox was away, and whatever the person then does with that session.
func TestReportedIdOfASibling(t *testing.T) {
	type rigs struct {
		*pastRig
		loose *Session
	}
	strictOn := func(t *testing.T, r *pastRig) *Session {
		t.Helper()
		r.chat(t)
		spec := r.spec()
		spec.Options = map[string]any{config.PermissionModeKey: "plan"}
		s, err := r.start(t, spec) // on mustSID, which the sibling knows
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for name, run := range map[string]func(t *testing.T, r rigs) *Session{
		"before": func(t *testing.T, r rigs) *Session {
			r.m.noteClaudeSessionID(r.loose, r.loose.ID, mustSID)
			r.wantMode(t, r.loose, mustSID, "none")
			_, err := r.m.spawnResume(r.spec(), resumePlan{Must: true})
			isOpenIn(t, err, r.loose.ID) // named, so the person can end it
			r.m.noteClaudeSessionID(r.loose, r.loose.ID, "elsewhere")
			return strictOn(t, r.pastRig)
		},
		"after": func(t *testing.T, r rigs) *Session {
			s := strictOn(t, r.pastRig)
			r.m.noteClaudeSessionID(r.loose, r.loose.ID, mustSID)
			return s
		},
		"after its end": func(t *testing.T, r rigs) *Session {
			s := strictOn(t, r.pastRig)
			if err := r.m.Kill(s.ID); err != nil {
				t.Fatal(err)
			}
			r.m.noteClaudeSessionID(r.loose, r.loose.ID, mustSID)
			return s
		},
		"while CuliBox was away": func(t *testing.T, r rigs) *Session {
			s := strictOn(t, r.pastRig)
			m, loose := r.restarted(t, r.loose.ID, sidecarEntry(t, r.sidecar, r.loose.ID))
			m.noteClaudeSessionID(loose, loose.ID, mustSID)
			return s
		},
		"with 300 others": func(t *testing.T, r rigs) *Session {
			s := strictOn(t, r.pastRig)
			for i := range 400 {
				r.m.recordReported(r.loose, fmt.Sprintf("minted-%d", i))
			}
			r.m.noteClaudeSessionID(r.loose, r.loose.ID, mustSID)
			return s
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPastRig(t, config.RuntimeBox)
			loose := r.begin(t, config.BypassMode, givenID)
			strict := run(t, rigs{r, loose})
			check := func(what string) {
				t.Helper()
				r.wantMode(t, strict, mustSID, "plan")
				r.wantMode(t, loose, loose.givenID, config.BypassMode)
				if e := r.entry(t, strict, mustSID); e.Reported || e.Options[config.PermissionModeKey] != "plan" || e.Name != "" {
					t.Fatalf("%s: recorded %+v", what, e)
				}
			}
			check("reported")
			// The names and the clock of the loose session are its own.
			r.m.noteClaudeSessionID(loose, loose.ID, mustSID)
			was := r.entry(t, strict, mustSID).LastActivity
			loose.mu.Lock()
			loose.lastActivityAt = time.Now().Add(time.Hour)
			loose.mu.Unlock()
			r.m.touchPast(loose)
			if err := r.m.Rename(loose.ID, "harmless"); err != nil {
				t.Fatal(err)
			}
			if at := r.entry(t, strict, mustSID).LastActivity; !at.Equal(was) {
				t.Fatalf("last activity moved from %v to %v", was, at)
			}
			check("renamed")
			// What is recorded holds after a crash too.
			if err := r.st.Flush(); err != nil {
				t.Fatal(err)
			}
			if e, _ := pastsessions.Open(r.file).Get(strict.place(), mustSID); recordedMode(t, e) != "plan" {
				t.Fatalf("on disk: %+v", e)
			}
			// Restart goes on with it, with the rights of the row; that is no start
			// of the conversation by the person.
			_ = r.m.Kill(strict.ID)
			ends(t, loose)
			again, err := r.m.Restart(loose.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.m.Kill(again.ID) })
			if again.claudeSID() != mustSID || again.givenID != "" {
				t.Fatalf("on %q, given %q", again.claudeSID(), again.givenID)
			}
			check("restarted")
		})
	}
}

// A conversation from before the feature is nobody's but by the form.
func TestReportedOldConversation(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	r.chat(t)
	s := r.begin(t, config.BypassMode, givenID)
	r.m.noteClaudeSessionID(s, s.ID, mustSID)
	ends(t, s)
	if e := r.entry(t, s, mustSID); !e.Reported || e.Launch != nil || len(e.Options) != 0 {
		t.Fatalf("recorded %+v", e)
	}
	r.st.Remove(s.place(), mustSID) // it had to make room: the Restart records it anew
	ns, err := r.m.Restart(s.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
	if e := r.entry(t, ns, mustSID); !e.Reported || e.Launch != nil || len(e.Options) != 0 {
		t.Fatalf("recorded %+v", e)
	}
}

// A resumed session has its conversation from the start. The person picked it, so
// it is theirs with what they started now, whatever was recorded before.
func TestResumeIsRecordedAtPublication(t *testing.T) {
	for runtime, cleared := range map[string]string{config.RuntimeHost: "auto", config.RuntimeBox: "none"} {
		t.Run(runtime, func(t *testing.T) {
			r := newPastRig(t, runtime)
			r.chat(t)
			before := r.begin(t, "plan", mustSID)
			if err := r.m.Kill(before.ID); err != nil {
				t.Fatal(err)
			}
			spec := r.spec()
			spec.Options = map[string]any{config.PermissionModeKey: "auto"}
			s, err := r.start(t, spec)
			if err != nil {
				t.Fatal(err)
			}
			r.wantMode(t, s, mustSID, "auto")
			if e := r.entry(t, s, mustSID); !e.Seen || e.Reported || s.givenID != mustSID {
				t.Fatalf("given %q, recorded %+v", s.givenID, e)
			}
			r.m.noteClaudeSessionID(s, s.ID, mustSID)
			r.m.noteClaudeSessionID(s, s.ID, "after-clear")
			r.wantMode(t, s, mustSID, "auto")
			r.wantMode(t, s, "after-clear", cleared)
		})
	}
}

// A box that starts a new conversation instead gives it an id of its own.
func TestSkippedResumeGetsANewId(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	r.mustRig.l.argv = shScript(t, `printf '%s\n' "$@" > "`+r.argvFile+`"; sleep 30`)
	s, err := r.m.Spawn(r.spec())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	r.wantMode(t, s, s.givenID, "default")
	if !uuidRe.MatchString(s.givenID) || len(r.st.List()) != 1 {
		t.Fatalf("given %q, recorded %+v", s.givenID, r.st.List())
	}
	if argv := r.argv(t); !slices.Equal(argv, []string{"--session-id", s.givenID}) {
		t.Fatalf("argv %q", argv)
	}
}

// Restart goes on with the session's own conversation, as the project is now,
// whether or not its agent ever reported it. One nobody wrote in has no
// transcript, and Claude Code refuses to resume it: that is a new conversation.
func TestRestartOfItsOwn(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		for _, reported := range []bool{true, false} {
			for _, used := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s reported %v used %v", runtime, reported, used), func(t *testing.T) {
					r := newPastRig(t, runtime)
					spec := r.spec()
					spec.Resume = ""
					s, err := r.m.Spawn(spec) // in the project's own mode
					if err != nil {
						t.Fatal(err)
					}
					if reported {
						r.m.noteClaudeSessionID(s, s.ID, s.givenID)
					}
					if used {
						if runtime == config.RuntimeBox {
							writeConvTx(t, r.convDir(t), r.cwd, s.givenID, "x", time.Now())
						} else {
							writeTx(t, r.home, r.cwd, s.givenID, "x", time.Now())
						}
					}
					ends(t, s)
					if in := r.m.List()[0]; !in.Resumable {
						t.Error("the row does not say that Restart goes on with it")
					}
					r.l.mode = "auto"
					ns, err := r.m.Restart(s.ID, "")
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
					if used != (ns.givenID == s.givenID) || ns.givenID == "" {
						t.Fatalf("on %q, was %q", ns.givenID, s.givenID)
					}
					r.wantMode(t, ns, ns.givenID, "auto")
				})
			}
		}
	}
}

// Only a conversation that is surely nowhere counts as never used: a new one in
// its place would drop it without a word.
func TestNeverUsedLooksEverywhere(t *testing.T) {
	mk := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		used  bool
		setup func(t *testing.T, r *pastRig, projects, file string)
	}{
		"in a worktree's folder": {true, func(t *testing.T, r *pastRig, projects, file string) {
			writeTx(t, r.home, "/home/user/repo/.claude/worktrees/x", strings.TrimSuffix(file, ".jsonl"), "x", time.Now())
		}},
		"behind a linked folder": {true, func(t *testing.T, r *pastRig, projects, file string) {
			to := t.TempDir()
			mk(t, errors.Join(os.WriteFile(filepath.Join(to, file), nil, 0o600), os.MkdirAll(projects, 0o700), os.Symlink(to, filepath.Join(projects, "l"))))
		}},
		"behind a link to nothing": {true, func(t *testing.T, r *pastRig, projects, file string) {
			mk(t, errors.Join(os.MkdirAll(projects, 0o700), os.Symlink("/nowhere/at/all", filepath.Join(projects, "l"))))
		}},
		"all projects behind a link to nothing": {true, func(t *testing.T, r *pastRig, projects, file string) {
			mk(t, errors.Join(os.MkdirAll(filepath.Dir(projects), 0o700), os.Symlink("/nowhere/at/all", projects)))
		}},
		"no config folder": {true, func(t *testing.T, r *pastRig, projects, file string) {
			mk(t, os.RemoveAll(filepath.Dir(projects)))
		}},
		"a folder that cannot be read": {true, func(t *testing.T, r *pastRig, projects, file string) {
			dir := filepath.Join(projects, "closed")
			mk(t, errors.Join(os.MkdirAll(dir, 0o700), os.Chmod(dir, 0)))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		}},
		"something else of its name": {true, func(t *testing.T, r *pastRig, projects, file string) {
			mk(t, os.MkdirAll(filepath.Join(projects, "odd", file), 0o700))
		}},
		"the project's own config folder": {true, func(t *testing.T, r *pastRig, projects, file string) {
			own := t.TempDir()
			r.mustRig.l.env, r.mustRig.l.early = append(r.mustRig.l.env, "CLAUDE_CONFIG_DIR="+own), ""
			mk(t, errors.Join(os.MkdirAll(filepath.Join(own, "projects", "x"), 0o700), os.WriteFile(filepath.Join(own, "projects", "x", file), nil, 0o600)))
		}},
		"no projects yet": {false, func(*testing.T, *pastRig, string, string) {}},
		"nothing of it": {false, func(t *testing.T, r *pastRig, projects, file string) {
			writeTx(t, r.home, r.cwd, "other", "x", time.Now())
			mk(t, errors.Join(os.Symlink(t.TempDir(), filepath.Join(projects, "l")), os.WriteFile(filepath.Join(projects, "note.txt"), nil, 0o600)))
		}},
		"nothing of it and no record": {false, func(t *testing.T, r *pastRig, projects, file string) {
			r.st.Remove(pastsessions.HostPlace(""), strings.TrimSuffix(file, ".jsonl"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPastRig(t, config.RuntimeHost)
			s := r.begin(t, "auto", givenID)
			ends(t, s)
			tc.setup(t, r, filepath.Join(r.home, ".claude", "projects"), s.givenID+".jsonl")
			ns, err := r.m.Restart(s.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
			if tc.used {
				if ns.resumeAsked != s.givenID {
					t.Fatalf("asked for %q, was %q", ns.resumeAsked, s.givenID)
				}
			} else if ns.resumeAsked != "" || !uuidRe.MatchString(ns.givenID) || ns.givenID == s.givenID {
				t.Fatalf("asked for %q, given %q, was %q", ns.resumeAsked, ns.givenID, s.givenID)
			}
		})
	}
}

// What was found once and is not where it was expected is left to the agent.
func TestRestartOnHostKeepsAConversationThatWasSeen(t *testing.T) {
	r := newPastRig(t, config.RuntimeHost)
	s := r.begin(t, "auto", givenID)
	r.st.MarkSeen(s.place(), s.givenID)
	ends(t, s)
	ns, err := r.m.Restart(s.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
	if ns.resumeAsked != s.givenID {
		t.Fatalf("asked for %q, was %q", ns.resumeAsked, s.givenID)
	}
}

// The project is saved while its box starts.
func TestSaveDuringStart(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	r.chat(t)
	r.l.mode = "plan"
	seen, err := r.m.launchFacts(launcher.SpawnSpec{Agent: "claude", Cwd: r.cwd, Runtime: config.RuntimeBox})
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what string, plan resumePlan, wraps int) {
		t.Helper()
		was, before, _ := r.boxes.counts()
		s, err := r.m.spawnResume(r.spec(), plan)
		if s != nil {
			_ = r.m.Kill(s.ID)
		}
		if !errors.Is(err, ErrResumeChanged) {
			t.Fatalf("%s: err %v, want ErrResumeChanged", what, err)
		}
		now, after, _ := r.boxes.counts()
		if now-was != wraps || after-before != wraps || len(r.m.List()) != 0 || r.rows() != 0 || nClaims(r.m) != 0 {
			t.Fatalf("%s: %d boxes, %d given back, %d sessions, %d audit rows, %d reserved", what, now-was, after-before, len(r.m.List()), r.rows(), nClaims(r.m))
		}
		if got := r.st.List(); len(got) != 0 {
			t.Fatalf("%s: recorded %+v", what, got)
		}
	}
	r.boxes.onWrap = func() { r.l.mode = config.BypassMode }
	refused("saved while the box starts", resumePlan{Must: true, Expect: &seen}, 1)
	refused("saved before the start", resumePlan{Must: true, Expect: &seen}, 0)
	r.l.mode = "plan"
	refused("the person filled in the form", resumePlan{Must: true}, 1)
	r.l.mode = "plan"
	r.boxes.onWrap = func() { r.l.err = errors.New("the project is gone") }
	refused("the project goes", resumePlan{Must: true, Expect: &seen}, 1)
	r.l.err = nil

	r.boxes.onWrap = func() { r.l.mode = config.BypassMode }
	spec := r.spec()
	spec.Resume = ""
	s, err := r.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	r.wantMode(t, s, s.givenID, "plan")

	r.l.mode, r.boxes.onWrap = "plan", nil
	if _, err := r.m.spawnResume(r.spec(), resumePlan{Must: true, Expect: &seen}); err != nil {
		t.Fatalf("nothing changed: %v", err)
	}
}

// The same on Host, where the project can only be saved before the last look.
func TestSaveDuringHostStart(t *testing.T) {
	r := newPastRig(t, config.RuntimeHost)
	r.chat(t)
	seen, err := r.m.launchFacts(launcher.SpawnSpec{Agent: "claude", Cwd: r.cwd, Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	r.l.mode = config.BypassMode
	if _, err := r.start(t, r.spec()); err != nil {
		t.Fatalf("what the person saw is not compared, and it is refused: %v", err)
	}
	for _, s := range r.m.List() {
		_ = r.m.Kill(s.ID)
	}
	rows := r.rows()
	if _, err := r.m.spawnResume(r.spec(), resumePlan{Must: true, Expect: &seen}); !errors.Is(err, ErrResumeChanged) || r.rows() != rows {
		t.Fatalf("err %v, %d new audit rows", err, r.rows()-rows)
	}
	// Facts nobody has are no permission.
	if _, err := r.m.spawnResume(r.spec(), resumePlan{Must: true, Expect: &LaunchFacts{}}); !errors.Is(err, ErrResumeChanged) {
		t.Fatalf("err %v, want ErrResumeChanged", err)
	}
}

func TestBadRecordNeverBlocksStart(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, r *pastRig){
		"a broken file": func(t *testing.T, r *pastRig) {
			if err := os.WriteFile(r.file, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.st = pastsessions.Open(r.file)
			if r.st.Err() == nil {
				t.Fatal("the file reads")
			}
		},
		"a folder that is not there": func(t *testing.T, r *pastRig) {
			r.st = pastsessions.Open(filepath.Join(r.file, "no", "past-sessions.json"))
		},
		"no record": func(t *testing.T, r *pastRig) { r.st = nil },
		"facts that cannot be told": func(t *testing.T, r *pastRig) {
			r.l.err = errors.New("zz-cause")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPastRig(t, config.RuntimeBox)
			spoil(t, r)
			r.m.SetPastSessions(r.st)
			logged := captureLog(t)
			s := r.begin(t, "auto", givenID)
			again := r.begin(t, "auto", givenID)
			told := strings.Count(logged.String(), `past sessions: what project "claude" can reach is not known`)
			if r.st != nil {
				want := "auto"
				if r.l.err != nil {
					want, told = "none", told-1
				}
				r.wantMode(t, s, s.givenID, want)
				r.wantMode(t, again, again.givenID, want)
				_ = r.st.Flush()
			}
			if told != 0 || strings.Contains(logged.String(), "zz-cause") {
				t.Fatalf("log: %s", logged.String())
			}
			if err := errors.Join(r.m.Rename(s.ID, "x"), r.m.Kill(s.ID)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFoldRekeysEntries(t *testing.T) {
	// The goroutine that sees a session end asks for the alias too.
	setup := func(t *testing.T) (*personalFx, *pastsessions.Store, *atomic.Bool) {
		fx, combined := newPersonalFx(t), new(atomic.Bool)
		h := *fx.m.personal.Load()
		h.Alias = func() (string, bool) { return account.BoxAccount, combined.Load() }
		fx.m.SetPersonal(h)
		st := pastsessions.Open(filepath.Join(t.TempDir(), "past-sessions.json"))
		fx.m.SetPastSessions(st)
		return fx, st, combined
	}
	t.Run("box", func(t *testing.T) {
		fx, st, combined := setup(t)
		cwd := realDir(t)
		ended := fx.boxed(t, cwd, account.Default)
		fx.m.noteClaudeSessionID(ended, ended.ID, "dddd-1")
		from := ended.place()
		fx.convTx(t, cwd, "", "dddd-1")
		fx.convTx(t, cwd, account.BoxAccount, "bbbb-1")
		if _, ok := st.Get(from, "dddd-1"); !ok {
			t.Fatalf("not recorded: %+v", st.List())
		}
		fx.combined = true
		combined.Store(true)
		s := fx.boxed(t, cwd, "")
		if s.place() == from {
			t.Fatal("nothing was folded")
		}
		if e, ok := st.Get(s.place(), "dddd-1"); !ok || e.Account != account.Default || len(st.List()) != 1 {
			t.Fatalf("the record has %+v", st.List())
		}
	})
	t.Run("box still used", func(t *testing.T) {
		fx, st, combined := setup(t)
		cwd := realDir(t)
		s := fx.boxed(t, cwd, account.Default)
		fx.m.noteClaudeSessionID(s, s.ID, "dddd-1")
		s.mu.Lock()
		s.status = statusLive // its agent writes in the old folder, so that one stays
		s.mu.Unlock()
		from := s.place()
		fx.convTx(t, cwd, "", "dddd-1")
		fx.convTx(t, cwd, account.BoxAccount, "bbbb-1")
		fx.combined = true
		combined.Store(true)
		if fx.boxed(t, cwd, "").place() == from {
			t.Fatal("the new session is in the old folder")
		}
		if _, ok := st.Get(from, "dddd-1"); !ok {
			t.Fatalf("the record has %+v", st.List())
		}
	})
	t.Run("host", func(t *testing.T) {
		fx, st, combined := setup(t)
		s := exitedSession(t, fx.m, launcher.SpawnSpec{Agent: "claude", Cwd: t.TempDir(), Runtime: config.RuntimeHost})
		fx.m.noteClaudeSessionID(s, s.ID, "aaaa-1")
		if _, ok := st.Get(pastsessions.HostPlace(account.BoxAccount), "aaaa-1"); !ok {
			t.Fatalf("not recorded: %+v", st.List())
		}
		fx.combined = true
		combined.Store(true)
		if err := fx.m.Rename(s.ID, "typed"); err != nil {
			t.Fatal(err)
		}
		if e, ok := st.Get(pastsessions.HostPlace(""), "aaaa-1"); !ok || e.Name != "typed" || e.Account != account.Default || len(st.List()) != 1 {
			t.Fatalf("the record has %+v", st.List())
		}
	})
}

// The data folder can move, so nothing of the record names a place in it.
func TestDataFolderMoved(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		r := newPastRig(t, runtime)
		r.mustRig.l.acct = account.Resolved{Account: account.Account{Name: "work", Provider: account.ProviderClaude}, ConfigDir: filepath.Join(r.data, "accounts", "work", "claude")}
		s := r.begin(t, "auto", givenID)
		if e := r.entry(t, s, s.givenID); e.Account != "work" {
			t.Fatalf("account %q", e.Account)
		}
		if err := r.st.Flush(); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(r.file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), r.data) {
			t.Fatalf("%s: the record names the data folder: %s", runtime, b)
		}
	}
}

// The clock of an entry is the host's: the poll moves it on, and so does the end.
func TestTouch(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	s := r.begin(t, "auto", givenID)
	active := func(d time.Duration) time.Time {
		at := time.Now().Add(d).Round(0)
		s.mu.Lock()
		s.lastActivityAt = at
		s.mu.Unlock()
		return at
	}
	want := func(what string, at time.Time) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !r.entry(t, s, s.givenID).LastActivity.Equal(at); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: last activity %v, want %v", what, r.entry(t, s, s.givenID).LastActivity, at)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.m.PollConversations(ctx, time.Millisecond) }()
	want("the poll", active(10*time.Minute))
	cancel()
	<-done
	at := active(20 * time.Minute)
	ends(t, s)
	want("the end", at)
}

// An id is often known before its file. The entry says when it was found.
func TestSeenWhenLocated(t *testing.T) {
	m, home := newLocatorManager(t)
	m.launcher = fakeLauncher{}
	st := pastsessions.Open(filepath.Join(t.TempDir(), "past-sessions.json"))
	m.SetPastSessions(st)
	writeReg(t, home, 202, regJSON(202, "cccc-3", "6000", "idle")) // no file yet
	m.locate("s1")
	m.locate("s2")
	seen := map[string]bool{}
	for _, e := range st.List() {
		seen[e.AgentSessionID] = e.Seen
	}
	if want := map[string]bool{"aaaa-1": true, "cccc-3": false}; !maps.Equal(seen, want) {
		t.Fatalf("seen %v, want %v", seen, want)
	}
	writeTx(t, home, locCwd, "cccc-3", "x", time.Now())
	m.locate("s2")
	if e, _ := st.Get(pastsessions.HostPlace(""), "cccc-3"); !e.Seen {
		t.Fatal("the file is there now")
	}
}

// What the record will not take is logged, once for each session.
func TestRefusedEntryIsLoggedOnce(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	s := r.begin(t, "auto", "")
	s.nameGiven, s.name = true, strings.Repeat("x", 2<<10)
	logged := captureLog(t)
	for _, sid := range []string{"aaaa-1", "aaaa-2", "aaaa-3"} {
		r.m.noteClaudeSessionID(s, s.ID, sid)
	}
	if n := strings.Count(logged.String(), "past sessions"); n != 1 || len(r.st.List()) != 1 {
		t.Fatalf("%d lines, %d entries: %s", n, len(r.st.List()), logged.String())
	}
}

func TestSameFacts(t *testing.T) {
	a := LaunchFacts{V: launchFactsV, Permission: "auto", HostKeeps: []string{"AWS"}}
	b := a
	b.HostKeeps = slices.Clone(a.HostKeeps)
	if !a.same(b) || !b.same(a) {
		t.Error("equal facts differ")
	}
	none := LaunchFacts{}
	if none.same(none) || a.same(none) || none.same(a) {
		t.Error("no facts are the same as something")
	}
	b.HostKeeps = nil
	if a.same(b) || b.same(a) {
		t.Error("another confirmation is the same")
	}
}

// A folder whose name Claude Code cuts is found by the poll too.
func TestSeenInALongFolder(t *testing.T) {
	cwd := "/home/user/" + strings.Repeat("long-name/", 30) + "w"
	m, home := newLocatorManager(t)
	m.launcher = fakeLauncher{}
	m.sessions["s1"].Cwd = cwd
	st := pastsessions.Open(filepath.Join(t.TempDir(), "past-sessions.json"))
	m.SetPastSessions(st)
	writeReg(t, home, 101, strings.ReplaceAll(regJSON(101, "aaaa-1", "5000", "idle"), locCwd, cwd))
	dir := filepath.Join(home, ".claude", "projects", projectDirName(cwd))
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "aaaa-1.jsonl"), []byte("{}\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	m.locate("s1")
	if e, ok := st.Get(pastsessions.HostPlace(""), "aaaa-1"); !ok || !e.Seen {
		t.Fatalf("recorded %+v", e)
	}
}

// Whether replies are on is part of how a conversation runs, so the record has
// what the person chose last: a form filled from it never turns them back on.
func TestRecordKeepsReplies(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(runtime, func(t *testing.T) {
			r := newPastRig(t, runtime)
			r.mustRig.l.replyDefault = true
			s := r.begin(t, "auto", givenID)
			if e := r.entry(t, s, s.givenID); e.Replyable == nil || !*e.Replyable {
				t.Fatalf("recorded replies %v", e.Replyable)
			}
			if err := r.m.SetReplyable(s.ID, false); err != nil {
				t.Fatal(err)
			}
			if e := r.entry(t, s, s.givenID); e.Replyable == nil || *e.Replyable {
				t.Fatalf("recorded replies %v after they were turned off", e.Replyable)
			}
		})
	}
}

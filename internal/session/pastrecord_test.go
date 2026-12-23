package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	err  error // of ReachFor
}

func (l *pastLauncher) ReachFor(launcher.SpawnSpec) (launcher.ReachFacts, error) {
	return launcher.ReachFacts{Bin: "claude"}, l.err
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
	r.mustRig.l.argv = []string{"sh", "-c", "sleep 30", "sh"}
	r.l = &pastLauncher{mustLauncher: r.mustRig.l, mode: "default"}
	r.m.launcher = r.l
	r.st = pastsessions.Open(r.file)
	r.m.SetPastSessions(r.st)
	if runtime == config.RuntimeBox {
		r.convDir(t)
	}
	return r
}

// begin starts a new conversation in permission mode mode, which the agent then
// reports as sid ("" reports nothing).
func (r *pastRig) begin(t *testing.T, mode, sid string) *Session {
	t.Helper()
	spec := r.spec()
	spec.Resume, spec.Options = "", map[string]any{config.PermissionModeKey: mode}
	s, err := r.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	if sid != "" {
		r.m.noteClaudeSessionID(s, s.ID, sid)
	}
	return s
}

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

func TestRecordHowItStarted(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(runtime, func(t *testing.T) {
			r := newPastRig(t, runtime)
			s := r.begin(t, "auto", "aaaa-1")
			e := r.entry(t, s, "aaaa-1")
			if e.Project != "claude" || e.Cwd != r.cwd || e.Runtime != runtime || e.Account != account.Default || e.CloneOf != "" ||
				e.Options[config.PermissionModeKey] != "auto" || e.Name != "" || e.Seen || e.Workspace != s.workspace ||
				!e.Started.Equal(s.Created.Round(0)) || e.LastActivity.IsZero() {
				t.Fatalf("recorded %+v", e)
			}
			r.wantMode(t, s, "aaaa-1", "auto")
			if md := sidecarEntry(t, r.sidecar, s.ID); md.Launch == nil || md.Launch.Permission != "auto" {
				t.Fatalf("sessions.json has facts %+v", md.Launch)
			}
		})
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
	r.m.noteClaudeSessionID(s, s.ID, "aaaa-1")
	if err := r.st.Flush(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(r.file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "aaaa-1") || !strings.Contains(string(b), "API_KEY") {
		t.Fatalf("the start is not in the record: %s", b)
	}
	if strings.Contains(string(b), "zz-") {
		t.Fatalf("the record holds a value: %s", b)
	}
}

func TestClearMakesSecondEntry(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	s := r.begin(t, "auto", "aaaa-1")
	r.m.noteClaudeSessionID(s, s.ID, "aaaa-2")
	r.wantMode(t, s, "aaaa-1", "auto")
	r.wantMode(t, s, "aaaa-2", "auto")
	if e := r.entry(t, s, "aaaa-2"); !e.Started.After(s.Created) {
		t.Fatalf("the second conversation started %v, its session %v", e.Started, s.Created)
	}
}

// A session that lives through a restart of CuliBox keeps what it was started
// with, also when the project is another one now.
func TestClearAfterRestartKeepsFacts(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	s := r.begin(t, "auto", "aaaa-1")
	md := sidecarEntry(t, r.sidecar, s.ID)
	r.l.mode = "plan"
	m, s2 := r.restarted(t, s.ID, md)
	r.wantMode(t, s2, "aaaa-1", "auto")
	m.noteClaudeSessionID(s2, s2.ID, "aaaa-2")
	r.wantMode(t, s2, "aaaa-2", "auto")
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

func TestOldSessionNoFacts(t *testing.T) {
	r := newPastRig(t, config.RuntimeHost)
	old := sessionMeta{Agent: "claude", Name: "typed long ago", Cwd: r.cwd, Runtime: config.RuntimeHost, Created: time.Now().Add(-time.Hour),
		ClaudeSessionID: "aaaa-1", ClaudeSessionIDs: []string{"aaaa-1"}}
	m, s := r.restarted(t, "claude-1", old)
	e := r.entry(t, s, "aaaa-1")
	if e.Launch != nil || e.Project != "claude" || e.Cwd != r.cwd || e.Name != "" {
		t.Fatalf("recorded %+v", e)
	}
	m.noteClaudeSessionID(s, s.ID, "aaaa-1")
	m.noteClaudeSessionID(s, s.ID, "aaaa-2")
	r.wantMode(t, s, "aaaa-1", "none")
	r.wantMode(t, s, "aaaa-2", "none")
}

// What an ended session left in sessions.json is recorded too. A conversation
// the record lost opens the form, whatever the session says it had.
func TestRestoredConversations(t *testing.T) {
	r := newPastRig(t, config.RuntimeHost)
	at := time.Now().Add(-3 * time.Hour).Round(0)
	md := sessionMeta{Agent: "claude", Cwd: r.cwd, Runtime: config.RuntimeHost, Created: at.Add(-time.Hour), EndedAt: &at,
		ClaudeSessionID: "bbbb-1", ClaudeSessionIDs: []string{"bbbb-0", "bbbb-1"}, Launch: &LaunchFacts{V: launchFactsV, Permission: "auto"}}
	m := NewManager(r.l, newFakeBackend(), 1<<16, time.Minute)
	m.SetPastSessions(r.st)
	if err := errors.Join(m.SetSidecarPath(writeSidecar(t, t.TempDir(), map[string]sessionMeta{"claude-1": md})), m.Reconcile()); err != nil {
		t.Fatal(err)
	}
	m.ResolveBins()
	s, _ := m.Get("claude-1")
	if e := r.entry(t, s, "bbbb-1"); e.Launch != nil || !e.LastActivity.Equal(at) || e.Started.After(at) {
		t.Fatalf("recorded %+v", e)
	}
}

func TestEntryStaysAfterEndAndRetention(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	r.m.retention = 10 * time.Millisecond
	ended, expired := r.begin(t, "auto", "aaaa-1"), r.begin(t, "auto", "aaaa-2")
	if err := r.m.Kill(ended.ID); err != nil {
		t.Fatal(err)
	}
	ends(t, expired)
	for deadline := time.Now().Add(5 * time.Second); len(r.m.List()) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the rows did not go")
		}
	}
	r.wantMode(t, ended, "aaaa-1", "auto")
	r.wantMode(t, expired, "aaaa-2", "auto")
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
	r.m.noteClaudeSessionID(named, named.ID, "bbbb-1")
	if e := r.entry(t, named, "bbbb-1"); e.Name != "typed" {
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

// A box writes the ids CuliBox reads. One of a conversation that was started
// otherwise never gets this session's facts, nor its options: the form opens.
func TestReportedIdOfASibling(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	strict := r.begin(t, "plan", "yyyy-1")
	loose := r.begin(t, config.BypassMode, "xxxx-1")
	r.m.noteClaudeSessionID(loose, loose.ID, "yyyy-1")
	r.wantMode(t, strict, "yyyy-1", "none")
	if e := r.entry(t, strict, "yyyy-1"); e.Options[config.PermissionModeKey] != "plan" {
		t.Fatalf("the form would start from %v", e.Options)
	}
	// Not a second time either, nor by coming back to it.
	for _, sid := range []string{"xxxx-1", "yyyy-1"} {
		r.m.noteClaudeSessionID(loose, loose.ID, sid)
	}
	r.wantMode(t, strict, "yyyy-1", "none")
	r.wantMode(t, strict, "xxxx-1", config.BypassMode)

	// The order does not matter.
	r.m.noteClaudeSessionID(loose, loose.ID, "yyyy-2")
	r.m.noteClaudeSessionID(strict, strict.ID, "yyyy-2")
	r.wantMode(t, strict, "yyyy-2", "none")

	// One that was started the same way keeps its facts.
	same := r.begin(t, "plan", "")
	r.m.noteClaudeSessionID(strict, strict.ID, "yyyy-3")
	r.m.noteClaudeSessionID(same, same.ID, "yyyy-3")
	r.wantMode(t, strict, "yyyy-3", "plan")
}

func TestReportedAtOnce(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	strict, loose := r.begin(t, "plan", ""), r.begin(t, config.BypassMode, "")
	for i := range 50 {
		sid := fmt.Sprintf("yyyy-%d", i)
		var wg sync.WaitGroup
		for _, s := range []*Session{strict, loose} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r.m.noteClaudeSessionID(s, s.ID, sid)
			}()
		}
		wg.Wait()
		r.wantMode(t, strict, sid, "none")
	}
}

// A resumed session has its conversation from the start: no report brings it to
// the record. The person picked it, so it is theirs with what they started now.
func TestResumeIsRecordedAtPublication(t *testing.T) {
	for _, runtime := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(runtime, func(t *testing.T) {
			r := newPastRig(t, runtime)
			r.chat(t)
			// It opened the form, as nobody knew how it was started.
			before := r.begin(t, "plan", mustSID)
			r.m.noteClaudeSessionID(r.begin(t, "auto", ""), "", mustSID)
			r.wantMode(t, before, mustSID, "none")
			for _, in := range r.m.List() {
				_ = r.m.Kill(in.ID)
			}
			spec := r.spec()
			spec.Options = map[string]any{config.PermissionModeKey: "auto"}
			s, err := r.start(t, spec)
			if err != nil {
				t.Fatal(err)
			}
			r.wantMode(t, s, mustSID, "auto")
			if !r.entry(t, s, mustSID).Seen {
				t.Fatal("its transcript was found and is not marked seen")
			}
			r.m.noteClaudeSessionID(s, s.ID, mustSID)
			r.m.noteClaudeSessionID(s, s.ID, "after-clear")
			r.wantMode(t, s, mustSID, "auto")
			r.wantMode(t, s, "after-clear", "auto")
		})
	}
}

// A box that starts a new conversation instead is not on the one it was asked for.
func TestSkippedResumeIsNotRecorded(t *testing.T) {
	r := newPastRig(t, config.RuntimeBox)
	s, err := r.m.Spawn(r.spec())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	if got := r.st.List(); len(got) != 0 {
		t.Fatalf("recorded %+v", got)
	}
}

// Restart resumes the id the row's agent reported. The session's own keeps up
// with the project; a sibling's stays without facts.
func TestRestartVouchesOnlyForItsOwn(t *testing.T) {
	restart := func(t *testing.T, r *pastRig, s *Session) *Session {
		t.Helper()
		ends(t, s)
		ns, err := r.m.Restart(s.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.m.Kill(ns.ID) })
		if ns.claudeSID() != mustSID {
			t.Fatalf("on %q", ns.claudeSID())
		}
		return ns
	}
	t.Run("own", func(t *testing.T) {
		r := newPastRig(t, config.RuntimeBox)
		r.chat(t)
		spec := r.spec()
		spec.Resume = ""
		s, err := r.m.Spawn(spec) // in the project's own mode
		if err != nil {
			t.Fatal(err)
		}
		r.m.noteClaudeSessionID(s, s.ID, mustSID)
		r.l.mode = "auto"
		ns := restart(t, r, s)
		r.wantMode(t, ns, mustSID, "auto")
	})
	t.Run("a sibling's", func(t *testing.T) {
		r := newPastRig(t, config.RuntimeBox)
		r.chat(t)
		strict := r.begin(t, "plan", mustSID)
		ends(t, strict)
		loose := r.begin(t, config.BypassMode, mustSID)
		ns := restart(t, r, loose)
		r.wantMode(t, ns, mustSID, "none")
		if e := r.entry(t, ns, mustSID); e.Options[config.PermissionModeKey] != "plan" {
			t.Fatalf("the form would start from %v", e.Options)
		}
	})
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
		if !errors.Is(err, errResumeChanged) {
			t.Fatalf("%s: err %v, want errResumeChanged", what, err)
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
	r.m.noteClaudeSessionID(s, s.ID, "aaaa-1")
	r.wantMode(t, s, "aaaa-1", "plan")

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
	if _, err := r.m.spawnResume(r.spec(), resumePlan{Must: true, Expect: &seen}); !errors.Is(err, errResumeChanged) || r.rows() != rows {
		t.Fatalf("err %v, %d new audit rows", err, r.rows()-rows)
	}
	// Facts nobody has are no permission.
	if _, err := r.m.spawnResume(r.spec(), resumePlan{Must: true, Expect: &LaunchFacts{}}); !errors.Is(err, errResumeChanged) {
		t.Fatalf("err %v, want errResumeChanged", err)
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
			r.l.err = errors.New("no answer")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPastRig(t, config.RuntimeBox)
			spoil(t, r)
			r.m.SetPastSessions(r.st)
			s := r.begin(t, "auto", "aaaa-1")
			if r.st != nil {
				want := "auto"
				if r.l.err != nil {
					want = "none"
				}
				r.wantMode(t, s, "aaaa-1", want)
				_ = r.st.Flush()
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
		s := r.begin(t, "auto", "aaaa-1")
		if e := r.entry(t, s, "aaaa-1"); e.Account != "work" {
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
	s := r.begin(t, "auto", "aaaa-1")
	active := func(d time.Duration) time.Time {
		at := time.Now().Add(d).Round(0)
		s.mu.Lock()
		s.lastActivityAt = at
		s.mu.Unlock()
		return at
	}
	want := func(what string, at time.Time) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !r.entry(t, s, "aaaa-1").LastActivity.Equal(at); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: last activity %v, want %v", what, r.entry(t, s, "aaaa-1").LastActivity, at)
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
	s.options = map[string]any{"model": strings.Repeat("x", 20<<10)}
	logged := captureLog(t)
	for _, sid := range []string{"aaaa-1", "aaaa-2", "aaaa-3"} {
		r.m.noteClaudeSessionID(s, s.ID, sid)
	}
	if n := strings.Count(logged.String(), "past sessions"); n != 1 || len(r.st.List()) != 0 {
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

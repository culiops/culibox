package session

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
)

// endAnswers makes the box layer answer every end from now on.
func (f *fakeBoxes) endAnswers(ended bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endFn = func(context.Context) (bool, error) { return ended, err }
	f.killErr = err
}

func (f *fakeBoxes) endCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ends)
}

// clientDies ends the process CuliBox sees as session s, which for a box is the
// docker client, and waits until its exit is known.
func clientDies(t *testing.T, s *Session) {
	t.Helper()
	_ = s.cmd.Process.Kill()
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("no exit")
	}
}

// isLeftIn checks that err says the agent of session id may still run in its box.
func isLeftIn(t *testing.T, err error, id string) {
	t.Helper()
	var open *OpenError
	if !errors.As(err, &open) || !open.Left || open.SessionID != id {
		t.Fatalf("err %v (%+v), want the agent of %q left", err, open, id)
	}
}

func nLeft(m *Manager) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.left)
}

// The docker client's end does not end the agent: CuliBox does, once, with a time
// limit and with no lock held. Its conversation is free then.
func TestExitEndsAgentInItsBox(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.chat(t)
	first, err := r.start(t, r.spec())
	if err != nil {
		t.Fatal(err)
	}
	limited := make(chan bool, 9)
	r.boxes.mu.Lock()
	r.boxes.endFn = func(ctx context.Context) (bool, error) {
		_, ok := ctx.Deadline()
		_, _ = r.m.Get(first.ID) // needs m.mu
		_ = first.Info()         // needs s.mu
		limited <- ok
		return true, nil
	}
	r.boxes.mu.Unlock()
	clientDies(t, first)
	select {
	case ok := <-limited:
		if !ok {
			t.Error("no time limit")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("nobody ended the agent, or a lock is held")
	}
	if _, err := r.start(t, r.spec()); err != nil {
		t.Fatalf("a conversation whose agent ended: %v", err)
	}
	if err := r.m.Kill(first.ID); err != nil {
		t.Fatal(err)
	}
	r.boxes.mu.Lock()
	ends := slices.Clone(r.boxes.ends)
	r.boxes.mu.Unlock()
	if !slices.Equal(ends, []string{"ab-box-test/" + first.ID}) || r.boxes.killCount() != 0 {
		t.Fatalf("ends %v, kills %d, want one end", ends, r.boxes.killCount())
	}
	if nLeft(r.m) != 0 {
		t.Fatal("an ended agent is kept")
	}
}

// Neither a Host session nor a shell has an agent in a box.
func TestExitOfHostAndShellAsksNoBox(t *testing.T) {
	for _, tc := range []struct{ name, runtime, bin string }{
		{"host", config.RuntimeHost, "/usr/bin/claude"},
		{"shell in a box", config.RuntimeBox, "/bin/bash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &ctlLauncher{argv: []string{"sh", "-c", "sleep 30"}, bin: tc.bin, runtime: tc.runtime}
			m, _ := newCtlManager(t, l)
			boxes := &fakeBoxes{}
			m.SetBoxes(boxes)
			s, err := m.Spawn(launcher.SpawnSpec{Agent: "x", Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Kill(s.ID) })
			clientDies(t, s)
			time.Sleep(50 * time.Millisecond)
			if n := boxes.endCount(); n != 0 {
				t.Fatalf("%d ends", n)
			}
		})
	}
}

// While nobody knows whether the agent has ended, its conversation starts
// nowhere: not as a resume, not as a Restart of its own row. The next start asks
// again, and goes on once the answer is there.
func TestUnknownAgentKeepsConversation(t *testing.T) {
	for name, answer := range map[string]error{"no proof": nil, "docker does not answer": errors.New("no docker")} {
		t.Run(name, func(t *testing.T) {
			r := newMustRig(t, config.RuntimeBox)
			r.chat(t)
			r.boxes.endAnswers(false, answer)
			first, err := r.start(t, r.spec())
			if err != nil {
				t.Fatal(err)
			}
			clientDies(t, first)
			_, err = r.start(t, r.spec())
			isLeftIn(t, err, first.ID)
			_, err = r.m.Restart(first.ID, "")
			isLeftIn(t, err, first.ID)
			if wraps, releases, _ := r.boxes.counts(); wraps != 3 || nClaims(r.m) != 0 {
				t.Fatalf("boxes started %d, given back %d; %d still reserved", wraps, releases, nClaims(r.m))
			}
			waitFor(t, "every refused start to give its box back", func() bool { _, n, _ := r.boxes.counts(); return n == 3 })
			r.boxes.endAnswers(true, nil)
			again, err := r.m.Restart(first.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = r.m.Kill(again.ID) })
			if nLeft(r.m) != 0 {
				t.Fatal("an ended agent is kept")
			}
		})
	}
}

// The row can go before the answer comes: its retention runs out, or the user
// ends it while docker does not answer. The conversation stays held.
func TestUnknownAgentOutlivesItsRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		kill bool // how the next start ends the agent
		drop func(*Manager, *Session) error
	}{
		{"retention", false, func(m *Manager, s *Session) error { m.pruneExited(s.ID, s); return nil }},
		{"End", true, func(m *Manager, s *Session) error { return m.Kill(s.ID) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMustRig(t, config.RuntimeBox)
			r.chat(t)
			r.boxes.endAnswers(false, errors.New("no docker"))
			first, err := r.start(t, r.spec())
			if err != nil {
				t.Fatal(err)
			}
			if !tc.kill {
				clientDies(t, first)
			}
			if err := tc.drop(r.m, first); err != nil {
				t.Fatal(err)
			}
			if _, ok := r.m.Get(first.ID); ok {
				t.Fatal("the row is there")
			}
			_, err = r.start(t, r.spec())
			isLeftIn(t, err, "")
			waitFor(t, "the exit to ask", func() bool { return r.boxes.endCount()+r.boxes.killCount() >= 2 })
			kills := r.boxes.killCount()
			r.boxes.endAnswers(true, nil)
			if _, err := r.start(t, r.spec()); err != nil {
				t.Fatal(err)
			}
			if got := r.boxes.killCount() > kills; got != tc.kill {
				t.Errorf("ended as the user asked: %v, want %v", got, tc.kill)
			}
			if nLeft(r.m) != 0 {
				t.Fatal("an ended agent is kept")
			}
		})
	}
}

// End reaches an agent that the exit could not prove to be the session's own.
func TestEndOfUnknownAgentFreesConversation(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.chat(t)
	r.boxes.endAnswers(false, nil)
	first, err := r.start(t, r.spec())
	if err != nil {
		t.Fatal(err)
	}
	clientDies(t, first)
	if err := r.m.Kill(first.ID); err != nil {
		t.Fatal(err)
	}
	if r.boxes.killCount() != 1 || nLeft(r.m) != 0 {
		t.Fatalf("%d kills, %d left", r.boxes.killCount(), nLeft(r.m))
	}
	if _, err := r.start(t, r.spec()); err != nil {
		t.Fatal(err)
	}
}

// A row from before a restart of CuliBox: nobody saw its agent end.
func TestRestoredRowAsksBeforeResume(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	r.chat(t)
	r.boxes.endAnswers(false, nil)
	row := sessionMeta{Agent: "claude", Cwd: r.cwd, Runtime: config.RuntimeBox, Box: "ab-box-test", TranscriptKey: r.boxes.conv, Created: time.Now().Add(-time.Hour), ClaudeSessionID: mustSID}
	old := r.m.restoreDead("claude-9", row, time.Now())
	_, err := r.start(t, r.spec())
	isLeftIn(t, err, old.ID)
	r.boxes.endAnswers(true, nil)
	if _, err := r.start(t, r.spec()); err != nil {
		t.Fatal(err)
	}
}

// That the agent may still run outlives a restart of CuliBox, without a row and as
// the user left it; once it is known to have ended nothing of it is kept.
func TestUnknownAgentOutlivesARestart(t *testing.T) {
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprint("ended by the user ", ended), func(t *testing.T) {
			r := newMustRig(t, config.RuntimeBox)
			path := filepath.Join(t.TempDir(), "sessions.json")
			if err := r.m.SetSidecarPath(path); err != nil {
				t.Fatal(err)
			}
			r.chat(t)
			r.boxes.endAnswers(false, errors.New("no docker"))
			first, err := r.start(t, r.spec())
			if err != nil {
				t.Fatal(err)
			}
			if ended {
				err = r.m.Kill(first.ID)
			} else {
				clientDies(t, first)
				r.m.pruneExited(first.ID, first)
			}
			if err != nil {
				t.Fatal(err)
			}

			// The next CuliBox: its own session record, no session that runs.
			next := newMustRig(t, config.RuntimeBox)
			next.cwd, next.home = r.cwd, r.home
			next.m.SetPaths(r.home, r.data)
			next.boxes.conv = r.boxes.conv
			next.m.backend = newFakeBackend()
			if err := next.m.SetSidecarPath(path); err != nil {
				t.Fatal(err)
			}
			if err := next.m.Reconcile(); err != nil {
				t.Fatal(err)
			}
			if got := next.m.List(); len(got) != 0 || nLeft(next.m) != 1 {
				t.Fatalf("%d rows, %d left", len(got), nLeft(next.m))
			}
			next.m.backend = nil // what starts now needs a real process
			next.boxes.endAnswers(false, errors.New("no docker"))
			_, err = next.start(t, next.spec())
			isLeftIn(t, err, "")
			if got := next.boxes.killCount() > 0; got != ended {
				t.Errorf("ended as the user asked: %v, want %v", got, ended)
			}
			next.boxes.endAnswers(true, nil)
			if _, err := next.start(t, next.spec()); err != nil {
				t.Fatal(err)
			}
			sc, err := openSidecar(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, kept := sc.all()[first.ID]; kept || nLeft(next.m) != 0 {
				t.Fatal("an ended agent is kept")
			}
		})
	}
}

// The row that a restart replaces is gone, the record of its agent is not.
func TestReplacedRowKeepsItsUnknownAgent(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	path := filepath.Join(t.TempDir(), "sessions.json")
	if err := r.m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	r.chat(t)
	r.boxes.endAnswers(false, errors.New("no docker"))
	first, err := r.start(t, r.spec())
	if err != nil {
		t.Fatal(err)
	}
	clientDies(t, first)
	next := r.m.restoreDead("claude-9", sessionMeta{Agent: "claude", Cwd: r.cwd, Runtime: config.RuntimeBox, Created: time.Now()}, time.Now())
	r.m.mu.Lock()
	gone, _ := r.m.handOverLocked(next, []*Session{first})
	rec := r.m.sidecar
	r.m.mu.Unlock()
	rec.handOver(next.ID, sessionMeta{Agent: "claude"}, gone, nil)
	r.m.replaceRow(first, next, "")
	sc, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	if md, kept := sc.all()[first.ID]; !kept || !md.Left || md.EndAsked || nLeft(r.m) != 1 {
		t.Fatalf("kept %v, %+v, %d left", kept, md, nLeft(r.m))
	}
}

// Many of them do not pile up.
func TestLeftAgentsBounded(t *testing.T) {
	recs := map[string]sessionMeta{}
	for i := range leftMax + 5 {
		recs[fmt.Sprintf("claude-%d", i+1)] = sessionMeta{Agent: "claude", Runtime: config.RuntimeBox, Box: "ab-x", TranscriptKey: testConvFolder,
			ClaudeSessionID: mustSID, Created: time.Now().Add(-time.Duration(i) * time.Hour), Left: true}
	}
	path := writeSidecar(t, t.TempDir(), recs)
	m := newReconcileManager(t, newFakeBackend(), path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	sc, _ := openSidecar(path)
	_, newest := sc.all()["claude-1"]
	if nLeft(m) != leftMax || len(sc.all()) != leftMax || !newest || len(m.List()) != 0 {
		t.Fatalf("%d left, %d recorded, the newest %v, %d rows", nLeft(m), len(sc.all()), newest, len(m.List()))
	}
}

// An agent is ended by its session's id, so no new session gets the id of one that
// is left, also when the file with the last ids is lost.
func TestLeftAgentKeepsItsID(t *testing.T) {
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{"claude-1": {Agent: "claude", Runtime: config.RuntimeBox, Box: "ab-x",
		TranscriptKey: testConvFolder, ClaudeSessionID: mustSID, Created: time.Now(), Left: true}})
	m := newReconcileManager(t, newFakeBackend(), path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	id := m.nextIDLocked("claude")
	m.mu.Unlock()
	if id != "claude-2" {
		t.Fatalf("the next session is %s", id)
	}
}

// A session that moves to the conversation after the claim was made still runs:
// its agent is not one that was left.
func TestLeftAgentsAreOfEndedSessions(t *testing.T) {
	r := newMustRig(t, config.RuntimeBox)
	at := pastsessions.BoxPlace(testConvFolder)
	c := &claim{m: r.m, id: mustSID, places: []pastsessions.Place{at}}
	s := &Session{ID: "s1", Runtime: config.RuntimeBox, Box: "ab-s1", agentKind: true, transcriptKey: testConvFolder, claudeSessionID: mustSID}
	r.m.sessions["s1"] = s
	for _, status := range []string{statusLive, statusDetached} {
		s.status = status
		if got := c.leftAgents(); len(got) != 0 {
			t.Fatalf("a %s session: %v", status, got[0].ID)
		}
	}
	s.status = statusExited
	if got := c.leftAgents(); len(got) != 1 {
		t.Fatalf("an ended session: %d", len(got))
	}
	for _, tc := range []struct {
		name  string
		claim claim
		gone  bool
	}{
		{"another conversation", claim{m: r.m, id: "other", places: c.places}, false},
		{"another folder", claim{m: r.m, id: mustSID, places: []pastsessions.Place{pastsessions.HostPlace("")}}, false},
		{"known to have ended", *c, true},
	} {
		s.agentGone = tc.gone
		if got := tc.claim.leftAgents(); len(got) != 0 {
			t.Errorf("%s: %v", tc.name, got[0].ID)
		}
	}
}

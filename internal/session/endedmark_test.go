package session

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/launcher"
)

// exitAgent makes the fake agent exit: the inner process is gone, then the
// attach process dies, which reap classifies as a genuine exit.
func exitAgent(fb *fakeBackend, id string) {
	fb.mu.Lock()
	fb.alive[id] = false
	fb.mu.Unlock()
	fb.crashAttach(id)
}

func spawnForEndedMark(t *testing.T) (*Manager, *fakeBackend, *Session, string) {
	t.Helper()
	fb := newFakeBackend()
	path := filepath.Join(t.TempDir(), "sessions.json")
	m := NewManager(fakeLauncher{}, fb, 1<<16, time.Minute)
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	m.endedSettle = 50 * time.Millisecond
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return m, fb, s, path
}

func TestEndedMarkerWrittenAfterSettle(t *testing.T) {
	_, fb, s, path := spawnForEndedMark(t)
	exitAgent(fb, s.ID)
	select {
	case <-s.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("session never finalized")
	}
	// The settle starts only after the release calls, so poll rather than sleep.
	var md sessionMeta
	deadline := time.Now().Add(2 * time.Second)
	for {
		sc, err := openSidecar(path)
		if err != nil {
			t.Fatal(err)
		}
		var ok bool
		if md, ok = sc.all()[s.ID]; ok && md.EndedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("EndedAt not written after the settle (record present: %v)", ok)
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.mu.Lock()
	exitAt := s.exitAt
	s.mu.Unlock()
	if !md.EndedAt.Truncate(time.Second).Equal(exitAt.Truncate(time.Second)) {
		t.Fatalf("EndedAt = %v, want the exit time %v", md.EndedAt, exitAt)
	}
}

func TestEndedMarkerNotWrittenAfterShutdown(t *testing.T) {
	m, fb, s, path := spawnForEndedMark(t)
	exitAgent(fb, s.ID)
	select {
	case <-s.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("session never finalized")
	}
	m.BeginShutdown()
	time.Sleep(200 * time.Millisecond)

	sc, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	md, ok := sc.all()[s.ID]
	if !ok {
		t.Fatal("record missing")
	}
	if md.EndedAt != nil {
		t.Fatalf("EndedAt = %v written after the shutdown signal", md.EndedAt)
	}
}

func TestEndedMarkerNotWrittenForKilledSession(t *testing.T) {
	m, _, s, path := spawnForEndedMark(t)
	if err := m.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	sc, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sc.all()[s.ID]; ok {
		t.Fatal("record present after Kill: the setter resurrected it")
	}
}

func TestSetEndedAtStoppedAtAbsentIDNoop(t *testing.T) {
	sc, err := openSidecar(filepath.Join(t.TempDir(), "sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sc.setEndedAt("nope", now)
	sc.setStoppedAt("nope", now)
	if len(sc.all()) != 0 {
		t.Fatal("a setter created an entry for an unknown id")
	}
	sc.put("claude-1", sessionMeta{Agent: "claude", Created: now})
	sc.setEndedAt("claude-1", now)
	sc.setStoppedAt("claude-1", now)
	re, err := openSidecar(sc.path)
	if err != nil {
		t.Fatal(err)
	}
	md := re.all()["claude-1"]
	if md.EndedAt == nil || md.StoppedAt == nil {
		t.Fatalf("ended_at/stopped_at not persisted: %+v", md)
	}
}

func TestDefaultRetentionIs15Minutes(t *testing.T) {
	if got := NewManager(fakeLauncher{}, nil, 1<<16, 0).retention; got != 15*time.Minute {
		t.Fatalf("default retention = %v, want 15m", got)
	}
}

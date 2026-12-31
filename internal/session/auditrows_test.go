package session

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// #427: a Host start with bindings or drops, a login on this machine, and an end
// with work not home each write an audit row.

func hostAckHarness(t *testing.T) (*dropsHarness, *fakeSpawnAudit) {
	t.Helper()
	h := ownLoginHarness(t, boundDropsLauncher([]string{"sh", "-c", "sleep 30"}, config.RuntimeBox))
	return h, auditOf(h)
}

func TestHostAckWritesItsRowBeforeTheStart(t *testing.T) {
	h, fa := hostAckHarness(t)
	spec := hostAckSpec(t)
	spec.Actor = "bearer"
	s, err := h.m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	got := fa.ackRecords()
	want := []HostAckRecord{{SessionID: s.ID, Profile: "p", Actor: "bearer",
		Keeps: []string{"AWS", "GitHub", "token"}, Drops: []string{"context paths"}}}
	if len(got) != 1 || got[0].SessionID != want[0].SessionID || got[0].Profile != "p" || got[0].Actor != "bearer" ||
		!slices.Equal(got[0].Keeps, want[0].Keeps) || !slices.Equal(got[0].Drops, want[0].Drops) {
		t.Fatalf("ack rows = %+v, want %+v", got, want)
	}
}

// A profile with bindings and nothing to drop still writes its ack: Keeps set,
// Drops empty.
func TestHostAckGuardrailOnly(t *testing.T) {
	l := boundDropsLauncher([]string{"sh", "-c", "sleep 30"}, config.RuntimeBox)
	l.drops = nil
	h := ownLoginHarness(t, l)
	fa := auditOf(h)
	s, err := h.m.Spawn(hostAckSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	got := fa.ackRecords()
	if len(got) != 1 || !slices.Equal(got[0].Keeps, []string{"AWS", "GitHub", "token"}) || len(got[0].Drops) != 0 {
		t.Fatalf("ack rows = %+v, want one with keeps AWS, GitHub, token and no drops", got)
	}
}

func TestHostAckActorDefaultsToWeb(t *testing.T) {
	h, fa := hostAckHarness(t)
	s, err := h.m.Spawn(hostAckSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if got := fa.ackRecords(); len(got) != 1 || got[0].Actor != "web" {
		t.Fatalf("ack rows = %+v, want one by web", got)
	}
}

// A Host start with nothing to confirm writes no ack row, and neither does a Box start.
func TestNoAckRowWithoutBindingsOrDrops(t *testing.T) {
	h := ownLoginHarness(t, dropsLauncher{tieredLauncher: tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeBox}})
	s, err := h.m.Spawn(hostAckSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	if got := auditOf(h).ackRecords(); len(got) != 0 {
		t.Fatalf("ack rows = %+v, want none", got)
	}
}

func TestHostAckRefusedWhenTheRowCannotBeWritten(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(h *dropsHarness, fa *fakeSpawnAudit)
	}{
		{"write fails", func(_ *dropsHarness, fa *fakeSpawnAudit) { fa.ackErr = errors.New("disk full") }},
		{"no auditor", func(h *dropsHarness, _ *fakeSpawnAudit) { h.m.SetSpawnAudit(nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, fa := hostAckHarness(t)
			tc.set(h, fa)
			s, err := h.m.Spawn(hostAckSpec(t))
			if err == nil {
				_ = h.m.Kill(s.ID)
				t.Fatal("a Host start whose ack row failed was accepted")
			}
			if !errors.Is(err, ErrSpawnAudit) || err.Error() == ErrSpawnAudit.Error() {
				t.Fatalf("err = %v, want its own words wrapping ErrSpawnAudit", err)
			}
			// True for a start a saved project agreed to, as for one confirmed now.
			if want := "CuliBox could not record this Host start, so it was not started; retry shortly"; err.Error() != want {
				t.Fatalf("err = %q, want %q", err, want)
			}
			if n := len(h.m.List()); n != 0 {
				t.Fatalf("%d sessions after a refused start", n)
			}
		})
	}
}

// The ack row is written before host_own_login and spawn_env, so a start the ack
// refused leaves no other row.
func TestHostAckRefusalLeavesNoOtherRow(t *testing.T) {
	h, fa := hostAckHarness(t)
	fa.ackErr = errors.New("disk full")
	if _, err := h.m.Spawn(ownSpec(t, launcher.OwnLoginGitHub)); err == nil {
		t.Fatal("start accepted")
	}
	if len(fa.records()) != 0 || len(fa.envRecords()) != 0 {
		t.Fatalf("rows after a refused ack: own=%+v env=%+v", fa.records(), fa.envRecords())
	}
}

func TestHostLoginWritesItsRow(t *testing.T) {
	l := newLoginLauncher(t)
	m := NewManager(l, newFakeBackend(), 1<<16, time.Minute)
	fa := &fakeSpawnAudit{}
	m.SetSpawnAudit(fa)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "claude", Account: "work", Runtime: config.RuntimeHost, Login: true, Actor: "bearer"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	got := fa.loginRecords()
	if len(got) != 1 || got[0] != (HostLoginRecord{SessionID: s.ID, Profile: "claude", Account: "work", Actor: "bearer"}) {
		t.Fatalf("login rows = %+v", got)
	}
	// A plain Host start of the same account writes none.
	p, err := m.Spawn(launcher.SpawnSpec{Agent: "claude", Account: "work", Runtime: config.RuntimeHost, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(p.ID) })
	if got := fa.loginRecords(); len(got) != 1 {
		t.Fatalf("login rows = %+v after a plain start, want still 1", got)
	}
}

func TestHostLoginRefusedWhenTheRowCannotBeWritten(t *testing.T) {
	for _, tc := range []struct {
		name string
		fa   *fakeSpawnAudit
	}{
		{"write fails", &fakeSpawnAudit{loginErr: errors.New("disk full")}},
		{"no auditor", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLoginLauncher(t)
			fb := newFakeBackend()
			m := NewManager(l, fb, 1<<16, time.Minute)
			if tc.fa != nil {
				m.SetSpawnAudit(tc.fa)
			}
			s, err := m.Spawn(launcher.SpawnSpec{Agent: "claude", Account: "work", Runtime: config.RuntimeHost, Login: true})
			if err == nil {
				_ = m.Kill(s.ID)
				t.Fatal("a login whose row failed was accepted")
			}
			if !errors.Is(err, ErrSpawnAudit) || err.Error() == ErrSpawnAudit.Error() {
				t.Fatalf("err = %v, want its own words wrapping ErrSpawnAudit", err)
			}
			if n := len(m.List()); n != 0 {
				t.Fatalf("%d sessions after a refused login", n)
			}
			if ids, _ := fb.List(); len(ids) != 0 {
				t.Fatalf("backend started %v", ids)
			}
		})
	}
}

// notHomeHooks is fakeCloneHooks that also answers the profile's not-home state.
type notHomeHooks struct {
	*fakeCloneHooks
	state *NotHomeState
}

func (h notHomeHooks) NotHome(config.Clone) *NotHomeState { return h.state }

func endHarness(t *testing.T, hooks CloneHooks) (*Manager, *Session, *fakeSpawnAudit) {
	t.Helper()
	l, dir := testCloneLauncher(t, config.RuntimeBox)
	m, _ := cloneManager(t, l, hooks)
	fa := &fakeSpawnAudit{}
	m.SetSpawnAudit(fa)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "clone", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	return m, s, fa
}

func two(n int) *int { return &n }

// waitEnds waits for the session_end_not_home rows, which are written off the
// end's own path, and returns them.
func (f *fakeSpawnAudit) waitEnds(t *testing.T, n int) []SessionEndRecord {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if got := f.endRecords(); len(got) >= n || time.Now().After(deadline) {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestEndWithWorkNotHomeWritesTheRow(t *testing.T) {
	m, s, fa := endHarness(t, &fakeCloneHooks{})
	s.setReturn(&ReturnSummary{Trigger: "idle", NotHome: []NotHomeBranch{{Branch: "a"}, {Branch: "b"}}, Uncommitted: two(3)})
	if err := m.KillAs(s.ID, "bearer"); err != nil {
		t.Fatal(err)
	}
	got := fa.waitEnds(t, 1)
	want := SessionEndRecord{SessionID: s.ID, Profile: "clone", Actor: "bearer", Branches: 2, Uncommitted: 3}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("end rows = %+v, want [%+v]", got, want)
	}
	if _, ok := m.Get(s.ID); ok {
		t.Fatal("session still there after Kill")
	}
}

// A locked audit.db never delays the end: the row is written off the end's
// path, and still lands (with the counts read before the kill) once it frees.
func TestEndDoesNotWaitOnTheAuditStore(t *testing.T) {
	m, s, fa := endHarness(t, &fakeCloneHooks{})
	s.setReturn(&ReturnSummary{Trigger: "idle", NotHome: []NotHomeBranch{{Branch: "a"}}, Uncommitted: two(1)})
	release := make(chan struct{})
	fa.onEnd = func(SessionEndRecord) { <-release }
	done := make(chan error, 1)
	go func() { done <- m.KillAs(s.ID, "web") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("End waited on the audit store")
	}
	if _, ok := m.Get(s.ID); ok {
		t.Fatal("session still there after Kill")
	}
	close(release)
	got := fa.waitEnds(t, 1)
	if len(got) != 1 || got[0].Branches != 1 || got[0].Uncommitted != 1 {
		t.Fatalf("end rows = %+v", got)
	}
}

func TestEndWithUncommittedFilesOnlyIsRecorded(t *testing.T) {
	m, s, fa := endHarness(t, &fakeCloneHooks{})
	s.setReturn(&ReturnSummary{Trigger: "exit", Uncommitted: two(4), UncommittedCut: true})
	if err := m.KillAs(s.ID, "web"); err != nil {
		t.Fatal(err)
	}
	got := fa.waitEnds(t, 1)
	if len(got) != 1 || got[0].Branches != 0 || got[0].Uncommitted != 4 || !got[0].UncommittedCut {
		t.Fatalf("end rows = %+v", got)
	}
}

func TestEndWithEverythingHomeWritesNoRow(t *testing.T) {
	m, s, fa := endHarness(t, &fakeCloneHooks{})
	s.setReturn(&ReturnSummary{Trigger: "exit", Home: []string{"a"}, Uncommitted: two(0)})
	if err := m.KillAs(s.ID, "web"); err != nil {
		t.Fatal(err)
	}
	if got := fa.endRecords(); len(got) != 0 {
		t.Fatalf("end rows = %+v, want none", got)
	}
}

func TestEndOfANonCloneSessionWritesNoRow(t *testing.T) {
	h := ownLoginHarness(t, boundDropsLauncher([]string{"sh", "-c", "sleep 30"}, config.RuntimeBox))
	s, err := h.m.Spawn(hostAckSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.m.KillAs(s.ID, "web"); err != nil {
		t.Fatal(err)
	}
	if got := auditOf(h).endRecords(); len(got) != 0 {
		t.Fatalf("end rows = %+v, want none", got)
	}
}

// With no return of its own yet, the row reads the profile's state.
func TestEndFallsBackToTheProfileState(t *testing.T) {
	hooks := notHomeHooks{&fakeCloneHooks{}, &NotHomeState{Branches: []NotHomeBranch{{Branch: "x"}}, Uncommitted: two(2)}}
	m, s, fa := endHarness(t, hooks)
	if err := m.KillAs(s.ID, "web"); err != nil {
		t.Fatal(err)
	}
	got := fa.waitEnds(t, 1)
	if len(got) != 1 || got[0].Branches != 1 || got[0].Uncommitted != 2 {
		t.Fatalf("end rows = %+v", got)
	}
}

// A last return that came home clean wins over an older profile state: the
// row never says "not home" about a return that says home.
func TestEndTrustsTheSessionsOwnReturnOverTheProfileState(t *testing.T) {
	hooks := notHomeHooks{&fakeCloneHooks{}, &NotHomeState{Branches: []NotHomeBranch{{Branch: "x"}}}}
	m, s, fa := endHarness(t, hooks)
	s.setReturn(&ReturnSummary{Trigger: "exit", Home: []string{"x"}})
	if err := m.KillAs(s.ID, "web"); err != nil {
		t.Fatal(err)
	}
	if got := fa.endRecords(); len(got) != 0 {
		t.Fatalf("end rows = %+v, want none", got)
	}
}

// The row is best effort: a failing store never keeps the session.
func TestEndProceedsWhenTheRowFails(t *testing.T) {
	m, s, fa := endHarness(t, &fakeCloneHooks{})
	fa.endErr = errors.New("disk full")
	s.setReturn(&ReturnSummary{Trigger: "exit", NotHome: []NotHomeBranch{{Branch: "a"}}})
	if err := m.KillAs(s.ID, "web"); err != nil {
		t.Fatalf("Kill = %v, want nil", err)
	}
	if _, ok := m.Get(s.ID); ok {
		t.Fatal("session survived a failed audit row")
	}
}

func TestEndProceedsWithNoAuditor(t *testing.T) {
	m, s, _ := endHarness(t, &fakeCloneHooks{})
	m.SetSpawnAudit(nil)
	s.setReturn(&ReturnSummary{Trigger: "exit", NotHome: []NotHomeBranch{{Branch: "a"}}})
	if err := m.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
}

// An end while the exit return is still running goes ahead; the row uses the
// last known return.
func TestEndDuringARunningReturnUsesTheLastKnownLine(t *testing.T) {
	hooks := &fakeCloneHooks{retEnter: make(chan struct{}, 1), retHold: make(chan struct{})}
	m, s, fa := endHarness(t, hooks)
	s.setReturn(&ReturnSummary{Trigger: "idle", NotHome: []NotHomeBranch{{Branch: "a"}}})
	if err := m.BringHome(s.ID, nil, "web"); err != nil {
		t.Fatal(err)
	}
	<-hooks.retEnter // the return is now running and blocked
	done := make(chan error, 1)
	go func() { done <- m.KillAs(s.ID, "web") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Kill waited for the running return")
	}
	close(hooks.retHold)
	got := fa.waitEnds(t, 1)
	if len(got) != 1 || got[0].Branches != 1 {
		t.Fatalf("end rows = %+v, want one naming 1 branch", got)
	}
}

package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/library"
)

// openID is a 16-hex open folder id, as stepbox.NewOpenFolder makes one.
const openID = "0123456789abcdef"

// appOpenSpec is an Open session's spec as the apps seam would give it: the
// docker CLI's argv (a stand-in process here) and the values of its -e names.
func appOpenSpec(project string, end func()) AppOpenSpec {
	return AppOpenSpec{
		Project: project,
		Name:    "cost-report · summarize · run 89abcdef",
		Account: "work",
		Argv:    []string{"/usr/bin/docker", "run", "--rm", "-i", "-t", "--name", "ab-step-" + openID, "-e", "CLAUDE_CODE_OAUTH_TOKEN", "img"},
		Env:     []string{"CLAUDE_CODE_OAUTH_TOKEN=tok-value", "HTTPS_PROXY=http://step-x:pw@10.0.0.1:3128"},
		Record:  AppOpenRecord{Instance: "inst-1", Run: "run-1", Step: "summarize", OpenID: openID, Box: "ab-step-" + openID},
		End:     end,
	}
}

// endCounter counts End calls; each call can check the locks are free.
type endCounter struct {
	n    atomic.Int32
	m    *Manager // when set, End takes m.mu (through Get) and the session's mu (Info)
	id   atomic.Value
	slow time.Duration
}

func (c *endCounter) end() {
	c.n.Add(1)
	if c.m != nil {
		// Called under m.mu or the session's own mu, this deadlocks: the
		// test's timeout names it.
		_ = c.m.List()
		if id, ok := c.id.Load().(string); ok {
			if s, ok := c.m.Get(id); ok {
				_ = s.Info()
			}
		}
	}
	time.Sleep(c.slow)
}

func waitEnds(t *testing.T, c *endCounter, want int32) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c.n.Load() == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("End ran %d times, want %d", c.n.Load(), want)
}

// exitAppOpen makes the session's agent end: the inner process is gone and
// the attach client exits, so reap finalizes it.
func exitAppOpen(t *testing.T, fb *fakeBackend, s *Session) {
	t.Helper()
	fb.mu.Lock()
	fb.alive[s.ID] = false
	fb.mu.Unlock()
	fb.crashAttach(s.ID)
	select {
	case <-s.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the session did not finalize after its agent ended")
	}
}

func appOpenManager(t *testing.T, l launcher.Builder, retention time.Duration) (*Manager, *fakeBackend, string) {
	t.Helper()
	fb := newFakeBackend()
	m := NewManager(l, fb, 1<<16, retention)
	path := filepath.Join(t.TempDir(), "sessions.json")
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, in := range m.List() {
			_ = m.Kill(in.ID)
		}
	})
	return m, fb, path
}

func TestSpawnAppOpenListedUnderProject(t *testing.T) {
	m, fb, path := appOpenManager(t, fakeLauncher{}, time.Minute)
	t.Setenv("CULIBOX_T3_DAEMON_ONLY", "daemon-secret")
	s, err := m.SpawnAppOpen(appOpenSpec("proj", func() {}))
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "proj-1" {
		t.Fatalf("id = %q, want proj-1 (nextIDLocked under the project)", s.ID)
	}
	var in Info
	for _, i := range m.List() {
		if i.ID == s.ID {
			in = i
		}
	}
	if in.Agent != "proj" || in.Name != "cost-report · summarize · run 89abcdef" || in.Runtime != config.RuntimeBox ||
		in.Box != "" || in.Cwd != "" || in.Account != "work" || in.Exited {
		t.Fatalf("listed as %+v", in)
	}
	fb.mu.Lock()
	created, cwds, env := slices.Clone(fb.created), slices.Clone(fb.cwds), slices.Clone(fb.envs[s.ID])
	fb.mu.Unlock()
	if !slices.Equal(created, []string{"proj-1"}) || !slices.Equal(cwds, []string{""}) {
		t.Fatalf("backend.Create = %v in %q, want proj-1 in no cwd", created, cwds)
	}
	// The env is built like a boxed session's (launcher.CuratedEnv, then the
	// values): the daemon's own environment does not reach the abduco server.
	for _, kv := range appOpenSpec("proj", nil).Env {
		if !slices.Contains(env, kv) {
			t.Errorf("value %q is not in the docker CLI's env %q", kv, env)
		}
	}
	if !slices.Equal(env[:len(launcher.CuratedEnv())], launcher.CuratedEnv()) {
		t.Errorf("env does not start with the curated base: %q", env)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "CULIBOX_T3_DAEMON_ONLY=") {
			t.Errorf("the daemon's own env reached the session: %q", kv)
		}
	}
	// Persisted as an Open session, so a restart can end it.
	rec := readSidecarJSON(t, path)["proj-1"]
	ao, _ := rec["app_open"].(map[string]any)
	if rec["agent"] != "proj" || rec["runtime"] != config.RuntimeBox || ao["open_id"] != openID || ao["box"] != "ab-step-"+openID ||
		ao["instance"] != "inst-1" || ao["run"] != "run-1" || ao["step"] != "summarize" {
		t.Fatalf("sidecar record = %v", rec)
	}
	// Ids are shared with the project's ordinary sessions, never reissued.
	s2, err := m.SpawnAppOpen(appOpenSpec("proj", func() {}))
	if err != nil || s2.ID != "proj-2" {
		t.Fatalf("second open = %v, %v; want proj-2", s2, err)
	}
	o, err := m.Spawn(launcher.SpawnSpec{Agent: "proj"})
	if err != nil || o.ID != "proj-3" {
		t.Fatalf("ordinary spawn = %v, %v; want proj-3", o, err)
	}
	if m.LiveAppOpens()[openID] != true || len(m.LiveAppOpens()) != 1 {
		t.Fatalf("LiveAppOpens = %v", m.LiveAppOpens())
	}
}

func TestSpawnAppOpenRefusesABadSpec(t *testing.T) {
	m, fb, _ := appOpenManager(t, fakeLauncher{}, time.Minute)
	for name, mut := range map[string]func(*AppOpenSpec){
		"no project":         func(s *AppOpenSpec) { s.Project = "" },
		"no argv":            func(s *AppOpenSpec) { s.Argv = nil },
		"relative argv[0]":   func(s *AppOpenSpec) { s.Argv[0] = "docker" },
		"no open id":         func(s *AppOpenSpec) { s.Record.OpenID = "" },
		"no end":             func(s *AppOpenSpec) { s.End = nil },
		"project with space": func(s *AppOpenSpec) { s.Project = "a b" },
		"project with slash": func(s *AppOpenSpec) { s.Project = "../x" },
	} {
		spec := appOpenSpec("proj", func() { t.Errorf("%s: End ran on a refusal", name) })
		mut(&spec)
		if _, err := m.SpawnAppOpen(spec); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if len(fb.created) != 0 {
		t.Fatalf("a refused spec started %v", fb.created)
	}
}

// failingCreate is a backend whose Create fails after abduco made the session.
type failingCreate struct{ *fakeBackend }

func (f failingCreate) Create(id, cwd string, argv, env []string) error {
	_ = f.fakeBackend.Create(id, cwd, argv, env)
	return errors.New("agent exited within the readiness poll")
}

func TestSpawnAppOpenFailureLeavesNothing(t *testing.T) {
	fb := newFakeBackend()
	m := NewManager(fakeLauncher{}, failingCreate{fb}, 1<<16, time.Minute)
	path := filepath.Join(t.TempDir(), "sessions.json")
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	var c endCounter
	if _, err := m.SpawnAppOpen(appOpenSpec("proj", c.end)); err == nil {
		t.Fatal("a failed Create was not returned")
	}
	if !fb.wasKilled("proj-1") {
		t.Fatal("the abduco session of a failed start was not torn down")
	}
	if c.n.Load() != 0 {
		t.Fatal("End ran on a failed start: the seam's error path owns the clean-up")
	}
	if len(m.List()) != 0 || len(m.LiveAppOpens()) != 0 {
		t.Fatalf("a failed start is listed: %v", m.List())
	}
	if _, err := os.Stat(path); err == nil {
		if rec := readSidecarJSON(t, path); len(rec) != 0 {
			t.Fatalf("a failed start left a record: %v", rec)
		}
	}
}

func TestAppOpenNotRestartable(t *testing.T) {
	l := &countingLauncher{}
	m, fb, _ := appOpenManager(t, l, time.Minute)
	s, err := m.SpawnAppOpen(appOpenSpec("proj", func() {}))
	if err != nil {
		t.Fatal(err)
	}
	// A conversation id the registry could have learned: without the guard
	// the row would be resumable.
	s.mu.Lock()
	s.claudeSessionID = "11111111-2222-3333-4444-555555555555"
	s.mu.Unlock()
	o, err := m.Spawn(launcher.SpawnSpec{Agent: "proj"})
	if err != nil {
		t.Fatal(err)
	}
	exitAppOpen(t, fb, s)
	exitAppOpen(t, fb, o)
	builds := l.n.Load()
	if _, err := m.Restart(s.ID, "web"); !errors.Is(err, ErrNotRestartable) {
		t.Fatalf("Restart = %v, want ErrNotRestartable", err)
	}
	if l.n.Load() != builds {
		t.Fatal("Restart of an Open session built a command")
	}
	if _, ok := m.Get(s.ID); !ok {
		t.Fatal("a refused Restart dropped the row")
	}
	byID := infoByID(m)
	if in := byID[s.ID]; in.RestartBlocked != ErrNotRestartable.Error() || in.Resumable {
		t.Fatalf("Open session row: RestartBlocked %q Resumable %v", in.RestartBlocked, in.Resumable)
	}
	// An ordinary exited session of the same project is unchanged.
	if in := byID[o.ID]; in.RestartBlocked != "" {
		t.Fatalf("ordinary row: RestartBlocked %q", in.RestartBlocked)
	}
	if _, err := m.Restart(o.ID, "web"); err != nil {
		t.Fatalf("ordinary Restart = %v", err)
	}
}

type countingLauncher struct{ n atomic.Int32 }

func (l *countingLauncher) Build(launcher.SpawnSpec) ([]string, []string, error) {
	l.n.Add(1)
	return []string{"sleep", "300"}, []string{}, nil
}

func TestAppOpenEndRunsOnceOnExitAndKill(t *testing.T) {
	t.Run("exit, then retention prune, then Kill", func(t *testing.T) {
		m, fb, path := appOpenManager(t, fakeLauncher{}, 100*time.Millisecond)
		c := &endCounter{m: m}
		s, err := m.SpawnAppOpen(appOpenSpec("proj", c.end))
		if err != nil {
			t.Fatal(err)
		}
		c.id.Store(s.ID)
		exitAppOpen(t, fb, s)
		waitEnds(t, c, 1)
		deadline := time.Now().Add(3 * time.Second)
		for {
			if _, ok := m.Get(s.ID); !ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the retention did not prune the ended session")
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = m.Kill(s.ID)
		time.Sleep(50 * time.Millisecond)
		if n := c.n.Load(); n != 1 {
			t.Fatalf("End ran %d times", n)
		}
		for deadline = time.Now().Add(3 * time.Second); len(readSidecarJSON(t, path)) != 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) { // the row goes first, its record a moment later
				t.Fatal("the pruned session's record is still there")
			}
		}
	})
	t.Run("exit ends it at once, not at the retention's end", func(t *testing.T) {
		m, fb, _ := appOpenManager(t, fakeLauncher{}, time.Hour)
		c := &endCounter{m: m}
		s, err := m.SpawnAppOpen(appOpenSpec("proj", c.end))
		if err != nil {
			t.Fatal(err)
		}
		c.id.Store(s.ID)
		exitAppOpen(t, fb, s)
		waitEnds(t, c, 1)
		if in, ok := m.Get(s.ID); !ok || !in.Info().Exited {
			t.Fatal("the ended row is not retained")
		}
	})
	t.Run("Kill of a live one", func(t *testing.T) {
		m, fb, _ := appOpenManager(t, fakeLauncher{}, time.Minute)
		c := &endCounter{m: m}
		s, err := m.SpawnAppOpen(appOpenSpec("proj", c.end))
		if err != nil {
			t.Fatal(err)
		}
		c.id.Store(s.ID)
		if err := m.KillAs(s.ID, "web"); err != nil {
			t.Fatal(err)
		}
		if n := c.n.Load(); n != 1 {
			t.Fatalf("End ran %d times when KillAs returned, want 1 (it waits for End)", n)
		}
		if !fb.wasKilled(s.ID) {
			t.Fatal("KillAs did not end the docker CLI")
		}
		time.Sleep(100 * time.Millisecond) // the retention goroutine's Done branch
		if n := c.n.Load(); n != 1 {
			t.Fatalf("End ran %d times", n)
		}
	})
	t.Run("every end path at once", func(t *testing.T) {
		for range 20 {
			m, fb, _ := appOpenManager(t, fakeLauncher{}, time.Millisecond)
			c := &endCounter{m: m, slow: 5 * time.Millisecond}
			s, err := m.SpawnAppOpen(appOpenSpec("proj", c.end))
			if err != nil {
				t.Fatal(err)
			}
			c.id.Store(s.ID)
			var wg sync.WaitGroup
			wg.Go(func() { // the agent ends (no t.Fatal off the test goroutine)
				fb.mu.Lock()
				fb.alive[s.ID] = false
				fb.mu.Unlock()
				fb.crashAttach(s.ID)
			})
			wg.Go(func() { _ = m.KillAs(s.ID, "web") })
			wg.Go(func() { _ = m.Kill(s.ID) })
			wg.Go(func() { m.EndAppOpens("culibox") })
			wg.Go(func() { m.pruneExited(s.ID, s) })
			wg.Wait()
			<-s.Done()
			time.Sleep(20 * time.Millisecond) // the retention goroutine
			if n := c.n.Load(); n != 1 {
				t.Fatalf("End ran %d times, want exactly 1", n)
			}
		}
	})
}

func TestEndAppOpensEndsOnlyOpenSessions(t *testing.T) {
	m, fb, _ := appOpenManager(t, fakeLauncher{}, time.Minute)
	var c1, c2 endCounter
	a, err := m.SpawnAppOpen(appOpenSpec("proj", c1.end))
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.SpawnAppOpen(appOpenSpec("other", c2.end))
	if err != nil {
		t.Fatal(err)
	}
	o, err := m.Spawn(launcher.SpawnSpec{Agent: "proj"})
	if err != nil {
		t.Fatal(err)
	}
	if n := m.EndAppOpens("culibox"); n != 2 {
		t.Fatalf("EndAppOpens = %d, want 2", n)
	}
	if c1.n.Load() != 1 || c2.n.Load() != 1 {
		t.Fatalf("End ran %d and %d times when EndAppOpens returned", c1.n.Load(), c2.n.Load())
	}
	for _, id := range []string{a.ID, b.ID} {
		if _, ok := m.Get(id); ok || !fb.wasKilled(id) {
			t.Fatalf("%s not ended", id)
		}
	}
	if _, ok := m.Get(o.ID); !ok || fb.wasKilled(o.ID) {
		t.Fatal("EndAppOpens touched an ordinary session")
	}
	if len(m.LiveAppOpens()) != 0 {
		t.Fatalf("LiveAppOpens = %v", m.LiveAppOpens())
	}
}

func TestAppOpenNoHandback(t *testing.T) {
	f := &fakeHandback{}
	m, fb, _ := appOpenManager(t, fakeLauncher{}, time.Minute)
	m.SetHandback(f)
	s, err := m.SpawnAppOpen(appOpenSpec("proj", func() {}))
	if err != nil {
		t.Fatal(err)
	}
	if handbackEligible(f, s) {
		t.Fatal("an Open session is eligible for the in-place exit scan")
	}
	exitAppOpen(t, fb, s)
	time.Sleep(100 * time.Millisecond) // the retention goroutine's handbackWork
	m.handbackWork(s)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != 0 || len(f.notScanned) != 0 || len(f.begun) != 0 {
		t.Fatalf("handback hooks were called: scans %v, not scanned %v, begun %v", f.calls, f.notScanned, f.begun)
	}
	// An ordinary boxed in-place session with the same fields but no
	// appOpen stays eligible (TestHandbackWorkInPlaceOnly scans one).
	if !handbackEligible(f, &Session{Runtime: config.RuntimeBox}) {
		t.Fatal("an ordinary boxed session is no longer eligible")
	}
}

func TestAppOpenLocateReadsNothing(t *testing.T) {
	m, _, _ := appOpenManager(t, fakeLauncher{}, time.Minute)
	home := t.TempDir()
	m.SetPaths(home, t.TempDir())
	s, err := m.SpawnAppOpen(appOpenSpec("proj", func() {}))
	if err != nil {
		t.Fatal(err)
	}
	if l := m.locate(s.ID); !reflect.DeepEqual(l, located{}) {
		t.Fatalf("locate = %+v, want nothing (the host's ~/.claude is not this session's)", l)
	}
	// The same fields with no appOpen locate the host ~/.claude: the guard,
	// not the fields, is what keeps the kind away from it.
	m.mu.Lock()
	m.sessions["proj-99"] = &Session{ID: "proj-99", Bin: s.Bin, Runtime: config.RuntimeBox, Created: time.Now(), done: make(chan struct{})}
	m.mu.Unlock()
	if l := m.locate("proj-99"); !l.claude || l.claudeDir != filepath.Join(home, ".claude") {
		t.Fatalf("ordinary locate = %+v", l)
	}
	m.mu.Lock()
	delete(m.sessions, "proj-99")
	m.mu.Unlock()
}

func TestAppOpenEgressAllowlist(t *testing.T) {
	m, _, _ := appOpenManager(t, fakeLauncher{}, time.Minute)
	s, err := m.SpawnAppOpen(appOpenSpec("proj", func() {}))
	if err != nil {
		t.Fatal(err)
	}
	o, err := m.Spawn(launcher.SpawnSpec{Agent: "proj"})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Info().Egress; got != "allowlist" {
		t.Fatalf("Info().Egress = %q, want allowlist", got)
	}
	byID := infoByID(m)
	if byID[s.ID].Egress != "allowlist" {
		t.Fatalf("listed Egress = %q", byID[s.ID].Egress)
	}
	// An ordinary session without egress control still says so.
	if byID[o.ID].Egress != "" {
		t.Fatalf("ordinary Egress = %q, want \"\"", byID[o.ID].Egress)
	}
}

func appOpenMeta(created time.Time) sessionMeta {
	rec := appOpenSpec("proj", nil).Record
	return sessionMeta{Agent: "proj", Name: "cost-report", Created: created, Runtime: config.RuntimeBox, AppOpen: &rec}
}

func TestReconcileEndsLiveAppOpen(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("proj-2")
	fb.seedLive("proj-7")
	now := time.Now()
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"proj-2": {Agent: "proj", Cwd: t.TempDir(), Created: now},
		"proj-7": appOpenMeta(now),
	})
	m := newReconcileManager(t, fb, path)
	boxes := &fakeBoxes{}
	m.SetBoxes(boxes)
	t.Cleanup(func() {
		for _, in := range m.List() {
			_ = m.Kill(in.ID)
		}
	})
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if !fb.wasKilled("proj-7") {
		t.Fatal("the live Open session was not ended")
	}
	if _, ok := m.Get("proj-7"); ok {
		t.Fatal("the Open session came back")
	}
	if _, ok := readSidecarJSON(t, path)["proj-7"]; ok {
		t.Fatal("the Open session's record was kept")
	}
	if fb.wasKilled("proj-2") {
		t.Fatal("the ordinary live session was ended")
	}
	if s, ok := m.Get("proj-2"); !ok || s.Info().Exited {
		t.Fatal("the ordinary live session was not reattached")
	}
	if len(m.LiveAppOpens()) != 0 {
		t.Fatalf("LiveAppOpens after Reconcile = %v", m.LiveAppOpens())
	}
	// Counters are still seeded from the ended id: never reissued.
	s, err := m.SpawnAppOpen(appOpenSpec("proj", func() {}))
	if err != nil || s.ID != "proj-8" {
		t.Fatalf("next id = %v, %v; want proj-8", s, err)
	}
}

func TestReconcileDropsDeadAppOpenNoStoppedRow(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLingering("proj-4") // listed by abduco, agent gone
	now := time.Now()
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"proj-3": appOpenMeta(now),
		"proj-4": appOpenMeta(now),
		"proj-1": {Agent: "proj", Cwd: t.TempDir(), Created: now},
	})
	m := newReconcileManager(t, fb, path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	byID := infoByID(m)
	for _, id := range []string{"proj-3", "proj-4"} {
		if _, ok := byID[id]; ok {
			t.Fatalf("%s came back as a row: %+v", id, byID[id])
		}
		if _, ok := readSidecarJSON(t, path)[id]; ok {
			t.Fatalf("%s's record was kept", id)
		}
	}
	// The ordinary dead record is unchanged: a stopped row.
	if in, ok := byID["proj-1"]; !ok || !in.Stopped {
		t.Fatalf("ordinary record = %+v (listed %v), want a stopped row", in, ok)
	}
	// The lingering id is still seeded.
	s, err := m.SpawnAppOpen(appOpenSpec("proj", func() {}))
	if err != nil || s.ID != "proj-5" {
		t.Fatalf("next id = %v, %v; want proj-5", s, err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
}

func TestReopenAllSkipsAppOpen(t *testing.T) {
	l := newReopenLauncher()
	now := time.Now()
	m := reopenManager(t, l, map[string]sessionMeta{
		"proj-1": appOpenMeta(now.Add(-time.Hour)),
		"proj-2": {Agent: "proj", Cwd: t.TempDir(), Created: now},
	})
	n, err := m.ReopenStopped("")
	if err != nil || n != 1 {
		t.Fatalf("ReopenStopped = %d, %v; want only the ordinary row", n, err)
	}
	waitReopenDone(t, m)
	if b := l.builds(); len(b) != 1 {
		t.Fatalf("builds = %v", b)
	}
	// One row, the reopened ordinary one (this rig keeps no id file, so it
	// may take the free id proj-1): no Open session is listed.
	if rows := m.List(); len(rows) != 1 || len(m.LiveAppOpens()) != 0 {
		t.Fatalf("rows = %+v, LiveAppOpens = %v", rows, m.LiveAppOpens())
	}
}

func TestAppOpenDetachEnds(t *testing.T) {
	m, fb, _ := appOpenManager(t, fakeLauncher{}, time.Minute)
	c := &endCounter{m: m}
	s, err := m.SpawnAppOpen(appOpenSpec("proj", c.end))
	if err != nil {
		t.Fatal(err)
	}
	c.id.Store(s.ID)
	o, err := m.Spawn(launcher.SpawnSpec{Agent: "proj"})
	if err != nil {
		t.Fatal(err)
	}
	fb.crashAttach(s.ID) // the attach pipe is lost, the docker CLI lives on
	fb.crashAttach(o.ID)
	waitEnds(t, c, 1)
	if !fb.wasKilled(s.ID) {
		t.Fatal("a detached Open session was not ended")
	}
	if _, ok := m.Get(s.ID); ok {
		t.Fatal("a detached Open session is still listed")
	}
	// An ordinary detached session stays for the next restart.
	waitStatus(t, o, statusDetached, 2*time.Second)
	time.Sleep(50 * time.Millisecond)
	if _, ok := m.Get(o.ID); !ok || fb.wasKilled(o.ID) {
		t.Fatal("an ordinary detached session was ended")
	}
}

// tripwire stands in for every layer SpawnAppOpen must not reach. A call is
// recorded; an interface method not written out panics on the nil embed
// (tripBroker, tripClone, tripBundles), which the caller turns into a failure.
type tripwire struct {
	mu    sync.Mutex
	calls []string
}

// SetBaseNotify is SetBroker's own registration at boot, not a spawn's call.
func (tripBroker) SetBaseNotify(func(string, string, awsprobe.Result)) {}

type (
	tripBroker  struct{ BrokerHooks }
	tripClone   struct{ CloneHooks }
	tripBundles struct{ Bundles }
)

func (w *tripwire) note(f string, a ...any) {
	w.mu.Lock()
	w.calls = append(w.calls, fmt.Sprintf(f, a...))
	w.mu.Unlock()
}

func (w *tripwire) got() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

// launcher
func (w *tripwire) Build(launcher.SpawnSpec) ([]string, []string, error) {
	w.note("launcher.Build")
	return []string{"sleep", "300"}, nil, nil
}
func (w *tripwire) BuildNamed(launcher.SpawnSpec) ([]string, []string, launcher.SpawnEnvNames, error) {
	w.note("launcher.BuildNamed")
	return []string{"sleep", "300"}, nil, launcher.SpawnEnvNames{}, nil
}
func (w *tripwire) BinFor(launcher.SpawnSpec) (string, error) {
	w.note("launcher.BinFor")
	return "", nil
}
func (w *tripwire) RuntimeFor(launcher.SpawnSpec) (string, error) {
	w.note("launcher.RuntimeFor")
	return config.RuntimeBox, nil
}
func (w *tripwire) SpawnRefusal() error { w.note("launcher.SpawnRefusal"); return nil }

// Boxes
type tripBoxes struct{ w *tripwire }

func (b tripBoxes) Prepare(context.Context) error { b.w.note("Boxes.Prepare"); return nil }
func (b tripBoxes) BoxName(string, box.BoxKey) (string, error) {
	b.w.note("Boxes.BoxName")
	return "", nil
}
func (b tripBoxes) Wrap(context.Context, string, string, box.BoxKey, []string, []string, []box.Mount) ([]string, []string, string, error) {
	b.w.note("Boxes.Wrap")
	return nil, nil, "", errors.New("no")
}
func (b tripBoxes) AdoptBox(string)   { b.w.note("Boxes.AdoptBox") }
func (b tripBoxes) ReleaseBox(string) { b.w.note("Boxes.ReleaseBox") }
func (b tripBoxes) KillSession(_ context.Context, name, _ string) error {
	b.w.note("Boxes.KillSession(%q)", name)
	return nil
}
func (b tripBoxes) EndSession(_ context.Context, name, _ string) (bool, error) {
	b.w.note("Boxes.EndSession(%q)", name)
	return true, nil
}
func (b tripBoxes) Runtime() string { b.w.note("Boxes.Runtime"); return "runc" }

// Egress
type tripEgress struct{ w *tripwire }

func (e tripEgress) SpawnEnv(context.Context, string, string) ([]string, error) {
	e.w.note("egress.SpawnEnv")
	return nil, nil
}
func (e tripEgress) StripEnv() []string { e.w.note("egress.StripEnv"); return nil }
func (e tripEgress) Forget(string)      { e.w.note("egress.Forget") }

// Library
type tripLibrary struct{ w *tripwire }

func (l tripLibrary) Resolve([]config.LibraryPick, config.Bindings, string, bool, string, map[string]library.MCPTool) library.SessionSet {
	l.w.note("library.Resolve")
	return library.SessionSet{}
}
func (l tripLibrary) Sessions() library.Sessions {
	l.w.note("library.Sessions")
	return library.Sessions{}
}
func (l tripLibrary) HostSessions() library.HostSessions {
	l.w.note("library.HostSessions")
	return library.HostSessions{}
}

// Desk
type tripDesk struct{ w *tripwire }

func (d tripDesk) Path() string        { d.w.note("desk.Path"); return "" }
func (d tripDesk) ProfileName() string { d.w.note("desk.ProfileName"); return "" }
func (d tripDesk) Recorded() bool      { d.w.note("desk.Recorded"); return false }
func (d tripDesk) Prepare() (desk.Prepared, error) {
	d.w.note("desk.Prepare")
	return desk.Prepared{}, nil
}

var (
	_ BrokerHooks  = tripBroker{}
	_ CloneHooks   = tripClone{}
	_ Bundles      = tripBundles{}
	_ Boxes        = tripBoxes{}
	_ EgressHooks  = tripEgress{}
	_ LibraryHooks = tripLibrary{}
	_ DeskPrep     = tripDesk{}
)

func TestSpawnAppOpenNeverCallsBuildOrBoxes(t *testing.T) {
	w := &tripwire{}
	m, _, _ := appOpenManager(t, w, time.Minute)
	m.SetBoxes(tripBoxes{w})
	m.SetEgress(tripEgress{w})
	m.SetBroker(tripBroker{})
	m.SetClone(tripClone{})
	m.SetBundles(tripBundles{})
	m.SetLibrary(tripLibrary{w})
	m.SetDesk(tripDesk{w})
	m.SetHandback(&fakeHandback{})
	calls := func(step string, f func()) {
		t.Helper()
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("%s reached a layer it must not: %v (calls %v)", step, r, w.got())
			}
		}()
		f()
	}
	var s *Session
	calls("SpawnAppOpen", func() {
		var err error
		s, err = m.SpawnAppOpen(appOpenSpec("proj", func() {}))
		if err != nil {
			t.Fatal(err)
		}
	})
	if got := w.got(); len(got) != 0 {
		t.Fatalf("SpawnAppOpen called %v", got)
	}
	_ = s.Info()
	_ = m.List()
	calls("KillAs", func() {
		if err := m.KillAs(s.ID, "web"); err != nil {
			t.Fatal(err)
		}
	})
	time.Sleep(50 * time.Millisecond) // the retention goroutine's Done branch
	// The one call an end makes is KillSession on no box, which returns nil
	// (box.go KillSession on "", design §1.4).
	if got := w.got(); !slices.Equal(got, []string{`Boxes.KillSession("")`}) {
		t.Fatalf("ending called %v", got)
	}
}

func TestAppOpenInfoMarksTheKind(t *testing.T) {
	m, _, _ := appOpenManager(t, fakeLauncher{}, time.Minute)
	s, err := m.SpawnAppOpen(appOpenSpec("proj", func() {}))
	if err != nil {
		t.Fatal(err)
	}
	o, err := m.Spawn(launcher.SpawnSpec{Agent: "proj"})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Info().AppOpen || o.Info().AppOpen {
		t.Fatalf("Info().AppOpen: open %v, ordinary %v", s.Info().AppOpen, o.Info().AppOpen)
	}
	byID := infoByID(m)
	if !byID[s.ID].AppOpen || byID[o.ID].AppOpen {
		t.Fatalf("listed AppOpen: open %v, ordinary %v", byID[s.ID].AppOpen, byID[o.ID].AppOpen)
	}
}

// The page groups rows by workspace_root, so an Open session carries its project's
// folder for display only (G5 review, Important 1). Cwd stays empty: the boxed-workspace
// registry reads Cwd, so nothing is seeded, and the sidecar holds no root (the record is
// dropped at boot).
func TestSpawnAppOpenDisplaysItsProjectsWorkspaceRoot(t *testing.T) {
	m, _, path := appOpenManager(t, fakeLauncher{}, time.Minute)
	spec := appOpenSpec("proj", func() {})
	spec.WorkspaceRoot = "/home/u/work/proj"
	s, err := m.SpawnAppOpen(spec)
	if err != nil {
		t.Fatal(err)
	}
	var in Info
	for _, i := range m.List() {
		if i.ID == s.ID {
			in = i
		}
	}
	if in.WorkspaceRoot != "/home/u/work/proj" || s.Info().WorkspaceRoot != "/home/u/work/proj" {
		t.Errorf("workspace_root = %q, want the project's folder", in.WorkspaceRoot)
	}
	if in.Cwd != "" {
		t.Errorf("cwd = %q, want none", in.Cwd)
	}
	if got := m.BoxedCwds(); len(got) != 0 {
		t.Errorf("BoxedCwds = %v: the boxed-workspace registry would be seeded", got)
	}
	rec := readSidecarJSON(t, path)[s.ID]
	if _, has := rec["workspace_root"]; has {
		t.Errorf("sidecar record holds workspace_root: %v", rec)
	}
	// Without one (a project with no repo) it is empty, as an ordinary session's is.
	s2, err := m.SpawnAppOpen(appOpenSpec("proj", func() {}))
	if err != nil || s2.Info().WorkspaceRoot != "" {
		t.Errorf("no root given: %v, %q", err, s2.Info().WorkspaceRoot)
	}
}

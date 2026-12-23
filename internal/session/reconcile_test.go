package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/launcher"
)

func writeSidecar(t *testing.T, dir string, m map[string]sessionMeta) string {
	t.Helper()
	path := filepath.Join(dir, "sessions.json")
	b, _ := json.Marshal(m)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newReconcileManager(t *testing.T, fb *fakeBackend, sidecarPath string) *Manager {
	t.Helper()
	m := NewManager(fakeLauncher{}, fb, 1<<16, time.Minute)
	m.SetRepliesEnabled(true) // restore tests assume the feature is on; the off switch has its own tests
	if err := m.SetSidecarPath(sidecarPath); err != nil {
		t.Fatal(err)
	}
	return m
}

// regLauncher only knows agents that have been "registered" — mirroring how
// runtime profiles reach the launcher only after startup, AFTER Reconcile.
type regLauncher struct{ known map[string]string }

func (l *regLauncher) Build(launcher.SpawnSpec) ([]string, []string, error) {
	return []string{"x"}, []string{}, nil
}
func (l *regLauncher) BinFor(s launcher.SpawnSpec) (string, error) {
	if b, ok := l.known[s.Agent]; ok {
		return b, nil
	}
	return "", fmt.Errorf("unknown agent %q", s.Agent)
}

// TestResolveBinsAfterProfilesRegistered: a profile-based session reconciled
// before its profile is registered reattaches with an empty Bin; ResolveBins,
// called once the profile is known, backfills it so usage works after a restart.
func TestResolveBinsAfterProfilesRegistered(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("proj-1")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"proj-1": {Agent: "proj", Cwd: "/w", Created: time.Now()},
	})
	lnch := &regLauncher{known: map[string]string{}} // "proj" not registered yet
	m := NewManager(lnch, fb, 1<<16, time.Minute)
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("proj-1") })
	s, ok := m.Get("proj-1")
	if !ok {
		t.Fatal("not reattached")
	}
	if s.Bin != "" {
		t.Fatalf("Bin=%q, want empty before the profile is registered", s.Bin)
	}
	lnch.known["proj"] = "claude" // profiles now loaded into the launcher
	m.ResolveBins()
	if s.Bin != "claude" {
		t.Fatalf("Bin=%q after ResolveBins, want claude", s.Bin)
	}
}

// TestReconcileResolvesBin: a session whose record is from before the program was
// stored gets it from its project, so claude-only features like usage keep
// working after a daemon restart. tieredLauncher.BinFor returns "claude".
func TestReconcileResolvesBin(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("claude-2")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-2": {Agent: "claude", Cwd: "/work/proj", Created: time.Now()},
	})
	m := NewManager(tieredLauncher{}, fb, 1<<16, time.Minute)
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-2") })
	s, ok := m.Get("claude-2")
	if !ok {
		t.Fatal("survivor not re-attached")
	}
	if s.Bin != "claude" {
		t.Fatalf("Bin=%q, want claude (reconcile must re-resolve it)", s.Bin)
	}
}

// TestRestartKeepsTheProgramOfTheStart: the record says which program a session
// was started with. A project edited while its session runs must not change what
// that session is after a CuliBox restart: a shell that then said it has an
// agent prompt would take a pasted prompt and run it as commands.
func TestRestartKeepsTheProgramOfTheStart(t *testing.T) {
	const (
		shell  = "bash"
		claude = "/usr/local/bin/claude"
	)
	for _, tc := range []struct {
		name, started, now string
		alive              bool
	}{
		{"a shell whose project is now an agent", shell, claude, true},
		{"an agent whose project is now a shell", claude, shell, true},
		{"a stopped shell whose project is now an agent", shell, claude, false},
		{"a stopped agent whose project is now a shell", claude, shell, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &ctlLauncher{argv: []string{"x"}, bin: tc.started}
			fb := newFakeBackend()
			path := filepath.Join(t.TempDir(), "sessions.json")
			open := func() *Manager {
				m := NewManager(l, fb, 1<<16, time.Minute)
				if err := m.SetSidecarPath(path); err != nil {
					t.Fatal(err)
				}
				return m
			}
			s, err := open().Spawn(launcher.SpawnSpec{Agent: "api", Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			if tc.alive {
				fb.seedLive(s.ID)
			}
			l.bin = tc.now // the project is edited, then CuliBox restarts
			m := open()
			t.Cleanup(func() { _ = m.Kill(s.ID) })
			if err := m.Reconcile(); err != nil {
				t.Fatal(err)
			}
			m.ResolveBins()
			for _, in := range m.List() {
				if in.ID != s.ID {
					continue
				}
				if wantShell := tc.started == shell; in.ShellPrompt != wantShell || in.AgentPrompt != !wantShell || in.Claude != !wantShell {
					t.Fatalf("started with %s: ShellPrompt=%v AgentPrompt=%v Claude=%v", tc.started, in.ShellPrompt, in.AgentPrompt, in.Claude)
				}
				return
			}
			t.Fatal("the session is not listed after the restart")
		})
	}
}

// TestReconcileReattachesLiveSurvivor: a live socket + matching sidecar entry is
// re-attached, listed live, and keeps its original created time and cwd.
func TestReconcileReattachesLiveSurvivor(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("claude-2")
	created := time.Now().Add(-time.Hour).Round(time.Second)
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-2": {Agent: "claude", Cwd: "/work/proj", Created: created},
	})
	m := newReconcileManager(t, fb, path)

	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-2") })

	s, ok := m.Get("claude-2")
	if !ok {
		t.Fatal("survivor not re-attached")
	}
	info := s.Info()
	if info.Status != statusLive {
		t.Fatalf("status=%q, want live", info.Status)
	}
	if info.Agent != "claude" || info.Cwd != "/work/proj" {
		t.Fatalf("metadata lost: %+v", info)
	}
	if !info.Created.Equal(created) {
		t.Fatalf("created=%v, want %v (should survive restart)", info.Created, created)
	}
}

// TestReconcileRestoresReplyable: an operator's opt-in must survive a daemon
// restart, not just a decode-into-a-bare-struct check. A sidecar entry written
// with Replyable: true must come back true after Reconcile re-attaches it —
// the actual cross-restart path the task exists to deliver, not merely the
// zero-value default the other Replyable tests pin.
func TestReconcileRestoresReplyable(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("claude-2")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-2": {Agent: "claude", Cwd: "/work/proj", Created: time.Now(), Replyable: true},
	})
	m := newReconcileManager(t, fb, path)

	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-2") })

	s, ok := m.Get("claude-2")
	if !ok {
		t.Fatal("survivor not re-attached")
	}
	if !s.Info().Replyable {
		t.Fatal("Replyable=false after Reconcile, want true: the sidecar said true and must be restored, not silently reverted")
	}
}

// TestReconcileKeepsDeadEntryAsStopped: a sidecar entry with no live socket (the
// agent died while CuliBox was down, e.g. a reboot) comes back as a stopped,
// exited row; its record stays, stamped with stopped_at, and it is not
// re-attached.
func TestReconcileKeepsDeadEntryAsStopped(t *testing.T) {
	fb := newFakeBackend() // no live sessions
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: "/work/p", Created: time.Now().Add(-time.Hour)},
	})
	m := newReconcileManager(t, fb, path)
	before := time.Now()
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	in := stoppedInfo(t, m, "claude-1")
	if !in.Exited || in.Status != "exited" || !in.Stopped {
		t.Fatalf("info = exited:%v status:%q stopped:%v, want exited/exited/stopped", in.Exited, in.Status, in.Stopped)
	}
	if in.StoppedAt == nil || in.StoppedAt.Before(before.Add(-time.Second)) {
		t.Fatalf("StoppedAt = %v, want the daemon start time", in.StoppedAt)
	}
	if in.Activity != "done" {
		t.Fatalf("activity = %q, want done: a restored session never reads crashed", in.Activity)
	}
	if len(fb.attachedIDs()) != 0 {
		t.Fatalf("attached %v: a dead record must not be re-attached", fb.attachedIDs())
	}
	sc, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	md, ok := sc.all()["claude-1"]
	if !ok {
		t.Fatal("the stopped record must stay in the sidecar")
	}
	if md.StoppedAt == nil || !md.StoppedAt.Equal(*in.StoppedAt) {
		t.Fatalf("record StoppedAt = %v, want %v", md.StoppedAt, in.StoppedAt)
	}
}

// TestReconcileRestoresEndedEntryAsEnded: a record with ended_at comes back as an
// ended row, not a stopped one.
func TestReconcileRestoresEndedEntryAsEnded(t *testing.T) {
	fb := newFakeBackend()
	ended := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"bash-1": {Agent: "bash", Created: ended.Add(-time.Hour), EndedAt: &ended},
	})
	m := newReconcileManager(t, fb, path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	in := stoppedInfo(t, m, "bash-1")
	if !in.Exited || in.Stopped || in.StoppedAt != nil {
		t.Fatalf("info = exited:%v stopped:%v stoppedAt:%v, want an ended row", in.Exited, in.Stopped, in.StoppedAt)
	}
	sc, _ := openSidecar(path)
	if md := sc.all()["bash-1"]; md.StoppedAt != nil || md.EndedAt == nil {
		t.Fatalf("record = %+v: an ended record must not gain stopped_at", md)
	}
}

// TestReconcileOldRecordBecomesStopped: a record written before ended_at and
// stopped_at existed (raw JSON, neither key) is stopped.
func TestReconcileOldRecordBecomesStopped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	raw := `{"claude-3":{"agent":"claude","cwd":"/work/old","created":"2026-11-01T10:00:00Z"}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	m := newReconcileManager(t, newFakeBackend(), path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if in := stoppedInfo(t, m, "claude-3"); !in.Stopped || in.StoppedAt == nil {
		t.Fatalf("info = %+v, want stopped with a time", in)
	}
}

// TestReconcileTwiceKeepsStoppedAt: stopped_at is the first time the record was
// found stopped; a later start does not move it.
func TestReconcileTwiceKeepsStoppedAt(t *testing.T) {
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Created: time.Now()},
	})
	m1 := newReconcileManager(t, newFakeBackend(), path)
	if err := m1.Reconcile(); err != nil {
		t.Fatal(err)
	}
	first := stoppedInfo(t, m1, "claude-1").StoppedAt
	time.Sleep(20 * time.Millisecond)
	m2 := newReconcileManager(t, newFakeBackend(), path)
	if err := m2.Reconcile(); err != nil {
		t.Fatal(err)
	}
	second := stoppedInfo(t, m2, "claude-1").StoppedAt
	if first == nil || second == nil || !first.Equal(*second) {
		t.Fatalf("StoppedAt moved: %v then %v", first, second)
	}
}

// TestReconcileCleansLingeringDead guards S1: abduco keeps a socket after the
// agent exits, so a session that died during downtime is still listed. Reconcile
// must NOT resurrect it as live — it detects the dead inner and tears the socket
// down; the record comes back as a stopped row, with no attach PTY.
func TestReconcileCleansLingeringDead(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLingering("bash-1") // listed, but InnerAlive == false
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"bash-1": {Agent: "bash", Created: time.Now()},
	})
	m := newReconcileManager(t, fb, path)

	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if !fb.wasKilled("bash-1") {
		t.Fatal("lingering-dead socket not torn down (backend.Kill not called)")
	}
	if in := stoppedInfo(t, m, "bash-1"); !in.Exited || !in.Stopped {
		t.Fatalf("lingering-dead session = %+v, want a stopped exited row", in)
	}
	if len(fb.attachedIDs()) != 0 {
		t.Fatal("lingering-dead session must not be re-attached")
	}
	sc, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sc.all()["bash-1"]; !ok {
		t.Fatal("the stopped session's record was dropped")
	}
}

// TestReconcileAdoptsOrphan: a live socket with no sidecar entry is adopted with
// the agent name parsed from the id.
func TestReconcileAdoptsOrphan(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("claude-code-5") // agent name contains a dash
	path := filepath.Join(t.TempDir(), "sessions.json")
	m := newReconcileManager(t, fb, path)

	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-code-5") })

	s, ok := m.Get("claude-code-5")
	if !ok {
		t.Fatal("orphan not adopted")
	}
	if s.Info().Agent != "claude-code" {
		t.Fatalf("agent=%q, want claude-code (parsed from id)", s.Info().Agent)
	}
	if !s.createdGuessed {
		t.Fatal("an orphan's start time is the adoption time: createdGuessed must be set (#346)")
	}
}

// TestReconcileInitsCounter: after recovering claude-3, the next spawn is
// claude-4 (no id collision).
func TestReconcileInitsCounter(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("claude-3")
	path := filepath.Join(t.TempDir(), "sessions.json")
	m := newReconcileManager(t, fb, path)

	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-3") })

	s, err := m.Spawn(launcher.SpawnSpec{Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	if s.ID != "claude-4" {
		t.Fatalf("next id=%q, want claude-4 (counter must skip recovered ids)", s.ID)
	}
}

func TestParseID(t *testing.T) {
	cases := []struct {
		id    string
		agent string
		n     int
		ok    bool
	}{
		{"bash-1", "bash", 1, true},
		{"claude-code-3", "claude-code", 3, true},
		{"claude-42", "claude", 42, true},
		{"noNumber-x", "", 0, false},
		{"trailing-", "", 0, false},
		{"-1", "", 0, false},
		{"nodigits", "", 0, false},
		{"zero-0", "", 0, false},
	}
	for _, c := range cases {
		agent, n, ok := parseID(c.id)
		if agent != c.agent || n != c.n || ok != c.ok {
			t.Errorf("parseID(%q) = (%q,%d,%v), want (%q,%d,%v)", c.id, agent, n, ok, c.agent, c.n, c.ok)
		}
	}
}

// ResolveBins backfills Bin after profiles load; the activity gate must follow,
// or every reconciled profile session would read "idle" forever.
func TestResolveBinsMarksAgentKind(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("my-project-1")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"my-project-1": {Agent: "my-project", Cwd: "/work", Created: time.Now()},
	})
	l := &regLauncher{known: map[string]string{}}
	m := NewManager(l, fb, 1<<16, time.Minute)
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("my-project-1") })
	s, ok := m.Get("my-project-1")
	if !ok {
		t.Fatal("survivor not re-attached")
	}
	s.mu.Lock()
	s.lastActivityAt = time.Now().Add(-time.Minute)
	s.mu.Unlock()
	if got := s.Info().Activity; got != "idle" {
		t.Fatalf("before ResolveBins: %q, want idle (bin unknown, so not an agent)", got)
	}
	l.known["my-project"] = "/usr/local/bin/claude"
	m.ResolveBins()
	if got := s.Info().Activity; got != "waiting" {
		t.Fatalf("after ResolveBins: %q, want waiting (claude, pre-feature sidecar => submitted)", got)
	}
}

// With the kill-switch off a restored session is not replyable in memory, but
// the sidecar keeps the operator's opt-in: restore must not rewrite it, so
// turning replies back on restores what they chose.
func TestReconcileDropsReplyableWhenRepliesDisabled(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("claude-2")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-2": {Agent: "claude", Cwd: "/work/proj", Created: time.Now(), Replyable: true},
	})
	m := newReconcileManager(t, fb, path)
	m.SetRepliesEnabled(false)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-2") })
	s, ok := m.Get("claude-2")
	if !ok {
		t.Fatal("survivor not re-attached")
	}
	if s.Info().Replyable {
		t.Error("Replyable=true after Reconcile with the kill-switch off")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"replyable":true`) {
		t.Errorf("sidecar lost the persisted opt-in: %s", b)
	}
}

// A blocked ask restored with Replyable: true ships AskFull only while replies
// are on. The on case is the control that keeps the off assertion from passing
// vacuously on a fixture that never produced a blocked ask.
func TestListOmitsAskFullWhenRepliesDisabled(t *testing.T) {
	for _, c := range []struct {
		name string
		on   bool
		want string
	}{{"on", true, "Bash(touch /tmp/a)"}, {"off", false, ""}} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			writeTxLines(t, home, locCwd, "aaaa-1", time.Now(), txUser("go"), txRec("assistant", txBash("touch /tmp/a")))
			writeReg(t, home, 101, regJSON(101, "aaaa-1", "5000", "waiting"))
			fb := newFakeBackend()
			fb.seedLive("claude-2")
			path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
				"claude-2": {Agent: "claude", Cwd: locCwd, Created: time.Now().Add(-time.Hour), Replyable: true},
			})
			m := NewManager(&ctlLauncher{argv: []string{"x"}, bin: "/usr/bin/claude"},
				pidBackend{fb, map[string]int{"claude-2": 101}}, 1<<16, time.Minute)
			m.procStart = func(pid int) (string, bool) { return "5000", pid == 101 }
			m.SetPaths(home, "")
			m.SetRepliesEnabled(c.on)
			if err := m.SetSidecarPath(path); err != nil {
				t.Fatal(err)
			}
			if err := m.Reconcile(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Kill("claude-2") })
			l := m.List()
			if len(l) != 1 || l[0].Need != "ask" {
				t.Fatalf("fixture drifted, want one blocked ask session: %+v", l)
			}
			if l[0].AskFull != c.want {
				t.Errorf("AskFull=%q want %q", l[0].AskFull, c.want)
			}
		})
	}
}

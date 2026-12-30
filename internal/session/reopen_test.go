package session

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/launcher"
)

// reopenLauncher builds a sleeping agent like fakeLauncher and records each
// Build by cwd. failAgent refuses that profile; gate, when set, holds every
// Build until it is closed.
type reopenLauncher struct {
	mu        *sync.Mutex
	built     *[]string // cwds, in Build order
	inFlight  *int
	maxFlight *int
	failAgent *string // read under mu; point it at "" to stop failing
	gate      chan struct{}
	each      *time.Duration // read under mu; how long one Build takes
}

func (l reopenLauncher) slow(d time.Duration) {
	l.mu.Lock()
	*l.each = d
	l.mu.Unlock()
}

func newReopenLauncher() reopenLauncher {
	return reopenLauncher{mu: &sync.Mutex{}, built: new([]string), inFlight: new(int), maxFlight: new(int), failAgent: new(string), each: new(time.Duration)}
}

func (l reopenLauncher) Build(spec launcher.SpawnSpec) ([]string, []string, error) {
	l.mu.Lock()
	*l.built = append(*l.built, spec.Cwd)
	*l.inFlight++
	if *l.inFlight > *l.maxFlight {
		*l.maxFlight = *l.inFlight
	}
	each := *l.each
	l.mu.Unlock()
	defer func() { l.mu.Lock(); *l.inFlight--; l.mu.Unlock() }()
	time.Sleep(each)
	if l.gate != nil {
		<-l.gate
	}
	l.mu.Lock()
	fail := *l.failAgent
	l.mu.Unlock()
	if fail != "" && spec.Agent == fail {
		return nil, nil, errors.New("profile is gone")
	}
	return []string{"sleep", "300"}, []string{}, nil
}

func (l reopenLauncher) failing(agent string) {
	l.mu.Lock()
	*l.failAgent = agent
	l.mu.Unlock()
}

func (l reopenLauncher) builds() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), *l.built...)
}

func (l reopenLauncher) peakInFlight() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return *l.maxFlight
}

// reopenManager is a manager restored from metas (all stopped unless a record
// carries EndedAt); its sessions are killed at cleanup.
func reopenManager(t *testing.T, l launcher.Builder, metas map[string]sessionMeta) *Manager {
	t.Helper()
	path := writeSidecar(t, t.TempDir(), metas)
	m := NewManager(l, newFakeBackend(), 1<<16, time.Minute)
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, in := range m.List() {
			_ = m.Kill(in.ID)
		}
	})
	return m
}

// waitReopenDone polls until the run has finished.
func waitReopenDone(t *testing.T, m *Manager) ReopenStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := m.ReopenState(); !st.Running {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("reopen still running after 5s: %+v", m.ReopenState())
	return ReopenStatus{}
}

func threeStopped(t *testing.T) (map[string]sessionMeta, time.Time) {
	t.Helper()
	t1 := time.Now().Add(-3 * time.Hour)
	return map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: t1},
		"claude-2": {Agent: "claude", Cwd: t.TempDir(), Created: t1.Add(time.Hour)},
		"claude-3": {Agent: "claude", Cwd: t.TempDir(), Created: t1.Add(2 * time.Hour)},
		"bash-1":   {Agent: "bash", Cwd: t.TempDir(), Created: t1.Add(3 * time.Hour), ParentID: "claude-1"},
	}, t1
}

func TestReopenStoppedReopensAllInOrder(t *testing.T) {
	metas, _ := threeStopped(t)
	l := newReopenLauncher()
	m := reopenManager(t, l, metas)
	n, err := m.ReopenStopped("")
	if err != nil || n != 3 {
		t.Fatalf("ReopenStopped = %d, %v, want 3, nil", n, err)
	}
	if st := waitReopenDone(t, m); st != (ReopenStatus{Running: false, Total: 4, Reopened: 4, Failed: 0}) {
		t.Fatalf("state = %+v", st)
	}
	// The first (oldest) runs alone, so it is the first Build; the shell comes
	// back through its parent's carry.
	built := l.builds()
	if len(built) != 4 {
		t.Fatalf("builds = %v, want 4 (three sessions and the shell)", built)
	}
	if built[0] != metas["claude-1"].Cwd {
		t.Fatalf("first build = %q, want the oldest session's cwd %q", built[0], metas["claude-1"].Cwd)
	}
	live := 0
	var firstNew string
	for _, in := range m.List() {
		if in.Stopped || in.Exited || in.Reopening || in.ReopenErr != nil {
			t.Errorf("%s still not reopened: %+v", in.ID, in)
		}
		live++
		if in.Agent == "claude" && in.Cwd == metas["claude-1"].Cwd {
			firstNew = in.ID
		}
	}
	if live != 4 {
		t.Fatalf("%d sessions listed, want 4", live)
	}
	var shell Info
	for _, in := range m.List() {
		if in.Agent == "bash" {
			shell = in
		}
	}
	if firstNew == "" || shell.ParentID != firstNew {
		t.Fatalf("shell ParentID = %q, want the first session's new id %q", shell.ParentID, firstNew)
	}
}

func TestReopenStoppedRunsFirstAloneThenAtMostTwo(t *testing.T) {
	t1 := time.Now().Add(-10 * time.Hour)
	metas := map[string]sessionMeta{}
	for i, id := range []string{"claude-1", "claude-2", "claude-3", "claude-4", "claude-5", "claude-6"} {
		metas[id] = sessionMeta{Agent: "claude", Cwd: t.TempDir(), Created: t1.Add(time.Duration(i) * time.Hour)}
	}
	l := newReopenLauncher()
	l.gate = make(chan struct{})
	m := reopenManager(t, l, metas)
	if _, err := m.ReopenStopped(""); err != nil {
		t.Fatal(err)
	}
	// Only the first is in flight until it finishes.
	time.Sleep(150 * time.Millisecond)
	if got := l.builds(); len(got) != 1 {
		t.Fatalf("builds while the first is held = %d, want 1 (it runs alone)", len(got))
	}
	close(l.gate)
	if st := waitReopenDone(t, m); st.Reopened != 6 || st.Failed != 0 {
		t.Fatalf("state = %+v", st)
	}
	if p := l.peakInFlight(); p > 2 {
		t.Fatalf("peak concurrent builds = %d, want at most 2 after the first", p)
	}
}

func TestReopenStoppedSkipsEndedRows(t *testing.T) {
	ended := time.Now().Add(-48 * time.Hour)
	l := newReopenLauncher()
	m := reopenManager(t, l, map[string]sessionMeta{
		"bash-1":   {Agent: "bash", Cwd: t.TempDir(), Created: ended.Add(-time.Hour), EndedAt: &ended},
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: ended.Add(-time.Hour)},
	})
	n, err := m.ReopenStopped("")
	if err != nil || n != 1 {
		t.Fatalf("ReopenStopped = %d, %v, want 1, nil", n, err)
	}
	waitReopenDone(t, m)
	got := infoByID(m)
	if in, ok := got["bash-1"]; !ok || !in.Exited || in.Stopped || in.Reopening {
		t.Fatalf("ended row = %+v (listed %v), want left as it was", in, ok)
	}
	if len(l.builds()) != 1 {
		t.Fatalf("builds = %v, want only the stopped session's", l.builds())
	}
}

func TestReopenStoppedNothingStoppedIsNotAnError(t *testing.T) {
	m := reopenManager(t, newReopenLauncher(), map[string]sessionMeta{})
	if n, err := m.ReopenStopped(""); n != 0 || err != nil {
		t.Fatalf("ReopenStopped = %d, %v, want 0, nil", n, err)
	}
	if st := m.ReopenState(); st.Running {
		t.Fatalf("state = %+v, want not running", st)
	}
}

func TestReopenStoppedPartialFailure(t *testing.T) {
	t1 := time.Now().Add(-3 * time.Hour)
	l := newReopenLauncher()
	l.failing("codex")
	m := reopenManager(t, l, map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: t1},
		"codex-1":  {Agent: "codex", Cwd: t.TempDir(), Created: t1.Add(time.Hour)},
		"claude-2": {Agent: "claude", Cwd: t.TempDir(), Created: t1.Add(2 * time.Hour)},
	})
	if n, err := m.ReopenStopped(""); err != nil || n != 3 {
		t.Fatalf("ReopenStopped = %d, %v, want 3, nil", n, err)
	}
	if st := waitReopenDone(t, m); st != (ReopenStatus{Total: 3, Reopened: 2, Failed: 1}) {
		t.Fatalf("state = %+v", st)
	}
	got := infoByID(m)
	c := got["codex-1"]
	if !c.Stopped || c.Reopening || c.ReopenErr == nil {
		t.Fatalf("failed row = %+v, want stopped, not reopening, with a reopen error", c)
	}
	if _, ok := got["claude-1"]; ok {
		t.Fatal("claude-1 was reopened, so its old row must be gone")
	}
	for id, in := range got {
		if id != "codex-1" && (in.Stopped || in.Reopening || in.ReopenErr != nil) {
			t.Errorf("%s = %+v, want a plain live session", id, in)
		}
	}
	// A retry that succeeds leaves no error behind (the row is a new session).
	l.failing("")
	if n, err := m.ReopenStopped(""); err != nil || n != 1 {
		t.Fatalf("retry = %d, %v, want 1, nil", n, err)
	}
	waitReopenDone(t, m)
	for id, in := range infoByID(m) {
		if in.Stopped || in.ReopenErr != nil {
			t.Errorf("after the retry %s = %+v", id, in)
		}
	}
}

func TestReopenStoppedStoreLocked(t *testing.T) {
	metas, _ := threeStopped(t)
	l := newReopenLauncher()
	m := reopenManager(t, l, metas)
	m.SetStoreLocked(func() bool { return true })
	if n, err := m.ReopenStopped(""); !errors.Is(err, launcher.ErrStoreLocked) || n != 0 {
		t.Fatalf("ReopenStopped = %d, %v, want 0, ErrStoreLocked", n, err)
	}
	time.Sleep(100 * time.Millisecond)
	if b := l.builds(); len(b) != 0 {
		t.Fatalf("spawned %v while the store is locked", b)
	}
	for id, in := range infoByID(m) {
		if !in.Stopped || in.Reopening {
			t.Errorf("%s = %+v, want untouched", id, in)
		}
	}
}

func TestReopenStoppedRefusesWhileRunning(t *testing.T) {
	metas, _ := threeStopped(t)
	l := newReopenLauncher()
	l.gate = make(chan struct{})
	m := reopenManager(t, l, metas)
	if _, err := m.ReopenStopped(""); err != nil {
		t.Fatal(err)
	}
	if st := m.ReopenState(); !st.Running || st.Total != 4 {
		t.Fatalf("state during the run = %+v", st)
	}
	if n, err := m.ReopenStopped(""); !errors.Is(err, ErrReopenRunning) || n != 0 {
		t.Fatalf("second call = %d, %v, want 0, ErrReopenRunning", n, err)
	}
	close(l.gate)
	waitReopenDone(t, m)
	if b := l.builds(); len(b) != 4 {
		t.Fatalf("builds = %v, want one per stopped session (3) and the shell (1)", b)
	}
}

// A queued row shows as reopening until its turn ends.
func TestReopenStoppedMarksQueuedRows(t *testing.T) {
	metas, _ := threeStopped(t)
	l := newReopenLauncher()
	l.gate = make(chan struct{})
	m := reopenManager(t, l, metas)
	if _, err := m.ReopenStopped(""); err != nil {
		t.Fatal(err)
	}
	got := infoByID(m)
	for _, id := range []string{"claude-1", "claude-2", "claude-3"} {
		if !got[id].Reopening {
			t.Errorf("%s not marked reopening: %+v", id, got[id])
		}
	}
	if got["bash-1"].Reopening {
		t.Errorf("a shell of a reopening parent is not queued itself: %+v", got["bash-1"])
	}
	close(l.gate)
	waitReopenDone(t, m)
}

// A row the user is restarting by hand at the same moment is neither reopened
// nor failed by the run: it drops out of Total and carries no error.
func TestReopenStoppedSkipsARowBeingRestarted(t *testing.T) {
	t1 := time.Now().Add(-2 * time.Hour)
	l := newReopenLauncher()
	m := reopenManager(t, l, map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: t1},
		"claude-2": {Agent: "claude", Cwd: t.TempDir(), Created: t1.Add(time.Hour)},
	})
	m.mu.Lock()
	s := m.sessions["claude-1"]
	m.mu.Unlock()
	s.mu.Lock()
	s.restarting = true
	s.mu.Unlock()
	if n, err := m.ReopenStopped(""); err != nil || n != 2 {
		t.Fatalf("ReopenStopped = %d, %v, want 2, nil", n, err)
	}
	if st := waitReopenDone(t, m); st != (ReopenStatus{Total: 1, Reopened: 1}) {
		t.Fatalf("state = %+v, want the skipped row out of Total", st)
	}
	in := infoByID(m)["claude-1"]
	if in.Reopening || in.ReopenErr != nil || !in.Stopped {
		t.Fatalf("skipped row = %+v, want stopped, no flag, no error", in)
	}
}

// A parent reopens but its stopped shell cannot: the shell stays a stopped row
// under the new parent with its error on the row, and the run counts it per row.
func TestReopenStoppedCountsAShellThatFailed(t *testing.T) {
	t1 := time.Now().Add(-2 * time.Hour)
	l := newReopenLauncher()
	l.failing("bash")
	m := reopenManager(t, l, map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: t1},
		"bash-1":   {Agent: "bash", Cwd: t.TempDir(), Created: t1.Add(time.Hour), ParentID: "claude-1"},
	})
	if n, err := m.ReopenStopped(""); err != nil || n != 1 {
		t.Fatalf("ReopenStopped = %d, %v, want 1 (the shell is not queued itself), nil", n, err)
	}
	if st := waitReopenDone(t, m); st != (ReopenStatus{Total: 2, Reopened: 1, Failed: 1}) {
		t.Fatalf("state = %+v, want Total 2, Reopened 1, Failed 1", st)
	}
	got := infoByID(m)
	var parent, shell Info
	for _, in := range got {
		if in.Agent == "claude" {
			parent = in
		} else {
			shell = in
		}
	}
	if parent.Stopped || parent.Exited {
		t.Fatalf("parent = %+v, want live", parent)
	}
	if !shell.Stopped || shell.ReopenErr == nil || shell.ParentID != parent.ID || shell.Reopening {
		t.Fatalf("shell = %+v, want stopped under %s with a reopen error", shell, parent.ID)
	}
}

// A parent that fails takes its shells out of the run: they were never tried.
func TestReopenStoppedFailedParentDropsItsShells(t *testing.T) {
	t1 := time.Now().Add(-2 * time.Hour)
	l := newReopenLauncher()
	l.failing("claude")
	m := reopenManager(t, l, map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: t1},
		"bash-1":   {Agent: "bash", Cwd: t.TempDir(), Created: t1.Add(time.Hour), ParentID: "claude-1"},
	})
	if _, err := m.ReopenStopped(""); err != nil {
		t.Fatal(err)
	}
	if st := waitReopenDone(t, m); st != (ReopenStatus{Total: 1, Failed: 1}) {
		t.Fatalf("state = %+v, want Total 1, Failed 1", st)
	}
	if got := infoByID(m); got["claude-1"].ReopenErr == nil || got["bash-1"].ReopenErr != nil {
		t.Fatalf("rows = %+v, want the error on the parent only", got)
	}
}

// Shutdown stops the run: the session already being built finishes, nothing
// later starts, and no row is left marked as reopening.
func TestReopenStoppedStopsAtShutdown(t *testing.T) {
	t1 := time.Now().Add(-10 * time.Hour)
	metas := map[string]sessionMeta{}
	for i, id := range []string{"claude-1", "claude-2", "claude-3", "claude-4"} {
		metas[id] = sessionMeta{Agent: "claude", Cwd: t.TempDir(), Created: t1.Add(time.Duration(i) * time.Hour)}
	}
	l := newReopenLauncher()
	l.gate = make(chan struct{})
	m := reopenManager(t, l, metas)
	if _, err := m.ReopenStopped(""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(l.builds()) < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	m.BeginShutdown()
	close(l.gate)
	st := waitReopenDone(t, m)
	if b := l.builds(); len(b) != 1 {
		t.Fatalf("builds = %v, want only the one already under way", b)
	}
	if st != (ReopenStatus{Total: 1, Reopened: 1}) {
		t.Fatalf("state = %+v, want the unstarted three out of Total", st)
	}
	for id, in := range infoByID(m) {
		if in.Reopening {
			t.Errorf("%s still marked reopening: %+v", id, in)
		}
	}
}

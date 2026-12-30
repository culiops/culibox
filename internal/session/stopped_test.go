package session

import (
	"errors"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// attachedIDs are the ids the fake backend produced an attach PTY for.
func (f *fakeBackend) attachedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []string
	for id := range f.attached {
		ids = append(ids, id)
	}
	return ids
}

// stoppedInfo is the listed Info of id after Reconcile.
func stoppedInfo(t *testing.T, m *Manager, id string) Info {
	t.Helper()
	for _, in := range m.List() {
		if in.ID == id {
			return in
		}
	}
	t.Fatalf("%s is not listed", id)
	return Info{}
}

// stoppedBoxedManager is a manager over a sidecar with one dead boxed record
// carrying a binding and its nonces, plus one dead host record with a Host
// broker dir, and the fakes that would record any release or adoption.
func stoppedBoxedManager(t *testing.T) (*Manager, *fakeBoxes, *fakeBrokerHooks, string) {
	t.Helper()
	dir := t.TempDir()
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: dir, Created: time.Now().Add(-time.Hour), Runtime: config.RuntimeBox, Box: "ab-box-stopped",
			AWS: testBinding(), BrokerNonce: fakeNonce, EgressNonce: fakeNonce},
		"claude-2": {Agent: "claude", Cwd: dir, Created: time.Now().Add(-time.Hour), Runtime: config.RuntimeHost,
			AWS: testBinding(), HostBroker: true, BrokerNonce: fakeNonce, EgressNonce: fakeNonce},
	})
	m := NewManager(tieredLauncher{argv: []string{"true"}, runtime: config.RuntimeBox}, newFakeBackend(), 1<<16, time.Minute)
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	boxes := &fakeBoxes{}
	hooks := &fakeBrokerHooks{}
	m.SetBoxes(boxes)
	m.SetBroker(hooks)
	m.SetEgress(&fakeEgressHooks{})
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	return m, boxes, hooks, path
}

// TestStoppedSessionIsInert: every way the web layer can reach a stopped
// session answers with the existing "exited" or empty result and does not
// panic (it has no PTY and no process); Kill removes it and releases nothing it
// never took.
func TestStoppedSessionIsInert(t *testing.T) {
	m, boxes, hooks, path := stoppedBoxedManager(t)
	for _, id := range []string{"claude-1", "claude-2"} {
		s, ok := m.Get(id)
		if !ok {
			t.Fatalf("%s not restored", id)
		}
		// The terminal handler: Subscribe, Write, Resize, ForceRedraw.
		// deliver always sends the ring as two replay frames, even empty
		// (#401): a stopped session has an empty ring, so it sends only empty
		// frames and then closes.
		out, cancel, _ := s.Subscribe()
		deadline := time.After(2 * time.Second)
	recv:
		for {
			select {
			case b, open := <-out:
				if !open {
					break recv
				}
				if len(b) != 0 {
					t.Fatalf("%s: a stopped session sent terminal output %q", id, b)
				}
			case <-deadline:
				t.Fatalf("%s: Subscribe never closed: a viewer would hang on a stopped row", id)
			}
		}
		cancel()
		if _, err := s.Write([]byte("x")); err == nil {
			t.Fatalf("%s: Write to a stopped session succeeded", id)
		}
		_ = s.Resize(30, 100)
		s.ForceRedraw()
		if err := s.signal(15); err != nil {
			t.Fatalf("%s: signal = %v, want nil (nothing to signal)", id, err)
		}
		// The Manager methods behind the REST handlers.
		if err := m.Interrupt(id); !errors.Is(err, ErrNotLive) {
			t.Fatalf("%s: Interrupt = %v, want ErrNotLive", id, err)
		}
		if err := m.Answer(id, "yes", ""); err == nil {
			t.Fatalf("%s: Answer on a stopped session succeeded", id)
		}
		if err := m.SendMessage(id, "hello"); err == nil {
			t.Fatalf("%s: SendMessage on a stopped session succeeded", id)
		}
		_ = m.SetReplyable(id, true)
		if err := m.Rename(id, "renamed "+id); err != nil {
			t.Fatalf("%s: Rename = %v", id, err)
		}
		if got := s.Info().Name; got != "renamed "+id {
			t.Fatalf("%s: name = %q after Rename", id, got)
		}
		if p, ok := m.PeekFor(id); ok && p.Text != "" {
			t.Fatalf("%s: peek = %+v, want none", id, p)
		}
		_, _ = m.TimelineFor(id, 0, 10)
		_, _ = m.UsageFor(id)
		_, _ = m.AttributionFor(id)
		_, _ = m.BoxOutputDir(id)
	}
	if s, _ := m.Get("claude-1"); s.Info().Name != "renamed claude-1" {
		t.Fatal("rename lost")
	}

	for _, id := range []string{"claude-1", "claude-2"} {
		if err := m.Kill(id); err != nil {
			t.Fatalf("Kill(%s) = %v", id, err)
		}
		if _, ok := m.Get(id); ok {
			t.Fatalf("%s still registered after Kill", id)
		}
	}
	// Ending a stopped boxed session still reaches its box (an in-box agent may
	// have outlived its docker exec client): one KillSession, for the boxed
	// record only. It took no box, so nothing is released.
	if _, rel, _ := boxes.counts(); rel != 0 || boxes.killCount() != 1 {
		t.Fatalf("box layer: %d releases, %d kills, want 0 and 1 (KillSession for the boxed record only)", rel, boxes.killCount())
	}
	hooks.mu.Lock()
	acquired, adopted, released := len(hooks.acquired), len(hooks.adopted), len(hooks.released)
	hooks.mu.Unlock()
	if acquired+adopted+released != 0 {
		t.Fatalf("box broker: acquired %d adopted %d released %d, want none", acquired, adopted, released)
	}
	if _, rels, _ := hooks.hostState(); len(rels) != 0 {
		t.Fatalf("ReleaseHost called %v for a session that holds no host dir", rels)
	}
	sc, _ := openSidecar(path)
	if len(sc.all()) != 0 {
		t.Fatalf("records left after Kill: %v", sc.all())
	}
}

// TestStoppedSessionNotAdopted: a stopped boxed record does not keep its box
// (no AdoptBox, not in the live counts) and holds no broker socket, host dir,
// nonce or write hold.
func TestStoppedSessionNotAdopted(t *testing.T) {
	m, boxes, hooks, _ := stoppedBoxedManager(t)
	if _, _, adopts := boxes.counts(); adopts != 0 || boxes.adoptedBox("ab-box-stopped") {
		t.Fatal("AdoptBox called for a stopped session: the reaper would keep its box")
	}
	if got := m.LiveBoxCounts(); len(got) != 0 {
		t.Fatalf("LiveBoxCounts = %v, want empty", got)
	}
	if got := m.LiveSessionBoxes(); len(got) != 0 {
		t.Fatalf("LiveSessionBoxes = %v, want empty", got)
	}
	hooks.mu.Lock()
	adopted, calls := len(hooks.adopted), len(hooks.hostCalls)
	hooks.mu.Unlock()
	if adopted != 0 || calls != 0 {
		t.Fatalf("broker: %d box adopts, %d HostFor calls, want none", adopted, calls)
	}
	if _, _, sweeps := hooks.hostState(); len(sweeps) != 1 || len(sweeps[0]) != 0 {
		t.Fatalf("SweepHostDirs keep = %v, want one sweep keeping nothing (a stopped session owns no dir)", sweeps)
	}
	for _, id := range []string{"claude-1", "claude-2"} {
		s, _ := m.Get(id)
		if s.BrokerNonce != "" || s.EgressNonce != "" || s.HostBroker || s.HostDir != "" || s.brokerBox != "" {
			t.Fatalf("%s holds live credentials state: %+v", id, s)
		}
	}
	// A tree a box wrote stays untrusted even when its session is stopped.
	if cwds := m.BoxedCwds(); len(cwds) != 1 {
		t.Fatalf("BoxedCwds = %v, want the stopped boxed session's folder", cwds)
	}
	if in := stoppedInfo(t, m, "claude-1"); in.Egress != "" || in.HostBroker {
		t.Fatalf("info = egress %q host_broker %v, want neither", in.Egress, in.HostBroker)
	}
}

// TestReconcileKeepsParentOfStoppedChild: the parent link survives while the
// parent has a record, alive or dead; a child whose parent has no record at all
// becomes top-level.
func TestReconcileKeepsParentOfStoppedChild(t *testing.T) {
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Created: time.Now()},
		"bash-1":   {Agent: "bash", Created: time.Now(), ParentID: "claude-1"},
		"bash-2":   {Agent: "bash", Created: time.Now(), ParentID: "claude-9"}, // no record
	})
	m := newReconcileManager(t, newFakeBackend(), path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if got := stoppedInfo(t, m, "bash-1").ParentID; got != "claude-1" {
		t.Fatalf("child of a stopped parent: ParentID = %q, want claude-1", got)
	}
	if got := stoppedInfo(t, m, "bash-2").ParentID; got != "" {
		t.Fatalf("child with no parent record: ParentID = %q, want cleared", got)
	}
	sc, _ := openSidecar(path)
	if got := sc.all()["bash-2"].ParentID; got != "" {
		t.Fatalf("record keeps ParentID %q: a stranger could adopt it", got)
	}
}

// TestReconcileKeepsAliveChildOfStoppedParent: the same rule for a live shell.
func TestReconcileKeepsAliveChildOfStoppedParent(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("bash-1")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Created: time.Now()},
		"bash-1":   {Agent: "bash", Created: time.Now(), ParentID: "claude-1"},
	})
	m := newReconcileManager(t, fb, path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("bash-1") })
	if got := stoppedInfo(t, m, "bash-1").ParentID; got != "claude-1" {
		t.Fatalf("ParentID = %q, want claude-1", got)
	}
}

// TestStoppedSessionIsResumable: resume stays decided by resumeFor, so a
// stopped host claude with a valid conversation id is resumable once its Bin is
// resolved (main.go runs ResolveBins after Reconcile).
func TestStoppedSessionIsResumable(t *testing.T) {
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: "/work/p", Created: time.Now(), ClaudeSessionID: "abcd-1234"},
		"claude-2": {Agent: "claude", Cwd: "/work/p", Created: time.Now()}, // no conversation
	})
	l := &regLauncher{known: map[string]string{}}
	m := NewManager(l, newFakeBackend(), 1<<16, time.Minute)
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if stoppedInfo(t, m, "claude-1").Resumable {
		t.Fatal("resumable before its Bin is resolved")
	}
	l.known["claude"] = "claude"
	m.ResolveBins()
	if !stoppedInfo(t, m, "claude-1").Resumable {
		t.Fatal("a stopped claude with a conversation id must be resumable")
	}
	if stoppedInfo(t, m, "claude-2").Resumable {
		t.Fatal("resumable without a conversation id")
	}
}

// TestStoppedSessionKeepsIDOutOfNewSpawns: a stopped id is never handed to a new
// spawn, so its record and a fresh session cannot share a key.
func TestStoppedSessionKeepsIDOutOfNewSpawns(t *testing.T) {
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"bash-1": {Agent: "bash", Created: time.Now()},
	})
	m := newReconcileManager(t, newFakeBackend(), path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	id := m.nextIDLocked("bash")
	m.mu.Unlock()
	if id == "bash-1" {
		t.Fatal("a stopped id was reissued")
	}
}

// TestReconcileKeepsLinkToOrphanAdoptedParent: an alive parent with no sidecar
// record (orphan-adopted) keeps its shell's link.
func TestReconcileKeepsLinkToOrphanAdoptedParent(t *testing.T) {
	fb := newFakeBackend()
	fb.seedLive("claude-1") // no record: adopted from the id
	fb.seedLive("bash-1")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"bash-1": {Agent: "bash", Created: time.Now(), ParentID: "claude-1"},
	})
	m := newReconcileManager(t, fb, path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("bash-1"); _ = m.Kill("claude-1") })
	if got := stoppedInfo(t, m, "bash-1").ParentID; got != "claude-1" {
		t.Fatalf("ParentID = %q, want claude-1: its parent is alive", got)
	}
}

// restoredEndedManager is a manager (given retention) over a sidecar with one
// record that ended long ago (ended_at set) and one that has none (stopped).
func restoredEndedManager(t *testing.T, retention time.Duration) (*Manager, *fakeBackend, string) {
	t.Helper()
	dir := t.TempDir()
	ended := time.Now().Add(-48 * time.Hour)
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"bash-1":   {Agent: "bash", Cwd: dir, Created: ended.Add(-time.Hour), EndedAt: &ended},
		"claude-1": {Agent: "claude", Cwd: dir, Created: ended.Add(-time.Hour)},
	})
	be := newFakeBackend()
	m := NewManager(tieredLauncher{argv: []string{"true"}, runtime: config.RuntimeHost}, be, 1<<16, retention)
	if err := m.SetSidecarPath(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	return m, be, path
}

func listedIDs(m *Manager) map[string]bool {
	out := map[string]bool{}
	for _, in := range m.List() {
		out[in.ID] = true
	}
	return out
}

// TestRestoredEndedClockStartsAtFirstView: the retention of an ended row
// restored at start runs from the first MarkSeen, not from Reconcile, and a
// prune removes its record.
func TestRestoredEndedClockStartsAtFirstView(t *testing.T) {
	m, _, path := restoredEndedManager(t, 50*time.Millisecond)
	time.Sleep(200 * time.Millisecond) // 4x the retention, nobody has looked
	if !listedIDs(m)["bash-1"] {
		t.Fatal("ended row pruned before any first view")
	}
	m.MarkSeen()
	if !listedIDs(m)["bash-1"] {
		t.Fatal("ended row pruned synchronously by MarkSeen: the retention must run first")
	}
	deadline := time.Now().Add(2 * time.Second)
	for listedIDs(m)["bash-1"] && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if listedIDs(m)["bash-1"] {
		t.Fatal("ended row still listed 2 s after the first view (retention 50 ms)")
	}
	// The row leaves the registry before its record is removed: poll the file.
	var sc *sidecar
	for time.Now().Before(deadline) {
		var err error
		if sc, err = openSidecar(path); err != nil {
			t.Fatal(err)
		}
		if _, ok := sc.all()["bash-1"]; !ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := sc.all()["bash-1"]; ok {
		t.Fatal("record of the pruned ended row left in the sidecar")
	}
	if _, ok := sc.all()["claude-1"]; !ok {
		t.Fatal("the stopped record was removed too")
	}
}

// TestMarkSeenLeavesStoppedRows: a stopped row has no retention.
func TestMarkSeenLeavesStoppedRows(t *testing.T) {
	m, _, path := restoredEndedManager(t, 50*time.Millisecond)
	m.MarkSeen()
	time.Sleep(200 * time.Millisecond)
	if !listedIDs(m)["claude-1"] {
		t.Fatal("stopped row pruned after MarkSeen")
	}
	sc, err := openSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sc.all()["claude-1"]; !ok {
		t.Fatal("stopped record removed after MarkSeen")
	}
}

// TestMarkSeenSkipsRemovedRow: a row the user ends inside the retention window
// is not pruned a second time when its timer fires. The countable effect is
// the abduco kill: Kill makes one, a second prune would make another.
func TestMarkSeenSkipsRemovedRow(t *testing.T) {
	m, be, _ := restoredEndedManager(t, 300*time.Millisecond)
	m.MarkSeen() // arms the timer
	if err := m.Kill("bash-1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond) // past the retention
	if listedIDs(m)["bash-1"] {
		t.Fatal("killed row is back")
	}
	be.mu.Lock()
	n := 0
	for _, k := range be.killed {
		if k == "bash-1" {
			n++
		}
	}
	be.mu.Unlock()
	if n != 1 {
		t.Fatalf("abduco Kill ran %d times for bash-1, want 1 (the user's; the timer must see the row removed)", n)
	}
}

// failShellLauncher is fakeLauncher that refuses to build the "bash" profile.
type failShellLauncher struct{ fakeLauncher }

func (failShellLauncher) Build(spec launcher.SpawnSpec) ([]string, []string, error) {
	if spec.Agent == "bash" {
		return nil, nil, errors.New("shell profile is gone")
	}
	return fakeLauncher{}.Build(spec)
}

// stoppedFamily is a manager restored from a sidecar of claude-1 (stopped) with
// a shell bash-1; live seeds the shell as a surviving session instead of a
// stopped one. parentLive makes the parent the surviving one instead.
func stoppedFamily(t *testing.T, l launcher.Builder, parentLive, childLive bool) (*Manager, string) {
	t.Helper()
	fb := newFakeBackend()
	if parentLive {
		fb.seedLive("claude-1")
	}
	if childLive {
		fb.seedLive("bash-1")
	}
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: time.Now().Add(-time.Minute)},
		"bash-1":   {Agent: "bash", Cwd: t.TempDir(), Created: time.Now(), ParentID: "claude-1"},
	})
	m := NewManager(l, fb, 1<<16, time.Minute)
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
	return m, path
}

func infoByID(m *Manager) map[string]Info {
	out := map[string]Info{}
	for _, in := range m.List() {
		out[in.ID] = in
	}
	return out
}

// childOf is the one session in the list whose ParentID is parent.
func childOf(t *testing.T, m *Manager, parent string) Info {
	t.Helper()
	var found []Info
	for _, in := range m.List() {
		if in.ParentID == parent {
			found = append(found, in)
		}
	}
	if len(found) != 1 {
		t.Fatalf("sessions under %s = %v, want exactly one", parent, found)
	}
	return found[0]
}

func TestRestartStoppedShellAloneRefused(t *testing.T) {
	m, _ := stoppedFamily(t, fakeLauncher{}, false, false)
	if _, err := m.Restart("bash-1", ""); !errors.Is(err, ErrParentStopped) {
		t.Fatalf("Restart(stopped shell of a stopped parent) = %v, want ErrParentStopped", err)
	}
	got := infoByID(m)
	if got["bash-1"].RestartBlocked != ErrParentStopped.Error() {
		t.Fatalf("child RestartBlocked = %q", got["bash-1"].RestartBlocked)
	}
	if got["claude-1"].RestartBlocked != "" {
		t.Fatalf("parent RestartBlocked = %q, want none", got["claude-1"].RestartBlocked)
	}
	if len(got) != 2 {
		t.Fatalf("a refused restart changed the list: %v", got)
	}
}

func TestRestartStoppedParentReopensShells(t *testing.T) {
	m, path := stoppedFamily(t, fakeLauncher{}, false, false)
	ns, err := m.Restart("claude-1", "")
	if err != nil {
		t.Fatal(err)
	}
	got := infoByID(m)
	if _, ok := got["claude-1"]; ok {
		t.Fatal("old parent still listed")
	}
	if _, ok := got["bash-1"]; ok {
		t.Fatal("old stopped shell still listed")
	}
	if len(got) != 2 {
		t.Fatalf("list = %v, want the new parent and one new shell", got)
	}
	kid := childOf(t, m, ns.ID)
	if kid.Stopped || kid.Exited || kid.Agent != "bash" || kid.RestartBlocked != "" {
		t.Fatalf("reopened shell = %+v, want a live bash under %s", kid, ns.ID)
	}
	sc, _ := openSidecar(path)
	if md := sc.all()[kid.ID]; md.ParentID != ns.ID {
		t.Fatalf("sidecar ParentID of the new shell = %q, want %s", md.ParentID, ns.ID)
	}
	if _, ok := sc.all()["bash-1"]; ok {
		t.Fatal("old shell record left in the sidecar")
	}
}

func TestRestartStoppedShellUnderLiveParent(t *testing.T) {
	m, _ := stoppedFamily(t, fakeLauncher{}, true, false)
	ns, err := m.Restart("bash-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := ns.Info().ParentID; got != "claude-1" {
		t.Fatalf("restarted shell ParentID = %q, want claude-1", got)
	}
	if _, ok := infoByID(m)["bash-1"]; ok {
		t.Fatal("old shell still listed")
	}
}

func TestRestartStoppedParentRelinksLiveShell(t *testing.T) {
	m, path := stoppedFamily(t, fakeLauncher{}, false, true)
	ns, err := m.Restart("claude-1", "")
	if err != nil {
		t.Fatal(err)
	}
	got := infoByID(m)
	if len(got) != 2 {
		t.Fatalf("list = %v, want the new parent and the surviving shell", got)
	}
	if got["bash-1"].ParentID != ns.ID {
		t.Fatalf("live shell ParentID = %q, want %s", got["bash-1"].ParentID, ns.ID)
	}
	sc, _ := openSidecar(path)
	if p := sc.all()["bash-1"].ParentID; p != ns.ID {
		t.Fatalf("sidecar ParentID of the live shell = %q, want %s", p, ns.ID)
	}
}

func TestRestartStoppedParentChildFailureKeepsChild(t *testing.T) {
	m, path := stoppedFamily(t, failShellLauncher{}, false, false)
	ns, err := m.Restart("claude-1", "")
	if err != nil {
		t.Fatalf("the parent must reopen even when its shell cannot: %v", err)
	}
	got := infoByID(m)
	kid, ok := got["bash-1"]
	if !ok {
		t.Fatalf("the shell that failed to reopen was dropped: %v", got)
	}
	if !kid.Stopped || kid.ParentID != ns.ID || kid.RestartBlocked != "" {
		t.Fatalf("kept shell = %+v, want stopped, under %s, restartable", kid, ns.ID)
	}
	if kid.ReopenErr == nil {
		t.Fatal("the shell that failed to reopen carries no error on its row")
	}
	sc, _ := openSidecar(path)
	if p := sc.all()["bash-1"].ParentID; p != ns.ID {
		t.Fatalf("sidecar ParentID of the kept shell = %q, want %s", p, ns.ID)
	}
	// Its failure was its own: the shell is not marked as mid-restart.
	if _, err := m.Restart("bash-1", ""); err == nil || errors.Is(err, ErrRestarting) || errors.Is(err, ErrParentStopped) {
		t.Fatalf("Restart(kept shell) = %v, want the launcher's own error", err)
	}
}

// TestRestartStoppedParentSkipsOthersShells: only the restarted parent's own
// shells move; a stopped shell of another parent stays where it was.
func TestRestartStoppedParentSkipsOthersShells(t *testing.T) {
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: time.Now().Add(-2 * time.Minute)},
		"claude-2": {Agent: "claude", Cwd: t.TempDir(), Created: time.Now().Add(-time.Minute)},
		"bash-1":   {Agent: "bash", Cwd: t.TempDir(), Created: time.Now(), ParentID: "claude-2"},
	})
	m := NewManager(fakeLauncher{}, newFakeBackend(), 1<<16, time.Minute)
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
	if _, err := m.Restart("claude-1", ""); err != nil {
		t.Fatal(err)
	}
	if got := infoByID(m)["bash-1"]; got.ParentID != "claude-2" || !got.Stopped {
		t.Fatalf("another parent's shell = %+v, want untouched", got)
	}
}

// A shell restarted by itself whose recorded parent is not a live session opens
// unlinked, so its exit scan of the folder runs (handbackEligible skips any
// session with a parent). A live parent keeps its shell; see
// TestRestartStoppedShellUnderLiveParent.
func TestRestartShellOfARestoredEndedParentOpensUnlinked(t *testing.T) {
	fb := newFakeBackend()
	ended := time.Now().Add(-30 * time.Second)
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: ended.Add(-time.Hour), EndedAt: &ended},
		"bash-1":   {Agent: "bash", Cwd: t.TempDir(), Created: ended.Add(-time.Minute), ParentID: "claude-1"},
	})
	m := NewManager(fakeLauncher{}, fb, 1<<16, time.Minute)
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
	got := infoByID(m)
	if !got["bash-1"].Stopped || got["claude-1"].Stopped || !got["claude-1"].Exited || got["bash-1"].ParentID != "claude-1" {
		t.Fatalf("setup: want a stopped shell under an ended parent, got %+v", got)
	}
	ns, err := m.Restart("bash-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := ns.Info().ParentID; got != "" {
		t.Fatalf("restarted shell ParentID = %q, want unlinked (its parent ended)", got)
	}
	sc, _ := openSidecar(path)
	if md := sc.all()[ns.ID]; md.ParentID != "" {
		t.Fatalf("sidecar ParentID of the new shell = %q, want none", md.ParentID)
	}
}

// killProbeBackend runs onKill at the backend Kill, which restart calls after
// the replacement has spawned and before the old row is removed.
type killProbeBackend struct {
	*fakeBackend
	onKill func(id string)
}

func (b killProbeBackend) Kill(id string) error {
	if b.onKill != nil {
		b.onKill(id)
	}
	return b.fakeBackend.Kill(id)
}

// A shutdown between Spawn and removeSession must not leave the old record
// beside its replacement, nor may a list show both: the next start would restore it, and reopening it
// would run a second agent on the same conversation. The backend Kill is the
// first call after Spawn and before removeSession, so the sidecar is read there.
func TestRestartDropsTheOldRecordRightAfterSpawn(t *testing.T) {
	fb := newFakeBackend()
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: time.Now().Add(-time.Minute)},
	})
	var onDisk map[string]sessionMeta
	var inMemory bool
	var m *Manager
	be := killProbeBackend{fakeBackend: fb}
	be.onKill = func(id string) {
		if id != "claude-1" {
			return
		}
		sc, err := openSidecar(path)
		if err != nil {
			t.Error(err)
			return
		}
		onDisk = sc.all()
		_, inMemory = m.Get("claude-1")
	}
	m = NewManager(fakeLauncher{}, be, 1<<16, time.Minute)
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
	ns, err := m.Restart("claude-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if onDisk == nil {
		t.Fatal("the probe never ran: Kill was not reached")
	}
	if _, ok := onDisk["claude-1"]; ok {
		t.Fatalf("old record still in the sidecar once the replacement spawned: %v", onDisk)
	}
	if _, ok := onDisk[ns.ID]; !ok {
		t.Fatalf("the replacement has no record: %v", onDisk)
	}
	if inMemory {
		t.Fatal("the old row is still listed beside the one that took its place")
	}
}

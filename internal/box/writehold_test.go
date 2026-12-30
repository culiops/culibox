package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// holdSet is a write-hold hook over a set of held session ids: what the broker
// answers for a session with a write window. It also records what it was asked.
type holdSet struct {
	mu      sync.Mutex
	held    map[string]string    // session id -> why
	until   map[string]time.Time // session id -> when it is over; none = no such time
	adopted map[string]time.Time
}

func newHoldSet(m *Manager) *holdSet {
	h := &holdSet{held: map[string]string{}, until: map[string]time.Time{}, adopted: map[string]time.Time{}}
	m.SetWriteHold(h.hold)
	return h
}

func (h *holdSet) hold(sid string, adoptedAt time.Time) (string, time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.adopted[sid] = adoptedAt
	return h.held[sid], h.until[sid]
}

// setUntil is set for a hold with an end.
func (h *holdSet) setUntil(sid, why string, until time.Time) {
	h.set(sid, why)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.until[sid] = until
}

func (h *holdSet) set(sid, why string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if why == "" {
		delete(h.held, sid)
		return
	}
	h.held[sid] = why
}

// #325: an elevatable session keeps its own box, but until it holds a write
// window, other spawns may use its folder ("+ Shell" first of all).
func TestSpawnBesideAnExclusiveBoxWithoutAWindow(t *testing.T) {
	m, _ := boundMgr(t)
	newHoldSet(m)
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := wrapIn(m, dir, "elev-1", true); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Wrap(context.Background(), dir, "sh-1", BoxKey{}, []string{"sh"}, nil, nil); err != nil {
		t.Fatalf("a quick shell beside an elevatable session with no window: %v", err)
	}
	if _, err := wrapIn(m, sub, "plain-1", false); err != nil {
		t.Fatalf("a bound spawn in a subfolder: %v", err)
	}
	if _, err := wrapIn(m, dir, "elev-2", true); err != nil {
		t.Fatalf("a second elevatable session in the folder: %v", err)
	}
}

// The other order: an elevatable session may start (or resume) in a folder a
// shell already uses. The grant is what checks the folder.
func TestExclusiveSpawnBesideALivePlainBox(t *testing.T) {
	m, _ := boundMgr(t)
	newHoldSet(m)
	dir := t.TempDir()
	plain, err := wrapIn(m, dir, "plain-1", false)
	if err != nil {
		t.Fatal(err)
	}
	self, err := wrapIn(m, dir, "elev-1", true)
	if err != nil {
		t.Fatalf("an elevatable spawn beside a live shell: %v", err)
	}
	gb, err := m.ClaimForGrant(context.Background(), dir, self)
	if err != nil || gb.Box != plain || gb.Why == "" {
		t.Fatalf("the grant must name the shell's box %s: %+v %v", plain, gb, err)
	}
}

// A spawn into the folder while a window is open (or a grant is being made, or
// write credentials from a dropped window are still valid) is refused, with the
// reason the hook gives; once the hook stops holding, spawns work again.
func TestSpawnRefusedWhileAWriteWindowIsOpen(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "ln")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := wrapIn(m, dir, "elev-1", true); err != nil {
		t.Fatal(err)
	}
	why := `session "deploy" (elev-1) has a write window open until 15:04`
	h.set("elev-1", why)
	runs := f.runs()
	for _, spawn := range []struct {
		name string
		do   func() error
	}{
		{"quick shell", func() error {
			_, _, _, err := m.Wrap(context.Background(), dir, "sh-1", BoxKey{}, []string{"sh"}, nil, nil)
			return err
		}},
		{"subfolder", func() error { _, err := wrapIn(m, sub, "plain-1", false); return err }},
		{"symlinked spelling", func() error { _, err := wrapIn(m, link, "plain-2", false); return err }},
		{"another elevatable", func() error { _, err := wrapIn(m, dir, "elev-2", true); return err }},
	} {
		err := spawn.do()
		if !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), why) ||
			!strings.Contains(err.Error(), "write window") || strings.Contains(err.Error(), "AWS-write-capable") {
			t.Fatalf("%s: want a refusal naming the open window, got %v", spawn.name, err)
		}
	}
	if f.runs() != runs {
		t.Fatal("a box was started while the window was open")
	}
	if _, err := wrapIn(m, t.TempDir(), "plain-3", false); err != nil {
		t.Fatalf("an unrelated folder is fine: %v", err)
	}
	h.set("elev-1", "") // the window ended
	if _, err := wrapIn(m, sub, "plain-4", false); err != nil {
		t.Fatalf("spawns work again once the window ends: %v", err)
	}
}

// Without the hook (no broker) this process cannot tell whether a window is
// open, and an exclusive box it does not know the owner of is the same: both
// fail closed, as before #325.
func TestUnknownWriteStateFailsClosed(t *testing.T) {
	m, _ := boundMgr(t)
	dir := t.TempDir()
	if _, err := wrapIn(m, dir, "elev-1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := wrapIn(m, dir, "plain-1", false); !errors.Is(err, ErrWorkspaceHeld) {
		t.Fatalf("no hook: %v", err)
	}
	newHoldSet(m)
	ex := m.mustLastExclusive(t)
	m.mu.Lock()
	delete(m.owner, ex)
	m.mu.Unlock()
	if _, err := wrapIn(m, dir, "plain-2", false); !errors.Is(err, ErrWorkspaceHeld) {
		t.Fatalf("an exclusive box with no known session: %v", err)
	}
}

// Another instance's exclusive box keeps refusing every spawn: this process
// cannot see that instance's windows.
func TestOtherInstanceExclusiveBoxStillRefuses(t *testing.T) {
	m, f := boundMgr(t)
	newHoldSet(m)
	dir := t.TempDir()
	real, _ := filepath.EvalSymlinks(dir)
	f.others = []BoxInfo{{Name: "ab-box-prod1", Workspace: real, State: "running", Instance: "PROD", Claims: true, Exclusive: true}}
	_, _, _, err := m.Wrap(context.Background(), dir, "u-1", BoxKey{}, []string{"sh"}, nil, nil)
	if !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), "PROD") {
		t.Fatalf("want a refusal naming the other instance, got %v", err)
	}
	f.others[0].Exclusive = false
	if _, err := wrapIn(m, dir, "elev-1", true); !errors.Is(err, ErrWorkspaceHeld) {
		t.Fatalf("an elevatable spawn beside another instance's box: %v", err)
	}
}

// A box adopted after a restart may hold write credentials the broker no longer
// knows about: the hook is told when it was adopted, and a fresh box is not.
func TestWriteHoldIsToldAboutAdoption(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	dir := t.TempDir()
	real, _ := filepath.EvalSymlinks(dir)
	if _, err := wrapIn(m, dir, "elev-1", true); err != nil {
		t.Fatal(err)
	}
	if _, err := wrapIn(m, dir, "plain-1", false); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	fresh, asked := h.adopted["elev-1"]
	h.mu.Unlock()
	if !asked || !fresh.IsZero() {
		t.Fatalf("a box this process started is not adopted: %v %v", fresh, asked)
	}
	f.mu.Lock()
	f.running["ab-box-adopted"] = true
	f.labels["ab-box-adopted"] = map[string]string{LabelWorkspace: real, LabelInstance: "TEST", LabelExclusive: "1", LabelClaims: "1"}
	f.mu.Unlock()
	m.AdoptBox("ab-box-adopted")
	m.AdoptExclusive("ab-box-adopted", "old-1")
	h.set("old-1", `session "old" (old-1) was running before CuliBox restarted`)
	if _, err := wrapIn(m, dir, "plain-2", false); !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), "before CuliBox restarted") {
		t.Fatalf("an adopted box the hook holds: %v", err)
	}
	h.mu.Lock()
	at := h.adopted["old-1"]
	h.mu.Unlock()
	if at.IsZero() {
		t.Fatal("the hook was not told the box was adopted")
	}
	// Removed with its session like any exclusive box, and forgotten.
	m.ReleaseBox("ab-box-adopted")
	waitFor(t, 2*time.Second, func() bool { return f.wasStopped("ab-box-adopted") })
	waitFor(t, 2*time.Second, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		_, o := m.owner["ab-box-adopted"]
		_, a := m.adoptedAt["ab-box-adopted"]
		return !o && !a
	})
}

// The grant panel reads without side effects: an idle box of this instance is
// not shown as blocking (the grant removes it), and nothing is removed.
// ClaimForGrant removes it.
func TestIdleBoxIsRemovedByTheGrantNotThePanel(t *testing.T) {
	m, f := boundMgr(t)
	newHoldSet(m)
	dir := t.TempDir()
	self, err := wrapIn(m, dir, "elev-1", true)
	if err != nil {
		t.Fatal(err)
	}
	sh, _, err := wrapPlain(m, dir, "sh-1")
	if err != nil {
		t.Fatal(err)
	}
	if gb, err := m.GrantBlocker(context.Background(), dir, self); err != nil || gb.Box != sh {
		t.Fatalf("a live shell blocks the panel: %+v %v", gb, err)
	}
	m.ReleaseBox(sh) // the shell ended: its box idles for the TTL
	if gb, err := m.GrantBlocker(context.Background(), dir, self); err != nil || gb.Why != "" {
		t.Fatalf("an idle box must not block the panel: %+v %v", gb, err)
	}
	if f.wasStopped(sh) {
		t.Fatal("the panel removed a box")
	}
	if gb, err := m.ClaimForGrant(context.Background(), dir, self); err != nil || gb.Why != "" {
		t.Fatalf("the grant removes an idle box: %+v %v", gb, err)
	}
	if !f.wasStopped(sh) {
		t.Fatal("the idle box was not removed")
	}
	// One that cannot be removed blocks.
	sh2, _, err := wrapPlain(m, dir, "sh-2")
	if err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(sh2)
	f.mu.Lock()
	f.stopFails = 1
	f.mu.Unlock()
	if gb, err := m.ClaimForGrant(context.Background(), dir, self); err != nil || gb.Why == "" {
		t.Fatalf("an idle box that could not be removed must block: %+v %v", gb, err)
	}
}

func wrapPlain(m *Manager, dir, sid string) (string, []string, error) {
	argv, _, name, err := m.Wrap(context.Background(), dir, sid, BoxKey{}, []string{"sh"}, nil, nil)
	return name, argv, err
}

// The race (#325): a spawn and a grant into one folder at once must not both
// succeed. A spawn that passed its check before the grant's hold was visible
// is still starting its box under opMu; ClaimForGrant waits for it and then
// sees the box.
func TestClaimForGrantWaitsForASpawnInFlight(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	dir := t.TempDir()
	self, err := wrapIn(m, dir, "elev-1", true)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.runHook = func(args []string) (string, bool, error) {
		if args[0] == "run" {
			once.Do(func() { close(entered); <-release })
		}
		return "", false, nil
	}
	spawned := make(chan error, 1)
	var shell string
	go func() {
		var err error
		shell, _, err = wrapPlain(m, dir, "sh-1")
		spawned <- err
	}()
	<-entered // the spawn passed its check and is in `docker run`
	h.set("elev-1", `session "deploy" (elev-1) is opening a write window`)
	claimed := make(chan GrantBlock, 1)
	go func() {
		gb, err := m.ClaimForGrant(context.Background(), dir, self)
		if err != nil {
			t.Error(err)
		}
		claimed <- gb
	}()
	select {
	case gb := <-claimed:
		t.Fatalf("the grant's check ran while a spawn was starting its box: %+v", gb)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-spawned; err != nil {
		t.Fatal(err)
	}
	if gb := <-claimed; gb.Box != shell {
		t.Fatalf("the grant must see the shell's box %s: %+v", shell, gb)
	}
}

// The same race, run many times both ways: whatever the interleaving, a grant
// that passed (hold set first, ClaimForGrant clear) never has a spawn that
// succeeded next to it.
func TestSpawnAndGrantNeverBothSucceed(t *testing.T) {
	for i := 0; i < 50; i++ {
		m, f := boundMgr(t)
		h := newHoldSet(m)
		dir := t.TempDir()
		self, err := wrapIn(m, dir, "elev-1", true)
		if err != nil {
			t.Fatal(err)
		}
		f.runHook = func([]string) (string, bool, error) { time.Sleep(time.Millisecond); return "", false, nil }
		var spawnedOK atomic.Int32
		var granted atomic.Bool
		var wg sync.WaitGroup
		for j := 0; j < 4; j++ {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				if _, _, err := wrapPlain(m, dir, "sh-"+string(rune('a'+j))); err == nil {
					spawnedOK.Add(1)
				} else if !errors.Is(err, ErrWorkspaceHeld) {
					t.Error(err)
				}
			}(j)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.set("elev-1", "opening a write window") // the broker's hold, before its check
			gb, err := m.ClaimForGrant(context.Background(), dir, self)
			if err != nil {
				t.Error(err)
				return
			}
			if gb.Why == "" {
				granted.Store(true)
				return
			}
			h.set("elev-1", "") // refused: the hold goes
		}()
		wg.Wait()
		if granted.Load() && spawnedOK.Load() > 0 {
			t.Fatalf("round %d: a grant passed and %d spawn(s) succeeded into the folder", i, spawnedOK.Load())
		}
	}
}

// #333: an exclusive box is removed as soon as its session ends (exit, Kill,
// Restart), but write credentials it was given may stay valid: the folder stays
// closed to other boxes while the hook still holds that session, and opens once
// it does not. Restart's replacement is a new elevatable session in the folder.
func TestEndedSessionKeepsItsFolderHeld(t *testing.T) {
	for _, next := range []struct {
		name string
		do   func(m *Manager, dir string) error
	}{
		{"kill then a shell", func(m *Manager, dir string) error { _, _, err := wrapPlain(m, dir, "sh-1"); return err }},
		{"restart's replacement", func(m *Manager, dir string) error { _, err := wrapIn(m, dir, "elev-2", true); return err }},
	} {
		t.Run(next.name, func(t *testing.T) {
			m, f := boundMgr(t)
			h := newHoldSet(m)
			dir := t.TempDir()
			sub := filepath.Join(dir, "sub")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			name, err := wrapIn(m, dir, "elev-1", true)
			if err != nil {
				t.Fatal(err)
			}
			why := `session elev-1 dropped its write window, but the write credentials it was given stay valid until 15:04`
			h.set("elev-1", why)
			m.ReleaseBox(name) // the session ended: its box goes at once
			waitFor(t, 2*time.Second, func() bool { return f.wasStopped(name) })
			waitFor(t, 2*time.Second, func() bool {
				m.mu.Lock()
				defer m.mu.Unlock()
				return !m.exclusive[name]
			})
			runs := f.runs()
			err = next.do(m, dir)
			if !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), why) {
				t.Fatalf("want a refusal naming the ended session's credentials, got %v", err)
			}
			if _, err := wrapIn(m, sub, "plain-1", false); !errors.Is(err, ErrWorkspaceHeld) {
				t.Fatalf("a subfolder: %v", err)
			}
			if f.runs() != runs {
				t.Fatal("a box was started in the held folder")
			}
			if _, err := wrapIn(m, t.TempDir(), "plain-2", false); err != nil {
				t.Fatalf("an unrelated folder is fine: %v", err)
			}
			h.set("elev-1", "") // the credentials expired
			if err := next.do(m, dir); err != nil {
				t.Fatalf("the folder opens once the hold ends: %v", err)
			}
			m.mu.Lock()
			n := len(m.ended)
			m.mu.Unlock()
			if n != 0 {
				t.Fatalf("an ended hold was kept: %d", n)
			}
		})
	}
}

// A session that holds nothing when its box goes leaves nothing behind.
func TestEndedSessionWithoutAHoldLeavesNothing(t *testing.T) {
	m, f := boundMgr(t)
	newHoldSet(m)
	dir := t.TempDir()
	name, err := wrapIn(m, dir, "elev-1", true)
	if err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(name)
	waitFor(t, 2*time.Second, func() bool { return f.wasStopped(name) })
	waitFor(t, 2*time.Second, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.exclusive[name] && len(m.ended) == 0
	})
	if _, _, err := wrapPlain(m, dir, "sh-1"); err != nil {
		t.Fatal(err)
	}
}

// An ended hold is pruned when the next box goes, not only by a spawn into its
// folder: it cannot pile up.
func TestEndedHoldsArePrunedOnTheNextRemoval(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	a, err := wrapIn(m, t.TempDir(), "elev-1", true)
	if err != nil {
		t.Fatal(err)
	}
	h.set("elev-1", "held")
	m.ReleaseBox(a)
	waitFor(t, 2*time.Second, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.ended) == 1
	})
	h.set("elev-1", "")
	b, err := wrapIn(m, t.TempDir(), "elev-2", true)
	if err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(b)
	waitFor(t, 2*time.Second, func() bool { return f.wasStopped(b) })
	waitFor(t, 2*time.Second, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.ended) == 0
	})
}

// A box adopted after a restart had no workspace recorded by this process: the
// hold its session leaves when the box goes covers the folder its label names.
func TestAdoptedBoxLeavesItsFolderHeld(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	dir := t.TempDir()
	real, _ := filepath.EvalSymlinks(dir)
	f.mu.Lock()
	f.running["ab-box-adopted"] = true
	f.labels["ab-box-adopted"] = map[string]string{LabelWorkspace: real, LabelInstance: "TEST", LabelExclusive: "1", LabelClaims: "1"}
	f.mu.Unlock()
	m.AdoptBox("ab-box-adopted")
	m.AdoptExclusive("ab-box-adopted", "old-1")
	h.set("old-1", `session old-1 was running when CuliBox restarted`)
	m.ReleaseBox("ab-box-adopted")
	waitFor(t, 2*time.Second, func() bool { return f.wasStopped("ab-box-adopted") })
	waitFor(t, 2*time.Second, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.exclusive["ab-box-adopted"]
	})
	if _, _, err := wrapPlain(m, dir, "sh-1"); !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), "restarted") {
		t.Fatalf("the adopted box's folder: %v", err)
	}
	h.mu.Lock()
	at := h.adopted["old-1"]
	h.mu.Unlock()
	if at.IsZero() {
		t.Fatal("the hook was not told the ended box had been adopted")
	}
	if _, _, err := wrapPlain(m, t.TempDir(), "sh-2"); err != nil {
		t.Fatalf("another folder: %v", err)
	}
}

// releasedUntimed is the state of an exclusive box whose session was released
// but whose idle stop has not run yet: no session counted, no timer.
func releasedUntimed(m *Manager, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.active, name)
	if t, ok := m.timers[name]; ok {
		t.Stop()
		delete(m.timers, name)
	}
}

// The other two ways an exclusive box goes besides its idle stop leave the
// same hold (#333): a spawn's claimCheck removing it as idle, and the sweep.
func TestEveryRemovalOfAnExclusiveBoxLeavesItsHold(t *testing.T) {
	for _, way := range []struct {
		name   string
		remove func(m *Manager, name string)
	}{
		{"spawn removes it as idle", func(m *Manager, name string) {}}, // the refused spawn below does it
		{"sweep", func(m *Manager, name string) {
			if _, err := m.Sweep(context.Background(), map[string]int{}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(way.name, func(t *testing.T) {
			m, f := boundMgr(t)
			h := newHoldSet(m)
			dir := t.TempDir()
			name, err := wrapIn(m, dir, "elev-1", true)
			if err != nil {
				t.Fatal(err)
			}
			h.set("elev-1", "held by elev-1")
			releasedUntimed(m, name)
			way.remove(m, name)
			_, _, err = wrapPlain(m, dir, "sh-1")
			if !f.wasStopped(name) {
				t.Fatal("the idle exclusive box was not removed")
			}
			if !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), "held by elev-1") {
				t.Fatalf("want a refusal naming the ended session, got %v", err)
			}
			if _, _, err := wrapPlain(m, dir, "sh-2"); !errors.Is(err, ErrWorkspaceHeld) {
				t.Fatalf("the hold outlives the box: %v", err)
			}
		})
	}
}

// Boot reaps an exclusive box whose session did not survive: write credentials
// it was given before the restart may still be valid, so its folder is held as
// an adopted box's would be (#333).
func TestReconcileLeavesAHoldForAReapedExclusiveBox(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	dir := t.TempDir()
	real, _ := filepath.EvalSymlinks(dir)
	f.mu.Lock()
	f.existing = append(f.existing, "ab-box-orphan", "ab-box-plain")
	f.running["ab-box-orphan"], f.running["ab-box-plain"] = true, true
	f.labels["ab-box-orphan"] = map[string]string{LabelWorkspace: real, LabelInstance: "TEST", LabelExclusive: "1", LabelClaims: "1"}
	other := t.TempDir()
	realOther, _ := filepath.EvalSymlinks(other)
	f.labels["ab-box-plain"] = map[string]string{LabelWorkspace: realOther, LabelInstance: "TEST", LabelClaims: "1"}
	f.mu.Unlock()
	h.set("", "a session was running when CuliBox restarted")
	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.wasStopped("ab-box-orphan") {
		t.Fatal("the orphan was not reaped")
	}
	if _, _, err := wrapPlain(m, dir, "sh-1"); !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), "restarted") {
		t.Fatalf("the reaped exclusive box's folder: %v", err)
	}
	h.mu.Lock()
	at := h.adopted[""]
	h.mu.Unlock()
	if at.IsZero() {
		t.Fatal("the hook was not told when the reaped box's hold started")
	}
	if _, _, err := wrapPlain(m, other, "sh-2"); err != nil {
		t.Fatalf("a reaped plain box holds nothing: %v", err)
	}
	h.set("", "")
	if _, _, err := wrapPlain(m, dir, "sh-3"); err != nil {
		t.Fatalf("the hold ends with the hook's: %v", err)
	}
}

// At boot Reconcile runs before the broker installs the hook: the reaped box's
// folder is held by itself, for a credential's life, until the hook answers.
func TestBootHoldWithoutAHookYet(t *testing.T) {
	m, f := boundMgr(t)
	dir := t.TempDir()
	real, _ := filepath.EvalSymlinks(dir)
	f.mu.Lock()
	f.existing = append(f.existing, "ab-box-orphan")
	f.running["ab-box-orphan"] = true
	f.labels["ab-box-orphan"] = map[string]string{LabelWorkspace: real, LabelInstance: "TEST", LabelExclusive: "1", LabelClaims: "1"}
	f.mu.Unlock()
	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := wrapPlain(m, dir, "sh-1"); !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), "restarted") {
		t.Fatalf("no hook yet: %v", err)
	}
	if _, _, err := wrapPlain(m, t.TempDir(), "sh-2"); err != nil {
		t.Fatalf("another folder: %v", err)
	}
	m.mu.Lock()
	e := m.ended["ab-box-orphan"]
	e.adoptedAt = e.adoptedAt.Add(-bootHoldFor) // a credential's life has passed
	m.ended["ab-box-orphan"] = e
	m.mu.Unlock()
	if _, _, err := wrapPlain(m, dir, "sh-3"); err != nil {
		t.Fatalf("the boot hold is bounded: %v", err)
	}
	m.mu.Lock()
	n := len(m.ended)
	m.mu.Unlock()
	if n != 0 {
		t.Fatalf("an expired boot hold was kept: %d", n)
	}
}

// An adopted box whose folder cannot be read when it goes holds every folder
// (fail closed), and the refusal says so instead of naming the spawn's folder
// as the one held.
func TestEndedHoldOfAnUnreadableFolderHoldsEveryFolder(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	f.mu.Lock()
	f.running["ab-box-adopted"] = true
	f.labels["ab-box-adopted"] = map[string]string{LabelInstance: "TEST", LabelExclusive: "1", LabelClaims: "1"} // no workspace label
	f.mu.Unlock()
	m.AdoptBox("ab-box-adopted")
	m.AdoptExclusive("ab-box-adopted", "old-1")
	h.set("old-1", `session old-1 was running when CuliBox restarted`)
	m.ReleaseBox("ab-box-adopted")
	waitFor(t, 2*time.Second, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.exclusive["ab-box-adopted"]
	})
	dir := t.TempDir()
	_, _, err := wrapPlain(m, dir, "sh-1")
	if !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), "could not read its folder") {
		t.Fatalf("want a refusal saying the folder is unknown, got %v", err)
	}
	real, _ := filepath.EvalSymlinks(dir)
	if strings.Contains(err.Error(), real) {
		t.Fatalf("the refusal must not name the spawn's folder as the held one: %v", err)
	}
}

// A grant waiting on a slow box operation gives up with its context.
func TestClaimForGrantHonoursItsContext(t *testing.T) {
	m, _ := boundMgr(t)
	dir := t.TempDir()
	m.opMu.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := m.ClaimForGrant(ctx, dir, "ab-box-self")
	m.opMu.Unlock()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want the context's error, got %v", err)
	}
	// The abandoned wait gives the lock back: a later spawn is not stuck.
	done := make(chan error, 1)
	go func() { _, err := wrapIn(m, dir, "plain-1", false); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("opMu was not given back after an abandoned grant check")
	}
}

// orphanBox puts a running box of this instance in dir that no session of this
// process owns: what is left when boot Reconcile did not run (Docker down or
// slow at boot) after a restart killed its session (#333, host review).
func orphanBox(t *testing.T, f *fakeClient, name, dir string, exclusive bool) {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{LabelWorkspace: real, LabelInstance: "TEST", LabelClaims: "1"}
	if exclusive {
		labels[LabelExclusive] = "1"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.existing = append(f.existing, name)
	f.running[name] = true
	f.labels[name] = labels
}

// An orphan with no owner, removed after boot by a spawn's check or by the
// sweep, holds its folder like a box reaped at boot when its label says it was
// exclusive, counted from this process's start; a plain orphan holds nothing.
func TestOrphanWithNoOwnerKeepsAHold(t *testing.T) {
	ways := []struct {
		name   string
		remove func(t *testing.T, m *Manager)
	}{
		{"spawn removes it as idle", func(t *testing.T, m *Manager) {}}, // the spawn below does it
		{"sweep", func(t *testing.T, m *Manager) {
			if _, err := m.Sweep(context.Background(), map[string]int{}); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, way := range ways {
		t.Run("exclusive/"+way.name, func(t *testing.T) {
			m, f := boundMgr(t)
			h := newHoldSet(m)
			dir := t.TempDir()
			orphanBox(t, f, "ab-box-orphan", dir, true)
			h.set("", "a session was running when CuliBox restarted")
			way.remove(t, m)
			_, _, err := wrapPlain(m, dir, "sh-1")
			if !f.wasStopped("ab-box-orphan") {
				t.Fatal("the orphan was not removed")
			}
			if !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), "restarted") {
				t.Fatalf("the orphan's folder: %v", err)
			}
			h.mu.Lock()
			at := h.adopted[""]
			h.mu.Unlock()
			if !at.Equal(m.started) {
				t.Fatalf("the hold counts from %v, want this process's start %v", at, m.started)
			}
			if _, _, err := wrapPlain(m, t.TempDir(), "sh-2"); err != nil {
				t.Fatalf("another folder: %v", err)
			}
			h.set("", "")
			if _, _, err := wrapPlain(m, dir, "sh-3"); err != nil {
				t.Fatalf("the hold ends with the hook's: %v", err)
			}
		})
		t.Run("plain/"+way.name, func(t *testing.T) {
			m, f := boundMgr(t)
			h := newHoldSet(m)
			dir := t.TempDir()
			orphanBox(t, f, "ab-box-orphan", dir, false)
			h.set("", "a session was running when CuliBox restarted")
			way.remove(t, m)
			if way.name == "sweep" && !f.wasStopped("ab-box-orphan") {
				t.Fatal("the sweep did not remove the plain orphan")
			}
			if _, _, err := wrapPlain(m, dir, "sh-1"); err != nil {
				t.Fatalf("a plain orphan holds nothing: %v", err)
			}
			m.mu.Lock()
			n := len(m.ended)
			m.mu.Unlock()
			if n != 0 {
				t.Fatalf("a plain orphan left %d ended hold(s)", n)
			}
		})
	}
}

// With no hook yet, the orphan's hold is the box layer's own boot hold, bounded
// by this process's start: once a credential's life has passed since then,
// nothing minted before the restart can still be valid, so nothing is held.
func TestOrphanWithNoOwnerHoldIsBoundedByStart(t *testing.T) {
	m, f := boundMgr(t)
	dir := t.TempDir()
	orphanBox(t, f, "ab-box-orphan", dir, true)
	if _, _, err := wrapPlain(m, dir, "sh-1"); !errors.Is(err, ErrWorkspaceHeld) {
		t.Fatalf("just after start: %v", err)
	}
	m2, f2 := boundMgr(t)
	m2.started = time.Now().Add(-bootHoldFor - time.Minute)
	dir2 := t.TempDir()
	orphanBox(t, f2, "ab-box-orphan", dir2, true)
	if _, _, err := wrapPlain(m2, dir2, "sh-1"); err != nil {
		t.Fatalf("a credential's life after start: %v", err)
	}
}

// keepEndedHold for a box with no owner: a label that cannot be read holds every
// folder (fail closed); a box docker no longer lists holds nothing.
func TestKeepEndedHoldWithNoOwner(t *testing.T) {
	m, f := boundMgr(t)
	f.mu.Lock()
	f.listErr = errors.New("daemon is restarting")
	f.mu.Unlock()
	m.opMu.Lock()
	m.keepEndedHold(context.Background(), "ab-box-orphan")
	m.opMu.Unlock()
	m.mu.Lock()
	e, ok := m.ended["ab-box-orphan"]
	m.mu.Unlock()
	if !ok || e.ws != "" || !e.boot || !e.adoptedAt.Equal(m.started) {
		t.Fatalf("unreadable label: ended = %+v, %v; want a boot hold over every folder from start", e, ok)
	}

	m2, _ := boundMgr(t)
	m2.opMu.Lock()
	m2.keepEndedHold(context.Background(), "ab-box-gone")
	m2.opMu.Unlock()
	m2.mu.Lock()
	n := len(m2.ended)
	m2.mu.Unlock()
	if n != 0 {
		t.Fatalf("a box docker does not list left %d hold(s)", n)
	}
}

// An idle stop whose removal fails keeps the box's owner, and a later removal
// keeps the owner's hold: it is never overwritten by an orphan's boot hold,
// which ends a credential's life after start while the session's window may
// still be open (#333, review of the no-owner fix).
func TestFailedIdleStopKeepsTheOwnersHold(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	dir := t.TempDir()
	name, err := wrapIn(m, dir, "elev-1", true)
	if err != nil {
		t.Fatal(err)
	}
	h.set("elev-1", "held by elev-1")
	releasedUntimed(m, name)
	m.started = time.Now().Add(-bootHoldFor - time.Minute) // a boot hold would be over
	f.mu.Lock()
	f.stopFails = 1
	f.mu.Unlock()
	m.stopIfIdle(name)
	f.mu.Lock()
	still := f.running[name]
	f.mu.Unlock()
	if !still {
		t.Fatal("the failed stop removed the box")
	}
	m.mu.Lock()
	owner := m.owner[name]
	m.mu.Unlock()
	if owner != "elev-1" {
		t.Fatalf("after a failed stop the owner is %q, want elev-1 kept for the next removal", owner)
	}
	if _, err := m.Sweep(context.Background(), map[string]int{}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	still = f.running[name]
	f.mu.Unlock()
	if still {
		t.Fatal("the sweep did not remove the box")
	}
	m.mu.Lock()
	e := m.ended[name]
	m.mu.Unlock()
	if e.sid != "elev-1" || e.boot {
		t.Fatalf("ended hold = %+v, want the owner's", e)
	}
	if _, _, err := wrapPlain(m, dir, "sh-1"); !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), "held by elev-1") {
		t.Fatalf("want the owner's hold, got %v", err)
	}
}

// keepEndedHold never replaces a hold already recorded for the box.
func TestKeepEndedHoldDoesNotOverwrite(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	h.set("elev-1", "held by elev-1")
	dir := t.TempDir()
	orphanBox(t, f, "ab-box-orphan", dir, true)
	m.mu.Lock()
	m.ended["ab-box-orphan"] = endedHold{sid: "elev-1", ws: "/w"}
	m.mu.Unlock()
	m.opMu.Lock()
	m.keepEndedHold(context.Background(), "ab-box-orphan")
	m.opMu.Unlock()
	m.mu.Lock()
	e := m.ended["ab-box-orphan"]
	m.mu.Unlock()
	if e.sid != "elev-1" || e.boot {
		t.Fatalf("ended hold = %+v, want the one already recorded", e)
	}
}

// #360: a Host session with a write window (or credentials still valid after
// it) closes its folder to boxes of this instance, as an exclusive box's
// window does. The refusals are the box cases' own sentences.
func TestHostHoldClosesTheFolderToBoxes(t *testing.T) {
	m, f := boundMgr(t)
	newHoldSet(m)
	dir, other := t.TempDir(), t.TempDir()
	real, _ := filepath.EvalSymlinks(dir)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	const why = `session "h" (h-1) has a write window open until 15:04`
	var mu sync.Mutex
	var holds []HostHold
	set := func(h ...HostHold) { mu.Lock(); holds = h; mu.Unlock() }
	m.SetHostHolds(func() []HostHold { mu.Lock(); defer mu.Unlock(); return append([]HostHold(nil), holds...) })

	set(HostHold{Workspace: real, Why: why})
	runs := f.runs()
	want := ErrWorkspaceHeld.Error() + ": " + real + " is closed to other boxes while a session in it can write to AWS: " + why +
		". Wait for it to end (or drop the window in that session), or use a separate folder or worktree."
	for _, sp := range []struct {
		name string
		do   func() error
	}{
		{"plain", func() error { _, _, err := wrapPlain(m, dir, "sh-1"); return err }},
		{"elevatable", func() error { _, err := wrapIn(m, dir, "elev-1", true); return err }},
	} {
		if err := sp.do(); err == nil || err.Error() != want {
			t.Fatalf("%s: %v\nwant %s", sp.name, err, want)
		}
	}
	if _, err := wrapIn(m, sub, "plain-1", false); !errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), why) {
		t.Fatalf("a subfolder: %v", err)
	}
	if f.runs() != runs {
		t.Fatal("a box was started in the held folder")
	}
	if _, err := wrapIn(m, other, "plain-2", false); err != nil {
		t.Fatalf("another folder: %v", err)
	}
	// An ended Host session whose credentials stay valid: the ended-hold sentence.
	set(HostHold{Workspace: real, Why: why, Ended: true})
	_, _, err := wrapPlain(m, dir, "sh-2")
	want = ErrWorkspaceHeld.Error() + ": " + real + " is closed to other boxes until write credentials of a session that has ended expire: " + why +
		". Wait until then (drop the window first if that session is still listed), or use a separate folder or worktree."
	if err == nil || err.Error() != want {
		t.Fatalf("ended: %v\nwant %s", err, want)
	}
	set() // the hold is over
	if _, _, err := wrapPlain(m, dir, "sh-3"); err != nil {
		t.Fatalf("after the hold: %v", err)
	}
}

// A Host session in Desk (#404) asks ClaimForGrant for Desk's folder with no
// box of its own: an idle box whose workspace holds that folder is removed
// first, one with a live session blocks and is named, and one that cannot be
// removed blocks.
func TestClaimForDeskFolderRemovesAnIdleBoxThatHoldsIt(t *testing.T) {
	m, f := boundMgr(t)
	ws := t.TempDir()
	desk := filepath.Join(ws, "culibox")
	if err := os.Mkdir(desk, 0o700); err != nil {
		t.Fatal(err)
	}
	live, _, err := wrapPlain(m, ws, "sh-1")
	if err != nil {
		t.Fatal(err)
	}
	if gb, err := m.ClaimForGrant(context.Background(), desk, ""); err != nil || gb.Box != live || gb.Why == "" || gb.Stopping {
		t.Fatalf("a live box over a workspace that holds the folder blocks: %+v %v", gb, err)
	}
	m.ReleaseBox(live) // its last session ended: the box idles for the TTL
	f.mu.Lock()
	f.stopFails = 1
	f.mu.Unlock()
	if gb, err := m.ClaimForGrant(context.Background(), desk, ""); err != nil || gb.Why == "" || !gb.Stopping || gb.Box != "" {
		t.Fatalf("an idle box that cannot be removed blocks, marked Stopping: %+v %v", gb, err)
	}
	if gb, err := m.ClaimForGrant(context.Background(), desk, ""); err != nil || gb.Why != "" {
		t.Fatalf("an idle box is removed and does not block: %+v %v", gb, err)
	}
	if !f.wasStopped(live) {
		t.Fatal("the idle box over the folder was not removed")
	}
}

// ClaimCovering (#404) is the Host session's side of the Desk hold: a box matters
// when it can write the Host folder, that is its workspace is the folder or a
// parent of it. A box below the folder is not asked about (git in the folder
// never walks into it). ClaimForGrant keeps the write window's both-ways match.
func coverTree(t *testing.T) (ws, sub, deeper string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws = filepath.Join(root, "ws")
	sub = filepath.Join(ws, "sub")
	deeper = filepath.Join(sub, "deeper")
	if err := os.MkdirAll(deeper, 0o755); err != nil {
		t.Fatal(err)
	}
	return ws, sub, deeper
}

func TestClaimCoveringRemovesAnIdleBoxAtOrAboveTheFolder(t *testing.T) {
	m, f := boundMgr(t)
	ws, sub, _ := coverTree(t)
	for _, c := range []struct{ name, boxDir string }{{"at the folder", sub}, {"above the folder", ws}} {
		t.Run(c.name, func(t *testing.T) {
			name, _, err := wrapPlain(m, c.boxDir, "sh-"+c.name)
			if err != nil {
				t.Fatal(err)
			}
			m.ReleaseBox(name) // idle for the TTL
			if gb, err := m.ClaimCovering(context.Background(), sub, ""); err != nil || gb.Why != "" {
				t.Fatalf("an idle box that can be removed does not block: %+v %v", gb, err)
			}
			if !f.wasStopped(name) {
				t.Fatal("the idle box was not removed")
			}
		})
	}
}

func TestClaimCoveringIgnoresABoxBelowTheFolder(t *testing.T) {
	m, f := boundMgr(t)
	_, sub, deeper := coverTree(t)
	live, _, err := wrapPlain(m, deeper, "sh-live")
	if err != nil {
		t.Fatal(err)
	}
	if gb, err := m.ClaimCovering(context.Background(), sub, ""); err != nil || gb.Why != "" || gb.Box != "" {
		t.Fatalf("a live box below the folder blocks: %+v %v", gb, err)
	}
	m.ReleaseBox(live)
	if gb, err := m.ClaimCovering(context.Background(), sub, ""); err != nil || gb.Why != "" {
		t.Fatalf("an idle box below the folder blocks: %+v %v", gb, err)
	}
	if f.wasStopped(live) {
		t.Fatal("a box below the folder was removed")
	}
}

// The write window's claim keeps matching both ways: a window covers everything
// below its folder, so a live box below blocks it, and an idle one is removed.
func TestClaimForGrantStillMatchesABoxBelow(t *testing.T) {
	m, f := boundMgr(t)
	_, sub, deeper := coverTree(t)
	live, _, err := wrapPlain(m, deeper, "sh-live")
	if err != nil {
		t.Fatal(err)
	}
	if gb, err := m.ClaimForGrant(context.Background(), sub, ""); err != nil || gb.Box != live || gb.Why == "" {
		t.Fatalf("a live box below blocks the grant: %+v %v", gb, err)
	}
	m.ReleaseBox(live)
	if gb, err := m.ClaimForGrant(context.Background(), sub, ""); err != nil || gb.Why != "" || !f.wasStopped(live) {
		t.Fatalf("the grant removes an idle box below: %+v %v", gb, err)
	}
}

func TestClaimCoveringRefusesWhatCannotBeStopped(t *testing.T) {
	m, f := boundMgr(t)
	ws, sub, _ := coverTree(t)
	// A live box above the folder.
	live, _, err := wrapPlain(m, ws, "sh-live")
	if err != nil {
		t.Fatal(err)
	}
	if gb, err := m.ClaimCovering(context.Background(), sub, ""); err != nil || gb.Box != live || gb.Why == "" || gb.Stopping {
		t.Fatalf("a live box above blocks and is named: %+v %v", gb, err)
	}
	// An idle one that cannot be removed.
	m.ReleaseBox(live)
	f.mu.Lock()
	f.stopFails = 1
	f.mu.Unlock()
	if gb, err := m.ClaimCovering(context.Background(), sub, ""); err != nil || gb.Why == "" || !gb.Stopping {
		t.Fatalf("an idle box that cannot be removed blocks, Stopping: %+v %v", gb, err)
	}
	if gb, err := m.ClaimCovering(context.Background(), sub, ""); err != nil || gb.Why != "" {
		t.Fatalf("removed on the next try: %+v %v", gb, err)
	}
	// Another instance's box above, an unreadable row, a box with no workspace label.
	for _, c := range []struct {
		name string
		row  BoxInfo
	}{
		{"another instance", BoxInfo{Name: "ab-other", State: "running", Workspace: ws, Instance: "OTHER", Claims: true}},
		{"an unreadable row", BoxInfo{Name: "ab-odd", State: "running", Workspace: "/elsewhere", Unreadable: true}},
		{"no workspace label", BoxInfo{Name: "ab-nolabel", State: "running", Instance: "OTHER", Claims: true}},
	} {
		f.mu.Lock()
		f.others = []BoxInfo{c.row}
		f.mu.Unlock()
		if gb, err := m.ClaimCovering(context.Background(), sub, ""); err != nil || gb.Why == "" || gb.Stopping || gb.Box != "" {
			t.Fatalf("%s must block: %+v %v", c.name, gb, err)
		}
	}
	// Another instance's box below the folder does not.
	f.mu.Lock()
	f.others = []BoxInfo{{Name: "ab-other", State: "running", Workspace: filepath.Join(sub, "deeper"), Instance: "OTHER", Claims: true}}
	f.mu.Unlock()
	if gb, err := m.ClaimCovering(context.Background(), sub, ""); err != nil || gb.Why != "" {
		t.Fatalf("another instance's box below the folder blocks: %+v %v", gb, err)
	}
}

// A folder that does not exist yet is claimed through its nearest folder that
// does, so a box over a parent is still found; the match is not an error.
func TestClaimCoveringFolderNotMadeYet(t *testing.T) {
	m, _ := boundMgr(t)
	ws, sub, _ := coverTree(t)
	live, _, err := wrapPlain(m, ws, "sh-live")
	if err != nil {
		t.Fatal(err)
	}
	gb, err := m.ClaimCovering(context.Background(), filepath.Join(sub, "new", "x"), "")
	if err != nil || gb.Box != live {
		t.Fatalf("a folder not made yet: %+v %v", gb, err)
	}
}

// The host's case (#404): a box over Desk/sub can swap any name in Desk/sub, so a
// Host start through a link there is exposed to it although the link leads to
// Desk/other. ClaimCovering judges the folder by the walk that resolves it
// (WalkPath): an idle box over a folder the walk looks a name up in is stopped,
// a live one refuses. That covers the link spelled in the path and a chain whose
// middle link sits in Desk/sub, which neither spelling shows. A link elsewhere to
// the same folder, Desk itself and Desk/other leave the box alone.
func TestClaimCoveringThroughALinkInABoxFolder(t *testing.T) {
	dp, sub, other := linkWalkTree(t)
	symlink(t, other, filepath.Join(sub, "link"))                // Desk/sub/link -> Desk/other
	symlink(t, filepath.Join(sub, "y2"), filepath.Join(dp, "x")) // Desk/x -> Desk/sub/y2
	symlink(t, other, filepath.Join(sub, "y2"))                  //   -> Desk/other
	symlink(t, other, filepath.Join(dp, "plain"))                // Desk/plain -> Desk/other
	deskLink := filepath.Join(filepath.Dir(dp), "desklink")      // Desk's own path through a link
	symlink(t, dp, deskLink)
	for _, c := range []struct {
		name    string
		cwd     string
		also    []string
		stopped bool
	}{
		{"a link in the box folder", filepath.Join(sub, "link"), nil, true},
		{"a chain through a link in the box folder", filepath.Join(dp, "x"), nil, true},
		{"another spelling through a link in the box folder", other, []string{filepath.Join(sub, "link")}, true},
		{"a folder not made yet through the chain", filepath.Join(dp, "x", "new"), nil, true},
		{"Desk's own path through a link", filepath.Join(deskLink, "sub", "link"), nil, true},
		{"a link outside the box folder", filepath.Join(dp, "plain"), nil, false},
		{"where the link leads", other, nil, false},
		{"Desk itself", dp, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, f := boundMgr(t)
			name, _, err := wrapPlain(m, sub, "sh-sub")
			if err != nil {
				t.Fatal(err)
			}
			if c.stopped {
				// Live: it refuses, and is named.
				if gb, err := m.ClaimCovering(context.Background(), c.cwd, "", c.also...); err != nil || gb.Box != name || gb.Why == "" {
					t.Fatalf("a live box over Desk/sub does not refuse: %+v %v", gb, err)
				}
			}
			m.ReleaseBox(name) // idle for the TTL
			gb, err := m.ClaimCovering(context.Background(), c.cwd, "", c.also...)
			if err != nil || gb.Why != "" || gb.Box != "" {
				t.Fatalf("an idle box that can be removed blocks: %+v %v", gb, err)
			}
			if got := f.wasStopped(name); got != c.stopped {
				t.Fatalf("idle box over Desk/sub stopped = %v, want %v", got, c.stopped)
			}
		})
	}
}

// A walk that cannot finish (a link loop) is an error, never "nothing in the way":
// where the Host session would start cannot be told.
func TestClaimCoveringFailsClosedOnALinkLoop(t *testing.T) {
	m, f := boundMgr(t)
	dp, sub, _ := linkWalkTree(t)
	symlink(t, filepath.Join(dp, "b"), filepath.Join(dp, "a"))
	symlink(t, filepath.Join(dp, "a"), filepath.Join(dp, "b"))
	name, _, err := wrapPlain(m, sub, "sh-sub")
	if err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(name)
	for _, c := range []struct{ cwd, also string }{{filepath.Join(dp, "a"), ""}, {dp, filepath.Join(dp, "a", "x")}} {
		var also []string
		if c.also != "" {
			also = []string{c.also}
		}
		if _, err := m.ClaimCovering(context.Background(), c.cwd, "", also...); !errors.Is(err, syscall.ELOOP) {
			t.Fatalf("ClaimCovering(%q, also %q) err = %v, want ELOOP", c.cwd, c.also, err)
		}
	}
	if f.wasStopped(name) {
		t.Fatal("a box was stopped on a walk that did not finish")
	}
}

// The darwin fold is a parameter of the matcher, so Linux pins it.
func TestWorkspaceCoversFold(t *testing.T) {
	for _, c := range []struct {
		ws, folder string
		fold, want bool
	}{
		{"/h/Desk/sub", "/h/Desk/sub", false, true},
		{"/h/Desk/sub", "/h/Desk/sub/deeper", false, true},
		{"/h/Desk", "/h/Desk/sub", false, true},
		{"/h/Desk/sub/deeper", "/h/Desk/sub", false, false},
		{"/h/desk/SUB", "/h/Desk/sub", false, false},
		{"/h/desk/SUB", "/h/Desk/sub", true, true},
		{"/h/desk/SUB", "/h/Desk/sub/deeper", true, true},
		{"/h/desk/SUB/deeper", "/h/Desk/sub", true, false},
		{"/h/Desk/sub-2", "/h/Desk/sub", true, false},
	} {
		if got := workspaceCovers(c.ws, c.folder, c.fold); got != c.want {
			t.Errorf("workspaceCovers(%q, %q, fold=%v) = %v, want %v", c.ws, c.folder, c.fold, got, c.want)
		}
	}
}

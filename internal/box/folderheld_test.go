package box

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// heldUntil fails unless err refuses a held folder, with this end (zero: none).
func heldUntil(t *testing.T, what string, err error, until time.Time) {
	t.Helper()
	if !errors.Is(err, ErrWorkspaceHeld) {
		t.Fatalf("%s: %v, want the folder held", what, err)
	}
	var h *HeldError
	if got := errors.As(err, &h); got != !until.IsZero() || got && !h.Until.Equal(until) {
		t.Fatalf("%s: %#v, want its end at %v", what, err, until)
	}
}

// #495: a spawn that has a copy to make first asks before it, and the answer is that
// of the check that counts.
func TestFolderHeldSaysWhatTheSpawnWouldSay(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	dir, other := t.TempDir(), t.TempDir()
	ctx := context.Background()
	ask := func(d string) error { return m.FolderHeld(ctx, d, false) }
	if _, err := wrapIn(m, dir, "elev-1", true); err != nil {
		t.Fatal(err)
	}
	if err := ask(dir); err != nil {
		t.Fatalf("no window is open: %v", err)
	}
	end := time.Now().Add(7 * time.Minute)
	h.set("elev-1", "session elev-1 has a write window open until 14:32")
	heldUntil(t, "a window", ask(dir), time.Time{})
	h.setUntil("elev-1", "session elev-1 dropped its write window", end)
	heldUntil(t, "a dropped one", ask(dir), end)
	_, err := wrapIn(m, dir, "plain-1", false)
	heldUntil(t, "the spawn itself", err, end)
	if err := ask(other); err != nil {
		t.Fatalf("another folder: %v", err)
	}

	// Its session ended: the box is idle, and stays. Only the spawn removes it.
	name := m.mustLastExclusive(t)
	m.mu.Lock()
	m.active[name] = 0
	m.mu.Unlock()
	heldUntil(t, "an idle box", ask(dir), end)
	h.set("elev-1", "")
	if err := ask(dir); err != nil {
		t.Fatalf("an idle box that holds nothing: %v", err)
	}
	if f.wasStopped(name) {
		t.Fatal("asking removed the box")
	}
}

// A box reaped at a restart holds the folder of a copy that is not made yet too, when
// its own folder could not be read.
func TestFolderHeldAfterARestart(t *testing.T) {
	m, _ := boundMgr(t)
	h := newHoldSet(m)
	dir, end := t.TempDir(), time.Now().Add(16*time.Minute)
	m.mu.Lock()
	m.ended["ab-box-old"] = endedHold{ws: dir, adoptedAt: time.Now(), boot: true}
	m.mu.Unlock()
	h.setUntil("", "a session was running when CuliBox restarted", end)
	ctx := context.Background()
	heldUntil(t, "its folder", m.FolderHeld(ctx, dir, false), end)
	fresh := filepath.Join(t.TempDir(), "copy", "not-made")
	if err := m.FolderHeld(ctx, fresh, false); err != nil {
		t.Fatalf("another folder: %v", err)
	}
	m.mu.Lock()
	m.ended["ab-box-old"] = endedHold{adoptedAt: time.Now(), boot: true}
	m.mu.Unlock()
	heldUntil(t, "a folder nobody knows", m.FolderHeld(ctx, fresh, false), end)
	h.set("", "")
	if err := m.FolderHeld(ctx, dir, false); err != nil {
		t.Fatalf("the record is clear: %v", err)
	}
	m.mu.Lock()
	left := len(m.ended)
	m.mu.Unlock()
	if left != 0 {
		t.Fatal("a hold nobody holds is still listed")
	}
	if _, err := wrapIn(m, dir, "plain-1", false); err != nil {
		t.Fatal(err)
	}
}

// Without a hook (the broker did not start) the box layer holds by itself.
func TestFolderHeldWithoutAHook(t *testing.T) {
	m, _ := boundMgr(t)
	dir, at := t.TempDir(), time.Now()
	m.mu.Lock()
	m.ended["ab-box-old"] = endedHold{ws: dir, adoptedAt: at, boot: true}
	m.mu.Unlock()
	heldUntil(t, "no hook", m.FolderHeld(context.Background(), dir, false), at.Add(bootHoldFor))
}

// Who waits for the end of a hold must not be refused by the next one then: of several
// the one that ends last is given, and one with no end before all of them.
func TestTheLastHoldToEndIsGiven(t *testing.T) {
	m, _ := boundMgr(t)
	h := newHoldSet(m)
	dir, now := t.TempDir(), time.Now()
	m.mu.Lock()
	for _, sid := range []string{"a", "b", "c"} {
		m.ended["ab-box-"+sid] = endedHold{sid: sid, ws: dir}
	}
	m.mu.Unlock()
	for sid, d := range map[string]time.Duration{"a": 3, "b": 9, "c": 5} {
		h.setUntil(sid, "session "+sid+" holds", now.Add(d*time.Minute))
	}
	for range 20 { // the holds are in a map
		err := m.FolderHeld(context.Background(), dir, false)
		heldUntil(t, "three", err, now.Add(9*time.Minute))
		if !strings.Contains(err.Error(), "session b") {
			t.Fatal(err)
		}
	}
	h.setUntil("a", "session a has a write window open", time.Time{})
	for range 20 {
		heldUntil(t, "one has no end", m.FolderHeld(context.Background(), dir, false), time.Time{})
	}
	m.SetHostHolds(func() []HostHold {
		return []HostHold{{Workspace: dir, Why: "session h ended", Until: now.Add(12 * time.Minute), Ended: true}}
	})
	h.set("a", "")
	heldUntil(t, "a Host session", m.FolderHeld(context.Background(), dir, false), now.Add(12*time.Minute))
}

// A box that can write and that nobody can name (the cleanup at the start did not run)
// leaves a hold when the spawn removes it: said before the copy is touched too.
func TestFolderHeldByABoxOfNobody(t *testing.T) {
	for name, hooked := range map[string]bool{"asks the hook": true, "without a hook": false} {
		t.Run(name, func(t *testing.T) {
			m, f := boundMgr(t)
			dir, end := t.TempDir(), m.started.Add(bootHoldFor)
			if hooked {
				end = time.Now().Add(9 * time.Minute)
				newHoldSet(m).setUntil("", "a session was running when CuliBox restarted", end)
			}
			if _, err := wrapIn(m, dir, "elev-1", true); err != nil {
				t.Fatal(err)
			}
			box := m.mustLastExclusive(t)
			m.mu.Lock()
			m.active[box] = 0
			delete(m.owner, box)
			m.mu.Unlock()
			ctx := context.Background()
			heldUntil(t, "before the spawn", m.FolderHeld(ctx, dir, false), end)
			if f.wasStopped(box) {
				t.Fatal("asking removed the box")
			}
			_, err := wrapIn(m, dir, "plain-1", false)
			heldUntil(t, "the spawn itself", err, end)
		})
	}
}

// Long after the start such a box holds nothing: a credential's life has passed.
func TestABoxOfNobodyHoldsNothingLater(t *testing.T) {
	m, _ := boundMgr(t)
	newHoldSet(m).setUntil("", "a session was running when CuliBox restarted", time.Now().Add(time.Minute))
	dir := t.TempDir()
	if _, err := wrapIn(m, dir, "elev-1", true); err != nil {
		t.Fatal(err)
	}
	box := m.mustLastExclusive(t)
	m.mu.Lock()
	m.active[box], m.started = 0, time.Now().Add(-bootHoldFor)
	delete(m.owner, box)
	m.mu.Unlock()
	if err := m.FolderHeld(context.Background(), dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := wrapIn(m, dir, "plain-1", false); err != nil {
		t.Fatal(err)
	}
}

// Once a refusal stands, the spawn removes no idle box any more: it would be for nothing.
func TestARefusedSpawnLeavesIdleBoxes(t *testing.T) {
	m, f := boundMgr(t)
	h := newHoldSet(m)
	dir, end := t.TempDir(), time.Now().Add(5*time.Minute)
	if _, err := wrapIn(m, dir, "elev-1", true); err != nil {
		t.Fatal(err)
	}
	held := m.mustLastExclusive(t)
	if _, err := wrapIn(m, dir, "elev-2", true); err != nil {
		t.Fatal(err)
	}
	idle := m.mustLastExclusive(t)
	m.mu.Lock()
	m.active[idle] = 0
	m.mu.Unlock()
	f.mu.Lock()
	f.existing = []string{held, idle} // docker's order: the one that refuses comes first
	f.mu.Unlock()
	h.setUntil("elev-1", "session elev-1 dropped its write window", end)
	_, err := wrapIn(m, dir, "plain-1", false)
	heldUntil(t, "the spawn", err, end)
	if f.wasStopped(idle) {
		t.Fatal("removed an idle box for a spawn that was refused already")
	}
}

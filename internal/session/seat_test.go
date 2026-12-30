package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/launcher"
)

// The seat of a session: its first id and start time, handed on to each one that
// takes its place, so the shells beside it and a page know which that is (#495).

func shellUnder(t *testing.T, m *Manager, parent string) *Session {
	t.Helper()
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "bash", Cwd: t.TempDir(), ParentID: parent})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	return s
}

// moved fails unless shell, which still runs as it did, belongs to ns.
func moved(t *testing.T, m *Manager, shell, ns *Session) {
	t.Helper()
	got, ok := infoByID(m)[shell.ID]
	if !ok || got.Exited {
		t.Fatalf("the shell does not run on: %+v", got)
	}
	in := ns.Info()
	if got.ParentID != ns.ID || got.ParentSeat != in.Seat || in.Seat == "" {
		t.Fatalf("the shell is under %q (%q), want %q (%q)", got.ParentID, got.ParentSeat, ns.ID, in.Seat)
	}
}

func TestSeatStaysOverRestarts(t *testing.T) {
	l := &ctlLauncher{argv: []string{"sh", "-c", "exit 0"}, bin: "/usr/bin/bash"}
	m, path := newCtlManager(t, l)
	s := exitedSession(t, m, launcher.SpawnSpec{Agent: "bash", Cwd: t.TempDir()})
	seat := s.Info().Seat
	if want := fmt.Sprintf("%s@%d", s.ID, s.Created.UnixMilli()); seat != want {
		t.Fatalf("seat of a first start = %q, want %q", seat, want)
	}
	for range 2 {
		ns, err := m.Restart(s.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		waitStatus(t, ns, statusExited, 5*time.Second)
		if got := ns.Info().Seat; got != seat || ns.ID == s.ID {
			t.Fatalf("%s has seat %q, want %q handed on to a new id", ns.ID, got, seat)
		}
		if md := sidecarEntry(t, path, ns.ID); md.Seat != seat {
			t.Fatalf("recorded seat %q, want %q", md.Seat, seat)
		}
		s = ns
	}
	other := exitedSession(t, m, launcher.SpawnSpec{Agent: "bash", Cwd: t.TempDir()})
	if other.Info().Seat == seat {
		t.Fatal("two sessions on one seat")
	}
}

// A record from before seats has the seat its session would have had.
func TestSeatOfAnOldRecord(t *testing.T) {
	at := time.UnixMilli(1767022290433)
	fb := newFakeBackend()
	fb.seedLive("claude-1")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: "/w", Created: at},
		"claude-2": {Agent: "claude", Cwd: "/w", Created: at.Add(time.Second)},
	})
	m := newReconcileManager(t, fb, path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-1") })
	got := infoByID(m)
	if got["claude-1"].Seat != "claude-1@1767022290433" || got["claude-2"].Seat != "claude-2@1767022291433" {
		t.Fatalf("seats %q (runs), %q (stopped)", got["claude-1"].Seat, got["claude-2"].Seat)
	}
}

// The agent ended by itself, its shell runs on: Restart brings the shell along.
func TestRunningShellMovesWithAnEndedParent(t *testing.T) {
	l := &ctlLauncher{argv: []string{"sleep", "30"}, bin: "/usr/bin/bash"}
	m, path := newCtlManager(t, l)
	parent, err := m.Spawn(launcher.SpawnSpec{Agent: "bash", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	shell := shellUnder(t, m, parent.ID)
	_ = parent.signal(9)
	waitStatus(t, parent, statusExited, 5*time.Second)
	ns, err := m.Restart(parent.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(ns.ID) })
	moved(t, m, shell, ns)
	if md := sidecarEntry(t, path, shell.ID); md.ParentID != ns.ID || md.ParentSeat != ns.Info().Seat {
		t.Fatalf("recorded under %q (%q)", md.ParentID, md.ParentSeat)
	}
}

// The update ended the agent and the start said no; the Restart after it is an
// ordinary one.
func TestShellMovesAfterAFailedUpdate(t *testing.T) {
	r := updateRig(t)
	shell := shellUnder(t, r.m, r.s.ID)
	works := r.m.launcher
	r.m.launcher = noStartLauncher{r.l}
	if _, _, err := r.m.UpdateAgent(r.s.ID, ""); err == nil {
		t.Fatal("setup: the start did not fail")
	}
	r.m.launcher = works
	ns, err := r.m.Restart(r.s.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	moved(t, r.m, shell, ns)
}

type noStartLauncher struct{ *signInLauncher }

func (noStartLauncher) SpawnRefusal() error { return errors.New("not now") }

// deafKill is a backend whose agent for s does not listen: it ends later, by itself.
type deafKill struct{ *pidKill }

func (b deafKill) Kill(id string) error {
	if id == b.s.ID && !b.s.Exited() {
		return nil
	}
	return b.pidKill.Kill(id)
}

// A slow agent (seen on a Mac): the update gives up waiting, the agent ends a
// little later, and the person presses Restart.
func TestShellMovesAfterASlowUpdate(t *testing.T) {
	wait := endForSwitch
	endForSwitch = 50 * time.Millisecond
	t.Cleanup(func() { endForSwitch = wait })
	r := updateRig(t)
	shell := shellUnder(t, r.m, r.s.ID)
	r.m.backend = deafKill{r.m.backend.(*pidKill)}
	if _, _, err := r.m.UpdateAgent(r.s.ID, ""); !errors.Is(err, ErrAgentNotEnded) {
		t.Fatalf("err %v, want ErrAgentNotEnded", err)
	}
	if got := infoByID(r.m)[shell.ID]; got.ParentID != r.s.ID {
		t.Fatalf("the shell left its session before that was replaced: %q", got.ParentID)
	}
	_ = r.s.signal(9)
	waitStatus(t, r.s, statusExited, 5*time.Second)
	ns, err := r.m.Restart(r.s.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	moved(t, r.m, shell, ns)
}

// A past conversation resumed with a form takes the seat of the ended row it replaces.
func TestFormResumeTakesTheSeat(t *testing.T) {
	tiers(t, func(t *testing.T, r *listRig) {
		old := r.begin(t, "auto", givenID)
		id := old.givenID
		r.file(t, id, r.cwd, "", time.Now())
		seat := old.Info().Seat
		shell, err := r.m.Spawn(launcher.SpawnSpec{Agent: old.Agent, Cwd: r.cwd, Runtime: old.Runtime, HostDropsAck: true, ParentID: old.ID})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.m.Kill(shell.ID) })
		ends(t, old)
		ns := r.goesOn(t, old.place(), id, &PastChoice{HostDropsAck: true})
		if _, there := r.m.Get(old.ID); there {
			t.Fatal("setup: the row was not replaced")
		}
		if got := ns.Info().Seat; got != seat {
			t.Fatalf("seat %q, want %q", got, seat)
		}
		moved(t, r.m, shell, ns)
	})
}

// Whoever reads the list while sessions restart sees each shell under a session of
// that same list, and one session on a seat. Run with -race.
func TestNoListWithoutTheParent(t *testing.T) {
	const families = 3
	recs := map[string]sessionMeta{}
	fb := newFakeBackend()
	for i := 1; i <= families; i++ {
		at := time.Now().Add(-time.Hour * time.Duration(i))
		p, live, dead := fmt.Sprintf("claude-%d", i), fmt.Sprintf("bash-%d", i), fmt.Sprintf("bash-%d", i+families)
		recs[p] = sessionMeta{Agent: "claude", Cwd: t.TempDir(), Created: at}
		recs[live] = sessionMeta{Agent: "bash", Cwd: t.TempDir(), Created: at.Add(time.Minute), ParentID: p}
		recs[dead] = sessionMeta{Agent: "bash", Cwd: t.TempDir(), Created: at.Add(2 * time.Minute), ParentID: p}
		fb.seedLive(live)
	}
	path := writeSidecar(t, t.TempDir(), recs)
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
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var bad []string
	check := func(where string, list map[string]Info) {
		seats := map[string]string{}
		for id, in := range list {
			if o := seats[in.Seat]; o != "" {
				bad = append(bad, fmt.Sprintf("%s: %s and %s on seat %s", where, id, o, in.Seat))
			}
			seats[in.Seat] = id
			if in.Agent != "bash" {
				continue
			}
			if p, ok := list[in.ParentID]; !ok || in.ParentSeat != "" && in.ParentSeat != p.Seat {
				bad = append(bad, fmt.Sprintf("%s: shell %s without its parent %q", where, id, in.ParentID))
			}
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			check("list", infoByID(m))
			// The record on disk is what the next CuliBox starts from.
			var disk map[string]sessionMeta
			if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &disk) == nil {
				rows := map[string]Info{}
				for id, md := range disk {
					rows[id] = Info{Agent: md.Agent, ParentID: md.ParentID, ParentSeat: md.ParentSeat, Seat: metaSeat(md, id)}
				}
				check("record", rows)
			}
		}
	}()
	if _, err := m.ReopenStopped(""); err != nil {
		t.Fatal(err)
	}
	waitReopenDone(t, m)
	close(stop)
	wg.Wait()
	if len(bad) > 0 {
		t.Fatalf("%d times, first: %s", len(bad), bad[0])
	}
	if st := m.ReopenState(); st.Reopened != 2*families || st.Failed != 0 {
		t.Fatalf("reopened %+v", st)
	}
}

// A shell that is being started while its session is replaced belongs to the new one:
// the page asked for it by the old id.
func TestShellStartedDuringTheHandover(t *testing.T) {
	l := &ctlLauncher{argv: []string{"sleep", "30"}, bin: "/usr/bin/bash"}
	m, _ := newCtlManager(t, l)
	parent, err := m.Spawn(launcher.SpawnSpec{Agent: "bash", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	seat := parent.Info().Seat
	_ = parent.signal(9)
	waitStatus(t, parent, statusExited, 5*time.Second)
	ns, err := m.Restart(parent.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(ns.ID) })
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "bash", Cwd: t.TempDir(), ParentID: parent.ID, ParentSeat: seat})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	moved(t, m, s, ns)
}

// A number that is used again is another session: it gets no shell that is not its own.
func TestReusedNumberIsNoParent(t *testing.T) {
	now := time.Now()
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: now.Add(-time.Minute)},
		"bash-1":   {Agent: "bash", Cwd: t.TempDir(), Created: now, ParentID: "claude-1", ParentSeat: "claude-1@5"},
	})
	m := newReconcileManager(t, newFakeBackend(), path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if got := infoByID(m)["bash-1"]; got.ParentID != "" || got.ParentSeat != "" || got.RestartBlocked != "" {
		t.Fatalf("the shell of another session: %+v", got)
	}
}

// An ended session whose agent may still run in its box keeps its record without a
// row. When its agent turns out to run after all it is a session of its own again,
// not a second one on the seat it gave away.
func TestLeftSessionThatRunsHasItsOwnSeat(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	fb := newFakeBackend()
	fb.seedLive("claude-1")
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: "/w", Created: at, Left: true},
		"claude-2": {Agent: "claude", Cwd: "/w", Created: at.Add(time.Minute), Seat: seatOf("claude-1", at)},
	})
	m := newReconcileManager(t, fb, path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("claude-1") })
	got := infoByID(m)
	if len(got) != 2 || got["claude-1"].Seat == got["claude-2"].Seat || got["claude-2"].Seat != seatOf("claude-1", at) {
		t.Fatalf("%q and %q", got["claude-1"].Seat, got["claude-2"].Seat)
	}
}

// Its session is started again once more while the shells beside it are still being
// reopened: the rest of them belong to the last one.
func TestShellReopenedUnderASessionReplacedMeanwhile(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
		"claude-1": {Agent: "claude", Cwd: t.TempDir(), Created: at},
		"bash-1":   {Agent: "bash", Cwd: t.TempDir(), Created: at.Add(time.Minute), ParentID: "claude-1", ParentSeat: seatOf("claude-1", at)},
	})
	m := newReconcileManager(t, newFakeBackend(), path)
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	first, sh := m.sessions["claude-1"], m.sessions["bash-1"]
	m.mu.Unlock()
	busy := func(on bool) { sh.mu.Lock(); sh.restarting = on; sh.mu.Unlock() }
	busy(true) // its turn has not come yet
	ns, err := m.Restart("claude-1", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(ns.ID) })
	busy(false)
	s, err := m.restart("bash-1", first, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	moved(t, m, s, ns)
}

// A shell's record written just after its session was replaced names the old one, which
// is gone or is kept without a row: the next start finds the session by the seat.
func TestRecordThatMissedTheHandover(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	seat := seatOf("claude-1", at)
	for _, left := range []string{"claude-0", "claude-1"} {
		fb := newFakeBackend()
		fb.seedLive("bash-1")
		path := writeSidecar(t, t.TempDir(), map[string]sessionMeta{
			left:       {Agent: "claude", Cwd: "/w", Created: at, Seat: seat, Left: true},
			"claude-2": {Agent: "claude", Cwd: "/w", Created: at.Add(time.Minute), Seat: seat},
			"bash-1":   {Agent: "bash", Cwd: "/w", Created: at.Add(time.Second), ParentID: "claude-1", ParentSeat: seat},
		})
		m := newReconcileManager(t, fb, path)
		if err := m.Reconcile(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill("bash-1") })
		if got := infoByID(m)["bash-1"]; got.ParentID != "claude-2" || got.ParentSeat != seat {
			t.Fatalf("%s left: the shell is under %q (%q)", left, got.ParentID, got.ParentSeat)
		}
		if md := sidecarEntry(t, path, "bash-1"); md.ParentID != "claude-2" {
			t.Fatalf("%s left: recorded under %q", left, md.ParentID)
		}
	}
}

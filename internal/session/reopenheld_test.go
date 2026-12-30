package session

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/launcher"
)

// heldLauncher refuses a start in a folder that is closed, as the box layer does.
type heldLauncher struct {
	reopenLauncher
	hmu   *sync.Mutex
	until map[string]time.Time // folder -> the end of its hold; the zero time: it has none
}

func newHeldLauncher() heldLauncher {
	return heldLauncher{reopenLauncher: newReopenLauncher(), hmu: &sync.Mutex{}, until: map[string]time.Time{}}
}

func (l heldLauncher) hold(dir string, until time.Time) {
	l.hmu.Lock()
	defer l.hmu.Unlock()
	l.until[dir] = until
}

func (l heldLauncher) Build(spec launcher.SpawnSpec) ([]string, []string, error) {
	l.hmu.Lock()
	until, held := l.until[spec.Cwd]
	l.hmu.Unlock()
	if held && (until.IsZero() || time.Now().Before(until)) {
		_, _, _ = l.reopenLauncher.Build(spec)
		return nil, nil, box.HeldUntil(fmt.Errorf("%w: closed", box.ErrWorkspaceHeld), until)
	}
	return l.reopenLauncher.Build(spec)
}

// oneAgent polls until the session of dir runs, and is one.
func oneAgent(t *testing.T, m *Manager, dir string) Info {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var got []Info
		for _, in := range m.List() {
			if in.Cwd == dir {
				got = append(got, in)
			}
		}
		if len(got) == 1 && !got[0].Stopped {
			return got[0]
		}
		if time.Now().After(end) {
			t.Fatalf("sessions of %s: %+v", dir, got)
		}
	}
}

// #495: a session whose folder is closed until write credentials expire opens by
// itself then. The person has asked for it already.
func TestAHeldSessionOpensByItself(t *testing.T) {
	l, metas := newHeldLauncher(), map[string]sessionMeta{}
	metas, _ = threeStopped(t)
	m := reopenManager(t, l, metas)
	dir := metas["claude-1"].Cwd
	at := time.Now().Add(400 * time.Millisecond)
	l.hold(dir, at)
	if _, err := m.ReopenStopped("web"); err != nil {
		t.Fatal(err)
	}
	// It is not a failure, and its shell was not tried.
	if st := waitReopenDone(t, m); st != (ReopenStatus{Total: 3, Reopened: 2, Waiting: 1}) {
		t.Fatalf("state = %+v", st)
	}
	in := infoByID(m)["claude-1"]
	if !in.Stopped || in.Reopening || !in.ReopenAt.Equal(at) || !errors.Is(in.ReopenErr, box.ErrWorkspaceHeld) {
		t.Fatalf("the row that waits = %+v", in)
	}
	got := oneAgent(t, m, dir)
	if time.Now().Before(at) || !got.ReopenAt.IsZero() || got.ReopenErr != nil {
		t.Fatalf("opened %v early: %+v", time.Until(at), got)
	}
	// In its own place on the page, and its shell came back with it.
	if in.Seat == "" || got.Seat != in.Seat {
		t.Fatalf("seat %q, was %q", got.Seat, in.Seat)
	}
	if sh := oneAgent(t, m, metas["bash-1"].Cwd); sh.ParentID != got.ID || sh.ParentSeat != in.Seat {
		t.Fatalf("shell = %+v, want it under %s", sh, got.ID)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(m.List()); n != 4 {
		t.Fatalf("%d sessions, want 4", n)
	}
}

// While the shells of a session come back they say so: no page offers to reopen them.
func TestShellsThatComeBackSaySo(t *testing.T) {
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	m := reopenManager(t, l, metas)
	shell := metas["bash-1"].Cwd
	l.slow(300 * time.Millisecond)
	done := make(chan error, 1)
	go func() { _, err := m.Restart("claude-1", "web"); done <- err }()
	for end := time.Now().Add(5 * time.Second); !slices.Contains(l.builds(), shell); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the shell was not started")
		}
	}
	if in := infoByID(m)["bash-1"]; !in.Stopped || !in.Reopening {
		t.Fatalf("a shell that comes back: %+v", in)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	oneAgent(t, m, shell)
}

// Only the folder of its shell is closed: the session opens, and the shell waits
// under it and then opens under it.
func TestAHeldShellOpensUnderTheNewSession(t *testing.T) {
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	m := reopenManager(t, l, metas)
	at := time.Now().Add(500 * time.Millisecond)
	l.hold(metas["bash-1"].Cwd, at)
	if _, err := m.ReopenStopped("web"); err != nil {
		t.Fatal(err)
	}
	if st := waitReopenDone(t, m); st != (ReopenStatus{Total: 4, Reopened: 3, Waiting: 1}) {
		t.Fatalf("state = %+v", st)
	}
	parent := oneAgent(t, m, metas["claude-1"].Cwd)
	if in := infoByID(m)["bash-1"]; !in.Stopped || !in.ReopenAt.Equal(at) || in.ParentID != parent.ID {
		t.Fatalf("the shell that waits = %+v, want it under %s", in, parent.ID)
	}
	if sh := oneAgent(t, m, metas["bash-1"].Cwd); time.Now().Before(at) || sh.ParentID != parent.ID || sh.ParentSeat != parent.Seat {
		t.Fatalf("shell = %+v, want it under %s", sh, parent.ID)
	}
}

func TestAHoldThatIsNotOverIsWaitedForAgain(t *testing.T) {
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	m := reopenManager(t, l, metas)
	dir := metas["claude-2"].Cwd
	first, second := time.Now().Add(300*time.Millisecond), time.Now().Add(900*time.Millisecond)
	l.hold(dir, first)
	var waits *ReopenWaitError
	if _, err := m.Restart("claude-2", "web"); !errors.As(err, &waits) || !waits.At.Equal(first) || !errors.Is(err, box.ErrWorkspaceHeld) {
		t.Fatalf("Restart: %v, want it to wait until %v", err, first)
	}
	l.hold(dir, second) // another session dropped its window meanwhile
	time.Sleep(time.Until(first.Add(200 * time.Millisecond)))
	if in := infoByID(m)["claude-2"]; !in.Stopped || !in.ReopenAt.Equal(second) {
		t.Fatalf("after the first end: %+v", in)
	}
	oneAgent(t, m, dir)
	if time.Now().Before(second) {
		t.Fatal("opened before the second end")
	}
}

func TestWhatDoesNotWait(t *testing.T) {
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	over := time.Now().Add(-time.Minute)
	metas["claude-4"] = sessionMeta{Agent: "claude", Cwd: t.TempDir(), Created: over.Add(-time.Hour), EndedAt: &over}
	m := reopenManager(t, l, metas)
	soon := time.Now().Add(300 * time.Millisecond)

	// Ended by the person while it waits: gone.
	ended := metas["claude-1"].Cwd
	l.hold(ended, soon)
	if _, err := m.Restart("claude-1", "web"); err == nil {
		t.Fatal("started in a held folder")
	}
	if err := m.Kill("claude-1"); err != nil {
		t.Fatal(err)
	}
	// Opened by hand once the folder is free: one session.
	byHand := metas["claude-2"].Cwd
	l.hold(byHand, soon)
	if _, err := m.Restart("claude-2", "web"); err == nil {
		t.Fatal("started in a held folder")
	}
	l.hold(byHand, time.Now().Add(-time.Second))
	if _, err := m.Restart("claude-2", "web"); err != nil {
		t.Fatal(err)
	}
	// A window is open in the folder: nobody knows until when.
	open := metas["claude-3"].Cwd
	l.hold(open, time.Time{})
	if _, err := m.Restart("claude-3", "web"); errors.As(err, new(*ReopenWaitError)) || !errors.Is(err, box.ErrWorkspaceHeld) {
		t.Fatalf("Restart = %v", err)
	}
	// A session that ended by itself, and was not stopped: the person asked for it now.
	l.hold(metas["claude-4"].Cwd, soon)
	if _, err := m.Restart("claude-4", "web"); errors.As(err, new(*ReopenWaitError)) || !errors.Is(err, box.ErrWorkspaceHeld) {
		t.Fatalf("Restart of an ended one = %v", err)
	}
	// New session: the person is there, and decides.
	if _, err := m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: open}); errors.As(err, new(*ReopenWaitError)) || err == nil {
		t.Fatalf("Spawn = %v", err)
	}
	before := len(l.builds())
	time.Sleep(time.Until(soon.Add(300 * time.Millisecond)))
	if n := len(l.builds()); n != before {
		t.Fatalf("%d more starts", n-before)
	}
	oneAgent(t, m, byHand)
	for _, in := range m.List() {
		if in.Cwd == ended || !in.ReopenAt.IsZero() {
			t.Errorf("%+v", in)
		}
	}
}

// The person ends a row while it is being started again, which can take minutes and,
// when it opens by itself, happens with nobody there: no agent runs afterwards.
func TestEndedWhileItIsStartedAgain(t *testing.T) {
	for name, start := range map[string]func(m *Manager) error{
		"Restart":    func(m *Manager) error { _, err := m.Restart("claude-1", "web"); return err },
		"Reopen all": func(m *Manager) error { _, err := m.ReopenStopped("web"); return err },
		"by itself":  nil,
	} {
		t.Run(name, func(t *testing.T) {
			l := newHeldLauncher()
			l.gate = make(chan struct{})
			metas, _ := threeStopped(t)
			m := reopenManager(t, l, metas)
			dir := metas["claude-1"].Cwd
			if start == nil {
				l.hold(dir, time.Now().Add(200*time.Millisecond))
				close(l.gate)
				if _, err := m.Restart("claude-1", "web"); err == nil {
					t.Fatal("started in a held folder")
				}
				l.slow(500 * time.Millisecond)
				time.Sleep(450 * time.Millisecond)
				start = func(*Manager) error { return nil }
			}
			err := make(chan error, 1)
			go func() { err <- start(m) }()
			for end := time.Now().Add(5 * time.Second); len(l.builds()) == 0; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("not started")
				}
			}
			if kerr := m.Kill("claude-1"); kerr != nil {
				t.Fatal(kerr)
			}
			if name != "by itself" {
				close(l.gate)
			}
			if got := <-err; name == "Restart" && !errors.Is(got, ErrNoSession) {
				t.Fatalf("Restart = %v, want ErrNoSession", got)
			}
			if name == "Reopen all" {
				waitReopenDone(t, m)
			}
			time.Sleep(700 * time.Millisecond)
			for _, in := range m.List() {
				if in.Cwd == dir {
					t.Errorf("there after it was ended: %+v", in)
				}
				if in.Cwd == metas["bash-1"].Cwd && !in.Stopped {
					t.Errorf("its shell was started: %+v", in)
				}
			}
		})
	}
}

// Ending a session takes its time (the agent in the box first), and the wait can be over
// in the middle of it.
func TestTheWaitIsOverWhileItIsEnded(t *testing.T) {
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	m := reopenManager(t, l, metas)
	dir, at := metas["claude-2"].Cwd, time.Now().Add(300*time.Millisecond)
	l.hold(dir, at)
	if _, err := m.Restart("claude-2", "web"); err == nil {
		t.Fatal("started in a held folder")
	}
	m.mu.Lock()
	s := m.sessions["claude-2"]
	m.mu.Unlock()
	s.markEnded() // KillAs, before it has ended the agent
	if in := infoByID(m)["claude-2"]; !in.ReopenAt.IsZero() {
		t.Fatalf("still says that it opens by itself: %+v", in)
	}
	time.Sleep(time.Until(at.Add(200 * time.Millisecond)))
	m.reopenHeld("claude-2", s, "web", at) // a timer that fired just before
	if _, err := m.Restart("claude-2", "web"); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Restart = %v, want ErrNoSession", err)
	}
	if n := len(l.builds()); n != 1 {
		t.Fatalf("%d starts, want the refused one only", n)
	}
}

// The page leaves out of its banner what opens by itself, also while it does.
func TestARowThatOpensByItselfSaysSoToTheEnd(t *testing.T) {
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	m := reopenManager(t, l, metas)
	dir, at := metas["claude-2"].Cwd, time.Now().Add(200*time.Millisecond)
	l.hold(dir, at)
	if _, err := m.Restart("claude-2", "web"); err == nil {
		t.Fatal("started in a held folder")
	}
	l.slow(400 * time.Millisecond)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		in := infoByID(m)["claude-2"]
		if in.Reopening {
			if !in.ReopenAt.Equal(at) || in.ReopenErr != nil {
				t.Fatalf("while it opens: %+v", in)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal("does not open")
		}
	}
	// A run of "Reopen all" that a person starts counts it like any other row.
	oneAgent(t, m, dir)
}

// A machine that slept: the hold and its timer did not go on meanwhile, the clock on the
// wall did. The row says when it is over by that clock.
func TestWallEnd(t *testing.T) {
	now := time.Now()
	at := now.Add(10 * time.Minute)
	if got := wallEnd(at, now.Add(time.Minute), 9*time.Minute); got != at {
		t.Errorf("no sleep: %v, want %v", got, at)
	}
	if got := wallEnd(at, now.Add(5*time.Minute), 9*time.Minute); got.Sub(now.Add(14*time.Minute)).Abs() > time.Second {
		t.Errorf("four minutes of sleep: %v, want %v", got, now.Add(14*time.Minute))
	}
	if got := wallEnd(at, now.Add(11*time.Minute), -time.Minute); got != at {
		t.Errorf("over: %v, want %v", got, at)
	}
}

// The wait looks at the clock on the way: after a sleep a timer alone would come late.
func TestTheWaitGoesInSteps(t *testing.T) {
	old := reopenHeldStep
	reopenHeldStep = 50 * time.Millisecond
	t.Cleanup(func() { reopenHeldStep = old })
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	m := reopenManager(t, l, metas)
	dir, at := metas["claude-2"].Cwd, time.Now().Add(400*time.Millisecond)
	l.hold(dir, at)
	if _, err := m.Restart("claude-2", "web"); err == nil {
		t.Fatal("started in a held folder")
	}
	time.Sleep(200 * time.Millisecond)
	if in := infoByID(m)["claude-2"]; in.Reopening || !in.ReopenAt.Equal(at) || len(l.builds()) != 1 {
		t.Fatalf("half way: %+v, %d starts", in, len(l.builds()))
	}
	oneAgent(t, m, dir)
	if n := len(l.builds()); n != 2 || time.Now().Before(at) {
		t.Fatalf("%d starts, want the refused one and one more", n)
	}
}

func TestReopenAllWhileOneWaitsStartsItOnce(t *testing.T) {
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	m := reopenManager(t, l, metas)
	dir := metas["claude-3"].Cwd
	at := time.Now().Add(400 * time.Millisecond)
	l.hold(dir, at)
	for range 2 {
		if _, err := m.ReopenStopped("web"); err != nil {
			t.Fatal(err)
		}
		// The run has it now: a page counts it with the others.
		if in := infoByID(m)["claude-3"]; in.Reopening && !in.ReopenAt.IsZero() {
			t.Fatalf("in the run and waiting: %+v", in)
		}
		if st := waitReopenDone(t, m); st.Waiting != 1 || st.Failed != 0 {
			t.Fatalf("state = %+v", st)
		}
	}
	oneAgent(t, m, dir)
	time.Sleep(100 * time.Millisecond)
	oneAgent(t, m, dir)
	starts := 0
	for _, b := range l.builds() {
		if b == dir {
			starts++
		}
	}
	if starts != 3 { // refused twice, started once
		t.Fatalf("%d tries, want 3", starts)
	}
}

// When the wait is over the start can fail for another reason: a failed row like any
// other, which opens by itself no more.
func TestAWaitThatEndsInAFailure(t *testing.T) {
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	m := reopenManager(t, l, metas)
	at := time.Now().Add(200 * time.Millisecond)
	l.hold(metas["claude-2"].Cwd, at)
	if _, err := m.Restart("claude-2", "web"); err == nil {
		t.Fatal("started in a held folder")
	}
	l.failing("claude")
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		in := infoByID(m)["claude-2"]
		if in.ReopenErr != nil && !errors.Is(in.ReopenErr, box.ErrWorkspaceHeld) {
			if !in.ReopenAt.IsZero() || in.Reopening || !in.Stopped {
				t.Fatalf("%+v", in)
			}
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%+v", in)
		}
	}
}

// A timer that has fired already when the row stops waiting, or waits for another end.
func TestATimerThatComesLateDoesNothing(t *testing.T) {
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	m := reopenManager(t, l, metas)
	dir := metas["claude-2"].Cwd
	at := time.Now().Add(400 * time.Millisecond)
	l.hold(dir, at)
	if _, err := m.Restart("claude-2", "web"); err == nil {
		t.Fatal("started in a held folder")
	}
	l.hold(dir, time.Now().Add(-time.Second))
	m.mu.Lock()
	s := m.sessions["claude-2"]
	m.mu.Unlock()
	m.reopenHeld("claude-2", s, "web", at.Add(-time.Minute))
	if in := infoByID(m)["claude-2"]; !in.Stopped || !in.ReopenAt.Equal(at) {
		t.Fatalf("%+v", in)
	}
	oneAgent(t, m, dir)
	m.reopenHeld("claude-2", s, "web", at) // once more
	if n := len(l.builds()); n != 2 {
		t.Fatalf("%d starts, want 2", n)
	}
}

func TestShutdownOpensNothing(t *testing.T) {
	l := newHeldLauncher()
	metas, _ := threeStopped(t)
	m := reopenManager(t, l, metas)
	at := time.Now().Add(300 * time.Millisecond)
	l.hold(metas["claude-2"].Cwd, at)
	if _, err := m.Restart("claude-2", "web"); err == nil {
		t.Fatal("started in a held folder")
	}
	m.shuttingDown.Store(true)
	time.Sleep(time.Until(at.Add(200 * time.Millisecond)))
	if n := len(l.builds()); n != 1 {
		t.Fatalf("%d tries, want the first only", n)
	}
}

// Sessions that wait for the same moment start two at a time, as Reopen all does.
func TestHeldSessionsStartTwoAtATime(t *testing.T) {
	l := newHeldLauncher()
	metas := map[string]sessionMeta{}
	at := time.Now().Add(500 * time.Millisecond)
	for i := range 6 {
		dir := t.TempDir()
		metas[fmt.Sprintf("claude-%d", i+1)] = sessionMeta{Agent: "claude", Cwd: dir, Created: at.Add(time.Duration(i-60) * time.Minute)}
		l.hold(dir, at)
	}
	m := reopenManager(t, l, metas)
	if _, err := m.ReopenStopped("web"); err != nil {
		t.Fatal(err)
	}
	if st := waitReopenDone(t, m); st != (ReopenStatus{Total: 6, Waiting: 6}) {
		t.Fatalf("state = %+v", st)
	}
	l.slow(30 * time.Millisecond)
	for _, md := range metas {
		oneAgent(t, m, md.Cwd)
	}
	if n := l.peakInFlight(); n > reopenParallel {
		t.Fatalf("%d starts at once, want at most %d", n, reopenParallel)
	}
}

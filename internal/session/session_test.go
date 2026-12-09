package session

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/culiops/culibox/internal/ptyrun"
)

// startProc starts a real process on a PTY and wraps it in a Session (bypassing
// Manager, so Session logic can be tested directly). Hermetic: coreutils only.
func startProc(t *testing.T, ringCap int, name string, args ...string) *Session {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	// Read from before the child starts, as Spawn does: a child that prints and
	// exits at once must not race the pump on macOS (#415).
	ptmx, out, err := ptyrun.Start(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("start pty: %v", err)
	}
	t.Cleanup(func() { _ = ptmx.Close() })
	return newSessionFrom("test-1", "test", "test-1", "", time.Now(), cmd, ptmx, out, ringCap, nil)
}

func readUntil(out <-chan []byte, want string, d time.Duration) (string, bool) {
	var b strings.Builder
	deadline := time.After(d)
	for {
		select {
		case chunk, ok := <-out:
			if !ok {
				return b.String(), strings.Contains(b.String(), want)
			}
			b.Write(chunk)
			if strings.Contains(b.String(), want) {
				return b.String(), true
			}
		case <-deadline:
			return b.String(), false
		}
	}
}

func TestSession_OutputReachesSubscriber(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "printf HELLO; sleep 2")
	out, cancel, _ := s.Subscribe()
	defer cancel()
	if _, ok := readUntil(out, "HELLO", 3*time.Second); !ok {
		t.Fatal("did not receive HELLO")
	}
}

func TestSession_ReplayOnResubscribe(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "printf HELLO; sleep 3")
	out1, cancel1, _ := s.Subscribe()
	if _, ok := readUntil(out1, "HELLO", 3*time.Second); !ok {
		t.Fatal("first subscribe missed HELLO")
	}
	cancel1()
	// A fresh subscriber must replay the ring (HELLO is still buffered).
	out2, cancel2, _ := s.Subscribe()
	defer cancel2()
	if _, ok := readUntil(out2, "HELLO", 2*time.Second); !ok {
		t.Fatal("resubscribe did not replay HELLO")
	}
}

func TestSession_SecondSubscribeCancelsFirst(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "sleep 5")
	out1, _, _ := s.Subscribe()
	out2, cancel2, _ := s.Subscribe()
	defer cancel2()
	// out1 must close (its range ends) without panic.
	select {
	case _, ok := <-out1:
		if ok {
			// may deliver a final chunk before closing; drain to close
			for range out1 {
			}
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first subscription channel was not closed after a second Subscribe")
	}
	_ = out2
}

// drain reads until the channel closes. Bounded on purpose: a regression that
// stops closing it should fail here in seconds with a readable message, not hang
// the package until the test binary's panic timeout.
func drain(t *testing.T, out <-chan []byte, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case _, ok := <-out:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("subscription channel never closed")
		}
	}
}

// The evicted subscriber must be able to say WHY its channel closed: a viewer
// that was taken over has to stop reconnecting, while one whose session ended or
// whose server died must keep its existing behaviour.
func TestSession_SupersededMarksOnlyTheEvictedSubscription(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "sleep 5")
	out1, _, superseded1 := s.Subscribe()
	if superseded1() {
		t.Fatal("a lone subscription reports itself superseded")
	}
	_, cancel2, superseded2 := s.Subscribe()
	defer cancel2()
	drain(t, out1, 2*time.Second)
	if !superseded1() {
		t.Fatal("the evicted subscription does not report superseded")
	}
	if superseded2() {
		t.Fatal("the live subscription reports superseded")
	}
}

// A → B → C: every viewer that was pushed out must know it, not just the last one.
func TestSession_SupersededSurvivesAChainOfSubscribers(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "sleep 5")
	outA, _, supA := s.Subscribe()
	outB, _, supB := s.Subscribe()
	_, cancelC, supC := s.Subscribe()
	defer cancelC()
	drain(t, outA, 2*time.Second)
	drain(t, outB, 2*time.Second)
	if !supA() || !supB() {
		t.Fatalf("evicted subscribers misreport: A=%v B=%v", supA(), supB())
	}
	if supC() {
		t.Fatal("the surviving subscriber reports superseded")
	}
}

func TestSession_CancelIsNotSuperseded(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "sleep 5")
	out, cancel, superseded := s.Subscribe()
	cancel()
	drain(t, out, 2*time.Second)
	if superseded() {
		t.Fatal("a subscription the client cancelled must not read as superseded")
	}
}

// A finished subscription must stay finished. It is no longer the session's
// current one, so a LATER Subscribe must not retro-mark it: a viewer whose
// session merely ended would be told "another tab took over" and — because that
// state deliberately stops reconnecting — would never learn the truth.
func TestSession_ExitIsNotSuperseded(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "printf BYE")
	out, cancel, superseded := s.Subscribe()
	defer cancel()
	drain(t, out, 3*time.Second) // the session exits, closing the channel
	if superseded() {
		t.Fatal("a subscription outliving its session must not read as superseded")
	}
	_, cancel2, _ := s.Subscribe() // someone opens the dead session elsewhere
	defer cancel2()
	if superseded() {
		t.Fatal("a later Subscribe retro-marked an already-finished subscription")
	}
}

func TestSession_CancelledIsNotRetroMarkedSuperseded(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "sleep 5")
	out, cancel, superseded := s.Subscribe()
	cancel()
	drain(t, out, 2*time.Second)
	_, cancel2, _ := s.Subscribe()
	defer cancel2()
	if superseded() {
		t.Fatal("a later Subscribe retro-marked a cancelled subscription")
	}
}

func TestSession_ExitClosesOutAndDone(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "printf BYE")
	out, cancel, _ := s.Subscribe()
	defer cancel()
	got, ok := readUntil(out, "BYE", 3*time.Second)
	if !ok {
		t.Fatalf("missed BYE, got %q", got)
	}
	select {
	case <-s.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done not closed after child exit")
	}
	if !s.Exited() {
		t.Fatal("Exited() should be true")
	}
}

// TestSession_FinalOutputDeliveredBeforeClose guards the review's finding #2:
// a live subscriber must receive the child's final bytes before `out` closes
// (delivery terminates on pump-drained, not merely on process-reaped).
func TestSession_FinalOutputDeliveredBeforeClose(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "printf FINAL_MARKER; exit 0")
	out, cancel, _ := s.Subscribe()
	defer cancel()
	var b strings.Builder
	deadline := time.After(3 * time.Second)
	for {
		select {
		case chunk, ok := <-out:
			if !ok {
				if !strings.Contains(b.String(), "FINAL_MARKER") {
					t.Fatalf("final output lost before close; got %q", b.String())
				}
				return
			}
			b.Write(chunk)
		case <-deadline:
			t.Fatalf("out never closed; got %q", b.String())
		}
	}
}

func TestSession_WriteReachesChild(t *testing.T) {
	s := startProc(t, 1<<16, "cat")
	out, cancel, _ := s.Subscribe()
	defer cancel()
	if _, err := s.Write([]byte("ping\n")); err != nil {
		t.Fatal(err)
	}
	if _, ok := readUntil(out, "ping", 3*time.Second); !ok {
		t.Fatal("input did not echo back through the child")
	}
}

// An abduco-attached session must not hand the attach preamble to the browser:
// it would park xterm in the alternate buffer for the session's whole life.
func TestSession_StripsAbducoAttachPreamble(t *testing.T) {
	cmd := exec.Command("sh", "-c", `printf '\033[?1049h\033[HREADY'; sleep 2`)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("start pty: %v", err)
	}
	t.Cleanup(func() { _ = ptmx.Close() })
	s := newSession("s-1", "test", "s-1", "", time.Now(), cmd, ptmx, 1<<16, newFakeBackend())

	out, cancel, _ := s.Subscribe()
	defer cancel()
	got, ok := readUntil(out, "READY", 3*time.Second)
	if !ok {
		t.Fatalf("did not receive READY, got %q", got)
	}
	if strings.Contains(got, attachPreamble) {
		t.Fatalf("attach preamble survived: %q", got)
	}
	if !strings.Contains(got, "\x1b[H") {
		t.Fatalf("cursor-home after the preamble was dropped too: %q", got)
	}
}

// A session whose PTY the daemon owns directly has no abduco in front of it, so
// a leading alternate-screen switch is the agent's own and must survive.
func TestSession_EphemeralKeepsLeadingAltScreen(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", `printf '\033[?1049hREADY'; sleep 2`)
	out, cancel, _ := s.Subscribe()
	defer cancel()
	got, ok := readUntil(out, "READY", 3*time.Second)
	if !ok {
		t.Fatalf("did not receive READY, got %q", got)
	}
	if !strings.Contains(got, attachPreamble) {
		t.Fatalf("ephemeral session lost its alt-screen switch: %q", got)
	}
}

// waitAttached polls because the subscriber slot is cleared by the delivery
// goroutine's deferred cleanup, not by cancel() itself — a fixed sleep would
// either flake or slow every run.
func waitAttached(t *testing.T, s *Session, want bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s.Info().Attached == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("Attached never became %v (still %v)", want, s.Info().Attached)
}

func TestInfoReportsWhetherAViewerIsAttached(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "sleep 3")
	if s.Info().Attached {
		t.Fatal("a session nobody has opened must not report a viewer")
	}
	_, cancel, _ := s.Subscribe()
	if !s.Info().Attached {
		t.Fatal("a subscribed session must report a viewer")
	}
	cancel()
	waitAttached(t, s, false)
}

// The eviction path installs a replacement subscriber and then lets the evicted
// delivery goroutine finish. That goroutine must not clear the slot it no longer
// owns, or taking over a session would report it as unwatched.
func TestAttachedStaysTrueWhenOneViewerEvictsAnother(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "sleep 3")
	out1, cancel1, _ := s.Subscribe()
	defer cancel1()
	_, cancel2, _ := s.Subscribe() // evicts the first
	defer cancel2()
	// Drain the evicted subscriber to closure before asserting. Its channel is
	// closed by the same deferred cleanup that decides whether to null the shared
	// slot, so once this loop returns, the identity check has definitely run.
	// Asserting without it proves nothing: Subscribe sets the slot synchronously,
	// so Attached is already true before the race window has even opened.
	for range out1 {
	}
	if !s.Info().Attached {
		t.Fatal("the evicted viewer's cleanup cleared the replacement's slot")
	}
}

// holdFor sets redrawGap for one test; tests that touch it do not run in parallel.
func holdFor(t *testing.T, d time.Duration) {
	old := redrawGap
	redrawGap = d
	t.Cleanup(func() { redrawGap = old })
}

// ForceRedraw must make a TUI that reads its size from an event loop see a
// real change (#126). MEASURED: Claude Code skipped the repaint when the nudge
// was undone at once (it read the size after the restore); with a 10 ms hold
// it repainted. The nudge is one column narrower, so the in-between frame never
// wraps in the viewer's wider grid.
func TestForceRedrawHoldsANarrowerSizeThenRestores(t *testing.T) {
	holdFor(t, 300*time.Millisecond) // "right after" must not race the restore on a loaded runner
	s := startProc(t, 1<<12, "sleep", "5")
	if err := s.Resize(30, 100); err != nil {
		t.Fatal(err)
	}
	s.ForceRedraw()
	if ws, _ := pty.GetsizeFull(s.ptmx); ws.Rows != 30 || ws.Cols != 99 {
		t.Fatalf("right after ForceRedraw: %dx%d, want 30x99 held", ws.Rows, ws.Cols)
	}
	if !waitSize(s, 30, 100, 2*time.Second) {
		ws, _ := pty.GetsizeFull(s.ptmx)
		t.Fatalf("size not restored: %dx%d", ws.Rows, ws.Cols)
	}
}

func TestForceRedrawRestoresTheLatestSize(t *testing.T) {
	s := startProc(t, 1<<12, "sleep", "5")
	_ = s.Resize(30, 100)
	s.ForceRedraw()
	_ = s.Resize(40, 120) // the viewer resized during the hold: its size wins
	time.Sleep(3 * redrawGap)
	if ws, _ := pty.GetsizeFull(s.ptmx); ws.Rows != 40 || ws.Cols != 120 {
		t.Fatalf("after the hold: %dx%d, want the latest 40x120", ws.Rows, ws.Cols)
	}
}

func TestForceRedrawLeavesAOneColumnPTYAlone(t *testing.T) {
	s := startProc(t, 1<<12, "sleep", "5")
	_ = s.Resize(10, 1)
	s.ForceRedraw()
	time.Sleep(3 * redrawGap)
	if ws, _ := pty.GetsizeFull(s.ptmx); ws.Rows != 10 || ws.Cols != 1 {
		t.Fatalf("got %dx%d, want 10x1 untouched", ws.Rows, ws.Cols)
	}
}

func waitSize(s *Session, rows, cols uint16, d time.Duration) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ws, err := pty.GetsizeFull(s.ptmx); err == nil && ws.Rows == rows && ws.Cols == cols {
			return true
		}
	}
	return false
}

// Two redraws in a row (a daemon-restart reattach, then the viewer's first
// resize): the first one's restore must not cut the second one's hold short,
// or the agent may read the size after it and skip the repaint again.
func TestForceRedrawALaterRedrawOwnsTheRestore(t *testing.T) {
	holdFor(t, 400*time.Millisecond)
	s := startProc(t, 1<<12, "sleep", "5")
	_ = s.Resize(30, 100)
	s.ForceRedraw()
	time.Sleep(200 * time.Millisecond)
	s.ForceRedraw()
	time.Sleep(300 * time.Millisecond) // past the first restore, inside the second hold
	if ws, _ := pty.GetsizeFull(s.ptmx); ws.Cols != 99 {
		t.Fatalf("inside the second hold: %d cols, want 99", ws.Cols)
	}
	if !waitSize(s, 30, 100, 2*time.Second) {
		t.Fatal("the second redraw did not restore")
	}
}

// #416: a viewer whose size settled asks for one repaint. Redraw is the same
// narrower hold as ForceRedraw, and the repaint it causes is not agent work: the
// session must stay "waiting" so the ask strip that caused the resize stays up.
func TestRedrawNudgesAndMutesActivity(t *testing.T) {
	holdFor(t, 300*time.Millisecond)
	s := startProc(t, 1<<12, "sleep", "5")
	_ = s.Resize(30, 100)
	s.mu.Lock()
	s.activityMutedUntil = time.Time{}
	s.mu.Unlock()
	if !s.Redraw() {
		t.Fatal("Redraw with no hold pending did not nudge")
	}
	if ws, _ := pty.GetsizeFull(s.ptmx); ws.Rows != 30 || ws.Cols != 99 {
		t.Fatalf("right after Redraw: %dx%d, want 30x99 held", ws.Rows, ws.Cols)
	}
	s.mu.Lock()
	muted := s.activityMutedUntil.After(time.Now())
	s.mu.Unlock()
	if !muted {
		t.Fatal("the repaint Redraw causes would count as agent activity")
	}
	if !waitSize(s, 30, 100, 2*time.Second) {
		t.Fatal("Redraw did not restore the size")
	}
}

// A redraw while a hold is pending does not start a second hold (a client that
// sends redraw in a loop keeps one hold and one timer per session), but the size
// may have changed inside the hold: the agent gets one more hold, at the latest
// size, when the pending one ends. Several requests in one hold make one more.
func TestRedrawDuringAHoldHoldsOnceMoreAfterIt(t *testing.T) {
	holdFor(t, 250*time.Millisecond)
	s := startProc(t, 1<<12, "sleep", "5")
	_ = s.Resize(30, 100)
	s.ForceRedraw() // the attach nudge
	_ = s.Resize(25, 100)
	for i := 0; i < 3; i++ {
		if s.Redraw() {
			t.Fatal("a Redraw inside the hold started a second hold")
		}
	}
	if !waitSize(s, 25, 99, 2*time.Second) {
		t.Fatal("no second hold at the latest size after the first ended")
	}
	if !waitSize(s, 25, 100, 2*time.Second) {
		t.Fatal("the second hold did not restore")
	}
	time.Sleep(2 * redrawGap)
	if n := redraws(s); n != 2 {
		t.Fatalf("%d holds, want 2: the attach nudge and one more", n)
	}
	if !s.Redraw() {
		t.Fatal("a Redraw after the holds ended was refused")
	}
}

// redraws counts the holds a session has started.
func redraws(s *Session) uint64 {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	return s.redrawSeq
}

// A hold that starts after a Redraw was refused (a new socket's attach nudge)
// starts at the latest size, so it answers that request: no hold follows it.
func TestANewHoldAnswersARefusedRedraw(t *testing.T) {
	holdFor(t, 200*time.Millisecond)
	s := startProc(t, 1<<12, "sleep", "5")
	_ = s.Resize(30, 100)
	s.ForceRedraw()
	_ = s.Resize(25, 100)
	if s.Redraw() {
		t.Fatal("a Redraw inside the hold started a second hold")
	}
	s.ForceRedraw() // a reconnect's first resize, inside the hold
	if !waitSize(s, 25, 100, 2*time.Second) {
		t.Fatal("not restored")
	}
	time.Sleep(2 * redrawGap)
	if n := redraws(s); n != 2 {
		t.Fatalf("%d holds, want 2: the refused Redraw was already answered by the second", n)
	}
}

func TestRedrawWithoutAPTYOrSizeDoesNothing(t *testing.T) {
	if (&Session{}).Redraw() {
		t.Fatal("a restored session with no PTY nudged")
	}
	s := startProc(t, 1<<12, "sleep", "5")
	_ = s.Resize(10, 1)
	if s.Redraw() {
		t.Fatal("a one-column PTY has no narrower size to hold")
	}
}

// The restore fires on a timer, so it can run after the session closed its
// PTY: it must not panic or resize the PTY that took the freed fd number. This
// pins the after-Close outcome only; the race between reading the fd and a
// concurrent Close cannot be hit deterministically (setPTYSize's held fd and
// `go test -race` cover it).
func TestForceRedrawRestoreAfterCloseTouchesNothing(t *testing.T) {
	holdFor(t, 100*time.Millisecond)
	s := startProc(t, 1<<12, "sleep", "5")
	_ = s.Resize(30, 100)
	s.ForceRedraw()
	_ = s.ptmx.Close()
	other, tty, err := pty.Open() // likely takes the number just freed
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	defer tty.Close()
	if err := pty.Setsize(other, &pty.Winsize{Rows: 7, Cols: 33}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * redrawGap)
	if ws, _ := pty.GetsizeFull(other); ws.Rows != 7 || ws.Cols != 33 {
		t.Fatalf("another PTY was resized to %dx%d", ws.Rows, ws.Cols)
	}
}

// #407: a session whose start is a guess (an adopted orphan with no record)
// has no known start, so the broker is not told one; a recorded start is.
func TestKnownStartZeroWhenGuessed(t *testing.T) {
	when := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if got := (&Session{Created: when}).KnownStart(); !got.Equal(when) {
		t.Fatalf("KnownStart() = %v for a recorded start, want %v", got, when)
	}
	if got := (&Session{Created: when, createdGuessed: true}).KnownStart(); !got.IsZero() {
		t.Fatalf("KnownStart() = %v for a guessed start, want the zero time", got)
	}
}

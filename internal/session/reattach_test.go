package session

import (
	"bytes"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/ptyrun"
)

// #484: a session whose attach client ends while its agent runs gets a new one,
// on the same record. These tests end processes, but only the ones their own
// fake backend or their own abduco socket dir started. The rule for such tests is
// at the top of scripts/test.sh.

// countingBackend is a fakeBackend whose attach client is chosen per call.
type countingBackend struct {
	*fakeBackend
	mu      sync.Mutex
	n       int           // Attach calls, the spawn's included
	argv    []string      // the next clients' command; nil = one that stays
	err     error         // what the next Attach calls fail with
	hold    chan struct{} // when set, a client that has started is returned only once this closes
	started []*exec.Cmd
	sizes   [][2]uint16
}

func newCountingBackend() *countingBackend { return &countingBackend{fakeBackend: newFakeBackend()} }

func (b *countingBackend) Attach(id string, rows, cols uint16) (*exec.Cmd, *os.File, io.Reader, error) {
	b.mu.Lock()
	b.n++
	argv, err, hold := b.argv, b.err, b.hold
	b.sizes = append(b.sizes, [2]uint16{rows, cols})
	b.mu.Unlock()
	if err != nil {
		return nil, nil, nil, err
	}
	if argv == nil {
		argv = []string{"sleep", "300"}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	ptmx, out, err := ptyrun.Start(cmd, &pty.Winsize{Rows: rows, Cols: cols})
	if err != nil {
		return nil, nil, nil, err
	}
	b.mu.Lock()
	b.started = append(b.started, cmd)
	b.mu.Unlock()
	b.fakeBackend.mu.Lock()
	b.attached[id] = cmd
	b.fakeBackend.mu.Unlock()
	if hold != nil {
		<-hold
	}
	return cmd, ptmx, out, nil
}

func (b *countingBackend) set(f func(b *countingBackend)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f(b)
}

func (b *countingBackend) attaches() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n
}

// running counts the clients this backend started that have not ended.
func (b *countingBackend) running() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, c := range b.started {
		if syscall.Kill(c.Process.Pid, 0) == nil {
			n++
		}
	}
	return n
}

// quick makes m's reattach clock fast enough for a test.
func quick(m *Manager) *Manager {
	m.reattachIn = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 30 * time.Millisecond, 40 * time.Millisecond}
	m.clientSettle = 60 * time.Millisecond
	m.clientStable = 2 * time.Second
	m.agentCheck = 50 * time.Millisecond
	return m
}

func until(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("not within %s: %s", d, what)
}

func reattachSession(t *testing.T, b *countingBackend, l launcher.Builder, spec launcher.SpawnSpec, setup ...func(*Manager)) (*Manager, *Session) {
	t.Helper()
	m := quick(NewManager(l, b, 1<<16, time.Minute))
	for _, f := range setup {
		f(m)
	}
	s, err := m.Spawn(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = m.Kill(s.ID)
		until(t, "every client of the test ended", 5*time.Second, func() bool { return b.running() == 0 })
	})
	return m, s
}

// logged collects the log while the test runs. The package's tests do not run in
// parallel, so what it holds is this test's (or a leftover goroutine's: match on
// the session id).
func logged(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestALostClientIsAttachedAgainOnTheSameSession(t *testing.T) {
	b := newCountingBackend()
	boxes := &fakeBoxes{}
	logs := logged(t)
	m, s := reattachSession(t, b, tieredLauncher{argv: []string{"sleep", "300"}, runtime: config.RuntimeBox},
		launcher.SpawnSpec{Agent: "bash", Runtime: config.RuntimeBox}, func(m *Manager) { m.SetBoxes(boxes) })
	_ = s.Resize(41, 132)
	s.mu.Lock()
	s.rb.append([]byte("before the loss\r\n"))
	s.mu.Unlock()

	b.crashAttach(s.ID)
	until(t, "a second client", 3*time.Second, func() bool { return b.attaches() == 2 })
	waitStatus(t, s, statusLive, 3*time.Second)

	if got, _ := m.Get(s.ID); got != s {
		t.Fatal("the session is another record")
	}
	if in := s.Info(); in.Reattach != "" || in.Exited {
		t.Fatalf("live again, but Info says reattach=%q exited=%v", in.Reattach, in.Exited)
	}
	b.mu.Lock()
	size := b.sizes[1]
	b.mu.Unlock()
	if size != [2]uint16{41, 132} {
		t.Fatalf("attached at %v, want the session's own size 41x132", size)
	}
	if ws, err := pty.GetsizeFull(s.tty()); err != nil || ws.Rows != 41 {
		t.Fatalf("the new terminal is %+v (%v), want 41 rows", ws, err)
	}
	out, cancel, _ := s.Subscribe()
	defer cancel()
	if got, ok := readUntil(out, "before the loss", 2*time.Second); !ok {
		t.Fatalf("the scrollback is gone: %q", got)
	}
	if _, err := s.Write([]byte("x")); err != nil {
		t.Fatalf("typing into the reattached session: %v", err)
	}
	if spawns, releases, _ := boxes.counts(); spawns != 1 || releases != 0 {
		t.Fatalf("box taken %d times and released %d times, want 1 and 0", spawns, releases)
	}
	if err := m.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	until(t, "the box's release", 2*time.Second, func() bool { _, r, _ := boxes.counts(); return r == 1 })
	time.Sleep(100 * time.Millisecond)
	if _, releases, _ := boxes.counts(); releases != 1 {
		t.Fatalf("released %d times, want once", releases)
	}
	for _, want := range []string{
		"session " + s.ID + ": its terminal client ended (signal: killed); the agent is still running",
		"session " + s.ID + ": attached again after 1 attempt",
	} {
		if strings.Count(logs(), want) != 1 {
			t.Errorf("log says %q %d times, want once:\n%s", want, strings.Count(logs(), want), logs())
		}
	}
}

// An open viewer that comes back after the reattach stays connected.
func TestAViewerOfAReattachedSessionStaysConnected(t *testing.T) {
	b := newCountingBackend()
	_, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"})
	b.crashAttach(s.ID)
	until(t, "a second client", 3*time.Second, func() bool { return b.attaches() == 2 })
	waitStatus(t, s, statusLive, 3*time.Second)
	out, cancel, _ := s.Subscribe()
	defer cancel()
	timeout := time.After(300 * time.Millisecond)
	for {
		select {
		case _, ok := <-out:
			if !ok {
				t.Fatal("the stream of a live session closed")
			}
		case <-timeout:
			return
		}
	}
}

func TestAClientThatEndsAtOnceUsesUpTheAttempts(t *testing.T) {
	b := newCountingBackend()
	logs := logged(t)
	m, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"})
	b.set(func(b *countingBackend) { b.argv = []string{"sh", "-c", "echo no such session; exit 1"} })
	stop := make(chan struct{})
	flicker := make(chan string, 1)
	b.crashAttach(s.ID)
	waitStatus(t, s, statusDetached, 2*time.Second)
	go func() {
		for {
			select {
			case <-stop:
				close(flicker)
				return
			default:
				if st := s.Info().Status; st != statusDetached {
					flicker <- st
					return
				}
			}
		}
	}()
	until(t, "giving up", 3*time.Second, func() bool { return s.Info().Reattach == ReattachFailed })
	time.Sleep(150 * time.Millisecond)
	close(stop)
	if st, bad := <-flicker; bad {
		t.Fatalf("a client that ended at once made the session read %q", st)
	}
	if n := b.attaches(); n != 5 {
		t.Fatalf("%d attaches, want the spawn's and 4 attempts", n)
	}
	s.mu.Lock()
	ring := string(s.rb.bytesFrom(s.rb.start))
	s.mu.Unlock()
	if strings.Contains(ring, "no such session") {
		t.Fatalf("a failed client's words are in the scrollback: %q", ring)
	}
	if got := strings.Count(logs(), "session "+s.ID+": not attached again after 4 attempts"); got != 1 {
		t.Fatalf("the give-up line is there %d times:\n%s", got, logs())
	}

	// The button: one attempt each, and a good one brings the session back.
	if err := m.Reattach(s.ID); !errors.Is(err, ErrReattachFailed) {
		t.Fatalf("Reattach = %v, want ErrReattachFailed", err)
	}
	time.Sleep(150 * time.Millisecond)
	if n := b.attaches(); n != 6 {
		t.Fatalf("%d attaches after one Reattach, want 6", n)
	}
	if got := s.Info().Reattach; got != ReattachFailed {
		t.Fatalf("after a failed Reattach: %q", got)
	}
	b.set(func(b *countingBackend) { b.argv = nil })
	if err := m.Reattach(s.ID); err != nil {
		t.Fatal(err)
	}
	if in := s.Info(); in.Status != statusLive || in.Reattach != "" {
		t.Fatalf("after Reattach: %q %q", in.Status, in.Reattach)
	}
	if err := m.Reattach(s.ID); err != nil || b.attaches() != 7 {
		t.Fatalf("Reattach of a live session: %v, %d attaches", err, b.attaches())
	}
}

// A client that comes up and then ends soon does not start the count again.
func TestAClientThatEndsSoonDoesNotResetTheCount(t *testing.T) {
	b := newCountingBackend()
	_, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"})
	b.set(func(b *countingBackend) { b.argv = []string{"sleep", "0.15"} }) // past clientSettle, far from clientStable
	b.crashAttach(s.ID)
	until(t, "giving up", 5*time.Second, func() bool { return s.Info().Reattach == ReattachFailed })
	if n := b.attaches(); n != 5 {
		t.Fatalf("%d attaches, want 5", n)
	}
}

// One that stayed long enough does: the next loss gets all its attempts.
func TestAStableClientResetsTheCount(t *testing.T) {
	b := newCountingBackend()
	m, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"}, func(m *Manager) { m.clientStable = 0 })
	for i := range len(m.reattachIn) + 2 {
		b.crashAttach(s.ID)
		until(t, "the next client", 3*time.Second, func() bool { return b.attaches() == i+2 })
		waitStatus(t, s, statusLive, 3*time.Second)
	}
}

func TestReattachRefusesWhatIsNotThere(t *testing.T) {
	b := newCountingBackend()
	m, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"})
	if err := m.Reattach("bash-99"); !errors.Is(err, ErrNoSession) {
		t.Fatalf("unknown id: %v", err)
	}
	_ = b.Kill(s.ID)
	<-s.Done()
	if err := m.Reattach(s.ID); !errors.Is(err, ErrNotLive) {
		t.Fatalf("ended session: %v", err)
	}
}

// The agent ends while nothing is attached: the session is over, with no attempt.
func TestAnAgentThatEndsWhileDetachedEndsTheSession(t *testing.T) {
	for _, given := range []string{"while trying", "after giving up"} {
		t.Run(given, func(t *testing.T) {
			b := newCountingBackend()
			boxes := &fakeBoxes{}
			_, s := reattachSession(t, b, tieredLauncher{argv: []string{"sleep", "300"}, runtime: config.RuntimeBox},
				launcher.SpawnSpec{Agent: "bash", Runtime: config.RuntimeBox}, func(m *Manager) {
					m.SetBoxes(boxes)
					if given == "while trying" {
						m.reattachIn = []time.Duration{200 * time.Millisecond}
					}
				})
			b.set(func(b *countingBackend) { b.err = errors.New("no") })
			b.crashAttach(s.ID)
			waitStatus(t, s, statusDetached, 2*time.Second)
			if given == "after giving up" {
				until(t, "giving up", 3*time.Second, func() bool { return s.Info().Reattach == ReattachFailed })
			}
			n := b.attaches()
			b.fakeBackend.mu.Lock()
			b.alive[s.ID] = false
			b.fakeBackend.mu.Unlock()
			waitStatus(t, s, statusExited, 3*time.Second)
			if in := s.Info(); !in.Exited || in.Reattach != "" {
				t.Fatalf("exited=%v reattach=%q", in.Exited, in.Reattach)
			}
			if b.attaches() != n {
				t.Fatalf("attached to a session whose agent ended")
			}
			until(t, "the box's release", 2*time.Second, func() bool { _, r, _ := boxes.counts(); return r == 1 })
		})
	}
}

// End while an attempt is under way: the client it started goes too.
func TestAnEndThatRacesAnAttemptLeavesNoClient(t *testing.T) {
	b := newCountingBackend()
	m, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"})
	hold := make(chan struct{})
	b.set(func(b *countingBackend) { b.hold = hold })
	b.crashAttach(s.ID)
	until(t, "an attempt under way", 3*time.Second, func() bool { return b.running() == 1 && b.attaches() == 2 })
	b.fakeBackend.mu.Lock()
	delete(b.attached, s.ID) // the fake's Kill must not end the client for us
	b.fakeBackend.mu.Unlock()
	if err := m.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	close(hold)
	until(t, "the late client's end", 3*time.Second, func() bool { return b.running() == 0 })
	time.Sleep(150 * time.Millisecond)
	if n := b.attaches(); n != 2 {
		t.Fatalf("%d attaches after the end", n)
	}
	if s.Info().Status == statusLive {
		t.Fatal("an ended session went live")
	}
}

// End during the wait between attempts, and during the look at a new client.
func TestAnEndBetweenAttemptsStopsThem(t *testing.T) {
	for name, settle := range map[string]time.Duration{"waiting": 0, "settling": time.Minute} {
		t.Run(name, func(t *testing.T) {
			b := newCountingBackend()
			m, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"}, func(m *Manager) {
				if settle > 0 {
					m.clientSettle = settle
				} else {
					m.reattachIn = []time.Duration{200 * time.Millisecond}
				}
			})
			b.crashAttach(s.ID)
			waitStatus(t, s, statusDetached, 2*time.Second)
			want := 1
			if settle > 0 {
				want = 2
				until(t, "an attempt", 3*time.Second, func() bool { return b.running() == 1 && b.attaches() == 2 })
				b.fakeBackend.mu.Lock()
				delete(b.attached, s.ID)
				b.fakeBackend.mu.Unlock()
			}
			if err := m.Kill(s.ID); err != nil {
				t.Fatal(err)
			}
			until(t, "no client", 2*time.Second, func() bool { return b.running() == 0 })
			time.Sleep(300 * time.Millisecond)
			if n := b.attaches(); n != want {
				t.Fatalf("%d attaches, want %d", n, want)
			}
		})
	}
}

func TestNoAttemptOnceShutdownHasBegun(t *testing.T) {
	b := newCountingBackend()
	logs := logged(t)
	m, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"})
	m.BeginShutdown()
	if n := m.DetachAll(); n != 1 {
		t.Fatalf("DetachAll = %d", n)
	}
	waitStatus(t, s, statusDetached, 2*time.Second)
	time.Sleep(200 * time.Millisecond)
	if n := b.attaches(); n != 1 {
		t.Fatalf("%d attaches after the shutdown began", n)
	}
	if err := m.Reattach(s.ID); !errors.Is(err, ErrReattachFailed) {
		t.Fatalf("Reattach during the shutdown: %v", err)
	}
	if strings.Contains(logs(), "session "+s.ID+": its terminal client ended") {
		t.Fatalf("a shutdown logs a lost client:\n%s", logs())
	}
}

// DetachAll waits for an attempt under way and releases its client too: one left
// behind spins at 100% CPU once the daemon is gone.
func TestDetachAllReleasesTheClientOfAnAttemptUnderWay(t *testing.T) {
	b := newCountingBackend()
	m, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"})
	hold := make(chan struct{})
	b.set(func(b *countingBackend) { b.hold = hold })
	b.crashAttach(s.ID)
	until(t, "an attempt under way", 3*time.Second, func() bool { return b.running() == 1 && b.attaches() == 2 })
	done := make(chan struct{})
	go func() { m.DetachAll(); close(done) }()
	select {
	case <-done:
		t.Fatal("DetachAll did not wait for the attempt")
	case <-time.After(100 * time.Millisecond):
	}
	close(hold)
	<-done
	until(t, "no client", time.Second, func() bool { return b.running() == 0 })
}

// abduco's preamble ends with a cursor-home. On a screen that is already drawn it
// goes too, in any split; what the program itself writes stays.
func TestAReattachedClientsCursorHomeIsTrimmed(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[?1049h\x1b[Hprompt":         "prompt",
		"\x1b[?1049h\x1b[H\x1b[Hprompt":   "\x1b[Hprompt",
		"\x1b[?1049hprompt":               "prompt",
		"\x1b[?1049h\x1b[2Jx":             "\x1b[2Jx",
		"prompt":                          "prompt",
		"\x1b[Hprompt":                    "\x1b[Hprompt",
		"\x1b[?1049h\x1b[H\x1b[?1049hvim": "\x1b[?1049hvim",
	} {
		for size := 1; size <= len(in); size++ {
			tr := &preambleTrimmer{home: true}
			var got []byte
			for i := 0; i < len(in); i += size {
				got = append(got, tr.filter([]byte(in[i:min(i+size, len(in))]))...)
			}
			got = append(got, tr.flush()...)
			if string(got) != want {
				t.Errorf("%q in reads of %d: %q, want %q", in, size, got, want)
			}
		}
	}
}

// The whole path with a real abduco and a real bash, for each way a client ends.
func TestARealShellIsAttachedAgain(t *testing.T) {
	ad, dir := realAbduco(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	l := shellLauncher{bin: bash, argv: []string{bash, "--noprofile", "--norc", "-i"},
		env: []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color", "HOME=" + dir, "INPUTRC=/dev/null", "PS1=here> "}}
	m := NewManager(l, ad, 1<<16, time.Minute)
	m.reattachIn = []time.Duration{20 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond}
	m.clientStable = 0
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "sh", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	pid, _ := ad.InnerPid(s.ID)
	say := func(cmd, want string) {
		t.Helper()
		out, cancel, _ := s.Subscribe()
		defer cancel()
		if _, err := s.Write([]byte(cmd + "\r")); err != nil {
			t.Fatal(err)
		}
		if got, ok := readUntil(out, want, 10*time.Second); !ok {
			t.Fatalf("%q: no %q in %q", cmd, want, got)
		}
	}
	_ = s.Resize(33, 101)
	say("echo first-$((40+2))", "first-42")
	for _, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM, syscall.SIGHUP} {
		s.mu.Lock()
		client := s.cmd
		s.mu.Unlock()
		_ = client.Process.Signal(sig)
		until(t, sig.String()+": a new client", 10*time.Second, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.cmd != client && s.status == statusLive
		})
		until(t, "the repaint's nudge is over", 5*time.Second, func() bool {
			s.sizeMu.Lock()
			defer s.sizeMu.Unlock()
			return !s.redrawHeld
		})
		if now, ok := ad.InnerPid(s.ID); !ok || now != pid {
			t.Fatalf("%v: the shell is pid %d, was %d", sig, now, pid)
		}
		say("echo $((1000+$(stty size | cut -d' ' -f1)))x$(stty size | cut -d' ' -f2)", "1033x101")
	}
	out, cancel, _ := s.Subscribe()
	defer cancel()
	got, ok := readUntil(out, "1033x101", 5*time.Second)
	if !ok || !strings.Contains(got, "first-42") {
		t.Fatalf("the scrollback does not go back to before the loss: %q", got)
	}
	if strings.Contains(got, attachPreamble) {
		t.Errorf("abduco's alternate screen reaches the page: %q", got)
	}
	// Only the session's first client may put the cursor home: a later one's would
	// have the shell draw its prompt over the top of what is on the page.
	if n := strings.Count(got, "\x1b[H"); n > 1 {
		t.Errorf("a reattach moves the cursor home (%d times): %q", n-1, got)
	}
}

// "Cannot tell" is not "ended": with no file descriptor left, say, nobody can read
// whether the agent runs. The session stays, and so does its box.
func TestALossWithAnUnreadableAgentKeepsTheSession(t *testing.T) {
	b := newCountingBackend()
	boxes := &fakeBoxes{}
	_, s := reattachSession(t, b, tieredLauncher{argv: []string{"sleep", "300"}, runtime: config.RuntimeBox},
		launcher.SpawnSpec{Agent: "bash", Runtime: config.RuntimeBox}, func(m *Manager) { m.SetBoxes(boxes) })
	unsure := func(v bool) {
		b.fakeBackend.mu.Lock()
		b.unsure = v
		b.fakeBackend.mu.Unlock()
	}
	b.set(func(b *countingBackend) { b.argv = []string{"false"} })
	unsure(true)
	b.crashAttach(s.ID)
	until(t, "giving up", 5*time.Second, func() bool { return s.Info().Reattach == ReattachFailed })
	time.Sleep(4 * 50 * time.Millisecond) // several agentChecks
	if in := s.Info(); in.Exited || in.Status != statusDetached {
		t.Fatalf("the session of a running agent is over: %q exited=%v", in.Status, in.Exited)
	}
	if _, releases, _ := boxes.counts(); releases != 0 {
		t.Fatal("its box was released")
	}
	unsure(false)
	b.fakeBackend.mu.Lock()
	b.alive[s.ID] = false
	b.fakeBackend.mu.Unlock()
	waitStatus(t, s, statusExited, 3*time.Second)
}

func ringOf(s *Session) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.rb.bytesFrom(s.rb.start))
}

// A child of the client that keeps the terminal open does not hold the end back.
func TestLastWordsWaitForNobody(t *testing.T) {
	b := newCountingBackend()
	_, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"}, func(m *Manager) { m.clientSettle = 10 * time.Second })
	b.set(func(b *countingBackend) { b.argv = []string{"sh", "-c", "trap '' HUP; sleep 8 & sleep 0.2"} })
	b.crashAttach(s.ID)
	until(t, "the new client", 3*time.Second, func() bool { return b.attaches() == 2 })
	b.fakeBackend.mu.Lock()
	b.alive[s.ID] = false
	b.fakeBackend.mu.Unlock()
	waitStatus(t, s, statusExited, 5*time.Second)
}

// What the agent wrote with no client on it is lost (abduco keeps nothing), so
// the scrollback says where, after ending a sequence the loss cut in half.
func TestTheScrollbackMarksTheGap(t *testing.T) {
	b := newCountingBackend()
	_, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"})
	s.mu.Lock()
	s.rb.append([]byte("before\x1b[3"))
	s.mu.Unlock()
	b.set(func(b *countingBackend) { b.argv = []string{"sh", "-c", "printf after; exec sleep 300"} })
	b.crashAttach(s.ID)
	want := "before\x1b[3\x18\x1b[0m\r\n[CuliBox lost this terminal for 1 s. Anything printed in that time is not shown.]\r\nafter"
	until(t, "the new client's output", 5*time.Second, func() bool { return strings.Contains(ringOf(s), "after") })
	if got := ringOf(s); !strings.Contains(got, want) {
		t.Fatalf("scrollback %q, want %q in it", got, want)
	}
}

func TestLostForInWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "1 s", 1400 * time.Millisecond: "1 s", 59 * time.Second: "59 s", 60 * time.Second: "1 min", 61 * time.Minute: "1 h 1 min", 25 * time.Hour: "25 h",
	} {
		if got := lostFor(d); got != want {
			t.Errorf("lostFor(%s) = %q, want %q", d, got, want)
		}
	}
}

// An agent that ends while a new client is looked at: what that client read of it
// is the end of the scrollback, and the log says once that it ended.
func TestTheLastWordsReadByANewClientAreKept(t *testing.T) {
	b := newCountingBackend()
	logs := logged(t)
	_, s := reattachSession(t, b, fakeLauncher{}, launcher.SpawnSpec{Agent: "bash"}, func(m *Manager) { m.clientSettle = 10 * time.Second })
	b.set(func(b *countingBackend) {
		b.argv = []string{"sh", "-c", `printf '\033[?1049h\033[Hwhy it died'; sleep 0.3`}
	})
	b.crashAttach(s.ID)
	until(t, "the new client", 3*time.Second, func() bool { return b.running() == 1 && b.attaches() == 2 })
	b.fakeBackend.mu.Lock()
	b.alive[s.ID] = false
	b.fakeBackend.mu.Unlock()
	waitStatus(t, s, statusExited, 3*time.Second)
	if got := ringOf(s); !strings.HasSuffix(got, "is not shown.]\r\nwhy it died") {
		t.Fatalf("the scrollback ends with %q", got)
	}
	time.Sleep(50 * time.Millisecond)
	if n := strings.Count(logs(), "session "+s.ID+": its terminal client ended"); n != 1 {
		t.Errorf("one lost client is logged %d times:\n%s", n, logs())
	}
	if !strings.Contains(logs(), "session "+s.ID+": its agent has ended while no terminal client was attached") {
		t.Errorf("nothing says the agent ended:\n%s", logs())
	}
}

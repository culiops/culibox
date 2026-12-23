package session

import (
	"strings"
	"testing"
	"time"
)

// A viewer gets the ring as exactly two frames, both always sent (even empty),
// before any live output: first the output some viewer was already sent, then
// the output nobody was sent yet. The browser drops xterm's answers to terminal
// queries (CPR, DA, OSC 10/11, DECRQM) only in the first: a viewer answered
// those when they were live. A program still waiting on a query in the second
// (a new session's startup, or output that arrived while nobody watched) gets
// its answer. Both frames are the replay for the OSC 52 gesture hold (#107).

func TestRing_SeenEndTracksWhatAViewerWasSent(t *testing.T) {
	r := newRing(10)
	r.append([]byte("abcdef"))
	if got := r.seenEnd(); got != 0 {
		t.Fatalf("seenEnd of a never-viewed ring = %d, want 0 (its start)", got)
	}
	r.markSeen(4)
	if got := r.seenEnd(); got != 4 {
		t.Fatalf("seenEnd after markSeen(4) = %d, want 4", got)
	}
	if got := string(r.bytesRange(r.start, r.seenEnd())); got != "abcd" {
		t.Fatalf("bytesRange(start, seen) = %q, want %q", got, "abcd")
	}
	r.markSeen(2) // an older mark never moves it back
	if got := r.seenEnd(); got != 4 {
		t.Fatalf("seenEnd after markSeen(2) = %d, want 4", got)
	}
	r.append([]byte("0123456789")) // evicts everything up to offset 6
	if got := r.seenEnd(); got != r.start {
		t.Fatalf("seenEnd after eviction past it = %d, want start %d", got, r.start)
	}
	if got := r.bytesRange(r.start, r.start); len(got) != 0 {
		t.Fatalf("empty range = %q, want empty", got)
	}
}

// nextFrame reads one frame, failing the test after d.
func nextFrame(t *testing.T, out <-chan []byte, d time.Duration) []byte {
	t.Helper()
	select {
	case b, ok := <-out:
		if !ok {
			t.Fatal("channel closed before a frame")
		}
		return b
	case <-time.After(d):
		t.Fatal("no frame in time")
	}
	return nil
}

// waitRing waits until the session's ring holds want.
func waitRing(t *testing.T, s *Session, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		got := string(s.rb.bytesFrom(s.rb.start))
		s.mu.Unlock()
		if strings.Contains(got, want) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("ring never held %q", want)
}

func TestSubscribe_FirstFrameIsOnlyWhatAViewerWasSent(t *testing.T) {
	s := startProc(t, 1<<16, "sh", "-c", "printf HELLO; sleep 3")
	waitRing(t, s, "HELLO")

	// Nobody has seen HELLO: the seen frame is empty, HELLO is the unseen frame.
	out1, cancel1, _ := s.Subscribe()
	if first := nextFrame(t, out1, 2*time.Second); len(first) != 0 {
		t.Fatalf("seen frame of a never-viewed session = %q, want empty", first)
	}
	if second := nextFrame(t, out1, 2*time.Second); !strings.Contains(string(second), "HELLO") {
		t.Fatalf("unseen frame = %q, want it to hold HELLO", second)
	}
	// deliver marks the frame as seen just after it hands it over.
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
		s.mu.Lock()
		done := s.rb.seenEnd() >= int64(len("HELLO"))
		s.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("HELLO was handed to a viewer but never marked as seen")
		}
	}
	cancel1()

	// The next viewer (a refresh) gets HELLO in the seen frame: it was sent before.
	out2, cancel2, _ := s.Subscribe()
	defer cancel2()
	if first := nextFrame(t, out2, 2*time.Second); !strings.Contains(string(first), "HELLO") {
		t.Fatalf("seen frame after a viewer saw HELLO = %q, want it to hold HELLO", first)
	}
	if second := nextFrame(t, out2, 2*time.Second); strings.Contains(string(second), "HELLO") {
		t.Fatalf("unseen frame after a viewer saw HELLO = %q, want no HELLO", second)
	}
}

// A session with no output yet still gets both ring frames (empty), so the
// browser never takes the first live frame for the replay.
func TestSubscribe_EmptyRingStillSendsBothRingFrames(t *testing.T) {
	s := startProc(t, 1<<16, "sleep", "3")
	out, cancel, _ := s.Subscribe()
	defer cancel()
	for i := 1; i <= 2; i++ {
		if f := nextFrame(t, out, 2*time.Second); len(f) != 0 {
			t.Fatalf("ring frame %d = %q, want empty", i, f)
		}
	}
}

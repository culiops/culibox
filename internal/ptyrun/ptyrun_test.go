package ptyrun

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

var winsize = &pty.Winsize{Rows: 24, Cols: 80}

// readToEnd reads r until it returns an error, bounded so a reader that never
// ends fails the test instead of hanging the package.
func readToEnd(t *testing.T, r io.Reader, d time.Duration) string {
	t.Helper()
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		var b bytes.Buffer
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				ch <- result{b.Bytes(), err}
				return
			}
		}
	}()
	select {
	case res := <-ch:
		return string(res.b)
	case <-time.After(d):
		t.Fatal("the PTY output never ended")
		return ""
	}
}

// macOS discards what a child wrote to its PTY when the master has not read it
// about 0.6 s after the slave's last close (XNU ptsclose sets t_timeout to 60
// ticks, then flushes); a master read after that returns EOF. A child that
// prints and exits at once must still have its output read in full, however
// late the caller gets to it (#415). On Linux the kernel keeps unread output,
// so this guards the darwin path; it runs on every platform.
func TestStartKeepsAFastChildsOutputPastTheDrainWindow(t *testing.T) {
	cmd := exec.Command("/bin/echo", "FAST_EXIT_MARKER")
	ptmx, out, err := Start(cmd, winsize)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ptmx.Close() }()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child: %v", err)
	}
	time.Sleep(time.Second) // a slow caller: past the 0.6 s drain on the slave's last close
	if got := readToEnd(t, out, 5*time.Second); !strings.Contains(got, "FAST_EXIT_MARKER") {
		t.Fatalf("a fast child's output was lost; got %q", got)
	}
}

// The read-ahead is bounded: past its cap the reader stops reading, so a child
// that writes faster than the session consumes blocks on its PTY as it did
// before, and nothing is dropped or reordered.
func TestOutputReadAheadIsBoundedAndLossless(t *testing.T) {
	const max = 8 << 10
	const lines = 50000 // 100 KB of "y\n", far past the cap
	cmd := exec.Command("/bin/sh", "-c", "yes | head -n 50000")
	ptmx, out, err := start(cmd, winsize, max)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ptmx.Close() }()
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	t.Cleanup(func() { <-waited }) // no goroutine of this test outlives it

	queued := func() int {
		out.mu.Lock()
		defer out.mu.Unlock()
		return out.queued
	}
	for deadline := time.Now().Add(5 * time.Second); queued() < max; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the reader never filled its %d-byte cap (queued %d)", max, queued())
		}
	}
	time.Sleep(200 * time.Millisecond) // a reader that ignored the cap would keep going here
	if q := queued(); q > max+4096 {
		t.Fatalf("read ahead %d bytes, cap is %d", q, max)
	}
	got := readToEnd(t, out, 10*time.Second)
	if n := strings.Count(got, "y"); n != lines {
		t.Fatalf("got %d lines of output, want %d", n, lines)
	}
}

// The error comes after the data: a reader that hit EOF still hands over every
// byte read before it.
func TestOutputReturnsDataBeforeTheError(t *testing.T) {
	out := newOutput(strings.NewReader("abc"), 1<<10)
	b := make([]byte, 2)
	var got []byte
	for {
		n, err := out.Read(b)
		got = append(got, b[:n]...)
		if err != nil {
			if err != io.EOF {
				t.Fatalf("err = %v, want EOF", err)
			}
			break
		}
	}
	if string(got) != "abc" {
		t.Fatalf("got %q, want abc", got)
	}
}

// openFDs counts this process's open descriptors (Linux /proc, macOS /dev/fd).
// It lists names only: os.ReadDir also stats entries whose type is unknown, and on
// darwin CI that failed with "fstatat /dev/fd: bad file descriptor" (some descriptor
// in the list cannot be statted through /dev/fd). The descriptors that read the
// directory are counted every time, so two counts compare equal.
func openFDs(t *testing.T) int {
	t.Helper()
	dir := "/proc/self/fd"
	if _, err := os.Stat(dir); err != nil {
		dir = "/dev/fd"
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		t.Fatal(err)
	}
	return len(names)
}

// A child that cannot start leaves nothing behind: the error comes back, no PTY
// or reader is returned, and by the time Start returns its descriptors are closed
// (the master only closes for real once the reader's read has returned, so this
// also pins that Start waited for the reader) and the reader goroutine has ended.
func TestStartFailureLeavesNothingBehind(t *testing.T) {
	before := runtime.NumGoroutine()
	for range 20 {
		fds := openFDs(t)
		cmd := exec.Command("/nonexistent/culibox-no-such-binary")
		ptmx, out, err := Start(cmd, winsize)
		if err == nil {
			_ = ptmx.Close()
			t.Fatal("a missing binary started")
		}
		if ptmx != nil || out != nil {
			t.Fatal("a failed start returned a PTY or a reader")
		}
		if n := openFDs(t); n != fds {
			t.Fatalf("open descriptors: %d before a failed start, %d after it returned", fds, n)
		}
	}
	// Start waits for the reader before it returns; allow the runtime a moment to
	// retire unrelated goroutines.
	for deadline := time.Now().Add(2 * time.Second); runtime.NumGoroutine() > before; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines: %d before 20 failed starts, %d after", before, runtime.NumGoroutine())
		}
	}
}

// Measurement aid for #415, off by default: it shows what the old start path
// (pty.StartWithSize, then a late first read) does with a fast child's output
// on this platform. On a darwin runner:
//
//	CULIBOX_PTY_PROBE=1 go test -count=20 -v -run 'TestPTYProbe|TestStartKeeps' ./internal/ptyrun/
//
// A "lost" line on darwin with no failure of
// TestStartKeepsAFastChildsOutputPastTheDrainWindow measures the cause. The
// "StartWithSize took" figure tells whether pty.StartWithSize itself waited
// out the 0.6 s drain (its own close of the slave was the last one).
func TestPTYProbeLateReadAfterStartWithSize(t *testing.T) {
	if os.Getenv("CULIBOX_PTY_PROBE") == "" {
		t.Skip("set CULIBOX_PTY_PROBE=1 to measure the old start path")
	}
	cmd := exec.Command("/bin/echo", "FAST_EXIT_MARKER")
	start := time.Now()
	ptmx, err := pty.StartWithSize(cmd, winsize)
	if err != nil {
		t.Fatal(err)
	}
	startTook := time.Since(start)
	defer func() { _ = ptmx.Close() }()
	_ = cmd.Wait()
	time.Sleep(time.Second)
	got := readToEnd(t, ptmx, 5*time.Second)
	state := "kept"
	if !strings.Contains(got, "FAST_EXIT_MARKER") {
		state = "lost"
	}
	t.Logf("old path: output %s after a 1 s late read; StartWithSize took %v; got %q", state, startTook, got)
}

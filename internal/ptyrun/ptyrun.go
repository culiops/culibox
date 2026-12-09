// Package ptyrun starts a process on a new PTY with the master already being
// read, so nothing the process writes can wait unread.
//
// Why (#415): macOS discards what a child wrote to its PTY when the master has
// not read it about 0.6 s after the slave's last close (XNU ptsclose sets
// t_timeout to 60 ticks, ttywait times out, ttyflush drops the queue), and a
// master read after that returns EOF. pty.StartWithSize closes the parent's
// copy of the slave before it returns, and CuliBox's session pump starts only
// after Spawn's post-start work, so a child that prints and exits at once (an
// agent that fails fast, the abduco attach client of an agent that just ended,
// `env` in the containment test) could lose all of its output there. A reader
// that is already blocked in read(2) when the child starts makes that window
// irrelevant. Linux keeps unread output until the master reads it, so there
// this changes nothing.
package ptyrun

import (
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/creack/pty"
)

// readAheadMax bounds how far an Output reads ahead of its consumer. Past it the
// reader stops reading, so a child that writes faster than the session consumes
// blocks on its PTY, as it did when the session read the master itself.
const readAheadMax = 1 << 20

// Output drains a PTY master and hands the bytes to one consumer, in order,
// through Read.
type Output struct {
	max    int
	mu     sync.Mutex
	cond   *sync.Cond
	chunks [][]byte
	queued int           // bytes in chunks
	err    error         // the master's terminal read error, set once
	done   chan struct{} // closed when the reader goroutine has returned
}

func newOutput(master io.Reader, max int) *Output {
	o := &Output{max: max, done: make(chan struct{})}
	o.cond = sync.NewCond(&o.mu)
	go o.fill(master)
	return o
}

// fill is the master's only reader. It ends on the master's first read error,
// which Read returns once every byte before it has been taken. That error comes
// when the last holder of the slave closes it (EIO on Linux, EOF on macOS);
// closing the master does not end a read already blocked on it, because the
// master is a blocking descriptor on both systems, as it was before this
// package.
func (o *Output) fill(master io.Reader) {
	defer close(o.done)
	buf := make([]byte, 4096)
	for {
		o.mu.Lock()
		for o.queued >= o.max {
			o.cond.Wait()
		}
		o.mu.Unlock()

		n, err := master.Read(buf)
		o.mu.Lock()
		if n > 0 {
			o.chunks = append(o.chunks, append([]byte(nil), buf[:n]...))
			o.queued += n
		}
		if err != nil {
			o.err = err
		}
		o.cond.Broadcast()
		o.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// Read blocks until output or the master's read error is available. Output
// always comes first: the error is returned only once nothing is left.
func (o *Output) Read(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for len(o.chunks) == 0 && o.err == nil {
		o.cond.Wait()
	}
	if len(o.chunks) == 0 {
		return 0, o.err
	}
	n := copy(b, o.chunks[0])
	if n < len(o.chunks[0]) {
		o.chunks[0] = o.chunks[0][n:]
	} else {
		o.chunks[0] = nil
		o.chunks = o.chunks[1:]
	}
	o.queued -= n
	o.cond.Broadcast()
	return n, nil
}

// Start starts cmd on a new PTY of size ws, like pty.StartWithSize (its own
// session, the PTY as controlling terminal and as stdin, stdout and stderr), but
// with the master already being read when the child starts. It returns the
// master, for input, resizes and Close, and the Output its output comes from.
// On error nothing is left behind: the PTY is closed and its reader has ended.
func Start(cmd *exec.Cmd, ws *pty.Winsize) (*os.File, *Output, error) {
	return start(cmd, ws, readAheadMax)
}

func start(cmd *exec.Cmd, ws *pty.Winsize, max int) (*os.File, *Output, error) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		return nil, nil, err
	}
	if err := pty.Setsize(ptmx, ws); err != nil {
		_ = tty.Close()
		_ = ptmx.Close()
		return nil, nil, err
	}
	out := newOutput(ptmx, max)
	if cmd.Stdin == nil {
		cmd.Stdin = tty
	}
	if cmd.Stdout == nil {
		cmd.Stdout = tty
	}
	if cmd.Stderr == nil {
		cmd.Stderr = tty
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
	cmd.SysProcAttr.Setctty = true
	err = cmd.Start()
	// As in pty.StartWithAttrs: the child holds its own copies of the slave, and
	// the master's reads end once they are closed. On a failed Start this is the
	// slave's last close, which ends the reader: wait for it, then close the master.
	_ = tty.Close()
	if err != nil {
		<-out.done
		_ = ptmx.Close()
		return nil, nil, err
	}
	return ptmx, out, nil
}

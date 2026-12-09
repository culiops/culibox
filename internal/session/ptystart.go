package session

import (
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/creack/pty"
)

// ptyOutputMax bounds how far ptyOutput reads ahead of its consumer. Past it the
// reader stops reading, so a child that writes faster than the session consumes
// blocks on its PTY, as it did when the pump read the master itself. A var so a
// test can lower it.
var ptyOutputMax = 1 << 20

// ptyOutput drains a PTY master from before its child starts and hands the
// bytes to one consumer, in order, through Read.
//
// Why (#415): macOS discards what a child wrote to its PTY when the master has
// not read it about 0.6 s after the slave's last close (XNU ptsclose sets
// t_timeout to 60 ticks, ttywait times out, ttyflush drops the queue), and a
// master read after that returns EOF. A session's pump starts only after
// Spawn's post-start work, so a child that prints and exits at once could lose
// all of its output there. A reader that is already waiting when the child
// writes makes that window irrelevant. Linux keeps unread output until the
// master reads it, so there this changes nothing.
type ptyOutput struct {
	mu     sync.Mutex
	cond   *sync.Cond
	chunks [][]byte
	queued int   // bytes in chunks
	err    error // the master's terminal read error, set once
}

func newPTYOutput(master io.Reader) *ptyOutput {
	p := &ptyOutput{}
	p.cond = sync.NewCond(&p.mu)
	go p.fill(master)
	return p
}

// fill is the master's only reader. It ends on the master's first read error
// (the child side closed, or the master was closed), which Read then returns
// once every byte before it has been taken.
func (p *ptyOutput) fill(master io.Reader) {
	buf := make([]byte, 4096)
	for {
		p.mu.Lock()
		for p.queued >= ptyOutputMax {
			p.cond.Wait()
		}
		p.mu.Unlock()

		n, err := master.Read(buf)
		p.mu.Lock()
		if n > 0 {
			p.chunks = append(p.chunks, append([]byte(nil), buf[:n]...))
			p.queued += n
		}
		if err != nil {
			p.err = err
		}
		p.cond.Broadcast()
		p.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// Read blocks until output or the master's read error is available. Output
// always comes first: the error is returned only once nothing is left.
func (p *ptyOutput) Read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.chunks) == 0 && p.err == nil {
		p.cond.Wait()
	}
	if len(p.chunks) == 0 {
		return 0, p.err
	}
	n := copy(b, p.chunks[0])
	if n < len(p.chunks[0]) {
		p.chunks[0] = p.chunks[0][n:]
	} else {
		p.chunks[0] = nil
		p.chunks = p.chunks[1:]
	}
	p.queued -= n
	p.cond.Broadcast()
	return n, nil
}

// startOnPTY starts cmd on a new PTY of size ws, like pty.StartWithSize (its own
// session, the PTY as controlling terminal and as stdin, stdout and stderr), but
// with the master already being read when the child starts. It returns the
// master, for input, resizes and Close, and the reader its output comes from.
func startOnPTY(cmd *exec.Cmd, ws *pty.Winsize) (*os.File, *ptyOutput, error) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		return nil, nil, err
	}
	// After Start, as in pty.StartWithAttrs: the child holds its own copies, and
	// the master's reads end once the child's are closed. On a failed Start this
	// is the last slave close, which ends the reader.
	defer func() { _ = tty.Close() }()
	if err := pty.Setsize(ptmx, ws); err != nil {
		_ = ptmx.Close()
		return nil, nil, err
	}
	out := newPTYOutput(ptmx)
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
	if err := cmd.Start(); err != nil {
		_ = ptmx.Close()
		return nil, nil, err
	}
	return ptmx, out, nil
}

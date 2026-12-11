package mcpfwd

import (
	"bufio"
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/hostmatch"
)

// Refused is what a live check answers when an exchange must not go upstream:
// the text each request in the line is answered with, and the outcome.
type Refused struct{ Text, Outcome string }

// Config bounds one stream. The broker fills it from its exported limits.
type Config struct {
	// Host is the entry's host, named in the texts the stream writes itself.
	Host string
	// InFlight is how many exchanges of this stream may run at once (waiting
	// for a shared place counts); a line past it is answered at once with Busy
	// and OutcomeBusy.
	InFlight int
	Busy     string
	// Heartbeat: an empty line is written after this long with nothing
	// written.
	Heartbeat time.Duration
	// CloseGrace is how long exchanges in flight may finish once the body
	// ends; past it they are cancelled.
	CloseGrace time.Duration
	// Slots is shared by every stream of the broker: an exchange holds one of
	// its places from the live check to its end, and waits for one inside its
	// own 15 minutes. nil means no shared bound.
	Slots chan struct{}
}

// errGraceOver ends the exchanges still running CloseGrace after the body ended.
var errGraceOver = errors.New("close grace over")

// streamReadBuffer is how much of the body is buffered before a line is copied out.
const streamReadBuffer = 64 << 10

// Stream serves one box stream: it reads the box's JSON-RPC lines from body
// (one line at most maxLine bytes; a longer one is answered with a null-id
// error and skipped to the next newline, never held whole) and runs each as an
// exchange of its own, at most cfg.InFlight at once. Before every exchange up
// runs the live checks and returns the upstream, or a refusal, which answers
// the line and sends nothing. Reply lines are written to w whole, one at a
// time under one lock, each followed by "\n" and flush; an empty line is
// written every cfg.Heartbeat of quiet. rec gets one Result per exchange after
// it ends (refusals and notifications included); an error from rec ends the
// stream after that exchange, as does a failed write.
//
// When body ends, the exchanges in flight get cfg.CloseGrace, then the
// server's session (if one was given) is ended with a fresh live check and a
// context that is not the stream's, and Stream returns. When ctx ends, the
// exchanges in flight are cancelled and Stream returns at once. Stream may
// return while a Read of body is still blocked: the caller must unblock it
// (the broker sets a read deadline) before it lets go of body; nothing read
// after Stream returns is acted on.
func Stream(ctx context.Context, body io.Reader, w io.Writer, flush func() error, cfg Config, up func() (Upstream, *Refused), rec func(Result) error) error {
	host, ok := hostmatch.Normalize(cfg.Host)
	if !ok {
		host = "the server"
	}
	sctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	s := &stream{ctx: sctx, cancel: cancel, cfg: cfg, host: host, up: up, rec: rec, w: w, flush: flush,
		last: time.Now()}

	beat := make(chan struct{})
	beatDone := make(chan struct{})
	go func() { defer close(beatDone); s.heartbeat(beat) }()
	defer func() { close(beat); <-beatDone }()

	readDone := make(chan error, 1)
	go func() { readDone <- s.read(body) }()

	select {
	case err := <-readDone:
		if err != nil {
			s.end(err)
		} else {
			s.close()
			s.waitGrace()
		}
	case <-sctx.Done():
		s.close()
	}
	s.wg.Wait()

	s.mu.Lock()
	recErr, err := s.recErr, s.err
	s.mu.Unlock()
	if recErr == nil && s.st.SessionID() != "" {
		// A fresh live check: the DELETE carries the token, so it goes only
		// where an exchange still may. Not after a record failed: nothing more
		// goes upstream once the audit fails. Its own 5 s, not the stream's
		// ctx, which may be gone.
		if u, refused := up(); refused == nil {
			EndSession(context.WithoutCancel(ctx), u, &s.st)
		}
	}
	switch {
	case recErr != nil:
		return recErr
	case err != nil:
		return err
	}
	return context.Cause(ctx)
}

type stream struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	cfg    Config
	host   string
	up     func() (Upstream, *Refused)
	rec    func(Result) error
	st     State

	// wmu is held for one whole line (its bytes, "\n" and the flush).
	wmu   sync.Mutex
	w     io.Writer
	flush func() error
	last  time.Time // the last write
	werr  error

	mu       sync.Mutex
	inflight int
	closed   bool  // no exchange starts any more
	recErr   error // the first record failure
	err      error // the first write or read failure
	// wg counts the work that may write to w: exchanges, and the refusals the
	// reader answers itself. Stream waits for it, so nothing writes after it
	// returns.
	wg sync.WaitGroup
}

// end stops the stream with err (a write or read failure): exchanges in
// flight are cancelled.
func (s *stream) end(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.closed = true
	s.mu.Unlock()
	s.cancel(err)
}

func (s *stream) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

// waitGrace waits up to CloseGrace for the exchanges in flight; past it they
// are cancelled.
func (s *stream) waitGrace() {
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	t := time.NewTimer(s.cfg.CloseGrace)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		s.cancel(errGraceOver)
	case <-s.ctx.Done():
	}
}

// emit writes one reply line. The slice is not kept: it is written before
// emit returns.
func (s *stream) emit(line []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.werr != nil {
		return s.werr
	}
	err := s.writeLocked(line)
	if err != nil {
		s.werr = err
		s.end(err) // mu is never held while waiting for wmu
	}
	return err
}

var newline = []byte{'\n'}

func (s *stream) writeLocked(line []byte) error {
	if len(line) > 0 {
		if _, err := s.w.Write(line); err != nil {
			return err
		}
	}
	if _, err := s.w.Write(newline); err != nil {
		return err
	}
	if err := s.flush(); err != nil {
		return err
	}
	s.last = time.Now()
	return nil
}

// heartbeat writes an empty line after Heartbeat with nothing written, until
// stop closes.
func (s *stream) heartbeat(stop <-chan struct{}) {
	if s.cfg.Heartbeat <= 0 {
		return
	}
	t := time.NewTimer(s.cfg.Heartbeat)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		s.wmu.Lock()
		if s.werr == nil && time.Since(s.last) >= s.cfg.Heartbeat {
			if err := s.writeLocked(nil); err != nil {
				s.werr = err
				s.end(err)
			}
		}
		next := s.cfg.Heartbeat - time.Since(s.last)
		s.wmu.Unlock()
		if next <= 0 {
			next = s.cfg.Heartbeat
		}
		t.Reset(next)
	}
}

// stopped: no exchange starts any more.
func (s *stream) stopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// read reads the body line by line and starts an exchange for each. A line is
// copied out of the reader's buffer into its own slice (it outlives the next
// read); one over maxLine is dropped as it is read. It returns nil at the end
// of the body, or the read error.
func (s *stream) read(body io.Reader) error {
	br := bufio.NewReaderSize(body, streamReadBuffer)
	var line []byte
	over := false
	for {
		chunk, err := br.ReadSlice('\n')
		whole := err == nil
		if whole {
			chunk = chunk[:len(chunk)-1]
		}
		if !over {
			if len(line)+len(chunk) > maxLine {
				over, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if whole || (err == io.EOF && (over || len(line) > 0)) {
			if s.stopped() {
				return nil
			}
			if over {
				s.oversize()
			} else {
				s.dispatch(line)
			}
			line, over = nil, false
		}
		switch {
		case err == nil, errors.Is(err, bufio.ErrBufferFull):
			if s.stopped() {
				return nil
			}
		case err == io.EOF:
			return nil
		default:
			return err
		}
	}
}

// blank: a line of only whitespace is not a message.
func blank(line []byte) bool {
	for _, c := range line {
		if c != ' ' && c != '\t' && c != '\r' {
			return false
		}
	}
	return true
}

// oversize answers a line over maxLine. It was never held, so its id is
// unknown: the error carries a null id, as JSON-RPC answers a request whose id
// cannot be read.
func (s *stream) oversize() {
	start := time.Now()
	if !s.begin() {
		return
	}
	defer s.wg.Done()
	s.emit(appendErrorLine(nil, []byte("null"), errorMessage(textLineTooLarge)))
	s.record(Result{Outcome: OutcomeBadLine}, start)
}

// begin counts one piece of work that may write, unless the stream is closed.
func (s *stream) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.wg.Add(1)
	return true
}

// dispatch starts the exchange of one line, or answers it busy when the
// stream already has InFlight running.
func (s *stream) dispatch(line []byte) {
	if blank(line) {
		return
	}
	start := time.Now()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.wg.Add(1)
	if s.inflight >= s.cfg.InFlight {
		s.mu.Unlock()
		defer s.wg.Done()
		s.record(refuseLine(s.ctx, line, OutcomeBusy, s.cfg.Busy, s.emit), start)
		return
	}
	s.inflight++
	s.mu.Unlock()
	go s.exchange(line, start)
}

// exchange runs one line: a shared place (waited for inside the exchange's
// own 15 minutes), the live check, then the upstream.
func (s *stream) exchange(line []byte, start time.Time) {
	defer func() {
		s.mu.Lock()
		s.inflight--
		s.mu.Unlock()
		s.wg.Done()
	}()
	deadline := start.Add(exchangeTimeout)
	if s.cfg.Slots != nil {
		t := time.NewTimer(time.Until(deadline))
		select {
		case s.cfg.Slots <- struct{}{}:
			t.Stop()
			defer func() { <-s.cfg.Slots }()
		case <-s.ctx.Done():
			t.Stop()
			s.record(Result{Outcome: OutcomeCancelled}, start)
			return
		case <-t.C:
			s.record(refuseLine(s.ctx, line, OutcomeTimeout, textNoAnswer(s.host), s.emit), start)
			return
		}
	}
	if s.ctx.Err() != nil {
		s.record(Result{Outcome: OutcomeCancelled}, start)
		return
	}
	var res Result
	if u, refused := s.up(); refused != nil {
		res = refuseLine(s.ctx, line, refused.Outcome, refused.Text, s.emit)
	} else {
		res = exchangeBy(s.ctx, deadline, u, &s.st, line, s.emit)
	}
	s.record(res, start)
}

// record writes the exchange's row; a failure ends the stream.
func (s *stream) record(res Result, start time.Time) {
	res.Duration = time.Since(start)
	if err := s.rec(res); err != nil {
		s.mu.Lock()
		if s.recErr == nil {
			s.recErr = err
		}
		s.closed = true
		s.mu.Unlock()
		s.cancel(err)
	}
}

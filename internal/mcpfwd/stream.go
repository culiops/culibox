package mcpfwd

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/culiops/culibox/internal/hostmatch"
)

// Refused is what a live check answers when an exchange must not go upstream:
// the text each request in the line is answered with, and the outcome. Raw
// sends Text as the whole message, without the "CuliBox: " prefix (a text
// that already names CuliBox).
type Refused struct {
	Text, Outcome string
	Raw           bool
}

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
	// Places is shared by every stream of the broker: an exchange holds one
	// of its places, as Key (the box), from the live check to its end, and
	// waits for one inside its own 15 minutes. nil means no shared bound.
	Places *Places
	Key    string
	// Starts is shared by every stream of one session: an exchange takes one
	// of its tokens before it waits for a place, and waits for one inside its
	// own 15 minutes, so one session starts exchanges no faster than the
	// bucket allows. nil means no bound.
	Starts *Rate
	// Lines is shared by every stream of the broker: the request-line bytes
	// held in memory, in all and per Key. A line reserves maxLine when its
	// first byte arrives (waiting, and so not reading the body, until it can),
	// is copied to its exact size once read, keeps only that, and gives it
	// back when its exchange ends. nil means no shared bound.
	Lines *Budget
	// LineSilence: once a line has begun (its budget reserved), this long with
	// no byte from the box ends the stream, so a half-sent line cannot hold
	// its reservation forever. 0 means no bound.
	LineSilence time.Duration
	// LineTotal: once a line has begun, it must end within this long, else
	// the stream ends, so a box that trickles a byte now and then (never
	// silent for LineSilence) cannot hold its reservation forever either.
	// 0 means no bound.
	LineTotal time.Duration
	// EndUp is the check before the session-end DELETE when the stream
	// closes; nil means up. The DELETE is CuliBox's own clean-up of the
	// server's session, not an exchange of the box, so the broker's EndUp
	// checks the entry and its token but not that the session is still live.
	EndUp func() (Upstream, *Refused)
}

// errLineSilent ends a stream whose box went silent in the middle of a line.
var errLineSilent = errors.New("the box sent nothing in the middle of a line")

// errLineSlow ends a stream whose box did not finish a line within LineTotal.
var errLineSlow = errors.New("the box did not finish a line in time")

// errGraceOver ends the exchanges still running CloseGrace after the body ended.
var errGraceOver = errors.New("close grace over")

// errPanicked ends a stream whose reader panicked, or whose exchange panicked
// and whose answer to it, or its row, panicked too.
var errPanicked = errors.New("an exchange stopped on an internal error")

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
	go func() {
		// A panic while reading (a bug in CuliBox, on bytes from the box) ends
		// this stream, not culibox serve: read's own defer gives back the line
		// budget it holds, and the exchanges in flight are cancelled.
		defer func() {
			if recover() != nil {
				log.Printf("mcp: the stream to %s stopped reading on an internal error at %s; the stream ends", host, panicSite())
				readDone <- errPanicked
			}
		}()
		readDone <- s.read(body)
	}()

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
		endUp := cfg.EndUp
		if endUp == nil {
			endUp = up
		}
		if u, refused := endUp(); refused == nil {
			start := time.Now()
			if res := EndSession(context.WithoutCancel(ctx), u, &s.st); res.Sent {
				// The DELETE carried the token: it has its row.
				res.Duration = time.Since(start)
				if err := rec(res); err != nil {
					recErr = err
				}
			}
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

	// The mid-line clock (LineSilence and LineTotal).
	lastByte  atomic.Int64 // unix ns of the box's last byte
	lineStart time.Time    // when the line being read began; under silenceMu
	silenceMu sync.Mutex
	silence   *time.Timer // set while a line is being read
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
// read); one over maxLine is dropped as it is read. With cfg.Lines, a line
// reserves maxLine of it when its first byte arrives, so a line being read can
// always be finished and lines waiting for the budget hold nothing; once read,
// only the line's buffer stays reserved, until its exchange ends. It returns
// nil at the end of the body or when the stream stops, or the read error.
func (s *stream) read(body io.Reader) error {
	br := bufio.NewReaderSize(touchReader{body, s}, streamReadBuffer)
	var line []byte
	over := false
	var reserved int64 // budget held for the line being read
	defer func() { s.give(reserved); s.lineDone() }()
	for {
		if s.cfg.Lines != nil && reserved == 0 {
			if _, err := br.Peek(1); err != nil {
				if err == io.EOF {
					return nil
				}
				return err
			}
			if s.cfg.Lines.Reserve(s.ctx, s.cfg.Key, maxLine) != nil {
				return nil // the stream ended while waiting
			}
			reserved = maxLine
			s.lineBegun() // the line's clock starts once the line may be read
		}
		chunk, err := br.ReadSlice('\n')
		whole := err == nil
		if whole {
			chunk = chunk[:len(chunk)-1]
		}
		if !over {
			if len(line)+len(chunk) > maxLine {
				over, line = true, nil
			} else {
				line = appendCapped(line, chunk)
			}
		}
		if whole || (err == io.EOF && (over || len(line) > 0)) {
			if s.stopped() {
				return nil
			}
			s.lineDone()
			if !over && cap(line) > len(line) {
				// An exact copy, so a line waiting for its place holds no
				// growth slack.
				line = append(make([]byte, 0, len(line)), line...)
			}
			var held int64
			if reserved > 0 && !over {
				held = int64(cap(line)) // its buffer, which is now exactly the line
			}
			s.give(reserved - held) // only the line itself stays reserved
			reserved = 0
			if over {
				s.oversize()
			} else {
				s.dispatch(line, held)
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

// give returns n bytes of the line budget.
func (s *stream) give(n int64) {
	if s.cfg.Lines != nil && n > 0 {
		s.cfg.Lines.Release(s.cfg.Key, n)
	}
}

// touchReader notes the time of every byte the box sends, for LineSilence.
type touchReader struct {
	r io.Reader
	s *stream
}

func (t touchReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 {
		t.s.lastByte.Store(time.Now().UnixNano())
	}
	return n, err
}

// lineBegun starts the clock of a line: LineSilence with no byte, or LineTotal
// since now with the line not done, ends the stream.
func (s *stream) lineBegun() {
	if s.cfg.LineSilence <= 0 && s.cfg.LineTotal <= 0 {
		return
	}
	now := time.Now()
	s.lastByte.Store(now.UnixNano())
	s.silenceMu.Lock()
	defer s.silenceMu.Unlock()
	s.lineStart = now
	var check func()
	check = func() {
		s.silenceMu.Lock()
		defer s.silenceMu.Unlock()
		if s.silence == nil {
			return // the line was done
		}
		next, why := s.lineDue()
		if why != nil {
			s.silence = nil
			go s.end(why) // not under silenceMu
			return
		}
		s.silence = time.AfterFunc(next, check)
	}
	next, _ := s.lineDue()
	s.silence = time.AfterFunc(next, check)
}

// lineDue is how long until the line being read must be looked at again, or
// why it ends the stream now. silenceMu is held.
func (s *stream) lineDue() (time.Duration, error) {
	next := time.Duration(-1)
	if s.cfg.LineSilence > 0 {
		quiet := time.Since(time.Unix(0, s.lastByte.Load()))
		if quiet >= s.cfg.LineSilence {
			return 0, errLineSilent
		}
		next = s.cfg.LineSilence - quiet
	}
	if s.cfg.LineTotal > 0 {
		took := time.Since(s.lineStart)
		if took >= s.cfg.LineTotal {
			return 0, errLineSlow
		}
		if left := s.cfg.LineTotal - took; next < 0 || left < next {
			next = left
		}
	}
	return next, nil
}

// lineDone stops the line's clock.
func (s *stream) lineDone() {
	s.silenceMu.Lock()
	defer s.silenceMu.Unlock()
	if s.silence != nil {
		s.silence.Stop()
		s.silence = nil
	}
}

// appendCapped appends chunk to line, growing its buffer at most to maxLine
// (the caller checked the line fits), so the reserved maxLine always covers it.
func appendCapped(line, chunk []byte) []byte {
	if need := len(line) + len(chunk); need > cap(line) {
		grown := make([]byte, len(line), min(max(2*cap(line), need, 512), maxLine))
		copy(grown, line)
		line = grown
	}
	return append(line, chunk...)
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
// stream already has InFlight running. held is the line budget the line holds;
// whoever ends the line gives it back.
func (s *stream) dispatch(line []byte, held int64) {
	if blank(line) {
		s.give(held)
		return
	}
	start := time.Now()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.give(held)
		return
	}
	s.wg.Add(1)
	if s.inflight >= s.cfg.InFlight {
		s.mu.Unlock()
		defer s.wg.Done()
		defer s.give(held)
		s.record(refuseLine(s.ctx, line, OutcomeBusy, errorMessage(s.cfg.Busy), s.emit), start)
		return
	}
	s.inflight++
	s.mu.Unlock()
	go s.exchange(line, held, start)
}

// exchange runs one line: a start token of the session and a shared place
// (both waited for inside the exchange's own 15 minutes), the live check, then
// the upstream.
func (s *stream) exchange(line []byte, held int64, start time.Time) {
	defer func() {
		s.give(held)
		s.mu.Lock()
		s.inflight--
		s.mu.Unlock()
		s.wg.Done()
	}()
	// sent: the line may have gone upstream with the token, so a row is kept.
	sent := false
	defer func() {
		if recover() != nil {
			s.recovered(line, start, sent)
		}
	}()
	deadline := start.Add(exchangeTimeout)
	// waited answers a wait that did not end in time: cancelled with the
	// stream, else the 15 minutes passed.
	waited := func() {
		if s.ctx.Err() != nil {
			s.record(Result{Outcome: OutcomeCancelled}, start)
			return
		}
		s.record(refuseLine(s.ctx, line, OutcomeTimeout, errorMessage(textNoAnswer(s.host)), s.emit), start)
	}
	wctx, cancel := context.WithDeadline(s.ctx, deadline)
	defer cancel()
	if s.cfg.Starts.Wait(wctx) != nil {
		waited()
		return
	}
	if s.cfg.Places != nil {
		if s.cfg.Places.Acquire(wctx, s.cfg.Key) != nil {
			waited()
			return
		}
		defer s.cfg.Places.Release(s.cfg.Key)
	}
	if s.ctx.Err() != nil {
		s.record(Result{Outcome: OutcomeCancelled}, start)
		return
	}
	var res Result
	if u, refused := s.up(); refused != nil {
		msg := errorMessage(refused.Text)
		if refused.Raw {
			msg = rawMessage(refused.Text)
		}
		res = refuseLine(s.ctx, line, refused.Outcome, msg, s.emit)
	} else {
		sent = true
		res = exchangeBy(s.ctx, deadline, u, &s.st, line, s.emit)
	}
	s.record(res, start)
}

// recovered ends an exchange that panicked (a bug in CuliBox, on bytes from
// the box or the server), so the panic does not end culibox serve: the log
// names the host and the code's place, never the panic's value or a byte of
// the line or the reply; each request in the line gets the unreadable-reply
// error (one already answered may hear it twice); the row is written as for
// a reply CuliBox could not read. The exchange's place and line budget are
// given back by the defers that run around this, and the stream goes on. If
// the answer or the row panics too, the stream ends, as when a row fails.
func (s *stream) recovered(line []byte, start time.Time, sent bool) {
	log.Printf("mcp: an exchange with %s stopped on an internal error at %s; answered as unreadable", s.host, panicSite())
	defer func() {
		if recover() != nil {
			log.Printf("mcp: the answer to an exchange with %s that stopped on an internal error failed too; the stream ends", s.host)
			s.end(errPanicked)
		}
	}()
	res := refuseLine(s.ctx, line, OutcomeUpstreamStatus, errorMessage(textUnreadable(s.host)), s.emit)
	res.Sent = sent
	s.record(res, start)
}

// panicSite is where a panic being recovered happened, as up to 6 frames of
// this module's code (function and line, inner first): no argument and no
// value, so it can name no payload.
func panicSite() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(4, pcs)])
	var b strings.Builder
	n := 0
	for {
		f, more := frames.Next()
		if strings.HasPrefix(f.Function, "github.com/culiops/culibox/") && n < 6 {
			if n > 0 {
				b.WriteString(" < ")
			}
			b.WriteString(strings.TrimPrefix(f.Function, "github.com/culiops/culibox/internal/"))
			b.WriteString(":" + strconv.Itoa(f.Line))
			n++
		}
		if !more {
			break
		}
	}
	if n == 0 {
		return "an unknown place"
	}
	return b.String()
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

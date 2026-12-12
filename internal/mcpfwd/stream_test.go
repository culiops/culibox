package mcpfwd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sink is the box side of a stream: every Write and flush, in order, under a
// lock (Stream writes from several goroutines).
type sink struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	flushes int
	fail    error // every Write fails while set
	// lineDone is told about each flush that ends a line.
	lineDone chan struct{}
}

func (s *sink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return 0, s.fail
	}
	return s.buf.Write(p)
}

func (s *sink) flush() error {
	s.mu.Lock()
	s.flushes++
	ch := s.lineDone
	s.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return nil
}

// lines is what the box has read so far, split on "\n"; heartbeats are "".
func (s *sink) lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := strings.Split(s.buf.String(), "\n")
	return out[:len(out)-1]
}

// replies is lines without the heartbeats.
func (s *sink) replies() []string {
	var out []string
	for _, l := range s.lines() {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// recs collects the records of a stream.
type recs struct {
	mu   sync.Mutex
	rows []Result
	err  error
}

func (r *recs) rec(res Result) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, res)
	return r.err
}

func (r *recs) all() []Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Result(nil), r.rows...)
}

func (r *recs) outcomes() []string {
	var out []string
	for _, x := range r.all() {
		out = append(out, x.Outcome)
	}
	return out
}

func testConfig() Config {
	return Config{Host: testHost, InFlight: 8, Busy: "too many requests to linear at once.",
		Heartbeat: time.Hour, CloseGrace: 5 * time.Second}
}

// echoHandler answers each JSON-RPC request with its id and a result naming its
// method, as JSON; a notification gets 202. It counts requests.
func echoHandler(n *atomic.Int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		body, _ := io.ReadAll(r.Body)
		var id, method string
		if i := bytes.Index(body, []byte(`"id":`)); i >= 0 {
			rest := body[i+5:]
			j := bytes.IndexAny(rest, ",}")
			id = string(rest[:j])
		}
		if i := bytes.Index(body, []byte(`"method":"`)); i >= 0 {
			rest := body[i+10:]
			method = string(rest[:bytes.IndexByte(rest, '"')])
		}
		if id == "" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":`+id+`,"result":{"m":"`+method+`"}}`)
	}
}

func upOf(u Upstream) func() (Upstream, *Refused) {
	return func() (Upstream, *Refused) { return u, nil }
}

func TestStreamTwoLinesTwoReplies(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	var s sink
	var r recs
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"ping"}` + "\n"
	if err := Stream(context.Background(), strings.NewReader(body), &s, s.flush, testConfig(), upOf(e.up), r.rec); err != nil {
		t.Fatal(err)
	}
	got := s.replies()
	if len(got) != 2 {
		t.Fatalf("replies = %q", got)
	}
	want := map[string]bool{`{"jsonrpc":"2.0","id":1,"result":{"m":"tools/list"}}`: true, `{"jsonrpc":"2.0","id":2,"result":{"m":"ping"}}`: true}
	for _, l := range got {
		if !want[l] {
			t.Fatalf("reply %q not expected", l)
		}
	}
	rows := r.all()
	if len(rows) != 2 || n.Load() != 2 {
		t.Fatalf("rows %+v, upstream requests %d", rows, n.Load())
	}
	for _, x := range rows {
		if x.Outcome != OutcomeOK || x.Status != 200 || x.BytesUp == 0 || x.BytesDown == 0 || x.Duration <= 0 {
			t.Fatalf("row %+v", x)
		}
	}
	if s.flushes < 2 {
		t.Fatalf("%d flushes for 2 replies", s.flushes)
	}
}

// A notification is an exchange too: it has a row, and the box gets no line.
// Blank lines are not exchanges.
func TestStreamNotificationAndBlankLines(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	var s sink
	var r recs
	body := "\n  \r\n" + `{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n\n"
	if err := Stream(context.Background(), strings.NewReader(body), &s, s.flush, testConfig(), upOf(e.up), r.rec); err != nil {
		t.Fatal(err)
	}
	if got := s.replies(); len(got) != 0 {
		t.Fatalf("replies %q", got)
	}
	if o := r.outcomes(); len(o) != 1 || o[0] != OutcomeOK || n.Load() != 1 {
		t.Fatalf("outcomes %v, upstream %d", o, n.Load())
	}
}

// A line with no newline before the end of the body is still a line.
func TestStreamLastLineWithoutNewline(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	var s sink
	var r recs
	if err := Stream(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"ping"}`), &s, s.flush, testConfig(), upOf(e.up), r.rec); err != nil {
		t.Fatal(err)
	}
	wantLines(t, s.replies(), `{"jsonrpc":"2.0","id":7,"result":{"m":"ping"}}`)
}

// A refusal from the live check answers every request in the line with its
// text, records its outcome, and sends nothing upstream.
func TestStreamRefusedSendsNothing(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	var s sink
	var r recs
	up := func() (Upstream, *Refused) {
		return Upstream{}, &Refused{Text: "linear was removed from the library.", Outcome: OutcomeRemoved}
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n" + `[{"jsonrpc":"2.0","id":"a","method":"x"},{"jsonrpc":"2.0","method":"n"}]` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/x"}` + "\n"
	if err := Stream(context.Background(), strings.NewReader(body), &s, s.flush, testConfig(), up, r.rec); err != nil {
		t.Fatal(err)
	}
	got := s.replies()
	want := map[string]bool{errText("1", "linear was removed from the library."): true, errText(`"a"`, "linear was removed from the library."): true}
	if len(got) != 2 || !want[got[0]] || !want[got[1]] {
		t.Fatalf("replies %q", got)
	}
	if o := r.outcomes(); len(o) != 3 || o[0] != OutcomeRemoved || o[1] != OutcomeRemoved || o[2] != OutcomeRemoved {
		t.Fatalf("outcomes %v", o)
	}
	if n.Load() != 0 || e.dials.Load() != 0 {
		t.Fatalf("upstream requests %d, dials %d", n.Load(), e.dials.Load())
	}
}

// A line over 4 MiB is never held whole: it gets one error with a null id (its
// id cannot be read), a bad_line row, and the stream goes on at the next line.
func TestStreamOversizeLine(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	var s sink
	var r recs
	big := `{"jsonrpc":"2.0","id":1,"method":"x","params":{"p":"` + strings.Repeat("a", maxLine) + `"}}`
	body := big + "\n" + `{"jsonrpc":"2.0","id":2,"method":"ping"}` + "\n"
	ups := 0
	up := func() (Upstream, *Refused) { ups++; return e.up, nil }
	if err := Stream(context.Background(), strings.NewReader(body), &s, s.flush, testConfig(), up, r.rec); err != nil {
		t.Fatal(err)
	}
	wantLines(t, s.replies(), errText("null", textLineTooLarge), `{"jsonrpc":"2.0","id":2,"result":{"m":"ping"}}`)
	if o := r.outcomes(); len(o) != 2 || o[0] != OutcomeBadLine || o[1] != OutcomeOK {
		t.Fatalf("outcomes %v", o)
	}
	if n.Load() != 1 || ups != 1 {
		t.Fatalf("upstream requests %d, live checks %d", n.Load(), ups)
	}
}

// A line of exactly 4 MiB is a line; one byte more is not.
func TestStreamLineCapIsExact(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	pad := func(size int) string {
		head := `{"jsonrpc":"2.0","id":1,"method":"x","params":{"p":"`
		tail := `"}}`
		return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
	}
	for _, c := range []struct {
		size  int
		want  string
		reply string
	}{{maxLine, OutcomeOK, `{"jsonrpc":"2.0","id":1,"result":{"m":"x"}}`}, {maxLine + 1, OutcomeBadLine, errText("null", textLineTooLarge)}} {
		var s sink
		var r recs
		if err := Stream(context.Background(), strings.NewReader(pad(c.size)+"\n"), &s, s.flush, testConfig(), upOf(e.up), r.rec); err != nil {
			t.Fatal(err)
		}
		if o := r.outcomes(); len(o) != 1 || o[0] != c.want {
			t.Fatalf("size %d: outcomes %v, want %s", c.size, o, c.want)
		}
		wantLines(t, s.replies(), c.reply)
	}
}

// blockingUpstream holds every request until release is closed, and counts
// requests and those in flight.
type blockingUpstream struct {
	n, cur, peak atomic.Int64
	release      chan struct{}
	started      chan struct{}
	once         sync.Once
}

func newBlocking() *blockingUpstream {
	return &blockingUpstream{release: make(chan struct{}), started: make(chan struct{}, 1024)}
}

// blockingEnv is an upstream that holds requests. Its release is registered
// after the server's Close, so it runs first: a failed test ends instead of
// hanging on a held request.
func blockingEnv(t *testing.T) (*blockingUpstream, *env) {
	bu := newBlocking()
	e := newEnv(t, bu)
	t.Cleanup(bu.free)
	return bu, e
}

// free lets every held request answer; safe to call twice.
func (b *blockingUpstream) free() { b.once.Do(func() { close(b.release) }) }

func (b *blockingUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.n.Add(1)
	c := b.cur.Add(1)
	for {
		p := b.peak.Load()
		if c <= p || b.peak.CompareAndSwap(p, c) {
			break
		}
	}
	defer b.cur.Add(-1)
	body, _ := io.ReadAll(r.Body)
	b.started <- struct{}{}
	select {
	case <-b.release:
	case <-r.Context().Done():
		return
	}
	echoHandler(new(atomic.Int64))(w, &http.Request{Body: io.NopCloser(bytes.NewReader(body)), Header: r.Header})
}

func waitN(t *testing.T, ch chan struct{}, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d of %d arrived", i, n)
		}
	}
}

// Past InFlight exchanges at once, a line is answered at once with the busy
// text and mcp_busy, and nothing more goes upstream.
func TestStreamInFlightCap(t *testing.T) {
	bu, e := blockingEnv(t)
	var s sink
	var r recs
	cfg := testConfig()
	cfg.InFlight = 2
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Stream(context.Background(), pr, &s, s.flush, cfg, upOf(e.up), r.rec) }()
	io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"a"}`+"\n"+`{"jsonrpc":"2.0","id":2,"method":"b"}`+"\n")
	waitN(t, bu.started, 2)
	io.WriteString(pw, `{"jsonrpc":"2.0","id":3,"method":"c"}`+"\n")
	deadline := time.Now().Add(5 * time.Second)
	for len(s.replies()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	wantLines(t, s.replies(), errText("3", "too many requests to linear at once."))
	// The row is written just after the reply: wait for it.
	for len(r.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if o := r.outcomes(); len(o) != 1 || o[0] != OutcomeBusy {
		t.Fatalf("outcomes %v", o)
	}
	bu.free()
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if bu.n.Load() != 2 || bu.peak.Load() != 2 || len(r.all()) != 3 {
		t.Fatalf("upstream %d peak %d rows %v", bu.n.Load(), bu.peak.Load(), r.outcomes())
	}
}

// The shared places bound the exchanges in flight across streams: past them an
// exchange waits, inside its own 15 minutes; when those run out it gets the
// no-answer text and mcp_timeout, and nothing went upstream for it.
func TestStreamSharedSlots(t *testing.T) {
	bu, e := blockingEnv(t)
	places := NewPlaces(1, 1)
	cfg := testConfig()
	cfg.Places, cfg.Key = places, "box-a"

	var s1, s2 sink
	var r1, r2 recs
	p1r, p1w := io.Pipe()
	d1 := make(chan error, 1)
	go func() { d1 <- Stream(context.Background(), p1r, &s1, s1.flush, cfg, upOf(e.up), r1.rec) }()
	io.WriteString(p1w, `{"jsonrpc":"2.0","id":1,"method":"a"}`+"\n")
	waitN(t, bu.started, 1)

	// Stream 2 waits for the place; it is released before its time runs out.
	p2r, p2w := io.Pipe()
	d2 := make(chan error, 1)
	upCalls := new(atomic.Int64)
	up2 := func() (Upstream, *Refused) { upCalls.Add(1); return e.up, nil }
	go func() { d2 <- Stream(context.Background(), p2r, &s2, s2.flush, cfg, up2, r2.rec) }()
	io.WriteString(p2w, `{"jsonrpc":"2.0","id":2,"method":"b"}`+"\n")
	time.Sleep(100 * time.Millisecond)
	if bu.n.Load() != 1 || upCalls.Load() != 0 {
		t.Fatalf("stream 2 did not wait: upstream %d, live checks %d", bu.n.Load(), upCalls.Load())
	}
	bu.free()
	p1w.Close()
	p2w.Close()
	if err := <-d1; err != nil {
		t.Fatal(err)
	}
	if err := <-d2; err != nil {
		t.Fatal(err)
	}
	wantLines(t, s2.replies(), `{"jsonrpc":"2.0","id":2,"result":{"m":"b"}}`)
	if bu.peak.Load() != 1 {
		t.Fatalf("peak %d with one shared place", bu.peak.Load())
	}

	// The wait counts against the exchange's own limit.
	old := exchangeTimeout
	exchangeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { exchangeTimeout = old })
	if err := places.Acquire(context.Background(), "box-b"); err != nil { // the one place is taken
		t.Fatal(err)
	}
	var s3 sink
	var r3 recs
	n := bu.n.Load()
	if err := Stream(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"c"}`+"\n"), &s3, s3.flush, cfg, upOf(e.up), r3.rec); err != nil {
		t.Fatal(err)
	}
	places.Release("box-b")
	wantLines(t, s3.replies(), errText("3", textNoAnswer(testHost)))
	if o := r3.outcomes(); len(o) != 1 || o[0] != OutcomeTimeout || bu.n.Load() != n {
		t.Fatalf("outcomes %v, upstream %d -> %d", o, n, bu.n.Load())
	}
}

// Quiet for Heartbeat: an empty line. Traffic resets the timer.
func TestStreamHeartbeat(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	var s sink
	var r recs
	cfg := testConfig()
	cfg.Heartbeat = 50 * time.Millisecond
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Stream(context.Background(), pr, &s, s.flush, cfg, upOf(e.up), r.rec) }()
	time.Sleep(300 * time.Millisecond)
	beats := len(s.lines())
	if beats < 3 || beats > 7 {
		t.Fatalf("%d heartbeats in 300 ms at 50 ms", beats)
	}
	for _, l := range s.lines() {
		if l != "" {
			t.Fatalf("a heartbeat is %q", l)
		}
	}
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	after := len(s.lines())
	time.Sleep(150 * time.Millisecond)
	if len(s.lines()) != after {
		t.Fatal("heartbeats after the stream ended")
	}
}

// When the body ends, exchanges in flight get CloseGrace to finish; their
// replies still reach the box.
func TestStreamCloseWaitsForInFlight(t *testing.T) {
	bu, e := blockingEnv(t)
	var s sink
	var r recs
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Stream(context.Background(), pr, &s, s.flush, testConfig(), upOf(e.up), r.rec) }()
	io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"a"}`+"\n")
	waitN(t, bu.started, 1)
	pw.Close()
	select {
	case <-done:
		t.Fatal("the stream ended with an exchange in flight")
	case <-time.After(100 * time.Millisecond):
	}
	bu.free()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantLines(t, s.replies(), `{"jsonrpc":"2.0","id":1,"result":{"m":"a"}}`)
}

// Past CloseGrace an exchange is cancelled: no line, a cancelled row.
func TestStreamCloseGraceEnds(t *testing.T) {
	_, e := blockingEnv(t)
	var s sink
	var r recs
	cfg := testConfig()
	cfg.CloseGrace = 100 * time.Millisecond
	done := make(chan error, 1)
	go func() {
		done <- Stream(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"a"}`+"\n"), &s, s.flush, cfg, upOf(e.up), r.rec)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("an exchange outlived the close grace")
	}
	if got := s.replies(); len(got) != 0 {
		t.Fatalf("replies %q", got)
	}
	if o := r.outcomes(); len(o) != 1 || o[0] != OutcomeCancelled {
		t.Fatalf("outcomes %v", o)
	}
}

// The stream's ctx ending (a session forgotten, the broker stopping) ends it at
// once, with the exchanges in flight cancelled.
func TestStreamCancelEnds(t *testing.T) {
	bu, e := blockingEnv(t)
	var s sink
	var r recs
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	defer pw.Close()
	// The broker unblocks the body read when ctx ends (a read deadline); a
	// closed pipe does the same here.
	stop := context.AfterFunc(ctx, func() { pr.CloseWithError(context.Canceled) })
	defer stop()
	done := make(chan error, 1)
	go func() { done <- Stream(ctx, pr, &s, s.flush, testConfig(), upOf(e.up), r.rec) }()
	io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"a"}`+"\n")
	waitN(t, bu.started, 1)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived its ctx")
	}
	if o := r.outcomes(); len(o) != 1 || o[0] != OutcomeCancelled {
		t.Fatalf("outcomes %v", o)
	}
	if got := s.replies(); len(got) != 0 {
		t.Fatalf("replies %q", got)
	}
}

// A record that cannot be written ends the stream after that exchange: the
// next line is never sent upstream.
func TestStreamRecordFailureEnds(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	var s sink
	r := recs{err: errors.New("disk full")}
	pr, pw := io.Pipe()
	stop := make(chan struct{})
	defer close(stop)
	done := make(chan error, 1)
	go func() { done <- Stream(context.Background(), pr, &s, s.flush, testConfig(), upOf(e.up), r.rec) }()
	io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"a"}`+"\n")
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream went on after a record failed")
	}
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v", err)
	}
	// A line read after the end is not exchanged.
	go io.WriteString(pw, `{"jsonrpc":"2.0","id":2,"method":"b"}`+"\n")
	time.Sleep(50 * time.Millisecond)
	pw.Close()
	if n.Load() != 1 || len(r.all()) != 1 {
		t.Fatalf("upstream %d rows %d", n.Load(), len(r.all()))
	}
}

// A box that is gone (a write fails) ends the stream.
func TestStreamWriteFailureEnds(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	s := sink{fail: errors.New("broken pipe")}
	var r recs
	pr, pw := io.Pipe()
	defer pw.Close()
	done := make(chan error, 1)
	go func() { done <- Stream(context.Background(), pr, &s, s.flush, testConfig(), upOf(e.up), r.rec) }()
	io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"a"}`+"\n")
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "broken pipe") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived its box")
	}
}

// The session the server gave the stream is ended once, after the body ends:
// a DELETE with a fresh live check, even when the stream's ctx is gone.
func TestStreamEndsServerSession(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		var mu sync.Mutex
		var methods []string
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			methods = append(methods, r.Method+" "+r.Header.Get("Mcp-Session-Id"))
			mu.Unlock()
			if r.Method == http.MethodDelete {
				return
			}
			io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "sess-9")
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
		}))
		var s sink
		var r recs
		ctx, cancel := context.WithCancel(context.Background())
		ups := new(atomic.Int64)
		up := func() (Upstream, *Refused) { ups.Add(1); return e.up, nil }
		pr, pw := io.Pipe()
		go func() {
			io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n")
			for len(s.replies()) == 0 {
				time.Sleep(5 * time.Millisecond)
			}
			if cancelled {
				// The row is written just after the reply, and an exchange
				// cancelled before then is recorded as cancelled: wait for it.
				for len(r.all()) == 0 {
					time.Sleep(5 * time.Millisecond)
				}
				cancel()
				pr.CloseWithError(context.Canceled)
				return
			}
			pw.Close()
		}()
		if err := Stream(ctx, pr, &s, s.flush, testConfig(), up, r.rec); err != nil && !cancelled {
			t.Fatal(err)
		}
		cancel()
		mu.Lock()
		got := strings.Join(methods, ",")
		mu.Unlock()
		if got != "POST ,DELETE sess-9" || ups.Load() != 2 {
			t.Fatalf("cancelled %v: requests %q, live checks %d", cancelled, got, ups.Load())
		}
		// The DELETE carries the token, so it has its own row.
		rows := r.all()
		if len(rows) != 2 || rows[0].Outcome != OutcomeOK || rows[1].Outcome != OutcomeSessionEnd || !rows[1].Sent ||
			rows[1].Status != 200 {
			t.Fatalf("cancelled %v: rows %+v", cancelled, rows)
		}
	}
}

// A session is not ended when the live check now refuses, nor after a record
// failed (nothing more goes upstream once the audit fails).
func TestStreamEndSessionNeedsTheLiveCheck(t *testing.T) {
	for _, c := range []string{"refused", "record"} {
		var deletes atomic.Int64
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				deletes.Add(1)
				return
			}
			io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "sess-9")
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
		}))
		var s sink
		var r recs
		calls := 0
		up := func() (Upstream, *Refused) {
			calls++
			if c == "refused" && calls > 1 {
				// A usable upstream beside the refusal: only the refusal stops the DELETE.
				return e.up, &Refused{Text: "x", Outcome: OutcomeTokenMissing}
			}
			return e.up, nil
		}
		if c == "record" {
			r.err = errors.New("disk full")
		}
		Stream(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`+"\n"), &s, s.flush, testConfig(), up, r.rec)
		if deletes.Load() != 0 {
			t.Fatalf("%s: a DELETE was sent", c)
		}
	}
}

// Replies of exchanges running at once are written whole, one line each, each
// followed by a flush.
func TestStreamRepliesAreWholeLines(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rest := body[bytes.Index(body, []byte(`"id":`))+5:]
		id := string(rest[:bytes.IndexByte(rest, ',')])
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 20; i++ {
			io.WriteString(w, `data: {"jsonrpc":"2.0","method":"notifications/progress","params":{"p":"`+strings.Repeat("x", 3000)+`"}}`+"\n\n")
			w.(http.Flusher).Flush()
		}
		io.WriteString(w, `data: {"jsonrpc":"2.0","id":`+id+`,"result":{}}`+"\n\n")
	}))
	var s sink
	var r recs
	var body strings.Builder
	for i := 1; i <= 8; i++ {
		body.WriteString(`{"jsonrpc":"2.0","id":` + string(rune('0'+i)) + `,"method":"a"}` + "\n")
	}
	if err := Stream(context.Background(), strings.NewReader(body.String()), &s, s.flush, testConfig(), upOf(e.up), r.rec); err != nil {
		t.Fatal(err)
	}
	got := s.replies()
	if len(got) != 8*21 {
		t.Fatalf("%d lines", len(got))
	}
	for _, l := range got {
		if !strings.HasPrefix(l, `{"jsonrpc":"2.0",`) || !strings.HasSuffix(l, `}`) || (len(l) > 200 && len(l) != len(got[0])) {
			t.Fatalf("a torn line: %.80q", l)
		}
	}
	if s.flushes < len(got) {
		t.Fatalf("%d flushes for %d lines", s.flushes, len(got))
	}
	if o := r.outcomes(); len(o) != 8 {
		t.Fatalf("outcomes %v", o)
	}
}

// A raw refusal is sent as its text alone, with no "CuliBox: " in front.
func TestStreamRawRefusal(t *testing.T) {
	var s sink
	var r recs
	up := func() (Upstream, *Refused) {
		return Upstream{}, &Refused{Text: "CuliBox store is locked — ask the operator to unlock it", Outcome: OutcomeStoreLocked, Raw: true}
	}
	if err := Stream(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"a"}`+"\n"), &s, s.flush, testConfig(), up, r.rec); err != nil {
		t.Fatal(err)
	}
	wantLines(t, s.replies(), `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"CuliBox store is locked — ask the operator to unlock it"}}`)
}

// A line reserves a whole line's worth of the shared budget when its first
// byte arrives. With a budget of one line, a second stream does not read (and
// sends nothing) while the first is reading or exchanging its line, and the
// bytes held never pass the budget.
func TestStreamLineBudget(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	budget := NewBudget(maxLine, maxLine)
	cfg := testConfig()
	cfg.Lines = budget

	var s1, s2 sink
	var r1, r2 recs
	p1r, p1w := io.Pipe()
	p2r, p2w := io.Pipe()
	d1, d2 := make(chan error, 1), make(chan error, 1)
	go func() { d1 <- Stream(context.Background(), p1r, &s1, s1.flush, cfg, upOf(e.up), r1.rec) }()
	io.WriteString(p1w, `{"jsonrpc":"2.0","id":1,`) // a line begun, not finished
	deadline := time.Now().Add(5 * time.Second)
	for budget.Held() != maxLine && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if budget.Held() != maxLine {
		t.Fatalf("held %d, want a whole line reserved", budget.Held())
	}
	go func() { d2 <- Stream(context.Background(), p2r, &s2, s2.flush, cfg, upOf(e.up), r2.rec) }()
	wrote := make(chan struct{})
	go func() { io.WriteString(p2w, `{"jsonrpc":"2.0","id":2,"method":"b"}`+"\n"); close(wrote) }()
	time.Sleep(200 * time.Millisecond)
	if n.Load() != 0 || len(r2.all()) != 0 {
		t.Fatalf("stream 2 went on without budget: upstream %d", n.Load())
	}
	io.WriteString(p1w, `"method":"a"}`+"\n")
	p1w.Close()
	if err := <-d1; err != nil {
		t.Fatal(err)
	}
	<-wrote
	p2w.Close()
	if err := <-d2; err != nil {
		t.Fatal(err)
	}
	wantLines(t, s1.replies(), `{"jsonrpc":"2.0","id":1,"result":{"m":"a"}}`)
	wantLines(t, s2.replies(), `{"jsonrpc":"2.0","id":2,"result":{"m":"b"}}`)
	if budget.Peak() > maxLine || budget.Held() != 0 {
		t.Fatalf("peak %d (budget %d), held at the end %d", budget.Peak(), maxLine, budget.Held())
	}
}

// Busy refusals, blank lines and over-long lines give their bytes back too.
func TestStreamLineBudgetReturned(t *testing.T) {
	bu, e := blockingEnv(t)
	budget := NewBudget(64<<20, 64<<20)
	cfg := testConfig()
	cfg.Lines, cfg.InFlight = budget, 1
	var s sink
	var r recs
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Stream(context.Background(), pr, &s, s.flush, cfg, upOf(e.up), r.rec) }()
	io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"a"}`+"\n")
	waitN(t, bu.started, 1)
	io.WriteString(pw, "  \n"+`{"jsonrpc":"2.0","id":2,"method":"b"}`+"\n"+strings.Repeat("x", maxLine+10)+"\n")
	for len(r.all()) < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	// The line in flight holds exactly its own length (an exact copy, no
	// growth slack); the busy, blank and over-long lines hold nothing.
	if h, want := budget.Held(), int64(len(`{"jsonrpc":"2.0","id":1,"method":"a"}`)); h != want {
		t.Fatalf("held %d with one line of %d bytes in flight", h, want)
	}
	bu.free()
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if budget.Held() != 0 {
		t.Fatalf("held %d after the stream", budget.Held())
	}
}

// One key holds at most perKey places, even with places free.
func TestPlacesPerKey(t *testing.T) {
	p := NewPlaces(3, 2)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := p.Acquire(ctx, "a"); err != nil {
			t.Fatal(err)
		}
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := p.Acquire(short, "a"); err == nil {
		t.Fatal("a third place for one key")
	}
	if err := p.Acquire(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() { got <- p.Acquire(ctx, "a") }()
	time.Sleep(20 * time.Millisecond)
	p.Release("b") // a total place frees, but "a" is still at its share
	select {
	case <-got:
		t.Fatal("a key past its share got a place")
	case <-time.After(50 * time.Millisecond):
	}
	p.Release("a")
	if err := <-got; err != nil {
		t.Fatal(err)
	}
}

// A line that has begun and then goes silent for LineSilence ends the stream,
// and its reservation is given back.
func TestStreamLineSilence(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	budget := NewBudget(64<<20, 64<<20)
	cfg := testConfig()
	cfg.Lines, cfg.Key, cfg.LineSilence = budget, "box-a", 100*time.Millisecond
	var s sink
	var r recs
	pr, pw := io.Pipe()
	defer pw.Close()
	done := make(chan error, 1)
	go func() { done <- Stream(context.Background(), pr, &s, s.flush, cfg, upOf(e.up), r.rec) }()
	// A whole line, then a quiet stretch longer than LineSilence between lines:
	// only silence inside a line counts.
	io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"a"}`+"\n")
	time.Sleep(300 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("the stream ended between lines: %v", err)
	default:
	}
	// Bytes that keep coming inside one line keep it alive.
	io.WriteString(pw, `{"jsonrpc":"2.0",`)
	for i := 0; i < 5; i++ {
		time.Sleep(50 * time.Millisecond)
		io.WriteString(pw, ` `)
	}
	io.WriteString(pw, `"id":2,"method":"b"}`+"\n")
	// Line 2's answer first: the silence below ends the stream, and with it an
	// exchange still in flight.
	for deadline := time.Now().Add(5 * time.Second); len(s.replies()) < 2 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	// A line begun, then silence.
	io.WriteString(pw, `{"jsonrpc":"2.0","id":3,`)
	start := time.Now()
	select {
	case err := <-done:
		if !errors.Is(err, errLineSilent) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		pr.CloseWithError(errors.New("test over"))
		t.Fatal("a silent half-line held the stream")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %v", d)
	}
	pr.CloseWithError(errors.New("test over")) // the broker's kill
	deadline := time.Now().Add(2 * time.Second)
	for budget.Held() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if budget.Held() != 0 {
		t.Fatalf("held %d after the stream", budget.Held())
	}
	wantLines(t, s.replies(), `{"jsonrpc":"2.0","id":1,"result":{"m":"a"}}`, `{"jsonrpc":"2.0","id":2,"result":{"m":"b"}}`)
}

// A line that never goes silent for LineSilence but does not end within
// LineTotal of its first byte (a box trickling a byte now and then) ends the
// stream, and its reservation is given back.
func TestStreamLineTotal(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	budget := NewBudget(64<<20, 64<<20)
	cfg := testConfig()
	cfg.Lines, cfg.Key = budget, "box-a"
	cfg.LineSilence, cfg.LineTotal = time.Second, 2*time.Second // wide margins: the test must not flake under load
	var s sink
	var r recs
	pr, pw := io.Pipe()
	defer pw.Close()
	done := make(chan error, 1)
	go func() { done <- Stream(context.Background(), pr, &s, s.flush, cfg, upOf(e.up), r.rec) }()
	// A line that takes most of LineTotal but ends in time is served.
	io.WriteString(pw, `{"jsonrpc":"2.0",`)
	time.Sleep(600 * time.Millisecond)
	io.WriteString(pw, ` `)
	time.Sleep(600 * time.Millisecond)
	io.WriteString(pw, `"id":1,"method":"a"}`+"\n")
	// Line 1's answer first: the trickle below ends the stream, and with it an
	// exchange still in flight.
	for deadline := time.Now().Add(5 * time.Second); len(s.replies()) < 1 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	// A trickle: a byte every 50 ms, never silent, never done.
	stop := make(chan struct{})
	trickled := make(chan struct{})
	go func() {
		defer close(trickled)
		io.WriteString(pw, `{"jsonrpc":"2.0","id":2,`)
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				if _, err := io.WriteString(pw, ` `); err != nil {
					return
				}
			}
		}
	}()
	start := time.Now()
	select {
	case err := <-done:
		if !errors.Is(err, errLineSlow) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(10 * time.Second):
		close(stop)
		pr.CloseWithError(errors.New("test over"))
		<-trickled
		t.Fatal("a trickled line held the stream")
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("took %v", d)
	}
	close(stop)
	pr.CloseWithError(errors.New("test over")) // the broker's kill
	<-trickled
	deadline := time.Now().Add(2 * time.Second)
	for budget.Held() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if budget.Held() != 0 {
		t.Fatalf("held %d after the stream", budget.Held())
	}
	wantLines(t, s.replies(), `{"jsonrpc":"2.0","id":1,"result":{"m":"a"}}`)
}

// One key holds at most its share of the line budget, so a box whose lines
// are pending cannot keep another box's line from being read.
func TestBudgetPerKey(t *testing.T) {
	b := NewBudget(2*maxLine, maxLine)
	ctx := context.Background()
	if err := b.Reserve(ctx, "a", maxLine); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := b.Reserve(short, "a", maxLine); err == nil {
		t.Fatal("box a got past its share")
	}
	if err := b.Reserve(ctx, "b", maxLine); err != nil {
		t.Fatal(err)
	}
	if b.HeldBy("a") != maxLine || b.HeldBy("b") != maxLine || b.Held() != 2*maxLine {
		t.Fatalf("held a %d b %d all %d", b.HeldBy("a"), b.HeldBy("b"), b.Held())
	}
	b.Release("a", maxLine)
	b.Release("b", maxLine)
	if b.Held() != 0 || b.HeldBy("a") != 0 {
		t.Fatalf("held %d after release", b.Held())
	}
}

// Waiters are served in the order they came: a release never lets a later
// waiter overtake an earlier one that can take, so none starves.
func TestGateServesInOrder(t *testing.T) {
	p := NewPlaces(1, 1)
	ctx := context.Background()
	if err := p.Acquire(ctx, "holder"); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 8)
	for _, k := range []string{"k1", "k2", "k3", "k4"} {
		go func() {
			if err := p.Acquire(ctx, k); err == nil {
				got <- k
			}
		}()
		// Queued one after another.
		for deadline := time.Now().Add(2 * time.Second); ; {
			p.g.mu.Lock()
			n := len(p.g.q)
			p.g.mu.Unlock()
			if n == int(k[1]-'0') || time.Now().After(deadline) {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
	release := "holder"
	for _, want := range []string{"k1", "k2", "k3", "k4"} {
		p.Release(release)
		select {
		case k := <-got:
			if k != want {
				t.Fatalf("served %s, want %s", k, want)
			}
			release = k
		case <-time.After(2 * time.Second):
			t.Fatalf("%s was never served", want)
		}
	}
	p.Release(release)
}

// A waiter whose ctx ends leaves the queue and takes nothing; the queue goes
// on serving the others.
func TestGateWaiterGivesUp(t *testing.T) {
	p := NewPlaces(1, 1)
	ctx := context.Background()
	p.Acquire(ctx, "holder")
	short, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if err := p.Acquire(short, "quitter"); err == nil {
		t.Fatal("served while full")
	}
	got := make(chan error, 1)
	go func() { got <- p.Acquire(ctx, "next") }()
	time.Sleep(20 * time.Millisecond)
	p.Release("holder")
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	p.g.mu.Lock()
	q, used := len(p.g.q), p.used
	p.g.mu.Unlock()
	if q != 0 || used != 1 {
		t.Fatalf("queue %d, used %d", q, used)
	}
}

// A waiter served at the moment its ctx ends keeps what it was given (no
// place is lost): Acquire returns nil and the place is counted.
func TestGateServedAsCtxEnds(t *testing.T) {
	p := NewPlaces(1, 1)
	p.Acquire(context.Background(), "holder")
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() { got <- p.Acquire(ctx, "w") }()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		p.g.mu.Lock()
		n := len(p.g.q)
		p.g.mu.Unlock()
		if n == 1 {
			break
		}
	}
	p.g.mu.Lock()
	cancel()                          // the waiter wakes on ctx and waits for the lock...
	time.Sleep(20 * time.Millisecond) // ...while the place is handed to it
	p.used--
	delete(p.byKey, "holder")
	p.g.serveLocked()
	p.g.mu.Unlock()
	if err := <-got; err != nil {
		t.Fatalf("served as its ctx ended, Acquire = %v: the place is lost", err)
	}
	p.g.mu.Lock()
	used := p.used
	p.g.mu.Unlock()
	if used != 1 {
		t.Fatalf("used %d", used)
	}
	p.Release("w")
}

// A Rate lets burst starts go at once, then one per 1/perSec; a wait that its
// ctx ends gives its token back; nil does not bound.
func TestRateBurstThenPaced(t *testing.T) {
	if (*Rate)(nil).Wait(context.Background()) != nil {
		t.Fatal("a nil Rate bounded")
	}
	const noDeadline = "a wait with no deadline failed"
	r := NewRate(20, 3) // one per 50 ms
	begin := time.Now()
	for i := 0; i < 3; i++ {
		if r.Wait(context.Background()) != nil {
			t.Fatal(noDeadline)
		}
	}
	if r.Full() {
		t.Fatal("a spent bucket says full")
	}
	r.mu.Lock()
	before := r.tat
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	if r.Wait(ctx) == nil {
		t.Fatal("a fourth start went inside the burst")
	}
	r.mu.Lock()
	after := r.tat
	r.mu.Unlock()
	if !after.Equal(before) {
		t.Fatalf("the given-up wait kept its token: next empty at %v, was %v", after, before)
	}
	for i := 4; i <= 5; i++ {
		if r.Wait(context.Background()) != nil {
			t.Fatal(noDeadline)
		}
		if took, early := time.Since(begin), time.Duration(i-3)*50*time.Millisecond; took < early {
			t.Fatalf("start %d went %v after the burst, before %v", i, took, early)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if !r.Full() {
		t.Fatal("a bucket left alone did not fill")
	}
}

// panicWriter is the box side of a stream whose next Write panics while armed
// (once), as a bug on the reply path would.
type panicWriter struct {
	*sink
	armed atomic.Bool
}

func (p *panicWriter) Write(b []byte) (int, error) {
	if p.armed.CompareAndSwap(true, false) {
		panic("injected: " + string(b))
	}
	return p.sink.Write(b)
}

// A panic inside an exchange (on its reply path, after the line went
// upstream, or in the live check, before) does not end the process: that
// request gets the unreadable-reply error, the row says whether the line may
// have been sent, the log names no payload, the exchange's place and line
// budget are given back, and the stream goes on with the next line.
func TestStreamExchangePanicRecovered(t *testing.T) {
	for _, where := range []string{"reply", "live check"} {
		t.Run(where, func(t *testing.T) {
			var n atomic.Int64
			e := newEnv(t, echoHandler(&n))
			w := &panicWriter{sink: &sink{lineDone: make(chan struct{}, 8)}}
			var checks atomic.Int64
			up := func() (Upstream, *Refused) {
				if checks.Add(1) == 1 && where == "live check" {
					panic("injected in the live check: " + testToken)
				}
				return e.up, nil
			}
			w.armed.Store(where == "reply")
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			cfg := testConfig()
			cfg.Places, cfg.Key = NewPlaces(1, 1), "box"
			cfg.Lines = NewBudget(maxLine, maxLine)
			var r recs
			pr, pw := io.Pipe()
			done := make(chan error, 1)
			go func() { done <- Stream(context.Background(), pr, w, w.flush, cfg, up, r.rec) }()

			io.WriteString(pw, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"secret-tool"}}`+"\n")
			select {
			case <-w.lineDone:
			case <-time.After(10 * time.Second):
				t.Fatal("no answer to the line whose exchange panicked")
			}
			// One place in all: the next exchange runs only if the first gave
			// its place back.
			io.WriteString(pw, `{"jsonrpc":"2.0","id":2,"method":"ping"}`+"\n")
			pw.Close()
			if err := <-done; err != nil {
				t.Fatalf("the stream ended with %v", err)
			}
			wantLines(t, w.replies(), errText("1", textUnreadable(testHost)), `{"jsonrpc":"2.0","id":2,"result":{"m":"ping"}}`)
			rows := r.all()
			wantSent := where == "reply"
			if len(rows) != 2 || rows[0].Outcome != OutcomeUpstreamStatus || rows[0].Sent != wantSent || rows[1].Outcome != OutcomeOK {
				t.Fatalf("rows %+v", rows)
			}
			if want := int64(1); where == "live check" && n.Load() != want {
				t.Fatalf("upstream requests %d, want %d", n.Load(), want)
			}
			if h := cfg.Lines.Held(); h != 0 {
				t.Fatalf("line budget held %d after the stream", h)
			}
			if err := cfg.Places.Acquire(context.Background(), "other"); err != nil {
				t.Fatal(err)
			}
			got := logs.String()
			if !strings.Contains(got, "internal error") || !strings.Contains(got, testHost) || !strings.Contains(got, "mcpfwd.") {
				t.Fatalf("log %q", got)
			}
			for _, payload := range []string{"injected", "secret-tool", "tools/call", testToken, `"m":`} {
				if strings.Contains(got, payload) {
					t.Fatalf("the log holds %q: %q", payload, got)
				}
			}
		})
	}
}

// When the answer to a panicked exchange panics too, the stream ends (as a
// failed row ends it) and the process lives on.
func TestStreamExchangePanicTwiceEndsStream(t *testing.T) {
	var s sink
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	rec := func(Result) error { panic("injected in the row") }
	up := func() (Upstream, *Refused) { panic("injected in the live check") }
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	err := Stream(context.Background(), strings.NewReader(body), &s, s.flush, testConfig(), up, rec)
	if !errors.Is(err, errPanicked) {
		t.Fatalf("Stream = %v, want the internal-error end", err)
	}
	if strings.Contains(logs.String(), "injected") {
		t.Fatalf("the log holds the panic value: %q", logs.String())
	}
}

// panicReader gives first, then panics on the next Read, as a bug on the read
// path would.
type panicReader struct {
	first []byte
	reads int
}

func (p *panicReader) Read(b []byte) (int, error) {
	if p.reads++; p.reads == 1 {
		return copy(b, p.first), nil
	}
	panic("injected in the read: " + testToken)
}

// A panic in the stream's reader ends that stream with errPanicked, not the
// process: the line budget of the half-read line and of the line in flight and
// the exchange's place are given back, and the log names no payload.
func TestStreamReaderPanicEndsStream(t *testing.T) {
	var n atomic.Int64
	e := newEnv(t, echoHandler(&n))
	var s sink
	var r recs
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	cfg := testConfig()
	cfg.Places, cfg.Key = NewPlaces(1, 1), "box"
	cfg.Lines = NewBudget(2*maxLine, 2*maxLine)
	// A whole line (an exchange), then the start of a second one, which holds
	// a line's reservation when the next read panics.
	body := &panicReader{first: []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"secret-tool"}}` + "\n" + `{"jsonrpc":"2.0","id":2,`)}
	err := Stream(context.Background(), body, &s, s.flush, cfg, upOf(e.up), r.rec)
	if !errors.Is(err, errPanicked) {
		t.Fatalf("Stream = %v, want the internal-error end", err)
	}
	if h := cfg.Lines.Held(); h != 0 {
		t.Fatalf("line budget held %d after the stream", h)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cfg.Places.Acquire(ctx, "other"); err != nil {
		t.Fatalf("the exchange's place was not given back: %v", err)
	}
	got := logs.String()
	if !strings.Contains(got, "stopped reading on an internal error") || !strings.Contains(got, testHost) || !strings.Contains(got, "mcpfwd.") {
		t.Fatalf("log %q", got)
	}
	for _, payload := range []string{"injected", "secret-tool", "tools/call", testToken} {
		if strings.Contains(got, payload) {
			t.Fatalf("the log holds %q: %q", payload, got)
		}
	}
}

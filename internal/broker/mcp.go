package broker

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/mcpfwd"
	"github.com/culiops/culibox/internal/secretstore"
)

// The MCP route's limits (the 1b plan's Limits table, and the controller's
// broker-wide exchange cap); variables so tests can shrink them. The stream
// caps keep at least half of each broker connection budget (maxSockConns per
// box, maxDarwinConns and maxDarwinPerSource) for the credential routes.
var (
	MCPStreamsPerSession = 16
	MCPStreamsPerBox     = 32
	MCPStreamsTotal      = 128
	// MCPInFlight is the exchanges of one stream at once.
	MCPInFlight = 8
	// MCPExchangesTotal is the exchanges in flight across every stream of the
	// broker (one exchange can hold ~8-12 MiB, measured in Task 4); past it an
	// exchange waits for a place inside its own 15 minutes.
	MCPExchangesTotal = 32
	// MCPExchangesPerBox is the share of those one box may hold, so one box
	// (its own slow server, or not reading) cannot stall every other box.
	MCPExchangesPerBox = 16
	// MCPLineBudget bounds the request-line bytes held in memory across every
	// stream (lines being read, and lines waiting for or in their exchange).
	// A stream that cannot reserve its next line stops reading until it can.
	MCPLineBudget int64 = 256 << 20
	// MCPLineBudgetPerBox is the share of it one box may hold: 16 whole lines,
	// as many as its share of the exchange places.
	MCPLineBudgetPerBox int64 = 64 << 20
	// MCPStartsPerSecond and MCPStartsBurst bound how fast one session starts
	// exchanges, across all its streams: a token bucket, past which an
	// exchange waits for its token inside its own 15 minutes. Every exchange
	// that reaches the server writes an audit row, so this bounds the rows a
	// looping agent writes (and what it sends the server).
	MCPStartsPerSecond = 10
	MCPStartsBurst     = 20
	// MCPLineSilence: once a line has begun, this long with no byte from the
	// box ends the stream (the pipe writes a line in one go; heartbeats go the
	// other way), so a half-sent line cannot hold its reservation.
	MCPLineSilence = 30 * time.Second
	// MCPLineTotal: a line must end within this long of its first byte, so a
	// box that sends a byte just under every MCPLineSilence cannot hold its
	// reservation forever.
	MCPLineTotal  = 60 * time.Second
	MCPHeartbeat  = 30 * time.Second
	MCPCloseGrace = 30 * time.Second
	// MCPWriteStall bounds one write to the box: a box that reads nothing for
	// this long has its stream ended, so it cannot hold its places forever. The
	// same 5 minutes as a silent server (the Limits table).
	MCPWriteStall = 5 * time.Minute
)

// The MCP route's replies (draft words).
const (
	mcpDeniedReply = "This session did not load that library entry."
	mcpBusyReply   = "This session has too many open MCP connections."
)

// whyNotLoaded is the audit reason for an entry the session did not load.
const whyNotLoaded = "library entry not loaded"

// mcpNameRe is the Library entry name rule (config owns the pattern; broker
// must not import library).
var mcpNameRe = regexp.MustCompile(config.LibraryNamePattern)

// MCPSource holds the live Library entries and the live token entries, by
// name. The route checks a session's grant against them before every
// exchange.
type MCPSource interface {
	Entry(name string) (config.LibraryGrant, bool)
	Token(name string) (config.StaticToken, bool)
}

// mcpWiring is what SetMCP installs: the live entry and token source, the
// per-stream client factory and the shared exchange places and line budget.
// It is replaced whole, so a handler that loads it once sees one consistent
// set.
type mcpWiring struct {
	src    MCPSource
	client func(host string) *http.Client
	places *mcpfwd.Places // the exchanges in flight across every stream, with a per-box share
	lines  *mcpfwd.Budget // the request-line bytes held across every stream
}

// SetMCP turns on /v1/mcp/<entry>. client builds the HTTP client of one stream
// for the entry's host; production builds it on egress.PinnedTransport with no
// redirect. It is safe to call while the broker serves: the set is swapped
// whole, a request in progress keeps the set it loaded, and a nil src or client
// leaves the route answering 404, as does a recorder that cannot store exchange
// rows. Calling it again replaces the set; open streams keep the old one.
func (b *Broker) SetMCP(src MCPSource, client func(host string) *http.Client) {
	if src == nil || client == nil {
		b.mcp.Store(nil)
		return
	}
	b.mcp.Store(&mcpWiring{src: src, client: client,
		places: mcpfwd.NewPlaces(MCPExchangesTotal, MCPExchangesPerBox),
		lines:  mcpfwd.NewBudget(MCPLineBudget, MCPLineBudgetPerBox)})
}

// mcpSession is the cancel shared by one session's streams: Forget and
// CloseMCP end them all at once.
type mcpSession struct {
	ctx     context.Context
	cancel  context.CancelFunc
	streams int
}

// CloseMCP ends every MCP stream and refuses new ones (404). Call it before
// the broker's HTTP server shuts down: a stream is never idle, so Shutdown
// would otherwise wait for it.
func (b *Broker) CloseMCP() {
	b.mu.Lock()
	b.mcpClosing = true
	for sid, s := range b.mcpSess {
		s.cancel()
		delete(b.mcpSess, sid)
	}
	clear(b.mcpStarts)
	b.mu.Unlock()
}

// forgetMCPLocked ends the session's streams. b.mu is held.
func (b *Broker) forgetMCPLocked(sid string) {
	if s := b.mcpSess[sid]; s != nil {
		s.cancel()
		delete(b.mcpSess, sid)
	}
	delete(b.mcpStarts, sid)
}

// openMCP counts a new stream of sid in box, under the three caps. It returns
// the session's shared context, its start bucket and a release, or busy, or
// closed. The bucket outlives the session's streams while it is not full, so
// closing and opening streams does not refill it.
func (b *Broker) openMCP(sid, box string) (ctx context.Context, starts *mcpfwd.Rate, release func(), busy, closed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.mcpClosing {
		return nil, nil, nil, false, true
	}
	if b.mcpPerSession[sid] >= MCPStreamsPerSession || b.mcpPerBox[box] >= MCPStreamsPerBox || b.mcpTotal >= MCPStreamsTotal {
		return nil, nil, nil, true, false
	}
	starts = b.mcpStarts[sid]
	if starts == nil {
		starts = mcpfwd.NewRate(MCPStartsPerSecond, MCPStartsBurst)
		b.mcpStarts[sid] = starts
	}
	s := b.mcpSess[sid]
	if s == nil {
		c, cancel := context.WithCancel(b.baseCtx)
		s = &mcpSession{ctx: c, cancel: cancel}
		b.mcpSess[sid] = s
	}
	s.streams++
	b.mcpPerSession[sid]++
	b.mcpPerBox[box]++
	b.mcpTotal++
	var once sync.Once
	return s.ctx, starts, func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.mcpPerSession[sid]--; b.mcpPerSession[sid] <= 0 {
				delete(b.mcpPerSession, sid)
			}
			if b.mcpPerBox[box]--; b.mcpPerBox[box] <= 0 {
				delete(b.mcpPerBox, box)
			}
			b.mcpTotal--
			if s.streams--; s.streams == 0 && b.mcpSess[sid] == s {
				s.cancel()
				delete(b.mcpSess, sid)
			}
			if b.mcpPerSession[sid] == 0 && b.mcpStarts[sid] == starts && starts.Full() {
				delete(b.mcpStarts, sid) // a fresh bucket acts the same
			}
		})
	}, false, false
}

// grantNamed is the session's grant for the server called name (the agent's
// name for it, which is the entry's own unless a project chose several tokens).
func grantNamed(gs []config.LibraryGrant, name string) (config.LibraryGrant, bool) {
	for _, g := range gs {
		if g.Name == name {
			return g, true
		}
	}
	return config.LibraryGrant{}, false
}

// serveMCP is POST /v1/mcp/<entry>: one long stream of JSON-RPC lines that the
// broker forwards to the entry's server with its token. The box never sees the
// token, and never names an address: the upstream is the session's grant. A
// caller with the wrong rights is refused before anything goes upstream and
// before any token is read; every exchange runs the live checks first.
func (b *Broker) serveMCP(w http.ResponseWriter, r *http.Request) {
	wiring := b.mcp.Load() // once: the whole handler uses this one set
	if wiring == nil || b.mcpRec == nil {
		mcpNotFound(w, r) // fail closed: no source, client or exchange recorder
		return
	}
	if r.Method != http.MethodPost {
		mcpRefuse(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	name, ok := strings.CutPrefix(r.URL.Path, "/v1/mcp/")
	if !ok || !mcpNameRe.MatchString(name) {
		mcpNotFound(w, r)
		return
	}
	now := b.now()
	tok, hasBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	sid, nonce, ok := ParseToken(b.secret, tok)
	if !hasBearer || !ok {
		b.recordDenied(Row{Time: now, Provider: ProviderMCP, Outcome: OutcomeDeniedToken}) // the claimed id is unverified: never stored
		mcpRefuse(w, http.StatusUnauthorized, "not a CuliBox session")
		return
	}
	sv, found := b.lookup(sid)
	if !found || !sv.Live {
		b.Forget(sid)
	}
	if o, why := b.refusal(r, sid, sv, found, nonce, kindMCP); o != "" {
		b.recordDenied(Row{Time: now, SessionID: sid, Provider: ProviderMCP, Outcome: o, Error: why})
		mcpRefuse(w, http.StatusForbidden, deniedReply(sv, kindMCP)) // same text for every reason: no oracle to the box
		return
	}
	grant, ok := grantNamed(sv.Library, name)
	if !ok {
		b.recordDenied(Row{Time: now, SessionID: sid, Profile: sv.Agent, Provider: ProviderMCP, Outcome: OutcomeDeniedScope,
			Error: whyNotLoaded, Entry: name})
		mcpRefuse(w, http.StatusForbidden, deniedReply(sv, kindMCP))
		return
	}

	sctx, starts, release, busy, closed := b.openMCP(sid, sv.Box)
	switch {
	case closed:
		mcpNotFound(w, r)
		return
	case busy:
		if b.mcpRowDue(sid, name, mcpfwd.OutcomeBusy) {
			b.recordMCPRow(MCPRow{Time: now, SessionID: sid, Profile: sv.Agent, Entry: name, Host: grant.Host, Token: grant.Token, Outcome: mcpfwd.OutcomeBusy})
		}
		mcpRefuse(w, http.StatusTooManyRequests, mcpBusyReply)
		return
	}
	defer release()
	// Forget may have run between the first look and the count: look again
	// now that a later Forget is sure to find this stream.
	if sv2, found2 := b.lookup(sid); refusalReason(sv2, found2, nonce, kindMCP) != "" {
		b.recordDenied(Row{Time: now, SessionID: sid, Provider: ProviderMCP, Outcome: OutcomeDeniedSession,
			Error: refusalReason(sv2, found2, nonce, kindMCP)})
		mcpRefuse(w, http.StatusForbidden, deniedReply(sv, kindMCP))
		return
	}

	// The route's own deadlines, apart from the server's ReadTimeout and
	// WriteTimeout, which a long stream outlives.
	rc := http.NewResponseController(w)
	if rc.EnableFullDuplex() != nil || rc.SetReadDeadline(time.Time{}) != nil || rc.SetWriteDeadline(time.Time{}) != nil {
		mcpRefuse(w, http.StatusInternalServerError, "this connection cannot carry an MCP stream")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/x-ndjson")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "close") // the deadlines set here are never left on a reused connection
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}

	ctx, cancel := context.WithCancel(sctx)
	defer cancel()
	stopReq := context.AfterFunc(r.Context(), cancel) // the box hung up
	defer stopReq()
	out := &mcpWriter{w: w, rc: rc}
	body := &mcpBody{r: r.Body}
	// The stream's end (Forget, CloseMCP, the box gone) unblocks a read or a
	// write that waits on the box.
	stopKill := context.AfterFunc(ctx, out.kill)

	client := wiring.client(grant.Host)
	defer client.CloseIdleConnections()
	cfg := mcpfwd.Config{Host: grant.Host, InFlight: MCPInFlight, Busy: "too many requests to " + name + " at once.",
		Heartbeat: MCPHeartbeat, CloseGrace: MCPCloseGrace, Places: wiring.places, Key: sv.Box, Starts: starts, Lines: wiring.lines,
		LineSilence: MCPLineSilence, LineTotal: MCPLineTotal,
		// The session-end DELETE is CuliBox's clean-up of the server's session,
		// run when the stream closes (often because the session ended): it
		// checks the entry and its token, not that the session is live.
		EndUp: func() (mcpfwd.Upstream, *mcpfwd.Refused) { return b.mcpLive(wiring.src, sid, "", grant, client) }}
	up := func() (mcpfwd.Upstream, *mcpfwd.Refused) { return b.mcpLive(wiring.src, sid, nonce, grant, client) }
	rec := func(res mcpfwd.Result) error {
		// An exchange that may have reached the server is always recorded;
		// one refused before anything was sent is throttled.
		if !res.Sent && !b.mcpRowDue(sid, name, res.Outcome) {
			return nil
		}
		row := MCPRow{Time: b.now(), SessionID: sid, Profile: sv.Agent, Entry: name, Host: grant.Host, Token: grant.Token,
			Outcome: res.Outcome, BytesUp: res.BytesUp, BytesDown: res.BytesDown, Duration: res.Duration, Status: res.Status}
		if err := b.mcpRec.RecordMCP(row); err != nil {
			log.Printf("broker: MCP audit write failed (%v); the %q stream of %s ends", err, name, sid) // identifiers only
			return err
		}
		return nil
	}
	err := mcpfwd.Stream(ctx, body, out, out.flush, cfg, up, rec)
	if !stopKill() || err != nil {
		// Not a clean end of the body: the reply is cut, so the box sees an
		// incomplete stream, and a read still blocked on the box returns. When
		// the AfterFunc's kill had already started, this waits for it (kill
		// holds out.mu), so it never runs after the handler returns.
		out.kill()
	}
	body.close() // the body is not read once the handler returns
}

// mcpRefuse sends a refusal before the stream starts, at once, while the box
// may still hold its request body open (the pipe sends its headers, then waits
// on an idle agent's stdin). By default net/http reads up to 256 KiB of a body
// the handler left unread before it writes the reply, so the reply would wait
// on the box. Full duplex and Connection: close both skip that read (and the
// connection is never reused with an unread body); the flush sends the reply
// now; the read deadline then ends the drain net/http runs after the handler,
// so a box that keeps its body open holds no goroutine here.
func mcpRefuse(w http.ResponseWriter, status int, msg string) {
	mcpEarlyReply(w, func() { replyErr(w, status, msg) })
}

// mcpNotFound is http.NotFound sent the same way as mcpRefuse.
func mcpNotFound(w http.ResponseWriter, r *http.Request) {
	mcpEarlyReply(w, func() { http.NotFound(w, r) })
}

func mcpEarlyReply(w http.ResponseWriter, reply func()) {
	rc := http.NewResponseController(w)
	_ = rc.EnableFullDuplex() // not supported on every connection; Connection: close still holds
	w.Header().Set("Connection", "close")
	reply()
	_ = rc.Flush()
	_ = rc.SetReadDeadline(time.Now())
}

// mcpRowDue throttles the rows of refusals that sent nothing upstream: at
// most one per second per session, entry and outcome, so a looping or hostile
// box cannot grow the audit store without bound (as recordDenied does for the
// credential routes). The rest of that second is not written.
func (b *Broker) mcpRowDue(sid, entry, outcome string) bool {
	now := b.now()
	k := mcpRowKey{sid, entry, outcome}
	b.mcpRowMu.Lock()
	defer b.mcpRowMu.Unlock()
	if now.Sub(b.mcpRowPrune) >= deniedWindow {
		b.mcpRowPrune = now
		for key, t := range b.mcpRowLast {
			if now.Sub(t) >= deniedWindow {
				delete(b.mcpRowLast, key)
			}
		}
	}
	if t, ok := b.mcpRowLast[k]; ok && now.Sub(t) < deniedWindow {
		return false
	}
	b.mcpRowLast[k] = now
	return true
}

type mcpRowKey struct{ sid, entry, outcome string }

// recordMCPRow writes a row that ends nothing (a refusal at open): a failure
// is logged.
func (b *Broker) recordMCPRow(r MCPRow) {
	if err := b.mcpRec.RecordMCP(r); err != nil {
		log.Printf("broker: MCP audit write failed (%v)", err)
	}
}

// mcpLive is the check before every exchange: the session is still live and
// this spawn's (skipped with nonce "", for the session-end DELETE), the entry
// is still the one the session loaded, its token is still in Credentials and
// still lists the entry's host, and the store gives the value. Nothing is
// sent upstream on a refusal. The value lives only for the exchange it is
// returned for.
func (b *Broker) mcpLive(src MCPSource, sid, nonce string, g config.LibraryGrant, client *http.Client) (mcpfwd.Upstream, *mcpfwd.Refused) {
	if nonce != "" {
		// The session first, as at open: one that ended (or was replaced by a
		// new spawn) forwards nothing more, and its token is not read.
		sv, found := b.lookup(sid)
		if refusalReason(sv, found, nonce, kindMCP) != "" {
			return mcpfwd.Upstream{}, &mcpfwd.Refused{Text: mcpDeniedReply, Outcome: string(OutcomeDeniedSession)}
		}
	}
	// The entry the grant's server comes from: a grant written before an entry
	// could have several servers has no Entry, and its name is the entry's.
	entry := g.Entry
	if entry == "" {
		entry = g.Name
	}
	e, ok := src.Entry(entry)
	if !ok {
		return mcpfwd.Upstream{}, &mcpfwd.Refused{Text: g.Name + " was removed from the library.", Outcome: mcpfwd.OutcomeRemoved}
	}
	// A default grant's token is the entry's own and must still be. A chosen
	// grant's token was picked by the user and checked when the session started;
	// it is held to what is checked below (it exists and may still be sent to the
	// host), never to the entry's own token. The marker is explicit: it is not
	// inferred from the two names differing.
	if e.URL != g.URL || e.Host != g.Host || (!g.Chosen && e.Token != g.Token) || !e.Added.Equal(g.Added) {
		return mcpfwd.Upstream{}, &mcpfwd.Refused{
			Text:    g.Name + " changed in the library after this session started. Start a new session to use it.",
			Outcome: mcpfwd.OutcomeChanged}
	}
	missing := &mcpfwd.Refused{Text: "the token for " + g.Name + " is no longer in Credentials.", Outcome: mcpfwd.OutcomeTokenMissing}
	t, ok := src.Token(g.Token)
	if !ok {
		return mcpfwd.Upstream{}, missing
	}
	if !t.SendsBearerTo(g.Host) {
		return mcpfwd.Upstream{}, &mcpfwd.Refused{Text: "the token for " + g.Name + " no longer lists " + g.Host + ".",
			Outcome: mcpfwd.OutcomeTokenHost}
	}
	value, err := b.resolve.Resolve(t.Value)
	if errors.Is(err, credref.ErrLocked) {
		b.storeWasLocked(sid)
		return mcpfwd.Upstream{}, &mcpfwd.Refused{Text: storeLockedMsg, Outcome: mcpfwd.OutcomeStoreLocked, Raw: true}
	}
	var ue *secretstore.UnavailableError
	if errors.As(err, &ue) {
		log.Printf("broker: MCP token %q for %s: %s", g.Token, sid, sanitizeN(ue.Error(), maxUnavailableLen))
		return mcpfwd.Upstream{}, &mcpfwd.Refused{Text: boxUnavailableMsg(ue.Kind), Outcome: mcpfwd.OutcomeStoreUnavailable}
	}
	if err != nil || len(value) == 0 {
		if err != nil {
			log.Printf("broker: MCP token %q for %s unresolved: %s", g.Token, sid, sanitize(err.Error())) // names the reference, never the value
		}
		return mcpfwd.Upstream{}, missing
	}
	b.storeUnlocked(sid)
	return mcpfwd.Upstream{URL: g.URL, Host: g.Host, Token: value, Client: client}, nil
}

// mcpWriter is the box side of a stream. Every write is bounded by
// MCPWriteStall; kill (the stream's ctx ended) fails the write in progress and
// every later one at once.
type mcpWriter struct {
	w    http.ResponseWriter
	rc   *http.ResponseController
	mu   sync.Mutex
	dead bool
}

var errMCPStreamEnded = errors.New("MCP stream ended")

func (m *mcpWriter) arm() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dead {
		return errMCPStreamEnded
	}
	return m.rc.SetWriteDeadline(time.Now().Add(MCPWriteStall))
}

func (m *mcpWriter) Write(p []byte) (int, error) {
	if err := m.arm(); err != nil {
		return 0, err
	}
	return m.w.Write(p)
}

func (m *mcpWriter) flush() error {
	if err := m.arm(); err != nil {
		return err
	}
	return m.rc.Flush()
}

// kill ends the connection's reads and writes now: a read or write blocked on
// the box returns.
func (m *mcpWriter) kill() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dead {
		return
	}
	m.dead = true
	now := time.Now()
	_ = m.rc.SetWriteDeadline(now)
	_ = m.rc.SetReadDeadline(now)
}

// mcpBody is the request body as Stream reads it. close waits for a read in
// progress to return (kill unblocks it), and later reads see the end: the
// handler never returns while a read of its body runs.
type mcpBody struct {
	r       io.Reader
	mu      sync.Mutex
	done    bool
	reading sync.WaitGroup
}

func (g *mcpBody) Read(p []byte) (int, error) {
	g.mu.Lock()
	if g.done {
		g.mu.Unlock()
		return 0, io.EOF
	}
	g.reading.Add(1)
	g.mu.Unlock()
	defer g.reading.Done()
	return g.r.Read(p)
}

func (g *mcpBody) close() {
	g.mu.Lock()
	g.done = true
	g.mu.Unlock()
	g.reading.Wait()
}

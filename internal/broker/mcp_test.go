package broker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/mcpfwd"
	"github.com/culiops/culibox/internal/secretstore"
)

// The test entry: the httptest TLS certificate covers example.com.
const (
	mcpHost  = "example.com"
	mcpURL   = "https://example.com/mcp"
	mcpEntry = "linear"
	mcpTok   = "linear-tok"
)

var mcpAdded = time.Unix(1_799_000_000, 0)

func mcpGrant() config.LibraryGrant {
	return config.LibraryGrant{Name: mcpEntry, URL: mcpURL, Host: mcpHost, Token: mcpTok, Added: mcpAdded}
}

func mcpToken() config.StaticToken {
	return config.StaticToken{Name: mcpTok, Value: config.KeyRef{Type: "env", Var: "LINEAR_TOKEN"},
		Egress: []config.TokenEgress{{Host: mcpHost}}}
}

func mcpSessionView(gs ...config.LibraryGrant) SessionView {
	v := live()
	v.AWS = nil
	if len(gs) == 0 {
		gs = []config.LibraryGrant{mcpGrant()}
	}
	v.Library = gs
	return v
}

// fakeMCPSource is the live Library and token list, changed by the tests.
type fakeMCPSource struct {
	mu      sync.Mutex
	entries map[string]config.LibraryGrant
	tokens  map[string]config.StaticToken
}

func newMCPSource() *fakeMCPSource {
	return &fakeMCPSource{entries: map[string]config.LibraryGrant{mcpEntry: mcpGrant()},
		tokens: map[string]config.StaticToken{mcpTok: mcpToken()}}
}

func (f *fakeMCPSource) Entry(name string) (config.LibraryGrant, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries[name]
	return e, ok
}

func (f *fakeMCPSource) Token(name string) (config.StaticToken, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tokens[name]
	return t, ok
}

func (f *fakeMCPSource) change(fn func(f *fakeMCPSource)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// mcpUpstream is the entry's server: TLS, reached through the pinned
// transport with an injected dialer (R5). It counts requests and keeps the
// Authorization headers it saw.
type mcpUpstream struct {
	srv  *httptest.Server
	n    atomic.Int64
	mu   sync.Mutex
	auth []string
	h    http.HandlerFunc
}

// echoMCP answers a request with its id and {"ok":true}; a notification
// gets 202.
func echoMCP(w http.ResponseWriter, r *http.Request) {
	var msg struct {
		ID json.RawMessage `json:"id"`
	}
	body, _ := io.ReadAll(r.Body)
	json.Unmarshal(body, &msg)
	if len(msg.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(msg.ID)+`,"result":{"ok":true}}`)
}

func newMCPUpstream(t *testing.T, h http.HandlerFunc) *mcpUpstream {
	t.Helper()
	if h == nil {
		h = echoMCP
	}
	u := &mcpUpstream{h: h}
	u.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.n.Add(1)
		u.mu.Lock()
		u.auth = append(u.auth, r.Header.Get("Authorization"))
		u.mu.Unlock()
		u.h(w, r)
	}))
	u.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	u.srv.StartTLS()
	t.Cleanup(u.srv.Close)
	return u
}

// client is the per-stream client factory the broker is given: production's
// shape (pinned transport, no redirect) plus the test root.
func (u *mcpUpstream) client(host string) *http.Client {
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", u.srv.Listener.Addr().String())
		},
	}
	tr := egress.PinnedTransport(host, d)
	pool := x509.NewCertPool()
	pool.AddCert(u.srv.Certificate())
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: host}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (u *mcpUpstream) auths() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.auth...)
}

type mcpEnv struct {
	now *time.Time
	b   *Broker
	fr  *fakeResolver
	rec *memRec
	src *fakeMCPSource
	up  *mcpUpstream
}

func mcpSetup(t *testing.T, sessions map[string]SessionView, h http.HandlerFunc) mcpEnv {
	t.Helper()
	b, fr, rec, now := staticSetup(t, sessions)
	e := mcpEnv{now: now, b: b, fr: fr, rec: rec, src: newMCPSource(), up: newMCPUpstream(t, h)}
	b.SetMCP(e.src, e.up.client)
	return e
}

// mcpRows is a copy of the exchange rows so far.
func (m *memRec) mcpRows() []MCPRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]MCPRow(nil), m.mcp...)
}

// setVar shrinks a limit for one test.
func setVar[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// mcpServer serves the broker as a per-box socket of box does (the presenter
// is the box), over TCP so the test can dial it.
func mcpServer(t *testing.T, b *Broker, box string) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(b.Handler())
	srv.Config.BaseContext = func(net.Listener) context.Context { return withBox(context.Background(), box) }
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Start()
	t.Cleanup(srv.Close)
	t.Cleanup(b.CloseMCP) // runs first: open streams end, so Close does not wait on them
	return srv
}

// mcpConn is the pipe's side of one stream.
type mcpConn struct {
	pw    *io.PipeWriter
	resp  *http.Response
	lines chan string // every line, heartbeats as ""
	done  chan error  // the body's end: nil when it ended cleanly
}

// dialMCP opens a stream to entry with tok over client (a fresh transport per
// stream unless given).
func dialMCP(t *testing.T, base, tok, entry string, client *http.Client) *mcpConn {
	t.Helper()
	if client == nil {
		tr := &http.Transport{DisableKeepAlives: true}
		t.Cleanup(tr.CloseIdleConnections)
		client = &http.Client{Transport: tr}
	}
	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, base+"/v1/mcp/"+entry, pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/x-ndjson")
	resp, err := client.Do(req)
	if err != nil {
		pw.Close()
		t.Fatal(err)
	}
	c := &mcpConn{pw: pw, resp: resp, lines: make(chan string, 1024), done: make(chan error, 1)}
	t.Cleanup(func() { pw.Close(); resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		pw.Close()
		close(c.done)
		return c
	}
	go func() {
		br := bufio.NewReader(resp.Body)
		for {
			l, err := br.ReadString('\n')
			if err != nil {
				if err == io.EOF && l == "" {
					err = nil
				}
				c.done <- err
				return
			}
			c.lines <- strings.TrimSuffix(l, "\n")
		}
	}()
	return c
}

func (c *mcpConn) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(c.pw, line+"\n"); err != nil {
		t.Fatalf("send: %v", err)
	}
}

// next is the next line that is not a heartbeat.
func (c *mcpConn) next(t *testing.T) string {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case l := <-c.lines:
			if l != "" {
				return l
			}
		case err := <-c.done:
			t.Fatalf("stream ended (%v) before a line", err)
		case <-deadline:
			t.Fatal("no line in 10 s")
		}
	}
}

// end waits for the body's end and returns how it ended.
func (c *mcpConn) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-c.done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the stream did not end in 10 s")
	}
	return nil
}

func (c *mcpConn) body() string {
	b, _ := io.ReadAll(c.resp.Body)
	return string(b)
}

// mcpCall sends one request to the route through the handler, as a request
// presented from box (ctx), for the refusals that never open a stream.
func mcpCall(b *Broker, method, path, tok string, ctx func(context.Context) context.Context) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"))
	if ctx != nil {
		r = r.WithContext(ctx(r.Context()))
	}
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	w := httptest.NewRecorder()
	b.Handler().ServeHTTP(w, r)
	return w
}

func rpcErr(id, text string) string {
	m, _ := json.Marshal("CuliBox: " + text)
	return `{"jsonrpc":"2.0","id":` + id + `,"error":{"code":-32000,"message":` + string(m) + `}}`
}

func TestMCPRouteHappyPath(t *testing.T) {
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	if c.resp.StatusCode != 200 || c.resp.Header.Get("Content-Type") != "application/x-ndjson" || c.resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status %d headers %v", c.resp.StatusCode, c.resp.Header)
	}
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if l := c.next(t); l != `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` {
		t.Fatalf("reply 1 %q", l)
	}
	c.send(t, `{"jsonrpc":"2.0","id":"two","method":"tools/call","params":{"name":"x"}}`)
	if l := c.next(t); l != `{"jsonrpc":"2.0","id":"two","result":{"ok":true}}` {
		t.Fatalf("reply 2 %q", l)
	}
	c.pw.Close()
	if err := c.end(t); err != nil {
		t.Fatalf("the stream did not end cleanly: %v", err)
	}
	rows := e.rec.mcpRows()
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	for _, r := range rows {
		if r.SessionID != "claude-3" || r.Profile != "c" || r.Entry != mcpEntry || r.Host != mcpHost || r.Outcome != mcpfwd.OutcomeOK ||
			r.Status != 200 || r.BytesUp == 0 || r.BytesDown == 0 {
			t.Fatalf("row %+v", r)
		}
	}
	for _, a := range e.up.auths() {
		if a != "Bearer "+staticSecret {
			t.Fatalf("upstream Authorization %q", a)
		}
	}
	if e.up.n.Load() != 2 || e.fr.count() != 2 {
		t.Fatalf("upstream %d resolves %d: one live check per exchange", e.up.n.Load(), e.fr.count())
	}
	if rows := e.rec.snapshot(); len(rows) != 0 {
		t.Fatalf("credential rows %+v", rows)
	}
}

// The route is off (404) without a source, a client or a recorder that keeps
// exchange rows; a bad name is 404 and a GET is 405.
func TestMCPRouteNotFoundAndMethod(t *testing.T) {
	sessions := map[string]SessionView{"claude-3": mcpSessionView()}
	b, _, _, _ := staticSetup(t, sessions)
	if w := mcpCall(b, http.MethodPost, "/v1/mcp/linear", tokA("claude-3"), fromBox(testBox)); w.Code != 404 {
		t.Fatalf("no source: %d", w.Code)
	}
	noRec := New(secret, withTestBox(func(id string) (SessionView, bool) { s, ok := sessions[id]; return s, ok }), &fakeMinter{}, recOnly{})
	noRec.SetMCP(newMCPSource(), newMCPUpstream(t, nil).client)
	if w := mcpCall(noRec, http.MethodPost, "/v1/mcp/linear", tokA("claude-3"), fromBox(testBox)); w.Code != 404 {
		t.Fatalf("no MCP recorder: %d", w.Code)
	}
	e := mcpSetup(t, sessions, nil)
	for _, p := range []string{"/v1/mcp/", "/v1/mcp/Linear", "/v1/mcp/linear/x", "/v1/mcp/-x", "/v1/mcp/" + strings.Repeat("a", 64)} {
		if w := mcpCall(e.b, http.MethodPost, p, tokA("claude-3"), fromBox(testBox)); w.Code != 404 {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	if w := mcpCall(e.b, http.MethodGet, "/v1/mcp/linear", tokA("claude-3"), fromBox(testBox)); w.Code != 405 {
		t.Fatalf("GET: %d", w.Code)
	}
	if e.up.n.Load() != 0 || e.fr.count() != 0 {
		t.Fatal("something went upstream")
	}
}

// recOnly stores credential rows only: no RecordMCP.
type recOnly struct{}

func (recOnly) Record(Row) error { return nil }

// wantRefused: a 403 with the one text, nothing upstream, no token read.
func wantRefused(t *testing.T, e mcpEnv, w *httptest.ResponseRecorder, what string) {
	t.Helper()
	if w.Code != http.StatusForbidden || errorText(t, w) != mcpDeniedReply {
		t.Fatalf("%s: status %d body %s", what, w.Code, w.Body)
	}
	if e.up.n.Load() != 0 || e.fr.count() != 0 || len(e.rec.mcpRows()) != 0 {
		t.Fatalf("%s: upstream %d, resolves %d, exchange rows %d", what, e.up.n.Load(), e.fr.count(), len(e.rec.mcpRows()))
	}
}

func TestMCPRouteRefusesUnloadedEntry(t *testing.T) {
	notion := mcpGrant()
	notion.Name, notion.URL = "notion", "https://example.com/notion"
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(), "claude-4": mcpSessionView(notion)}, nil)
	e.src.change(func(f *fakeMCPSource) { f.entries["notion"] = notion })
	// An entry the session lacks, which no session has.
	wantRefused(t, e, mcpCall(e.b, http.MethodPost, "/v1/mcp/sentry", tokA("claude-3"), fromBox(testBox)), "unknown entry")
	oneRow(t, e.rec, "claude-3", OutcomeDeniedScope, ProviderMCP, whyNotLoaded)
	if r := e.rec.snapshot()[0]; r.Entry != "sentry" || r.Profile != "c" {
		t.Fatalf("row %+v", r)
	}
	// An entry another session loaded.
	e.rec.reset()
	*e.now = e.now.Add(time.Second) // past the denied-row throttle
	wantRefused(t, e, mcpCall(e.b, http.MethodPost, "/v1/mcp/notion", tokA("claude-3"), fromBox(testBox)), "another session's entry")
	oneRow(t, e.rec, "claude-3", OutcomeDeniedScope, ProviderMCP, whyNotLoaded)
}

func TestMCPRouteRefusesOtherBox(t *testing.T) {
	const boxA, boxB = "ab-box-aaaaaaaaaaaa", "ab-box-bbbbbbbbbbbb"
	sv := mcpSessionView()
	sv.Box = boxA
	env := boxSetup(t, map[string]SessionView{"claude-3": sv})
	src, up := newMCPSource(), newMCPUpstream(t, nil)
	env.b.SetMCP(src, up.client)
	e := mcpEnv{b: env.b, fr: env.fr, rec: env.rec, src: src, up: up}

	// Linux: box B's listener with A's token.
	wantRefused(t, e, mcpCall(e.b, http.MethodPost, "/v1/mcp/linear", tokA("claude-3"), fromBox(boxB)), "box B's socket")
	oneRow(t, e.rec, "claude-3", OutcomeDeniedBox, ProviderMCP, whyOtherBox)

	// Darwin: no per-box listener; the PROXY source is not box A's.
	e.rec.reset()
	*env.now = env.now.Add(time.Second)
	fs := &fakeBoxSource{ok: func(string, netip.Addr) bool { return false }}
	e.b.SetBoxSource(fs)
	w := mcpCall(e.b, http.MethodPost, "/v1/mcp/linear", tokA("claude-3"), func(ctx context.Context) context.Context { return ctx })
	wantRefused(t, e, w, "wrong PROXY source")
	if asked := fs.calls(); len(asked) != 1 || asked[0].box != boxA {
		t.Fatalf("box source asked %+v", asked)
	}
	oneRow(t, e.rec, "claude-3", OutcomeDeniedBox, ProviderMCP, whyOtherBox)

	// The shared socket: refused, the row names the MCP provider.
	e.rec.reset()
	*env.now = env.now.Add(time.Second)
	w = mcpCall(e.b, http.MethodPost, "/v1/mcp/linear", tokA("claude-3"), withShared)
	if w.Code != http.StatusForbidden || up.n.Load() != 0 || env.fr.count() != 0 {
		t.Fatalf("shared socket: %d", w.Code)
	}
	if rows := e.rec.snapshot(); len(rows) != 1 || rows[0].Provider != ProviderMCP || rows[0].Outcome != OutcomeDeniedBox {
		t.Fatalf("rows %+v", rows)
	}
}

func TestMCPRouteRefusesForgedToken(t *testing.T) {
	ended := mcpSessionView()
	ended.Live = false
	host := mcpSessionView()
	host.Boxed, host.Host = false, true
	noLib := mcpSessionView()
	noLib.Library = nil
	noLib.Tokens = []config.StaticToken{mcpToken()}
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(), "claude-4": ended, "host-1": host, "claude-5": noLib}, nil)

	// Wrong HMAC: 401, the claimed id is not stored.
	w := mcpCall(e.b, http.MethodPost, "/v1/mcp/linear", Token([]byte("another-secret-another-secret-xx"), "claude-3", nonceA), fromBox(testBox))
	if w.Code != http.StatusUnauthorized || e.up.n.Load() != 0 || e.fr.count() != 0 {
		t.Fatalf("forged: %d %s", w.Code, w.Body)
	}
	oneRow(t, e.rec, "", OutcomeDeniedToken, ProviderMCP, "")

	cases := []struct {
		what, sid, tok, why string
		ctx                 func(context.Context) context.Context
	}{
		{"wrong nonce", "claude-3", Token(secret, "claude-3", nonceB), "nonce mismatch", fromBox(testBox)},
		{"ended session", "claude-4", tokA("claude-4"), "not live", fromBox(testBox)},
		{"Host session with a valid token (R19)", "host-1", tokA("host-1"), "no binding",
			func(ctx context.Context) context.Context { return withHost(ctx, "host-1") }},
		{"no Library entry loaded", "claude-5", tokA("claude-5"), "no binding", fromBox(testBox)},
	}
	for _, c := range cases {
		e.rec.reset()
		wantRefused(t, e, mcpCall(e.b, http.MethodPost, "/v1/mcp/linear", c.tok, c.ctx), c.what)
		oneRow(t, e.rec, c.sid, OutcomeDeniedSession, ProviderMCP, c.why)
	}
}

// Every refusal of a caller's rights gets the same 403 text: no oracle.
func TestMCPDeniedRepliesSameText(t *testing.T) {
	ended := mcpSessionView()
	ended.Live = false
	host := mcpSessionView()
	host.Boxed, host.Host = false, true
	unboxed := mcpSessionView()
	unboxed.Boxed = false
	noLib := mcpSessionView()
	noLib.Library = nil
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(), "claude-4": ended, "host-1": host,
		"claude-5": noLib, "claude-6": unboxed}, nil)
	reqs := []struct {
		tok, path string
		ctx       func(context.Context) context.Context
	}{
		{tokA("claude-9"), "/v1/mcp/linear", fromBox(testBox)},                  // unknown session
		{tokA("claude-4"), "/v1/mcp/linear", fromBox(testBox)},                  // not live
		{Token(secret, "claude-3", nonceB), "/v1/mcp/linear", fromBox(testBox)}, // nonce
		{tokA("host-1"), "/v1/mcp/linear", func(ctx context.Context) context.Context { return withHost(ctx, "host-1") }},
		{tokA("host-1"), "/v1/mcp/linear", fromBox(testBox)},
		{tokA("claude-5"), "/v1/mcp/linear", fromBox(testBox)},               // no library
		{tokA("claude-6"), "/v1/mcp/linear", fromBox(testBox)},               // not boxed
		{tokA("claude-3"), "/v1/mcp/linear", fromBox("ab-box-ffffffffffff")}, // other box
		{tokA("claude-3"), "/v1/mcp/notion", fromBox(testBox)},               // not loaded
	}
	for i, r := range reqs {
		w := mcpCall(e.b, http.MethodPost, r.path, r.tok, r.ctx)
		if w.Code != http.StatusForbidden || errorText(t, w) != mcpDeniedReply {
			t.Fatalf("case %d: %d %s", i, w.Code, w.Body)
		}
	}
	if e.up.n.Load() != 0 || e.fr.count() != 0 {
		t.Fatal("a refusal went upstream or read the token")
	}
}

// Before every exchange: the entry and its token as the session loaded them,
// and the store. Each change gets its JSON-RPC error and outcome, and nothing
// goes upstream.
func TestMCPRouteLiveChecks(t *testing.T) {
	other := mcpToken()
	other.Name = "other-tok"
	cases := []struct {
		name    string
		change  func(e mcpEnv)
		text    string
		outcome string
	}{
		{"removed", func(e mcpEnv) { e.src.change(func(f *fakeMCPSource) { delete(f.entries, mcpEntry) }) },
			"linear was removed from the library.", mcpfwd.OutcomeRemoved},
		{"changed URL", func(e mcpEnv) {
			e.src.change(func(f *fakeMCPSource) {
				g := f.entries[mcpEntry]
				g.URL = "https://example.com/other"
				f.entries[mcpEntry] = g
			})
		}, "linear changed in the library after this session started. Start a new session to use it.", mcpfwd.OutcomeChanged},
		{"changed token name", func(e mcpEnv) {
			e.src.change(func(f *fakeMCPSource) {
				g := f.entries[mcpEntry]
				g.Token = other.Name
				f.entries[mcpEntry] = g
				f.tokens[other.Name] = other
			})
		}, "linear changed in the library after this session started. Start a new session to use it.", mcpfwd.OutcomeChanged},
		{"re-added", func(e mcpEnv) {
			e.src.change(func(f *fakeMCPSource) {
				g := f.entries[mcpEntry]
				g.Added = g.Added.Add(time.Minute)
				f.entries[mcpEntry] = g
			})
		}, "linear changed in the library after this session started. Start a new session to use it.", mcpfwd.OutcomeChanged},
		{"token removed", func(e mcpEnv) { e.src.change(func(f *fakeMCPSource) { delete(f.tokens, mcpTok) }) },
			"the token for linear is no longer in Credentials.", mcpfwd.OutcomeTokenMissing},
		{"token host removed", func(e mcpEnv) {
			e.src.change(func(f *fakeMCPSource) {
				t := f.tokens[mcpTok]
				t.Egress = []config.TokenEgress{{Host: "api.example.com"}}
				f.tokens[mcpTok] = t
			})
		}, "the token for linear no longer lists example.com.", mcpfwd.OutcomeTokenHost},
		{"token host on another port", func(e mcpEnv) {
			e.src.change(func(f *fakeMCPSource) {
				t := f.tokens[mcpTok]
				t.Egress = []config.TokenEgress{{Host: mcpHost, Port: 8443}}
				f.tokens[mcpTok] = t
			})
		}, "the token for linear no longer lists example.com.", mcpfwd.OutcomeTokenHost},
		{"token host now private", func(e mcpEnv) {
			e.src.change(func(f *fakeMCPSource) {
				t := f.tokens[mcpTok]
				t.Egress = []config.TokenEgress{{Host: mcpHost, Private: true}}
				f.tokens[mcpTok] = t
			})
		}, "the token for linear no longer lists example.com.", mcpfwd.OutcomeTokenHost},
		{"store locked", func(e mcpEnv) { e.fr.mu.Lock(); e.fr.err = credref.ErrLocked; e.fr.mu.Unlock() },
			storeLockedMsg, mcpfwd.OutcomeStoreLocked},
		{"store unavailable", func(e mcpEnv) {
			e.fr.mu.Lock()
			e.fr.err = &secretstore.UnavailableError{Kind: secretstore.KindAccess, Reason: "denied", StoreDir: "/home/u/.local/share/culibox/store"}
			e.fr.mu.Unlock()
		}, boxUnavailableMsg(secretstore.KindAccess), mcpfwd.OutcomeStoreUnavailable},
		{"value unreadable", func(e mcpEnv) { e.fr.mu.Lock(); e.fr.err = errors.New("env LINEAR_TOKEN: not set"); e.fr.mu.Unlock() },
			"the token for linear is no longer in Credentials.", mcpfwd.OutcomeTokenMissing},
		{"empty value", func(e mcpEnv) { e.b.SetResolver(emptyResolver{}) },
			"the token for linear is no longer in Credentials.", mcpfwd.OutcomeTokenMissing},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
			srv := mcpServer(t, e.b, testBox)
			conn := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
			conn.send(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
			if l := conn.next(t); l != `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` {
				t.Fatalf("before the change: %q", l)
			}
			// The first row is written just after its reply: wait for it, so
			// the refusal's row cannot come first.
			waitRows(t, e.rec, 1)
			c.change(e)
			conn.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"x"}}`)
			want := rpcErr("2", c.text)
			if c.outcome == mcpfwd.OutcomeStoreLocked {
				// storeLockedMsg already names CuliBox: sent as it is.
				m, _ := json.Marshal(storeLockedMsg)
				want = `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":` + string(m) + `}}`
			}
			if l := conn.next(t); l != want {
				t.Fatalf("got %q\nwant %q", l, want)
			}
			// A notification refused the same way in the same second: no line,
			// and its row is throttled (nothing went upstream).
			conn.send(t, `{"jsonrpc":"2.0","method":"notifications/cancelled"}`)
			conn.pw.Close()
			if err := conn.end(t); err != nil {
				t.Fatal(err)
			}
			if e.up.n.Load() != 1 {
				t.Fatalf("%d upstream requests: the refused exchanges went upstream", e.up.n.Load())
			}
			// The token is resolved last: a refusal of the entry, the token
			// entry or its host never reads it (one resolve: the first exchange).
			switch c.outcome {
			case mcpfwd.OutcomeRemoved, mcpfwd.OutcomeChanged, mcpfwd.OutcomeTokenHost:
				if e.fr.count() != 1 {
					t.Fatalf("%d resolves: the token was read for a refusal before the store", e.fr.count())
				}
			case mcpfwd.OutcomeTokenMissing:
				if c.name == "token removed" && e.fr.count() != 1 {
					t.Fatalf("%d resolves for a token that is gone", e.fr.count())
				}
			}
			rows := e.rec.mcpRows()
			if len(rows) != 2 || rows[0].Outcome != mcpfwd.OutcomeOK || rows[1].Outcome != c.outcome ||
				rows[1].BytesUp != 0 || rows[1].Status != 0 {
				t.Fatalf("rows %+v", rows)
			}
			if c.outcome == mcpfwd.OutcomeStoreLocked && !e.b.StoreLockedFor("claude-3") {
				t.Fatal("the session is not flagged store-locked")
			}
		})
	}
}

// emptyResolver resolves every reference to an empty value.
type emptyResolver struct{}

func (emptyResolver) Resolve(config.KeyRef) ([]byte, error) { return []byte{}, nil }

// A read that succeeds clears the store-locked flag.
func TestMCPRouteStoreUnlockedClearsFlag(t *testing.T) {
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	e.fr.mu.Lock()
	e.fr.err = credref.ErrLocked
	e.fr.mu.Unlock()
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	c.next(t)
	if !e.b.StoreLockedFor("claude-3") {
		t.Fatal("not flagged")
	}
	e.fr.mu.Lock()
	e.fr.err = nil
	e.fr.mu.Unlock()
	c.send(t, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if l := c.next(t); l != `{"jsonrpc":"2.0","id":2,"result":{"ok":true}}` {
		t.Fatalf("%q", l)
	}
	if e.b.StoreLockedFor("claude-3") {
		t.Fatal("still flagged after a read that succeeded")
	}
}

// A stream outlives the server's ReadTimeout and WriteTimeout, with traffic
// and idle with heartbeats. The real server's timeouts are pinned by
// TestBrokerServerTimeoutsAreSet in cmd/culibox; here the same four are
// shrunk to 200 ms.
func TestMCPRouteOutlivesServerTimeouts(t *testing.T) {
	setVar(t, &MCPHeartbeat, 100*time.Millisecond)
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	srv := httptest.NewUnstartedServer(e.b.Handler())
	srv.Config.BaseContext = func(net.Listener) context.Context { return withBox(context.Background(), testBox) }
	const d = 200 * time.Millisecond
	srv.Config.ReadHeaderTimeout, srv.Config.ReadTimeout, srv.Config.WriteTimeout, srv.Config.IdleTimeout = d, d, d, d
	srv.Start()
	t.Cleanup(srv.Close)
	t.Cleanup(e.b.CloseMCP)

	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	start := time.Now()
	id := 0
	for time.Since(start) < 2*time.Second {
		id++
		c.send(t, `{"jsonrpc":"2.0","id":`+itoa(id)+`,"method":"ping"}`)
		if l := c.next(t); l != `{"jsonrpc":"2.0","id":`+itoa(id)+`,"result":{"ok":true}}` {
			t.Fatalf("after %v: %q", time.Since(start), l)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Idle for 2 s: heartbeats keep coming.
	beats := 0
	idle := time.After(2 * time.Second)
wait:
	for {
		select {
		case l := <-c.lines:
			if l != "" {
				t.Fatalf("unexpected line %q", l)
			}
			beats++
		case err := <-c.done:
			t.Fatalf("the stream ended while idle: %v", err)
		case <-idle:
			break wait
		}
	}
	if beats < 10 {
		t.Fatalf("%d heartbeats in 2 s at 100 ms", beats)
	}
	c.send(t, `{"jsonrpc":"2.0","id":"last","method":"ping"}`)
	if l := c.next(t); l != `{"jsonrpc":"2.0","id":"last","result":{"ok":true}}` {
		t.Fatalf("after idle: %q", l)
	}
	c.pw.Close()
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestMCPRouteHeartbeat(t *testing.T) {
	setVar(t, &MCPHeartbeat, 50*time.Millisecond)
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	for i := 0; i < 3; i++ {
		select {
		case l := <-c.lines:
			if l != "" {
				t.Fatalf("a heartbeat is %q", l)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no heartbeat")
		}
	}
	if len(e.rec.mcpRows()) != 0 || e.up.n.Load() != 0 {
		t.Fatal("a heartbeat is an exchange")
	}
}

// blockMCP holds every request until release closes; started is told of each.
type blockMCP struct {
	release chan struct{}
	started chan struct{}
	cur     atomic.Int64
	peak    atomic.Int64
}

func newBlockMCP() *blockMCP {
	return &blockMCP{release: make(chan struct{}), started: make(chan struct{}, 1024)}
}

func (b *blockMCP) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	c := b.cur.Add(1)
	defer b.cur.Add(-1)
	for p := b.peak.Load(); c > p && !b.peak.CompareAndSwap(p, c); p = b.peak.Load() {
	}
	b.started <- struct{}{}
	select {
	case <-b.release:
	case <-r.Context().Done():
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	echoMCP(w, r)
}

func waitStarted(t *testing.T, ch chan struct{}, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatalf("%d of %d upstream requests started", i, n)
		}
	}
}

func TestMCPRouteCaps(t *testing.T) {
	setVar(t, &MCPStreamsPerSession, 2)
	setVar(t, &MCPStreamsPerBox, 3)
	setVar(t, &MCPStreamsTotal, 4)
	const boxA, boxB = testBox, "ab-box-bbbbbbbbbbbb"
	sB1, sB2 := mcpSessionView(), mcpSessionView()
	sB1.Box, sB2.Box = boxB, boxB
	e := mcpSetup(t, map[string]SessionView{"claude-1": mcpSessionView(), "claude-2": mcpSessionView(),
		"claude-3": sB1, "claude-4": sB2}, nil)
	srvA, srvB := mcpServer(t, e.b, boxA), mcpServer(t, e.b, boxB)

	busy := func(c *mcpConn, what string) {
		t.Helper()
		if c.resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(c.body(), mcpBusyReply) {
			t.Fatalf("%s: status %d", what, c.resp.StatusCode)
		}
	}
	// Per session: the third stream of claude-1 is refused.
	a1, a2 := dialMCP(t, srvA.URL, tokA("claude-1"), mcpEntry, nil), dialMCP(t, srvA.URL, tokA("claude-1"), mcpEntry, nil)
	busy(dialMCP(t, srvA.URL, tokA("claude-1"), mcpEntry, nil), "per session")
	if rows := e.rec.mcpRows(); len(rows) != 1 || rows[0].Outcome != mcpfwd.OutcomeBusy || rows[0].SessionID != "claude-1" || rows[0].Entry != mcpEntry {
		t.Fatalf("busy row %+v", rows)
	}
	// Per box: box A holds 2; claude-2 gets one more, then the box is full.
	a3 := dialMCP(t, srvA.URL, tokA("claude-2"), mcpEntry, nil)
	busy(dialMCP(t, srvA.URL, tokA("claude-2"), mcpEntry, nil), "per box")
	// Total: box B gets one, then the broker is full.
	b1 := dialMCP(t, srvB.URL, tokA("claude-3"), mcpEntry, nil)
	busy(dialMCP(t, srvB.URL, tokA("claude-4"), mcpEntry, nil), "total")
	for _, c := range []*mcpConn{a1, a2, a3, b1} {
		if c.resp.StatusCode != 200 {
			t.Fatalf("an allowed stream got %d", c.resp.StatusCode)
		}
	}
	// Released on return.
	a1.pw.Close()
	if err := a1.end(t); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		c := dialMCP(t, srvB.URL, tokA("claude-4"), mcpEntry, nil)
		if c.resp.StatusCode == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a released place was never given back")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e.up.n.Load() != 0 {
		t.Fatal("opening a stream went upstream")
	}
}

// Past MCPInFlight exchanges on one stream, a line gets the busy error at once;
// past MCPExchangesTotal across streams, an exchange waits for a place.
func TestMCPRouteInFlightCaps(t *testing.T) {
	setVar(t, &MCPInFlight, 2)
	setVar(t, &MCPExchangesTotal, 3)
	bm := newBlockMCP()
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(), "claude-4": mcpSessionView()}, bm.handle)
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"a"}`)
	c.send(t, `{"jsonrpc":"2.0","id":2,"method":"b"}`)
	waitStarted(t, bm.started, 2)
	c.send(t, `{"jsonrpc":"2.0","id":3,"method":"c"}`)
	if l := c.next(t); l != rpcErr("3", "too many requests to linear at once.") {
		t.Fatalf("%q", l)
	}
	waitRows(t, e.rec, 1) // the row is written just after the line
	if rows := e.rec.mcpRows(); len(rows) != 1 || rows[0].Outcome != mcpfwd.OutcomeBusy {
		t.Fatalf("rows %+v", rows)
	}

	// Broker-wide: 2 in flight on claude-3; claude-4 gets one place, its
	// second exchange waits.
	d := dialMCP(t, srv.URL, tokA("claude-4"), mcpEntry, nil)
	d.send(t, `{"jsonrpc":"2.0","id":4,"method":"d"}`)
	waitStarted(t, bm.started, 1)
	d.send(t, `{"jsonrpc":"2.0","id":5,"method":"e"}`)
	select {
	case <-bm.started:
		t.Fatal("a fourth exchange went upstream past the broker-wide cap of 3")
	case <-time.After(200 * time.Millisecond):
	}
	close(bm.release)
	got := map[string]bool{}
	for i := 0; i < 2; i++ {
		got[c.next(t)] = true
	}
	for i := 0; i < 2; i++ {
		got[d.next(t)] = true
	}
	for _, id := range []string{"1", "2", "4", "5"} {
		if !got[`{"jsonrpc":"2.0","id":`+id+`,"result":{"ok":true}}`] {
			t.Fatalf("no answer to %s: %v", id, got)
		}
	}
	if bm.peak.Load() != 3 {
		t.Fatalf("peak %d upstream at once, want 3", bm.peak.Load())
	}
}

// With MCPStreamsPerBox streams open on a box's own socket, the credential
// route on the same socket still answers.
func TestMCPCredentialRoutesStillAnswer(t *testing.T) {
	sv := mcpSessionView()
	sv.Box = bx
	sv.Tokens = []config.StaticToken{grafanaEntry()}
	e := mcpSetup(t, map[string]SessionView{"claude-3": sv}, nil)
	root := shortDir(t)
	socks := newBoxSockets(root)
	var srvs []*http.Server
	var smu sync.Mutex
	socks.Start(func(l net.Listener) {
		srv := &http.Server{Handler: e.b.Handler(), BaseContext: BaseContext, ErrorLog: log.New(io.Discard, "", 0)}
		smu.Lock()
		srvs = append(srvs, srv)
		smu.Unlock()
		go srv.Serve(l)
	})
	t.Cleanup(func() {
		smu.Lock()
		defer smu.Unlock()
		for _, s := range srvs {
			s.Close()
		}
	})
	t.Cleanup(socks.Close)
	t.Cleanup(e.b.CloseMCP)
	if _, err := socks.Acquire(bx); err != nil {
		t.Fatal(err)
	}
	sock := perBoxSock(root, bx)
	unixClient := func() *http.Client {
		tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}}
		t.Cleanup(tr.CloseIdleConnections)
		return &http.Client{Transport: tr}
	}
	setVar(t, &MCPStreamsPerSession, MCPStreamsPerBox) // the box's own cap is the one under test
	var conns []*mcpConn
	for i := 0; i < MCPStreamsPerBox; i++ {
		c := dialMCP(t, "http://broker", tokA("claude-3"), mcpEntry, unixClient())
		if c.resp.StatusCode != 200 {
			t.Fatalf("stream %d: %d", i, c.resp.StatusCode)
		}
		conns = append(conns, c)
	}
	if c := dialMCP(t, "http://broker", tokA("claude-3"), mcpEntry, unixClient()); c.resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("stream past the box cap: %d", c.resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodPost, "http://broker/v1/static/token", strings.NewReader(grafanaBody))
	req.Header.Set("Authorization", "Bearer "+tokA("claude-3"))
	resp, err := unixClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("static token with %d streams open: %d %s", len(conns), resp.StatusCode, b)
	}
}

// Forget ends the session's streams at once: an exchange in flight is
// cancelled, the box sees a cut stream, and the place is given back.
func TestMCPForgetClosesStreams(t *testing.T) {
	bm := newBlockMCP()
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(), "claude-4": mcpSessionView()}, bm.handle)
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	other := dialMCP(t, srv.URL, tokA("claude-4"), mcpEntry, nil)
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"a"}`)
	waitStarted(t, bm.started, 1)
	start := time.Now()
	e.b.Forget("claude-3")
	if err := c.end(t); err == nil {
		t.Fatal("a forgotten session's stream ended as if complete")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %v", d)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(e.rec.mcpRows()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if rows := e.rec.mcpRows(); len(rows) != 1 || rows[0].Outcome != mcpfwd.OutcomeCancelled {
		t.Fatalf("rows %+v", rows)
	}
	// Another session's stream is untouched.
	close(bm.release)
	other.send(t, `{"jsonrpc":"2.0","id":2,"method":"b"}`)
	if l := other.next(t); l != `{"jsonrpc":"2.0","id":2,"result":{"ok":true}}` {
		t.Fatalf("%q", l)
	}
	// CloseMCP (the broker stopping) ends every stream and opens none.
	e.b.CloseMCP()
	if err := other.end(t); err == nil {
		t.Fatal("CloseMCP left a stream complete")
	}
	if c := dialMCP(t, srv.URL, tokA("claude-4"), mcpEntry, nil); c.resp.StatusCode != http.StatusNotFound {
		t.Fatalf("after CloseMCP: %d", c.resp.StatusCode)
	}
	e.b.mu.Lock()
	open, sess := e.b.mcpTotal, len(e.b.mcpSess)
	e.b.mu.Unlock()
	if open != 0 || sess != 0 {
		t.Fatalf("%d streams, %d sessions still counted", open, sess)
	}
}

// A record that cannot be written ends the stream after that exchange: the
// box sees a cut stream and the next line never goes upstream.
func TestMCPRouteRecordFailureEndsStream(t *testing.T) {
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	e.rec.mu.Lock()
	e.rec.mcpErr = errors.New("disk full")
	e.rec.mu.Unlock()
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"a"}`)
	if l := c.next(t); l != `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` {
		t.Fatalf("%q", l)
	}
	if err := c.end(t); err == nil {
		t.Fatal("the stream ended as if complete after a record failed")
	}
	io.WriteString(c.pw, `{"jsonrpc":"2.0","id":2,"method":"b"}`+"\n")
	time.Sleep(100 * time.Millisecond)
	if e.up.n.Load() != 1 {
		t.Fatalf("%d upstream requests after the audit failed", e.up.n.Load())
	}
}

// The token's bytes appear in no reply, no log line and no row, whatever the
// path: success, every refusal, a server that echoes it.
func TestMCPNoTokenInLogsOrErrors(t *testing.T) {
	var logs bytes.Buffer
	var lmu sync.Mutex
	log.SetOutput(writerFunc(func(p []byte) (int, error) { lmu.Lock(); defer lmu.Unlock(); return logs.Write(p) }))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	echo := func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		// The server reflects the Authorization header, raw and escaped.
		a := r.Header.Get("Authorization")
		esc, _ := json.Marshal(a)
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"auth":`+string(esc)+`}}`)
	}
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, echo)
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	var replies []string
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"a"}`)
	replies = append(replies, c.next(t))
	for _, change := range []func(){
		func() { e.fr.mu.Lock(); e.fr.err = errors.New("store x: unreadable"); e.fr.mu.Unlock() },
		func() {
			e.fr.mu.Lock()
			e.fr.err = &secretstore.UnavailableError{Kind: secretstore.KindKeyLost, Reason: "gone"}
			e.fr.mu.Unlock()
		},
		func() { e.fr.mu.Lock(); e.fr.err = credref.ErrLocked; e.fr.mu.Unlock() },
		func() { e.src.change(func(f *fakeMCPSource) { delete(f.tokens, mcpTok) }) },
	} {
		change()
		c.send(t, `{"jsonrpc":"2.0","id":1,"method":"a"}`)
		replies = append(replies, c.next(t))
	}
	c.pw.Close()
	c.end(t)
	// Refusals at open.
	w := mcpCall(e.b, http.MethodPost, "/v1/mcp/notion", tokA("claude-3"), fromBox(testBox))
	replies = append(replies, w.Body.String())

	all := strings.Join(replies, "\n")
	lmu.Lock()
	all += "\n" + logs.String()
	lmu.Unlock()
	for _, r := range e.rec.mcpRows() {
		j, _ := json.Marshal(r)
		all += "\n" + string(j)
	}
	for _, r := range e.rec.snapshot() {
		j, _ := json.Marshal(r)
		all += "\n" + string(j)
	}
	if strings.Contains(all, staticSecret) {
		t.Fatalf("the token leaked:\n%s", all)
	}
	if replies[0] != rpcErr("1", "The reply from example.com contained the token, so CuliBox held it back.") {
		t.Fatalf("the echoed token reply: %q", replies[0])
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A session that ends between the first look and the stream's count (Forget
// ran in between, so it could not end this stream) is refused on the second
// look, before anything is read or sent.
func TestMCPRouteLooksAgainAfterCounting(t *testing.T) {
	var looks atomic.Int32
	b := New(secret, func(id string) (SessionView, bool) {
		sv := mcpSessionView()
		sv.Box = testBox
		if looks.Add(1) > 1 { // ended right after the first look
			sv.Live = false
		}
		return sv, true
	}, &fakeMinter{}, &memRec{})
	fr := &fakeResolver{}
	b.SetResolver(fr)
	up := newMCPUpstream(t, nil)
	b.SetMCP(newMCPSource(), up.client)
	srv := mcpServer(t, b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	if c.resp.StatusCode != http.StatusForbidden || !strings.Contains(c.body(), mcpDeniedReply) {
		t.Fatalf("status %d", c.resp.StatusCode)
	}
	b.mu.Lock()
	open := b.mcpTotal
	b.mu.Unlock()
	if open != 0 || up.n.Load() != 0 || fr.count() != 0 {
		t.Fatalf("open %d, upstream %d, resolves %d", open, up.n.Load(), fr.count())
	}
}

// Rows of refusals that sent nothing upstream are throttled to one per second
// per session, entry and outcome: a box sending 1000 refused lines in a burst
// writes one. Exchanges that reached the upstream are never throttled.
func TestMCPRefusalRowsThrottled(t *testing.T) {
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	var clock atomic.Int64
	clock.Store(e.now.UnixNano())
	e.b.now = func() time.Time { return time.Unix(0, clock.Load()) }
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)

	// 50 exchanges that reach the upstream, in the same second: 50 rows.
	for i := 0; i < 50; i++ {
		c.send(t, `{"jsonrpc":"2.0","id":`+itoa(i)+`,"method":"ping"}`)
		c.next(t)
	}
	waitRows(t, e.rec, 50)
	if rows := e.rec.mcpRows(); len(rows) != 50 || e.up.n.Load() != 50 {
		t.Fatalf("%d rows for 50 upstream exchanges (upstream %d)", len(rows), e.up.n.Load())
	}

	// 1000 refused lines in a burst (removed, or busy past the 8 in flight):
	// at most one row per outcome.
	e.src.change(func(f *fakeMCPSource) { delete(f.entries, mcpEntry) })
	var burst strings.Builder
	for i := 0; i < 1000; i++ {
		burst.WriteString(`{"jsonrpc":"2.0","id":` + itoa(i) + `,"method":"ping"}` + "\n")
	}
	go io.WriteString(c.pw, burst.String())
	for i := 0; i < 1000; i++ {
		if l := c.next(t); !strings.Contains(l, "was removed from the library") && !strings.Contains(l, "too many requests to linear") {
			t.Fatalf("line %d: %q", i, l)
		}
	}
	count := func(outcome string) int {
		n := 0
		for _, r := range e.rec.mcpRows() {
			if r.Outcome == outcome {
				n++
			}
		}
		return n
	}
	refused := func() int { return count(mcpfwd.OutcomeRemoved) }
	// A row is written just after its reply: wait for the first one.
	for deadline := time.Now().Add(5 * time.Second); refused() < 1 && time.Now().Before(deadline); {
		time.Sleep(2 * time.Millisecond)
	}
	if n, busy := refused(), count(mcpfwd.OutcomeBusy); n != 1 || busy > 1 {
		t.Fatalf("%d removed and %d busy rows for a burst of 1000 in one second", n, busy)
	}
	// The next second gets its row.
	clock.Add(int64(time.Second)) // atomic: the burst's last exchanges may still read it
	c.send(t, `{"jsonrpc":"2.0","id":"x","method":"ping"}`)
	c.next(t)
	for deadline := time.Now().Add(5 * time.Second); refused() < 2 && time.Now().Before(deadline); {
		time.Sleep(2 * time.Millisecond)
	}
	if n := refused(); n != 2 {
		t.Fatalf("%d refusal rows after a second passed, want 2", n)
	}
	if e.up.n.Load() != 50 {
		t.Fatal("a refusal went upstream")
	}

	// 429s at open are refusals too.
	setVar(t, &MCPStreamsPerSession, 1)
	for i := 0; i < 20; i++ {
		if d := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil); d.resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("open %d: %d", i, d.resp.StatusCode)
		}
	}
	// The same second as the burst's busy row (if it had one): still one.
	clock.Add(int64(time.Second)) // atomic: the burst's last exchanges may still read it
	before := count(mcpfwd.OutcomeBusy)
	for i := 0; i < 20; i++ {
		if d := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil); d.resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("open %d: %d", i, d.resp.StatusCode)
		}
	}
	if n := count(mcpfwd.OutcomeBusy) - before; n != 1 {
		t.Fatalf("%d busy rows for 40 refused opens in one second", n)
	}
}

// The request-line budget: with room for one line, a second stream stops
// reading (nothing goes upstream for it) until the first stream's line is
// done, and the bytes held never pass the budget.
func TestMCPRouteLineBudget(t *testing.T) {
	setVar(t, &MCPLineBudget, 4<<20) // one whole line
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(), "claude-4": mcpSessionView()}, nil)
	srv := mcpServer(t, e.b, testBox)
	a := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	b := dialMCP(t, srv.URL, tokA("claude-4"), mcpEntry, nil)
	io.WriteString(a.pw, `{"jsonrpc":"2.0","id":1,`) // a line begun
	deadline := time.Now().Add(5 * time.Second)
	for e.b.mcp.Load().lines.Held() != MCPLineBudget && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if h := e.b.mcp.Load().lines.Held(); h != MCPLineBudget {
		t.Fatalf("held %d, want the whole budget for the line being read", h)
	}
	go io.WriteString(b.pw, `{"jsonrpc":"2.0","id":2,"method":"b"}`+"\n")
	time.Sleep(200 * time.Millisecond)
	if e.up.n.Load() != 0 {
		t.Fatal("the second stream read past the budget")
	}
	io.WriteString(a.pw, `"method":"a"}`+"\n")
	if l := a.next(t); l != `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` {
		t.Fatalf("%q", l)
	}
	if l := b.next(t); l != `{"jsonrpc":"2.0","id":2,"result":{"ok":true}}` {
		t.Fatalf("%q", l)
	}
	if p := e.b.mcp.Load().lines.Peak(); p > MCPLineBudget {
		t.Fatalf("peak %d past the budget %d", p, MCPLineBudget)
	}
}

// One box holds at most MCPExchangesPerBox of the broker-wide places; another
// box still gets the rest.
func TestMCPRoutePerBoxShare(t *testing.T) {
	setVar(t, &MCPExchangesTotal, 4)
	setVar(t, &MCPExchangesPerBox, 2)
	const boxB = "ab-box-bbbbbbbbbbbb"
	sB := mcpSessionView()
	sB.Box = boxB
	var mu sync.Mutex
	perHost := map[string]int{}
	peak := map[string]int{}
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	started := make(chan struct{}, 64)
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		box := "a"
		if bytes.Contains(body, []byte(`"method":"b`)) {
			box = "b"
		}
		mu.Lock()
		perHost[box]++
		peak[box] = max(peak[box], perHost[box])
		mu.Unlock()
		defer func() { mu.Lock(); perHost[box]--; mu.Unlock() }()
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		echoMCP(w, r)
	}
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(), "claude-4": sB}, handler)
	srvA, srvB := mcpServer(t, e.b, testBox), mcpServer(t, e.b, boxB)
	a := dialMCP(t, srvA.URL, tokA("claude-3"), mcpEntry, nil)
	b := dialMCP(t, srvB.URL, tokA("claude-4"), mcpEntry, nil)
	for i := 1; i <= 3; i++ {
		a.send(t, `{"jsonrpc":"2.0","id":`+itoa(i)+`,"method":"a"}`)
	}
	waitStarted(t, started, 2)
	select {
	case <-started:
		t.Fatal("box A got a third place")
	case <-time.After(200 * time.Millisecond):
	}
	for i := 1; i <= 2; i++ {
		b.send(t, `{"jsonrpc":"2.0","id":`+itoa(i)+`,"method":"b"}`)
	}
	waitStarted(t, started, 2) // box B gets the two places box A could not take
	close(release)
	for i := 0; i < 3; i++ {
		a.next(t)
	}
	for i := 0; i < 2; i++ {
		b.next(t)
	}
	mu.Lock()
	defer mu.Unlock()
	if peak["a"] != 2 || peak["b"] != 2 {
		t.Fatalf("peak per box %v, want 2 each", peak)
	}
}

// The session-end DELETE carries the token, so it has its own row.
func TestMCPRouteSessionEndRow(t *testing.T) {
	var deletes atomic.Int64
	h := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-1")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
	}
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, h)
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	c.next(t)
	c.pw.Close()
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
	rows := e.rec.mcpRows()
	if deletes.Load() != 1 || len(rows) != 2 || rows[1].Outcome != mcpfwd.OutcomeSessionEnd || rows[1].Status != http.StatusNoContent ||
		rows[1].Entry != mcpEntry || rows[1].SessionID != "claude-3" {
		t.Fatalf("deletes %d, rows %+v", deletes.Load(), rows)
	}
}

// waitRows waits until at least n exchange rows are written.
func waitRows(t *testing.T, rec *memRec, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(rec.mcpRows()) < n && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
}

// A session that ends while its stream is open forwards nothing more: the next
// line is refused with the words a not-live session gets at open, nothing goes
// upstream and the token is not read. The session-end DELETE, CuliBox's own
// clean-up of the server's session, still runs when the stream closes.
func TestMCPRouteSessionEndsMidStream(t *testing.T) {
	var mu sync.Mutex
	sv := mcpSessionView()
	sv.Box = testBox
	b := New(secret, func(id string) (SessionView, bool) {
		mu.Lock()
		defer mu.Unlock()
		return sv, id == "claude-3"
	}, &fakeMinter{}, &memRec{})
	rec := b.mcpRec.(*memRec)
	fr := &fakeResolver{}
	b.SetResolver(fr)
	var deletes atomic.Int64
	up := newMCPUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes.Add(1)
			return
		}
		io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-1")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`)
	})
	b.SetMCP(newMCPSource(), up.client)
	srv := mcpServer(t, b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	c.next(t)
	n, resolves := up.n.Load(), fr.count()
	// The first row is written just after its reply: wait for it, so the
	// refusal's row cannot come first.
	waitRows(t, rec, 1)

	mu.Lock()
	sv.Live = false
	mu.Unlock()
	c.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"x"}}`)
	if l := c.next(t); l != rpcErr("2", mcpDeniedReply) {
		t.Fatalf("%q", l)
	}
	if up.n.Load() != n || fr.count() != resolves {
		t.Fatalf("upstream %d -> %d, resolves %d -> %d: an ended session forwarded", n, up.n.Load(), resolves, fr.count())
	}
	c.pw.Close()
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
	if deletes.Load() != 1 {
		t.Fatalf("%d DELETEs: the server's session was not ended", deletes.Load())
	}
	rows := rec.mcpRows()
	if len(rows) != 3 || rows[0].Outcome != mcpfwd.OutcomeOK || rows[1].Outcome != string(OutcomeDeniedSession) ||
		rows[2].Outcome != mcpfwd.OutcomeSessionEnd {
		t.Fatalf("rows %+v", rows)
	}
	// A new spawn under the same id (another nonce) is refused the same way.
	mu.Lock()
	sv.Live, sv.Nonce = true, nonceB
	mu.Unlock()
	if v, found := b.lookup("claude-3"); refusalReason(v, found, nonceA, kindMCP) == "" {
		t.Fatal("the old spawn's nonce still passes")
	}
}

// Box A's pending lines cannot keep box B's small request from being read: A
// holds at most its share of the line budget.
func TestMCPRouteLineBudgetPerBox(t *testing.T) {
	setVar(t, &MCPLineBudget, 8<<20)       // two whole lines
	setVar(t, &MCPLineBudgetPerBox, 4<<20) // one per box
	const boxB = "ab-box-bbbbbbbbbbbb"
	sB := mcpSessionView()
	sB.Box = boxB
	e := mcpSetup(t, map[string]SessionView{"claude-1": mcpSessionView(), "claude-2": mcpSessionView(), "claude-3": sB}, nil)
	srvA, srvB := mcpServer(t, e.b, testBox), mcpServer(t, e.b, boxB)
	a1 := dialMCP(t, srvA.URL, tokA("claude-1"), mcpEntry, nil)
	a2 := dialMCP(t, srvA.URL, tokA("claude-2"), mcpEntry, nil)
	io.WriteString(a1.pw, `{"jsonrpc":"2.0","id":1,`) // pending large lines of box A
	io.WriteString(a2.pw, `{"jsonrpc":"2.0","id":2,`)
	deadline := time.Now().Add(5 * time.Second)
	for e.b.mcp.Load().lines.HeldBy(testBox) != 4<<20 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if h := e.b.mcp.Load().lines.HeldBy(testBox); h != 4<<20 {
		t.Fatalf("box A holds %d, want its share of 4 MiB", h)
	}
	b := dialMCP(t, srvB.URL, tokA("claude-3"), mcpEntry, nil)
	b.send(t, `{"jsonrpc":"2.0","id":9,"method":"ping"}`)
	if l := b.next(t); l != `{"jsonrpc":"2.0","id":9,"result":{"ok":true}}` {
		t.Fatalf("%q", l)
	}
	if p := e.b.mcp.Load().lines.Peak(); p > MCPLineBudget {
		t.Fatalf("peak %d past %d", p, MCPLineBudget)
	}
}

// A line begun and then silent for MCPLineSilence ends the stream (the box
// sees a cut stream) and gives its reservation back.
func TestMCPRouteLineSilence(t *testing.T) {
	setVar(t, &MCPLineSilence, 200*time.Millisecond)
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	c.next(t)
	io.WriteString(c.pw, `{"jsonrpc":"2.0","id":2,`)
	start := time.Now()
	if err := c.end(t); err == nil {
		t.Fatal("a silent half-line ended the stream as if complete")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %v", d)
	}
	deadline := time.Now().Add(2 * time.Second)
	for e.b.mcp.Load().lines.Held() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if h := e.b.mcp.Load().lines.Held(); h != 0 {
		t.Fatalf("held %d after the stream ended", h)
	}
	if e.up.n.Load() != 1 {
		t.Fatal("the half-line went upstream")
	}
}

// A line trickled a byte at a time (never silent for MCPLineSilence) that
// does not end within MCPLineTotal ends the stream and gives its reservation
// back.
func TestMCPRouteLineTotal(t *testing.T) {
	setVar(t, &MCPLineSilence, 300*time.Millisecond)
	setVar(t, &MCPLineTotal, 500*time.Millisecond)
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	io.WriteString(c.pw, `{"jsonrpc":"2.0","id":2,`)
	stop := make(chan struct{})
	trickled := make(chan struct{})
	go func() {
		defer close(trickled)
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				if _, err := io.WriteString(c.pw, " "); err != nil {
					return
				}
			}
		}
	}()
	defer func() { close(stop); c.pw.Close(); <-trickled }()
	start := time.Now()
	if err := c.end(t); err == nil {
		t.Fatal("a trickled line ended the stream as if complete")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %v", d)
	}
	deadline := time.Now().Add(2 * time.Second)
	for e.b.mcp.Load().lines.Held() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if h := e.b.mcp.Load().lines.Held(); h != 0 {
		t.Fatalf("held %d after the stream ended", h)
	}
	if e.up.n.Load() != 0 {
		t.Fatal("the unfinished line went upstream")
	}
}

// A pre-stream refusal on a connection whose body the box holds open: the
// reply comes at once, and the broker then closes the connection itself
// rather than wait on the body it will never read.
func TestMCPRefusalDoesNotWaitOnBody(t *testing.T) {
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	srv := mcpServer(t, e.b, testBox)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = io.WriteString(conn, "POST /v1/mcp/other-entry HTTP/1.1\r\nHost: b\r\nAuthorization: Bearer "+tokA("claude-3")+
		"\r\nContent-Type: application/x-ndjson\r\nTransfer-Encoding: chunked\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("no reply while the body is open: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), mcpDeniedReply) {
		t.Fatalf("status %d body %q err %v", resp.StatusCode, body, err)
	}
	if _, err := br.ReadByte(); err != io.EOF {
		t.Fatalf("the broker kept the connection open (%v)", err)
	}
}

// One session starts exchanges no faster than its bucket allows (the ruling:
// 10 a second, burst 20; scaled here so the test is short): 200 lines sent in
// one burst all go upstream, the n-th no sooner than (n-burst)/rate after the
// burst was sent. Another session in the same box is not slowed, and every
// exchange has at most one row.
func TestMCPRouteStartRate(t *testing.T) {
	if MCPStartsPerSecond != 10 || MCPStartsBurst != 20 {
		t.Fatalf("start bucket %d a second, burst %d; the ruling is 10, burst 20", MCPStartsPerSecond, MCPStartsBurst)
	}
	const rate, burst, n = 40, 20, 200
	setVar(t, &MCPStartsPerSecond, rate)
	setVar(t, &MCPStartsBurst, burst)
	// The other caps out of the way: only the bucket holds the lines back.
	setVar(t, &MCPInFlight, 4*n)
	setVar(t, &MCPExchangesTotal, 4*n)
	setVar(t, &MCPExchangesPerBox, 4*n)
	var mu sync.Mutex
	var arrivedA []time.Time
	var arrivedB time.Time
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		now := time.Now()
		mu.Lock()
		if bytes.Contains(body, []byte(`"method":"b"`)) {
			arrivedB = now
		} else {
			arrivedA = append(arrivedA, now)
		}
		mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		echoMCP(w, r)
	}
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(), "claude-4": mcpSessionView()}, handler)
	srv := mcpServer(t, e.b, testBox)
	a := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	b := dialMCP(t, srv.URL, tokA("claude-4"), mcpEntry, nil)

	var lines strings.Builder
	for i := 1; i <= n; i++ {
		lines.WriteString(`{"jsonrpc":"2.0","id":` + itoa(i) + `,"method":"a"}` + "\n")
	}
	sent := time.Now()
	if _, err := io.WriteString(a.pw, lines.String()); err != nil {
		t.Fatal(err)
	}
	// Once the burst is spent, the other session's one line goes at once.
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		got := len(arrivedA)
		mu.Unlock()
		if got >= burst+10 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d exchanges started in 10 s", got, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
	b.send(t, `{"jsonrpc":"2.0","id":1,"method":"b"}`)
	if l := b.next(t); l != `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}` {
		t.Fatalf("the other session's reply %q", l)
	}
	for i := 0; i < n; i++ {
		select {
		case l := <-a.lines:
			if l == "" {
				i--
				continue
			}
			if !strings.Contains(l, `"result":{"ok":true}`) {
				t.Fatalf("reply %q", l)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%d of %d replies", i, n)
		}
	}

	mu.Lock()
	times := append([]time.Time(nil), arrivedA...)
	gotB := arrivedB
	mu.Unlock()
	if len(times) != n {
		t.Fatalf("%d exchanges went upstream, want %d", len(times), n)
	}
	slices.SortFunc(times, func(x, y time.Time) int { return x.Compare(y) })
	every := time.Second / rate
	for i, at := range times {
		if early := time.Duration(i+1-burst) * every; at.Sub(sent) < early {
			t.Fatalf("exchange %d started %v after the burst, before the bucket allows (%v)", i+1, at.Sub(sent), early)
		}
	}
	// The other session waited for none of the first session's tokens: it
	// went while that one still had most of its burst queued.
	if left := times[n-1].Sub(gotB); left < time.Second {
		t.Fatalf("the other session's exchange went only %v before the first session's last one", left)
	}
	waitRows(t, e.rec, n+1)
	rows := e.rec.mcpRows()
	perSession := map[string]int{}
	for _, r := range rows {
		perSession[r.SessionID]++
	}
	if perSession["claude-3"] > n || perSession["claude-4"] > 1 || len(rows) > n+1 {
		t.Fatalf("rows %v for %d + 1 exchanges", perSession, n)
	}
}

// The bucket is the session's, across its streams: closing the last stream
// while the bucket is not full keeps it, so opening streams again does not
// refill it; Forget drops it.
func TestMCPStartBucketOutlivesStreams(t *testing.T) {
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	_, starts, release, busy, closed := e.b.openMCP("claude-3", testBox)
	if busy || closed {
		t.Fatal("open refused")
	}
	for i := 0; i < MCPStartsBurst; i++ {
		if starts.Wait(context.Background()) != nil {
			t.Fatal("a burst token waited")
		}
	}
	release()
	_, again, release2, _, _ := e.b.openMCP("claude-3", testBox)
	if again != starts {
		t.Fatal("a spent bucket was refilled by closing and opening the stream")
	}
	release2()
	e.b.Forget("claude-3")
	e.b.mu.Lock()
	_, kept := e.b.mcpStarts["claude-3"]
	e.b.mu.Unlock()
	if kept {
		t.Fatal("Forget kept the session's bucket")
	}
}

// --- #448: a grant of a chosen token, a server named other than its entry ---

// liveCall runs the exchange check for g against e's live entries and tokens.
func liveCall(e mcpEnv, g config.LibraryGrant) (mcpfwd.Upstream, *mcpfwd.Refused) {
	return e.b.mcpLive(e.src, "claude-3", "", g, nil)
}

// A chosen grant's token may differ from the live entry's own token; the same
// grant not marked chosen is the entry's default and must still equal it.
func TestMCPLiveChosenGrant(t *testing.T) {
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	other := mcpToken()
	other.Name = "other-tok"
	e.src.change(func(f *fakeMCPSource) { f.tokens[other.Name] = other })
	g := mcpGrant()
	g.Token, g.Chosen = other.Name, true
	if up, ref := liveCall(e, g); ref != nil || up.Host != mcpHost {
		t.Fatalf("a chosen grant was refused: %+v", ref)
	}
	g.Chosen = false
	if _, ref := liveCall(e, g); ref == nil || ref.Outcome != mcpfwd.OutcomeChanged {
		t.Fatalf("an unchosen grant with another token: %+v", ref)
	}
	// A chosen grant is still held to the rest: the address, the token's
	// presence and the token's host.
	g.Chosen = true
	g.URL = "https://example.com/other"
	if _, ref := liveCall(e, g); ref == nil || ref.Outcome != mcpfwd.OutcomeChanged {
		t.Fatalf("a chosen grant with another url: %+v", ref)
	}
	g = mcpGrant()
	g.Token, g.Chosen = "gone-tok", true
	if _, ref := liveCall(e, g); ref == nil || ref.Outcome != mcpfwd.OutcomeTokenMissing {
		t.Fatalf("a chosen grant whose token is gone: %+v", ref)
	}
	e.src.change(func(f *fakeMCPSource) {
		o := f.tokens[other.Name]
		o.Egress = []config.TokenEgress{{Host: "api.example.com"}}
		f.tokens[other.Name] = o
	})
	g.Token = other.Name
	if _, ref := liveCall(e, g); ref == nil || ref.Outcome != mcpfwd.OutcomeTokenHost {
		t.Fatalf("a chosen grant whose token no longer lists the host: %+v", ref)
	}
}

// A grant whose name is the server's checks the entry it names, and a refusal
// still speaks of the server the agent called.
func TestMCPLiveEntryField(t *testing.T) {
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	live := mcpGrant()
	live.Name = "docs"
	e.src.change(func(f *fakeMCPSource) { delete(f.entries, mcpEntry); f.entries["docs"] = live })
	g := mcpGrant()
	g.Name, g.Entry = "docs-prod", "docs"
	if _, ref := liveCall(e, g); ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	e.src.change(func(f *fakeMCPSource) {
		l := f.entries["docs"]
		l.URL = "https://example.com/other"
		f.entries["docs"] = l
	})
	if _, ref := liveCall(e, g); ref == nil || ref.Outcome != mcpfwd.OutcomeChanged ||
		ref.Text != "docs-prod changed in the library after this session started. Start a new session to use it." {
		t.Fatalf("changed: %+v", ref)
	}
	e.src.change(func(f *fakeMCPSource) { delete(f.entries, "docs") })
	if _, ref := liveCall(e, g); ref == nil || ref.Outcome != mcpfwd.OutcomeRemoved || ref.Text != "docs-prod was removed from the library." {
		t.Fatalf("removed: %+v", ref)
	}
	// An entry that is not the grant's is not a stand-in for it.
	e.src.change(func(f *fakeMCPSource) { f.entries["docs-prod"] = live })
	if _, ref := liveCall(e, g); ref == nil || ref.Outcome != mcpfwd.OutcomeRemoved {
		t.Fatalf("a live entry named like the server must not stand in: %+v", ref)
	}
}

// A grant written before an entry could have several servers has no Entry: its
// name is the entry.
func TestMCPLiveOldGrantNoEntry(t *testing.T) {
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView()}, nil)
	live := mcpGrant()
	live.Name = "docs"
	e.src.change(func(f *fakeMCPSource) { delete(f.entries, mcpEntry); f.entries["docs"] = live })
	g := mcpGrant()
	g.Name, g.Entry = "docs", ""
	if _, ref := liveCall(e, g); ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	e.src.change(func(f *fakeMCPSource) { delete(f.entries, "docs") })
	if _, ref := liveCall(e, g); ref == nil || ref.Outcome != mcpfwd.OutcomeRemoved {
		t.Fatalf("removed: %+v", ref)
	}
}

// A session that holds the grant "docs-prod" reaches that server only: not the
// entry "docs" and not another entry's "other-prod".
func TestMCPRouteNoCrossEntry(t *testing.T) {
	g := mcpGrant()
	g.Name, g.Entry, g.Chosen = "docs-prod", "docs", true
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(g)}, nil)
	docs, otherEntry := mcpGrant(), mcpGrant()
	docs.Name, otherEntry.Name = "docs", "other"
	e.src.change(func(f *fakeMCPSource) { f.entries["docs"], f.entries["other"] = docs, otherEntry })
	for _, name := range []string{"other-prod", "docs", "other"} {
		e.rec.reset()
		*e.now = e.now.Add(time.Second) // past the denied-row throttle
		wantRefused(t, e, mcpCall(e.b, http.MethodPost, "/v1/mcp/"+name, tokA("claude-3"), fromBox(testBox)), name)
		oneRow(t, e.rec, "claude-3", OutcomeDeniedScope, ProviderMCP, whyNotLoaded)
	}
	if e.up.n.Load() != 0 || e.fr.count() != 0 {
		t.Fatal("a refused name went upstream or read a token")
	}
}

// The exchange row names the token that was sent, so a server named after its
// entry that runs a non-default token leaves a trace of which one.
func TestMCPRowRecordsToken(t *testing.T) {
	g := mcpGrant()
	g.Name, g.Entry, g.Token, g.Chosen = "linear-b", "linear", "other-tok", true
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(g)}, nil)
	other := mcpToken()
	other.Name = "other-tok"
	e.src.change(func(f *fakeMCPSource) { f.tokens[other.Name] = other })
	srv := mcpServer(t, e.b, testBox)
	c := dialMCP(t, srv.URL, tokA("claude-3"), "linear-b", nil)
	c.send(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if l := c.next(t); !strings.Contains(l, `"ok":true`) {
		t.Fatalf("reply %q", l)
	}
	c.pw.Close()
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
	rows := e.rec.mcpRows()
	if len(rows) != 1 || rows[0].Token != g.Token || rows[0].Entry != "linear-b" {
		t.Fatalf("rows = %+v", rows)
	}
}

// A refusal before the stream (busy) names the token too.
func TestMCPBusyRowRecordsToken(t *testing.T) {
	setVar(t, &MCPStreamsPerSession, 1)
	g := mcpGrant()
	g.Chosen = true
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(g)}, nil)
	srv := mcpServer(t, e.b, testBox)
	dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil)
	if c := dialMCP(t, srv.URL, tokA("claude-3"), mcpEntry, nil); c.resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status %d", c.resp.StatusCode)
	}
	if rows := e.rec.mcpRows(); len(rows) != 1 || rows[0].Token != mcpTok {
		t.Fatalf("rows = %+v", rows)
	}
}

// One session with the most tokens a pick may choose can open a stream to each
// server at once.
func TestMCPCapFitsChosenTokens(t *testing.T) {
	var gs []config.LibraryGrant
	for i := range config.MaxPickTokens {
		g := mcpGrant()
		g.Name, g.Entry, g.Chosen = "linear-t"+itoa(i), "linear", true
		gs = append(gs, g)
	}
	e := mcpSetup(t, map[string]SessionView{"claude-3": mcpSessionView(gs...)}, nil)
	srv := mcpServer(t, e.b, testBox)
	for _, g := range gs {
		if c := dialMCP(t, srv.URL, tokA("claude-3"), g.Name, nil); c.resp.StatusCode != 200 {
			t.Fatalf("%s: status %d", g.Name, c.resp.StatusCode)
		}
	}
}

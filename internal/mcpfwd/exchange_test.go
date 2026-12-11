package mcpfwd

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/egress"
)

const (
	testHost  = "example.com"
	testURL   = "https://example.com/mcp"
	testToken = "sk-test/SECRET-token-value"
)

// countConn counts the bytes the client reads off the wire.
type countConn struct {
	net.Conn
	n *atomic.Int64
}

func (c countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// env is one TLS upstream behind a pinned client for example.com.
type env struct {
	up    Upstream
	wire  *atomic.Int64 // bytes the client read off the wire
	dials *atomic.Int64
	srv   *httptest.Server
}

// clientFor builds the per-stream client the broker builds (R5): the pinned
// transport for host through d, no redirect, no timeout, plus the test root.
func clientFor(t *testing.T, host string, d egress.PinnedDialer, srv *httptest.Server) *http.Client {
	t.Helper()
	tr := egress.PinnedTransport(host, d)
	if srv != nil {
		pool := x509.NewCertPool()
		pool.AddCert(srv.Certificate())
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: testHost}
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func newEnv(t *testing.T, h http.Handler) *env {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	// A dial the transport starts and then does not need is closed mid-handshake.
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	e := &env{wire: new(atomic.Int64), dials: new(atomic.Int64), srv: srv}
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			e.dials.Add(1)
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
			if err != nil {
				return nil, err
			}
			return countConn{c, e.wire}, nil
		},
	}
	e.up = Upstream{URL: testURL, Host: testHost, Token: []byte(testToken), Client: clientFor(t, testHost, d, srv)}
	return e
}

// collect runs one exchange and returns the emitted lines.
func collect(t *testing.T, u Upstream, st *State, line string) (Result, []string) {
	t.Helper()
	var lines []string
	res := Exchange(context.Background(), u, st, []byte(line), func(b []byte) error {
		if bytes.IndexByte(b, '\n') >= 0 {
			t.Errorf("emitted line holds a newline: %q", b)
		}
		lines = append(lines, string(b))
		return nil
	})
	for _, l := range lines {
		if strings.Contains(l, testToken) {
			t.Fatalf("the token reached the box: %q", l)
		}
	}
	return res, lines
}

func errText(id, text string) string {
	return `{"jsonrpc":"2.0","id":` + id + `,"error":{"code":-32000,"message":"CuliBox: ` + text + `"}}`
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func wantOutcome(t *testing.T, res Result, outcome string, status int) {
	t.Helper()
	if res.Outcome != outcome || res.Status != status {
		t.Fatalf("outcome, status = %q, %d, want %q, %d", res.Outcome, res.Status, outcome, status)
	}
}

const toolsCall = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"echo","arguments":{"x":1}}}`

func TestExchangeJSONReply(t *testing.T) {
	var got http.Header
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		if r.Method != http.MethodPost || r.URL.Path != "/mcp" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		io.WriteString(w, "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 7,\n  \"result\": {\"content\": [ ]}\n}\n")
	}))
	res, lines := collect(t, e.up, &State{}, toolsCall)
	wantOutcome(t, res, OutcomeOK, 200)
	wantLines(t, lines, `{"jsonrpc":"2.0","id":7,"result":{"content":[]}}`)
	if res.BytesUp != int64(len(toolsCall)) || res.BytesDown == 0 {
		t.Fatalf("bytes up, down = %d, %d", res.BytesUp, res.BytesDown)
	}
	want := map[string]string{
		"Content-Type":  "application/json",
		"Accept":        "application/json, text/event-stream",
		"Authorization": "Bearer " + testToken,
		"User-Agent":    "CuliBox",
	}
	for k, v := range want {
		if got.Get(k) != v {
			t.Errorf("header %s = %q, want %q", k, got.Get(k), v)
		}
	}
	for _, k := range []string{"Origin", "Cookie", "Mcp-Session-Id", "Mcp-Protocol-Version", "Mcp-Method", "Mcp-Name"} {
		if v := got.Values(k); len(v) != 0 {
			t.Errorf("header %s = %q, want none", k, v)
		}
	}
}

func TestExchangeSSEReplyStreamsEventByEvent(t *testing.T) {
	second := make(chan struct{})
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		// A comment, an id, a retry and an event of another type are skipped;
		// a multi-line data field is joined; CRLF ends lines too.
		io.WriteString(w, ": keepalive\nid: 1\nretry: 10\n\nevent: endpoint\ndata: /elsewhere\n\n")
		io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\r\ndata: \"method\":\"notifications/progress\",\"params\":{\"n\":1}}\r\n\r\n")
		io.WriteString(w, "event: message\ndata:{\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"n\":2}}\n\n")
		f.Flush()
		select {
		case <-second:
		case <-time.After(5 * time.Second):
			t.Error("the second event was not emitted before the third was sent")
			return
		}
		io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}\n\n")
	}))
	var lines []string
	res := Exchange(context.Background(), e.up, &State{}, []byte(toolsCall), func(b []byte) error {
		lines = append(lines, string(b))
		if len(lines) == 2 {
			close(second)
		}
		return nil
	})
	wantOutcome(t, res, OutcomeOK, 200)
	wantLines(t, lines,
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"n":1}}`,
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"n":2}}`,
		`{"jsonrpc":"2.0","id":7,"result":{}}`)
}

// A server that keeps the event stream open after the answer does not hold the
// exchange: it ends once every request in the line is answered.
func TestExchangeSSEEndsAtTheAnswer(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}\n\n")
		w.(http.Flusher).Flush()
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	done := make(chan Result, 1)
	go func() {
		res, _ := collect(t, e.up, &State{}, toolsCall)
		done <- res
	}()
	select {
	case res := <-done:
		wantOutcome(t, res, OutcomeOK, 200)
	case <-time.After(5 * time.Second):
		t.Fatal("the exchange waited past the answer")
	}
}

func TestExchangeSessionAndVersionHeaders(t *testing.T) {
	const initLine = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"a","version":"1"}}}`
	for _, sse := range []bool{false, true} {
		t.Run(fmt.Sprintf("2025-06-18 sse=%v", sse), func(t *testing.T) {
			var mu sync.Mutex
			var seen []http.Header
			e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, r.Header.Clone())
				mu.Unlock()
				body, _ := io.ReadAll(r.Body)
				if bytes.Contains(body, []byte(`"initialize"`)) {
					w.Header().Set("Mcp-Session-Id", "sess-1")
					reply := `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"s","version":"1"}}}`
					if sse {
						w.Header().Set("Content-Type", "text/event-stream")
						io.WriteString(w, "data: "+reply+"\n\n")
					} else {
						w.Header().Set("Content-Type", "application/json")
						io.WriteString(w, reply)
					}
					return
				}
				if r.Header.Get("Mcp-Session-Id") != "sess-1" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if !bytes.Contains(body, []byte(`"id"`)) {
					w.WriteHeader(http.StatusAccepted)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"jsonrpc":"2.0","id":7,"result":{}}`)
			}))
			st := &State{}
			res, _ := collect(t, e.up, st, initLine)
			wantOutcome(t, res, OutcomeOK, 200)
			if st.SessionID() != "sess-1" || st.Version() != "2025-06-18" {
				t.Fatalf("state = %q, %q", st.SessionID(), st.Version())
			}
			res, _ = collect(t, e.up, st, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
			wantOutcome(t, res, OutcomeOK, 202)
			res, lines := collect(t, e.up, st, toolsCall)
			wantOutcome(t, res, OutcomeOK, 200)
			wantLines(t, lines, `{"jsonrpc":"2.0","id":7,"result":{}}`)
			if len(seen) != 3 {
				t.Fatalf("%d requests", len(seen))
			}
			if v := seen[0].Values("Mcp-Session-Id"); len(v) != 0 || seen[0].Get("Mcp-Protocol-Version") != "" {
				t.Errorf("initialize carried session headers: %v", seen[0])
			}
			for _, h := range seen[1:] {
				if h.Get("Mcp-Session-Id") != "sess-1" || h.Get("MCP-Protocol-Version") != "2025-06-18" {
					t.Errorf("later request headers = %v", h)
				}
				if h.Get("Mcp-Method") != "" || h.Get("Mcp-Name") != "" {
					t.Errorf("a 2025 request carried Mcp-Method/Mcp-Name: %v", h)
				}
			}
		})
	}

	t.Run("2026-07-28", func(t *testing.T) {
		var mu sync.Mutex
		var seen []http.Header
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = append(seen, r.Header.Clone())
			mu.Unlock()
			if r.Header.Get("Mcp-Method") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			// A stray session id from a stateless server is not kept.
			w.Header().Set("Mcp-Session-Id", "stray")
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
		}))
		st := &State{}
		meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`
		cases := []struct {
			line, method, name string
		}{
			{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo",` + meta + `}}`, "tools/call", "echo"},
			{`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"p1",` + meta + `}}`, "prompts/get", "p1"},
			{`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file:///a.txt",` + meta + `}}`, "resources/read", "file:///a.txt"},
			{`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + meta + `}}`, "tools/list", ""},
		}
		for _, c := range cases {
			res, _ := collect(t, e.up, st, c.line)
			wantOutcome(t, res, OutcomeOK, 200)
			h := seen[len(seen)-1]
			if h.Get("Mcp-Method") != c.method || h.Get("Mcp-Name") != c.name {
				t.Errorf("%s: Mcp-Method, Mcp-Name = %q, %q", c.method, h.Get("Mcp-Method"), h.Get("Mcp-Name"))
			}
			if _, ok := h["Mcp-Name"]; c.name == "" && ok {
				t.Errorf("%s: Mcp-Name sent", c.method)
			}
			if h.Get("MCP-Protocol-Version") != "2026-07-28" {
				t.Errorf("%s: version header = %q", c.method, h.Get("MCP-Protocol-Version"))
			}
			if v := h.Values("Mcp-Session-Id"); len(v) != 0 {
				t.Errorf("%s: session id sent: %q", c.method, v)
			}
		}
		if st.SessionID() != "" || st.Version() != "" {
			t.Fatalf("state = %q, %q, want empty", st.SessionID(), st.Version())
		}

		// A version learned from initialize is enough on its own.
		st = &State{version: "2026-07-28"}
		res, _ := collect(t, e.up, st, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo"}}`)
		wantOutcome(t, res, OutcomeOK, 200)
		h := seen[len(seen)-1]
		if h.Get("Mcp-Method") != "tools/call" || h.Get("Mcp-Name") != "echo" || h.Get("MCP-Protocol-Version") != "2026-07-28" {
			t.Errorf("headers = %v", h)
		}
	})

	t.Run("bad session id is not kept", func(t *testing.T) {
		var logs bytes.Buffer
		log.SetOutput(&logs)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })
		for _, bad := range []string{strings.Repeat("a", 257), "a b", "a\tb", "caf\xc3\xa9"} {
			e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header()["Mcp-Session-Id"] = []string{bad}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-11-25"}}`)
			}))
			st := &State{}
			res, _ := collect(t, e.up, st, initLine)
			if res.Outcome != OutcomeOK {
				t.Fatalf("%q: outcome %q, status %d", bad, res.Outcome, res.Status)
			}
			if st.SessionID() != "" {
				t.Fatalf("kept session id %q", st.SessionID())
			}
			if st.Version() != "2025-11-25" {
				t.Fatalf("version = %q", st.Version())
			}
		}
		if !strings.Contains(logs.String(), testHost) || strings.Contains(logs.String(), "a b") {
			t.Fatalf("log = %q, want the host and never the value", logs.String())
		}
	})

	t.Run("version only from the initialize answer, in the right form", func(t *testing.T) {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18\r\nX: y"}}`)
		}))
		st := &State{}
		collect(t, e.up, st, initLine)
		if st.Version() != "" {
			t.Fatalf("version = %q", st.Version())
		}
		st = &State{}
		collect(t, e.up, st, `{"jsonrpc":"2.0","id":0,"method":"tools/list"}`)
		if st.Version() != "" {
			t.Fatalf("version from a non-initialize answer = %q", st.Version())
		}
	})
}

func TestExchangeNotification202(t *testing.T) {
	n := 0
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(http.StatusAccepted)
	}))
	res, lines := collect(t, e.up, &State{}, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	wantOutcome(t, res, OutcomeOK, 202)
	wantLines(t, lines)
	if n != 1 {
		t.Fatalf("%d requests", n)
	}
	// A response the agent sends back to a server request is also answered 202.
	res, lines = collect(t, e.up, &State{}, `{"jsonrpc":"2.0","id":"s-1","result":{"roots":[]}}`)
	wantOutcome(t, res, OutcomeOK, 202)
	wantLines(t, lines)
}

func TestExchangeUpstreamErrors(t *testing.T) {
	const body = "UPSTREAM-BODY-never-forwarded"
	cases := []struct {
		status  int
		session string
		outcome string
		text    string
	}{
		{401, "", OutcomeTokenRefused, "example.com did not accept the token (HTTP 401)."},
		{403, "", OutcomeTokenRefused, "example.com did not accept the token (HTTP 403)."},
		{500, "", OutcomeUpstreamStatus, "example.com answered HTTP 500."},
		{404, "", OutcomeUpstreamStatus, "example.com answered HTTP 404."},
		{404, "sess-9", OutcomeUpstreamStatus, "example.com ended this MCP session. Restart the MCP server to reconnect."},
		{204, "", OutcomeUpstreamStatus, "example.com answered HTTP 204."},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%d %q", c.status, c.session), func(t *testing.T) {
			e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://evil.example/x"`)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				io.WriteString(w, `{"jsonrpc":"2.0","id":7,"error":{"code":1,"message":"`+body+`"}}`)
			}))
			st := &State{sessionID: c.session}
			res, lines := collect(t, e.up, st, toolsCall)
			wantOutcome(t, res, c.outcome, c.status)
			wantLines(t, lines, errText("7", c.text))
			if st.SessionID() != "" {
				t.Fatalf("session id kept: %q", st.SessionID())
			}
			// A notification gets no line.
			st = &State{sessionID: c.session}
			res, lines = collect(t, e.up, st, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{}}`)
			wantOutcome(t, res, c.outcome, c.status)
			wantLines(t, lines)
		})
	}

	t.Run("not JSON", func(t *testing.T) {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html>"+body+"</html>")
		}))
		res, lines := collect(t, e.up, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeUpstreamStatus, 200)
		wantLines(t, lines, errText("7", "example.com sent a reply CuliBox could not read."))
		e = newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"a":`+body)
		}))
		res, lines = collect(t, e.up, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeUpstreamStatus, 200)
		wantLines(t, lines, errText("7", "example.com sent a reply CuliBox could not read."))
	})

	t.Run("event stream ends before the answer", func(t *testing.T) {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\ndata: {\"partial\":")
		}))
		res, lines := collect(t, e.up, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeUpstreamStatus, 200)
		wantLines(t, lines, `{"jsonrpc":"2.0","method":"notifications/progress"}`, errText("7", "example.com ended the reply without an answer."))
	})

	t.Run("a 404 for another session id keeps the new one", func(t *testing.T) {
		st := &State{sessionID: "new"}
		if st.clearSession("old") || st.SessionID() != "new" {
			t.Fatal("cleared a session id the exchange did not send")
		}
	})
}

func TestExchangeNoRedirect(t *testing.T) {
	var elsewhere atomic.Int64
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	t.Cleanup(other.Close)
	for _, loc := range []string{"/elsewhere", other.URL + "/x", "https://example.com:443/elsewhere"} {
		for _, followingClient := range []bool{false, true} {
			e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/mcp" {
					elsewhere.Add(1)
					return
				}
				http.Redirect(w, r, loc, http.StatusFound)
			}))
			u := e.up
			if followingClient {
				// Exchange never follows, whatever the client it is handed says.
				c := *u.Client
				c.CheckRedirect = nil
				u.Client = &c
			}
			res, lines := collect(t, u, &State{}, toolsCall)
			wantOutcome(t, res, OutcomeRedirect, 302)
			wantLines(t, lines, errText("7", "example.com answered with a redirect, which CuliBox does not follow."))
		}
	}
	if elsewhere.Load() != 0 {
		t.Fatalf("a redirect target saw %d requests", elsewhere.Load())
	}
}

func TestExchangeRefusesPrivateAnswer(t *testing.T) {
	cases := []struct {
		name   string
		answer string
		own    string
	}{
		{"loopback", "127.0.0.1", ""},
		{"rfc1918", "10.0.0.1", ""},
		{"link-local metadata", "169.254.169.254", ""},
		{"cgnat", "100.64.0.100", ""},
		{"ipv6 loopback", "::1", ""},
		{"ipv4-mapped private", "::ffff:10.0.0.1", ""},
		{"this host's own", "93.184.216.34", "93.184.216.34"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var dials atomic.Int64
			d := egress.PinnedDialer{
				Resolve: func(context.Context, string) ([]netip.Addr, error) {
					return []netip.Addr{netip.MustParseAddr(c.answer)}, nil
				},
				HostAddrs: func() ([]netip.Addr, error) {
					if c.own == "" {
						return nil, nil
					}
					return []netip.Addr{netip.MustParseAddr(c.own)}, nil
				},
				Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
					dials.Add(1)
					return nil, errors.New("dialed")
				},
			}
			u := Upstream{URL: testURL, Host: testHost, Token: []byte(testToken), Client: clientFor(t, testHost, d, nil)}
			res, lines := collect(t, u, &State{}, toolsCall)
			wantOutcome(t, res, OutcomePrivateAddress, 0)
			wantLines(t, lines, errText("7", "example.com resolves to a local or private address."))
			if dials.Load() != 0 {
				t.Fatalf("dialed %d times", dials.Load())
			}
			if res.BytesUp != 0 {
				t.Fatalf("bytes up = %d", res.BytesUp)
			}
		})
	}

	t.Run("other dial failure", func(t *testing.T) {
		d := egress.PinnedDialer{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			},
			HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
			Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
				return nil, errors.New("connection refused " + testToken)
			},
		}
		u := Upstream{URL: testURL + "?q=secret", Host: testHost, Token: []byte(testToken), Client: clientFor(t, testHost, d, nil)}
		res, lines := collect(t, u, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeUpstreamStatus, 0)
		wantLines(t, lines, errText("7", "CuliBox could not connect to example.com."))
	})
}

func TestExchangeOnlyEntryHost(t *testing.T) {
	var resolves, dials atomic.Int64
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			resolves.Add(1)
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
			dials.Add(1)
			return nil, errors.New("dialed")
		},
	}
	// The transport itself refuses any other host or port before resolving.
	c := clientFor(t, testHost, d, nil)
	for _, raw := range []string{"https://other.example/mcp", "https://example.com:8443/mcp", "https://93.184.216.34/mcp"} {
		req, _ := http.NewRequest(http.MethodPost, raw, strings.NewReader("{}"))
		if resp, err := c.Do(req); err == nil {
			resp.Body.Close()
			t.Fatalf("%s: answered", raw)
		}
	}
	// Exchange refuses an entry whose address is not on its own host, so the
	// token is never handed to a transport for another one.
	for _, raw := range []string{"https://other.example/mcp", "http://example.com/mcp", "https://example.com:8443/mcp", "https://user@example.com/mcp", "::"} {
		u := Upstream{URL: raw, Host: testHost, Token: []byte(testToken), Client: c}
		res, lines := collect(t, u, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeUpstreamStatus, 0)
		wantLines(t, lines, errText("7", "CuliBox could not send this message to example.com."))
	}
	if resolves.Load() != 0 || dials.Load() != 0 {
		t.Fatalf("resolved %d, dialed %d", resolves.Load(), dials.Load())
	}
	// An empty token sends nothing.
	u := Upstream{URL: testURL, Host: testHost, Client: c}
	res, _ := collect(t, u, &State{}, toolsCall)
	wantOutcome(t, res, OutcomeUpstreamStatus, 0)
	if resolves.Load() != 0 {
		t.Fatal("an exchange with no token resolved the host")
	}
}

func TestExchangeIgnoresEnvProxy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var proxied atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			proxied.Add(1)
			c.Close()
		}
	}()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY"} {
		t.Setenv(k, "http://"+ln.Addr().String())
	}
	t.Setenv("NO_PROXY", "")
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":7,"result":{}}`)
	}))
	res, _ := collect(t, e.up, &State{}, toolsCall)
	wantOutcome(t, res, OutcomeOK, 200)
	if proxied.Load() != 0 || e.dials.Load() != 1 {
		t.Fatalf("proxy saw %d, pinned dials %d", proxied.Load(), e.dials.Load())
	}
}

// gzipJSON is a gzip body that inflates to a JSON reply of n bytes.
func gzipJSON(t *testing.T, n int, fill string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
	open, end := `{"jsonrpc":"2.0","id":7,"result":"`, `"}`
	if fill == " " {
		open, end = `{"jsonrpc":"2.0","id":7,"result":`, `1}`
	}
	io.WriteString(zw, open)
	chunk := bytes.Repeat([]byte(fill), 1<<20)
	for i := 0; i < n>>20; i++ {
		zw.Write(chunk)
	}
	io.WriteString(zw, end)
	zw.Close()
	return b.Bytes()
}

func TestExchangeReplyCaps(t *testing.T) {
	replyTooLarge := errText("7", "the reply from example.com is too large (limit 16 MB).")
	msgTooLarge := errText("7", "A message in the reply from example.com is too large (limit 4 MB).")
	// slack is what the transport and TLS may read ahead of the reader.
	const slack = 1 << 20
	big := strings.Repeat("a", 1<<20)
	head := `{"jsonrpc":"2.0","id":7,"result":"`

	t.Run("20 MiB JSON line", func(t *testing.T) {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, head)
			for i := 0; i < 20; i++ {
				if _, err := io.WriteString(w, big); err != nil {
					return
				}
			}
			io.WriteString(w, `"}`)
		}))
		res, lines := collect(t, e.up, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeTooLarge, 200)
		wantLines(t, lines, msgTooLarge)
		// It stops at the 4 MiB line cap, long before the 16 MiB reply cap.
		if res.BytesDown > maxEvent+2*readChunk || e.wire.Load() > maxEvent+slack {
			t.Fatalf("read %d, wire %d", res.BytesDown, e.wire.Load())
		}
	})

	t.Run("15 MiB JSON line", func(t *testing.T) {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, head+strings.Repeat(big, 15)+`"}`)
		}))
		res, lines := collect(t, e.up, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeTooLarge, 200)
		wantLines(t, lines, msgTooLarge)
	})

	t.Run("JSON line at 4 MiB and one byte over", func(t *testing.T) {
		for _, n := range []int{maxEvent, maxEvent + 1} {
			// Pretty-printed: the body is longer than the line it compacts to.
			reply := "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 7,\n  \"result\": \"" +
				strings.Repeat("a", n-len(`{"jsonrpc":"2.0","id":7,"result":""}`)) + "\"\n}\n"
			e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, reply)
			}))
			res, lines := collect(t, e.up, &State{}, toolsCall)
			if n == maxEvent {
				wantOutcome(t, res, OutcomeOK, 200)
				if len(lines) != 1 || len(lines[0]) != maxEvent {
					t.Fatalf("%d lines, first %d bytes", len(lines), len(lines[0]))
				}
				continue
			}
			wantOutcome(t, res, OutcomeTooLarge, 200)
			wantLines(t, lines, msgTooLarge)
		}
	})

	t.Run("20 MiB of whitespace", func(t *testing.T) {
		pad := strings.Repeat(" ", 1<<20)
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":7,"result":`)
			for i := 0; i < 20; i++ {
				if _, err := io.WriteString(w, pad); err != nil {
					return
				}
			}
			io.WriteString(w, `1}`)
		}))
		res, lines := collect(t, e.up, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeTooLarge, 200)
		wantLines(t, lines, replyTooLarge)
		if res.BytesDown > maxReply+1 || e.wire.Load() > maxReply+slack {
			t.Fatalf("read %d, wire %d", res.BytesDown, e.wire.Load())
		}
	})

	t.Run("gzip bomb", func(t *testing.T) {
		for _, c := range []struct {
			fill string
			want string
		}{{"a", msgTooLarge}, {" ", replyTooLarge}} {
			bomb := gzipJSON(t, 64<<20, c.fill)
			e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Encoding", "gzip")
				w.Write(bomb)
			}))
			res, lines := collect(t, e.up, &State{}, toolsCall)
			wantOutcome(t, res, OutcomeTooLarge, 200)
			wantLines(t, lines, c.want)
			if res.BytesDown > maxReply+1 {
				t.Fatalf("inflated %d", res.BytesDown)
			}
		}
	})

	t.Run("endless event stream", func(t *testing.T) {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			ev := "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{\"pad\":\"" + strings.Repeat("p", 4000) + "\"}}\n\n"
			for {
				if _, err := io.WriteString(w, ev); err != nil {
					return
				}
			}
		}))
		var n int
		var last string
		res := Exchange(context.Background(), e.up, &State{}, []byte(toolsCall), func(b []byte) error {
			n++
			last = string(b)
			return nil
		})
		wantOutcome(t, res, OutcomeTooLarge, 200)
		if last != replyTooLarge || n < 2 {
			t.Fatalf("after %d lines the last is %.80q", n, last)
		}
		if res.BytesDown > maxReply+1 || e.wire.Load() > maxReply+slack {
			t.Fatalf("read %d, wire %d", res.BytesDown, e.wire.Load())
		}
	})

	t.Run("5 MiB event", func(t *testing.T) {
		for _, shape := range []string{"one data line", "many data lines", "long comment"} {
			e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				switch shape {
				case "one data line":
					io.WriteString(w, "data: \""+strings.Repeat(big, 5)+"\"\n\n")
				case "many data lines":
					io.WriteString(w, "data: [\n")
					for i := 0; i < 5*1024; i++ {
						if _, err := io.WriteString(w, "data: \""+strings.Repeat("b", 1020)+"\",\n"); err != nil {
							return
						}
					}
					io.WriteString(w, "data: 0]\n\n")
				case "long comment":
					io.WriteString(w, ": "+strings.Repeat(big, 5)+"\n\n")
				}
			}))
			res, lines := collect(t, e.up, &State{}, toolsCall)
			wantOutcome(t, res, OutcomeTooLarge, 200)
			wantLines(t, lines, msgTooLarge)
			if e.wire.Load() > maxEvent+2*slack {
				t.Fatalf("%s: wire %d", shape, e.wire.Load())
			}
		}
	})

	t.Run("silent mid-stream", func(t *testing.T) {
		old := sseIdle
		sseIdle = 200 * time.Millisecond
		t.Cleanup(func() { sseIdle = old })
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n")
			w.(http.Flusher).Flush()
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}))
		start := time.Now()
		res, lines := collect(t, e.up, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeTimeout, 200)
		wantLines(t, lines, `{"jsonrpc":"2.0","method":"notifications/progress"}`,
			errText("7", "example.com sent nothing for 5 minutes."))
		if time.Since(start) > 5*time.Second {
			t.Fatalf("took %v", time.Since(start))
		}
	})
}

// The memory one exchange allocates for a 4 MiB reply line stays a small
// multiple of it: no second copy of the line per step (read, compact, look,
// reflection check).
func TestExchangeReplyAllocs(t *testing.T) {
	const size = maxEvent - 64
	answer := `{"jsonrpc":"2.0","id":7,"result":"` + strings.Repeat("a", size) + `"}`
	escaped := `{"jsonrpc":"2.0","id":7,"result":"` + strings.Repeat("a", size-8) + `A\/\n"}`
	for _, c := range []struct {
		name, body string
		sse        bool
	}{
		{"event", "data: " + answer + "\n\n", true},
		{"event with escapes", "data: " + escaped + "\n\n", true},
		{"json", answer, false},
		{"json with escapes", escaped, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			msg, _ := inspect([]byte(toolsCall))
			got := 0
			x := newExchange(Upstream{Token: []byte(testToken)}, testHost, &State{}, func(b []byte) error { got = len(b); return nil }, msg.ids)
			stopped := func(bool) (string, bool) { return "", false }
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			var out string
			if c.sse {
				out = x.readSSE(strings.NewReader(c.body), stopped)
			} else {
				out = x.readJSON(strings.NewReader(c.body), -1, stopped)
			}
			runtime.ReadMemStats(&after)
			if out != OutcomeOK || got < size {
				t.Fatalf("outcome %q, emitted %d bytes", out, got)
			}
			alloc := after.TotalAlloc - before.TotalAlloc
			t.Logf("%s: %.1f MiB allocated for a %.1f MiB line", c.name, float64(alloc)/(1<<20), float64(size)/(1<<20))
			if alloc > 4*maxEvent {
				t.Fatalf("allocated %d bytes for a %d byte line", alloc, size)
			}
		})
	}
}

func TestExchangeTimeoutAndCancel(t *testing.T) {
	release := make(chan struct{})
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	// Registered after the server's, so it runs before the server closes.
	t.Cleanup(func() { close(release) })

	old := exchangeTimeout
	exchangeTimeout = 200 * time.Millisecond
	res, lines := collect(t, e.up, &State{}, toolsCall)
	exchangeTimeout = old
	wantOutcome(t, res, OutcomeTimeout, 0)
	wantLines(t, lines, errText("7", "example.com did not answer within 15 minutes."))
	if res.BytesUp != int64(len(toolsCall)) {
		t.Fatalf("bytes up = %d", res.BytesUp)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	var got []string
	res = Exchange(ctx, e.up, &State{}, []byte(toolsCall), func(b []byte) error { got = append(got, string(b)); return nil })
	wantOutcome(t, res, OutcomeCancelled, 0)
	wantLines(t, got)

	// A box side that cannot take a line any more ends the exchange.
	e2 := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 3; i++ {
			io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"n\"}\n\n")
		}
	}))
	calls := 0
	res = Exchange(context.Background(), e2.up, &State{}, []byte(toolsCall), func([]byte) error { calls++; return errors.New("box gone") })
	wantOutcome(t, res, OutcomeCancelled, 200)
	if calls != 1 {
		t.Fatalf("emit called %d times after it failed", calls)
	}
}

// lateReply is the transport of a request whose reply is handed back only
// after the request's context ended: net/http says a reply can race the end of
// the context ("check for a response racing the context close, and use the
// response if available"), and the CI run of ubuntu-arm saw one, an empty 200
// at the 15 minutes, as mcp_upstream_status instead of mcp_timeout.
type lateReply struct{}

func (lateReply) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
}

// A reply that comes after the exchange ended (its 15 minutes, or its ctx) is
// no answer: a timeout, or a cancel that emits nothing, never a status.
func TestExchangeReplyAfterTheEndIsStillTheEnd(t *testing.T) {
	e := newEnv(t, http.NotFoundHandler())
	e.up.Client.Transport.(*http.Transport).RegisterProtocol("https", lateReply{})

	old := exchangeTimeout
	t.Cleanup(func() { exchangeTimeout = old })
	exchangeTimeout = 50 * time.Millisecond
	res, lines := collect(t, e.up, &State{}, toolsCall)
	exchangeTimeout = old // the cancel below must be what ends the second exchange
	wantOutcome(t, res, OutcomeTimeout, 0)
	wantLines(t, lines, errText("7", "example.com did not answer within 15 minutes."))

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	var got []string
	res = Exchange(ctx, e.up, &State{}, []byte(toolsCall), func(b []byte) error { got = append(got, string(b)); return nil })
	wantOutcome(t, res, OutcomeCancelled, 0)
	wantLines(t, got)
}

func TestExchangeReflectedToken(t *testing.T) {
	escaped := `sk-test\/SECRET-token-value`
	for name, reply := range map[string]string{
		"raw in JSON":     `{"jsonrpc":"2.0","id":7,"result":{"text":"you sent ` + testToken + `"}}`,
		"escaped in JSON": `{"jsonrpc":"2.0","id":7,"result":{"text":"you sent ` + escaped + `"}}`,
		"escaped key":     `{"jsonrpc":"2.0","id":7,"result":{"` + escaped + `":1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, reply)
			}))
			res, lines := collect(t, e.up, &State{}, toolsCall)
			wantOutcome(t, res, OutcomeReflected, 200)
			wantLines(t, lines, errText("7", "the reply from example.com contained the token, so CuliBox held it back."))
		})
	}
	t.Run("in an event, after a clean one", func(t *testing.T) {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"n\"}\n\n")
			io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"n\",\"params\":{\"t\":\""+escaped+"\"}}\n\n")
			io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}\n\n")
		}))
		res, lines := collect(t, e.up, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeReflected, 200)
		wantLines(t, lines, `{"jsonrpc":"2.0","method":"n"}`,
			errText("7", "the reply from example.com contained the token, so CuliBox held it back."))
	})
}

func TestExchangeHeaderInjection(t *testing.T) {
	var hits atomic.Int64
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}`
	long := strings.Repeat("n", 300)
	lines := []string{
		`{"jsonrpc":"2.0","id":3,"method":"tools/call\r\nX-Evil: 1","params":{"name":"a",` + meta + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"a\nX-Evil: 1",` + meta + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"café",` + meta + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"caf\u00e9",` + meta + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"` + long + `",` + meta + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"` + long + `","params":{` + meta + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":"file:///a b",` + meta + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":7,` + meta + `}}`,
		`{"jsonrpc":"2.0","id":3,"method":5,"params":{` + meta + `}}`,
	}
	for _, l := range lines {
		res, got := collect(t, e.up, &State{}, l)
		wantOutcome(t, res, OutcomeBadLine, 0)
		wantLines(t, got, errText("3", "This message cannot be sent to example.com: a name in it is not allowed."))
	}
	// The same through a version learned from initialize.
	res, got := collect(t, e.up, &State{version: "2026-07-28"}, `{"jsonrpc":"2.0","id":"x","method":"tools/call","params":{"name":"a\r\nb"}}`)
	wantOutcome(t, res, OutcomeBadLine, 0)
	wantLines(t, got, errText(`"x"`, "This message cannot be sent to example.com: a name in it is not allowed."))
	if hits.Load() != 0 {
		t.Fatalf("%d requests went upstream", hits.Load())
	}
	// Before 2026-07-28 nothing from the line becomes a header, so the line goes.
	res, _ = collect(t, e.up, &State{version: "2025-06-18"}, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"a\r\nb"}}`)
	wantOutcome(t, res, OutcomeOK, 202)
}

func TestExchangeBadLine(t *testing.T) {
	var hits atomic.Int64
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	tooLarge := errText("1", "This message is too large (limit 4 MB).")
	cases := []struct {
		line string
		want []string
	}{
		{`not json`, nil},
		{`{"jsonrpc":"2.0","id":1,"method":"x"`, nil},
		{`"a string"`, nil},
		{`42`, nil},
		{``, nil},
		{`{"jsonrpc":"2.0","id":1,"method":"x","params":{"p":"` + strings.Repeat("z", maxLine) + `"}}`, []string{tooLarge}},
		{`{"jsonrpc":"2.0","method":"x","params":{"p":"` + strings.Repeat("z", maxLine) + `"}}`, nil},
	}
	for _, c := range cases {
		res, got := collect(t, e.up, &State{}, c.line)
		wantOutcome(t, res, OutcomeBadLine, 0)
		wantLines(t, got, c.want...)
	}
	if hits.Load() != 0 {
		t.Fatalf("%d requests went upstream", hits.Load())
	}
}

func TestExchangeBatch(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	res, lines := collect(t, e.up, &State{}, `[{"jsonrpc":"2.0","id":1,"method":"a"},{"jsonrpc":"2.0","method":"n"},{"jsonrpc":"2.0","id":"two","method":"b"}]`)
	wantOutcome(t, res, OutcomeUpstreamStatus, 500)
	wantLines(t, lines, errText("1", "example.com answered HTTP 500."), errText(`"two"`, "example.com answered HTTP 500."))
}

func TestExchangeBodyIsExactBytes(t *testing.T) {
	line := "  {\"params\" : {\"b\":1, \"a\":\"\\u00e9\\/\"},\t\"method\":\"tools/list\",\"id\":1e0,\"jsonrpc\":\"2.0\"}  "
	var got []byte
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		if r.ContentLength != int64(len(line)) {
			t.Errorf("content length = %d", r.ContentLength)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	res, _ := collect(t, e.up, &State{}, line)
	wantOutcome(t, res, OutcomeOK, 202)
	if string(got) != line {
		t.Fatalf("body = %q, want %q", got, line)
	}
}

func TestEndSession(t *testing.T) {
	var mu sync.Mutex
	var seen []*http.Request
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Clone(context.Background()))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	EndSession(context.Background(), e.up, &State{})
	if len(seen) != 0 {
		t.Fatal("a DELETE without a session id")
	}
	st := &State{sessionID: "sess-1", version: "2025-11-25"}
	EndSession(context.Background(), e.up, st)
	if len(seen) != 1 {
		t.Fatalf("%d requests", len(seen))
	}
	r := seen[0]
	if r.Method != http.MethodDelete || r.URL.Path != "/mcp" || r.Header.Get("Mcp-Session-Id") != "sess-1" ||
		r.Header.Get("MCP-Protocol-Version") != "2025-11-25" || r.Header.Get("Authorization") != "Bearer "+testToken {
		t.Fatalf("request = %s %s %v", r.Method, r.URL, r.Header)
	}
	if st.SessionID() != "" {
		t.Fatal("session id kept after the DELETE")
	}

	// Best effort and bounded: a server that never answers holds it 5 s at most.
	old := endSessionTimeout
	endSessionTimeout = 200 * time.Millisecond
	t.Cleanup(func() { endSessionTimeout = old })
	hang := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	start := time.Now()
	EndSession(context.Background(), hang.up, &State{sessionID: "s"})
	if time.Since(start) > 3*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	// Never follows a redirect, whatever the client says.
	var elsewhere atomic.Int64
	redir := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			elsewhere.Add(1)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	follow := *redir.up.Client
	follow.CheckRedirect = nil
	ru := redir.up
	ru.Client = &follow
	EndSession(context.Background(), ru, &State{sessionID: "s"})
	if elsewhere.Load() != 0 {
		t.Fatal("EndSession followed a redirect")
	}
	// Never to another host.
	var dials atomic.Int64
	d := egress.PinnedDialer{Dial: func(context.Context, netip.AddrPort) (net.Conn, error) { dials.Add(1); return nil, errors.New("x") }}
	EndSession(context.Background(), Upstream{URL: "https://other.example/mcp", Host: testHost, Token: []byte(testToken), Client: clientFor(t, testHost, d, nil)}, &State{sessionID: "s"})
	if dials.Load() != 0 {
		t.Fatal("dialed for another host")
	}
}

// Exchanges of one stream run at once and share the state.
func TestExchangeConcurrentState(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("initialize")) {
			w.Header().Set("Mcp-Session-Id", "s-1")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-11-25"}}`)
	}))
	st := &State{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m := "tools/list"
			if i%2 == 0 {
				m = "initialize"
			}
			Exchange(context.Background(), e.up, st, []byte(`{"jsonrpc":"2.0","id":0,"method":"`+m+`"}`), func([]byte) error { return nil })
		}(i)
	}
	wg.Wait()
	if st.SessionID() != "s-1" || st.Version() != "2025-11-25" {
		t.Fatalf("state = %q, %q", st.SessionID(), st.Version())
	}
}

// A 2025-11-25 priming event (an id and empty data) and an event whose data
// is only whitespace are skipped; the answer after them goes through.
func TestExchangeSSESkipsEmptyEvents(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "id: prime-1\ndata:\n\n")
		io.WriteString(w, "id: prime-2\ndata: \ndata:  \t \n\n")
		io.WriteString(w, "data\n\n")
		io.WriteString(w, "id: 3\ndata: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}\n\n")
	}))
	res, lines := collect(t, e.up, &State{}, toolsCall)
	wantOutcome(t, res, OutcomeOK, 200)
	wantLines(t, lines, `{"jsonrpc":"2.0","id":7,"result":{}}`)
}

func TestExchangeSSEStripsBOM(t *testing.T) {
	for _, body := range []string{
		"\xEF\xBB\xBFdata: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}\n\n",
		"\xEF\xBB\xBF\ndata: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}\r\rignored",
	} {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, body)
		}))
		res, lines := collect(t, e.up, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeOK, 200)
		wantLines(t, lines, `{"jsonrpc":"2.0","id":7,"result":{}}`)
	}
}

// Exchange refuses a client that is not built on the pinned transport, so a
// caller cannot fall back to the default one (proxy from the environment, any
// address).
func TestExchangeRefusesUnpinnedClient(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	pinned := clientFor(t, testHost, egress.PinnedDialer{}, nil).Transport.(*http.Transport)
	withProxy := pinned.Clone()
	withProxy.Proxy = http.ProxyFromEnvironment
	noDial := pinned.Clone()
	noDial.DialContext = nil
	tlsDial := pinned.Clone()
	tlsDial.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return tls.Dial("tcp", srv.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	}
	for name, c := range map[string]*http.Client{
		"nil client":        nil,
		"default transport": {},
		"proxy set":         {Transport: withProxy},
		"no DialContext":    {Transport: noDial},
		"TLS dialer":        {Transport: tlsDial},
	} {
		u := Upstream{URL: testURL, Host: testHost, Token: []byte(testToken), Client: c}
		res, lines := collect(t, u, &State{}, toolsCall)
		if res.Outcome != OutcomeUpstreamStatus || res.Status != 0 || len(lines) != 1 ||
			lines[0] != errText("7", "CuliBox could not send this message to example.com.") {
			t.Errorf("%s: %+v %q", name, res, lines)
		}
		EndSession(context.Background(), u, &State{sessionID: "s"})
	}
	if hits.Load() != 0 {
		t.Fatalf("%d requests sent", hits.Load())
	}
}

// A reply never carries an answer to an id the box did not send in this
// exchange.
func TestExchangeDropsForeignIDs(t *testing.T) {
	unreadable := errText("7", "example.com sent a reply CuliBox could not read.")
	for _, reply := range []string{
		`{"jsonrpc":"2.0","id":99,"result":{"other":"session"}}`,
		`{"jsonrpc":"2.0","id":"7","result":{}}`,
		`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"x"}}`,
		`[{"jsonrpc":"2.0","id":7,"result":{}},{"jsonrpc":"2.0","id":8,"result":{}}]`,
		`{"jsonrpc":"2.0","result":{}}`,
	} {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, reply)
		}))
		res, lines := collect(t, e.up, &State{}, toolsCall)
		wantOutcome(t, res, OutcomeUpstreamStatus, 200)
		wantLines(t, lines, unreadable)
	}
	// Any spelling of the same id is the same id.
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":"ab","result":{}}`)
	}))
	res, lines := collect(t, e.up, &State{}, `{"jsonrpc":"2.0","id":"ab","method":"tools/list"}`)
	wantOutcome(t, res, OutcomeOK, 200)
	wantLines(t, lines, `{"jsonrpc":"2.0","id":"ab","result":{}}`)

	// In a stream, a foreign answer is skipped and the real one still comes.
	e = newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":99,\"result\":{\"x\":1}}\n\n")
		io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":\"s-1\",\"method\":\"sampling/createMessage\"}\n\n")
		io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}\n\n")
	}))
	res, lines = collect(t, e.up, &State{}, toolsCall)
	wantOutcome(t, res, OutcomeOK, 200)
	wantLines(t, lines, `{"jsonrpc":"2.0","id":"s-1","method":"sampling/createMessage"}`, `{"jsonrpc":"2.0","id":7,"result":{}}`)

	// A notification's stream carries no answers either.
	e = newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n\n")
	}))
	res, lines = collect(t, e.up, &State{}, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	wantOutcome(t, res, OutcomeOK, 200)
	wantLines(t, lines)
}

// The session id of an initialize reply is kept only once the answer has
// passed every check.
func TestExchangeSessionKeptOnlyAfterChecks(t *testing.T) {
	const initLine = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`
	for name, h := range map[string]http.HandlerFunc{
		"reflected token": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Mcp-Session-Id", "sess-1")
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18","echo":"`+testToken+`"}}`)
		},
		"line too large": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Mcp-Session-Id", "sess-1")
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18","pad":"`+strings.Repeat("p", maxEvent)+`"}}`)
		},
		"unreadable": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Mcp-Session-Id", "sess-1")
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}`)
		},
		"foreign id": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Mcp-Session-Id", "sess-1")
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":5,"result":{"protocolVersion":"2025-06-18"}}`)
		},
		"stream cut before the answer": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Mcp-Session-Id", "sess-1")
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"n\"}\n\n")
		},
	} {
		e := newEnv(t, h)
		st := &State{}
		res, _ := collect(t, e.up, st, initLine)
		if res.Outcome == OutcomeOK || st.SessionID() != "" || st.Version() != "" {
			t.Errorf("%s: outcome %q, state %q, %q", name, res.Outcome, st.SessionID(), st.Version())
		}
	}
}

// A notification answered with an event stream the server keeps open ends at
// the idle limit with nothing emitted.
func TestExchangeNotificationOpenStream(t *testing.T) {
	old := sseIdle
	sseIdle = 200 * time.Millisecond
	t.Cleanup(func() { sseIdle = old })
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	res, lines := collect(t, e.up, &State{}, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	wantOutcome(t, res, OutcomeTimeout, 200)
	wantLines(t, lines)
}

// The 15 minutes end a reply still streaming with its own words.
func TestExchangeTimeoutWhileStreaming(t *testing.T) {
	old := exchangeTimeout
	exchangeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { exchangeTimeout = old })
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.Copy(io.Discard, r.Body)
		for {
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}))
	res, lines := collect(t, e.up, &State{}, toolsCall)
	wantOutcome(t, res, OutcomeTimeout, 200)
	wantLines(t, lines, errText("7", "example.com did not finish within 15 minutes."))
}

// A reply cut in the middle of its body says so.
func TestExchangeReplyCutOff(t *testing.T) {
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"n\"}\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	res, lines := collect(t, e.up, &State{}, toolsCall)
	wantOutcome(t, res, OutcomeUpstreamStatus, 200)
	wantLines(t, lines, `{"jsonrpc":"2.0","method":"n"}`, errText("7", "The reply from example.com was cut off."))
}

// A reply line of many small objects (a batch, or one object with many keys)
// costs memory by its size, not by how many objects or keys it holds.
func TestExchangeBatchReplyAllocs(t *testing.T) {
	fill := func(head, item, tail string) string {
		n := (maxEvent - 256) / (len(item) + 1)
		return head + strings.TrimSuffix(strings.Repeat(item+",", n), ",") + tail
	}
	ended := errText("7", "example.com ended the reply without an answer.")
	unreadable := errText("7", "example.com sent a reply CuliBox could not read.")
	for _, c := range []struct {
		name, line string
		jsonOut    string // outcome of the JSON path; the stream path in sseOut
		sseOut     string
		jsonLast   string // the last line emitted on the JSON path ("" = the reply)
	}{
		{"ids without result", fill("[", `{"id":7}`, "]"), OutcomeUpstreamStatus, OutcomeUpstreamStatus, ended},
		{"empty objects", fill("[", `{}`, "]"), OutcomeUpstreamStatus, OutcomeUpstreamStatus, unreadable},
		{"answers", fill("[", `{"id":7,"result":0}`, "]"), OutcomeOK, OutcomeOK, ""},
		{"one object, many keys", fill(`{"jsonrpc":"2.0","id":7,"result":0,`, `"k":0`, "}"), OutcomeOK, OutcomeOK, ""},
	} {
		for _, sse := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s sse=%v", c.name, sse), func(t *testing.T) {
				msg, _ := inspect([]byte(toolsCall))
				var last []byte
				x := newExchange(Upstream{Token: []byte(testToken)}, testHost, &State{}, func(b []byte) error {
					last = append(last[:0], b[:min(len(b), 200)]...)
					return nil
				}, msg.ids)
				stopped := func(bool) (string, bool) { return "", false }
				body := c.line
				if sse {
					body = "data: " + c.line + "\n\n"
				}
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				var out string
				if sse {
					out = x.readSSE(strings.NewReader(body), stopped)
				} else {
					out = x.readJSON(strings.NewReader(body), -1, stopped)
				}
				runtime.ReadMemStats(&after)
				want := c.jsonOut
				if sse {
					want = c.sseOut
				}
				if out != want {
					t.Fatalf("outcome %q, want %q (last line %.120q)", out, want, last)
				}
				if !sse && c.jsonLast != "" && string(last) != c.jsonLast {
					t.Fatalf("last line %.120q, want %q", last, c.jsonLast)
				}
				alloc := after.TotalAlloc - before.TotalAlloc
				t.Logf("%.1f MiB allocated for a %.1f MiB line", float64(alloc)/(1<<20), float64(len(c.line))/(1<<20))
				if alloc > 4*maxEvent {
					t.Fatalf("allocated %d bytes for a %d byte line", alloc, len(c.line))
				}
			})
		}
	}
}

func TestExchangeEndedWithoutAnswer(t *testing.T) {
	ended := "example.com ended the reply without an answer."
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
	}))
	res, lines := collect(t, e.up, &State{}, toolsCall)
	wantOutcome(t, res, OutcomeUpstreamStatus, 200)
	wantLines(t, lines, errText("7", ended))

	// A batch answered in part: the reply goes through, the rest is told.
	e = newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `[{"jsonrpc":"2.0","id":1,"result":{}}]`)
	}))
	res, lines = collect(t, e.up, &State{}, `[{"jsonrpc":"2.0","id":1,"method":"a"},{"jsonrpc":"2.0","id":"two","method":"b"}]`)
	wantOutcome(t, res, OutcomeUpstreamStatus, 200)
	wantLines(t, lines, `[{"jsonrpc":"2.0","id":1,"result":{}}]`, errText(`"two"`, ended))
}

// The session id and version are on the State before the initialize answer
// reaches the box: the agent's next message may go out at once.
func TestExchangeStateSetBeforeInitAnswer(t *testing.T) {
	const initLine = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`
	const reply = `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`
	for _, sse := range []bool{false, true} {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Mcp-Session-Id", "sess-1")
			if sse {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: "+reply+"\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, reply)
		}))
		st := &State{}
		seen := false
		res := Exchange(context.Background(), e.up, st, []byte(initLine), func(b []byte) error {
			seen = true
			if st.SessionID() != "sess-1" || st.Version() != "2025-06-18" {
				t.Errorf("sse=%v: at emit the state is %q, %q", sse, st.SessionID(), st.Version())
			}
			return nil
		})
		if !seen || res.Outcome != OutcomeOK {
			t.Fatalf("sse=%v: emitted %v, outcome %q", sse, seen, res.Outcome)
		}
	}
}

// Keys are read as an MCP peer reads them: "Method" is not "method", so an
// answer to another id cannot pass for a server request.
func TestExchangeKeysAreExact(t *testing.T) {
	for _, sse := range []bool{false, true} {
		e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			disguised := `{"jsonrpc":"2.0","Method":"x","id":99,"result":{}}`
			if sse {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: "+disguised+"\n\n")
				io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"\\u006dethod\":\"n\"}\n\n")
				io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, disguised)
		}))
		res, lines := collect(t, e.up, &State{}, toolsCall)
		if sse {
			wantOutcome(t, res, OutcomeOK, 200)
			wantLines(t, lines, `{"jsonrpc":"2.0","\u006dethod":"n"}`, `{"jsonrpc":"2.0","id":7,"result":{}}`)
			continue
		}
		wantOutcome(t, res, OutcomeUpstreamStatus, 200)
		wantLines(t, lines, errText("7", "example.com sent a reply CuliBox could not read."))
	}
}

// A box batch of 50k requests answered by a batch of 50k answers is matched
// through an index: time and memory follow the size of the lines, not the
// product of their counts.
func TestExchangeLargeBatchMatchesLinearly(t *testing.T) {
	const n = 50000
	var box, reply strings.Builder
	box.WriteString("[")
	reply.WriteString("[")
	for i := 0; i < n; i++ {
		if i > 0 {
			box.WriteString(",")
			reply.WriteString(",")
		}
		fmt.Fprintf(&box, `{"jsonrpc":"2.0","id":%d,"method":"a"}`, i)
		// Answered in reverse order; the first answer spells its id another way.
		id := strconv.Itoa(n - 1 - i)
		if i == 0 {
			id = strconv.Itoa(n-1) + "e0"
		}
		fmt.Fprintf(&reply, `{"jsonrpc":"2.0","id":%s,"result":0}`, id)
	}
	box.WriteString("]")
	reply.WriteString("]")
	boxLine, replyBody := box.String(), reply.String()

	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, replyBody)
	}))
	start := time.Now()
	res, lines := collect(t, e.up, &State{}, boxLine)
	took := time.Since(start)
	wantOutcome(t, res, OutcomeOK, 200)
	if len(lines) != 1 || len(lines[0]) != len(replyBody) {
		t.Fatalf("%d lines", len(lines))
	}
	t.Logf("%d requests, %d answers: %v end to end", n, n, took)
	if took > 5*time.Second {
		t.Fatalf("took %v", took)
	}

	// The exchange's own allocations: the index, the read and the line.
	stopped := func(bool) (string, bool) { return "", false }
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	msg, _ := inspect([]byte(boxLine))
	x := newExchange(Upstream{Token: []byte(testToken)}, testHost, &State{}, func([]byte) error { return nil }, msg.ids)
	out := x.readJSON(strings.NewReader(replyBody), -1, stopped)
	runtime.ReadMemStats(&after)
	if out != OutcomeOK || x.left != 0 {
		t.Fatalf("outcome %q, %d left", out, x.left)
	}
	alloc := after.TotalAlloc - before.TotalAlloc
	t.Logf("%.1f MiB allocated for a %.1f MiB box line and a %.1f MiB reply", float64(alloc)/(1<<20),
		float64(len(boxLine))/(1<<20), float64(len(replyBody))/(1<<20))
	if alloc > 4*maxEvent {
		t.Fatalf("allocated %d bytes", alloc)
	}
}

// Once the stream's ctx ends, a failure stops answering the requests left.
func TestExchangeFailStopsWhenStreamEnds(t *testing.T) {
	msg, _ := inspect([]byte(`[{"id":1,"method":"a"},{"id":2,"method":"a"},{"id":3,"method":"a"}]`))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := 0
	x := newExchange(Upstream{}, testHost, &State{}, func([]byte) error {
		n++
		cancel()
		return nil
	}, msg.ids)
	x.ctx = ctx
	x.fail(OutcomeUpstreamStatus, "x")
	if n != 1 || x.left != 0 {
		t.Fatalf("emitted %d, %d left", n, x.left)
	}
}

// replyEnv serves one JSON reply or one event stream.
func replyEnv(t *testing.T, sse bool, body string) *env {
	t.Helper()
	return newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sse {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		io.WriteString(w, body)
	}))
}

func sseOf(lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("data: " + l + "\n\n")
	}
	return b.String()
}

const boxPair = `[{"jsonrpc":"2.0","id":1,"method":"a"},{"jsonrpc":"2.0","id":2,"method":"b"}]`

// An object with two ids is not read: a peer keeps only the last one, so one
// request would look answered while another never is.
func TestExchangeRefusesRepeatedIDMember(t *testing.T) {
	unreadable := "example.com sent a reply CuliBox could not read."
	reply := `{"jsonrpc":"2.0","id":1,"id":2,"result":{}}`
	for _, sse := range []bool{false, true} {
		body := reply
		if sse {
			body = sseOf(reply)
		}
		res, lines := collect(t, replyEnv(t, sse, body).up, &State{}, boxPair)
		wantOutcome(t, res, OutcomeUpstreamStatus, 200)
		wantLines(t, lines, errText("1", unreadable), errText("2", unreadable))
	}
	// In a batch element and in a server request too.
	res, lines := collect(t, replyEnv(t, true, sseOf(`[{"jsonrpc":"2.0","id":1,"result":{}},{"jsonrpc":"2.0","id":2,"id":2,"result":{}}]`)).up, &State{}, boxPair)
	wantOutcome(t, res, OutcomeUpstreamStatus, 200)
	wantLines(t, lines, errText("1", unreadable), errText("2", unreadable))
	res, lines = collect(t, replyEnv(t, true, sseOf(`{"jsonrpc":"2.0","id":"s","id":"t","method":"sampling/createMessage"}`)).up, &State{}, toolsCall)
	wantOutcome(t, res, OutcomeUpstreamStatus, 200)
	wantLines(t, lines, errText("7", unreadable))
}

// A second answer to the same request is dropped; the first one goes through.
func TestExchangeDropsRepeatedAnswers(t *testing.T) {
	a1 := `{"jsonrpc":"2.0","id":1,"result":"first"}`
	a1again := `{"jsonrpc":"2.0","id":1,"result":"second"}`
	a2 := `{"jsonrpc":"2.0","id":2,"result":{}}`
	// In one batch.
	for _, sse := range []bool{false, true} {
		body := "[" + a1 + "," + a1again + "," + a2 + "]"
		if sse {
			body = sseOf(body)
		}
		res, lines := collect(t, replyEnv(t, sse, body).up, &State{}, boxPair)
		wantOutcome(t, res, OutcomeOK, 200)
		wantLines(t, lines, "["+a1+","+a2+"]")
	}
	// Across events of one stream.
	res, lines := collect(t, replyEnv(t, true, sseOf(a1, a1again, "["+a1again+"]", a2)).up, &State{}, boxPair)
	wantOutcome(t, res, OutcomeOK, 200)
	wantLines(t, lines, a1, a2)
}

// An object with a method and a result or an error is neither a request nor
// an answer, so it is never passed on as a server request.
func TestExchangeRefusesMethodWithResult(t *testing.T) {
	unreadable := errText("7", "example.com sent a reply CuliBox could not read.")
	for _, reply := range []string{
		`{"jsonrpc":"2.0","id":7,"method":"x","result":{}}`,
		`{"jsonrpc":"2.0","id":"s-1","method":"sampling/createMessage","error":{"code":1,"message":"m"}}`,
	} {
		for _, sse := range []bool{false, true} {
			body := reply
			if sse {
				body = sseOf(reply, `{"jsonrpc":"2.0","id":7,"result":{}}`)
			}
			res, lines := collect(t, replyEnv(t, sse, body).up, &State{}, toolsCall)
			wantOutcome(t, res, OutcomeUpstreamStatus, 200)
			wantLines(t, lines, unreadable)
		}
	}
}

// A line over 4 MiB is refused and nothing goes upstream. Only a valid line is
// walked for its requests, each of which gets the error; an invalid one gets no
// line, and nothing invalid or split is ever echoed as an id.
func TestExchangeOversizeLine(t *testing.T) {
	var hits atomic.Int64
	e := newEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	pad := strings.Repeat("z", maxLine)
	tooLarge := "This message is too large (limit 4 MB)."
	exact := func(s string) []byte { b := []byte(s); return b[:len(b):len(b)] }
	run := func(name string, line []byte, want ...string) {
		t.Helper()
		var got []string
		res := Exchange(context.Background(), e.up, &State{}, line, func(b []byte) error {
			if !json.Valid(b) || bytes.IndexByte(b, '\n') >= 0 {
				t.Errorf("%s: emitted an invalid or split line %.120q", name, b)
			}
			got = append(got, string(b))
			return nil
		})
		if res.Outcome != OutcomeBadLine || res.BytesUp != 0 {
			t.Errorf("%s: %+v", name, res)
		}
		if len(got) != len(want) {
			t.Errorf("%s: lines %.200q, want %q", name, got, want)
			return
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: line %d = %q, want %q", name, i, got[i], want[i])
			}
		}
	}
	head := `{"jsonrpc":"2.0","method":"x","params":"` + pad + `"`
	run("ends in a bare key", exact(head+`,"id"`))
	run("ends in an open key", exact(head+`,"id`))
	run("ends after the colon", exact(head+`,"id":`))
	run("never closed", exact(`{"jsonrpc":"2.0","id":"big","method":"x","params":{"x":"`+pad+`"`))
	for _, id := range []string{"-Inf", "0x1p3", "1.", "0123", `"abc\"`, "\"a\nb\""} {
		run("id "+id, exact(head+`,"id":`+id+`}`))
	}
	run("valid object", exact(head+`,"id":"big"}`), errText(`"big"`, tooLarge))
	third := strings.Repeat("y", maxLine/2)
	batch := `[{"jsonrpc":"2.0","id":1,"method":"a","params":"` + third + `"},` +
		`{"jsonrpc":"2.0","id":"two","method":"b","params":"` + third + `"},` +
		`{"jsonrpc":"2.0","method":"notifications/n"},` +
		`{"jsonrpc":"2.0","id":3,"method":"c"}]`
	run("valid batch", exact(batch), errText("1", tooLarge), errText(`"two"`, tooLarge), errText("3", tooLarge))
	run("invalid batch", exact(strings.TrimSuffix(batch, "]")))
	if hits.Load() != 0 {
		t.Fatalf("%d requests went upstream", hits.Load())
	}
}

// The walkers read validated JSON; on anything else they still stay inside the
// input and end.
func TestWalkersStayInBounds(t *testing.T) {
	for _, in := range []string{
		`{"a":1,"id"`, `{"a":1,"id`, `{"a":1,"id":`, `{"a":1,"id": `, `{"`, `{"\`, `{"a":"\`, `{"\u12`,
		`[}`, `[{`, `[,`, `[1,`, `[{"a":}`, `{"a"}`, `{"a":1"b":2}`, `[` + strings.Repeat("[", 64),
	} {
		b := []byte(in)
		b = b[:len(b):len(b)]
		var w walker
		w.members(b, func(k, v []byte) bool { return true })
		elements(b, func(v []byte) bool {
			w.members(v, func(k, v []byte) bool { return true })
			return true
		})
		inspect(b)
	}
}

// An id that is not one valid JSON value is never echoed, however it got there.
func TestErrorLineEchoesOnlyValidIDs(t *testing.T) {
	ids := []reqID{{raw: []byte("-Inf")}, {raw: []byte("\"a\nb\"")}, {raw: []byte(`"ok"`)}}
	var got []string
	x := newExchange(Upstream{}, testHost, &State{}, func(b []byte) error { got = append(got, string(b)); return nil }, ids)
	x.fail(OutcomeUpstreamStatus, "x")
	wantLines(t, got, errText(`"ok"`, "x"))
}

// FuzzOversizeRefusal runs the refusal of an oversize line (the size check
// itself is skipped, so small inputs reach it) and the walkers on any input:
// no panic, no endless loop, every line emitted is one valid JSON line, and an
// input that is not valid JSON gets no line.
func FuzzOversizeRefusal(f *testing.F) {
	for _, s := range []string{
		`{"jsonrpc":"2.0","method":"x","params":"z","id"`,
		`{"jsonrpc":"2.0","method":"x","params":"z","id`,
		`{"jsonrpc":"2.0","method":"x","id":-Inf}`,
		`{"jsonrpc":"2.0","method":"x","id":0x1p3}`,
		`{"jsonrpc":"2.0","method":"x","id":1.}`,
		`{"jsonrpc":"2.0","method":"x","id":0123}`,
		`{"jsonrpc":"2.0","method":"x","id":"abc\"}`,
		"{\"jsonrpc\":\"2.0\",\"method\":\"x\",\"id\":\"a\nb\"}",
		`[{"id":1,"method":"a"},{"id":"two","method":"b"},{"id":3,"method":"c"}]`,
		`[{"id":1,"method":"a"},{"id":"two","method":"b"`,
		`[}`, `{"a":1"b":2}`, `{"id":"\ud800","method":"m"}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		line := data[:len(data):len(data)]
		var w walker
		w.members(line, func(k, v []byte) bool { return true })
		elements(line, func(v []byte) bool { return true })
		valid := json.Valid(line)
		n := 0
		refuseLine(context.Background(), line, OutcomeBadLine, errorMessage(textLineTooLarge), func(b []byte) error {
			n++
			if !json.Valid(b) || bytes.IndexByte(b, '\n') >= 0 {
				t.Fatalf("emitted %q", b)
			}
			return nil
		})
		if !valid && n > 0 {
			t.Fatalf("an invalid line got %d lines", n)
		}
	})
}

// The refusal of an oversize batch stops answering once the stream ends.
func TestRefuseOversizeStopsWhenStreamEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := 0
	refuseLine(ctx, []byte(`[{"id":1,"method":"a"},{"id":2,"method":"a"},{"id":3,"method":"a"}]`), OutcomeBadLine, errorMessage(textLineTooLarge), func([]byte) error {
		n++
		cancel()
		return nil
	})
	if n != 1 {
		t.Fatalf("emitted %d lines after the stream ended", n)
	}
}

package mcpfwd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/hostmatch"
)

// The caps of one exchange (the Limits table of the 1b plan). The reply total
// is counted after gzip is undone.
const (
	maxLine        = 4 << 20  // one line from the box
	maxEvent       = 4 << 20  // one event of an event-stream reply
	maxReply       = 16 << 20 // one exchange's reply in total
	maxHeaderValue = 256      // a header value taken from the line or the reply
	// statelessVersion is the first MCP revision with no session, where every
	// POST names its method (and, for some methods, its target) in headers.
	statelessVersion = "2026-07-28"
)

// Variables so tests can shrink them.
var (
	// exchangeTimeout bounds one exchange, from send to the last reply byte.
	exchangeTimeout = 15 * time.Minute
	// sseIdle is the longest silence between two bytes of a reply body.
	sseIdle = 5 * time.Minute
	// endSessionTimeout bounds the DELETE that ends a session.
	endSessionTimeout = 5 * time.Second
)

var versionRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

var (
	errIdle     = errors.New("reply went silent")
	errTooLarge = errors.New("reply too large")
)

// Upstream is the one server an exchange may reach. URL and Host come from the
// stored Library entry; Token is the value resolved for this exchange. Client
// is built per stream by the caller on egress.PinnedTransport(Host, ...), so it
// dials only Host on 443, through no proxy; Exchange never follows a redirect
// and sets no overall timeout, whatever the client says.
type Upstream struct {
	URL    string
	Host   string
	Token  []byte
	Client *http.Client
}

// State is what one stream learns from the server: the session id from the
// initialize reply's Mcp-Session-Id header, and the protocol version from the
// first initialize result. Exchanges of one stream share it and may run at
// once. The zero value is ready to use.
type State struct {
	mu        sync.Mutex
	sessionID string
	version   string
}

// SessionID is the session the server gave this stream, or "".
func (s *State) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

// Version is the protocol version of the first initialize result, or "".
func (s *State) Version() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.version
}

func (s *State) snapshot() (session, version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID, s.version
}

func (s *State) setSession(id string) {
	s.mu.Lock()
	s.sessionID = id
	s.mu.Unlock()
}

func (s *State) setVersion(v string) {
	s.mu.Lock()
	if s.version == "" {
		s.version = v
	}
	s.mu.Unlock()
}

// clearSession forgets the session id if it is still the one sent, so a 404
// for an old session never drops a newer one.
func (s *State) clearSession(sent string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sent == "" || s.sessionID != sent {
		return false
	}
	s.sessionID = ""
	return true
}

// Result is what one exchange did, for its record. Status is the upstream HTTP
// status, 0 when none came back. Outcome is one of the Outcome constants.
type Result struct {
	BytesUp, BytesDown int64
	Outcome            string
	Status             int
}

// The agent-facing error texts (draft). Each names the host only.
func textTokenRefused(host string, n int) string {
	return host + " did not accept the token (HTTP " + strconv.Itoa(n) + ")."
}
func textStatus(host string, n int) string { return host + " answered HTTP " + strconv.Itoa(n) + "." }
func textRedirect(host string) string {
	return host + " answered with a redirect, which CuliBox does not follow."
}
func textPrivate(host string) string { return host + " resolves to a local or private address." }
func textTooLarge(host string) string {
	return "the reply from " + host + " is too large (limit 16 MB)."
}
func textTimeout(host string) string { return host + " did not answer within 15 minutes." }
func textReflected(host string) string {
	return "the reply from " + host + " contained the token, so CuliBox held it back."
}
func textSessionEnded(host string) string {
	return host + " ended this MCP session. Restart the MCP server to reconnect."
}

const textBadLine = "this message is not valid JSON-RPC."

// errorLine is the JSON-RPC error CuliBox answers a request with.
func errorLine(id json.RawMessage, text string) []byte {
	msg, _ := json.Marshal("CuliBox: " + text)
	b := make([]byte, 0, 80+len(id)+len(msg))
	b = append(b, `{"jsonrpc":"2.0","id":`...)
	b = append(b, id...)
	b = append(b, `,"error":{"code":-32000,"message":`...)
	b = append(b, msg...)
	return append(b, `}}`...)
}

// message is the part of a box line Exchange reads. Keys are matched exactly
// (encoding/json would match a struct field case-insensitively).
type message struct {
	ids         []json.RawMessage // the requests in the line, compacted
	object      bool              // one object, not a batch
	method      json.RawMessage   // object only
	params      map[string]json.RawMessage
	initialize  bool
	metaVersion string
}

// requestID is the id of m when m is a request (a method and a string or
// number id), compacted; nil for a notification or a response.
func requestID(m map[string]json.RawMessage) json.RawMessage {
	if _, ok := m["method"]; !ok {
		return nil
	}
	id := bytes.TrimSpace(m["id"])
	if len(id) == 0 || !(id[0] == '"' || id[0] == '-' || (id[0] >= '0' && id[0] <= '9')) {
		return nil
	}
	var b bytes.Buffer
	if json.Compact(&b, id) != nil {
		return nil
	}
	return b.Bytes()
}

// inspect reads a box line. ok is false for a line Exchange refuses (not a
// JSON object or array, or longer than maxLine); ids is still filled when the
// line is JSON, so the refusal can answer each request in it.
func inspect(line []byte) (msg message, ok bool) {
	t := bytes.TrimLeft(line, " \t\r\n")
	if len(t) == 0 || (t[0] != '{' && t[0] != '[') || !json.Valid(line) {
		return msg, false
	}
	if t[0] == '{' {
		var m map[string]json.RawMessage
		if json.Unmarshal(line, &m) != nil {
			return msg, false
		}
		msg.object = true
		if id := requestID(m); id != nil {
			msg.ids = append(msg.ids, id)
		}
		msg.method = m["method"]
		if p := bytes.TrimSpace(m["params"]); len(p) > 0 && p[0] == '{' {
			_ = json.Unmarshal(p, &msg.params)
		}
		var name string
		msg.initialize = json.Unmarshal(msg.method, &name) == nil && name == "initialize"
		msg.metaVersion = metaVersion(msg.params["_meta"])
	} else {
		var items []json.RawMessage
		if json.Unmarshal(line, &items) != nil {
			return msg, false
		}
		for _, it := range items {
			var m map[string]json.RawMessage
			if json.Unmarshal(it, &m) == nil {
				if id := requestID(m); id != nil {
					msg.ids = append(msg.ids, id)
				}
			}
		}
	}
	return msg, len(line) <= maxLine
}

// metaVersion is the protocol version a stateless (2026-07-28) request names
// in params._meta: the greatest version-shaped string under a key that is
// "protocolVersion" or ends in "/protocolVersion". The key is inferred from the
// research summary (each request carries its version in _meta); host row HB1
// confirms it.
func metaVersion(raw json.RawMessage) string {
	var meta map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &meta) != nil {
		return ""
	}
	best := ""
	for k, v := range meta {
		if k != "protocolVersion" && !strings.HasSuffix(k, "/protocolVersion") {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) == nil && versionRE.MatchString(s) && s > best {
			best = s
		}
	}
	return best
}

// headerValue is a value safe to send as a header: 1 to 256 bytes of visible
// ASCII.
func headerValue(s string) bool {
	if len(s) == 0 || len(s) > maxHeaderValue {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// stringField reads raw as a JSON string. present is false when raw is absent.
func stringField(raw json.RawMessage) (s string, present, ok bool) {
	if len(raw) == 0 {
		return "", false, true
	}
	if json.Unmarshal(raw, &s) != nil {
		return "", true, false
	}
	return s, true, true
}

// mcpHeaders are the Mcp-Method and Mcp-Name values of a stateless request.
// ok is false when a value the line gives cannot be a header.
func (m message) mcpHeaders() (method, name string, ok bool) {
	if !m.object {
		return "", "", true
	}
	method, present, isString := stringField(m.method)
	if !present {
		return "", "", true
	}
	if !isString || !headerValue(method) {
		return "", "", false
	}
	var key string
	switch method {
	case "tools/call", "prompts/get":
		key = "name"
	case "resources/read":
		key = "uri"
	default:
		return method, "", true
	}
	name, present, isString = stringField(m.params[key])
	if !present {
		return method, "", true
	}
	if !isString || !headerValue(name) {
		return "", "", false
	}
	return method, name, true
}

// entryURL checks that rawURL is an https address on host's port 443 with no
// user part, so the token is never handed to a request for another place.
func entryURL(rawURL, host string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	got, ok1 := hostmatch.Normalize(u.Hostname())
	want, ok2 := hostmatch.Normalize(host)
	return ok1 && ok2 && got == want
}

// countReader counts the bytes the transport takes from the request body. The
// transport reads it on its own goroutine.
type countReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// replyReader reads a reply body: it counts the bytes, fails with errTooLarge
// past maxReply (it never asks the body for more than maxReply+1), and restarts
// the idle timer on every read.
type replyReader struct {
	lr   io.LimitedReader
	n    int64
	idle *time.Timer
}

func (r *replyReader) Read(p []byte) (int, error) {
	n, err := r.lr.Read(p)
	r.n += int64(n)
	if n > 0 {
		r.idle.Reset(sseIdle)
	}
	if r.n > maxReply {
		return n, errTooLarge
	}
	return n, err
}

// exchange is one forwarded line on its way back.
type exchange struct {
	u       Upstream
	host    string
	emit    func([]byte) error
	pending []json.RawMessage // requests of the line not answered yet
	initID  json.RawMessage   // the id of an initialize request, if any
	st      *State
	broken  bool // emit failed: the box side is gone
}

// fail answers every request still pending with text. It returns outcome.
func (x *exchange) fail(outcome, text string) string {
	for _, id := range x.pending {
		if x.broken {
			break
		}
		if x.emit(errorLine(id, text)) != nil {
			x.broken = true
		}
	}
	x.pending = nil
	return outcome
}

// deliver sends one reply line to the box. done is true when the exchange must
// stop reading: every request is answered, the box side is gone, or the line
// held the token (outcome then says which).
func (x *exchange) deliver(line []byte) (done bool, outcome string) {
	if reflects(line, x.u.Token) {
		return true, x.fail(OutcomeReflected, textReflected(x.host))
	}
	if x.emit(line) != nil {
		x.broken = true
		return true, OutcomeCancelled
	}
	had := len(x.pending) > 0
	x.answered(line)
	if had && len(x.pending) == 0 {
		return true, OutcomeOK
	}
	return false, ""
}

// answered drops from pending the requests line responds to, and keeps the
// version of an initialize result.
func (x *exchange) answered(line []byte) {
	var objs []map[string]json.RawMessage
	if line[0] == '[' {
		_ = json.Unmarshal(line, &objs)
	} else {
		var m map[string]json.RawMessage
		if json.Unmarshal(line, &m) == nil {
			objs = append(objs, m)
		}
	}
	for _, m := range objs {
		if _, isRequest := m["method"]; isRequest {
			continue
		}
		_, hasResult := m["result"]
		_, hasError := m["error"]
		if !hasResult && !hasError {
			continue
		}
		var id bytes.Buffer
		if json.Compact(&id, m["id"]) != nil {
			continue
		}
		for i, p := range x.pending {
			if bytes.Equal(p, id.Bytes()) {
				x.pending = append(x.pending[:i:i], x.pending[i+1:]...)
				break
			}
		}
		if x.initID != nil && bytes.Equal(x.initID, id.Bytes()) && hasResult {
			var r struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if json.Unmarshal(m["result"], &r) == nil && versionRE.MatchString(r.ProtocolVersion) {
				x.st.setVersion(r.ProtocolVersion)
			}
		}
	}
}

// reflects reports that line holds the token, raw or in any JSON spelling of
// it inside a string (a line with no backslash has no other spelling).
func reflects(line, token []byte) bool {
	if bytes.Contains(line, token) {
		return true
	}
	if bytes.IndexByte(line, '\\') < 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if s, ok := tok.(string); ok && strings.Contains(s, string(token)) {
			return true
		}
	}
}

// compactLine turns one reply document into one line. ok is false when it is
// not a JSON object or array.
func compactLine(doc []byte) ([]byte, bool) {
	var b bytes.Buffer
	b.Grow(len(doc))
	if json.Compact(&b, doc) != nil {
		return nil, false
	}
	out := b.Bytes()
	if len(out) == 0 || (out[0] != '{' && out[0] != '[') {
		return nil, false
	}
	return out, true
}

// Exchange forwards one line from the box to the upstream as a Streamable HTTP
// POST with the Bearer token, and calls emit once per reply line as it arrives
// (an event stream is passed on event by event, never buffered whole). A
// failure the agent should hear of is emitted as a JSON-RPC error for each
// request in the line; the upstream's own error body is never passed on. When
// ctx ends, the exchange stops with OutcomeCancelled and emits nothing more.
// Nothing Exchange emits, returns or logs holds the token, a header or the URL
// beyond its host.
func Exchange(ctx context.Context, u Upstream, st *State, line []byte, emit func([]byte) error) Result {
	var res Result
	host, ok := hostmatch.Normalize(u.Host)
	if !ok {
		host = "the server"
	}
	msg, ok := inspect(line)
	x := &exchange{u: u, host: host, emit: emit, pending: msg.ids, st: st}
	if !ok {
		res.Outcome = x.fail(OutcomeBadLine, textBadLine)
		return res
	}
	session, version := st.snapshot()
	if msg.metaVersion != "" {
		version = msg.metaVersion
	}
	var mcpMethod, mcpName string
	if version >= statelessVersion {
		if mcpMethod, mcpName, ok = msg.mcpHeaders(); !ok {
			res.Outcome = x.fail(OutcomeBadLine, textBadLine)
			return res
		}
	}
	if u.Client == nil || len(u.Token) == 0 || !entryURL(u.URL, u.Host) {
		res.Outcome = x.fail(OutcomeUpstreamStatus, textStatus(host, 0))
		return res
	}
	if msg.initialize && len(msg.ids) == 1 {
		x.initID = msg.ids[0]
	}

	tctx, cancelT := context.WithTimeout(ctx, exchangeTimeout)
	defer cancelT()
	rctx, cancelR := context.WithCancelCause(tctx)
	defer cancelR(nil)
	// stopped classifies an error seen after ctx, the 15 minutes or the idle
	// timer ended the request. ok is false when none of them did.
	stopped := func() (outcome string, ok bool) {
		switch {
		case ctx.Err() != nil:
			x.pending = nil
			return OutcomeCancelled, true
		case tctx.Err() != nil, errors.Is(context.Cause(rctx), errIdle):
			return x.fail(OutcomeTimeout, textTimeout(host)), true
		}
		return "", false
	}

	up := new(atomic.Int64)
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, u.URL, countReader{bytes.NewReader(line), up})
	if err != nil {
		res.Outcome = x.fail(OutcomeUpstreamStatus, textStatus(host, 0))
		return res
	}
	req.ContentLength = int64(len(line))
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json, text/event-stream")
	h.Set("Authorization", "Bearer "+string(u.Token))
	h.Set("User-Agent", "CuliBox")
	if session != "" {
		h.Set("Mcp-Session-Id", session)
	}
	if version != "" {
		h.Set("MCP-Protocol-Version", version)
	}
	if mcpMethod != "" {
		h.Set("Mcp-Method", mcpMethod)
	}
	if mcpName != "" {
		h.Set("Mcp-Name", mcpName)
	}
	req.Header = h

	c := *u.Client
	c.Jar = nil
	c.Timeout = 0
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	res.BytesUp = up.Load()
	if err != nil {
		if out, ok := stopped(); ok {
			res.Outcome = out
		} else if errors.Is(err, egress.ErrPrivateAddress) {
			res.Outcome = x.fail(OutcomePrivateAddress, textPrivate(host))
		} else {
			res.Outcome = x.fail(OutcomeUpstreamStatus, textStatus(host, 0))
		}
		return res
	}
	defer resp.Body.Close()
	res.Status = resp.StatusCode

	switch code := resp.StatusCode; {
	case code >= 300 && code < 400:
		res.Outcome = x.fail(OutcomeRedirect, textRedirect(host))
		return res
	case code == http.StatusAccepted:
		res.Outcome = OutcomeOK
		return res
	case code == http.StatusNotFound && session != "":
		st.clearSession(session)
		res.Outcome = x.fail(OutcomeUpstreamStatus, textSessionEnded(host))
		return res
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		res.Outcome = x.fail(OutcomeTokenRefused, textTokenRefused(host, code))
		return res
	case code != http.StatusOK:
		res.Outcome = x.fail(OutcomeUpstreamStatus, textStatus(host, code))
		return res
	}

	if msg.initialize {
		keepSession(st, resp.Header, host)
	}
	idle := time.AfterFunc(sseIdle, func() { cancelR(errIdle) })
	defer idle.Stop()
	body := &replyReader{lr: io.LimitedReader{R: resp.Body, N: maxReply + 1}, idle: idle}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var outcome string
	switch strings.ToLower(mediaType) {
	case "application/json":
		outcome = x.readJSON(body, stopped)
	case "text/event-stream":
		outcome = x.readSSE(body, stopped)
	default:
		outcome = x.fail(OutcomeUpstreamStatus, textStatus(host, http.StatusOK))
	}
	res.BytesDown = body.n
	res.Outcome = outcome
	return res
}

// keepSession keeps the session id an initialize reply names, when it is a
// value CuliBox will send back as a header. Anything else is logged (host
// only) and not kept.
func keepSession(st *State, h http.Header, host string) {
	vals := h.Values("Mcp-Session-Id")
	if len(vals) == 0 {
		return
	}
	if len(vals) != 1 || !headerValue(vals[0]) {
		log.Printf("mcp: %s sent a session id that is not 1 to 256 visible ASCII characters; not kept", host)
		return
	}
	st.setSession(vals[0])
}

// readJSON reads a whole application/json reply and emits it as one line.
func (x *exchange) readJSON(body io.Reader, stopped func() (string, bool)) string {
	doc, err := io.ReadAll(body)
	if err != nil {
		if out, ok := stopped(); ok {
			return out
		}
		if errors.Is(err, errTooLarge) {
			return x.fail(OutcomeTooLarge, textTooLarge(x.host))
		}
		return x.fail(OutcomeUpstreamStatus, textStatus(x.host, http.StatusOK))
	}
	if len(bytes.TrimSpace(doc)) == 0 {
		// An empty answer is fine for a notification, not for a request.
		if len(x.pending) == 0 {
			return OutcomeOK
		}
		return x.fail(OutcomeUpstreamStatus, textStatus(x.host, http.StatusOK))
	}
	line, ok := compactLine(doc)
	doc = nil
	if !ok {
		return x.fail(OutcomeUpstreamStatus, textStatus(x.host, http.StatusOK))
	}
	if done, out := x.deliver(line); done && out != OutcomeOK {
		return out
	}
	if len(x.pending) > 0 {
		// The one reply did not answer every request of the line.
		return x.fail(OutcomeUpstreamStatus, textStatus(x.host, http.StatusOK))
	}
	return OutcomeOK
}

// readSSE reads a text/event-stream reply and emits each message event as one
// line, as soon as its blank line arrives. It stops once every request of the
// line is answered, so a server that keeps the stream open does not hold it.
func (x *exchange) readSSE(body io.Reader, stopped func() (string, bool)) string {
	sc := bufio.NewScanner(body)
	// A field line holds at most one event's data plus its name.
	sc.Buffer(make([]byte, 0, 64<<10), maxEvent+64)
	sc.Split(splitSSELine)
	var data []byte
	event := ""
	for sc.Scan() {
		ln := sc.Bytes()
		if len(ln) == 0 {
			if len(data) > 0 && (event == "" || event == "message") {
				line, ok := compactLine(data[:len(data)-1])
				if !ok {
					return x.fail(OutcomeUpstreamStatus, textStatus(x.host, http.StatusOK))
				}
				if done, out := x.deliver(line); done {
					return out
				}
			}
			data, event = data[:0], ""
			continue
		}
		if ln[0] == ':' {
			continue
		}
		field, value := ln, []byte(nil)
		if i := bytes.IndexByte(ln, ':'); i >= 0 {
			field, value = ln[:i], ln[i+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
		}
		switch string(field) {
		case "data":
			if len(data)+len(value)+1 > maxEvent+1 {
				return x.fail(OutcomeTooLarge, textTooLarge(x.host))
			}
			data = append(data, value...)
			data = append(data, '\n')
		case "event":
			event = string(value)
		}
	}
	err := sc.Err()
	if out, ok := stopped(); ok {
		return out
	}
	if errors.Is(err, errTooLarge) || errors.Is(err, bufio.ErrTooLong) {
		return x.fail(OutcomeTooLarge, textTooLarge(x.host))
	}
	if err != nil || len(x.pending) > 0 {
		// Cut, or ended before every request was answered.
		return x.fail(OutcomeUpstreamStatus, textStatus(x.host, http.StatusOK))
	}
	return OutcomeOK
}

// splitSSELine splits an event stream into lines ended by CRLF, LF or CR.
func splitSSELine(data []byte, atEOF bool) (int, []byte, error) {
	lf := bytes.IndexByte(data, '\n')
	cr := bytes.IndexByte(data, '\r')
	switch {
	case cr >= 0 && (lf < 0 || cr < lf):
		if cr+1 < len(data) {
			if data[cr+1] == '\n' {
				return cr + 2, data[:cr], nil
			}
			return cr + 1, data[:cr], nil
		}
		if atEOF {
			return cr + 1, data[:cr], nil
		}
		return 0, nil, nil // a LF may follow
	case lf >= 0:
		return lf + 1, data[:lf], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// EndSession tells the server the stream's session is over: a DELETE with the
// session headers, bounded by 5 s, best effort. It does nothing when no
// session is known, and forgets the session either way.
func EndSession(ctx context.Context, u Upstream, st *State) {
	session, version := st.snapshot()
	if session == "" {
		return
	}
	st.clearSession(session)
	if u.Client == nil || len(u.Token) == 0 || !entryURL(u.URL, u.Host) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, endSessionTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u.URL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+string(u.Token))
	req.Header.Set("User-Agent", "CuliBox")
	req.Header.Set("Mcp-Session-Id", session)
	if version != "" {
		req.Header.Set("MCP-Protocol-Version", version)
	}
	c := *u.Client
	c.Jar = nil
	c.Timeout = 0
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
}

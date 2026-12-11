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
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/hostmatch"
)

// The caps of one exchange (the Limits table of the 1b plan). The reply total
// is counted after gzip is undone.
const (
	maxLine        = 4 << 20  // one line from the box
	maxEvent       = 4 << 20  // one reply line: an event, or a compacted JSON reply
	maxReply       = 16 << 20 // one exchange's reply in total
	maxHeaderValue = 256      // a header value taken from the line or the reply
	// maxFieldLine caps one line of an event stream: one event's data plus
	// its field name.
	maxFieldLine = maxEvent + 64
	// readChunk is how much of a reply body is read at a time.
	readChunk = 32 << 10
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
// dials only Host on 443, through no proxy. Exchange refuses a client whose
// transport is not of that kind, never follows a redirect and sets no overall
// timeout, whatever the client says.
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

// The agent-facing error texts (draft: the founder has not seen them). Each
// names the host only, never the URL, a header or the token.
func textTokenRefused(host string, n int) string {
	return host + " did not accept the token (HTTP " + strconv.Itoa(n) + ")."
}
func textStatus(host string, n int) string { return host + " answered HTTP " + strconv.Itoa(n) + "." }
func textRedirect(host string) string {
	return host + " answered with a redirect, which CuliBox does not follow."
}
func textPrivate(host string) string { return host + " resolves to a local or private address." }
func textReplyTooLarge(host string) string {
	return "the reply from " + host + " is too large (limit 16 MB)."
}
func textMessageTooLarge(host string) string {
	return "A message in the reply from " + host + " is too large (limit 4 MB)."
}
func textNoAnswer(host string) string    { return host + " did not answer within 15 minutes." }
func textNotFinished(host string) string { return host + " did not finish within 15 minutes." }
func textSilent(host string) string      { return host + " sent nothing for 5 minutes." }
func textReflected(host string) string {
	return "the reply from " + host + " contained the token, so CuliBox held it back."
}
func textSessionEnded(host string) string {
	return host + " ended this MCP session. Restart the MCP server to reconnect."
}
func textConnect(host string) string { return "CuliBox could not connect to " + host + "." }
func textCannotSend(host string) string {
	return "CuliBox could not send this message to " + host + "."
}
func textCutOff(host string) string { return "The reply from " + host + " was cut off." }
func textEndedNoAnswer(host string) string {
	return host + " ended the reply without an answer."
}
func textUnreadable(host string) string { return host + " sent a reply CuliBox could not read." }
func textBadName(host string) string {
	return "This message cannot be sent to " + host + ": a name in it is not allowed."
}

const (
	textBadLine      = "this message is not valid JSON-RPC."
	textLineTooLarge = "This message is too large (limit 4 MB)."
)

// errorLine is the JSON-RPC error CuliBox answers a request with.
func errorLine(id []byte, text string) []byte {
	msg, _ := json.Marshal("CuliBox: " + text)
	b := make([]byte, 0, 80+len(id)+len(msg))
	b = append(b, `{"jsonrpc":"2.0","id":`...)
	b = append(b, id...)
	b = append(b, `,"error":{"code":-32000,"message":`...)
	b = append(b, msg...)
	return append(b, `}}`...)
}

// rawRef is one JSON value as a slice of the document it was decoded from:
// encoding/json hands an Unmarshaler a sub-slice of its input, so a big value
// (a tool result) is skipped, never copied. It is valid only while that
// document is.
type rawRef []byte

func (r *rawRef) UnmarshalJSON(b []byte) error {
	*r = b
	return nil
}

// reqID is one request of the box line: its id as the box wrote it (echoed in
// an error) and a key that compares equal for any spelling of the same value.
type reqID struct {
	raw []byte
	key string
}

// idKey is the comparison key of a JSON-RPC id: a string or a number; "" for
// anything else (null, absent, an object).
func idKey(raw []byte) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	switch c := raw[0]; {
	case c == '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return ""
		}
		return "s" + s
	case c == '-' || (c >= '0' && c <= '9'):
		f, err := strconv.ParseFloat(string(raw), 64)
		if err != nil {
			return ""
		}
		return "n" + strconv.FormatFloat(f, 'g', -1, 64)
	}
	return ""
}

// message is the part of a box line Exchange reads. Keys are matched exactly
// (encoding/json would match a struct field case-insensitively).
type message struct {
	ids         []reqID // the requests in the line
	object      bool    // one object, not a batch
	method      rawRef  // object only
	params      map[string]rawRef
	initialize  bool
	metaVersion string
}

// request is the id of m when m is a request (a method and a string or number
// id); ok is false for a notification or a response.
func request(m map[string]rawRef) (reqID, bool) {
	if _, ok := m["method"]; !ok {
		return reqID{}, false
	}
	k := idKey(m["id"])
	if k == "" {
		return reqID{}, false
	}
	return reqID{raw: bytes.TrimSpace(m["id"]), key: k}, true
}

// inspect reads a box line. ok is false when the line is not a JSON object or
// array; ids is filled whenever the line is JSON, so a refusal can answer each
// request in it.
func inspect(line []byte) (msg message, ok bool) {
	t := bytes.TrimLeft(line, " \t\r\n")
	if len(t) == 0 || (t[0] != '{' && t[0] != '[') || !json.Valid(line) {
		return msg, false
	}
	if t[0] == '{' {
		var m map[string]rawRef
		if json.Unmarshal(line, &m) != nil {
			return msg, false
		}
		msg.object = true
		if id, ok := request(m); ok {
			msg.ids = append(msg.ids, id)
		}
		msg.method = m["method"]
		if p := bytes.TrimSpace(m["params"]); len(p) > 0 && p[0] == '{' {
			_ = json.Unmarshal(p, &msg.params)
		}
		var name string
		msg.initialize = len(msg.method) < 32 && json.Unmarshal(msg.method, &name) == nil && name == "initialize"
		msg.metaVersion = metaVersion(msg.params["_meta"])
		return msg, true
	}
	var items []rawRef
	if json.Unmarshal(line, &items) != nil {
		return msg, false
	}
	for _, it := range items {
		var m map[string]rawRef
		if json.Unmarshal(it, &m) == nil {
			if id, ok := request(m); ok {
				msg.ids = append(msg.ids, id)
			}
		}
	}
	return msg, true
}

// metaVersion is the protocol version a stateless (2026-07-28) request names
// in params._meta: the greatest version-shaped string under a key that is
// "protocolVersion" or ends in "/protocolVersion". The key is inferred from the
// research summary (each request carries its version in _meta); host row HB1
// confirms it.
func metaVersion(raw rawRef) string {
	var meta map[string]rawRef
	if len(raw) == 0 || json.Unmarshal(raw, &meta) != nil {
		return ""
	}
	best := ""
	for k, v := range meta {
		if k != "protocolVersion" && !strings.HasSuffix(k, "/protocolVersion") {
			continue
		}
		var s string
		if len(v) < 32 && json.Unmarshal(v, &s) == nil && versionRE.MatchString(s) && s > best {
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

// headerField reads raw, a JSON value from the line, as a header value.
// present is false when raw is absent; ok is false when it is present but not
// a string that can be a header.
func headerField(raw rawRef) (s string, present, ok bool) {
	if len(raw) == 0 {
		return "", false, true
	}
	// Six bytes per escaped character is the longest spelling of 256 bytes.
	if len(raw) > 6*maxHeaderValue+2 || json.Unmarshal(raw, &s) != nil || !headerValue(s) {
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
	method, present, ok := headerField(m.method)
	if !present || !ok {
		return "", "", ok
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
	name, _, ok = headerField(m.params[key])
	if !ok {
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

// pinnedClient is true for a client whose transport is the pinned kind: an
// *http.Transport with no proxy and its own DialContext, and no TLS dialer
// that would bypass it. A nil Transport (http.DefaultTransport, which reads
// HTTPS_PROXY and dials anything) is refused.
func pinnedClient(c *http.Client) bool {
	if c == nil {
		return false
	}
	tr, ok := c.Transport.(*http.Transport)
	return ok && tr != nil && tr.Proxy == nil && tr.DialContext != nil && tr.DialTLSContext == nil && tr.DialTLS == nil //nolint:staticcheck // DialTLS is checked so it cannot bypass DialContext
}

// noRedirect is the client to send with: u.Client's transport, no cookies, no
// overall timeout (it would cut an event stream), and no redirect followed.
func noRedirect(c *http.Client) *http.Client {
	cc := *c
	cc.Jar = nil
	cc.Timeout = 0
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cc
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

// growTo makes room for n more bytes in b. It doubles, and jumps straight to
// the largest size a reply line can need once doubling would pass it, so a
// 4 MiB line costs about two copies of itself.
func growTo(b []byte, n int) []byte {
	if cap(b)-len(b) >= n {
		return b
	}
	const limit = maxFieldLine + readChunk + 1
	c := 2 * cap(b)
	if c < 4096 {
		c = 4096
	}
	if c >= maxEvent {
		c = limit
	}
	if c < len(b)+n {
		c = len(b) + n
	}
	nb := make([]byte, len(b), c)
	copy(nb, b)
	return nb
}

// compactor removes the whitespace between JSON tokens, one piece at a time,
// so a reply is compacted as it is read and never held twice. It writes only
// what it has read, so it may compact a buffer onto itself (dst = src[:0]).
// Whitespace that separates two parts of a number or a literal ("1 2", "tr
// ue") marks the input invalid; with that rule, the input is valid JSON
// exactly when the output is (checked with json.Valid afterwards).
type compactor struct {
	inString, escaped bool
	prevScalar, sawWS bool
	invalid           bool
}

func scalarByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '.' || c == '-' || c == '+'
}

func (c *compactor) compact(dst, src []byte) []byte {
	dst = growTo(dst, len(src))
	for _, b := range src {
		if c.inString {
			dst = append(dst, b)
			switch {
			case c.escaped:
				c.escaped = false
			case b == '\\':
				c.escaped = true
			case b == '"':
				c.inString = false
			}
			continue
		}
		switch b {
		case ' ', '\t', '\n', '\r':
			c.sawWS = true
			continue
		}
		if c.sawWS && c.prevScalar && scalarByte(b) {
			c.invalid = true
		}
		c.sawWS = false
		dst = append(dst, b)
		c.inString = b == '"'
		c.prevScalar = scalarByte(b)
	}
	return dst
}

// done reports whether the compacted output is one JSON object or array.
func (c *compactor) done(out []byte) bool {
	return !c.invalid && !c.inString && len(out) > 0 && (out[0] == '{' || out[0] == '[') && json.Valid(out)
}

// reflects reports that line, valid JSON, holds the token: raw, or in any JSON
// spelling inside a string. A line with no backslash has no other spelling;
// otherwise each string that holds an escape is decoded into one scratch
// buffer and searched.
func reflects(line, token []byte) bool {
	if len(token) == 0 {
		return false
	}
	if bytes.Contains(line, token) {
		return true
	}
	if bytes.IndexByte(line, '\\') < 0 {
		return false
	}
	var scratch []byte
	for i := 0; i < len(line); i++ {
		if line[i] != '"' {
			continue
		}
		j, esc := i+1, false
		for j < len(line) && line[j] != '"' {
			if line[j] == '\\' {
				esc = true
				j++
			}
			j++
		}
		if esc {
			// The decoded form is never longer than the escaped one.
			if n := j - i; cap(scratch) < n {
				scratch = make([]byte, 0, n)
			}
			scratch = unescape(scratch[:0], line[i+1:min(j, len(line))])
			if bytes.Contains(scratch, token) {
				return true
			}
		}
		i = j
	}
	return false
}

// unescape appends the decoded form of s, the inside of a valid JSON string,
// to dst, as encoding/json decodes it (a lone surrogate is U+FFFD).
func unescape(dst, s []byte) []byte {
	hex4 := func(h []byte) rune {
		if len(h) < 4 {
			return unicode.ReplacementChar
		}
		v, err := strconv.ParseUint(string(h[:4]), 16, 32)
		if err != nil {
			return unicode.ReplacementChar
		}
		return rune(v)
	}
	for k := 0; k < len(s); k++ {
		if s[k] != '\\' || k+1 >= len(s) {
			dst = append(dst, s[k])
			continue
		}
		k++
		switch s[k] {
		case 'b':
			dst = append(dst, '\b')
		case 'f':
			dst = append(dst, '\f')
		case 'n':
			dst = append(dst, '\n')
		case 'r':
			dst = append(dst, '\r')
		case 't':
			dst = append(dst, '\t')
		case 'u':
			r := hex4(s[k+1:])
			k += 4
			if utf16.IsSurrogate(r) {
				r2 := unicode.ReplacementChar
				if k+6 < len(s) && s[k+1] == '\\' && s[k+2] == 'u' {
					r2 = hex4(s[k+3:])
				}
				if d := utf16.DecodeRune(r, r2); d != unicode.ReplacementChar {
					r = d
					k += 6
				} else {
					r = unicode.ReplacementChar
				}
			}
			dst = utf8.AppendRune(dst, r)
		default:
			dst = append(dst, s[k])
		}
	}
	return dst
}

// exchange is one forwarded line on its way back.
type exchange struct {
	u       Upstream
	host    string
	st      *State
	emit    func([]byte) error
	ids     []reqID // every request of the line
	pending []reqID // those not answered yet
	initKey string  // the id key of an initialize request, if any
	session string  // a usable Mcp-Session-Id from an initialize reply
	broken  bool    // emit failed: the box side is gone
}

// fail answers every request still pending with text. It returns outcome.
func (x *exchange) fail(outcome, text string) string {
	for _, id := range x.pending {
		if x.broken {
			break
		}
		if x.emit(errorLine(id.raw, text)) != nil {
			x.broken = true
		}
	}
	x.pending = nil
	return outcome
}

func (x *exchange) sent(key string) bool {
	for _, id := range x.ids {
		if id.key == key {
			return true
		}
	}
	return false
}

// look reads a reply line, valid JSON. keys are the requests it answers. ok is
// false when it holds a response to an id this exchange did not send.
// answersInit is true when it carries the initialize result; version is that
// result's protocolVersion when it has the right form.
func (x *exchange) look(line []byte) (keys []string, version string, answersInit, ok bool) {
	var objs []map[string]rawRef
	if line[0] == '[' {
		if json.Unmarshal(line, &objs) != nil {
			return nil, "", false, false
		}
	} else {
		var m map[string]rawRef
		if json.Unmarshal(line, &m) != nil {
			return nil, "", false, false
		}
		objs = append(objs, m)
	}
	for _, m := range objs {
		if _, isRequest := m["method"]; isRequest {
			continue // a server request or notification
		}
		k := idKey(m["id"])
		if k == "" || !x.sent(k) {
			return nil, "", false, false
		}
		result, hasResult := m["result"]
		_, hasError := m["error"]
		if !hasResult && !hasError {
			continue
		}
		keys = append(keys, k)
		if hasResult && x.initKey != "" && k == x.initKey {
			answersInit = true
			var r struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if json.Unmarshal(result, &r) == nil && versionRE.MatchString(r.ProtocolVersion) {
				version = r.ProtocolVersion
			}
		}
	}
	return keys, version, answersInit, true
}

// deliver sends one reply line, valid JSON, to the box. A line that answers an
// id the box did not send is never emitted: strict (a JSON reply) fails the
// exchange, otherwise (one event of a stream) it is skipped. done is true when
// the exchange must stop reading, and outcome then says why.
func (x *exchange) deliver(line []byte, strict bool) (done bool, outcome string) {
	if reflects(line, x.u.Token) {
		return true, x.fail(OutcomeReflected, textReflected(x.host))
	}
	keys, version, answersInit, ok := x.look(line)
	if !ok {
		if strict {
			return true, x.fail(OutcomeUpstreamStatus, textUnreadable(x.host))
		}
		return false, ""
	}
	// The stream's state is set before the agent can see the answer and send
	// its next message, which must carry it.
	if answersInit {
		if version != "" {
			x.st.setVersion(version)
		}
		if x.session != "" {
			x.st.setSession(x.session)
		}
	}
	if x.emit(line) != nil {
		x.broken = true
		return true, OutcomeCancelled
	}
	had := len(x.pending) > 0
	for _, k := range keys {
		for i, p := range x.pending {
			if p.key == k {
				x.pending = append(x.pending[:i:i], x.pending[i+1:]...)
				break
			}
		}
	}
	if had && len(x.pending) == 0 {
		return true, OutcomeOK
	}
	return false, ""
}

// Exchange forwards one line from the box to the upstream as a Streamable HTTP
// POST with the Bearer token, and calls emit once per reply line as it arrives
// (an event stream is passed on event by event, never buffered whole). emit
// must not keep the slice after it returns: its buffer is reused. A failure
// the agent should hear of is emitted as a JSON-RPC error for each request in
// the line; the upstream's own error body is never passed on, and neither is
// an answer to an id the box did not send. When ctx ends, the exchange stops
// with OutcomeCancelled and emits nothing more. Nothing Exchange emits,
// returns or logs holds the token, a header or the URL beyond its host.
func Exchange(ctx context.Context, u Upstream, st *State, line []byte, emit func([]byte) error) Result {
	var res Result
	host, ok := hostmatch.Normalize(u.Host)
	if !ok {
		host = "the server"
	}
	msg, ok := inspect(line)
	x := &exchange{u: u, host: host, st: st, emit: emit, ids: msg.ids, pending: msg.ids}
	if len(line) > maxLine {
		res.Outcome = x.fail(OutcomeBadLine, textLineTooLarge)
		return res
	}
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
			res.Outcome = x.fail(OutcomeBadLine, textBadName(host))
			return res
		}
	}
	if !pinnedClient(u.Client) || len(u.Token) == 0 || !entryURL(u.URL, u.Host) {
		res.Outcome = x.fail(OutcomeUpstreamStatus, textCannotSend(host))
		return res
	}
	if msg.initialize && len(msg.ids) == 1 {
		x.initKey = msg.ids[0].key
	}

	tctx, cancelT := context.WithTimeout(ctx, exchangeTimeout)
	defer cancelT()
	rctx, cancelR := context.WithCancelCause(tctx)
	defer cancelR(nil)
	// stopped classifies an error seen after ctx, the 15 minutes or the idle
	// timer ended the request. ok is false when none of them did.
	stopped := func(answering bool) (outcome string, ok bool) {
		switch {
		case ctx.Err() != nil:
			x.pending = nil
			return OutcomeCancelled, true
		case errors.Is(context.Cause(rctx), errIdle):
			return x.fail(OutcomeTimeout, textSilent(host)), true
		case tctx.Err() != nil && answering:
			return x.fail(OutcomeTimeout, textNotFinished(host)), true
		case tctx.Err() != nil:
			return x.fail(OutcomeTimeout, textNoAnswer(host)), true
		}
		return "", false
	}

	up := new(atomic.Int64)
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, u.URL, countReader{bytes.NewReader(line), up})
	if err != nil {
		res.Outcome = x.fail(OutcomeUpstreamStatus, textCannotSend(host))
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

	resp, err := noRedirect(u.Client).Do(req)
	res.BytesUp = up.Load()
	if err != nil {
		if out, ok := stopped(false); ok {
			res.Outcome = out
		} else if errors.Is(err, egress.ErrPrivateAddress) {
			res.Outcome = x.fail(OutcomePrivateAddress, textPrivate(host))
		} else {
			res.Outcome = x.fail(OutcomeUpstreamStatus, textConnect(host))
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
		x.session = sessionHeader(resp.Header, host)
	}
	idle := time.AfterFunc(sseIdle, func() { cancelR(errIdle) })
	defer idle.Stop()
	body := &replyReader{lr: io.LimitedReader{R: resp.Body, N: maxReply + 1}, idle: idle}
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch strings.ToLower(mediaType) {
	case "application/json":
		res.Outcome = x.readJSON(body, resp.ContentLength, stopped)
	case "text/event-stream":
		res.Outcome = x.readSSE(body, stopped)
	default:
		res.Outcome = x.fail(OutcomeUpstreamStatus, textUnreadable(host))
	}
	res.BytesDown = body.n
	return res
}

// sessionHeader is the session id an initialize reply names, when it is a
// value CuliBox will send back as a header. Anything else is logged (host
// only) and not kept. The caller keeps it only once the initialize answer has
// passed every check.
func sessionHeader(h http.Header, host string) string {
	vals := h.Values("Mcp-Session-Id")
	if len(vals) == 0 {
		return ""
	}
	if len(vals) != 1 || !headerValue(vals[0]) {
		log.Printf("mcp: %s sent a session id that is not 1 to 256 visible ASCII characters; not kept", host)
		return ""
	}
	return vals[0]
}

// readEnd is the outcome when a reply body stops with err: ctx, the limits,
// a cut, or (err == io.EOF) its end.
func (x *exchange) readEnd(err error, stopped func(bool) (string, bool)) string {
	if out, ok := stopped(true); ok {
		return out
	}
	switch {
	case errors.Is(err, errTooLarge):
		return x.fail(OutcomeTooLarge, textReplyTooLarge(x.host))
	case err != io.EOF:
		return x.fail(OutcomeUpstreamStatus, textCutOff(x.host))
	case len(x.pending) > 0:
		return x.fail(OutcomeUpstreamStatus, textEndedNoAnswer(x.host))
	}
	return OutcomeOK
}

// readJSON reads an application/json reply, compacting it as it arrives, and
// emits it as one line. The compacted line is at most maxEvent; the body, with
// its whitespace, at most maxReply.
func (x *exchange) readJSON(body io.Reader, size int64, stopped func(bool) (string, bool)) string {
	var c compactor
	var out []byte
	if size > 0 && size <= maxEvent {
		out = make([]byte, 0, size)
	}
	buf := make([]byte, readChunk)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			out = c.compact(out, buf[:n])
			if len(out) > maxEvent {
				return x.fail(OutcomeTooLarge, textMessageTooLarge(x.host))
			}
		}
		if err == nil {
			continue
		}
		if err != io.EOF {
			return x.readEnd(err, stopped)
		}
		break
	}
	if len(out) == 0 && !c.invalid {
		// An empty answer is fine for a notification, not for a request.
		return x.readEnd(io.EOF, stopped)
	}
	if !c.done(out) {
		return x.fail(OutcomeUpstreamStatus, textUnreadable(x.host))
	}
	if done, outcome := x.deliver(out, true); done && outcome != OutcomeOK {
		return outcome
	}
	// The one reply did not answer every request of the line.
	return x.readEnd(io.EOF, stopped)
}

// sse field kinds.
const (
	fieldOther = iota
	fieldData
	fieldEvent
)

// sseParser reads an event stream byte by byte, so no line is held twice: the
// value of a data line goes straight into the event's data, which is reused
// from one event to the next.
type sseParser struct {
	skipLF    bool // the last line ended with CR; a LF right after belongs to it
	lineLen   int
	name      [8]byte
	nameLen   int
	nameOver  bool
	inValue   bool // past the colon
	stripSP   bool // the next value byte, if a space, is dropped
	field     int
	data      []byte
	event     [16]byte
	eventLen  int
	eventOver bool
}

func (p *sseParser) fieldKind() int {
	if p.nameOver {
		return fieldOther
	}
	switch string(p.name[:p.nameLen]) {
	case "data":
		return fieldData
	case "event":
		return fieldEvent
	}
	return fieldOther
}

// readSSE reads a text/event-stream reply and emits each message event as one
// line as soon as its blank line arrives. Comments, id, retry, events of
// another type and events whose data is empty or only whitespace (a priming
// event that carries only an id) are skipped. It stops once every request of
// the line is answered, so a server that keeps the stream open does not hold
// it. A stream that answers no request (a notification answered with a stream
// the server keeps open) ends at the idle or overall limit with nothing
// emitted, holding its slot until then.
func (x *exchange) readSSE(body io.Reader, stopped func(bool) (string, bool)) string {
	br := bufio.NewReaderSize(body, readChunk)
	if b, err := br.Peek(3); err == nil && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		br.Discard(3)
	}
	var p sseParser
	for {
		if br.Buffered() == 0 {
			if _, err := br.Peek(1); err != nil {
				return x.readEnd(err, stopped)
			}
		}
		chunk, _ := br.Peek(br.Buffered())
		n, done, outcome := x.feed(&p, chunk)
		br.Discard(n)
		if done {
			return outcome
		}
	}
}

// feed runs chunk through the parser. It returns how much it used and, when
// the exchange is over, its outcome.
func (x *exchange) feed(p *sseParser, chunk []byte) (used int, done bool, outcome string) {
	for i, b := range chunk {
		if p.skipLF {
			p.skipLF = false
			if b == '\n' {
				continue
			}
		}
		if b == '\r' || b == '\n' {
			p.skipLF = b == '\r'
			if done, outcome = x.endLine(p); done {
				return i + 1, true, outcome
			}
			continue
		}
		p.lineLen++
		if p.lineLen > maxFieldLine {
			return i + 1, true, x.fail(OutcomeTooLarge, textMessageTooLarge(x.host))
		}
		if !p.inValue {
			if b == ':' {
				p.inValue, p.stripSP = true, true
				p.field = p.fieldKind()
				if p.field == fieldEvent {
					p.eventLen, p.eventOver = 0, false
				}
				continue
			}
			if p.nameLen < len(p.name) {
				p.name[p.nameLen] = b
				p.nameLen++
			} else {
				p.nameOver = true
			}
			continue
		}
		if p.stripSP {
			p.stripSP = false
			if b == ' ' {
				continue
			}
		}
		switch p.field {
		case fieldData:
			if len(p.data)+1 > maxEvent {
				return i + 1, true, x.fail(OutcomeTooLarge, textMessageTooLarge(x.host))
			}
			if len(p.data) == cap(p.data) {
				p.data = growTo(p.data, 1)
			}
			p.data = append(p.data, b)
		case fieldEvent:
			if p.eventLen < len(p.event) {
				p.event[p.eventLen] = b
				p.eventLen++
			} else {
				p.eventOver = true
			}
		}
	}
	return len(chunk), false, ""
}

// endLine ends the current line: a blank one dispatches the event.
func (x *exchange) endLine(p *sseParser) (done bool, outcome string) {
	if p.lineLen == 0 {
		return x.dispatch(p)
	}
	if !p.inValue {
		// A line with no colon is a field name with an empty value.
		p.field = p.fieldKind()
		if p.field == fieldEvent {
			p.eventLen, p.eventOver = 0, false
		}
	}
	if p.field == fieldData {
		if len(p.data)+1 > maxEvent+1 {
			return true, x.fail(OutcomeTooLarge, textMessageTooLarge(x.host))
		}
		p.data = append(growTo(p.data, 1), '\n')
	}
	p.lineLen, p.nameLen, p.nameOver, p.inValue, p.stripSP, p.field = 0, 0, false, false, false, fieldOther
	return false, ""
}

// dispatch hands one complete event on, compacted onto its own buffer.
func (x *exchange) dispatch(p *sseParser) (done bool, outcome string) {
	data := p.data
	event := string(p.event[:p.eventLen])
	other := p.eventOver || (event != "" && event != "message")
	p.data, p.eventLen, p.eventOver = p.data[:0], 0, false
	if len(data) == 0 || other {
		return false, ""
	}
	var c compactor
	line := c.compact(data[:0], data[:len(data)-1])
	if len(line) == 0 && !c.invalid {
		return false, "" // only whitespace: a priming event
	}
	if !c.done(line) {
		return true, x.fail(OutcomeUpstreamStatus, textUnreadable(x.host))
	}
	return x.deliver(line, false)
}

// EndSession tells the server the stream's session is over: a DELETE with the
// session headers, bounded by 5 s, best effort. It does nothing when no
// session is known, and forgets the session either way. Pass a ctx that is not
// the closing stream's: a cancelled one skips the DELETE.
func EndSession(ctx context.Context, u Upstream, st *State) {
	session, version := st.snapshot()
	if session == "" {
		return
	}
	st.clearSession(session)
	if !pinnedClient(u.Client) || len(u.Token) == 0 || !entryURL(u.URL, u.Host) {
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
	resp, err := noRedirect(u.Client).Do(req)
	if err != nil {
		return
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
}

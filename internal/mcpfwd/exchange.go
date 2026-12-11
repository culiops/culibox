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
// Duration is set by Stream: from the line read to the exchange's end. Sent
// is true once the request (with the token) was handed to the transport: the
// exchange may have reached the server, so its row is always kept.
type Result struct {
	BytesUp, BytesDown int64
	Outcome            string
	Status             int
	Duration           time.Duration
	Sent               bool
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

// errorMessage is the JSON string of an error's message.
func errorMessage(text string) []byte {
	msg, _ := json.Marshal("CuliBox: " + text)
	return msg
}

// rawMessage is the JSON string of a message used as it is: an existing text
// that already names CuliBox (storeLockedMsg).
func rawMessage(text string) []byte {
	msg, _ := json.Marshal(text)
	return msg
}

// appendErrorLine appends to dst the JSON-RPC error CuliBox answers request id
// with; msg is from errorMessage. A caller echoes only an id that is one valid
// JSON value.
func appendErrorLine(dst, id, msg []byte) []byte {
	dst = append(dst, `{"jsonrpc":"2.0","id":`...)
	dst = append(dst, id...)
	dst = append(dst, `,"error":{"code":-32000,"message":`...)
	dst = append(dst, msg...)
	return append(dst, `}}`...)
}

// The walkers below read valid JSON (checked with json.Valid or compacted and
// checked first) without decoding it: they hand out sub-slices, so memory never
// grows with the number of members or elements. Keys are compared exactly, as
// an MCP peer reads them (encoding/json would match a struct field
// case-insensitively, so "Method" would pass for "method").

func skipWS(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// skipString returns the index after the string that starts at b[i] == '"'.
func skipString(b []byte, i int) int {
	for i++; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(b)
}

// skipValue returns the index after the value that starts at b[i].
func skipValue(b []byte, i int) int {
	if i >= len(b) {
		return i
	}
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for i < len(b) {
			switch b[i] {
			case '"':
				i = skipString(b, i)
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
			i++
		}
		return len(b)
	}
	for i < len(b) {
		switch b[i] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return i
		}
		i++
	}
	return i
}

// walker holds the scratch buffer an escaped key is decoded into.
type walker struct{ scratch []byte }

// members calls fn with each member of the object obj: its key, decoded (valid
// only during the call), and its raw value. It stops when fn returns false.
// Nothing happens when obj is not an object.
func (w *walker) members(obj []byte, fn func(key, val []byte) bool) {
	i := skipWS(obj, 0)
	if i >= len(obj) || obj[i] != '{' {
		return
	}
	i = skipWS(obj, i+1)
	for i < len(obj) && obj[i] == '"' {
		ks := i
		i = skipString(obj, i)
		key := obj[ks+1 : max(ks+1, i-1)]
		if bytes.IndexByte(key, '\\') >= 0 {
			if cap(w.scratch) < len(key) {
				w.scratch = make([]byte, 0, len(key))
			}
			w.scratch = unescape(w.scratch[:0], key)
			key = w.scratch
		}
		// The walkers read only validated JSON; these bounds keep a truncated
		// or malformed input from slicing past its end all the same.
		if i = skipWS(obj, i); i >= len(obj) || obj[i] != ':' {
			return
		}
		if i = skipWS(obj, i+1); i >= len(obj) {
			return
		}
		vs := i
		i = skipValue(obj, i)
		if !fn(key, obj[vs:i]) {
			return
		}
		if i = skipWS(obj, i); i < len(obj) && obj[i] == ',' {
			i = skipWS(obj, i+1)
		}
	}
}

// elements calls fn with each element of the array arr, raw. It stops when fn
// returns false.
func elements(arr []byte, fn func(val []byte) bool) {
	i := skipWS(arr, 0)
	if i >= len(arr) || arr[i] != '[' {
		return
	}
	i = skipWS(arr, i+1)
	for i < len(arr) && arr[i] != ']' {
		vs := i
		if i = skipValue(arr, i); i == vs {
			return // no value here: malformed input
		}
		if !fn(arr[vs:i]) {
			return
		}
		if i = skipWS(arr, i); i < len(arr) && arr[i] == ',' {
			i = skipWS(arr, i+1)
		}
	}
}

// reqID is one request of the box line: its id as the box wrote it, echoed in
// an error.
type reqID struct {
	raw []byte
}

// newReqID reads a JSON-RPC request id: a string or a number. scratch holds
// the canonical bytes it checks with, reused from call to call.
func newReqID(raw []byte, scratch *[]byte) (reqID, bool) {
	if !json.Valid(raw) {
		return reqID{}, false
	}
	k, ok := canonID(*scratch, raw)
	*scratch = k
	if !ok {
		return reqID{}, false
	}
	return reqID{raw: raw}, true
}

// canonID appends to dst[:0] the canonical bytes of a JSON-RPC id, equal for
// every spelling of the same value: 's' and the decoded string, or 'n' and the
// number in its shortest form. ok is false for anything but a string or a
// number. Both the box's ids and the reply's go through it.
func canonID(dst, raw []byte) ([]byte, bool) {
	dst = dst[:0]
	if len(raw) == 0 {
		return dst, false
	}
	switch c := raw[0]; {
	case c == '"':
		if len(raw) < 2 || raw[len(raw)-1] != '"' {
			return dst, false
		}
		dst = append(dst, 's')
		return unescape(dst, raw[1:len(raw)-1]), true
	case c == '-' || (c >= '0' && c <= '9'):
		f, err := strconv.ParseFloat(string(raw), 64)
		if err != nil {
			return dst, false
		}
		dst = append(dst, 'n')
		return strconv.AppendFloat(dst, f, 'g', -1, 64), true
	}
	return dst, false
}

// message is the part of a box line Exchange reads.
type message struct {
	ids         []reqID // the requests in the line
	object      bool    // one object, not a batch
	method      []byte  // object only, raw
	name, uri   []byte  // params.name and params.uri, raw
	initialize  bool
	metaVersion string
}

// inspect reads a box line. ok is false when the line is not a JSON object or
// array; ids is filled whenever the line is JSON, so a refusal can answer each
// request in it.
func inspect(line []byte) (msg message, ok bool) {
	t := bytes.TrimLeft(line, " \t\r\n")
	if len(t) == 0 || (t[0] != '{' && t[0] != '[') || !json.Valid(line) {
		return msg, false
	}
	var w walker
	var key []byte
	// request reads one object: its id when it is a request, its method and
	// its params.
	request := func(obj []byte) (method, params []byte) {
		var id []byte
		hasMethod := false
		w.members(obj, func(k, v []byte) bool {
			switch string(k) {
			case "id":
				id = v
			case "method":
				method, hasMethod = v, true
			case "params":
				params = v
			}
			return true
		})
		if hasMethod {
			if r, ok := newReqID(id, &key); ok {
				msg.ids = append(msg.ids, r)
			}
		}
		return method, params
	}
	if t[0] == '[' {
		// Sized once from a count, so a large batch is not copied as it grows.
		n := 0
		elements(line, func([]byte) bool {
			n++
			return true
		})
		msg.ids = make([]reqID, 0, n)
		elements(line, func(e []byte) bool {
			request(e)
			return true
		})
		return msg, true
	}
	msg.object = true
	method, params := request(line)
	msg.method = method
	var meta []byte
	w.members(params, func(k, v []byte) bool {
		switch string(k) {
		case "name":
			msg.name = v
		case "uri":
			msg.uri = v
		case "_meta":
			meta = v
		}
		return true
	})
	var name string
	msg.initialize = len(method) < 64 && json.Unmarshal(method, &name) == nil && name == "initialize"
	msg.metaVersion = metaVersion(&w, meta)
	return msg, true
}

// metaVersion is the protocol version a stateless (2026-07-28) request names
// in params._meta: the greatest version-shaped string under a key that is
// "protocolVersion" or ends in "/protocolVersion". The key is inferred from the
// research summary (each request carries its version in _meta); host row HB1
// confirms it.
func metaVersion(w *walker, meta []byte) string {
	best := ""
	w.members(meta, func(k, v []byte) bool {
		if string(k) != "protocolVersion" && !bytes.HasSuffix(k, []byte("/protocolVersion")) {
			return true
		}
		var s string
		if len(v) < 32 && json.Unmarshal(v, &s) == nil && versionRE.MatchString(s) && s > best {
			best = s
		}
		return true
	})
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
func headerField(raw []byte) (s string, present, ok bool) {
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
	raw := m.name
	if key == "uri" {
		raw = m.uri
	}
	name, _, ok = headerField(raw)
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
	u         Upstream
	host      string
	st        *State
	emit      func([]byte) error
	ids       []reqID // every request of the line
	answered  []bool  // per id
	left      int     // ids not answered yet
	initIndex int     // the index of an initialize request, or -1
	session   string  // a usable Mcp-Session-Id from an initialize reply
	broken    bool    // emit failed: the box side is gone
	ctx       context.Context
	// index maps each id's canonical bytes to its first request, so a reply
	// is matched in time linear in its length, whatever the batch sizes.
	index map[string]int
	key   []byte // scratch for a reply id's canonical bytes
	// stamp[i] == gen marks request i as answered earlier in the line being
	// read.
	stamp []uint32
	gen   uint32
	w     walker
}

func newExchange(u Upstream, host string, st *State, emit func([]byte) error, ids []reqID) *exchange {
	x := &exchange{u: u, host: host, st: st, emit: emit, ids: ids, answered: make([]bool, len(ids)), left: len(ids),
		initIndex: -1, index: make(map[string]int, len(ids)), stamp: make([]uint32, len(ids))}
	for i, id := range ids {
		k, _ := canonID(x.key, id.raw)
		x.key = k
		if _, dup := x.index[string(k)]; !dup {
			x.index[string(k)] = i
		}
	}
	return x
}

// settle marks every request answered, so nothing more is said for them.
func (x *exchange) settle() {
	for i := range x.answered {
		x.answered[i] = true
	}
	x.left = 0
}

// fail answers every request still pending with text. It returns outcome.
// Once ctx ends (the stream is gone) it says nothing more.
func (x *exchange) fail(outcome, text string) string {
	msg := errorMessage(text)
	var buf []byte // one line at a time; emit does not keep it
	for i, id := range x.ids {
		if x.broken || (x.ctx != nil && x.ctx.Err() != nil) {
			break
		}
		// An id is echoed only when it is one valid JSON value.
		if x.answered[i] || !json.Valid(id.raw) {
			continue
		}
		buf = appendErrorLine(buf[:0], id.raw, msg)
		if x.emit(buf) != nil {
			x.broken = true
		}
	}
	x.settle()
	return outcome
}

// match is the index of the request whose id raw is (in any spelling), or -1.
func (x *exchange) match(raw []byte) int {
	k, ok := canonID(x.key, raw)
	x.key = k
	if !ok {
		return -1
	}
	if i, ok := x.index[string(k)]; ok {
		return i
	}
	return -1
}

// The kinds of reply object.
const (
	objMessage    = iota // a server request or notification: passed on
	objAnswer            // a response with a result or an error to a box request
	objOther             // a response to a box request with neither: passed on, answers nothing
	objForeign           // a response to an id the box did not send, or not an object
	objUnreadable        // not valid JSON-RPC: more than one id, or a method with a result or an error
)

// classify reads one reply object. idx is the box request it names (objAnswer,
// objOther); result is its result, for an answer that has one.
func (x *exchange) classify(obj []byte) (kind, idx int, result []byte) {
	if len(obj) == 0 || obj[0] != '{' {
		return objForeign, -1, nil
	}
	var hasMethod, hasResult, hasError bool
	ids := 0
	idx = -1
	x.w.members(obj, func(k, v []byte) bool {
		switch string(k) {
		case "method":
			hasMethod = true
		case "result":
			hasResult, result = true, v
		case "error":
			hasError = true
		case "id":
			// A peer keeps only the last of repeated ids, so two ids are refused.
			ids++
			idx = x.match(v)
		}
		return true
	})
	switch {
	case ids > 1, hasMethod && (hasResult || hasError):
		return objUnreadable, -1, nil
	case hasMethod:
		return objMessage, -1, nil
	case ids == 0 || idx < 0:
		return objForeign, -1, nil
	case hasResult || hasError:
		if !hasResult {
			result = nil
		}
		return objAnswer, idx, result
	}
	return objOther, idx, nil
}

// repeat reports that an answer to box request idx was already given, in an
// earlier line or earlier in this one (x.gen marks this one), and marks it.
func (x *exchange) repeat(idx int) bool {
	if x.answered[idx] || x.stamp[idx] == x.gen {
		return true
	}
	x.stamp[idx] = x.gen
	return false
}

// check reads a reply line, valid JSON, one object at a time: the line, or
// each element of a batch. bad is objForeign or objUnreadable when an object
// is (the walk stops there), else 0. repeats counts the answers to a request
// already answered. answersInit is true when it carries the initialize result;
// version is that result's protocolVersion when it has the right form.
func (x *exchange) check(line []byte) (bad, repeats int, answersInit bool, version string) {
	x.gen++
	visit := func(obj []byte) bool {
		kind, idx, result := x.classify(obj)
		switch kind {
		case objForeign, objUnreadable:
			bad = kind
			return false
		case objAnswer:
			if x.repeat(idx) {
				repeats++
				return true
			}
			if idx == x.initIndex && result != nil {
				answersInit = true
				version = ""
				x.w.members(result, func(k, v []byte) bool {
					if string(k) == "protocolVersion" {
						var s string
						version = ""
						if len(v) < 32 && json.Unmarshal(v, &s) == nil && versionRE.MatchString(s) {
							version = s
						}
					}
					return true
				})
			}
		}
		return true
	}
	if line[0] == '[' {
		elements(line, visit)
	} else {
		visit(line)
	}
	return bad, repeats, answersInit, version
}

// withoutRepeats is a batch line without the answers to requests already
// answered, keeping the first of each; nil when nothing is left. It is built
// only when a batch repeats an answer.
func (x *exchange) withoutRepeats(line []byte) []byte {
	x.gen++
	out := append(make([]byte, 0, len(line)), '[')
	n := 0
	elements(line, func(e []byte) bool {
		if kind, idx, _ := x.classify(e); kind == objAnswer && x.repeat(idx) {
			return true
		}
		if n > 0 {
			out = append(out, ',')
		}
		out = append(out, e...)
		n++
		return true
	})
	if n == 0 {
		return nil
	}
	return append(out, ']')
}

// mark records the requests a checked reply line answers.
func (x *exchange) mark(line []byte) {
	visit := func(obj []byte) bool {
		if kind, idx, _ := x.classify(obj); kind == objAnswer && !x.answered[idx] {
			x.answered[idx] = true
			x.left--
		}
		return true
	}
	if line[0] == '[' {
		elements(line, visit)
	} else {
		visit(line)
	}
}

// deliver sends one reply line, valid JSON, to the box.
//   - An object that is not valid JSON-RPC (two ids; a method with a result or
//     an error) fails the exchange.
//   - A line that answers an id the box did not send is never emitted: strict
//     (a JSON reply) fails the exchange, otherwise (one event of a stream) it
//     is skipped.
//   - A second answer to the same request is dropped: a line that is only that
//     is skipped, a batch is passed on without it.
//
// done is true when the exchange must stop reading, and outcome then says why.
func (x *exchange) deliver(line []byte, strict bool) (done bool, outcome string) {
	if reflects(line, x.u.Token) {
		return true, x.fail(OutcomeReflected, textReflected(x.host))
	}
	bad, repeats, answersInit, version := x.check(line)
	switch {
	case bad == objUnreadable, bad == objForeign && strict:
		return true, x.fail(OutcomeUpstreamStatus, textUnreadable(x.host))
	case bad == objForeign:
		return false, ""
	}
	if repeats > 0 {
		if line[0] != '[' {
			return false, ""
		}
		if line = x.withoutRepeats(line); line == nil {
			return false, ""
		}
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
	had := x.left > 0
	x.mark(line)
	if had && x.left == 0 {
		return true, OutcomeOK
	}
	return false, ""
}

// refuseLine answers each request in a box line with msg (errorMessage or
// rawMessage) and sends nothing
// upstream: a line over maxLine, or a line a live check or a cap refused
// (Stream). The line is validated first (json.Valid: linear, no allocation that
// grows with it). Only a valid line is walked, and each request in it (the
// object, or each element of a batch) gets the error as it is found, from one
// reused buffer, so the refusal holds no per-request state. An invalid line
// gets no line, as any unreadable box line. It stops when ctx ends or emit
// fails.
func refuseLine(ctx context.Context, line []byte, outcome string, msg []byte, emit func([]byte) error) Result {
	res := Result{Outcome: outcome}
	t := bytes.TrimLeft(line, " \t\r\n")
	if len(t) == 0 || (t[0] != '{' && t[0] != '[') || !json.Valid(line) {
		return res
	}
	var w walker
	var key, buf []byte
	answer := func(obj []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		var id []byte
		hasMethod := false
		w.members(obj, func(k, v []byte) bool {
			switch string(k) {
			case "id":
				id = v
			case "method":
				hasMethod = true
			}
			return true
		})
		if !hasMethod {
			return true
		}
		if _, ok := newReqID(id, &key); !ok {
			return true
		}
		buf = appendErrorLine(buf[:0], id, msg)
		return emit(buf) == nil
	}
	if t[0] == '[' {
		elements(line, answer)
	} else {
		answer(line)
	}
	return res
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
	return exchangeBy(ctx, time.Now().Add(exchangeTimeout), u, st, line, emit)
}

// exchangeBy is Exchange bounded by deadline instead of 15 minutes from now:
// Stream starts an exchange's 15 minutes when it reads the line, so a wait for
// a broker-wide place counts against them.
func exchangeBy(ctx context.Context, deadline time.Time, u Upstream, st *State, line []byte, emit func([]byte) error) Result {
	var res Result
	host, ok := hostmatch.Normalize(u.Host)
	if !ok {
		host = "the server"
	}
	if len(line) > maxLine {
		return refuseLine(ctx, line, OutcomeBadLine, errorMessage(textLineTooLarge), emit)
	}
	msg, ok := inspect(line)
	x := newExchange(u, host, st, emit, msg.ids)
	x.ctx = ctx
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
		x.initIndex = 0
	}

	tctx, cancelT := context.WithDeadline(ctx, deadline)
	defer cancelT()
	rctx, cancelR := context.WithCancelCause(tctx)
	defer cancelR(nil)
	// stopped classifies an error seen after ctx, the 15 minutes or the idle
	// timer ended the request. ok is false when none of them did.
	stopped := func(answering bool) (outcome string, ok bool) {
		switch {
		case ctx.Err() != nil:
			x.settle()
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

	res.Sent = true // from here the token may have left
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
	// net/http hands a reply back when it arrives in the instant the request's
	// context ends. After ctx ended or the 15 minutes ran out there is no
	// answer to read: a status, a refusal or a body read now would be
	// reported as the upstream's doing, and an event would reach a box that
	// has gone.
	if out, ok := stopped(false); ok {
		res.Outcome = out
		return res
	}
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
	case x.left > 0:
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
// the closing stream's: a cancelled one skips the DELETE. The Result has Sent
// set once the DELETE (which carries the token) was handed to the transport,
// with OutcomeSessionEnd and the status (0 when none came back); the caller
// records it like an exchange.
func EndSession(ctx context.Context, u Upstream, st *State) Result {
	res := Result{Outcome: OutcomeSessionEnd}
	session, version := st.snapshot()
	if session == "" {
		return res
	}
	st.clearSession(session)
	if !pinnedClient(u.Client) || len(u.Token) == 0 || !entryURL(u.URL, u.Host) {
		return res
	}
	ctx, cancel := context.WithTimeout(ctx, endSessionTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u.URL, nil)
	if err != nil {
		return res
	}
	req.Header.Set("Authorization", "Bearer "+string(u.Token))
	req.Header.Set("User-Agent", "CuliBox")
	req.Header.Set("Mcp-Session-Id", session)
	if version != "" {
		req.Header.Set("MCP-Protocol-Version", version)
	}
	res.Sent = true
	resp, err := noRedirect(u.Client).Do(req)
	if err != nil {
		return res
	}
	res.Status = resp.StatusCode
	n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	res.BytesDown = n
	resp.Body.Close()
	return res
}

package egress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/culiops/culibox/internal/hostmatch"
)

// ErrPrivateAddress is the answer for a name that resolves only to addresses a
// pinned dial may not use: local, private, link-local, CGNAT or tailnet,
// translator-embedded, or one of this host's own.
var ErrPrivateAddress = errors.New("resolves to a local or private address")

// ErrTooLarge is what ServeConnect reports when the tunnels moved more than the
// byte cap it was given.
var ErrTooLarge = errors.New("transfer is too large")

var errBadHost = errors.New("not a public host name")

const (
	// connectHeaderTimeout bounds how long a client of ServeConnect may take to
	// send its CONNECT request.
	connectHeaderTimeout = 10 * time.Second
	// connectMaxHeader caps the CONNECT request line and headers, as the main
	// proxy does (8 KiB).
	connectMaxHeader = 8 << 10
	// clientIdleConnTimeout is how long PinnedClient keeps an idle keep-alive
	// connection to the remote.
	clientIdleConnTimeout = 30 * time.Second
	// clientMaxHeaderBytes caps the response headers PinnedClient reads.
	clientMaxHeaderBytes = 64 << 10
)

// connectIdle is how long a tunnel of ServeConnect may carry no byte in either
// direction before it is closed. The fetch it serves is capped at 60 s by its
// caller, so two minutes is already generous for a quiet server (a pack being
// built) and still ends a stalled peer without waiting for the caller's ctx. A
// variable so a test can shorten it.
var connectIdle = 2 * time.Minute

// PinnedDialer resolves a name once, keeps only addresses a public dial may use
// and dials exactly those, so the name cannot be re-resolved to a private
// address between the check and the connection (DNS rebinding). A zero field
// takes its default: the system resolver asked for the rooted name,
// (&net.Dialer{}).DialContext, and the package HostAddrs.
type PinnedDialer struct {
	Resolve   func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial      func(ctx context.Context, a netip.AddrPort) (net.Conn, error)
	HostAddrs func() ([]netip.Addr, error)
}

func (d PinnedDialer) resolve(ctx context.Context, name string) ([]netip.Addr, error) {
	if d.Resolve != nil {
		return d.Resolve(ctx, name)
	}
	// Rooted, so resolv.conf search domains are never tried.
	return lookupNetIP(ctx, "ip", name+".")
}

func (d PinnedDialer) dial(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
	if d.Dial != nil {
		return d.Dial(ctx, a)
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", a.String())
}

func (d PinnedDialer) hostAddrs() ([]netip.Addr, error) {
	if d.HostAddrs != nil {
		return d.HostAddrs()
	}
	return HostAddrs()
}

// DialHost connects to host:port. The name must be a plain DNS name (an IP
// literal in any spelling is refused). It is resolved once; the answer is cut to
// public addresses that are not this host's own, and each is dialed in order,
// 10 s per dial. An answer with nothing left is ErrPrivateAddress and nothing is
// dialed. It returns the connection and the address it reached. If this host's
// own addresses cannot be listed, it fails: it never dials unfiltered.
func (d PinnedDialer) DialHost(ctx context.Context, host string, port int) (net.Conn, netip.Addr, error) {
	name, ok := hostmatch.Normalize(host)
	if !ok {
		return nil, netip.Addr{}, fmt.Errorf("%q: %w", host, errBadHost)
	}
	if port < 1 || port > 65535 {
		return nil, netip.Addr{}, fmt.Errorf("port %d is not valid", port)
	}
	rctx, rcancel := context.WithTimeout(ctx, resolveTimeout)
	addrs, err := d.resolve(rctx, name)
	rcancel()
	if err != nil {
		return nil, netip.Addr{}, fmt.Errorf("looking up %s: %w", name, err)
	}
	own, err := d.hostAddrs()
	if err != nil {
		return nil, netip.Addr{}, fmt.Errorf("listing this host's addresses: %w", err)
	}
	keep := WithoutAddrs(PublicAddrs(addrs, netip.Prefix{}), own)
	if len(keep) == 0 {
		return nil, netip.Addr{}, ErrPrivateAddress
	}
	var last error
	for _, a := range keep {
		if err := ctx.Err(); err != nil {
			return nil, netip.Addr{}, err
		}
		dctx, dcancel := context.WithTimeout(ctx, dialTimeout)
		c, err := d.dial(dctx, netip.AddrPortFrom(a, uint16(port)))
		dcancel()
		if err == nil {
			return c, a, nil
		}
		last = err
	}
	return nil, netip.Addr{}, fmt.Errorf("connecting to %s: %w", name, last)
}

// PinnedClient is an HTTP client that talks only to https://host (port 443)
// through d. Its transport is PinnedTransport, and the client never follows a
// redirect: the caller gets the 3xx response and treats it as "not found".
func PinnedClient(host string, d PinnedDialer, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: PinnedTransport(host, d),
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// PinnedTransport is the transport of PinnedClient, for a caller that builds
// its own client (one with no overall timeout, for a long event stream). It has
// no proxy (the environment is never read), refuses any dial that is not
// host:443 before resolving anything, and dials through d. An unusable host
// gives a transport whose every request fails. The caller sets CheckRedirect.
func PinnedTransport(host string, d PinnedDialer) *http.Transport {
	name, ok := hostmatch.Normalize(host)
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			h, p, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("address %q: %w", addr, errBadHost)
			}
			got, gok := hostmatch.Normalize(h)
			if !ok || !gok || got != name || p != "443" {
				return nil, fmt.Errorf("address %q is not %s:443: %w", addr, host, errBadHost)
			}
			c, _, err := d.DialHost(ctx, name, 443)
			return c, err
		},
		ForceAttemptHTTP2: true,
		IdleConnTimeout:   clientIdleConnTimeout,
		// A remote cannot make the client buffer more than this of headers.
		MaxResponseHeaderBytes: clientMaxHeaderBytes,
	}
}

// ServeConnect is an HTTP CONNECT proxy for one client process. It admits only
// "CONNECT host:port" (host compared as a normalised name) and answers 403 to
// anything else, including an address or another port. It dials through d,
// splices bytes, and counts both directions together: once more than maxBytes
// have moved, every tunnel is closed, the listener stops, and ServeConnect
// returns ErrTooLarge. A tunnel with no traffic for connectIdle is closed. It
// returns nil when ctx ends, and the error when ln stops accepting; either way
// ln and every tunnel are closed. The caller bounds ctx (the fetch passes its
// 60 s limit); ServeConnect has no overall deadline of its own.
func ServeConnect(ctx context.Context, ln net.Listener, host string, port int, d PinnedDialer, maxBytes int64) error {
	name, ok := hostmatch.Normalize(host)
	if !ok || port < 1 || port > 65535 {
		ln.Close()
		return fmt.Errorf("%q:%d: %w", host, port, errBadHost)
	}
	s := &connectServer{
		ln: ln, name: name, port: port, d: d, max: maxBytes,
		conns: map[net.Conn]struct{}{}, over: make(chan struct{}),
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.ctx = runCtx

	acceptErr := make(chan error, 1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				acceptErr <- err
				return
			}
			s.wg.Add(1)
			go func() { defer s.wg.Done(); s.handle(c) }()
		}
	}()

	var result error
	select {
	case <-ctx.Done():
	case <-s.over:
		result = ErrTooLarge
	case err := <-acceptErr:
		result = fmt.Errorf("accepting connections: %w", err)
	}
	cancel()
	ln.Close()
	s.closeAll()
	s.wg.Wait()
	return result
}

type connectServer struct {
	ln    net.Listener
	name  string
	port  int
	d     PinnedDialer
	max   int64
	ctx   context.Context
	total atomic.Int64
	once  sync.Once
	over  chan struct{}
	wg    sync.WaitGroup
	mu    sync.Mutex
	done  bool
	conns map[net.Conn]struct{}
}

// track registers c so closeAll can reach it; false when the server is already
// closing (c is then closed).
func (s *connectServer) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		c.Close()
		return false
	}
	s.conns[c] = struct{}{}
	return true
}

func (s *connectServer) untrack(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

func (s *connectServer) closeAll() {
	s.mu.Lock()
	s.done = true
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
}

func (s *connectServer) trip() { s.once.Do(func() { close(s.over) }) }

const (
	rawConnected = "HTTP/1.1 200 Connection Established\r\n\r\n"
	rawForbidden = "HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"
	rawBadGate   = "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"
	rawTooBig    = "HTTP/1.1 431 Request Header Fields Too Large\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"
)

func (s *connectServer) handle(c net.Conn) {
	if !s.track(c) {
		return
	}
	defer func() { s.untrack(c); c.Close() }()
	c.SetReadDeadline(time.Now().Add(connectHeaderTimeout))
	// Only the first connectMaxHeader bytes are ever read through br, so a
	// client cannot grow the request line or headers past it; whatever it sent
	// behind the headers inside that window stays in br and is forwarded.
	lr := &io.LimitedReader{R: c, N: connectMaxHeader}
	br := bufio.NewReaderSize(lr, 4<<10)
	req, err := http.ReadRequest(br)
	if err != nil {
		if lr.N <= 0 {
			io.WriteString(c, rawTooBig)
		}
		return
	}
	c.SetReadDeadline(time.Time{})
	if !s.admits(req) {
		io.WriteString(c, rawForbidden)
		return
	}
	up, _, err := s.d.DialHost(s.ctx, s.name, s.port)
	if err != nil {
		if errors.Is(err, ErrPrivateAddress) {
			io.WriteString(c, rawForbidden)
		} else {
			io.WriteString(c, rawBadGate)
		}
		return
	}
	defer func() { s.untrack(up); up.Close() }()
	if !s.track(up) {
		return
	}
	if _, err := io.WriteString(c, rawConnected); err != nil {
		return
	}
	// Bytes the client sent behind the CONNECT headers belong to the tunnel.
	if n := br.Buffered(); n > 0 {
		pre, _ := br.Peek(n)
		if !s.count(int64(len(pre))) {
			return
		}
		// A server that never reads must not hold this goroutine: the copy
		// loops set their own deadlines only after this point.
		up.SetWriteDeadline(time.Now().Add(connectIdle))
		if _, err := up.Write(pre); err != nil {
			return
		}
	}
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); s.copy(up, c, &last) }()
	go func() { defer wg.Done(); s.copy(c, up, &last) }()
	wg.Wait()
}

// admits is true only for CONNECT to the one allowed host and port.
func (s *connectServer) admits(r *http.Request) bool {
	if r.Method != http.MethodConnect {
		return false
	}
	h, p, err := net.SplitHostPort(r.RequestURI)
	if err != nil || p != strconv.Itoa(s.port) {
		return false
	}
	got, ok := hostmatch.Normalize(h)
	return ok && got == s.name
}

// count adds n bytes to the total and reports whether the cap still holds; it
// trips the server when it does not.
func (s *connectServer) count(n int64) bool {
	if s.total.Add(n) > s.max {
		s.trip()
		return false
	}
	return true
}

// copy moves bytes src to dst until EOF or error, counting each chunk before it
// is forwarded (a chunk that passes the cap is dropped), then ends both sides.
// last is the tunnel's activity time, shared by both directions: a direction
// keeps waiting while the other one moves, and when neither has for connectIdle
// both ends are closed.
func (s *connectServer) copy(dst, src net.Conn, last *atomic.Int64) {
	buf := make([]byte, 32<<10)
	clean := false
	for {
		src.SetReadDeadline(time.Now().Add(connectIdle))
		n, err := src.Read(buf)
		if n > 0 {
			last.Store(time.Now().UnixNano())
			if !s.count(int64(n)) {
				break
			}
			dst.SetWriteDeadline(time.Now().Add(connectIdle))
			if _, werr := dst.Write(buf[:n]); werr != nil {
				break
			}
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() && time.Since(time.Unix(0, last.Load())) < connectIdle {
				continue // the other direction moved
			}
			clean = errors.Is(err, io.EOF)
			break
		}
	}
	// A clean end of one direction is a half-close; a stall, a cut or a failed
	// write closes both so the other direction cannot wait on a dead tunnel.
	if tc, ok := dst.(*net.TCPConn); ok && clean {
		tc.CloseWrite()
		return
	}
	dst.Close()
	src.Close()
}

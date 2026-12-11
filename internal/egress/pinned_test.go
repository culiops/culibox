package egress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const pinnedHost = "example.com"

var pinPublic = netip.MustParseAddr("93.184.216.34")

// fakeNet is a resolver and dialer that touch no network: it counts calls and
// can map every dial to a local listener.
type fakeNet struct {
	addrs    []netip.Addr
	resolveN atomic.Int32
	dialN    atomic.Int32
	mu       sync.Mutex
	dialed   []netip.AddrPort
	failFor  map[netip.Addr]bool
	target   string // local listener address every successful dial reaches
}

func (f *fakeNet) dialer(host []netip.Addr) PinnedDialer {
	return PinnedDialer{
		Resolve: func(ctx context.Context, name string) ([]netip.Addr, error) {
			f.resolveN.Add(1)
			return f.addrs, nil
		},
		Dial: func(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
			f.dialN.Add(1)
			f.mu.Lock()
			f.dialed = append(f.dialed, a)
			f.mu.Unlock()
			if f.failFor[a.Addr()] {
				return nil, errors.New("refused by the fake")
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp", f.target)
		},
		HostAddrs: func() ([]netip.Addr, error) { return host, nil },
	}
}

func TestDialHostRefusesPrivate(t *testing.T) {
	hostOwn := netip.MustParseAddr("93.184.216.99")
	cases := []struct {
		name string
		addr string
	}{
		{"loopback v4", "127.0.0.1"},
		{"rfc1918 10/8", "10.1.2.3"},
		{"rfc1918 172.16/12", "172.16.0.1"},
		{"rfc1918 192.168/16", "192.168.1.1"},
		{"link-local metadata", "169.254.169.254"},
		{"cgnat tailnet", "100.64.0.100"},
		{"cgnat low edge", "100.64.0.1"},
		{"unspecified v4", "0.0.0.0"},
		{"this network", "0.1.2.3"},
		{"multicast v4", "224.0.0.1"},
		{"broadcast", "255.255.255.255"},
		{"reserved 240/4", "240.0.0.1"},
		{"test-net-1", "192.0.2.1"},
		{"loopback v6", "::1"},
		{"unspecified v6", "::"},
		{"link-local v6", "fe80::1"},
		{"link-local v6 with zone", "fe80::1%eth0"},
		{"unique local v6", "fc00::1"},
		{"site-local v6", "fec0::1"},
		{"multicast v6", "ff02::1"},
		{"v4-mapped private", "::ffff:10.0.0.1"},
		{"v4-mapped loopback", "::ffff:127.0.0.1"},
		{"v4-mapped metadata", "::ffff:169.254.169.254"},
		{"nat64 private", "64:ff9b::a00:1"},
		{"6to4", "2002:a00:1::1"},
		{"teredo", "2001::1"},
		{"documentation v6", "2001:db8::1"},
		{"ipv4-compatible", "::10.0.0.1"},
		{"host's own address", "93.184.216.99"},
		{"host's own address, mapped", "::ffff:93.184.216.99"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeNet{addrs: []netip.Addr{netip.MustParseAddr(c.addr)}}
			d := f.dialer([]netip.Addr{hostOwn})
			conn, _, err := d.DialHost(context.Background(), pinnedHost, 443)
			if conn != nil {
				conn.Close()
			}
			if !errors.Is(err, ErrPrivateAddress) {
				t.Fatalf("err = %v, want ErrPrivateAddress", err)
			}
			if n := f.dialN.Load(); n != 0 {
				t.Fatalf("Dial called %d times for a refused name", n)
			}
		})
	}
}

func TestDialHostEmptyAnswerRefused(t *testing.T) {
	f := &fakeNet{}
	d := f.dialer(nil)
	if _, _, err := d.DialHost(context.Background(), pinnedHost, 443); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("err = %v, want ErrPrivateAddress", err)
	}
	if f.dialN.Load() != 0 {
		t.Fatal("Dial called")
	}
}

func TestDialHostMixedAnswerDialsOnlyPublic(t *testing.T) {
	ln := listenTCP(t)
	f := &fakeNet{
		addrs:  []netip.Addr{netip.MustParseAddr("10.0.0.1"), pinPublic, netip.MustParseAddr("127.0.0.1")},
		target: ln.Addr().String(),
	}
	d := f.dialer(nil)
	conn, got, err := d.DialHost(context.Background(), pinnedHost, 443)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if got != pinPublic {
		t.Fatalf("dialed %v, want %v", got, pinPublic)
	}
	if len(f.dialed) != 1 || f.dialed[0] != netip.AddrPortFrom(pinPublic, 443) {
		t.Fatalf("dialed = %v, want only %v:443", f.dialed, pinPublic)
	}
}

func TestDialHostResolvesOnce(t *testing.T) {
	ln := listenTCP(t)
	second := netip.MustParseAddr("93.184.216.35")
	f := &fakeNet{
		addrs:   []netip.Addr{pinPublic, second},
		failFor: map[netip.Addr]bool{pinPublic: true},
		target:  ln.Addr().String(),
	}
	d := f.dialer(nil)
	conn, got, err := d.DialHost(context.Background(), pinnedHost, 443)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if got != second {
		t.Fatalf("connected to %v, want the second address %v", got, second)
	}
	if n := f.resolveN.Load(); n != 1 {
		t.Fatalf("Resolve called %d times, want 1", n)
	}
	if n := f.dialN.Load(); n != 2 {
		t.Fatalf("Dial called %d times, want 2", n)
	}
}

func TestDialHostAllDialsFail(t *testing.T) {
	f := &fakeNet{addrs: []netip.Addr{pinPublic}, failFor: map[netip.Addr]bool{pinPublic: true}}
	d := f.dialer(nil)
	_, _, err := d.DialHost(context.Background(), pinnedHost, 443)
	if err == nil || errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("err = %v, want a dial error that is not ErrPrivateAddress", err)
	}
}

func TestDialHostFailsClosedWhenHostAddrsFail(t *testing.T) {
	f := &fakeNet{addrs: []netip.Addr{pinPublic}}
	d := f.dialer(nil)
	d.HostAddrs = func() ([]netip.Addr, error) { return nil, errors.New("no interfaces") }
	if _, _, err := d.DialHost(context.Background(), pinnedHost, 443); err == nil {
		t.Fatal("expected an error")
	}
	if f.dialN.Load() != 0 {
		t.Fatal("Dial called although the host's own addresses are unknown")
	}
}

func TestDialHostRefusesIPLiteral(t *testing.T) {
	for _, h := range []string{"1.2.3.4", "[::1]", "::1", "0x7f.1", "127.1", "2130706433", "93.184.216.34.", "localhost", ""} {
		t.Run(h, func(t *testing.T) {
			f := &fakeNet{addrs: []netip.Addr{pinPublic}}
			d := f.dialer(nil)
			conn, _, err := d.DialHost(context.Background(), h, 443)
			if conn != nil {
				conn.Close()
			}
			if err == nil {
				t.Fatal("expected an error")
			}
			if f.resolveN.Load() != 0 || f.dialN.Load() != 0 {
				t.Fatalf("resolve=%d dial=%d for a refused name", f.resolveN.Load(), f.dialN.Load())
			}
		})
	}
}

func TestDialHostRefusesBadPort(t *testing.T) {
	for _, p := range []int{0, -1, 65536} {
		f := &fakeNet{addrs: []netip.Addr{pinPublic}}
		d := f.dialer(nil)
		if _, _, err := d.DialHost(context.Background(), pinnedHost, p); err == nil {
			t.Errorf("port %d accepted", p)
		}
		if f.dialN.Load() != 0 {
			t.Errorf("port %d: Dial called", p)
		}
	}
}

func TestDialHostResolvesRootedName(t *testing.T) {
	old := lookupNetIP
	t.Cleanup(func() { lookupNetIP = old })
	var asked string
	lookupNetIP = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		asked = host
		return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
	}
	d := PinnedDialer{
		Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
			t.Error("Dial called")
			return nil, errors.New("x")
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
	}
	if _, _, err := d.DialHost(context.Background(), "Example.COM", 443); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("err = %v", err)
	}
	if asked != "example.com." {
		t.Fatalf("resolver asked for %q, want the rooted lowercase name", asked)
	}
}

// pinnedServer starts a TLS server for example.com and a client pinned to it
// whose dial reaches that server.
func pinnedServer(t *testing.T, h http.Handler) (*http.Client, *fakeNet, *httptest.Server) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	f := &fakeNet{addrs: []netip.Addr{pinPublic}, target: srv.Listener.Addr().String()}
	c := PinnedClient(pinnedHost, f.dialer(nil), 5*time.Second)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr := c.Transport.(*http.Transport)
	tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	t.Cleanup(tr.CloseIdleConnections)
	return c, f, srv
}

func TestPinnedClientGets(t *testing.T) {
	c, f, _ := pinnedServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hello "+r.Host)
	}))
	resp, err := c.Get("https://example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if string(b) != "hello example.com" {
		t.Fatalf("body = %q", b)
	}
	if f.resolveN.Load() != 1 {
		t.Fatalf("resolve = %d", f.resolveN.Load())
	}
}

func TestPinnedClientNoRedirect(t *testing.T) {
	var second atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { second.Add(1) }))
	defer other.Close()
	c, _, _ := pinnedServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/elsewhere", http.StatusFound)
	}))
	resp, err := c.Get("https://example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want the 302 returned as is", resp.StatusCode)
	}
	if second.Load() != 0 {
		t.Fatal("the redirect target was contacted")
	}
}

func TestPinnedClientCapsResponseHeaders(t *testing.T) {
	c, _, _ := pinnedServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			w.Header().Set("X-Filler", strings.Repeat("a", 128<<10))
		}
		io.WriteString(w, "ok")
	}))
	resp, err := c.Get("https://example.com/small")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp, err = c.Get("https://example.com/big"); err == nil {
		resp.Body.Close()
		t.Fatal("a 128 KiB header block was accepted")
	}
}

func TestPinnedClientRefusesOtherHost(t *testing.T) {
	c, f, _ := pinnedServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a request reached the server")
	}))
	for _, u := range []string{
		"https://other.example.org/x",
		"https://example.com:8443/x",
		"http://example.com/x",
		"https://example.com.evil.test/x",
		"https://1.2.3.4/x",
	} {
		if resp, err := c.Get(u); err == nil {
			resp.Body.Close()
			t.Errorf("%s: expected an error", u)
		}
	}
	if f.resolveN.Load() != 0 || f.dialN.Load() != 0 {
		t.Fatalf("resolve=%d dial=%d: a refused host must fail before any lookup", f.resolveN.Load(), f.dialN.Load())
	}
}

func TestPinnedClientRefusesPrivateName(t *testing.T) {
	f := &fakeNet{addrs: []netip.Addr{netip.MustParseAddr("10.0.0.5")}}
	c := PinnedClient(pinnedHost, f.dialer(nil), 5*time.Second)
	_, err := c.Get("https://example.com/")
	if !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("err = %v, want ErrPrivateAddress", err)
	}
	if f.dialN.Load() != 0 {
		t.Fatal("Dial called")
	}
}

func TestPinnedClientIgnoresEnvProxy(t *testing.T) {
	var viaProxy atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { viaProxy.Add(1) }))
	defer proxy.Close()
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("https_proxy", proxy.URL)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("ALL_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	c, f, _ := pinnedServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	resp, err := c.Get("https://example.com/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if viaProxy.Load() != 0 {
		t.Fatal("the request went to the environment proxy")
	}
	if f.dialN.Load() == 0 {
		t.Fatal("the pinned dialer was not used")
	}
	if tr := c.Transport.(*http.Transport); tr.Proxy != nil {
		t.Fatal("Transport.Proxy is set")
	}
}

func listenTCP(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return ln
}

// connectProxy runs ServeConnect on a loopback listener.
func connectProxy(t *testing.T, d PinnedDialer, max int64) (addr string, done <-chan error, cancel func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancelCtx := context.WithCancel(context.Background())
	ch := make(chan error, 1)
	fin := make(chan struct{})
	go func() { ch <- ServeConnect(ctx, ln, pinnedHost, 443, d, max); close(fin) }()
	t.Cleanup(func() {
		cancelCtx()
		select {
		case <-fin:
		case <-time.After(5 * time.Second):
			t.Error("ServeConnect did not stop")
		}
	})
	return ln.Addr().String(), ch, cancelCtx
}

func statusLine(t *testing.T, c net.Conn) string {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 512)
	n, _ := c.Read(buf)
	line, _, _ := strings.Cut(string(buf[:n]), "\r\n")
	return line
}

func TestServeConnectOneHost(t *testing.T) {
	// the "upstream": an echo server
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	f := &fakeNet{addrs: []netip.Addr{pinPublic}, target: echo.Addr().String()}
	addr, _, _ := connectProxy(t, f.dialer(nil), 1<<20)

	// allowed host: spliced
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	if got := statusLine(t, c); !strings.HasPrefix(got, "HTTP/1.1 200") {
		t.Fatalf("status = %q", got)
	}
	io.WriteString(c, "ping")
	buf := make([]byte, 4)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo = %q, %v", buf, err)
	}

	before := f.dialN.Load()
	for _, req := range []string{
		"CONNECT other.example.org:443 HTTP/1.1\r\nHost: other.example.org:443\r\n\r\n",
		"CONNECT example.com:8443 HTTP/1.1\r\nHost: example.com:8443\r\n\r\n",
		"CONNECT example.com.evil.test:443 HTTP/1.1\r\nHost: example.com.evil.test:443\r\n\r\n",
		"CONNECT 93.184.216.34:443 HTTP/1.1\r\nHost: 93.184.216.34:443\r\n\r\n",
		"CONNECT 127.0.0.1:443 HTTP/1.1\r\nHost: 127.0.0.1:443\r\n\r\n",
		"GET http://example.com/ HTTP/1.1\r\nHost: example.com\r\n\r\n",
		"GET / HTTP/1.1\r\nHost: example.com\r\n\r\n",
		"POST http://example.com/ HTTP/1.1\r\nHost: example.com\r\nContent-Length: 0\r\n\r\n",
	} {
		c2, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(c2, req)
		if got := statusLine(t, c2); !strings.HasPrefix(got, "HTTP/1.1 403") {
			t.Errorf("%q: status = %q, want 403", strings.SplitN(req, "\r\n", 2)[0], got)
		}
		c2.Close()
	}
	if f.dialN.Load() != before {
		t.Fatal("a refused request caused a dial")
	}
}

func TestServeConnectPrivateNameRefused(t *testing.T) {
	f := &fakeNet{addrs: []netip.Addr{netip.MustParseAddr("169.254.169.254")}}
	addr, _, _ := connectProxy(t, f.dialer(nil), 1<<20)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	if got := statusLine(t, c); !strings.HasPrefix(got, "HTTP/1.1 403") {
		t.Fatalf("status = %q, want 403", got)
	}
	if f.dialN.Load() != 0 {
		t.Fatal("Dial called")
	}
}

func TestServeConnectByteCap(t *testing.T) {
	// the "upstream" streams until the proxy cuts it
	src, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	go func() {
		for {
			c, err := src.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				chunk := make([]byte, 8<<10)
				for {
					c.SetWriteDeadline(time.Now().Add(5 * time.Second))
					if _, err := c.Write(chunk); err != nil {
						return
					}
				}
			}()
		}
	}()
	f := &fakeNet{addrs: []netip.Addr{pinPublic}, target: src.Addr().String()}
	const max = 100 << 10
	addr, done, _ := connectProxy(t, f.dialer(nil), max)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	n, _ := io.Copy(io.Discard, c) // ends when the proxy cuts the tunnel
	if n > max+1024 {
		t.Fatalf("client received %d bytes, cap is %d", n, max)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("ServeConnect = %v, want ErrTooLarge", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ServeConnect did not report the cap")
	}
	// the listener is closed: a new connection is refused
	if c3, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		c3.Close()
		t.Fatal("the listener still accepts after the cap")
	}
}

func TestServeConnectByteCapCountsUpload(t *testing.T) {
	sink, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	go func() {
		for {
			c, err := sink.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(io.Discard, c); c.Close() }()
		}
	}()
	f := &fakeNet{addrs: []netip.Addr{pinPublic}, target: sink.Addr().String()}
	addr, done, _ := connectProxy(t, f.dialer(nil), 50<<10)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	if got := statusLine(t, c); !strings.HasPrefix(got, "HTTP/1.1 200") {
		t.Fatalf("status = %q", got)
	}
	go func() {
		chunk := make([]byte, 8<<10)
		for {
			c.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := c.Write(chunk); err != nil {
				return
			}
		}
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("ServeConnect = %v, want ErrTooLarge", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("upload past the cap was not cut")
	}
}

func TestServeConnectStopsWithContext(t *testing.T) {
	f := &fakeNet{addrs: []netip.Addr{pinPublic}}
	addr, done, cancel := connectProxy(t, f.dialer(nil), 1<<20)
	cancel()
	select {
	case err := <-done:
		if errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		c.Close()
		t.Fatal("still listening")
	}
}

func TestServeConnectNoPortInTarget(t *testing.T) {
	f := &fakeNet{addrs: []netip.Addr{pinPublic}}
	addr, _, _ := connectProxy(t, f.dialer(nil), 1<<20)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "CONNECT example.com HTTP/1.1\r\nHost: example.com\r\n\r\n")
	if got := statusLine(t, c); !strings.HasPrefix(got, "HTTP/1.1 403") {
		t.Fatalf("status = %q", got)
	}
}

func TestServeConnectHeaderCap(t *testing.T) {
	f := &fakeNet{addrs: []netip.Addr{pinPublic}}
	addr, _, _ := connectProxy(t, f.dialer(nil), 1<<20)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go func() {
		// 4 MiB of one header value: far past the cap, never ends the headers.
		io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\nX-Pad: ")
		chunk := []byte(strings.Repeat("a", 32<<10))
		for i := 0; i < 128; i++ {
			c.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := c.Write(chunk); err != nil {
				return
			}
		}
	}()
	if got := statusLine(t, c); !strings.HasPrefix(got, "HTTP/1.1 431") {
		t.Fatalf("status = %q, want 431", got)
	}
	// the proxy closed its side: reading to the end terminates
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, c); err != nil && !errors.Is(err, net.ErrClosed) {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Fatal("the connection stayed open")
		}
	}
	if f.dialN.Load() != 0 {
		t.Fatal("Dial called")
	}
}

func TestServeConnectHeaderUnderCapStillForwardsEarlyBytes(t *testing.T) {
	echo := echoServer(t)
	f := &fakeNet{addrs: []netip.Addr{pinPublic}, target: echo}
	addr, _, _ := connectProxy(t, f.dialer(nil), 1<<20)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// payload sent in the same write as the headers
	io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\nearly")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 0, 256)
	tmp := make([]byte, 256)
	for !strings.HasSuffix(string(buf), "early") {
		n, err := c.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			t.Fatalf("read: %v (got %q)", err, buf)
		}
	}
}

// deadlineConn records the order of SetWriteDeadline and Write calls.
type deadlineConn struct {
	net.Conn
	mu  sync.Mutex
	log []string
}

func (d *deadlineConn) SetWriteDeadline(t time.Time) error {
	d.mu.Lock()
	d.log = append(d.log, "deadline")
	d.mu.Unlock()
	return d.Conn.SetWriteDeadline(t)
}

func (d *deadlineConn) Write(b []byte) (int, error) {
	d.mu.Lock()
	d.log = append(d.log, "write:"+string(b))
	d.mu.Unlock()
	return d.Conn.Write(b)
}

func TestServeConnectEarlyBytesAreWrittenUnderADeadline(t *testing.T) {
	echo := echoServer(t)
	f := &fakeNet{addrs: []netip.Addr{pinPublic}, target: echo}
	d := f.dialer(nil)
	var up *deadlineConn
	var upMu sync.Mutex
	d.Dial = func(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", echo)
		if err != nil {
			return nil, err
		}
		upMu.Lock()
		defer upMu.Unlock()
		up = &deadlineConn{Conn: c}
		return up, nil
	}
	addr, _, _ := connectProxy(t, d, 1<<20)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\nearly")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 0, 256)
	tmp := make([]byte, 256)
	for !strings.HasSuffix(string(buf), "early") {
		n, err := c.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			t.Fatalf("read: %v (got %q)", err, buf)
		}
	}
	upMu.Lock()
	defer upMu.Unlock()
	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.log) < 2 || up.log[0] != "deadline" || up.log[1] != "write:early" {
		t.Fatalf("the early bytes were not written right after a write deadline: %v", up.log)
	}
}

func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	return ln.Addr().String()
}

func TestServeConnectIdleTunnelEnds(t *testing.T) {
	old := connectIdle
	connectIdle = 300 * time.Millisecond
	t.Cleanup(func() { connectIdle = old })
	f := &fakeNet{addrs: []netip.Addr{pinPublic}, target: echoServer(t)}
	addr, _, _ := connectProxy(t, f.dialer(nil), 1<<20)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	if got := statusLine(t, c); !strings.HasPrefix(got, "HTTP/1.1 200") {
		t.Fatalf("status = %q", got)
	}
	start := time.Now()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(make([]byte, 1)) // nothing is sent: the proxy must end the tunnel
	if n != 0 || err == nil {
		t.Fatalf("read = %d, %v", n, err)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatal("the idle tunnel was not closed")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("closed after %v", d)
	}
}

func TestServeConnectActiveTunnelSurvivesIdleWindow(t *testing.T) {
	old := connectIdle
	connectIdle = 400 * time.Millisecond
	t.Cleanup(func() { connectIdle = old })
	f := &fakeNet{addrs: []netip.Addr{pinPublic}, target: echoServer(t)}
	addr, _, _ := connectProxy(t, f.dialer(nil), 1<<20)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	if got := statusLine(t, c); !strings.HasPrefix(got, "HTTP/1.1 200") {
		t.Fatalf("status = %q", got)
	}
	for i := 0; i < 4; i++ { // 4 x 200 ms > one idle window, but never idle that long
		time.Sleep(200 * time.Millisecond)
		io.WriteString(c, "x")
		b := make([]byte, 1)
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(c, b); err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
	}
}

type failingListener struct {
	net.Listener
	closed atomic.Bool
}

func (l *failingListener) Accept() (net.Conn, error) { return nil, errors.New("accept broke") }
func (l *failingListener) Close() error {
	l.closed.Store(true)
	return l.Listener.Close()
}

func TestServeConnectAcceptFailureReturnsAndClosesListener(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := &failingListener{Listener: inner}
	f := &fakeNet{addrs: []netip.Addr{pinPublic}}
	ch := make(chan error, 1)
	go func() { ch <- ServeConnect(context.Background(), ln, pinnedHost, 443, f.dialer(nil), 1<<20) }()
	select {
	case err := <-ch:
		if err == nil || !strings.Contains(err.Error(), "accept broke") || errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeConnect did not return after Accept failed")
	}
	if !ln.closed.Load() {
		t.Fatal("the listener was left open")
	}
}

func TestServeConnectContextEndClosesOpenTunnel(t *testing.T) {
	f := &fakeNet{addrs: []netip.Addr{pinPublic}, target: echoServer(t)}
	addr, done, cancel := connectProxy(t, f.dialer(nil), 1<<20)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	if got := statusLine(t, c); !strings.HasPrefix(got, "HTTP/1.1 200") {
		t.Fatalf("status = %q", got)
	}
	io.WriteString(c, "hi")
	b := make([]byte, 2)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, b); err != nil {
		t.Fatal(err)
	}
	cancel() // the client is idle, the tunnel is open
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeConnect did not return with an open idle tunnel")
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = c.Read(b)
	var ne net.Error
	if err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatalf("the tunnel stayed open: %v", err)
	}
}

func TestPinnedClientIdleConnTimeout(t *testing.T) {
	c := PinnedClient(pinnedHost, PinnedDialer{}, time.Second)
	if got := c.Transport.(*http.Transport).IdleConnTimeout; got <= 0 || got > time.Minute {
		t.Fatalf("IdleConnTimeout = %v", got)
	}
}

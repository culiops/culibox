package library

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/egress"
)

func TestProbeSourceOK(t *testing.T) {
	c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/o/r/info/refs" || r.URL.RawQuery != "service=git-upload-pack" {
			t.Errorf("asked %s", r.URL)
		}
		gitHandler(w, r)
	}))
	if got := ProbeSource(context.Background(), probeAddr(t, "https://example.com/o/r"), c); got != ReachOK {
		t.Fatalf("reach = %v, want ReachOK", got)
	}
	// 200 with another type is no answer from a git server.
	c, _ = probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<html>"))
	}))
	if got := ProbeSource(context.Background(), probeAddr(t, "https://example.com/o/r"), c); got != ReachDown {
		t.Fatalf("html 200: reach = %v, want ReachDown", got)
	}
}

func TestProbeSourceRedirectIsMoved(t *testing.T) {
	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusPermanentRedirect} {
		var other atomic.Int32
		elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other.Add(1) }))
		t.Cleanup(elsewhere.Close)
		for _, target := range []string{elsewhere.URL + "/n/r/info/refs?service=git-upload-pack", "/n/r/info/refs?service=git-upload-pack", "/o/r/info/refs"} {
			c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target, code)
			}))
			if got := ProbeSource(context.Background(), probeAddr(t, "https://example.com/o/r"), c); got != ReachMoved {
				t.Fatalf("%d to %s: reach = %v, want ReachMoved", code, target, got)
			}
		}
		if n := other.Load(); n != 0 {
			t.Fatalf("%d: the other host was reached %d times", code, n)
		}
	}
}

// A redirect that only adds ".git" to the same repository is no move.
func TestProbeSourceDotGitRedirectIsOK(t *testing.T) {
	var hits atomic.Int32
	h := func(target string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Redirect(w, r, target, http.StatusMovedPermanently)
		})
	}
	for name, tc := range map[string]struct {
		target string
		want   Reach
	}{
		"relative":       {"/o/r.git/info/refs?service=git-upload-pack", ReachOK},
		"absolute":       {"https://example.com/o/r.git/info/refs?service=git-upload-pack", ReachOK},
		"other query":    {"/o/r.git/info/refs", ReachMoved},
		"other repo":     {"/o/q.git/info/refs?service=git-upload-pack", ReachMoved},
		"other host":     {"https://other.example/o/r.git/info/refs?service=git-upload-pack", ReachMoved},
		"plain http":     {"http://example.com/o/r.git/info/refs?service=git-upload-pack", ReachMoved},
		"doubled suffix": {"/o/r.git.git/info/refs?service=git-upload-pack", ReachMoved},
		"deeper":         {"/o/r.git/x/info/refs?service=git-upload-pack", ReachMoved},
	} {
		t.Run(name, func(t *testing.T) {
			hits.Store(0)
			c, _ := probeEnv(t, h(tc.target))
			if got := ProbeSource(context.Background(), probeAddr(t, "https://example.com/o/r"), c); got != tc.want {
				t.Fatalf("reach = %v, want %v", got, tc.want)
			}
			if n := hits.Load(); n != 1 {
				t.Fatalf("server saw %d requests, want 1: a redirect is never followed", n)
			}
		})
	}
}

// The Location a server sends, exactly as sent: only the request's own
// address with ".git" added, spelled the same on the wire, is no move.
func TestProbeSourceDotGitRedirectLocationShapes(t *testing.T) {
	const q = "?service=git-upload-pack"
	for _, tc := range []struct {
		name, stored, loc string
		want              Reach
	}{
		{"the same address with .git", "https://example.com/o/r", "/o/r.git/info/refs" + q, ReachOK},
		{"a case-changed host", "https://example.com/o/r", "https://EXAMPLE.com/o/r.git/info/refs" + q, ReachOK},
		{"an escaped slash", "https://example.com/o/r", "/o%2Fr.git/info/refs" + q, ReachMoved},
		{"an escaped slash, absolute", "https://example.com/o/r", "https://example.com/o%2fr.git/info/refs" + q, ReachMoved},
		{"stored with an escaped slash, unescaped", "https://example.com/o%2Fr", "/o/r.git/info/refs" + q, ReachMoved},
		{"stored with an escaped slash, the same", "https://example.com/o%2Fr", "/o%2Fr.git/info/refs" + q, ReachOK},
		{"a user", "https://example.com/o/r", "https://u@example.com/o/r.git/info/refs" + q, ReachMoved},
		{"a user and password", "https://example.com/o/r", "https://u:p@example.com/o/r.git/info/refs" + q, ReachMoved},
		{"a fragment", "https://example.com/o/r", "/o/r.git/info/refs" + q + "#x", ReachMoved},
		{"protocol-relative to another host", "https://example.com/o/r", "//evil.example/o/r.git/info/refs" + q, ReachMoved},
		{"protocol-relative to the same host", "https://example.com/o/r", "//example.com/o/r.git/info/refs" + q, ReachOK},
		{"another port", "https://example.com/o/r", "https://example.com:8443/o/r.git/info/refs" + q, ReachMoved},
		{"stored with .git, to .git.git", "https://example.com/o/r.git", "/o/r.git.git/info/refs" + q, ReachMoved},
		{"stored with .git, absolute .git.git", "https://example.com/o/r.git", "https://example.com/o/r.git.git/info/refs" + q, ReachMoved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Location", tc.loc)
				w.WriteHeader(http.StatusMovedPermanently)
			}))
			if got := ProbeSource(context.Background(), probeAddr(t, tc.stored), c); got != tc.want {
				t.Fatalf("Location %s: reach = %v, want %v", tc.loc, got, tc.want)
			}
			if n := hits.Load(); n != 1 {
				t.Fatalf("server saw %d requests, want 1", n)
			}
		})
	}
}

// gitlab.com answers a path without .git with a redirect; the request already
// goes to the .git path because GitURL adds it.
func TestProbeSourceGitLabStoredWithoutDotGit(t *testing.T) {
	c, _ := probeEnvHost(t, "gitlab.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/g/p.git/info/refs" {
			http.Redirect(w, r, "/g/p.git/info/refs?service=git-upload-pack", http.StatusMovedPermanently)
			return
		}
		gitHandler(w, r)
	}))
	for _, stored := range []string{"https://gitlab.com/g/p", "https://gitlab.com/g/p.git"} {
		if got := ProbeSource(context.Background(), probeAddr(t, stored), c); got != ReachOK {
			t.Fatalf("%s: reach = %v, want ReachOK", stored, got)
		}
	}
}

func TestGitURLIsIdempotent(t *testing.T) {
	for _, raw := range []string{
		"https://github.com/o/r", "https://github.com/o/r.git",
		"https://gitlab.com/g/p", "https://gitlab.com/g/p.git", "https://gitlab.com/g/sub/p",
	} {
		a := probeAddr(t, raw)
		first := GitURL(a)
		again := GitURL(probeAddr(t, first))
		if first != again {
			t.Errorf("%s: GitURL %q then %q", raw, first, again)
		}
		if strings.HasPrefix(raw, "https://gitlab.com/") && !strings.HasSuffix(first, ".git") {
			t.Errorf("%s: gitlab.com URL %q has no .git", raw, first)
		}
		if strings.HasSuffix(first, ".git.git") {
			t.Errorf("%s: doubled suffix in %q", raw, first)
		}
	}
}

func TestProbeSourceGone(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
		}))
		if got := ProbeSource(context.Background(), probeAddr(t, "https://example.com/o/r"), c); got != ReachGone {
			t.Fatalf("%d: reach = %v, want ReachGone", code, got)
		}
	}
}

func TestProbeSourceDown(t *testing.T) {
	t.Run("500", func(t *testing.T) {
		for _, code := range []int{500, 502, 429, 400, 204} {
			c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
			if got := ProbeSource(context.Background(), probeAddr(t, "https://example.com/o/r"), c); got != ReachDown {
				t.Fatalf("%d: reach = %v, want ReachDown", code, got)
			}
		}
	})
	t.Run("reset", func(t *testing.T) {
		c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			if tc, ok := conn.(*tls.Conn); ok {
				if raw, ok := tc.NetConn().(*net.TCPConn); ok {
					raw.SetLinger(0) // close sends a reset
				}
			}
			conn.Close()
		}))
		if got := ProbeSource(context.Background(), probeAddr(t, "https://example.com/o/r"), c); got != ReachDown {
			t.Fatalf("reach = %v, want ReachDown", got)
		}
	})
	t.Run("stall", func(t *testing.T) {
		old := sourceProbeTimeout
		sourceProbeTimeout = 200 * time.Millisecond
		t.Cleanup(func() { sourceProbeTimeout = old })
		release := make(chan struct{})
		c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-time.After(20 * time.Second):
			}
		}))
		t.Cleanup(func() { close(release) }) // runs before the server's Close
		c.Timeout = 20 * time.Second         // only the probe's own limit may cut it
		start := time.Now()
		if got := ProbeSource(context.Background(), probeAddr(t, "https://example.com/o/r"), c); got != ReachDown {
			t.Fatalf("reach = %v, want ReachDown", got)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("took %v, want the probe's own limit", d)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { gitHandler(w, r) }))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if got := ProbeSource(ctx, probeAddr(t, "https://example.com/o/r"), c); got != ReachDown {
			t.Fatalf("reach = %v, want ReachDown", got)
		}
	})
	t.Run("private", func(t *testing.T) {
		d := egress.PinnedDialer{
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
			},
			HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
			Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
				t.Error("dialed a private address")
				return nil, errors.New("no")
			},
		}
		c := egress.PinnedClient(probeHost, d, 5*time.Second)
		if got := ProbeSource(context.Background(), probeAddr(t, "https://example.com/o/r"), c); got != ReachDown {
			t.Fatalf("reach = %v, want ReachDown", got)
		}
	})
}

func TestProbeSourceReadsAtMost64KiB(t *testing.T) {
	c, wire := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", gitAdvertisement)
		chunk := []byte(strings.Repeat("x", 32<<10))
		for i := 0; i < 64; i++ { // 2 MiB
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	if got := ProbeSource(context.Background(), probeAddr(t, "https://example.com/o/r"), c); got != ReachOK {
		t.Fatalf("reach = %v, want ReachOK", got)
	}
	if n := wire.Load(); n > 256<<10 {
		t.Fatalf("read %d bytes off the wire, want about 64 KiB", n)
	}
}

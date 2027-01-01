package library

import (
	"compress/gzip"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/egress"
)

const probeHost = "example.com"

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

// probeEnv starts a TLS server and a client pinned to example.com whose dial
// reaches it. wire counts the bytes the client read from the server.
func probeEnv(t *testing.T, h http.Handler) (*http.Client, *atomic.Int64) {
	t.Helper()
	return probeEnvHost(t, probeHost, h)
}

// probeEnvHost is probeEnv for a client pinned to another name. The test
// certificate is for example.com, so the handshake names that.
func probeEnvHost(t *testing.T, host string, h http.Handler) (*http.Client, *atomic.Int64) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	wire := new(atomic.Int64)
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		Dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
			if err != nil {
				return nil, err
			}
			return countConn{c, wire}, nil
		},
	}
	c := egress.PinnedClient(host, d, 5*time.Second)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr := c.Transport.(*http.Transport)
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: probeHost}
	t.Cleanup(tr.CloseIdleConnections)
	return c, wire
}

func probeAddr(t *testing.T, raw string) Address {
	t.Helper()
	a, err := ParseAddress(raw)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func wantRefusal(t *testing.T, err error, code, text string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a *Refusal", err)
	}
	if r.Code != code || r.Text != text {
		t.Fatalf("refusal = {%q, %q}, want {%q, %q}", r.Code, r.Text, code, text)
	}
}

const initResult = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"kb","version":"1"}}}`

func gitHandler(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info/refs") && r.URL.RawQuery == "service=git-upload-pack" {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		io.WriteString(w, "001e# service=git-upload-pack\n0000")
		return true
	}
	return false
}

func TestProbeGit(t *testing.T) {
	c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/o/r.git/info/refs" {
			t.Errorf("asked %q: a typed .git stays and a trailing slash goes", r.URL.Path)
		}
		if !gitHandler(w, r) {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
	// A plain repository address, with a .git suffix and a trailing slash.
	k, err := Probe(context.Background(), probeAddr(t, "https://example.com/o/r.git/"), c)
	if err != nil || k != KindSkill {
		t.Fatalf("kind, err = %q, %v", k, err)
	}
	// A browse address asks the repository part, not the folder.
	k, err = Probe(context.Background(), probeAddr(t, "https://github.com/o/r/tree/main/skills/x"), probeGitHub(t))
	if err != nil || k != KindSkill {
		t.Fatalf("browse kind, err = %q, %v", k, err)
	}
	// The media type is read as a media type: a parameter does not break it.
	c2, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "Application/X-Git-Upload-Pack-Advertisement; charset=utf-8")
	}))
	if k, err := Probe(context.Background(), probeAddr(t, "https://example.com/o/r"), c2); err != nil || k != KindSkill {
		t.Fatalf("param kind, err = %q, %v", k, err)
	}
}

// probeGitHub is a client pinned to github.com that checks the path asked.
func probeGitHub(t *testing.T) *http.Client {
	t.Helper()
	c, _ := probeEnvHost(t, "github.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/o/r/info/refs" {
			t.Errorf("browse probe asked %q, want the repository's info/refs", r.URL.Path)
		}
		gitHandler(w, r)
	}))
	return c
}

func mcpHandler(t *testing.T, ct, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json, text/event-stream" {
			t.Errorf("Accept = %q", got)
		}
		w.Header().Set("Content-Type", ct)
		io.WriteString(w, body)
	})
}

func TestProbeMCPJSON(t *testing.T) {
	c, _ := probeEnv(t, mcpHandler(t, "application/json", initResult))
	k, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	if err != nil || k != KindMCP {
		t.Fatalf("kind, err = %q, %v", k, err)
	}
}

func TestProbeMCPSSE(t *testing.T) {
	sse := "event: message\nid: 1\ndata:\n\n: comment\ndata: " + initResult + "\n\n"
	c, _ := probeEnv(t, mcpHandler(t, "text/event-stream", sse))
	k, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	if err != nil || k != KindMCP {
		t.Fatalf("kind, err = %q, %v", k, err)
	}
}

// A server that keeps the event stream open after its first event must not
// hold the probe until the step's time is up.
func TestProbeMCPSSEStaysOpen(t *testing.T) {
	c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: "+initResult+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	start := time.Now()
	k, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	if err != nil || k != KindMCP {
		t.Fatalf("kind, err = %q, %v", k, err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("probe waited %v on an open stream", time.Since(start))
	}
}

func TestProbeMCPNotInitializeAnswer(t *testing.T) {
	for name, body := range map[string]string{
		"no version":    `{"jsonrpc":"2.0","id":1,"result":{}}`,
		"wrong jsonrpc": `{"jsonrpc":"1.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`,
		"error answer":  `{"jsonrpc":"2.0","id":1,"error":{"code":-32600,"message":"bad"}}`,
		"not json":      `<html>hello</html>`,
		"json array":    `[1,2,3]`,
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := probeEnv(t, mcpHandler(t, "application/json", body))
			_, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
			wantRefusal(t, err, "not_found", NotFoundText)
		})
	}
}

func TestProbeSignInRefused(t *testing.T) {
	c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("WWW-Authenticate", `Bearer realm="mcp", resource_metadata="https://example.com/.well-known/x"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.NotFound(w, r)
	}))
	_, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	wantRefusal(t, err, "needs_sign_in", NeedsSignInText)

	// A 401 that asks for no Bearer token is not a sign-in prompt.
	c2, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	_, err = Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c2)
	wantRefusal(t, err, "not_found", NotFoundText)
}

func TestProbePrivateRepoRefused(t *testing.T) {
	for _, status := range []int{401, 403, 404} {
		c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("a %s followed the refusal", r.Method)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(status)
		}))
		_, err := Probe(context.Background(), probeAddr(t, "https://example.com/o/r"), c)
		wantRefusal(t, err, "private_repo", PrivateRepoText)
	}
	// 404 on github.com is how a private repository answers.
	for _, host := range []string{"github.com", "gitlab.com"} {
		c, _ := probeEnvHost(t, host, http.NotFoundHandler())
		_, err := Probe(context.Background(), probeAddr(t, "https://"+host+"/o/r"), c)
		wantRefusal(t, err, "private_repo", PrivateRepoText)
	}
	// A plain 404 on another host is nothing, not a private repository.
	c, _ := probeEnv(t, http.NotFoundHandler())
	_, err := Probe(context.Background(), probeAddr(t, "https://example.com/o/r"), c)
	wantRefusal(t, err, "not_found", NotFoundText)
}

func TestProbeRedirectIsNotFound(t *testing.T) {
	var other atomic.Int32
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other.Add(1) }))
	defer elsewhere.Close()
	for name, target := range map[string]string{
		"another host": elsewhere.URL + "/x",
		"http":         "http://example.com/x",
	} {
		for _, status := range []int{301, 302, 307, 308} {
			t.Run(name, func(t *testing.T) {
				c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, target, status)
				}))
				_, err := Probe(context.Background(), probeAddr(t, "https://example.com/o/r"), c)
				wantRefusal(t, err, "not_found", NotFoundText)
			})
		}
	}
	if other.Load() != 0 {
		t.Fatal("a redirect target was contacted")
	}
}

func TestProbeNothing(t *testing.T) {
	cases := map[string]http.Handler{
		"html": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html>welcome</html>")
		}),
		"500": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}),
		"reset": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}),
		"git type on a 500": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			w.WriteHeader(500)
		}),
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			c, _ := probeEnv(t, h)
			_, err := Probe(context.Background(), probeAddr(t, "https://example.com/o/r"), c)
			wantRefusal(t, err, "not_found", NotFoundText)
		})
	}
}

func TestProbePrivateAddressRefused(t *testing.T) {
	var resolves atomic.Int32
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			resolves.Add(1)
			return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
			t.Error("dialed a private address")
			return nil, errors.New("no")
		},
	}
	c := egress.PinnedClient(probeHost, d, 5*time.Second)
	_, err := Probe(context.Background(), probeAddr(t, "https://example.com/o/r"), c)
	wantRefusal(t, err, "private_address", bundle.ReachReason(egress.MCPLocal, probeHost, 0))
	if n := resolves.Load(); n != 1 {
		t.Fatalf("resolved %d times, want 1: a private address ends the probe", n)
	}
	if !strings.Contains(err.Error(), "is a local or IP address; a box cannot reach it") {
		t.Fatalf("text = %q", err.Error())
	}
}

func TestProbeOtherNetworkErrorIsNotFound(t *testing.T) {
	d := egress.PinnedDialer{
		Resolve:   func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("no such host") },
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
	}
	c := egress.PinnedClient(probeHost, d, 5*time.Second)
	_, err := Probe(context.Background(), probeAddr(t, "https://example.com/o/r"), c)
	wantRefusal(t, err, "not_found", NotFoundText)
}

// A query or a fragment on a plain address is not part of the repository
// address: the probe asks the repository path and finds a skill repository.
func TestProbeGitDropsQueryAndFragment(t *testing.T) {
	for _, raw := range []string{
		"https://github.com/o/r#readme",
		"https://github.com/o/r?tab=readme",
		"https://github.com/o/r/?tab=readme#top",
		"https://github.com/o/r.git?",
	} {
		t.Run(raw, func(t *testing.T) {
			want := "/o/r/info/refs"
			if strings.Contains(raw, ".git") {
				want = "/o/r.git/info/refs"
			}
			c, _ := probeEnvHost(t, "github.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != want || r.URL.RawQuery != "service=git-upload-pack" {
					t.Errorf("asked %q?%q, want %s?service=git-upload-pack", r.URL.Path, r.URL.RawQuery, want)
				}
				gitHandler(w, r)
			}))
			k, err := Probe(context.Background(), probeAddr(t, raw), c)
			if err != nil || k != KindSkill {
				t.Fatalf("kind, err = %q, %v", k, err)
			}
		})
	}
}

func TestGitURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com/o/r.git/":                "https://example.com/o/r.git",
		"https://example.com/o/r#x":                   "https://example.com/o/r",
		"https://example.com/o/r?a=b":                 "https://example.com/o/r",
		"https://github.com/o/r/tree/main/skills/x?a": "https://github.com/o/r",
		"https://github.com/o/r":                      "https://github.com/o/r",
		"https://github.com/o/r.git":                  "https://github.com/o/r.git",
		// gitlab.com answers a path without ".git" with a redirect the pinned
		// client never follows, so the git address always ends in ".git".
		"https://gitlab.com/g/p":                               "https://gitlab.com/g/p.git",
		"https://gitlab.com/g/p.git":                           "https://gitlab.com/g/p.git",
		"https://gitlab.com/g/p.GIT":                           "https://gitlab.com/g/p.GIT",
		"https://gitlab.com/g/p/":                              "https://gitlab.com/g/p.git",
		"https://gitlab.com/g/p.git/":                          "https://gitlab.com/g/p.git",
		"https://gitlab.com/g/sub/deep/p":                      "https://gitlab.com/g/sub/deep/p.git",
		"https://gitlab.com/g/p?a=b#frag":                      "https://gitlab.com/g/p.git",
		"https://gitlab.com/g/p/-/tree/main/skills/x":          "https://gitlab.com/g/p.git",
		"https://gitlab.com/g/sub/p/-/tree/v1/skills/x/?a=b#c": "https://gitlab.com/g/sub/p.git",
		"https://gitlab.com/g/p.git/-/tree/main/skills/x":      "https://gitlab.com/g/p.git",
		"https://gitlab.com/g/p/-/blob/main/x/SKILL.md":        "https://gitlab.com/g/p/-/blob/main/x/SKILL.md",
		"https://gitlab.com/g":                                 "https://gitlab.com/g",
		"https://gitlab.com/api/v4/mcp":                        "https://gitlab.com/api/v4/mcp",
		"https://gitlab.example.com/g/p":                       "https://gitlab.example.com/g/p",
		"https://example.com/gitlab.com/g/p":                   "https://example.com/gitlab.com/g/p",
	} {
		if got := GitURL(probeAddr(t, raw)); got != want {
			t.Errorf("GitURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

// gitlab.com answers a repository path without ".git" with a redirect, which
// the pinned client never follows: the advertisement is asked at the ".git"
// path, for a plain address and for a browse address, and a 404 on a plain
// address is still a private repository.
func TestProbeGitLabAsksTheDotGitPath(t *testing.T) {
	for _, raw := range []string{
		"https://gitlab.com/g/s/p",
		"https://gitlab.com/g/s/p/",
		"https://gitlab.com/g/s/p.git",
		"https://gitlab.com/g/s/p/-/tree/main/skills/x",
	} {
		t.Run(raw, func(t *testing.T) {
			c, _ := probeEnvHost(t, "gitlab.com", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/g/s/p.git/info/refs" && gitHandler(w, r) {
					return
				}
				// What gitlab.com does with the path without ".git".
				http.Redirect(w, r, "/g/s/p.git"+strings.TrimPrefix(r.URL.Path, "/g/s/p"), http.StatusMovedPermanently)
			}))
			k, err := Probe(context.Background(), probeAddr(t, raw), c)
			if err != nil || k != KindSkill {
				t.Fatalf("kind, err = %q, %v", k, err)
			}
		})
	}
	// A 404 at the ".git" path is still a private repository, not "nothing".
	c, _ := probeEnvHost(t, "gitlab.com", http.NotFoundHandler())
	_, err := Probe(context.Background(), probeAddr(t, "https://gitlab.com/g/p"), c)
	wantRefusal(t, err, "private_repo", PrivateRepoText)
}

// A host that never accepts a connection is asked once, not once per step.
func TestProbeDeadHostIsAskedOnce(t *testing.T) {
	var dials atomic.Int32
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
		Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
			dials.Add(1)
			return nil, errors.New("connection refused")
		},
	}
	c := egress.PinnedClient(probeHost, d, 5*time.Second)
	_, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	wantRefusal(t, err, "not_found", NotFoundText)
	if n := dials.Load(); n != 1 {
		t.Fatalf("dialed %d times, want 1", n)
	}
}

// A host that connected and then answered the GET with a reset still gets the
// MCP request.
func TestProbeResetAfterConnectFallsThrough(t *testing.T) {
	var gets, posts atomic.Int32
	c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gets.Add(1)
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		posts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, initResult)
	}))
	k, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	if err != nil || k != KindMCP {
		t.Fatalf("kind, err = %q, %v", k, err)
	}
	if gets.Load() != 1 || posts.Load() != 1 {
		t.Fatalf("gets, posts = %d, %d, want 1, 1", gets.Load(), posts.Load())
	}
}

// On github.com and gitlab.com a 404 means a private repository only at the
// path of a repository; at any other path it is nothing, and the MCP request
// still goes out.
func TestProbeNotFoundIsPrivateOnlyAtARepositoryPath(t *testing.T) {
	cases := []struct {
		host, addr, code string
	}{
		{"github.com", "https://github.com/o/r", "private_repo"},
		{"github.com", "https://github.com/o/r.git", "private_repo"},
		{"github.com", "https://github.com/o/r/tree/main/skills/x", "private_repo"},
		{"github.com", "https://github.com/o/r/blob/main/skills/x/SKILL.md", "not_found"},
		{"github.com", "https://github.com/o", "not_found"},
		{"github.com", "https://github.com/o/r/issues", "not_found"},
		{"gitlab.com", "https://gitlab.com/g/r", "private_repo"},
		{"gitlab.com", "https://gitlab.com/g/sub/r.git", "private_repo"},
		{"gitlab.com", "https://gitlab.com/g/r/-/tree/main/skills/x", "private_repo"},
		{"gitlab.com", "https://gitlab.com/g/r/-/blob/main/x/SKILL.md", "not_found"},
		{"gitlab.com", "https://gitlab.com/g", "not_found"},
		{"gitlab.com", "https://gitlab.com/api/v4/mcp", "needs_sign_in"},
	}
	for _, tc := range cases {
		t.Run(tc.addr, func(t *testing.T) {
			var posts atomic.Int32
			c, _ := probeEnvHost(t, tc.host, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					posts.Add(1)
					if strings.Contains(r.URL.Path, "/mcp") {
						w.Header().Set("WWW-Authenticate", "Bearer")
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
				}
				http.NotFound(w, r)
			}))
			_, err := Probe(context.Background(), probeAddr(t, tc.addr), c)
			var r *Refusal
			if !errors.As(err, &r) || r.Code != tc.code {
				t.Fatalf("err = %v, want code %s", err, tc.code)
			}
			if tc.code == "private_repo" && posts.Load() != 0 {
				t.Fatal("a POST followed the private-repository answer")
			}
			if tc.code != "private_repo" && posts.Load() != 1 {
				t.Fatalf("posts = %d, want the one initialize", posts.Load())
			}
		})
	}
}

// Every refusal is its own value.
func TestProbeRefusalsAreFresh(t *testing.T) {
	c, _ := probeEnv(t, http.NotFoundHandler())
	_, e1 := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	e1.(*Refusal).Text = "changed"
	_, e2 := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	wantRefusal(t, e2, "not_found", NotFoundText)
}

// A server that sends 10 MiB is read up to the cap, by every request the package
// makes to an address somebody typed. What is read after the cap counts too: a
// response that is only closed is read on for up to 50 ms and 256 KiB, to keep the
// connection (net/http since Go 1.27).
func TestProbeBodyCap(t *testing.T) {
	big := strings.Repeat("a", 10<<20)
	plain := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, big)
	})
	addr := probeAddr(t, "https://example.com/mcp")
	probe := func(t *testing.T, c *http.Client) {
		_, err := Probe(context.Background(), addr, c)
		wantRefusal(t, err, "not_found", NotFoundText)
	}
	for name, tc := range map[string]struct {
		h    http.Handler
		caps int64 // how many answers may each be read up to the cap
		ask  func(*testing.T, *http.Client)
	}{
		"git step": {plain, 2, probe},
		"mcp json": {mcpHandler(t, "application/json", big), 1, probe},
		"mcp sse":  {mcpHandler(t, "text/event-stream", "data: "+big), 1, probe},
		"source": {plain, 1, func(t *testing.T, c *http.Client) {
			if got := ProbeSource(context.Background(), addr, c); got != ReachDown {
				t.Fatalf("reach = %v, want ReachDown", got)
			}
		}},
		"token": {mcpHandler(t, "application/json", big), 1, func(t *testing.T, c *http.Client) {
			b := newBearerEnv(t)
			b.Service.client = func(string) *http.Client { return c }
			err := b.verifyToken(context.Background(), &check{host: probeHost, url: addr.Raw}, exampleToken("alpha"))
			want := refuseTokenCheckFailed(probeHost)
			wantRefusal(t, err, want.Code, want.Text)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			c, wire := probeEnv(t, tc.h)
			tc.ask(t, c)
			time.Sleep(100 * time.Millisecond) // longer than the reading on after a Close
			// The slack is the handshakes, TLS framing and the transport's own buffers.
			if got, most := wire.Load(), tc.caps*probeMaxBody+(64<<10); got > most {
				t.Fatalf("read %d bytes off the wire, want %d at most", got, most)
			}
		})
	}
}

// The transport undoes gzip itself, so the cap is on the decoded bytes: a few
// KiB on the wire must not become tens of MiB in memory.
func TestProbeBodyCapAfterGzip(t *testing.T) {
	var served atomic.Int64
	c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		zeros := make([]byte, 1<<20)
		for i := 0; i < 64; i++ {
			if _, err := zw.Write(zeros); err != nil {
				break
			}
			served.Add(int64(len(zeros)))
		}
		zw.Close()
	}))
	_, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	wantRefusal(t, err, "not_found", NotFoundText)
	if served.Load() >= 64<<20 {
		t.Fatalf("the server wrote all %d decoded bytes: the read was not cut at the cap", served.Load())
	}
}

func TestProbeNeverListsTools(t *testing.T) {
	var posts atomic.Int32
	c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		posts.Add(1)
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		s := string(body)
		for _, want := range []string{`"method":"initialize"`, `"protocolVersion":"2025-06-18"`, `"name":"culibox"`, `"jsonrpc":"2.0"`} {
			if !strings.Contains(s, want) {
				t.Errorf("request body lacks %s: %s", want, s)
			}
		}
		if strings.Contains(s, "tools/list") || strings.Contains(s, "notifications/") {
			t.Errorf("a request other than initialize: %s", s)
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("the probe sent credentials")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, initResult)
	}))
	if k, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c); err != nil || k != KindMCP {
		t.Fatalf("kind, err = %q, %v", k, err)
	}
	if posts.Load() != 1 {
		t.Fatalf("posts = %d, want exactly one initialize", posts.Load())
	}
}

func TestProbeCancelledIsNotAnAnswer(t *testing.T) {
	c, _ := probeEnv(t, http.NotFoundHandler())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Probe(ctx, probeAddr(t, "https://example.com/o/r"), c)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// A 401 whose challenge offers no Bearer scheme is a sign-in CuliBox cannot
// send (the token step sends Bearer only), whatever the scheme is.
func TestProbeAuthFormRefused(t *testing.T) {
	for _, challenge := range []string{`Basic realm=x`, `Digest realm="x", nonce="1"`, `Negotiate`, `Basic realm=x, Digest realm=y`} {
		t.Run(challenge, func(t *testing.T) {
			c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					w.Header().Set("WWW-Authenticate", challenge)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				http.NotFound(w, r)
			}))
			_, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
			wantRefusal(t, err, "auth_form", AuthFormText)
		})
	}
	// A server that offers Bearer among others is still a token prompt.
	c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Add("WWW-Authenticate", `Basic realm=x`)
			w.Header().Add("WWW-Authenticate", `Bearer realm=y`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.NotFound(w, r)
	}))
	_, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	wantRefusal(t, err, "needs_sign_in", NeedsSignInText)
}

// A 401 with no challenge at all keeps today's answer: nothing answered.
func TestProbeBareUnauthorizedStillNothing(t *testing.T) {
	c, _ := probeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	_, err := Probe(context.Background(), probeAddr(t, "https://example.com/mcp"), c)
	wantRefusal(t, err, "not_found", NotFoundText)
}

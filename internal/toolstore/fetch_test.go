package toolstore

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/egress"
)

const (
	fetchAsset    = "https://github.com/o/r/releases/download/v1.2.3/tool.tar.gz"
	fetchStorage  = "release-assets.githubusercontent.com"
	fetchTestBody = "the bytes of a release file"
	// fetchMark stands for the signature in an asset address. No error may
	// hold it.
	fetchMark = "markmarkmark"
)

var fetchPublicAddr = netip.MustParseAddr("93.184.216.34")

// fetchEnv is one TLS server that plays every host of a test. Its certificate
// names those hosts, so a request to the wrong one fails as it would outside.
type fetchEnv struct {
	d egress.PinnedDialer

	mu      sync.Mutex
	asked   []string                // "METHOD host/path", in order
	dialed  []netip.AddrPort        // every address dialed
	answers map[string][]netip.Addr // host -> its addresses; else the public one
	own     []netip.Addr
}

func (e *fetchEnv) requests() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.asked...)
}

func (e *fetchEnv) dials() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.dialed)
}

func newFetchEnv(t *testing.T, h http.HandlerFunc) *fetchEnv {
	t.Helper()
	return newFetchEnvProto(t, false, h)
}

func newFetchEnvProto(t *testing.T, http2 bool, h http.HandlerFunc) *fetchEnv {
	t.Helper()
	e := &fetchEnv{answers: map[string][]netip.Addr{}}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.asked = append(e.asked, r.Method+" "+r.Host+r.URL.EscapedPath())
		e.mu.Unlock()
		h(w, r)
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	cert, pool := fetchTestCert(t, "github.com", "api.github.com", fetchStorage, "example.com", "other.example.com")
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.EnableHTTP2 = http2
	srv.StartTLS()
	t.Cleanup(srv.Close)

	e.d = egress.PinnedDialer{
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if a, ok := e.answers[host]; ok {
				return a, nil
			}
			return []netip.Addr{fetchPublicAddr}, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return e.own, nil },
		Dial: func(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
			e.mu.Lock()
			e.dialed = append(e.dialed, a)
			e.mu.Unlock()
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		},
	}
	real := fetchClient
	fetchClient = func(host string, d egress.PinnedDialer, timeout time.Duration) *http.Client {
		c := real(host, d, timeout)
		c.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: pool}
		return c
	}
	t.Cleanup(func() { fetchClient = real })
	return e
}

func fetchTestCert(t *testing.T, hosts ...string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "toolstore test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, DNSNames: hosts,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, pool
}

func fetchSum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func fetchDir(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r, dir
}

func fetchWantCode(t *testing.T, err error, code string) *Refusal {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a *Refusal", err)
	}
	if r.Code != code {
		t.Fatalf("refusal = %v, want code %q", r, code)
	}
	if strings.Contains(err.Error(), fetchMark) {
		t.Fatalf("the error holds a query: %v", err)
	}
	return r
}

func fetchWantEmpty(t *testing.T, dir string) {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 0 {
		t.Fatalf("the folder holds %v, want nothing", es)
	}
}

func fetchServeBody(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, fetchTestBody) }

func TestFetchHappy(t *testing.T) {
	e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept-Encoding"); got != "identity" {
			t.Errorf("Accept-Encoding = %q, want identity", got)
		}
		if r.Host == "github.com" {
			http.Redirect(w, r, "https://"+fetchStorage+"/x?sig="+fetchMark, http.StatusFound)
			return
		}
		if r.URL.RawQuery != "sig="+fetchMark {
			t.Errorf("the redirect's query was not sent: %q", r.URL.RawQuery)
		}
		if ref := r.Header.Get("Referer"); ref != "" {
			t.Errorf("Referer = %q, want none", ref)
		}
		fetchServeBody(w, r)
	})
	dst, dir := fetchDir(t)
	// A fingerprint is read in either case.
	got, err := Fetch(context.Background(), e.d, fetchAsset, strings.ToUpper(fetchSum(fetchTestBody)), 1<<20, dst, "asset", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := (FetchResult{Size: int64(len(fetchTestBody)), SHA256: fetchSum(fetchTestBody)}); got != want {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
	p := filepath.Join(dir, "asset")
	b, err := os.ReadFile(p)
	if err != nil || string(b) != fetchTestBody {
		t.Fatalf("file = %q, %v", b, err)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v, want 0600", fi.Mode(), err)
	}
}

func TestFetchMismatchKeepsNothing(t *testing.T) {
	e := newFetchEnv(t, fetchServeBody)
	dst, dir := fetchDir(t)
	_, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum("another file"), 1<<20, dst, "asset", nil)
	fetchWantCode(t, err, CodeChecksum)
	fetchWantEmpty(t, dir)
}

// A fingerprint that cannot match anything is refused before a request.
func TestFetchNeedsAFingerprint(t *testing.T) {
	e := newFetchEnv(t, fetchServeBody)
	sum := fetchSum(fetchTestBody)
	for _, bad := range []string{"", sum[:63], sum + "0", "zz" + sum[2:], " " + sum[1:]} {
		dst, dir := fetchDir(t)
		_, err := Fetch(context.Background(), e.d, fetchAsset, bad, 1<<20, dst, "asset", nil)
		fetchWantCode(t, err, CodeChecksum)
		fetchWantEmpty(t, dir)
	}
	if e.dials() != 0 {
		t.Fatalf("%d dials, want none", e.dials())
	}
}

func TestFetchTooLarge(t *testing.T) {
	max := int64(len(fetchTestBody))
	for name, h := range map[string]http.HandlerFunc{
		"declared": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, fetchTestBody+"+") },
		"not declared": func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			io.WriteString(w, fetchTestBody+"+")
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newFetchEnv(t, h)
			dst, dir := fetchDir(t)
			_, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(fetchTestBody+"+"), max, dst, "asset", nil)
			if r := fetchWantCode(t, err, CodeTooLarge); r.Limit != max {
				t.Fatalf("limit = %d, want %d", r.Limit, max)
			}
			fetchWantEmpty(t, dir)
		})
	}
	// Exactly the limit is not over it.
	e := newFetchEnv(t, fetchServeBody)
	dst, _ := fetchDir(t)
	if _, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(fetchTestBody), max, dst, "asset", nil); err != nil {
		t.Fatal(err)
	}
}

func TestFetchShortBody(t *testing.T) {
	e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		io.WriteString(w, fetchTestBody)
	})
	dst, dir := fetchDir(t)
	// The fingerprint of the part that arrives does not make it a whole file.
	_, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(fetchTestBody), 1<<20, dst, "asset", nil)
	fetchWantCode(t, err, CodeDownload)
	fetchWantEmpty(t, dir)
}

func TestFetchReportsProgress(t *testing.T) {
	const parts, part = 5, 1000
	body := strings.Repeat("x", parts*part)
	run := func(t *testing.T, every time.Duration, declared bool) [][2]int64 {
		t.Helper()
		was := fetchProgressEvery
		fetchProgressEvery = every
		t.Cleanup(func() { fetchProgressEvery = was })
		var calls [][2]int64
		got := make(chan struct{}, parts*part)
		e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
			if declared {
				w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			}
			for i := 0; i < parts; i++ {
				io.WriteString(w, body[:part])
				w.(http.Flusher).Flush()
				if every == 0 {
					select { // the next part waits until this one is reported
					case <-got:
					case <-time.After(5 * time.Second):
						return
					}
				}
			}
		})
		dst, _ := fetchDir(t)
		if _, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(body), 1<<20, dst, "asset", func(done, total int64) {
			calls = append(calls, [2]int64{done, total})
			got <- struct{}{}
		}); err != nil {
			t.Fatal(err)
		}
		return calls
	}
	for name, declared := range map[string]bool{"declared": true, "not declared": false} {
		t.Run(name, func(t *testing.T) {
			total := int64(0)
			if declared {
				total = int64(len(body))
			}
			calls := run(t, 0, declared)
			if len(calls) < parts {
				t.Fatalf("calls = %v, want one for each part at least", calls)
			}
			last := int64(0)
			for _, c := range calls {
				if c[0] <= last || c[1] != total {
					t.Fatalf("calls = %v, want rising counts of %d", calls, total)
				}
				last = c[0]
			}
			if last != int64(len(body)) {
				t.Fatalf("the last call says %d, want %d", last, len(body))
			}
		})
	}
	// However many pieces arrive, a call waits its turn; the end is always told.
	t.Run("not more often than its pace", func(t *testing.T) {
		calls := run(t, time.Hour, true)
		if len(calls) == 0 || len(calls) > 2 || calls[len(calls)-1][0] != int64(len(body)) {
			t.Fatalf("calls = %v, want the first piece and the end", calls)
		}
	})
}

func TestFetchBadStatus(t *testing.T) {
	for _, code := range []int{201, 206, 300, 304, 404, 500} {
		e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://"+fetchStorage+"/x")
			w.WriteHeader(code)
		})
		dst, dir := fetchDir(t)
		_, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(""), 1<<20, dst, "asset", nil)
		fetchWantCode(t, err, CodeDownload)
		fetchWantEmpty(t, dir)
		if n := len(e.requests()); n != 1 {
			t.Errorf("status %d: %d requests, want 1", code, n)
		}
	}
}

func TestFetchRedirectTable(t *testing.T) {
	const other = "https://example.com/tool.tar.gz"
	for _, tc := range []struct {
		name, first string
		hops        []string // the Location of each answer; then the file
		code        string   // "" = allowed
		asked       int
	}{
		{"github to its storage", fetchAsset, []string{"https://" + fetchStorage + "/x"}, "", 2},
		{"port 443 written out", fetchAsset, []string{"https://" + fetchStorage + ":443/x"}, "", 2},
		{"another spelling of an allowed host", fetchAsset, []string{"HTTPS://Release-Assets.GitHubUserContent.com./x"}, "", 2},
		{"the same host, a relative address", other, []string{"/moved"}, "", 2},
		{"three redirects", fetchAsset, []string{"/a", "/b", "https://" + fetchStorage + "/x"}, "", 4},
		{"a fourth redirect", fetchAsset, []string{"/a", "/b", "/c", "/d"}, CodeRedirect, 4},
		{"github to another host", fetchAsset, []string{"https://example.com/x"}, CodeRedirect, 1},
		{"github to its api", fetchAsset, []string{"https://api.github.com/x"}, CodeRedirect, 1},
		{"a host that ends like the allowed one", fetchAsset, []string{"https://evil" + fetchStorage + "/x"}, CodeRedirect, 1},
		{"a host that starts like the allowed one", fetchAsset, []string{"https://" + fetchStorage + ".example.com/x"}, CodeRedirect, 1},
		{"the allowed host as user info", fetchAsset, []string{"https://" + fetchStorage + "@example.com/x"}, CodeRedirect, 1},
		{"user info on the allowed host", fetchAsset, []string{"https://u:p@" + fetchStorage + "/x"}, CodeRedirect, 1},
		{"no scheme, another host", fetchAsset, []string{"//example.com/x"}, CodeRedirect, 1},
		{"http", fetchAsset, []string{"http://" + fetchStorage + "/x"}, CodeRedirect, 1},
		{"http on the same host", other, []string{"http://example.com/x"}, CodeRedirect, 1},
		{"another scheme", fetchAsset, []string{"file:///etc/hostname"}, CodeRedirect, 1},
		{"port 8443", fetchAsset, []string{"https://" + fetchStorage + ":8443/x"}, CodeRedirect, 1},
		{"an address", fetchAsset, []string{"https://127.0.0.1/x"}, CodeRedirect, 1},
		{"an IPv6 address", fetchAsset, []string{"https://[::1]/x"}, CodeRedirect, 1},
		{"no address", fetchAsset, []string{""}, CodeRedirect, 1},
		{"an address that cannot be read", fetchAsset, []string{"https://%zz/x"}, CodeRedirect, 1},
		{"another first host to another host", other, []string{"https://other.example.com/x"}, CodeRedirect, 1},
		{"another first host to github's storage", other, []string{"https://" + fetchStorage + "/x"}, CodeRedirect, 1},
		{"through the storage to another host", fetchAsset, []string{"https://" + fetchStorage + "/x", "https://example.com/x"}, CodeRedirect, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			var mu sync.Mutex
			e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if n < len(tc.hops) {
					if tc.hops[n] != "" {
						w.Header().Set("Location", tc.hops[n])
					}
					n++
					w.WriteHeader(http.StatusFound)
					return
				}
				fetchServeBody(w, r)
			})
			dst, dir := fetchDir(t)
			_, err := Fetch(context.Background(), e.d, tc.first, fetchSum(fetchTestBody), 1<<20, dst, "asset", nil)
			if tc.code == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				fetchWantCode(t, err, tc.code)
				fetchWantEmpty(t, dir)
			}
			if got := e.requests(); len(got) != tc.asked {
				t.Fatalf("requests = %q, want %d", got, tc.asked)
			}
		})
	}
}

func TestFetchRefusesAddress(t *testing.T) {
	e := newFetchEnv(t, fetchServeBody)
	for _, raw := range []string{
		"", "tool.tar.gz", "https:///x", "https:github.com/x", "http://github.com/x", "ftp://github.com/x",
		"https://github.com:8443/x", "https://github.com:80/x", "https://u@github.com/x", "https://u:p@github.com/x",
		"https://127.0.0.1/x", "https://127.1/x", "https://0x7f.1/x", "https://2130706433/x", "https://[::1]/x",
		"https://localhost/x", "https://github.com%00.example.com/x", "https://github.com/\x01?" + fetchMark,
	} {
		dst, dir := fetchDir(t)
		_, err := Fetch(context.Background(), e.d, raw, fetchSum(fetchTestBody), 1<<20, dst, "asset", nil)
		fetchWantCode(t, err, CodeAddress)
		fetchWantEmpty(t, dir)
	}
	if e.dials() != 0 {
		t.Fatalf("%d dials, want none", e.dials())
	}
}

func TestFetchRefusesPrivateAnswer(t *testing.T) {
	for _, ip := range []string{"10.0.0.5", "192.168.1.1", "172.16.0.1", "127.0.0.1", "169.254.169.254", "0.0.0.0",
		"100.64.0.7", "::1", "fd00::1", "fe80::1", "::ffff:127.0.0.1", "93.184.216.35"} {
		e := newFetchEnv(t, fetchServeBody)
		e.own = []netip.Addr{netip.MustParseAddr("93.184.216.35")} // this host's own
		e.answers["github.com"] = []netip.Addr{netip.MustParseAddr(ip)}
		dst, dir := fetchDir(t)
		_, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(fetchTestBody), 1<<20, dst, "asset", nil)
		fetchWantCode(t, err, CodeAddress)
		fetchWantEmpty(t, dir)
		if e.dials() != 0 {
			t.Errorf("%s: %d dials, want none", ip, e.dials())
		}
	}
	// A redirect is held to the same rule.
	e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://"+fetchStorage+"/x", http.StatusFound)
	})
	e.answers[fetchStorage] = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	dst, dir := fetchDir(t)
	_, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(fetchTestBody), 1<<20, dst, "asset", nil)
	fetchWantCode(t, err, CodeAddress)
	fetchWantEmpty(t, dir)
	if e.dials() != 1 {
		t.Errorf("%d dials, want the first host's only", e.dials())
	}
}

func TestFetchIgnoresProxyEnv(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	hit := make(chan struct{}, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
			select {
			case hit <- struct{}{}:
			default:
			}
		}
	}()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(k, "http://"+ln.Addr().String())
	}
	e := newFetchEnv(t, fetchServeBody)
	dst, _ := fetchDir(t)
	if _, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(fetchTestBody), 1<<20, dst, "asset", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-hit:
		t.Fatal("the proxy of the environment was used")
	default:
	}
	// net/http reads the proxy variables once per process, so the run above
	// could pass by luck. No proxy function at all cannot.
	if fetchClient("github.com", e.d, time.Second).Transport.(*http.Transport).Proxy != nil {
		t.Fatal("the client has a proxy function")
	}
}

func TestFetchErrorsHaveNoQuery(t *testing.T) {
	const q = "?sig=" + fetchMark
	raw := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			io.WriteString(c, answer)
			c.Close()
		}
	}
	redirect := func(to string) http.HandlerFunc {
		return raw("HTTP/1.1 302 Found\r\nLocation: " + to + "\r\nContent-Length: 0\r\n\r\n")
	}
	for name, tc := range map[string]struct {
		url string
		h   http.HandlerFunc
	}{
		"not found":                           {fetchAsset + q, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }},
		"closed":                              {fetchAsset + q, raw("")},
		"an answer that echoes it":            {fetchAsset + q, raw("GET " + fetchMark + "\r\n\r\n")},
		"a header that echoes it":             {fetchAsset + q, raw("HTTP/1.1 200 OK\r\n" + fetchMark + "\r\n\r\n")},
		"a status that echoes it":             {fetchAsset + q, raw("HTTP/1.1 404 " + fetchMark + "\r\nContent-Length: 0\r\n\r\n")},
		"a short body":                        {fetchAsset + q, raw("HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nx")},
		"a mismatch":                          {fetchAsset + q, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "x") }},
		"a bad address":                       {"https://github.com:x/" + q, fetchServeBody},
		"a refused scheme":                    {"http://github.com/" + q, fetchServeBody},
		"a refused redirect":                  {fetchAsset, redirect("https://example.com/" + q)},
		"a redirect to a host that echoes it": {fetchAsset + q, redirect("https://" + fetchMark + ".example.com/")},
		"a redirect in clear":                 {fetchAsset, redirect("http://" + fetchStorage + "/" + q)},
		"a redirect nobody can read":          {fetchAsset, redirect("https://%zz/" + q)},
		"a wrong certificate":                 {"https://not-in-the-certificate.example.net/" + q, fetchServeBody},
	} {
		t.Run(name, func(t *testing.T) {
			e := newFetchEnv(t, tc.h)
			dst, dir := fetchDir(t)
			_, err := Fetch(context.Background(), e.d, tc.url, fetchSum(fetchTestBody), 1<<20, dst, "asset", nil)
			var r *Refusal
			if !errors.As(err, &r) {
				t.Fatalf("err = %v, want a *Refusal", err)
			}
			if strings.Contains(err.Error(), fetchMark) {
				t.Fatalf("the error holds the query: %v", err)
			}
			fetchWantEmpty(t, dir)
		})
	}
}

// The file is always one Fetch made: what is there already, and anything
// outside the folder, stays as it is.
func TestFetchCreatesItsOwnFile(t *testing.T) {
	e := newFetchEnv(t, fetchServeBody)
	dst, dir := fetchDir(t)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "there"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"there", "link", "../out", outside} {
		_, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(fetchTestBody), 1<<20, dst, name, nil)
		fetchWantCode(t, err, CodeDownload)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "there")); err != nil || string(b) != "mine" {
		t.Fatalf("the file that was there = %q, %v", b, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "link")); err != nil {
		t.Fatalf("the link that was there: %v", err)
	}
	for _, p := range []string{outside, filepath.Join(filepath.Dir(dir), "out")} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: %v, want nothing there", p, err)
		}
	}
}

// A full disk is told as one: "try again" would not help.
func TestFetchSaveRefusal(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{&os.PathError{Op: "write", Path: "asset", Err: syscall.ENOSPC}, CodeDisk},
		{&os.PathError{Op: "write", Path: "asset", Err: syscall.EDQUOT}, CodeDisk},
		{fmt.Errorf("closing: %w", syscall.ENOSPC), CodeDisk},
		{&os.PathError{Op: "write", Path: "asset", Err: syscall.EIO}, CodeDownload},
		{os.ErrExist, CodeDownload},
	} {
		if r := fetchSaveRefusal(tc.err); r.Code != tc.code || !strings.Contains(r.Detail, tc.err.Error()) {
			t.Errorf("%v: refusal = %v, want code %q and the cause", tc.err, r, tc.code)
		}
	}
}

func TestFetchSaysWhenTheFileStays(t *testing.T) {
	e := newFetchEnv(t, fetchServeBody)
	dst, _ := fetchDir(t)
	// A closed folder handle can remove nothing; the open file still takes the
	// bytes.
	_, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum("another file"), 1<<20, dst, "asset",
		func(int64, int64) { dst.Close() })
	if r := fetchWantCode(t, err, CodeChecksum); !strings.Contains(r.Detail, "could not be removed") {
		t.Fatalf("detail = %q, want it to say the file is still there", r.Detail)
	}
}

// The time is for the download, not for each hop: three answers that
// are each in time do not add up to more of it.
func TestFetchOneDeadline(t *testing.T) {
	was := fetchTime
	fetchTime = time.Second
	t.Cleanup(func() { fetchTime = was })
	e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		if r.URL.Path != "/abc" {
			http.Redirect(w, r, map[string]string{"/a": "/ab", "/ab": "/abc"}[r.URL.Path], http.StatusFound)
			return
		}
		fetchServeBody(w, r)
	})
	dst, dir := fetchDir(t)
	_, err := Fetch(context.Background(), e.d, "https://example.com/a", fetchSum(fetchTestBody), 1<<20, dst, "asset", nil)
	fetchWantCode(t, err, CodeDownload)
	fetchWantEmpty(t, dir)
}

// What a server may send to fill the disk or the memory, over both protocols.
func TestFetchHostileAnswers(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(bytes.Repeat([]byte("a"), 1<<20))
	zw.Close()
	packed := gz.String()

	for _, http2 := range []bool{false, true} {
		major := 1
		if http2 {
			major = 2
		}
		env := func(t *testing.T, h http.HandlerFunc) *fetchEnv {
			return newFetchEnvProto(t, http2, func(w http.ResponseWriter, r *http.Request) {
				if r.ProtoMajor != major {
					t.Errorf("HTTP/%d, want %d", r.ProtoMajor, major)
				}
				h(w, r)
			})
		}
		// Kept as sent: the fingerprint and the limit are of those bytes.
		t.Run(fmt.Sprintf("HTTP%d compressed body", major), func(t *testing.T) {
			e := env(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Encoding", "gzip")
				io.WriteString(w, packed)
			})
			dst, dir := fetchDir(t)
			limit := int64(len(packed))
			if _, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(packed), limit, dst, "asset", nil); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(filepath.Join(dir, "asset")); err != nil || string(b) != packed {
				t.Fatalf("%d bytes saved, %v, want the %d sent", len(b), err, len(packed))
			}
		})
		t.Run(fmt.Sprintf("HTTP%d header flood", major), func(t *testing.T) {
			e := env(t, func(w http.ResponseWriter, r *http.Request) {
				for i := range 200 {
					w.Header().Set(fmt.Sprintf("X-Flood-%d", i), strings.Repeat("f", 1<<10))
				}
				fetchServeBody(w, r)
			})
			dst, dir := fetchDir(t)
			_, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(fetchTestBody), 1<<20, dst, "asset", nil)
			fetchWantCode(t, err, CodeDownload)
			fetchWantEmpty(t, dir)
		})
		t.Run(fmt.Sprintf("HTTP%d endless body", major), func(t *testing.T) {
			e := env(t, func(w http.ResponseWriter, r *http.Request) {
				for b := bytes.Repeat([]byte("e"), 4<<10); ; {
					if _, err := w.Write(b); err != nil {
						return
					}
				}
			})
			dst, dir := fetchDir(t)
			_, err := Fetch(context.Background(), e.d, fetchAsset, fetchSum(fetchTestBody), 64<<10, dst, "asset", nil)
			fetchWantCode(t, err, CodeTooLarge)
			fetchWantEmpty(t, dir)
		})
	}
}

func TestFetchCancelledKeepsNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "x")
		w.(http.Flusher).Flush()
		cancel()
		<-r.Context().Done()
	})
	dst, dir := fetchDir(t)
	_, err := Fetch(ctx, e.d, fetchAsset, fetchSum(fetchTestBody), 1<<20, dst, "asset", nil)
	fetchWantCode(t, err, CodeDownload)
	fetchWantEmpty(t, dir)
}

// A cancel can still read as a clean end: closing the connection tells the
// server first, and what it sends last can arrive before the close.
func TestFetchCopyStoppedReadsAsDownload(t *testing.T) {
	for _, declared := range []int64{-1, 1} {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		resp := &http.Response{Body: io.NopCloser(strings.NewReader("x")), ContentLength: declared}
		n, err := fetchCopy(ctx, io.Discard, resp, 1<<20)
		fetchWantCode(t, err, CodeDownload)
		if n != 0 || !strings.Contains(err.Error(), "stopped") {
			t.Errorf("declared %d: %d, %v", declared, n, err)
		}
	}
}

func TestPublishedGitHubAndLastModified(t *testing.T) {
	when := time.Date(2026, 11, 2, 3, 4, 5, 0, time.UTC)
	stamp := when.Format(time.RFC3339)
	// A real answer lists every asset after the date: 328 KB for one release
	// of OpenTofu, measured 2026-12-22.
	long := `{"tag_name":"v1","author":{"published_at":"2001-01-01T00:00:00Z"},"published_at":"` + stamp +
		`","assets":["` + strings.Repeat("a", 100<<10) + `"]}`
	for _, tc := range []struct {
		name, url string
		status    int
		body      string
		modified  string
		asked     string
		ok        bool
	}{
		{"github", fetchAsset, 200, long, "", "GET api.github.com/repos/o/r/releases/tags/v1.2.3", true},
		{"a tag with a slash", "https://github.com/o/r/releases/download/kustomize%2Fv5/k.tgz", 200, long, "",
			"GET api.github.com/repos/o/r/releases/tags/kustomize%2Fv5", true},
		{"a draft", fetchAsset, 200, `{"published_at":null}`, "", "GET api.github.com/repos/o/r/releases/tags/v1.2.3", false},
		{"no date", fetchAsset, 200, `{"tag_name":"v1"}`, "", "GET api.github.com/repos/o/r/releases/tags/v1.2.3", false},
		{"not a date", fetchAsset, 200, `{"published_at":"soon"}`, "", "GET api.github.com/repos/o/r/releases/tags/v1.2.3", false},
		{"not an object", fetchAsset, 200, `["published_at","` + stamp + `"]`, "", "GET api.github.com/repos/o/r/releases/tags/v1.2.3", false},
		{"a date past the limit", fetchAsset, 200, `{"a":"` + strings.Repeat("a", 64<<10) + `","published_at":"` + stamp + `"}`, "",
			"GET api.github.com/repos/o/r/releases/tags/v1.2.3", false},
		{"github says no", fetchAsset, 404, long, "", "GET api.github.com/repos/o/r/releases/tags/v1.2.3", false},
		{"github moved", fetchAsset, 302, long, "", "GET api.github.com/repos/o/r/releases/tags/v1.2.3", false},
		{"github, not a release file", "https://github.com/o/r/archive/x.tar.gz", 200, long, "", "", false},
		{"github, a tag that climbs", "https://github.com/o/r/releases/download/%2e%2e/x", 200, long, "", "", false},
		{"another host", "https://example.com/t.tgz", 200, "", when.Format(http.TimeFormat), "HEAD example.com/t.tgz", true},
		{"another host without a date", "https://example.com/t.tgz", 200, "", "", "HEAD example.com/t.tgz", false},
		{"another host says no", "https://example.com/t.tgz", 403, "", when.Format(http.TimeFormat), "HEAD example.com/t.tgz", false},
		{"a refused address", "http://example.com/t.tgz", 200, "", when.Format(http.TimeFormat), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.modified != "" {
					w.Header().Set("Last-Modified", tc.modified)
				}
				if tc.status == 302 {
					w.Header().Set("Location", "/elsewhere")
				}
				w.WriteHeader(tc.status)
				if r.Method != http.MethodHead {
					io.WriteString(w, tc.body)
				}
			})
			got, ok := Published(context.Background(), e.d, tc.url)
			if ok != tc.ok || (ok && !got.Equal(when)) || (!ok && !got.IsZero()) {
				t.Fatalf("published = %v, %v, want %v", got, ok, tc.ok)
			}
			if asked := strings.Join(e.requests(), ", "); asked != tc.asked {
				t.Fatalf("asked %q, want %q", asked, tc.asked)
			}
		})
	}
}

func TestFingerprintFromChecksums(t *testing.T) {
	const name = "tool.tar.gz"
	sum, sum2 := fetchSum("one"), fetchSum("two")
	for _, tc := range []struct {
		name, body, code string
	}{
		{"one match", fmt.Sprintf("%s  other\n%s  %s\n%s  %s.sig\n", sum2, strings.ToUpper(sum), name, sum2, name), ""},
		{"Windows line ends", sum2 + "  other\r\n" + sum + "  " + name + "\r\n", ""},
		{"more than a line end", sum + "  " + name + "\r\r\n", CodeChecksum},
		{"a binary mark", sum + " *" + name, ""},
		{"none", sum + "  other\n", CodeChecksum},
		{"a file in a folder", sum + "  dist/" + name + "\n", CodeChecksum},
		{"two", sum + "  " + name + "\n" + sum2 + "  " + name + "\n", CodeChecksum},
		{"the same line twice", sum + "  " + name + "\n" + sum + "  " + name + "\n", CodeChecksum},
		{"a bad line", sum + "  " + name + "\n" + name + ": " + sum + "\n", CodeChecksum},
		{"a short fingerprint", sum[:62] + "  " + name + "\n", CodeChecksum},
		{"not hex", "zz" + sum[2:] + "  " + name + "\n", CodeChecksum},
		{"too large", strings.Repeat("\n", 64<<10) + sum + "  " + name + "\n", CodeTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Host == "github.com" {
					http.Redirect(w, r, "https://"+fetchStorage+"/sums", http.StatusFound)
					return
				}
				io.WriteString(w, tc.body)
			})
			got, err := FingerprintFrom(context.Background(), e.d, "https://github.com/o/r/releases/download/v1/checksums.txt", name)
			if tc.code != "" {
				fetchWantCode(t, err, tc.code)
				if got != "" {
					t.Fatalf("fingerprint = %q beside an error", got)
				}
				return
			}
			if err != nil || got != sum {
				t.Fatalf("fingerprint = %q, %v, want %q", got, err, sum)
			}
		})
	}
	// The download rules hold here too.
	e := newFetchEnv(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://other.example.com/sums", http.StatusFound)
	})
	_, err := FingerprintFrom(context.Background(), e.d, "https://example.com/sums", name)
	fetchWantCode(t, err, CodeRedirect)
	_, err = FingerprintFrom(context.Background(), e.d, "https://example.com/sums", "")
	fetchWantCode(t, err, CodeChecksum)
}

// A panic on its way through Fetch is not an error Fetch sees, and the file must
// go all the same.
func TestFetchPanicKeepsNothing(t *testing.T) {
	e := newFetchEnv(t, fetchServeBody)
	root, dir := fetchDir(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("no panic")
			}
		}()
		Fetch(context.Background(), e.d, fetchAsset, fetchSum(fetchTestBody), 1<<20, root, "asset", func(int64, int64) { panic("a bug") })
	}()
	fetchWantEmpty(t, dir)
}

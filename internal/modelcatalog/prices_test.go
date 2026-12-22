package modelcatalog

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/analytics"
)

// t0 is after analytics.BuiltinReadAt, so a section read at t0 is not older than
// the built-in table.
var t0 = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)

// pageExcerpt is a short hand-made excerpt in the pricing page's format: ten
// rows that parse, so the parser accepts it.
func pageExcerpt() []byte {
	const header = "| Model | Base input tokens | 5m cache writes | 1h cache writes | Cache hits and refreshes | Output tokens |\n" +
		"| :---- | :---- | :---- | :---- | :---- | :---- |\n"
	rows := []string{
		"| Claude Fable 5.2 | $8 / MTok | $10 / MTok | $16 / MTok | $0.20 / MTok | $40 / MTok |",
		"| Claude Mythos 5.2 | $8 / MTok | $10 / MTok | $16 / MTok | $0.20 / MTok | $40 / MTok |",
		"| Claude Opus 5.6 | $4 / MTok | $5 / MTok | $8 / MTok | $0.20 / MTok | $20 / MTok |",
		"| Claude Opus 5.5 | $4 / MTok | $5 / MTok | $8 / MTok | $0.20 / MTok | $20 / MTok |",
		"| Claude Opus 4.1 | $15 / MTok | $18.75 / MTok | $30 / MTok | $1.50 / MTok | $75 / MTok |",
		"| Claude Sonnet 5.5 | $2 / MTok | $2.50 / MTok | $4 / MTok | $0.10 / MTok | $10 / MTok |",
		"| Claude Sonnet 5 | $2 / MTok | $2.50 / MTok | $4 / MTok | $0.20 / MTok | $10 / MTok |",
		"| Claude Sonnet 4.6 | $3 / MTok | $3.75 / MTok | $6 / MTok | $0.30 / MTok | $15 / MTok |",
		"| Claude Haiku 5.5 | $1 / MTok | $1.25 / MTok | $2 / MTok | $0.10 / MTok | $5 / MTok |",
		"| Claude Haiku 4.5 | $1 / MTok | $1.25 / MTok | $2 / MTok | $0.10 / MTok | $5 / MTok |",
	}
	return []byte("# Pricing\n\n## Model pricing\n\n" + header + strings.Join(rows, "\n") + "\n\nThe end.\n")
}

// pageServer answers every request with h and records the headers and the count
// of the requests it got.
type pageServer struct {
	*httptest.Server
	mu      sync.Mutex
	headers []http.Header
	count   atomic.Int32
}

func newPageServer(t *testing.T, h http.HandlerFunc) *pageServer {
	t.Helper()
	ps := &pageServer{}
	ps.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ps.count.Add(1)
		ps.mu.Lock()
		ps.headers = append(ps.headers, r.Header.Clone())
		ps.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(ps.Close)
	return ps
}

func servePage(body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }
}

func checkerAt(url string, client *http.Client) Checker {
	return Checker{Client: client, PricePageURL: url, Now: func() time.Time { return t0 }}
}

// goodPrev is a last good section: it must survive every failure unchanged.
func goodPrev(t *testing.T) Prices {
	t.Helper()
	es, err := analytics.ParsePricePage(pageExcerpt())
	if err != nil {
		t.Fatal(err)
	}
	return Prices{CheckedAt: t0.Add(-30 * time.Hour), State: ClassOK, ReadAt: t0.Add(-30 * time.Hour), Entries: es}
}

func TestCheckPricesOK(t *testing.T) {
	srv := newPageServer(t, servePage(pageExcerpt()))
	got := checkerAt(srv.URL, srv.Client()).CheckPrices(context.Background(), Prices{})
	if got.State != ClassOK || len(got.Entries) < 8 {
		t.Fatalf("got state %q with %d entries", got.State, len(got.Entries))
	}
	if !got.CheckedAt.Equal(t0) || !got.ReadAt.Equal(t0) {
		t.Errorf("CheckedAt %v ReadAt %v, want both %v", got.CheckedAt, got.ReadAt, t0)
	}
	if n := srv.count.Load(); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
	h := srv.headers[0]
	if v := h.Get("Authorization"); v != "" {
		t.Errorf("the request carried Authorization: %q", v)
	}
	if v := h.Get("Cookie"); v != "" {
		t.Errorf("the request carried Cookie: %q", v)
	}
}

// A client that carries a cookie jar is the caller's choice, but a price read
// never sends a cookie.
func TestCheckPricesIgnoresClientJar(t *testing.T) {
	srv := newPageServer(t, servePage(pageExcerpt()))
	jarClient := srv.Client()
	jarClient.Jar = cookieJarOf(t, srv.URL)
	got := checkerAt(srv.URL, jarClient).CheckPrices(context.Background(), Prices{})
	if got.State != ClassOK {
		t.Fatalf("state %q", got.State)
	}
	if v := srv.headers[0].Get("Cookie"); v != "" {
		t.Errorf("the request carried Cookie: %q", v)
	}
}

// byteCounter counts what the client reads from the body of every answer.
type byteCounter struct {
	rt http.RoundTripper
	n  atomic.Int64
}

type countingBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c countingBody) Read(p []byte) (int, error) {
	k, err := c.ReadCloser.Read(p)
	c.n.Add(int64(k))
	return k, err
}

func (b *byteCounter) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := b.rt.RoundTrip(r)
	if resp != nil {
		resp.Body = countingBody{resp.Body, &b.n}
	}
	return resp, err
}

func TestCheckPricesKeepsLastGood(t *testing.T) {
	other := newPageServer(t, servePage(pageExcerpt())) // a redirect target on another host
	big := []byte(string(pageExcerpt()) + strings.Repeat("x", 2<<20))
	cases := []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"status 500", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, ClassBadAnswer},
		{"status 403", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) }, ClassRefused},
		{"status 429", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }, ClassBadAnswer},
		{"status 401", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }, ClassRefused},
		{"status 404", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) }, ClassBadAnswer},
		{"html 200", servePage([]byte("<html><body>Sign in to the network</body></html>")), ClassFormatChanged},
		{"empty 200", servePage(nil), ClassFormatChanged},
		{"truncated page", servePage(pageExcerpt()[:300]), ClassFormatChanged},
		{"2 MiB body", servePage(big), ClassFormatChanged},
		{"redirect to another host", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/page.md", http.StatusFound)
		}, ClassBadAnswer},
		{"endless redirect on the same host", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, r.URL.Path+"x", http.StatusFound)
		}, ClassBadAnswer},
		// A complete page whose body is cut by the transport: never parsed.
		{"body cut short, even if what arrived is a whole page", func(w http.ResponseWriter, _ *http.Request) {
			page := pageExcerpt()
			w.Header().Set("Content-Length", strconv.Itoa(len(page)+1000))
			_, _ = w.Write(page)
		}, ClassBadAnswer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := other.count.Load()
			srv := newPageServer(t, tc.handler)
			prev := goodPrev(t)
			bc := &byteCounter{rt: srv.Client().Transport}
			client := srv.Client()
			client.Transport = bc
			got := checkerAt(srv.URL, client).CheckPrices(context.Background(), prev)
			assertKept(t, got, prev, tc.want)
			if bc.n.Load() > 1<<20 {
				t.Errorf("read %d bytes, more than 1 MiB", bc.n.Load())
			}
			if other.count.Load() != before {
				t.Errorf("the redirect to another host was followed")
			}
		})
	}
}

func TestCheckPricesConnectionRefused(t *testing.T) {
	srv := newPageServer(t, servePage(nil))
	url := srv.URL
	client := srv.Client()
	srv.Close()
	prev := goodPrev(t)
	got := checkerAt(url, client).CheckPrices(context.Background(), prev)
	assertKept(t, got, prev, ClassUnreachable)
}

func TestCheckPricesNilClient(t *testing.T) {
	// A nil Client must not panic a background goroutine.
	k := Checker{PricePageURL: "http://127.0.0.1:1/never", Now: func() time.Time { return t0 }}
	prev := goodPrev(t)
	assertKept(t, k.CheckPrices(context.Background(), prev), prev, ClassUnreachable)
}

func assertKept(t *testing.T, got, prev Prices, wantState string) {
	t.Helper()
	if got.State != wantState {
		t.Errorf("state %q, want %q", got.State, wantState)
	}
	if !got.CheckedAt.Equal(t0) {
		t.Errorf("CheckedAt %v, want %v", got.CheckedAt, t0)
	}
	if !got.ReadAt.Equal(prev.ReadAt) {
		t.Errorf("ReadAt %v, want the last good %v", got.ReadAt, prev.ReadAt)
	}
	if len(got.Entries) != len(prev.Entries) {
		t.Fatalf("%d entries, want the last good %d", len(got.Entries), len(prev.Entries))
	}
	for i := range prev.Entries {
		if got.Entries[i] != prev.Entries[i] {
			t.Errorf("entry %d changed: %+v, want %+v", i, got.Entries[i], prev.Entries[i])
		}
	}
}

// hopServer redirects /hop/N to /hop/N-1 (same host, same scheme) and serves the
// page at /hop/0.
func hopHandler(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/hop/"))
	if err != nil || n < 0 {
		http.NotFound(w, r)
		return
	}
	if n == 0 {
		_, _ = w.Write(pageExcerpt())
		return
	}
	http.Redirect(w, r, "/hop/"+strconv.Itoa(n-1), http.StatusFound)
}

func TestCheckPricesRedirects(t *testing.T) {
	srv := newPageServer(t, hopHandler)
	for hops := 1; hops <= 3; hops++ {
		got := checkerAt(srv.URL+"/hop/"+strconv.Itoa(hops), srv.Client()).CheckPrices(context.Background(), Prices{})
		if got.State != ClassOK || len(got.Entries) < 8 {
			t.Errorf("%d same-host redirects: state %q, want ok", hops, got.State)
		}
	}
	prev := goodPrev(t)
	got := checkerAt(srv.URL+"/hop/4", srv.Client()).CheckPrices(context.Background(), prev)
	assertKept(t, got, prev, ClassBadAnswer)
}

// recordSchemes notes the scheme of every request the client makes.
type recordSchemes struct {
	rt      http.RoundTripper
	mu      sync.Mutex
	schemes []string
}

func (r *recordSchemes) RoundTrip(q *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.schemes = append(r.schemes, q.URL.Scheme)
	r.mu.Unlock()
	return r.rt.RoundTrip(q)
}

// An https page that redirects to http on the same host must not be followed:
// the answer would travel in the clear.
func TestCheckPricesRefusesSchemeChange(t *testing.T) {
	var tls *httptest.Server
	tls = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+r.Host+"/plain", http.StatusFound)
	}))
	t.Cleanup(tls.Close)
	rec := &recordSchemes{rt: tls.Client().Transport}
	client := tls.Client()
	client.Transport = rec
	prev := goodPrev(t)
	got := checkerAt(tls.URL, client).CheckPrices(context.Background(), prev)
	assertKept(t, got, prev, ClassBadAnswer)
	if len(rec.schemes) != 1 || rec.schemes[0] != "https" {
		t.Errorf("requests made over %v, want only one https request", rec.schemes)
	}
}

func TestSameHostRedirectPolicy(t *testing.T) {
	mk := func(u string) *http.Request { r, _ := http.NewRequest(http.MethodGet, u, nil); return r }
	first := mk("https://example.test/a")
	cases := []struct {
		to   string
		want bool // followed
	}{
		{"https://example.test/b", true},
		{"http://example.test/b", false},
		{"https://other.test/b", false},
		{"https://example.test:8443/b", false},
	}
	for _, tc := range cases {
		followed := sameHostRedirect(mk(tc.to), []*http.Request{first}) == nil
		if followed != tc.want {
			t.Errorf("redirect to %s followed = %v, want %v", tc.to, followed, tc.want)
		}
	}
}

// The limit holds for a client that has no timeout of its own.
func TestCheckPricesTimeoutHoldsForAnyClient(t *testing.T) {
	release := make(chan struct{})
	srv := newPageServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	t.Cleanup(func() { close(release) })
	client := srv.Client()
	client.Timeout = 0
	k := checkerAt(srv.URL, client)
	k.timeout = 100 * time.Millisecond
	prev := goodPrev(t)
	start := time.Now()
	got := k.CheckPrices(context.Background(), prev)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
	assertKept(t, got, prev, ClassUnreachable)
}

func TestCheckPricesDefaultTimeoutIsTenSeconds(t *testing.T) {
	if requestTimeout != 10*time.Second || NewChecker().Client.Timeout != 10*time.Second {
		t.Errorf("requestTimeout %v, client timeout %v", requestTimeout, NewChecker().Client.Timeout)
	}
}

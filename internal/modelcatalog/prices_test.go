package modelcatalog

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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
		{"body cut short", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100000")
			_, _ = w.Write([]byte("# Pricing"))
		}, ClassUnreachable},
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

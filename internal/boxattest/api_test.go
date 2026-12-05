package boxattest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func kindOf(t *testing.T, err error) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v is not *Error", err)
	}
	return e
}

func TestFetchSendsNoCredential(t *testing.T) {
	t.Setenv("GH_TOKEN", "x")
	t.Setenv("GITHUB_TOKEN", "x")
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		w.Write([]byte(`{"attestations":[{"bundle":{"a":1}}]}`))
	}))
	defer srv.Close()
	if _, err := fetchBundles(context.Background(), srv.Client(), srv.URL, testDigest); err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("no request")
	}
	if v, ok := got.Header["Authorization"]; ok {
		t.Errorf("Authorization header sent: %v", v)
	}
	for k, want := range map[string]string{
		"Accept":               "application/vnd.github+json",
		"X-GitHub-Api-Version": "2022-11-28",
		"User-Agent":           "culibox-image-verify",
	} {
		if g := got.Header.Get(k); g != want {
			t.Errorf("%s = %q, want %q", k, g, want)
		}
	}
	if want := "/repos/culiops/culibox/attestations/" + testDigest; got.URL.Path != want {
		t.Errorf("path = %q, want %q", got.URL.Path, want)
	}
	if got.URL.RawQuery != "per_page=100" {
		t.Errorf("query = %q", got.URL.RawQuery)
	}
}

func TestFetchClassifiesStatus(t *testing.T) {
	tests := []struct {
		name   string
		h      http.HandlerFunc
		kind   Kind
		reset  time.Time
		wantIn string
	}{
		{"404", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }, NoAttestation, time.Time{}, ""},
		{"rate limit 403", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "1796300000")
			w.WriteHeader(403)
		}, RateLimited, time.Unix(1796300000, 0), ""},
		{"429", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }, RateLimited, time.Time{}, ""},
		{"403 plain", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }, Unexpected, time.Time{}, "403"},
		{"500", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }, Unexpected, time.Time{}, "500"},
		{"empty list", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"attestations":[]}`)) }, NoAttestation, time.Time{}, ""},
		{"not json", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`<html>`)) }, Unexpected, time.Time{}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.h)
			defer srv.Close()
			_, err := fetchBundles(context.Background(), srv.Client(), srv.URL, testDigest)
			e := kindOf(t, err)
			if e.Kind != tc.kind {
				t.Fatalf("kind = %q (%v), want %q", e.Kind, err, tc.kind)
			}
			if !e.Reset.Equal(tc.reset) {
				t.Errorf("Reset = %v, want %v", e.Reset, tc.reset)
			}
			if tc.wantIn != "" && !strings.Contains(err.Error(), tc.wantIn) {
				t.Errorf("error %q lacks %q", err, tc.wantIn)
			}
			if !strings.HasPrefix(err.Error(), string(tc.kind)+": ") {
				t.Errorf("error %q lacks the kind prefix", err)
			}
		})
	}

	t.Run("unreachable", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		u, _ := url.Parse(srv.URL)
		client := srv.Client()
		srv.Close()
		_, err := fetchBundles(context.Background(), client, srv.URL, testDigest)
		e := kindOf(t, err)
		if e.Kind != Unreachable {
			t.Fatalf("kind = %q (%v)", e.Kind, err)
		}
		if e.Host != u.Host {
			t.Errorf("Host = %q, want %q", e.Host, u.Host)
		}
		if !strings.Contains(err.Error(), `"`+u.Host+`"`) {
			t.Errorf("error %q does not quote the host", err)
		}
		if e.Unwrap() == nil {
			t.Error("Unwrap is nil")
		}
	})
}

// bodyOfSize is a valid attestations answer, with one inline bundle, of exactly n
// bytes: without the cap it would yield that bundle.
func bodyOfSize(n int) string {
	const head, tail = `{"attestations":[{"bundle":{"p":"`, `"}}]}`
	return head + strings.Repeat("a", n-len(head)-len(tail)) + tail
}

func TestFetchCapsBody(t *testing.T) {
	serve := func(body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(body))
		}))
	}

	over := serve(bodyOfSize(4<<20 + 1))
	defer over.Close()
	_, err := fetchBundles(context.Background(), over.Client(), over.URL, testDigest)
	e := kindOf(t, err)
	if e.Kind != Unexpected || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("over the cap: %v, want unexpected: ... too large", err)
	}

	exact := serve(bodyOfSize(4 << 20))
	defer exact.Close()
	got, err := fetchBundles(context.Background(), exact.Client(), exact.URL, testDigest)
	if err != nil {
		t.Fatalf("exactly at the cap: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("exactly at the cap: got %d bundles, want 1", len(got))
	}
}

func TestFetchInlineBundlesOnly(t *testing.T) {
	var bundleURLHit atomic.Int32
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/bundle/") {
			bundleURLHit.Add(1)
			return
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()

	body = `{"attestations":[{"bundle":null,"bundle_url":"` + srv.URL + `/bundle/1"}]}`
	_, err := fetchBundles(context.Background(), srv.Client(), srv.URL, testDigest)
	if e := kindOf(t, err); e.Kind != NoAttestation {
		t.Fatalf("kind = %q (%v)", e.Kind, err)
	}
	if n := bundleURLHit.Load(); n != 0 {
		t.Errorf("bundle_url requested %d times", n)
	}

	body = `{"attestations":[{"bundle":{"n":1}},{"bundle":{"n":2},"bundle_url":"` + srv.URL + `/bundle/2"}]}`
	got, err := fetchBundles(context.Background(), srv.Client(), srv.URL, testDigest)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d bundles, want 2", len(got))
	}
	var m map[string]int
	if err := json.Unmarshal(got[1], &m); err != nil || m["n"] != 2 {
		t.Errorf("second bundle = %s", got[1])
	}
	if n := bundleURLHit.Load(); n != 0 {
		t.Errorf("bundle_url requested %d times", n)
	}
}

func TestFetchRefusesBadDigest(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	for _, d := range []string{
		"sha256:XYZ",
		"sha256:" + strings.Repeat("a", 63),
		"sha256:" + strings.Repeat("a", 65),
		"sha256:" + strings.Repeat("A", 64),
		"sha512:" + strings.Repeat("a", 64),
		"sha256:" + strings.Repeat("a", 63) + "/",
		"",
	} {
		_, err := fetchBundles(context.Background(), srv.Client(), srv.URL, d)
		if e := kindOf(t, err); e.Kind != Unexpected {
			t.Errorf("%q: kind = %q", d, e.Kind)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("server saw %d requests", n)
	}
}

func TestErrorFormat(t *testing.T) {
	cases := []struct {
		e    *Error
		want string
	}{
		{&Error{Kind: Unreachable, Host: "api.github.com:443", Err: errors.New("dial")}, `unreachable: cannot reach "api.github.com:443"`},
		{&Error{Kind: RateLimited, Reset: time.Unix(1796300000, 0)}, "rate-limited: "},
		{&Error{Kind: RateLimited}, "rate-limited: GitHub rate limit reached"},
		{&Error{Kind: NoAttestation}, "no-attestation: "},
		{&Error{Kind: Invalid, Err: errors.New("bad sig")}, "invalid: bad sig"},
	}
	for _, c := range cases {
		if got := c.e.Error(); !strings.HasPrefix(got, c.want) {
			t.Errorf("Error() = %q, want prefix %q", got, c.want)
		}
	}
	inner := errors.New("x")
	if !errors.Is(&Error{Kind: Invalid, Err: inner}, inner) {
		t.Error("Unwrap does not expose Err")
	}
}

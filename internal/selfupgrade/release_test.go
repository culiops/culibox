package selfupgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
)

const testDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type fakeAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type fakeRelease struct {
	Tag        string      `json:"tag_name"`
	Draft      bool        `json:"draft"`
	Prerelease bool        `json:"prerelease"`
	HTMLURL    string      `json:"html_url"`
	Published  string      `json:"published_at"`
	Assets     []fakeAsset `json:"assets"`
}

func dl(tag, name string) string {
	return "https://github.com/culiops/culibox/releases/download/" + tag + "/" + name
}

func goodRelease() fakeRelease {
	tag := "v0.62.0"
	return fakeRelease{
		Tag:       tag,
		HTMLURL:   "https://github.com/culiops/culibox/releases/tag/" + tag,
		Published: "2026-12-01T10:00:00Z",
		Assets: []fakeAsset{
			{"culibox_0.62.0_darwin_arm64.tar.gz", dl(tag, "culibox_0.62.0_darwin_arm64.tar.gz"), testDigest, 111},
			{"culibox_0.62.0_linux_amd64.tar.gz", dl(tag, "culibox_0.62.0_linux_amd64.tar.gz"), testDigest, 222},
			{"SHA256SUMS", dl(tag, "SHA256SUMS"), testDigest, 333},
		},
	}
}

func serveBody(t *testing.T, status int, hdr map[string]string, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/culiops/culibox/releases/latest" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept = %q", got)
		}
		for k, v := range hdr {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func serveRelease(t *testing.T, r fakeRelease) *httptest.Server {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return serveBody(t, 200, nil, b)
}

func wantKind(t *testing.T, err error, k Kind) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if e.Kind != k {
		t.Fatalf("Kind = %q, want %q (err %v)", e.Kind, k, err)
	}
}

func TestAssetName(t *testing.T) {
	if got := AssetName("v0.62.0", "linux", "amd64"); got != "culibox_0.62.0_linux_amd64.tar.gz" {
		t.Fatalf("AssetName = %q", got)
	}
}

func TestLatestOK(t *testing.T) {
	srv := serveRelease(t, goodRelease())
	rel, err := Latest(context.Background(), srv.Client(), srv.URL, "linux", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Tag != "v0.62.0" {
		t.Errorf("Tag = %q", rel.Tag)
	}
	if rel.NotesURL != "https://github.com/culiops/culibox/releases/tag/v0.62.0" {
		t.Errorf("NotesURL = %q", rel.NotesURL)
	}
	if rel.PublishedMs != 1796119200000 {
		t.Errorf("PublishedMs = %d", rel.PublishedMs)
	}
	want := Asset{"culibox_0.62.0_linux_amd64.tar.gz", dl("v0.62.0", "culibox_0.62.0_linux_amd64.tar.gz"), testDigest, 222}
	if rel.Tarball != want {
		t.Errorf("Tarball = %+v, want %+v", rel.Tarball, want)
	}
	wantSums := Asset{"SHA256SUMS", dl("v0.62.0", "SHA256SUMS"), testDigest, 333}
	if rel.Sums != wantSums {
		t.Errorf("Sums = %+v, want %+v", rel.Sums, wantSums)
	}
	rel, err = Latest(context.Background(), srv.Client(), srv.URL+"/", "darwin", "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Tarball.Name != "culibox_0.62.0_darwin_arm64.tar.gz" {
		t.Errorf("darwin Tarball = %q", rel.Tarball.Name)
	}
}

func TestLatestDropsForeignNotesURL(t *testing.T) {
	for _, u := range []string{
		"https://evil.example/culiops/culibox/releases/tag/v0.62.0",
		"http://github.com/culiops/culibox/releases/tag/v0.62.0",
		"https://github.com/culiops/culibox/releases/../../evil",
		"javascript:alert(1)",
		"https://github.com/culiops/culibox/releases/tag/v0.62.0\nx",
		"",
	} {
		r := goodRelease()
		r.HTMLURL = u
		srv := serveRelease(t, r)
		rel, err := Latest(context.Background(), srv.Client(), srv.URL, "linux", "amd64")
		if err != nil {
			t.Fatalf("%q: %v", u, err)
		}
		if rel.NotesURL != "" {
			t.Errorf("NotesURL for %q = %q, want empty", u, rel.NotesURL)
		}
	}
}

func TestLatestRefuses(t *testing.T) {
	cases := []struct {
		name string
		mod  func(r *fakeRelease)
	}{
		{"draft", func(r *fakeRelease) { r.Draft = true }},
		{"prerelease", func(r *fakeRelease) { r.Prerelease = true }},
		{"tag v0.62", func(r *fakeRelease) { r.Tag = "v0.62" }},
		{"tag with suffix", func(r *fakeRelease) { r.Tag = "v0.62.0-rc1" }},
		{"no tarball for platform", func(r *fakeRelease) {
			r.Assets = r.Assets[:0:0]
			r.Assets = append(r.Assets, goodRelease().Assets[0], goodRelease().Assets[2])
		}},
		{"no SHA256SUMS", func(r *fakeRelease) { r.Assets = r.Assets[:2] }},
		{"tarball digest not sha256", func(r *fakeRelease) { r.Assets[1].Digest = "sha1:abcdef" }},
		{"tarball digest empty", func(r *fakeRelease) { r.Assets[1].Digest = "" }},
		{"tarball digest short", func(r *fakeRelease) { r.Assets[1].Digest = testDigest[:len(testDigest)-1] }},
		{"tarball digest uppercase", func(r *fakeRelease) { r.Assets[1].Digest = strings.ToUpper(testDigest) }},
		{"sums digest bad", func(r *fakeRelease) { r.Assets[2].Digest = "sha256:zz" }},
		{"tarball url on another host", func(r *fakeRelease) {
			r.Assets[1].URL = "https://evil.example/culiops/culibox/releases/download/v0.62.0/" + r.Assets[1].Name
		}},
		{"tarball url over http", func(r *fakeRelease) {
			r.Assets[1].URL = "http://github.com/culiops/culibox/releases/download/v0.62.0/" + r.Assets[1].Name
		}},
		{"tarball url for another tag", func(r *fakeRelease) { r.Assets[1].URL = dl("v0.61.0", r.Assets[1].Name) }},
		{"tarball url for another repo", func(r *fakeRelease) {
			r.Assets[1].URL = "https://github.com/other/culibox/releases/download/v0.62.0/" + r.Assets[1].Name
		}},
		{"tarball url name differs", func(r *fakeRelease) { r.Assets[1].URL = dl("v0.62.0", "other.tar.gz") }},
		{"sums url on another host", func(r *fakeRelease) { r.Assets[2].URL = "https://evil.example/SHA256SUMS" }},
		{"duplicate SHA256SUMS", func(r *fakeRelease) { r.Assets = append(r.Assets, r.Assets[2]) }},
		{"duplicate tarball", func(r *fakeRelease) { r.Assets = append(r.Assets, r.Assets[1]) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := goodRelease()
			tc.mod(&r)
			srv := serveRelease(t, r)
			_, err := Latest(context.Background(), srv.Client(), srv.URL, "linux", "amd64")
			wantKind(t, err, BadRelease)
		})
	}
}

func TestLatestRefusesBadBodies(t *testing.T) {
	// A fully valid release padded past the cap: only the cap can refuse it.
	good := mustJSON(t, goodRelease())
	big := append(append([]byte{}, good[:len(good)-1]...), []byte(`,"pad":"`+strings.Repeat("a", maxReleaseJSON)+`"}`)...)
	if _, err := pick(good, "linux", "amd64"); err != nil {
		t.Fatalf("the base release must be valid: %v", err)
	}
	if _, err := pick(big, "linux", "amd64"); err != nil {
		t.Fatalf("the padded release must be valid apart from its size: %v", err)
	}
	exact := make([]byte, 0, maxReleaseJSON)
	exact = append(exact, `{"tag_name":"v0.62.0","draft":true,"pad":"`...)
	exact = append(exact, strings.Repeat("a", maxReleaseJSON-len(exact)-2)...)
	exact = append(exact, `"}`...)
	if len(exact) != maxReleaseJSON {
		t.Fatalf("test body is %d bytes", len(exact))
	}
	cases := map[string][]byte{
		"over the cap":     big,
		"not json":         []byte("<html>"),
		"empty":            nil,
		"json array":       []byte("[]"),
		"trailing garbage": append(mustJSON(t, goodRelease()), []byte(" {}")...),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			srv := serveBody(t, 200, nil, body)
			_, err := Latest(context.Background(), srv.Client(), srv.URL, "linux", "amd64")
			wantKind(t, err, BadRelease)
		})
	}
	// The over-cap case is refused for its size, not for anything else.
	srvBig := serveBody(t, 200, nil, big)
	_, errBig := Latest(context.Background(), srvBig.Client(), srvBig.URL, "linux", "amd64")
	wantKind(t, errBig, BadRelease)
	if errBig == nil || !strings.Contains(errBig.Error(), "larger than") {
		t.Errorf("over-cap error = %v, want the cap's \"larger than\" text", errBig)
	}
	// A body of exactly the cap is read in full, so the draft flag in it is what
	// refuses it (not the size).
	srv := serveBody(t, 200, nil, exact)
	_, err := Latest(context.Background(), srv.Client(), srv.URL, "linux", "amd64")
	wantKind(t, err, BadRelease)
	if err != nil && strings.Contains(err.Error(), "larger") {
		t.Errorf("a body of exactly the cap was refused as too large: %v", err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestLatestRateLimited(t *testing.T) {
	for _, status := range []int{403, 429} {
		srv := serveBody(t, status, map[string]string{"X-RateLimit-Remaining": "0"}, []byte(`{"message":"rate limit"}`))
		_, err := Latest(context.Background(), srv.Client(), srv.URL, "linux", "amd64")
		wantKind(t, err, RateLimited)
	}
}

func TestLatestOtherStatusesAreUnreachable(t *testing.T) {
	for _, tc := range []struct {
		status int
		hdr    map[string]string
	}{
		{403, nil},
		{403, map[string]string{"X-RateLimit-Remaining": "12"}},
		{404, nil},
		{500, nil},
		{503, nil},
		{204, nil},
	} {
		srv := serveBody(t, tc.status, tc.hdr, []byte(`{"message":"no"}`))
		_, err := Latest(context.Background(), srv.Client(), srv.URL, "linux", "amd64")
		wantKind(t, err, Unreachable)
	}
}

func TestLatestUnreachable(t *testing.T) {
	srv := serveRelease(t, goodRelease())
	srv.Close()
	_, err := Latest(context.Background(), srv.Client(), srv.URL, "linux", "amd64")
	wantKind(t, err, Unreachable)
}

func TestLatestCanceledContextIsUnreachable(t *testing.T) {
	srv := serveRelease(t, goodRelease())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Latest(ctx, srv.Client(), srv.URL, "linux", "amd64")
	wantKind(t, err, Unreachable)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err does not wrap context.Canceled: %v", err)
	}
}

func TestLatestNilClientAndBadAPI(t *testing.T) {
	_, err := Latest(context.Background(), nil, "http://\x7f", "linux", "amd64")
	if err == nil {
		t.Fatal("want an error for a bad API URL")
	}
	wantKind(t, err, Unexpected)
}

func TestErrorTextIsBounded(t *testing.T) {
	e := &Error{Kind: BadRelease, Err: fmt.Errorf("%s\nline2\x1b[31m", strings.Repeat("x", 500))}
	msg := e.Error()
	if strings.ContainsAny(msg, "\n\x1b") {
		t.Errorf("message holds a control character: %q", msg)
	}
	if n := len([]rune(msg)); n > len("bad-release: ")+maxErrRunes {
		t.Errorf("message is %d runes", n)
	}
	if got := (&Error{Kind: Stale}).Error(); got != "stale" {
		t.Errorf("no-cause message = %q", got)
	}
	inner := errors.New("inner")
	if !errors.Is(&Error{Kind: Download, Err: inner}, inner) {
		t.Error("Unwrap does not reach the cause")
	}
}

// TestPlainURLRefusesUnicodeControls: the notes link is shown on the page, so a
// rune that does not print (a line separator) or that reorders text (a bidi
// override or isolate) makes it not plain, as an ASCII control or a space does.
func TestPlainURLRefusesUnicodeControls(t *testing.T) {
	base := "https://github.com/culiops/culibox/releases/tag/v0.62.0"
	if !plainURL(base) || !validNotesURL(base) {
		t.Fatalf("plainURL(%q) = false", base)
	}
	for _, bad := range []string{"\u2028", "\u2029", "\u202e", "\u202a", "\u2066", "\u2069", "\u200e", "\u200f", "\u061c", "\u00a0", "\u3000", "\u0085", " ", "\t", "\x7f", "/../x"} {
		u := base + bad
		if plainURL(u) || validNotesURL(u) {
			t.Errorf("plainURL(%q) = true", u)
		}
	}
	r := goodRelease()
	r.HTMLURL = base + "\u202e"
	srv := serveRelease(t, r)
	rel, err := Latest(context.Background(), srv.Client(), srv.URL, "linux", "amd64")
	if err != nil || rel.NotesURL != "" {
		t.Fatalf("NotesURL with a bidi override = %q, %v", rel.NotesURL, err)
	}
}

// TestUnderlyingDropsURLAndPath: a *url.Error carries the request URL (a signed
// release-assets URL can be longer than the message bound), a *os.PathError the
// path; underlying keeps the cause only.
func TestUnderlyingDropsURLAndPath(t *testing.T) {
	cause := errors.New("connection reset by peer")
	long := "https://release-assets.githubusercontent.com/x?X-Amz-Signature=" + strings.Repeat("a", 400)
	if got := underlying(&url.Error{Op: "Get", URL: long, Err: cause}); got != cause {
		t.Errorf("underlying(url.Error) = %v", got)
	}
	pe := &os.PathError{Op: "open", Path: "/x/y", Err: syscall.ENOSPC}
	if got := underlying(&url.Error{Op: "Get", URL: long, Err: pe}); got != syscall.ENOSPC {
		t.Errorf("underlying(url.Error(PathError)) = %v", got)
	}
	if got := underlying(pe); got != syscall.ENOSPC {
		t.Errorf("underlying(PathError) = %v", got)
	}
	if got := underlying(cause); got != cause {
		t.Errorf("underlying(plain) = %v", got)
	}
}

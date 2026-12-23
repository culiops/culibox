package toolstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/hostmatch"
)

const (
	// fetchMaxRedirects is how many redirects one download follows.
	fetchMaxRedirects = 3
	// fetchSmallBytes caps a checksums file and what is read of a release's
	// description.
	fetchSmallBytes = 64 << 10
	// fetchSmallTime bounds reading either, redirects included.
	fetchSmallTime = 30 * time.Second
)

// fetchRedirects names the other hosts a download may be sent on to, by the host
// of the address it started from. Any other redirect stays on its first host.
// GitHub's was measured on 2026-12-11 and again on 2026-12-22.
var fetchRedirects = map[string][]string{
	"github.com": {"release-assets.githubusercontent.com"},
}

// fetchClient makes the client for one host. A variable so a test can trust its
// own certificate.
var fetchClient = egress.PinnedClient

// fetchTime bounds one whole download, redirects and body together. A variable so
// a test can shorten it.
var fetchTime = DefaultLimits().JobTime

// fetchProgressEvery is the shortest time between two progress calls. A variable
// so a test can change it.
var fetchProgressEvery = 250 * time.Millisecond

// FetchResult is a download that matched its fingerprint.
type FetchResult struct {
	Size   int64
	SHA256 string // 64 lower-case hex digits
}

// Fetch downloads rawURL into dst/name, a new file only this user can read, and
// returns only once its sha256 is wantSHA. On any error the file is removed, or
// the detail says why it could not be. An error is always a *Refusal with the
// code address, redirect, download, too_large, disk or checksum, and never holds
// the query of an address: a signed one carries its key there. A ctx that ended
// reads as download, so a caller that tells a timeout from a cancel asks its ctx.
//
// progress, when not nil, is told how many bytes are saved and how many the server
// declared (0 when it did not say): at the first bytes, then a few times a second,
// and once all are there. The download waits for it, so it must return at once.
func Fetch(ctx context.Context, d egress.PinnedDialer, rawURL, wantSHA string, limit int64, dst *os.Root, name string, progress func(done, total int64)) (res FetchResult, err error) {
	if !fetchIsSHA256(wantSHA) {
		return FetchResult{}, &Refusal{Code: CodeChecksum, Detail: "the fingerprint is not 64 hex digits"}
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTime)
	defer cancel()
	resp, err := fetchOpen(ctx, d, http.MethodGet, rawURL, fetchMaxRedirects)
	if err != nil {
		return FetchResult{}, err
	}
	defer resp.Body.Close()
	if err := fetchDeclared(resp, limit); err != nil {
		return FetchResult{}, err
	}
	f, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return FetchResult{}, fetchSaveRefusal(err)
	}
	// Not "err != nil": a panic on its way through here has set no error.
	keep := false
	defer func() {
		if keep {
			return
		}
		f.Close()
		var r *Refusal
		if rmErr := dst.Remove(name); rmErr != nil && errors.As(err, &r) {
			r.Detail += "; the file could not be removed: " + rmErr.Error()
		}
	}()
	h := sha256.New()
	p := &fetchProgress{tell: progress, total: max(resp.ContentLength, 0)}
	n, err := fetchCopy(ctx, io.MultiWriter(f, h, p), resp, limit)
	if err != nil {
		return FetchResult{}, err
	}
	p.flush()
	if err := f.Close(); err != nil {
		return FetchResult{}, fetchSaveRefusal(err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, wantSHA) {
		return FetchResult{}, &Refusal{Code: CodeChecksum, Detail: "the file's fingerprint is " + got}
	}
	keep = true
	return FetchResult{Size: n, SHA256: got}, nil
}

// Published is when the file at rawURL was published: the release's date for a
// GitHub release file, and what the server says of the file for any other host.
// It is a fact to show, never a check, so every failure is just "not known".
func Published(ctx context.Context, d egress.PinnedDialer, rawURL string) (time.Time, bool) {
	u, ok := fetchParse(rawURL)
	if !ok {
		return time.Time{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, fetchSmallTime)
	defer cancel()
	if u.Host != "github.com" {
		resp, err := fetchOpen(ctx, d, http.MethodHead, rawURL, fetchMaxRedirects)
		if err != nil {
			return time.Time{}, false
		}
		resp.Body.Close()
		t, err := http.ParseTime(resp.Header.Get("Last-Modified"))
		if err != nil {
			return time.Time{}, false
		}
		return t, true
	}
	api, ok := fetchReleaseAPI(u)
	if !ok {
		return time.Time{}, false
	}
	resp, err := fetchOpen(ctx, d, http.MethodGet, api, 0)
	if err != nil {
		return time.Time{}, false
	}
	defer resp.Body.Close()
	return fetchReleaseDate(io.LimitReader(resp.Body, fetchSmallBytes))
}

// FingerprintFrom reads the checksums file at checksumsURL, under the rules of
// Fetch, and returns the sha256 it lists for assetName. A line is
// "<64 hex><space><space or *><name>". Exactly one must name the file, and a line
// that mentions the file in any other shape is a refusal, not a guess.
func FingerprintFrom(ctx context.Context, d egress.PinnedDialer, checksumsURL, assetName string) (string, error) {
	if assetName == "" {
		return "", &Refusal{Code: CodeChecksum, Detail: "no file name to look for"}
	}
	ctx, cancel := context.WithTimeout(ctx, fetchSmallTime)
	defer cancel()
	resp, err := fetchOpen(ctx, d, http.MethodGet, checksumsURL, fetchMaxRedirects)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if err := fetchDeclared(resp, fetchSmallBytes); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if _, err := fetchCopy(ctx, &buf, resp, fetchSmallBytes); err != nil {
		return "", err
	}
	found, count := "", 0
	for _, line := range strings.Split(buf.String(), "\n") {
		line = strings.TrimSuffix(line, "\r") // a file made on Windows
		if len(line) > 66 && fetchIsSHA256(line[:64]) && line[64] == ' ' && (line[65] == ' ' || line[65] == '*') {
			if line[66:] == assetName {
				found = strings.ToLower(line[:64])
				count++
			}
			continue
		}
		if strings.Contains(line, assetName) {
			return "", &Refusal{Code: CodeChecksum, Detail: "the checksums file has a line for this file that cannot be read"}
		}
	}
	if count != 1 {
		return "", &Refusal{Code: CodeChecksum, Detail: fmt.Sprintf("the checksums file lists this file %d times, want once", count)}
	}
	return found, nil
}

// fetchOpen asks for rawURL and follows at most hops redirects, each only to a
// host the first one may send to. A pinned client serves one host and never
// follows a redirect itself, so every hop is checked here and gets its own. The
// caller bounds ctx, and closes the body of the answer, which is always a 200.
func fetchOpen(ctx context.Context, d egress.PinnedDialer, method, rawURL string, hops int) (*http.Response, error) {
	u, ok := fetchParse(rawURL)
	if !ok {
		return nil, &Refusal{Code: CodeAddress, Detail: "not an https address on port 443 of a public host name"}
	}
	first := u.Host
	for hop := 0; ; hop++ {
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, &Refusal{Code: CodeAddress, Detail: "the address cannot be asked"}
		}
		// The fingerprint is of the file as published, so nothing may decode it
		// on the way.
		req.Header.Set("Accept-Encoding", "identity")
		// One request per client: no connection is worth keeping.
		req.Close = true
		// Not Do: it reads the Location header itself, and one it cannot read
		// becomes an error that quotes it.
		resp, err := fetchClient(u.Host, d, 0).Transport.RoundTrip(req)
		if err != nil {
			return nil, fetchFailed(u.Host, err)
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
			http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		default:
			return nil, &Refusal{Code: CodeDownload, Detail: fmt.Sprintf("%s answered HTTP %d", u.Host, resp.StatusCode)}
		}
		if hop >= hops {
			return nil, &Refusal{Code: CodeRedirect, Detail: fmt.Sprintf("%s redirected again after %d redirects", u.Host, hop)}
		}
		next, ok := fetchNext(u, resp.Header.Get("Location"))
		if !ok {
			return nil, &Refusal{Code: CodeRedirect, Detail: u.Host + " redirected to something that is not an https address on port 443 of a public host name"}
		}
		if next.Host != first && !slices.Contains(fetchRedirects[first], next.Host) {
			// The server chose that name, so it is not repeated.
			return nil, &Refusal{Code: CodeRedirect, Detail: u.Host + " redirected to another host"}
		}
		u = next
	}
}

// fetchNext reads a Location header, which may be relative to u.
func fetchNext(u *url.URL, location string) (*url.URL, bool) {
	if location == "" {
		return nil, false
	}
	next, err := u.Parse(location)
	if err != nil {
		return nil, false
	}
	return fetchCheckURL(next)
}

func fetchParse(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, false
	}
	return fetchCheckURL(u)
}

// fetchCheckURL accepts an https address on port 443 of a public host name,
// without user info. The Host of its answer is the plain name, so two spellings
// of one host compare equal and the request names what is dialed.
func fetchCheckURL(u *url.URL) (*url.URL, bool) {
	host, ok := hostmatch.Normalize(u.Hostname())
	if !ok || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return nil, false
	}
	c := *u
	c.Host = host
	return &c, true
}

// fetchFailed is the refusal for a request that got no answer. An error of
// net/http can quote the address or what the server sent, and a server can send
// the query back, so its text is never passed on: only what kind it was.
func fetchFailed(host string, err error) *Refusal {
	if errors.Is(err, egress.ErrPrivateAddress) {
		return &Refusal{Code: CodeAddress, Detail: host + " " + egress.ErrPrivateAddress.Error()}
	}
	return &Refusal{Code: CodeDownload, Detail: host + ": " + fetchCause(err)}
}

func fetchCause(err error) string {
	var (
		ne  net.Error
		dns *net.DNSError
		op  *net.OpError
		no  syscall.Errno
	)
	switch {
	case errors.Is(err, context.Canceled):
		return "stopped"
	case errors.As(err, &dns):
		return "its name could not be looked up"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "no answer in time"
	case errors.As(err, &no):
		return no.Error()
	case errors.As(err, &op):
		return "the connection failed"
	}
	return "no answer that could be read"
}

// fetchDeclared refuses an answer that already says it is over limit bytes.
func fetchDeclared(resp *http.Response, limit int64) error {
	if resp.ContentLength > limit {
		return &Refusal{Code: CodeTooLarge, Limit: limit, Detail: fmt.Sprintf("it is %d bytes", resp.ContentLength)}
	}
	return nil
}

// fetchCopy copies the body to w. More than limit bytes, fewer than the answer
// declared, or a ctx that ended is a refusal.
func fetchCopy(ctx context.Context, w io.Writer, resp *http.Response, limit int64) (int64, error) {
	sw := &fetchWriter{w: w}
	n, err := io.Copy(sw, io.LimitReader(resp.Body, limit+1))
	switch {
	case sw.err != nil:
		return 0, fetchSaveRefusal(sw.err)
	case n > limit:
		return 0, &Refusal{Code: CodeTooLarge, Limit: limit, Detail: "it is longer than the limit"}
	case err != nil:
		return 0, &Refusal{Code: CodeDownload, Detail: "cut short: " + fetchCause(err)}
	case resp.ContentLength >= 0 && n != resp.ContentLength:
		return 0, &Refusal{Code: CodeDownload, Detail: "cut short"}
	case ctx.Err() != nil: // the end that was read may be the stop's own
		return 0, &Refusal{Code: CodeDownload, Detail: "cut short: " + fetchCause(ctx.Err())}
	}
	return n, nil
}

// fetchWriter remembers a write error, so a full disk is not told as a cut
// connection.
type fetchWriter struct {
	w   io.Writer
	err error
}

func (s *fetchWriter) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err != nil && s.err == nil {
		s.err = err
	}
	return n, err
}

// fetchProgress counts the bytes written to it and tells them at a slow pace.
type fetchProgress struct {
	tell              func(done, total int64)
	done, told, total int64
	last              time.Time
}

func (p *fetchProgress) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if now := time.Now(); p.last.IsZero() || now.Sub(p.last) >= fetchProgressEvery {
		p.last = now
		p.flush()
	}
	return len(b), nil
}

// flush tells the count unless it was told already.
func (p *fetchProgress) flush() {
	if p.tell == nil || p.done == p.told {
		return
	}
	p.told = p.done
	p.tell(p.done, p.total)
}

// fetchSaveRefusal is the refusal for a file that could not be written. A full
// disk has its own code, because trying again does not help there.
func fetchSaveRefusal(err error) *Refusal {
	code := CodeDownload
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		code = CodeDisk
	}
	return &Refusal{Code: code, Detail: "could not save the file: " + err.Error()}
}

func fetchIsSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// fetchReleaseAPI is the address of GitHub's description of the release that u,
// github.com/<owner>/<repo>/releases/download/<tag>/<file>, belongs to. A tag may
// hold an escaped "/"; it stays one part of the path.
func fetchReleaseAPI(u *url.URL) (string, bool) {
	parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	if len(parts) != 6 || parts[2] != "releases" || parts[3] != "download" {
		return "", false
	}
	for i, p := range parts {
		dec, err := url.PathUnescape(p)
		if err != nil || dec == "" || dec == "." || dec == ".." {
			return "", false
		}
		parts[i] = url.PathEscape(dec)
	}
	return "https://api.github.com/repos/" + parts[0] + "/" + parts[1] + "/releases/tags/" + parts[4], true
}

// fetchReleaseDate reads the release's own published_at and stops there. The
// list of files comes after it and makes some answers far longer than what is
// read (OpenTofu's: 328 KB, its date at byte 1868, measured 2026-12-22).
func fetchReleaseDate(r io.Reader) (time.Time, bool) {
	dec := json.NewDecoder(r)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return time.Time{}, false
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return time.Time{}, false
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return time.Time{}, false
		}
		if key != "published_at" {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) != nil {
			return time.Time{}, false
		}
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return time.Time{}, false
		}
		return t, true
	}
	return time.Time{}, false
}

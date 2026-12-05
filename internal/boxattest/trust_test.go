package boxattest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

// closedURL is the URL of a server that was shut down: nothing listens there.
func closedURL(t *testing.T) (url, hostPort string) {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	url = srv.URL
	srv.Close()
	return url, strings.TrimPrefix(url, "http://")
}

func TestTUFTrustUnreachable(t *testing.T) {
	url, host := closedURL(t)
	tr := tufTrust{client: &http.Client{Timeout: 2 * time.Second}, mirror: url}
	tm, err := tr.TrustedMaterial(context.Background())
	if tm != nil {
		t.Fatal("a trust root came back from a closed mirror")
	}
	e := kindOf(t, err)
	if e.Kind != Unreachable || e.Host != host {
		t.Fatalf("got kind %q host %q (%v), want %q host %q", e.Kind, e.Host, err, Unreachable, host)
	}
	checkBound(t, Unreachable, err.Error())
}

func TestTUFTrustTimesOut(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(10 * time.Second): // a fetch that dropped our client fails here, in seconds
		}
	}))
	// Cleanups run last in, first out: the handler is released before the server closes.
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	tr := tufTrust{client: &http.Client{Timeout: 200 * time.Millisecond}, mirror: srv.URL}
	start := time.Now()
	_, err := tr.TrustedMaterial(context.Background())
	took := time.Since(start)
	t.Logf("a mirror that never answers: Unreachable after %v", took)
	if took > 5*time.Second {
		t.Fatalf("took %v, want under 5s", took)
	}
	e := kindOf(t, err)
	if e.Kind != Unreachable || e.Host != strings.TrimPrefix(srv.URL, "http://") {
		t.Fatalf("got kind %q host %q (%v), want %q", e.Kind, e.Host, err, Unreachable)
	}
}

// blockingMirror is a server whose handler holds every request until the test ends.
func blockingMirror(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv
}

func TestTUFTrustContext(t *testing.T) {
	t.Run("cancelled before", func(t *testing.T) {
		srv := blockingMirror(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		start := time.Now()
		_, err := tufTrust{client: &http.Client{Timeout: 30 * time.Second}, mirror: srv.URL}.TrustedMaterial(ctx)
		if took := time.Since(start); took > time.Second {
			t.Fatalf("took %v, want at once", took)
		}
		e := kindOf(t, err)
		if e.Kind != Unexpected || !strings.Contains(err.Error(), "the check was cancelled") {
			t.Fatalf("got %q (%v), want Unexpected, cancelled", e.Kind, err)
		}
	})
	t.Run("cancelled during", func(t *testing.T) {
		srv := blockingMirror(t)
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(200*time.Millisecond, cancel)
		start := time.Now()
		_, err := tufTrust{client: &http.Client{Timeout: 30 * time.Second}, mirror: srv.URL}.TrustedMaterial(ctx)
		if took := time.Since(start); took > time.Second {
			t.Fatalf("took %v, want about 200ms", took)
		}
		e := kindOf(t, err)
		if e.Kind != Unexpected || !strings.Contains(err.Error(), "the check was cancelled") {
			t.Fatalf("got %q (%v), want Unexpected, cancelled", e.Kind, err)
		}
	})
	t.Run("deadline during", func(t *testing.T) {
		srv := blockingMirror(t)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := tufTrust{client: &http.Client{Timeout: 30 * time.Second}, mirror: srv.URL}.TrustedMaterial(ctx)
		took := time.Since(start)
		t.Logf("ctx 200ms, client 30s: returned after %v", took)
		if took > time.Second {
			t.Fatalf("took %v, want under 1s although the client timeout is 30s", took)
		}
		e := kindOf(t, err)
		if e.Kind != Unreachable || e.Host != strings.TrimPrefix(srv.URL, "http://") {
			t.Fatalf("got kind %q host %q (%v), want %q", e.Kind, e.Host, err, Unreachable)
		}
	})
}

// recordingTransport records the requests it gets and fails each one.
type recordingTransport struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, req)
	return nil, errors.New("recording transport: no network")
}

// The TUF fetch goes through the client it is given, with our user agent and no
// credential.
func TestTUFTrustUsesOurClient(t *testing.T) {
	t.Setenv("GH_TOKEN", "x")
	t.Setenv("GITHUB_TOKEN", "x")
	rt := &recordingTransport{}
	tr := tufTrust{client: &http.Client{Transport: rt, Timeout: 5 * time.Second}, mirror: "https://mirror.invalid"}
	_, err := tr.TrustedMaterial(context.Background())
	if e := kindOf(t, err); e.Kind != Unreachable || e.Host != "mirror.invalid" {
		t.Fatalf("got kind %q host %q (%v), want %q host mirror.invalid", e.Kind, e.Host, err, Unreachable)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.reqs) == 0 {
		t.Fatal("the fetch did not use the client it was given")
	}
	for _, req := range rt.reqs {
		if got := req.Header.Get("User-Agent"); got != "culibox-image-verify" {
			t.Errorf("User-Agent = %q, want culibox-image-verify", got)
		}
		if _, ok := req.Header["Authorization"]; ok {
			t.Errorf("request to %s carries an Authorization header", req.URL)
		}
	}
}

// A mirror that answers, but not with TUF metadata, is Unexpected: it was reached.
func TestTUFTrustBadAnswer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	tr := tufTrust{client: srv.Client(), mirror: srv.URL}
	_, err := tr.TrustedMaterial(context.Background())
	e := kindOf(t, err)
	if e.Kind != Unexpected {
		t.Fatalf("kind = %q (%v), want %q", e.Kind, err, Unexpected)
	}
	checkBound(t, Unexpected, err.Error())
}

func TestTUFTrustLeavesDefaultClient(t *testing.T) {
	url, _ := closedURL(t)
	tr := tufTrust{client: &http.Client{Timeout: 200 * time.Millisecond}, mirror: url}
	tr.TrustedMaterial(context.Background())
	tr.cacheDir = filepath.Join(t.TempDir(), "sigstore-tuf")
	tr.TrustedMaterial(context.Background())
	if http.DefaultClient.Transport != nil || http.DefaultClient.Timeout != 0 {
		t.Fatalf("http.DefaultClient was changed: Transport %v, Timeout %v", http.DefaultClient.Transport, http.DefaultClient.Timeout)
	}
}

func TestTUFTrustCacheDir(t *testing.T) {
	url, _ := closedURL(t)
	client := &http.Client{Timeout: 200 * time.Millisecond}

	dir := filepath.Join(t.TempDir(), "sigstore-tuf")
	tufTrust{cacheDir: dir, client: client, mirror: url}.TrustedMaterial(context.Background())
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("the cache dir was not made: %v", err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("cache dir is %v, want a directory with mode 0700", fi.Mode())
	}

	// No cache dir: nothing is written under $HOME (sigstore-go's default would be
	// $HOME/.sigstore).
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	tufTrust{client: client, mirror: url}.TrustedMaterial(context.Background())
	if ents, err := os.ReadDir(home); err != nil || len(ents) != 0 {
		t.Fatalf("HOME holds %v after a memory-only call (err %v), want nothing", ents, err)
	}
}

func TestNew(t *testing.T) {
	dir := t.TempDir()
	v, err := New(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if v.API != DefaultAPI {
		t.Errorf("API = %q, want %q", v.API, DefaultAPI)
	}
	if v.Client == nil || v.Client.Timeout != time.Second {
		t.Fatalf("Client = %+v, want a client with Timeout 1s", v.Client)
	}
	if v.Client.Transport != nil {
		t.Errorf("Client.Transport = %v, want nil (a custom transport could add a header)", v.Client.Transport)
	}
	if v.Client == http.DefaultClient {
		t.Error("Client is http.DefaultClient")
	}
	want := tufTrust{cacheDir: dir, client: v.Client, mirror: tuf.DefaultMirror}
	if got, ok := v.Trust.(tufTrust); !ok || got != want {
		t.Fatalf("Trust = %#v, want %#v (the same client as Client, the default mirror)", v.Trust, want)
	}
	if !strings.HasPrefix(tuf.DefaultMirror, "https://"+TUFHost) {
		t.Errorf("TUFHost %q is not the default mirror's host (%q)", TUFHost, tuf.DefaultMirror)
	}

	// New's Verifier carries the production identity: the release fixture, signed by
	// release.yml, is the wrong signer for box-image.yml@main.
	srv, _ := serveAttestations(t, listOf(fixtureAttestation(t)))
	opts := v.options
	v.Client, v.API, v.Trust = srv.Client(), srv.URL, loadTrust(t)
	err = v.Verify(context.Background(), fixtureRef)
	if e := kindOf(t, err); e.Kind != WrongSigner {
		t.Fatalf("kind = %q (%v), want %q", e.Kind, err, WrongSigner)
	}
	if !strings.Contains(err.Error(), "release.yml@refs/tags/v0.54.1") {
		t.Errorf("error %q does not name the fixture's signer", err)
	}

	// And the production options: VirtualSigstore's certificates carry no SCT, so
	// New's options refuse an entity a verifier without
	// WithSignedCertificateTimestamps accepts.
	vs, err := ca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	prod, err := verify.NewVerifier(vs, opts...)
	if err != nil {
		t.Fatal(err)
	}
	loose, err := verify.NewVerifier(vs, verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1))
	if err != nil {
		t.Fatal(err)
	}
	entity, err := vs.Attest("good@culibox.test", OIDCIssuer, statement(strings.Repeat("ab", 32), PredicateProvenance))
	if err != nil {
		t.Fatal(err)
	}
	san, err := verify.NewSANMatcher("good@culibox.test", "")
	if err != nil {
		t.Fatal(err)
	}
	iss, err := verify.NewIssuerMatcher(OIDCIssuer, "")
	if err != nil {
		t.Fatal(err)
	}
	id, err := verify.NewCertificateIdentity(san, iss, certificate.Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	digest := make([]byte, 32)
	for i := range digest {
		digest[i] = 0xab
	}
	if err := checkEntity(loose, entity, digest, id); err != nil {
		t.Fatalf("the control verifier refused the entity: %v", err)
	}
	if k := kindOf(t, checkEntity(prod, entity, digest, id)).Kind; k != Invalid {
		t.Fatalf("New's options: kind = %q, want %q (no SCT)", k, Invalid)
	}
}

func TestNewRefusesNoTimeout(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		v, err := New(t.TempDir(), d)
		if v != nil || kindOf(t, err).Kind != Unexpected {
			t.Errorf("New(timeout %v) = %v, %v; want nil and an Unexpected error", d, v, err)
		}
	}
}

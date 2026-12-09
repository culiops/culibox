package boxattest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"github.com/theupdateframework/go-tuf/v2/metadata/fetcher"
)

// TUFHost is the host of Sigstore's public-good TUF mirror (tuf.DefaultMirror), the
// one place a box image check reaches besides GitHub.
const TUFHost = "tuf-repo-cdn.sigstore.dev"

// tufUserAgent names this caller to the mirror.
const tufUserAgent = "culibox-image-verify"

// tufCacheDays is gh attestation verify's CacheValidity (cli/cli
// pkg/cmd/attestation/verification/tuf.go): within that many days of a refresh the
// client skips contacting the mirror. With sigstore-go v1.3.0 this does not take
// effect yet: its embedded root (version 14) expired on 2026-06-22, so every call
// refreshes from the network (the root chain from version 15, then the timestamp at
// least). The cache then saves the snapshot, targets and trusted_root.json
// downloads, not the contact. CacheValidity starts to matter once the embedded root
// is current (sigstore-go v1.4.x, which needs Go 1.27).
const tufCacheDays = 1

// tufTrust is the production TrustSource: Sigstore's public-good trusted root,
// fetched by TUF from mirror and anchored on the root.json sigstore-go embeds
// (tuf.DefaultOptions), so the first fetch needs no trust in the network.
type tufTrust struct {
	cacheDir string       // where TUF metadata is cached between runs; "" writes no cache (it may still read an existing ~/.sigstore cache, which TUF verifies)
	client   *http.Client // asks the mirror; never http.DefaultClient
	mirror   string       // the TUF repository base URL (tuf.DefaultMirror)
}

// TrustedMaterial returns the trusted root. A failure is an *Error: Unreachable
// (Host the mirror's host:port) when the mirror gave no HTTP answer, else Unexpected.
// It makes at most one attempt per file, bounded by client's timeout and by ctx:
// go-tuf's fetcher has no ctx of its own, so ctxClient puts ctx on each request.
func (t tufTrust) TrustedMaterial(ctx context.Context) (root.TrustedMaterial, error) {
	if ctx.Err() != nil {
		return nil, t.fail(ctx, ctx.Err())
	}
	opts := tuf.DefaultOptions() // the embedded root; its fetcher and cache path are replaced below
	opts.CacheValidity = tufCacheDays
	opts.RepositoryBaseURL = t.mirror
	if t.cacheDir == "" {
		opts.DisableLocalCache = true
	} else {
		opts.CachePath = t.cacheDir
		if err := os.MkdirAll(t.cacheDir, 0o700); err != nil {
			return nil, &Error{Kind: Unexpected, Err: fmt.Errorf("the Sigstore trust root cache is not usable: %q", err.Error())}
		}
	}
	// Our own client through the default fetcher. NewFetcherWithRoundTripper would
	// set the transport of http.DefaultClient itself.
	f := fetcher.NewDefaultFetcher()
	f.SetHTTPClient(ctxClient{ctx: ctx, client: t.client})
	f.SetHTTPUserAgent(tufUserAgent)
	opts.WithFetcher(f)

	tr, err := root.FetchTrustedRootWithOptions(opts)
	if err != nil {
		return nil, t.fail(ctx, err)
	}
	return tr, nil
}

// ctxClient is the HTTP client go-tuf's fetcher calls (its SetHTTPClient takes any
// value with this Do method): client, with ctx on every request.
type ctxClient struct {
	ctx    context.Context
	client *http.Client
}

func (c ctxClient) Do(req *http.Request) (*http.Response, error) {
	return c.client.Do(req.WithContext(c.ctx))
}

// fail sorts a failed fetch. A cancelled ctx is Unexpected with fixed text. Otherwise
// transportError's Unreachable (no HTTP answer: a dial, timeout, TLS or proxy
// failure, or ctx's deadline) with the mirror's host. Anything else is Unexpected,
// the cause quoted: go-tuf's errors carry URLs and text the mirror chose.
func (t tufTrust) fail(ctx context.Context, err error) *Error {
	if cerr := ctx.Err(); cerr != nil {
		if errors.Is(cerr, context.Canceled) {
			return &Error{Kind: Unexpected, Err: errors.New("the check was cancelled")}
		}
		err = cerr
	}
	if e := transportError(t.mirror, err); e.Kind == Unreachable {
		return e
	}
	return &Error{Kind: Unexpected, Err: fmt.Errorf("the Sigstore trust root is not available: %q", err.Error())}
}

// New is the Verifier every production caller uses: the box image identity and
// gh's public-good options, GitHub's attestations API, and Sigstore's trust root by
// TUF, cached in cacheDir (typically <data root>/sigstore-tuf; "" writes no cache).
// One plain client with timeout, and no other transport, asks both GitHub and the
// TUF mirror. A timeout of zero or less would let a stalled server hang the caller,
// so New refuses it.
func New(cacheDir string, timeout time.Duration) (*Verifier, error) {
	id, err := BoxImageIdentity()
	if err != nil {
		return nil, &Error{Kind: Unexpected, Err: fmt.Errorf("the box image identity is not valid: %q", err.Error())}
	}
	return newVerifier(cacheDir, timeout, id)
}

// NewRelease is New for a release tarball: the same client, options, API and trust
// root, with ReleaseIdentity(tag), so VerifyDigest accepts only provenance signed by
// release.yml at that tag. A tag that is not vMAJOR.MINOR.PATCH is refused.
func NewRelease(cacheDir string, timeout time.Duration, tag string) (*Verifier, error) {
	id, err := ReleaseIdentity(tag)
	if err != nil {
		return nil, &Error{Kind: Unexpected, Err: err}
	}
	return newVerifier(cacheDir, timeout, id)
}

// newVerifier is the Verifier for identity id, built the one way for every caller.
func newVerifier(cacheDir string, timeout time.Duration, id verify.CertificateIdentity) (*Verifier, error) {
	if timeout <= 0 {
		return nil, &Error{Kind: Unexpected, Err: errors.New("the provenance verifier needs a positive timeout")}
	}
	client := &http.Client{Timeout: timeout}
	return &Verifier{
		Client:   client,
		API:      DefaultAPI,
		Trust:    tufTrust{cacheDir: cacheDir, client: client, mirror: tuf.DefaultMirror},
		identity: id,
		options:  productionOptions(),
	}, nil
}

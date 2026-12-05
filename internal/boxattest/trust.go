package boxattest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/theupdateframework/go-tuf/v2/metadata/fetcher"
)

// TUFHost is the host of Sigstore's public-good TUF mirror (tuf.DefaultMirror), the
// one place a box image check reaches besides GitHub.
const TUFHost = "tuf-repo-cdn.sigstore.dev"

// tufUserAgent names this caller to the mirror.
const tufUserAgent = "culibox-image-verify"

// tufCacheDays is how long the cached TUF metadata is used without asking the mirror
// again: gh attestation verify's value (cli/cli pkg/cmd/attestation/verification/tuf.go).
const tufCacheDays = 1

// tufTrust is the production TrustSource: Sigstore's public-good trusted root,
// fetched by TUF from mirror and anchored on the root.json sigstore-go embeds
// (tuf.DefaultOptions), so the first fetch needs no trust in the network.
type tufTrust struct {
	cacheDir string       // where TUF metadata is cached between runs; "" keeps it in memory only
	client   *http.Client // asks the mirror; never http.DefaultClient
	mirror   string       // the TUF repository base URL (tuf.DefaultMirror)
}

// TrustedMaterial returns the trusted root. A failure is an *Error: Unreachable
// (Host the mirror's host:port) when the mirror gave no HTTP answer, else Unexpected.
// It makes at most one attempt per file, bounded by client's timeout; go-tuf's
// fetcher does not take ctx, so ctx is only checked before the fetch starts.
func (t tufTrust) TrustedMaterial(ctx context.Context) (root.TrustedMaterial, error) {
	if err := ctx.Err(); err != nil {
		return nil, t.fail(err)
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
	f.SetHTTPClient(t.client)
	f.SetHTTPUserAgent(tufUserAgent)
	opts.WithFetcher(f)

	tr, err := root.FetchTrustedRootWithOptions(opts)
	if err != nil {
		return nil, t.fail(err)
	}
	return tr, nil
}

// fail sorts a failed fetch into Unreachable (no HTTP answer: a dial, timeout, TLS or
// proxy failure) or Unexpected, whose cause is quoted: go-tuf's errors carry URLs and
// text the mirror chose.
func (t tufTrust) fail(err error) *Error {
	var urlErr *url.Error
	var netErr net.Error
	if errors.As(err, &urlErr) || errors.As(err, &netErr) || errors.Is(err, context.DeadlineExceeded) {
		host := ""
		if u, perr := url.Parse(t.mirror); perr == nil {
			host = u.Host
		}
		return &Error{Kind: Unreachable, Host: host, Err: err}
	}
	return &Error{Kind: Unexpected, Err: fmt.Errorf("the Sigstore trust root is not available: %q", err.Error())}
}

// New is the Verifier every production caller uses: the box image identity and
// gh's public-good options, GitHub's attestations API, and Sigstore's trust root by
// TUF, cached in cacheDir (typically <data root>/sigstore-tuf; "" caches nothing).
// One plain client with timeout, and no other transport, asks both GitHub and the
// TUF mirror. A timeout of zero or less would let a stalled server hang the caller,
// so New refuses it.
func New(cacheDir string, timeout time.Duration) (*Verifier, error) {
	if timeout <= 0 {
		return nil, &Error{Kind: Unexpected, Err: errors.New("the provenance verifier needs a positive timeout")}
	}
	id, err := BoxImageIdentity()
	if err != nil {
		return nil, &Error{Kind: Unexpected, Err: fmt.Errorf("the box image identity is not valid: %q", err.Error())}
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

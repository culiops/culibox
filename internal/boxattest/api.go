package boxattest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

// DefaultAPI is GitHub's REST endpoint, the production value of fetchBundles' api.
const DefaultAPI = "https://api.github.com"

// maxBody caps the attestations answer: a page of inline bundles is a few KB each.
const maxBody = 4 << 20

// userAgent names this caller to GitHub.
const userAgent = "culibox-image-verify"

var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// fetchBundles asks GitHub, anonymously, for the attestations of an image digest
// ("sha256:<64 hex>") of culiops/culibox and returns the raw Sigstore bundle of each
// one that carries it inline. A bundle_url is never fetched. It sets no
// Authorization header, ever: the repo is public and a token would only widen what
// a leak can reach. api is the base URL. Every error is an *Error.
func fetchBundles(ctx context.Context, c *http.Client, api, digest string) ([]json.RawMessage, error) {
	if !digestRE.MatchString(digest) {
		return nil, &Error{Kind: Unexpected, Err: errors.New("the image digest is not sha256:<64 hex>")}
	}
	u := api + "/repos/culiops/culibox/attestations/" + digest + "?per_page=100"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, &Error{Kind: Unexpected, Err: errors.New("the attestations URL is not valid")}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.Do(req)
	if err != nil {
		return nil, transportError(api, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusNotFound:
		return nil, &Error{Kind: NoAttestation}
	case resp.StatusCode == http.StatusTooManyRequests,
		resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0":
		e := &Error{Kind: RateLimited}
		if n, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && n > 0 {
			e.Reset = time.Unix(n, 0)
		}
		return nil, e
	default:
		return nil, &Error{Kind: Unexpected, Err: fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, transportError(api, err)
	}
	if len(body) > maxBody {
		return nil, &Error{Kind: Unexpected, Err: errors.New("the attestations answer is too large")}
	}
	var list struct {
		Attestations []struct {
			Bundle json.RawMessage `json:"bundle"`
		} `json:"attestations"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, &Error{Kind: Unexpected, Err: errors.New("the attestations answer is not the expected JSON")}
	}
	var out []json.RawMessage
	for _, a := range list.Attestations {
		if len(a.Bundle) == 0 || string(a.Bundle) == "null" {
			continue
		}
		out = append(out, a.Bundle)
	}
	if len(out) == 0 {
		return nil, &Error{Kind: NoAttestation}
	}
	return out, nil
}

// transportError sorts a failed request into Unreachable (no HTTP answer: a dial,
// timeout, TLS or proxy failure, as boximagecheck's registryClass does) or
// Unexpected. Host is the host:port of api.
func transportError(api string, err error) *Error {
	var urlErr *url.Error
	var netErr net.Error
	if errors.As(err, &urlErr) || errors.As(err, &netErr) || errors.Is(err, context.DeadlineExceeded) {
		host := ""
		if u, perr := url.Parse(api); perr == nil {
			host = u.Host
		}
		return &Error{Kind: Unreachable, Host: host, Err: err}
	}
	return &Error{Kind: Unexpected, Err: errors.New("reading the attestations answer failed")}
}

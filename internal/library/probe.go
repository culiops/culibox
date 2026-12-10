package library

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/egress"
)

// Texts of a refusal the probe makes. Each is one constant so the founder can
// change it in one place.
const (
	PrivateRepoText = "CuliBox could not read this repository. Private repositories are not supported yet."
	NeedsSignInText = "This server needs a token or a sign-in. CuliBox cannot add those yet."
	NotFoundText    = "No git repository or MCP server answered at this address."
)

const (
	// probeStepTimeout bounds each of the two requests.
	probeStepTimeout = 15 * time.Second
	// probeMaxBody is the most of an answer the probe reads, counted after any
	// decompression (the transport undoes gzip itself).
	probeMaxBody = 64 << 10
	// probeProtocol is the MCP protocol version the one initialize asks for.
	probeProtocol      = "2025-06-18"
	probeClientVersion = "1"
	gitAdvertisement   = "application/x-git-upload-pack-advertisement"
)

// probeInitialize is the one request the probe sends to an MCP server: no
// credentials, and no tools/list or any other call afterwards (design 6.2:
// CuliBox does not read or store the server's tool list).
var probeInitialize = []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` +
	probeProtocol + `","capabilities":{},"clientInfo":{"name":"culibox","version":"` + probeClientVersion + `"}}}`)

var (
	errPrivateRepo = &Refusal{Code: "private_repo", Text: PrivateRepoText}
	errSignIn      = &Refusal{Code: "needs_sign_in", Text: NeedsSignInText}
	errNotFound    = &Refusal{Code: "not_found", Text: NotFoundText}
)

// Probe asks what answers at the address: a git repository (KindSkill) or an
// MCP server (KindMCP). It makes one git request and at most one MCP request
// through c, which must be pinned to a.Host (egress.PinnedClient: no redirect,
// no private address). Nothing else is read or kept. Every refusal is a
// *Refusal; only a cancelled ctx gives another error.
func Probe(ctx context.Context, a Address, c *http.Client) (Kind, error) {
	k, err := probeGit(ctx, a, c)
	if k != "" {
		return k, nil
	}
	if stop := probeStop(ctx, a, err); stop != nil {
		return "", stop
	}
	// The git step found nothing (or the host did not answer a GET): the same
	// address may still be an MCP server.
	k, err = probeMCP(ctx, a, c)
	if k != "" {
		return k, nil
	}
	if stop := probeStop(ctx, a, err); stop != nil {
		return "", stop
	}
	return "", errNotFound
}

// probeStop is the error that ends the probe after a step: a cancelled ctx as
// it is, a refusal the step made, or the private_address refusal (Task 7's
// "local" words) for a name that resolves to a private address. A transport
// error of any other kind, or no error, is nil: the probe goes on, and ends in
// not_found if nothing else answers.
func probeStop(ctx context.Context, a Address, err error) error {
	if err == nil {
		return nil
	}
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	var ref *Refusal
	if errors.As(err, &ref) {
		return ref
	}
	if errors.Is(err, egress.ErrPrivateAddress) {
		return &Refusal{Code: "private_address", Text: bundle.ReachReason(egress.MCPLocal, a.Host, 0)}
	}
	return nil
}

// probeGit is the git step. It returns KindSkill for a repository, a *Refusal
// for a private one, a transport error as it is, and ("", nil) for anything
// else.
func probeGit(ctx context.Context, a Address, c *http.Client) (Kind, error) {
	ctx, cancel := context.WithTimeout(ctx, probeStepTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, gitProbeURL(a), nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	// The body is not needed; what a server sends past the cap is never read.
	io.Copy(io.Discard, io.LimitReader(resp.Body, probeMaxBody))
	switch resp.StatusCode {
	case http.StatusOK:
		if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt == gitAdvertisement {
			return KindSkill, nil
		}
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		if hasChallenge(resp.Header, "Basic") ||
			(resp.StatusCode == http.StatusNotFound && (a.Host == "github.com" || a.Host == "gitlab.com")) {
			return "", errPrivateRepo
		}
	}
	return "", nil
}

// gitProbeURL is the repository address plus /info/refs. A browse address
// uses its repository part; any other uses what was typed without a query,
// fragment or trailing slash.
func gitProbeURL(a Address) string {
	base := a.Repo
	if !a.Browse {
		base = a.Raw
		if u, err := url.Parse(base); err == nil {
			u.RawQuery, u.Fragment, u.RawFragment = "", "", ""
			base = u.String()
		}
		base = strings.TrimRight(base, "/")
	}
	if base == "" {
		base = strings.TrimRight(a.Raw, "/")
	}
	return base + "/info/refs?service=git-upload-pack"
}

// probeMCP is the MCP step: one initialize, no credentials. It returns KindMCP
// for a server that answers with a protocol version, a *Refusal when it asks
// for a sign-in, a transport error as it is, and ("", nil) for anything else.
func probeMCP(ctx context.Context, a Address, c *http.Client) (Kind, error) {
	ctx, cancel := context.WithTimeout(ctx, probeStepTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.Raw, bytes.NewReader(probeInitialize))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		if hasChallenge(resp.Header, "Bearer") {
			return "", errSignIn
		}
		return "", nil
	case http.StatusOK:
	default:
		return "", nil
	}
	body := io.LimitReader(resp.Body, probeMaxBody)
	var doc []byte
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt == "text/event-stream" {
		doc = firstSSEData(body)
	} else {
		doc, _ = io.ReadAll(body)
	}
	if isInitializeResult(doc) {
		return KindMCP, nil
	}
	return "", nil
}

// firstSSEData is the first non-empty "data:" line of an event stream, read
// line by line so a server that keeps the stream open is not waited for.
func firstSSEData(r io.Reader) []byte {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if rest, ok := strings.CutPrefix(line, "data:"); ok {
			if rest = strings.TrimSpace(rest); rest != "" {
				return []byte(rest)
			}
		}
		if err != nil {
			return nil
		}
	}
}

// isInitializeResult reports a JSON-RPC 2.0 answer whose result names a
// protocol version.
func isInitializeResult(doc []byte) bool {
	var m struct {
		JSONRPC string `json:"jsonrpc"`
		Result  *struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if json.Unmarshal(bytes.TrimSpace(doc), &m) != nil {
		return false
	}
	return m.JSONRPC == "2.0" && m.Result != nil && m.Result.ProtocolVersion != ""
}

// hasChallenge reports a WWW-Authenticate header offering the scheme.
func hasChallenge(h http.Header, scheme string) bool {
	re := regexp.MustCompile(`(?i)(^|,)\s*` + regexp.QuoteMeta(scheme) + `(\s|,|$)`)
	for _, v := range h.Values("WWW-Authenticate") {
		if re.MatchString(v) {
			return true
		}
	}
	return false
}

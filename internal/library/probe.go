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
	"net/http/httptrace"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/egress"
)

// Texts of a refusal the probe makes. Each is one constant so the founder can
// change it in one place.
const (
	PrivateRepoText = "CuliBox could not read this repository. Private repositories are not supported yet."
	NeedsSignInText = "This server needs a token or a sign-in. CuliBox cannot add those yet."
	NotFoundText    = "No git repository, MCP server or download answered at this address."
	// AuthFormText is for a 401 that asks for a sign-in other than Bearer
	// (code auth_form). Draft words.
	AuthFormText = "This server asks for a kind of sign-in CuliBox cannot send. CuliBox sends a token as Bearer only."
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

// Each refusal is a fresh value, so a caller that changes one cannot change the
// next.
func errPrivateRepo() *Refusal { return &Refusal{Code: "private_repo", Text: PrivateRepoText} }
func errSignIn() *Refusal      { return &Refusal{Code: "needs_sign_in", Text: NeedsSignInText} }
func errNotFound() *Refusal    { return &Refusal{Code: "not_found", Text: NotFoundText} }
func errAuthForm() *Refusal    { return &Refusal{Code: "auth_form", Text: AuthFormText} }

var (
	basicChallenge  = regexp.MustCompile(`(?i)(^|,)\s*basic(\s|,|$)`)
	bearerChallenge = regexp.MustCompile(`(?i)(^|,)\s*bearer(\s|,|$)`)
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
	// The host answered the git step with something else (or reset the
	// connection after it was made): the same address may still be an MCP
	// server. A host that never accepted a connection ended the probe above.
	k, err = probeMCP(ctx, a, c)
	if k != "" {
		return k, nil
	}
	if stop := probeStop(ctx, a, err); stop != nil {
		return "", stop
	}
	return "", errNotFound()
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
// for a private one or for a host that never accepted a connection, a private
// address error as it is, and ("", nil) for anything else (the host answered,
// so the MCP step may still find a server).
func probeGit(ctx context.Context, a Address, c *http.Client) (Kind, error) {
	ctx, cancel := context.WithTimeout(ctx, probeStepTimeout)
	defer cancel()
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	base := GitURL(a)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/info/refs?service=git-upload-pack", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		// No connection was made: a second request to the same host would wait
		// as long again, so the probe ends here. A private address and a
		// cancelled ctx keep their own answers (probeStop).
		if !connected.Load() && !errors.Is(err, egress.ErrPrivateAddress) {
			return "", errNotFound()
		}
		return "", err
	}
	defer closeUnread(resp, cancel)
	// The body is not needed; what a server sends past the cap is never read.
	io.Copy(io.Discard, io.LimitReader(resp.Body, probeMaxBody))
	switch resp.StatusCode {
	case http.StatusOK:
		if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt == gitAdvertisement {
			return KindSkill, nil
		}
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		if hasChallenge(resp.Header, basicChallenge) ||
			(resp.StatusCode == http.StatusNotFound && isRepoPath(a.Host, base)) {
			return "", errPrivateRepo()
		}
	}
	return "", nil
}

// GitURL is the repository address a git request starts from, for the probe
// here and the fetch of Task 9. It is repoAddress, except that on gitlab.com
// the last repository segment always ends in ".git": gitlab.com answers a
// repository path without it with a redirect, which the pinned client and the
// fetch (http.followRedirects=false) never follow. A typed ".git" (in any
// case) is not doubled. Only the request uses this form; the address a library
// entry stores is repoAddress. The MCP request keeps using Raw.
func GitURL(a Address) string {
	base := repoAddress(a)
	if a.Host == "gitlab.com" && isRepoPath(a.Host, base) {
		if n := len(base); n < 4 || !strings.EqualFold(base[n-4:], ".git") {
			base += ".git"
		}
	}
	return base
}

// repoAddress is Address.Repo for a browse address, else Address.Raw as typed
// with its query and fragment dropped (scheme, host and path; a typed ".git"
// stays) and trailing slashes trimmed. It is what a library entry stores as
// its repository.
func repoAddress(a Address) string {
	if a.Browse {
		return a.Repo
	}
	base := a.Raw
	if u, err := url.Parse(base); err == nil {
		u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
		base = u.String()
	}
	return strings.TrimRight(base, "/")
}

// isRepoPath reports that base, a repository address on host, has exactly the
// path of a repository on github.com (/owner/repo) or gitlab.com (/group/.../
// repo, at least two segments, not a "-" route and not under /api). Only there
// is a 404 how a private repository answers; on any other path of these hosts
// (a file link, an organisation page, an API route) it is just "nothing here".
func isRepoPath(host, base string) bool {
	if host != "github.com" && host != "gitlab.com" {
		return false
	}
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	segs := addrSegments(u.EscapedPath())
	if len(segs) < 2 {
		return false
	}
	if host == "github.com" {
		return len(segs) == 2
	}
	if segs[0] == "api" {
		return false
	}
	for _, s := range segs {
		if s == "-" {
			return false
		}
	}
	return true
}

// newInitializeRequest is the one initialize request: the probe sends it with
// no credentials, and the add step's verify sends the same with an
// Authorization header added by its caller.
func newInitializeRequest(ctx context.Context, rawURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(probeInitialize))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	return req, nil
}

// closeUnread closes an answer without reading what is left of it. cancel is that
// of the request's own context and comes first: a Close alone reads on, up to
// 256 KiB past our cap, to keep the connection (net/http since Go 1.27).
func closeUnread(resp *http.Response, cancel context.CancelFunc) {
	cancel()
	resp.Body.Close()
}

// answersInitialize reports a 200 reply whose body (JSON, or the first data
// line of an event stream) is an initialize result. It reads at most
// probeMaxBody and never waits for a stream to end.
func answersInitialize(resp *http.Response) bool {
	if resp.StatusCode != http.StatusOK {
		return false
	}
	body := io.LimitReader(resp.Body, probeMaxBody)
	var doc []byte
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt == "text/event-stream" {
		doc = firstSSEData(body)
	} else {
		doc, _ = io.ReadAll(body)
	}
	return isInitializeResult(doc)
}

// probeMCP is the MCP step: one initialize, no credentials. It returns KindMCP
// for a server that answers with a protocol version, a *Refusal when it asks
// for a sign-in (needs_sign_in for a Bearer challenge, auth_form for any other
// challenge), a transport error as it is, and ("", nil) for anything else,
// including a 401 with no challenge at all.
func probeMCP(ctx context.Context, a Address, c *http.Client) (Kind, error) {
	ctx, cancel := context.WithTimeout(ctx, probeStepTimeout)
	defer cancel()
	req, err := newInitializeRequest(ctx, a.Raw)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer closeUnread(resp, cancel)
	if resp.StatusCode == http.StatusUnauthorized {
		switch {
		case hasChallenge(resp.Header, bearerChallenge):
			return "", errSignIn()
		case slices.ContainsFunc(resp.Header.Values("WWW-Authenticate"), func(v string) bool { return strings.TrimSpace(v) != "" }):
			return "", errAuthForm()
		}
		return "", nil
	}
	if answersInitialize(resp) {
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

// hasChallenge reports a WWW-Authenticate header offering the scheme re names.
func hasChallenge(h http.Header, re *regexp.Regexp) bool {
	for _, v := range h.Values("WWW-Authenticate") {
		if re.MatchString(v) {
			return true
		}
	}
	return false
}

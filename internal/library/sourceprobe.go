package library

import (
	"context"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// sourceProbeTimeout bounds the one request ProbeSource makes. A variable only
// so a test can cut a stall short; nothing else sets it. A test that changes
// it must not run in parallel (no t.Parallel) with any test that probes.
var sourceProbeTimeout = 15 * time.Second

// ProbeSource asks a stored skill source whether it is still there: one GET of
// <GitURL(a)>/info/refs?service=git-upload-pack, as probeGit does, through c (a
// client from egress.PinnedClient, which returns a 3xx instead of following it
// and never dials a private address). It reads at most 64 KiB of the answer and
// drops it.
//
// 200 with the git advertisement type is ReachOK. A 3xx is ReachMoved, except
// one that only spells the same repository with ".git" (the request path with
// ".git" before "/info/refs", same host and query): the address is right, so
// that is ReachOK and the redirect is not followed. 401, 403 and 404 are
// ReachGone. Everything else (another status, a 200 of another type, a
// transport error, a timeout, a private address, a cancelled ctx) is ReachDown:
// no answer, so absence cannot be seen.
//
// Callers build a from the stored Source.Repo (ParseAddress), never ask the
// stored text itself: GitURL adds ".git" on gitlab.com, which that host needs.
// A host that renames a repository without answering a redirect (github.com)
// is not seen as moved: a known limit.
func ProbeSource(ctx context.Context, a Address, c *http.Client) Reach {
	ctx, cancel := context.WithTimeout(ctx, sourceProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, GitURL(a)+"/info/refs?service=git-upload-pack", nil)
	if err != nil {
		return ReachDown
	}
	resp, err := c.Do(req)
	if err != nil {
		return ReachDown
	}
	defer closeUnread(resp, cancel)
	io.Copy(io.Discard, io.LimitReader(resp.Body, probeMaxBody))
	switch {
	case resp.StatusCode == http.StatusOK:
		if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt == gitAdvertisement {
			return ReachOK
		}
		return ReachDown
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		if onlyDotGit(req.URL, resp) {
			return ReachOK
		}
		return ReachMoved
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden, resp.StatusCode == http.StatusNotFound:
		return ReachGone
	}
	return ReachDown
}

// onlyDotGit reports whether a redirect points at the request's own address
// with ".git" put before "/info/refs": same scheme, host (any case) and
// query, no user and no fragment, and the path compared as it is escaped on
// the wire (EscapedPath), so "%2F" is not "/". A request path that already
// ends in ".git" has nothing to add: a redirect to ".git.git" is a move.
// Nothing else counts, so a redirect to another path, host or port is a move.
func onlyDotGit(req *url.URL, resp *http.Response) bool {
	loc, err := resp.Location()
	if err != nil || loc.User != nil || loc.Fragment != "" {
		return false
	}
	const tail = "/info/refs"
	p, ok := strings.CutSuffix(req.EscapedPath(), tail)
	if !ok || strings.HasSuffix(p, ".git") {
		return false
	}
	return loc.Scheme == req.Scheme && strings.EqualFold(loc.Host, req.Host) &&
		loc.EscapedPath() == p+".git"+tail && loc.RawQuery == req.RawQuery
}

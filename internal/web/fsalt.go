package web

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// maxAltRegistry bounds the registry entries read for linked worktrees, and keepAltWorktrees how many of them are
// searched: the most recently active, so a cut drops the oldest checkouts rather than arbitrary ones.
const (
	maxAltRegistry   = 1024
	keepAltWorktrees = 256
)

type altCandidate struct {
	Path     string `json:"path"`
	Worktree string `json:"worktree"`
	Mtime    int64  `json:"mtime"`
}

// handleFsAlternates serves GET /api/fs/alternates?base=<abs dir>&rel=<relative>:
// where rel (a path an agent printed relative to base) exists in the OTHER
// checkouts of base's repository: the main checkout and every live linked
// worktree git has registered (gitrepo.WorktreesByActivity), newest first. A path printed in one
// checkout is clicked in another (a subagent works in a worktree and prints
// paths relative to the main checkout, or the agent moves between them), joins
// onto the wrong tree and finds nothing. The main checkout's candidate has
// worktree "".
//
// Only a missing or relative base is a 400. Every other refusal or failure
// (absolute, empty or climbing rel included) is 200 with an empty list, so the
// answer never reveals which paths exist outside the viewable tree. Nothing
// here runs git: the lookups are bounded stats and one non-blocking open per
// candidate, and a worktree dir read from git's registry is judged by path
// (servesByPath) before it is stat'ed at all.
func (s *Server) handleFsAlternates(w http.ResponseWriter, r *http.Request) {
	base := r.URL.Query().Get("base")
	rel := r.URL.Query().Get("rel")
	if !filepath.IsAbs(base) {
		writeErr(w, http.StatusBadRequest, "bad path")
		return
	}
	out := []altCandidate{}
	if c := filepath.Clean(rel); rel != "" && !filepath.IsAbs(rel) && c != "." && filepath.IsLocal(c) {
		if got, ok := s.altCandidates(base, c); ok {
			out = got
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"candidates": out})
}

func (s *Server) altCandidates(base, rel string) ([]altCandidate, bool) {
	p, err := s.fsPolicy()
	if err != nil {
		return nil, false
	}
	// The other checkouts: the main root (shown as ""), then the live linked
	// worktrees. The checkout base lies in is never offered.
	cs, ok := s.checkoutsFor(p, base)
	if !ok || !cs.repo {
		return nil, false
	}
	out := []altCandidate{}
	for _, ck := range cs.others {
		cand := filepath.Join(ck.dir, cs.prefix, rel)
		if r, err := filepath.Rel(ck.dir, cand); err != nil || !filepath.IsLocal(r) {
			continue
		}
		if mt, ok := p.altFile(cs.req, cand); ok {
			out = append(out, altCandidate{Path: cand, Worktree: ck.name, Mtime: mt})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Mtime != out[j].Mtime {
			return out[i].Mtime > out[j].Mtime
		}
		return out[i].Path < out[j].Path
	})
	return out, true
}

// altFile reports the mtime (unix seconds) of cand when the fs policy serves it
// in the same tree as req, no component of it is a link, and it is a regular
// file. The file is opened through its os.Root with O_NONBLOCK and judged on the
// opened descriptor, so a FIFO swapped in by a box neither blocks nor passes.
func (p fsPolicy) altFile(req fsTarget, cand string) (int64, bool) {
	f, fi, ok := p.openServed(req, cand)
	if !ok {
		return 0, false
	}
	f.Close()
	return fi.ModTime().Unix(), true
}

// openServed opens cand for reading as altFile judges it: no component of it is
// a link, the fs policy serves it in the same tree as req, it is opened through
// its os.Root with O_NONBLOCK, and the opened descriptor is a regular file. The
// caller closes f.
func (p fsPolicy) openServed(req fsTarget, cand string) (f *os.File, fi os.FileInfo, ok bool) {
	return p.openServedBy(req, cand, false)
}

// mentionFile is altFile for the link resolver (fsmention.go): the same answer
// for a boxed request, but a host request follows the links the host owns, as
// /api/fs/read does (openMentioned).
func (p fsPolicy) mentionFile(req fsTarget, cand string) (int64, bool) {
	f, fi, ok := p.openMentioned(req, cand)
	if !ok {
		return 0, false
	}
	f.Close()
	return fi.ModTime().Unix(), true
}

// openMentioned is openServed for the link resolver (#439). A boxed request
// (req.Strict) keeps the link-free rule: a link a box planted is never followed.
// A host request is judged as /api/fs/read judges a typed path: p.resolve follows
// the host's own links, and the path is served only when it ends inside a served
// root, in no denied tree and in no boxed workspace (a target the walk hands to
// os.Root, Strict, is refused here, as t.Strict != req.Strict); it is opened
// through that root's os.Root, so a swapped-in link cannot lead the open out of
// it. A link whose text names a place outside the served folders is refused
// before the walk looks there (linkLeadsToServed). The resolver therefore never
// answers for a host request with a file the file API would not serve for the
// same path.
func (p fsPolicy) openMentioned(req fsTarget, cand string) (*os.File, os.FileInfo, bool) {
	return p.openServedBy(req, cand, !req.Strict)
}

// linkLeadsToServed is the linkCheck a host candidate is walked with: the link's text followed by the components still
// to walk after it, taken one step at a time as the walk takes them (linkMayLeadVia, ".." included), must stay at,
// inside or above a served root or scratch root at every step. A link whose text passes through anywhere else (a
// network mount, an automount, a folder on a hung disk), even if it comes back, is refused from its text alone, so the
// walk never stats a component there: a hover on a name must not stall or mount anything. The steps are lexical, so a
// ".." that follows another link in the text is stepped from where the text says, not from where that link leads; the
// walk reaches that second link next and checks it with its own rest, which holds the ".." (a chain is judged link by
// link). The walk still judges every place it reaches by identity.
//
// So the host resolver confirms a subset of what /api/fs/read serves: a path whose link chain passes through a place
// outside the served folders is served by the file API (it walks it on a click) but never confirmed here (a hover
// would walk it unasked). A wrong guess here only ever refuses a link (a missing name), never serves one.
func (p fsPolicy) linkLeadsToServed(dir, target string, rest []string) bool {
	return p.linkMayLeadVia(dir, target, rest)
}

// openServedBy is the one place a candidate is opened for altFile and the link
// resolver. cand must be absolute and clean. follow lets p.resolve follow host
// links in it (only ever set for a host request); otherwise a link in any
// component refuses it, found by Lstat without following.
func (p fsPolicy) openServedBy(req fsTarget, cand string, follow bool) (f *os.File, fi os.FileInfo, ok bool) {
	if !filepath.IsAbs(cand) || filepath.Clean(cand) != cand {
		return nil, nil, false
	}
	if !follow && !linkFreePath(cand) {
		return nil, nil, false
	}
	var t fsTarget
	var err error
	if follow {
		t, err = p.resolveChecked(cand, p.linkLeadsToServed)
	} else {
		t, err = p.resolve(cand)
	}
	if err != nil || t.Strict != req.Strict || (req.Strict && t.Root != req.Root) {
		return nil, nil, false
	}
	f, err = openFsTarget(t, 0)
	if err != nil {
		return nil, nil, false
	}
	fi, err = f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, nil, false
	}
	return f, fi, true
}

// servesByPath reports, from the path's text alone (no filesystem access), whether dir could be served in req's own tree:
// inside req's boxed root for a boxed request, else inside a served root or a scratch root, by whole components. It is
// the gate a path read from a file the repository's owner writes passes before anything stats it
// (gitrepo.WorktreesByActivity); a true is not a verdict, inGitTree still walks the path afterwards.
func (p fsPolicy) servesByPath(req fsTarget, dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	dir = filepath.Clean(dir)
	if req.Strict {
		return dir == req.Root || strings.HasPrefix(dir, req.Root+string(os.PathSeparator))
	}
	if _, ok := p.rootOf(dir); ok {
		return true
	}
	_, ok := p.underScratch(dir)
	return ok
}

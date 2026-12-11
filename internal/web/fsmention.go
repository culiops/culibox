package web

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/gitrepo"
)

// The link resolver: which file a path or a bare file name the agent printed in
// its terminal ("docs/x.md", "plan.md") names, searched in the agent's own
// checkout first (spec 2026-12-11 open-mentioned-files §5.1, §5.2).
//
// It is read-only and runs no git. Every answer is a regular file confirmed the
// way altFile confirms one, in the same tree as the request's base, so a refused
// token and a missing one get byte-identical answers: only a malformed body or a
// missing or relative base is a 400.
const (
	// maxResolveBody fits 32 tokens of 512 bytes plus the JSON around them
	// (decodeOpBody's 8 KiB does not).
	maxResolveBody   = 24 << 10
	maxResolveTokens = 32
	maxResolveToken  = 512
	// maxResolveCands is the most candidates one token gets; more says the list was cut.
	maxResolveCands = 20
	// maxResolveConfirm bounds the index hits confirmed per token, each an open.
	maxResolveConfirm = 256
	// resolveBudget is how long a request may take before the remaining tokens are
	// answered empty with truncated set.
	resolveBudget = 1500 * time.Millisecond
)

// worktreeListTTL is how long checkoutsFor reuses a repository's list of linked
// worktrees: a hover asks on every new line, and reading a 1,024-entry registry
// each time would cost more than the rest of the lookup.
const (
	worktreeListTTL  = 5 * time.Second
	maxWorktreeLists = 16
)

// worktreesByActivity is gitrepo.WorktreesByActivity, a variable so tests can
// count the registry reads.
var worktreesByActivity = gitrepo.WorktreesByActivity

// checkoutRef is one checkout of base's repository other than base's own.
type checkoutRef struct {
	dir, name string
	// active is the worktree's last activity (gitrepo.WorktreesByActivity); zero
	// for the main checkout, which is not measured.
	active time.Time
}

// checkoutSet is base's own checkout (C0) and the others of its repository.
type checkoutSet struct {
	req fsTarget // base, as the fs policy resolved it
	// top is C0's top, or base itself (link-free) when base is in no repository
	// or the policy does not serve its checkout.
	top string
	// name is "" for the main checkout (and for a base in no repository), else
	// the linked worktree's folder name.
	name string
	// prefix is base relative to top ("." at the top).
	prefix string
	repo   bool
	// others is the main checkout first (when C0 is not it), then the live linked
	// worktrees most active first, without C0, each in req's own tree.
	others []checkoutRef
}

// checkoutsFor judges base and finds its checkouts. It makes every judgment
// the alternates lookup always made: base resolved through the policy, the
// link-free spelling of it in the request's own tree (repository discovery
// compares paths lexically), the checkout's top, main root and common dir each
// judged by path before anything resolves them (they come from a .git file's
// text, which an agent writes in a box, #364), and every other checkout a
// link-free path in the same tree. ok=false: base itself is refused, missing or
// not a folder.
func (s *Server) checkoutsFor(p fsPolicy, base string) (checkoutSet, bool) {
	req, err := p.resolve(base)
	if err != nil {
		return checkoutSet{}, false
	}
	abs, err := realAbs(req)
	if err != nil || !p.inGitTree(req, abs) {
		return checkoutSet{}, false
	}
	if fi, err := os.Lstat(abs); err != nil || !fi.IsDir() {
		return checkoutSet{}, false
	}
	plain := checkoutSet{req: req, top: abs, prefix: "."}
	repo, ok := gitrepo.Locate(abs)
	// A common dir not named .git is a submodule's: not a checkout family.
	if !ok || filepath.Base(repo.Common) != ".git" {
		return plain, true
	}
	root := filepath.Dir(repo.Common)
	for _, x := range []string{repo.Top, root, repo.Common} {
		if !p.servesByPath(req, x) || !p.inGitTree(req, x) {
			return plain, true
		}
	}
	prefix, err := filepath.Rel(repo.Top, abs)
	if err != nil || !(prefix == "." || filepath.IsLocal(prefix)) {
		return plain, true
	}
	cs := checkoutSet{req: req, top: repo.Top, prefix: prefix, repo: true}
	if repo.Top != root {
		cs.name = filepath.Base(repo.Top)
		cs.others = append(cs.others, checkoutRef{dir: root})
	}
	for _, wt := range s.worktreeList(p, req, repo.Common) {
		// A worktree's dir comes from a text file the repository's owner writes: a checkout reached through any
		// link is not served, nor one the fs policy does not serve in the request's own tree. The list may be
		// up to worktreeListTTL old, so each dir is judged by path again under the live policy before inGitTree
		// touches it (a root removed since the list was read, #364).
		if wt.Dir == repo.Top || !p.servesByPath(req, wt.Dir) || !p.inGitTree(req, wt.Dir) {
			continue
		}
		cs.others = append(cs.others, checkoutRef{dir: wt.Dir, name: filepath.Base(wt.Dir), active: wt.Active})
	}
	return cs, true
}

// worktreeListKey: servesByPath answers differently for a boxed request (its
// own root only) and a host one, so the two never share a list.
type worktreeListKey struct {
	common string
	strict bool
	root   string
}

type worktreeList struct {
	at     time.Time
	regMod time.Time // the registry folder's mtime when read
	wts    []gitrepo.Worktree
}

// worktreeLists caches WorktreesByActivity per repository and request tree. The
// cached value is only the dirs that passed the registry's checks and the
// path gate; checkoutsFor still judges each one per request, and every
// candidate file is still confirmed by altFile.
type worktreeLists struct {
	mu sync.Mutex
	m  map[worktreeListKey]worktreeList
}

// worktreeList returns common's live linked worktrees as WorktreesByActivity
// lists them for req's tree, read again when the cached list is older than
// worktreeListTTL or the registry folder's mtime moved (a worktree was added or
// pruned), so a new worktree is seen at once. Accepted (the 5 s ruling): a
// change that leaves the registry folder's mtime alone, such as
// `git worktree move` rewriting an entry's gitdir file, or a new activity
// order, is seen up to worktreeListTTL late, by the resolver's step 4 and by
// /api/fs/alternates alike.
func (s *Server) worktreeList(p fsPolicy, req fsTarget, common string) []gitrepo.Worktree {
	key := worktreeListKey{common: common, strict: req.Strict}
	if req.Strict {
		key.root = req.Root
	}
	var regMod time.Time
	// common passed inGitTree: link-free, in the request's tree. Lstat, so a link named worktrees is not followed.
	if fi, err := lstatFS(filepath.Join(common, "worktrees")); err == nil {
		regMod = fi.ModTime()
	}
	now := s.nameClock()
	c := &s.wtLists
	c.mu.Lock()
	got, ok := c.m[key]
	c.mu.Unlock()
	if ok && got.regMod.Equal(regMod) && now.Sub(got.at) >= 0 && now.Sub(got.at) < worktreeListTTL {
		return got.wts
	}
	wts := worktreesByActivity(common, maxAltRegistry, keepAltWorktrees, func(dir string) bool { return p.servesByPath(req, dir) })
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[worktreeListKey]worktreeList{}
	}
	c.m[key] = worktreeList{at: now, regMod: regMod, wts: wts}
	for len(c.m) > maxWorktreeLists {
		var oldest worktreeListKey
		first := true
		for k, v := range c.m {
			if first || v.at.Before(c.m[oldest].at) {
				oldest, first = k, false
			}
		}
		delete(c.m, oldest)
	}
	return wts
}

type resolveCand struct {
	Path     string         `json:"path"`
	Rel      string         `json:"rel"`
	Worktree string         `json:"worktree"`
	Mtime    int64          `json:"mtime"`
	Match    string         `json:"match"`
	Same     int            `json:"same"`
	Differ   []altCandidate `json:"differ,omitempty"`
}

type resolveResult struct {
	Token      string        `json:"token"`
	Candidates []resolveCand `json:"candidates"`
	More       bool          `json:"more"`
	Elsewhere  bool          `json:"elsewhere"`
}

// handleFsResolve serves POST /api/fs/resolve {base, tokens, detail}: for each
// token, the files it may name, as {results: [...], truncated}. base is the
// folder the client joins relative paths onto (the agent's cwd); it is judged
// through the fs policy, never trusted.
func (s *Server) handleFsResolve(w http.ResponseWriter, r *http.Request) {
	deadline := time.Now().Add(resolveBudget)
	// POST and same-origin for a cookie, as the git reads: belt and braces over csrfGuard.
	if !checkMutationGuard(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxResolveBody)
	var body struct {
		Base   string   `json:"base"`
		Tokens []string `json:"tokens"`
		Detail bool     `json:"detail"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request body")
		return
	}
	if !filepath.IsAbs(body.Base) {
		writeErr(w, http.StatusBadRequest, "bad path")
		return
	}
	if len(body.Tokens) > maxResolveTokens {
		writeErr(w, http.StatusBadRequest, "too many tokens")
		return
	}
	results := emptyResults(body.Tokens)
	truncated := false
	// Every refusal of base answers as a base where nothing is found.
	if p, err := s.fsPolicy(); err == nil {
		if cs, ok := s.checkoutsFor(p, body.Base); ok {
			results, truncated = s.resolveTokens(p, cs, body.Tokens, body.Detail, deadline)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "truncated": truncated})
}

func emptyResults(tokens []string) []resolveResult {
	out := make([]resolveResult, len(tokens))
	for i, t := range tokens {
		out[i] = resolveResult{Token: t, Candidates: []resolveCand{}}
	}
	return out
}

// resolveToken cleans a token: ok=false for one that is empty, absolute, longer
// than 512 bytes, holds a NUL or does not stay below its base once cleaned
// ("../x", "a/../../x"). "./" and inner "a/../" are cleaned away.
func resolveToken(raw string) (string, bool) {
	if raw == "" || len(raw) > maxResolveToken || strings.ContainsRune(raw, 0) || filepath.IsAbs(raw) {
		return "", false
	}
	t := filepath.Clean(raw)
	if t == "." || !filepath.IsLocal(t) {
		return "", false
	}
	return t, true
}

// resolveTokens answers each token in cs's own checkout, in order: an exact path
// (base/t, then top/t), else a suffix (t has a "/") or a bare name in C0's name
// index; the first step that confirms a file ends the search. Past deadline the
// remaining tokens get no candidates and truncated is set, as it is when C0's
// index was cut.
func (s *Server) resolveTokens(p fsPolicy, cs checkoutSet, tokens []string, detail bool, deadline time.Time) ([]resolveResult, bool) {
	out := emptyResults(tokens)
	truncated := false
	var snap *nameSnap // C0's index, built only when a token needs it
	for i, raw := range tokens {
		if time.Now().After(deadline) {
			truncated = true
			break
		}
		t, ok := resolveToken(raw)
		if !ok {
			continue
		}
		cands := s.resolveExact(p, cs, t)
		if len(cands) == 0 {
			var trunc bool
			cands, trunc = s.resolveIndexed(p, cs, t, &snap, deadline)
			truncated = truncated || trunc
		}
		sortResolveCands(cands)
		// more counts only confirmed files: hits the caller may not see must not
		// make a refused name answer differently from a missing one.
		if len(cands) > maxResolveCands {
			cands, out[i].More = cands[:maxResolveCands], true
		}
		if cands != nil {
			out[i].Candidates = cands
		}
	}
	return out, truncated
}

// resolveExact is step 1: base/t, then top/t when that is another path. A stat
// and an open each, no index, so a file named by its path resolves at once.
func (s *Server) resolveExact(p fsPolicy, cs checkoutSet, t string) []resolveCand {
	var out []resolveCand
	seen := ""
	for _, dir := range []string{filepath.Join(cs.top, cs.prefix), cs.top} {
		cand := filepath.Join(dir, t)
		if cand == seen {
			continue
		}
		seen = cand
		if c, ok := s.confirmCand(p, cs, cand, "exact"); ok {
			out = append(out, c)
		}
	}
	return out
}

// resolveIndexed is steps 2 and 3 in C0's name index: a suffix match when t has a
// "/", else a name match. The index is asked as it is first; on a miss it is
// asked once more with onMiss, which rebuilds it when it is older than 2 s, so a
// file created since it was built is found. That second ask is skipped (and
// trunc set) when less than a build's budget is left before deadline, so a
// rebuild cannot carry the request past its cut. trunc: an index used was cut,
// or the second ask was skipped.
func (s *Server) resolveIndexed(p fsPolicy, cs checkoutSet, t string, snap **nameSnap, deadline time.Time) (cands []resolveCand, trunc bool) {
	slash := filepath.ToSlash(t)
	match := "name"
	lookup := (*nameSnap).byNameOf
	if strings.Contains(slash, "/") {
		match, lookup = "suffix", (*nameSnap).bySuffix
	}
	if *snap == nil {
		*snap = s.nameSnapshot(cs.top, false)
	}
	cands = s.confirmHits(p, cs, lookup(*snap, slash), match)
	trunc = (*snap).truncated
	// A refused root's empty snapshot (built zero) is never walked, and a fresh one
	// would come back as it is: only a rebuild is worth the second ask.
	if len(cands) == 0 && !(*snap).built.IsZero() && nameStale(*snap, true, s.nameClock()) {
		if time.Until(deadline) < preferIndexBudget {
			return nil, true
		}
		if again := s.nameSnapshot(cs.top, true); again != *snap {
			*snap = again
			cands = s.confirmHits(p, cs, lookup(again, slash), match)
			trunc = trunc || again.truncated
		}
	}
	return cands, trunc
}

// confirmHits confirms index paths (relative to cs.top, slash-separated). Hits
// the policy refuses by their text alone are dropped first, without a stat or
// an open; then at most maxResolveConfirm of the rest are confirmed. Neither
// step is reported: copies of a name where the caller may not look must not
// change the answer, neither its more flag nor which visible copies the cap
// lets through.
func (s *Server) confirmHits(p fsPolicy, cs checkoutSet, hits []string, match string) []resolveCand {
	var out []resolveCand
	n := 0
	for _, h := range hits {
		cand := filepath.Join(cs.top, filepath.FromSlash(h))
		if p.refusedByPath(cs.req, cand) {
			continue
		}
		if n++; n > maxResolveConfirm {
			break
		}
		if c, ok := s.confirmCand(p, cs, cand, match); ok {
			out = append(out, c)
		}
	}
	return out
}

// refusedByPath reports, from cand's text alone, that altFile would refuse it:
// it is not served in req's tree (servesByPath), it lies in a denied tree, or,
// for a host request, in a boxed workspace. A false is no verdict: altFile still
// judges the file by identity. A tree reached by another spelling (a bind mount)
// passes here and is refused there.
func (p fsPolicy) refusedByPath(req fsTarget, cand string) bool {
	if !p.servesByPath(req, cand) {
		return true
	}
	under := func(dirs []string) bool {
		for _, d := range dirs {
			if cand == d || strings.HasPrefix(cand, d+string(os.PathSeparator)) {
				return true
			}
		}
		return false
	}
	return under(p.deniedPaths) || (!req.Strict && under(p.containedPaths))
}

// confirmCand answers cand when it lies below cs.top and altFile confirms it: a
// regular file the policy serves in the request's own tree, reached through no
// link, opened without blocking.
func (s *Server) confirmCand(p fsPolicy, cs checkoutSet, cand, match string) (resolveCand, bool) {
	rel, err := filepath.Rel(cs.top, cand)
	if err != nil || !filepath.IsLocal(rel) {
		return resolveCand{}, false
	}
	mt, ok := p.altFile(cs.req, cand)
	if !ok {
		return resolveCand{}, false
	}
	return resolveCand{Path: cand, Rel: filepath.ToSlash(rel), Worktree: cs.name, Mtime: mt, Match: match}, true
}

// sortResolveCands orders newest modified first, then by path.
func sortResolveCands(c []resolveCand) {
	sort.Slice(c, func(i, j int) bool {
		if c[i].Mtime != c[j].Mtime {
			return c[i].Mtime > c[j].Mtime
		}
		return c[i].Path < c[j].Path
	})
}

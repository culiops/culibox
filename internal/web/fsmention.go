package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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
// way altFile confirms one, in the same tree as the request's base (for a host
// request also through links the host owns, as /api/fs/read serves them, #439;
// a boxed request is refused every link), so a refused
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
	// maxElsewhereIndexes is how many other checkouts, the most recently active,
	// step 4 searches by suffix or name (an exact path is tried in all of them):
	// it bounds the indexes one miss can build on a clone with many worktrees.
	maxElsewhereIndexes = 8
	// maxDiffer is the most different versions listed for one file.
	maxDiffer = 20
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
	// active is the checkout's last activity: the newest mtime of the regular
	// files index and HEAD in its git dir (gitrepo.WorktreesByActivity for a
	// linked worktree, checkoutActivity for the main checkout); zero when neither is one.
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
	// others is the main checkout (when C0 is not it) and the live linked
	// worktrees, most active first, without C0, each in req's own tree. The main
	// checkout goes before the worktrees exactly as active as it.
	others []checkoutRef
}

// in is the set for searching the other checkout o: o as C0, with cs's request,
// base prefix and repository.
func (cs checkoutSet) in(o checkoutRef) checkoutSet {
	return checkoutSet{req: cs.req, top: o.dir, name: o.name, prefix: cs.prefix, repo: true}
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
	var main *checkoutRef
	if repo.Top != root {
		cs.name = filepath.Base(repo.Top)
		main = &checkoutRef{dir: root, active: checkoutActivity(repo.Common)}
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
	if main != nil {
		// The list is already most active first: the main checkout goes before the first one no more active than it.
		i := sort.Search(len(cs.others), func(i int) bool { return !cs.others[i].active.After(main.active) })
		cs.others = slices.Insert(cs.others, i, *main)
	}
	return cs, true
}

// checkoutActivity is the main checkout's last activity, by the rule
// gitrepo.WorktreesByActivity applies to a linked worktree: the newest mtime of
// the regular files <common>/index and <common>/HEAD, each Lstat'ed, so a link
// planted there cannot make the checkout look busy. common passed inGitTree.
func checkoutActivity(common string) time.Time {
	var newest time.Time
	for _, n := range []string{"index", "HEAD"} {
		if fi, err := lstatFS(filepath.Join(common, n)); err == nil && fi.Mode().IsRegular() && fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
	}
	return newest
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
// candidate file is still confirmed (confirmCand).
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
			results, truncated = s.resolveTokens(r.Context(), p, cs, body.Tokens, body.Detail, deadline)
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
// index, else (step 4) the other checkouts, whose answers are elsewhere; the
// first step that confirms a file ends the search. Past deadline the remaining
// tokens get no candidates and truncated is set, as it is when an index used
// was cut.
//
// detail (a click, never a hover) adds the work that reads file contents: step
// 4's identical copies are merged (same counts them), and each C0 candidate
// lists the different, newer versions in the other checkouts (differ).
func (s *Server) resolveTokens(ctx context.Context, p fsPolicy, cs checkoutSet, tokens []string, detail bool, deadline time.Time) ([]resolveResult, bool) {
	out := emptyResults(tokens)
	truncated := false
	var snap *nameSnap // C0's index, built only when a token needs it
	for i, raw := range tokens {
		if ctx.Err() != nil || time.Now().After(deadline) {
			truncated = true
			break
		}
		t, ok := resolveToken(raw)
		if !ok {
			continue
		}
		cands := s.resolveExact(p, cs, t)
		var trunc, skipped bool
		if len(cands) == 0 {
			cands, trunc, skipped = s.resolveIndexed(ctx, p, cs, t, &snap, deadline)
			truncated = truncated || trunc
		}
		// Step 4 only when C0 was searched to the end: a C0 search cut for time may
		// have missed C0's own copy, which must win over every other. Accepted: an
		// index cut by its own build budget (truncated, not skipped) still lets step 4
		// run, so such a copy can lose to another checkout's; a file-cap cut must not
		// turn step 4 off.
		elsewhere := false
		if len(cands) == 0 && !skipped && len(cs.others) > 0 {
			cands, trunc = s.resolveElsewhere(ctx, p, cs, t, deadline)
			truncated = truncated || trunc
			elsewhere = len(cands) > 0
		}
		sortResolveCands(cands)
		if detail && elsewhere {
			cands, trunc = mergeSame(ctx, p, cs.req, cands, deadline)
			truncated = truncated || trunc
		}
		// more counts only confirmed files: hits the caller may not see must not
		// make a refused name answer differently from a missing one.
		if len(cands) > maxResolveCands {
			cands, out[i].More = cands[:maxResolveCands], true
		}
		if detail && !elsewhere {
			for j := range cands {
				cands[j].Differ, trunc = differFor(ctx, p, cs, cands[j], deadline)
				truncated = truncated || trunc
			}
		}
		if cands != nil {
			out[i].Candidates = cands
		}
		out[i].Elsewhere = elsewhere
	}
	return out, truncated
}

// resolveExact is step 1: base/t, then top/t when that is another path (step 4
// asks it for each other checkout). A few Lstats and an open each, no index, so
// a file named by its path resolves at once.
func (s *Server) resolveExact(p fsPolicy, cs checkoutSet, t string) []resolveCand {
	var out []resolveCand
	seen := ""
	for _, dir := range []string{filepath.Join(cs.top, cs.prefix), cs.top} {
		cand := filepath.Join(dir, t)
		if cand == seen {
			continue
		}
		seen = cand
		// Judged by its text first, as index hits are: a refused path is never stat'ed.
		if p.refusedByPath(cs.req, cand) || !presentBelow(cs.top, cand, !cs.req.Strict) {
			continue
		}
		if c, ok := s.confirmCand(p, cs, cand, "exact"); ok {
			out = append(out, c)
		}
	}
	return out
}

// presentBelow is a cheap gate before the full check, which step 4 would
// otherwise pay in full for a missing token in every other checkout: cand is an
// entry below top. The components below top are Lstat'ed from the top down and
// the walk stops at the first one missing or not a folder, so it never looks
// through a link. At a link it says no (a boxed request refuses every link), or,
// for a host request (hostLinks), stops and says yes: where the link leads is
// for the full check to judge, nothing past the link is touched here. top is
// link-free (checkoutsFor judged it); a true is no verdict.
func presentBelow(top, cand string, hostLinks bool) bool {
	rel, err := filepath.Rel(top, cand)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	parts := strings.Split(rel, string(os.PathSeparator))
	cur := top
	for i, c := range parts {
		cur = filepath.Join(cur, c)
		fi, err := lstatFS(cur)
		if err != nil {
			return false
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return hostLinks
		}
		if i < len(parts)-1 && !fi.IsDir() {
			return false
		}
	}
	return true
}

// resolveIndexed is steps 2 and 3 in C0's name index: a suffix match when t has a
// "/", else a name match. The index is asked as it is first; on a miss it is
// asked once more with onMiss, which rebuilds it when it is older than 2 s, so a
// file created since it was built is found. That second ask is skipped (and
// trunc and skipped set) when less than a build's budget is left before
// deadline, so a rebuild cannot carry the request past its cut; a build that
// still outlives the cut is not waited for (nameSnapshotBy), which sets trunc
// and skipped too. trunc: an index used was cut, or the second ask was skipped.
func (s *Server) resolveIndexed(ctx context.Context, p fsPolicy, cs checkoutSet, t string, snap **nameSnap, deadline time.Time) (cands []resolveCand, trunc, skipped bool) {
	slash, match, lookup := indexLookup(t)
	if *snap == nil {
		*snap = s.nameSnapshotBy(ctx, cs.top, false, deadline)
	}
	// The build outlived the request: C0 was not searched, so step 4 may not answer in its place.
	if (*snap).pending {
		return nil, true, true
	}
	cands = s.confirmHits(p, cs, lookup(*snap, slash), match)
	trunc = (*snap).truncated
	// A refused root's empty snapshot (built zero) is never walked, and a fresh one
	// would come back as it is: only a rebuild is worth the second ask.
	if len(cands) == 0 && !(*snap).built.IsZero() && nameStale(*snap, true, s.nameClock()) {
		if ctx.Err() != nil || time.Until(deadline) < preferIndexBudget {
			return nil, true, true
		}
		again := s.nameSnapshotBy(ctx, cs.top, true, deadline)
		if again.pending {
			return nil, true, true
		}
		if again != *snap {
			*snap = again
			cands = s.confirmHits(p, cs, lookup(again, slash), match)
			trunc = trunc || again.truncated
		}
	}
	return cands, trunc, false
}

// indexLookup picks the index question for token t: a suffix match when t has a
// "/", else a name match, asked with t in slash form.
func indexLookup(t string) (slash, match string, lookup func(*nameSnap, string) []string) {
	slash = filepath.ToSlash(t)
	if strings.Contains(slash, "/") {
		return slash, "suffix", (*nameSnap).bySuffix
	}
	return slash, "name", (*nameSnap).byNameOf
}

// resolveElsewhere is step 4, asked only when C0 holds nothing for t: the exact
// paths (top/prefix/t, then top/t) in every other checkout; if none is there, a
// suffix or name match in the indexes of the maxElsewhereIndexes most active.
// Those indexes are asked as they are (onMiss false): only C0's index rebuilds
// on a miss. Their hits are judged by path and confirmed like C0's. An index
// that would have to be built is skipped (trunc set) when less than a build's
// budget is left before deadline.
func (s *Server) resolveElsewhere(ctx context.Context, p fsPolicy, cs checkoutSet, t string, deadline time.Time) (cands []resolveCand, trunc bool) {
	for _, o := range cs.others {
		if ctx.Err() != nil || time.Now().After(deadline) {
			return cands, true
		}
		cands = append(cands, s.resolveExact(p, cs.in(o), t)...)
	}
	if len(cands) > 0 {
		return cands, false
	}
	slash, match, lookup := indexLookup(t)
	for i, o := range cs.others {
		if i == maxElsewhereIndexes {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return cands, true
		}
		if time.Until(deadline) < preferIndexBudget && s.nameWouldBuild(o.dir) {
			trunc = true
			continue
		}
		snap := s.nameSnapshotBy(ctx, o.dir, false, deadline)
		cands = append(cands, s.confirmHits(p, cs.in(o), lookup(snap, slash), match)...)
		trunc = trunc || snap.truncated
	}
	return cands, trunc
}

// nameWouldBuild reports whether nameSnapshot(root, false) would walk root now:
// root may be walked and has no fresh index.
func (s *Server) nameWouldBuild(root string) bool {
	if e := s.nameIdx.peek(root); e != nil && !nameStale(e.get(), false, s.nameClock()) {
		return false
	}
	_, ok := s.nameRoot(root)
	return ok
}

// mergeSame merges step 4's copies of one file: candidates (newest first) with
// the same repository-relative path and provably the same content (sameFile)
// become the newest of them, whose same counts the others. The deadline is
// checked before every comparison: past it, the candidate at hand and the rest
// are kept unmerged and trunc set.
func mergeSame(ctx context.Context, p fsPolicy, req fsTarget, cands []resolveCand, deadline time.Time) (out []resolveCand, trunc bool) {
	for i, c := range cands {
		merged := false
		for k := range out {
			if out[k].Rel != c.Rel {
				continue
			}
			if ctx.Err() != nil || time.Now().After(deadline) {
				return append(out, cands[i:]...), true
			}
			if sameFile(p, req, out[k].Path, c.Path) {
				out[k].Same++
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, c)
		}
	}
	return out, false
}

// differFor lists the other checkouts' copies of C0's candidate c (the same
// repository-relative path) that are newer and provably different: a copy that
// cannot be compared is not offered, and when C0's file cannot be read nothing
// is. Each copy is opened as confirmCand opens one (openMentioned); C0's file is read once, at the
// first newer copy. Newest first, at most maxDiffer; nil when there is none.
// Past deadline the list so far is returned with trunc set.
func differFor(ctx context.Context, p fsPolicy, cs checkoutSet, c resolveCand, deadline time.Time) (out []altCandidate, trunc bool) {
	var ref *servedFile
	for _, o := range cs.others {
		if ctx.Err() != nil || time.Now().After(deadline) {
			trunc = true
			break
		}
		cand := filepath.Join(o.dir, filepath.FromSlash(c.Rel))
		if r, err := filepath.Rel(o.dir, cand); err != nil || !filepath.IsLocal(r) {
			continue
		}
		f, fi, ok := p.openJudged(cs.req, cand)
		if !ok {
			continue
		}
		mt := fi.ModTime().Unix()
		if mt > c.Mtime {
			if ref == nil {
				r, ok := readServed(p, cs.req, c.Path)
				if !ok {
					f.Close()
					return nil, trunc
				}
				ref = &r
			}
			if same, ok := ref.matches(f, fi); ok && !same {
				out = append(out, altCandidate{Path: cand, Worktree: o.name, Mtime: mt})
			}
		}
		f.Close()
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Mtime != out[j].Mtime {
			return out[i].Mtime > out[j].Mtime
		}
		return out[i].Path < out[j].Path
	})
	if len(out) > maxDiffer {
		out = out[:maxDiffer]
	}
	return out, trunc
}

// sameFile reports that a and b provably hold the same content: both regular
// files served in req's tree (judged by their text, then opened as confirmCand
// opens one, openMentioned: a boxed request follows no link, a host request the
// host's own, through the policy's os.Root, non-blocking, judged on the
// descriptor), equal in size, and byte for byte equal when at most
// maxTextBytes, else equal in mtime. A file that cannot be opened or read is
// never the same as anything.
func sameFile(p fsPolicy, req fsTarget, a, b string) bool {
	same, ok := compareFiles(p, req, a, b)
	return ok && same
}

// compareFiles compares a and b as sameFile describes. ok=false: either could
// not be opened or read, so the files are neither the same nor provably
// different.
func compareFiles(p fsPolicy, req fsTarget, a, b string) (same, ok bool) {
	if p.refusedByPath(req, b) {
		return false, false
	}
	ra, ok := readServed(p, req, a)
	if !ok {
		return false, false
	}
	fb, ib, ok := p.openJudged(req, b)
	if !ok {
		return false, false
	}
	defer fb.Close()
	return ra.matches(fb, ib)
}

// openJudged is openMentioned for a path judged by its text first: a path the
// policy refuses by text is never stat'ed or opened.
func (p fsPolicy) openJudged(req fsTarget, path string) (*os.File, os.FileInfo, bool) {
	if p.refusedByPath(req, path) {
		return nil, nil, false
	}
	return p.openMentioned(req, path)
}

// servedFile is what a comparison needs of one file: its size and mtime, and
// its bytes when it is at most maxTextBytes.
type servedFile struct {
	size int64
	mod  time.Time
	data []byte
}

// readServed opens path through openJudged and reads it for comparisons.
func readServed(p fsPolicy, req fsTarget, path string) (servedFile, bool) {
	f, fi, ok := p.openJudged(req, path)
	if !ok {
		return servedFile{}, false
	}
	defer f.Close()
	sf := servedFile{size: fi.Size(), mod: fi.ModTime()}
	if sf.size <= maxTextBytes {
		data, err := io.ReadAll(io.LimitReader(f, maxTextBytes))
		if err != nil {
			return servedFile{}, false
		}
		sf.data = data
	}
	return sf, true
}

// matches compares the opened file f (fi its stat) with sf: a size apart is
// different; above maxTextBytes an equal mtime is the same; else the bytes
// decide, at most maxTextBytes of f read. ok=false: f could not be read.
func (sf servedFile) matches(f *os.File, fi os.FileInfo) (same, ok bool) {
	if fi.Size() != sf.size {
		return false, true
	}
	if sf.size > maxTextBytes {
		return fi.ModTime().Equal(sf.mod), true
	}
	data, err := io.ReadAll(io.LimitReader(f, maxTextBytes))
	if err != nil {
		return false, false
	}
	return bytes.Equal(data, sf.data), true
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

// refusedByPath reports, from cand's text alone, that the confirmation
// would refuse it: it is not served in req's tree (servesByPath), it lies in a denied tree, or,
// for a host request, in a boxed workspace. A false is no verdict: the open
// (openMentioned) still judges the file by identity. A tree reached by another spelling (a bind mount)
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

// confirmCand answers cand when it lies below cs.top and the policy confirms it
// (mentionFile): a regular file served in the request's own tree, opened without
// blocking. A boxed request is refused any link in the path; a host request
// follows the host's own links as /api/fs/read does (#439).
func (s *Server) confirmCand(p fsPolicy, cs checkoutSet, cand, match string) (resolveCand, bool) {
	rel, err := filepath.Rel(cs.top, cand)
	if err != nil || !filepath.IsLocal(rel) {
		return resolveCand{}, false
	}
	mt, ok := p.mentionFile(cs.req, cand)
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

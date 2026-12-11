package web

import (
	"context"
	"log"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// The file-name index behind the link resolver: for one checkout, every file
// name and the paths that carry it, so a bare name in terminal output ("plan.md")
// finds its file without a search per keystroke. It reuses walkTree, so it shares
// the walker's skip list and its rule for linked worktrees nested below the root.
//
// Unlike fileIndex, a snapshot is never served stale while a rebuild runs in the
// background: a cold root, and a root past its age, are built before the caller
// gets an answer, and every concurrent caller waits for that one build. "The
// index is still being built" must never read as "the file is not there". A
// caller with a deadline waits no longer than it (plus nameWaitGrace) and then
// gets an empty snapshot marked truncated and pending, while the build carries on
// and is kept for the next caller.
const (
	// maxNameIndexes bounds the cache. The resolver searches the agent's checkout
	// and up to 8 others, so 9 indexes are live at once; 8 would rebuild one on
	// every miss.
	maxNameIndexes = 16
	// nameIndexTTL is how old a snapshot gets before any caller rebuilds it.
	nameIndexTTL = 60 * time.Second
	// nameIndexMissAge is how old a snapshot must be before a miss rebuilds it:
	// a file created seconds ago links on the next miss, and a page full of
	// non-file words cannot start a walk more than once per this long.
	nameIndexMissAge = 2 * time.Second
	// nameWaitGrace is how long past its deadline a caller still waits for a build
	// it joined: a build that ends just after the request's cut still answers it
	// (the walk's own budget is 1 s, inside the 1.5 s cut), one stalled longer
	// (a hung disk, a pathological folder) holds no request.
	nameWaitGrace = 250 * time.Millisecond
)

// nameCacheBytes bounds the path text all cached name indexes hold together: past it the least recently used are
// dropped. A variable so a test can lower it.
var nameCacheBytes = 64 << 20

// nameWalk is the walk a name index runs. A package variable so tests can count
// builds, slow them down and lower their bounds.
var nameWalk = walkTree

// nameSnap is one finished build, immutable once published: share it freely.
type nameSnap struct {
	root string
	// byName maps a file name to its paths relative to root (slash-separated),
	// sorted.
	byName map[string][]string
	// truncated: the walk hit a cap or its budget, so the index may lack files.
	truncated bool
	// pending: no index yet, the caller stopped waiting for the build at its
	// deadline. Empty and truncated; never cached.
	pending bool
	built   time.Time
	// bytes is the path text the index holds, counted against nameCacheBytes.
	bytes int
}

// byNameOf returns the paths whose file name is name. The result is a copy.
func (n *nameSnap) byNameOf(name string) []string {
	return slices.Clone(n.byName[name])
}

// bySuffix returns the paths that equal t or end with "/"+t, matched on whole
// folder names. t is a cleaned, relative, slash path: the caller cleans tokens.
func (n *nameSnap) bySuffix(t string) []string {
	var out []string
	for _, p := range n.byName[path.Base(t)] {
		if p == t || strings.HasSuffix(p, "/"+t) {
			out = append(out, p)
		}
	}
	return out
}

// nameEntry is one root's slot. At most one build of a root runs at a time
// (building), so concurrent callers wait on one walk instead of starting their
// own, and a build of one root never holds up another.
type nameEntry struct {
	mu       sync.Mutex // guards snap and building: a warm read never waits on a build
	snap     *nameSnap
	building *nameBuild // the build in flight, nil when none
}

// nameBuild is one build in flight: snap is set before done is closed.
type nameBuild struct {
	done chan struct{}
	snap *nameSnap
}

func (e *nameEntry) get() *nameSnap {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snap
}

// nameCache is an LRU of nameEntry by root. The zero value is ready to use.
type nameCache struct {
	mu      sync.Mutex
	entries map[string]*nameEntry
	order   []string // least recently used first
}

// peek returns root's slot without creating one, and marks it most recently
// used. nil when there is none.
func (c *nameCache) peek(root string) *nameEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[root]
	if !ok {
		return nil
	}
	if i := slices.Index(c.order, root); i >= 0 {
		c.order = slices.Delete(c.order, i, i+1)
	}
	c.order = append(c.order, root)
	return e
}

// entry returns root's slot, creating it, marks it most recently used and
// evicts past maxNameIndexes. An evicted slot that is still building finishes
// for the callers already waiting on it and is then dropped.
func (c *nameCache) entry(root string) *nameEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]*nameEntry{}
	}
	e, ok := c.entries[root]
	if !ok {
		e = &nameEntry{}
		c.entries[root] = e
	} else if i := slices.Index(c.order, root); i >= 0 {
		c.order = slices.Delete(c.order, i, i+1)
	}
	c.order = append(c.order, root)
	for len(c.order) > maxNameIndexes {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
	return e
}

// trim drops the least recently used indexes other than keep's while the path
// text of every cached index together is over nameCacheBytes. A dropped slot
// still building finishes for the callers already waiting on it.
func (c *nameCache) trim(keep string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := func(root string) int {
		if sn := c.entries[root].get(); sn != nil {
			return sn.bytes
		}
		return 0
	}
	total := 0
	for _, r := range c.order {
		total += held(r)
	}
	for i := 0; total > nameCacheBytes && i < len(c.order); {
		r := c.order[i]
		if r == keep {
			i++
			continue
		}
		total -= held(r)
		delete(c.entries, r)
		c.order = slices.Delete(c.order, i, i+1)
	}
}

func (s *Server) nameClock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// nameStale reports whether snap must be rebuilt for this call.
func nameStale(sn *nameSnap, onMiss bool, now time.Time) bool {
	if sn == nil {
		return true
	}
	age := now.Sub(sn.built)
	return age > nameIndexTTL || (onMiss && age > nameIndexMissAge)
}

// nameSnapshot returns the file-name index of the checkout at root, which must
// be an absolute path with its links resolved. A root with no index, or an index
// older than 60 s, is built before this returns; onMiss (the caller found
// nothing) does the same once the index is older than 2 s, which bounds
// rebuilds to one per 2 s per root. Anything else gets the cached snapshot.
//
// A root that Go to file would not walk (outside every served root, $HOME
// itself, a skipped folder or anything below one) gets an empty snapshot that is
// not walked, not cached and takes no cache slot. A cached index is served
// without asking again: a refused root never gets one.
//
// An entry evicted while it builds can see a second, concurrent walk for the
// same root start; accepted, as 16 slots are far more than the roughly 9 roots
// live at once.
//
// It waits for a build as long as it takes; nameSnapshotBy is the same with a
// deadline.
func (s *Server) nameSnapshot(root string, onMiss bool) *nameSnap {
	return s.nameSnapshotBy(context.Background(), root, onMiss, time.Time{})
}

// nameSnapshotBy is nameSnapshot for a caller that must answer by deadline
// (zero: none). A build it starts or joins runs in its own goroutine; once
// deadline plus nameWaitGrace has passed the caller stops waiting and gets an
// empty snapshot marked truncated and pending, and the build, bounded by its own
// budget, finishes for the next caller. A cancelled ctx (the request went away) ends the wait the same way.
func (s *Server) nameSnapshotBy(ctx context.Context, root string, onMiss bool, deadline time.Time) *nameSnap {
	if e := s.nameIdx.peek(root); e != nil {
		if sn := e.get(); !nameStale(sn, onMiss, s.nameClock()) {
			return sn
		}
	}
	nr, ok := s.nameRoot(root)
	if !ok {
		return &nameSnap{root: root, byName: map[string][]string{}}
	}
	e := s.nameIdx.entry(root)
	e.mu.Lock()
	// A build that just finished may have made the index fresh.
	if sn := e.snap; !nameStale(sn, onMiss, s.nameClock()) {
		e.mu.Unlock()
		return sn
	}
	b := e.building
	if b == nil {
		b = &nameBuild{done: make(chan struct{})}
		e.building = b
		go s.runNameBuild(e, b, root, nr)
	}
	e.mu.Unlock()
	if deadline.IsZero() {
		<-b.done
		return b.snap
	}
	wait := time.NewTimer(time.Until(deadline) + nameWaitGrace)
	defer wait.Stop()
	select {
	case <-b.done:
		return b.snap
	case <-wait.C:
		return &nameSnap{root: root, byName: map[string][]string{}, truncated: true, pending: true}
	case <-ctx.Done(): // the caller is gone: stop waiting, the build finishes for the next one
		return &nameSnap{root: root, byName: map[string][]string{}, truncated: true, pending: true}
	}
}

// runNameBuild walks root for the build b of slot e, publishes the snapshot in
// e and then wakes b's waiters. A walk that panics publishes nothing: its waiters
// get an empty pending snapshot and the next caller builds again.
func (s *Server) runNameBuild(e *nameEntry, b *nameBuild, root string, nr nameRootWalk) {
	var sn *nameSnap
	defer func() {
		if sn == nil {
			if r := recover(); r != nil {
				log.Printf("files: the name index of %s failed: %v", root, r)
			}
			sn = &nameSnap{root: root, byName: map[string][]string{}, truncated: true, pending: true}
		}
		e.mu.Lock()
		if !sn.pending {
			e.snap = sn
		}
		e.building = nil
		e.mu.Unlock()
		if !sn.pending {
			s.nameIdx.trim(root)
		}
		b.snap = sn
		close(b.done)
	}()
	sn = s.buildNames(root, nr)
}

// nameRootWalk is what the gate decides about a root's walk.
type nameRootWalk struct {
	relPrefix string
	noRelSkip bool
	// skip is the folders below root the walk never enters (nameSkipTrees).
	skip map[string]bool
}

// nameRoot is the gate: whether root may be walked, and the walk's relPrefix
// and noRelSkip, set as preferIndexIn's callers set them so the $HOME skip list
// applies to a folder under home and never under an added root, plus the
// folders it skips. A root in a denied tree is refused. Pure: it reads the
// policy and the path, never the cache.
func (s *Server) nameRoot(root string) (nameRootWalk, bool) {
	pol, err := s.fsPolicy()
	if err != nil {
		return nameRootWalk{}, false
	}
	proot, in := pol.rootOf(root)
	if !in || underAny(pol.deniedPaths, root) {
		return nameRootWalk{}, false
	}
	rel, err := filepath.Rel(proot, root)
	if err != nil {
		return nameRootWalk{}, false
	}
	underHome := proot == pol.roots[0]
	if walkRootRefused(rel, underHome) {
		return nameRootWalk{}, false
	}
	nr := nameRootWalk{noRelSkip: !underHome, skip: nameSkipTrees(pol, root)}
	if rel != "." {
		nr.relPrefix = filepath.ToSlash(rel)
	}
	return nr, true
}

// nameSkipTrees is the folders strictly below root a name index never lists,
// judged by their text as refusedByPath judges a hit: every denied tree, and,
// when root is not itself in a boxed workspace (the index then serves host
// requests, which never see one), every boxed workspace. Files the caller may
// not see then neither fill the index's caps nor mark it truncated. nil: none.
func nameSkipTrees(pol fsPolicy, root string) map[string]bool {
	var skip map[string]bool
	add := func(dirs []string) {
		prefix := root + string(filepath.Separator)
		for _, d := range dirs {
			if strings.HasPrefix(d, prefix) {
				if skip == nil {
					skip = map[string]bool{}
				}
				skip[d] = true
			}
		}
	}
	add(pol.deniedPaths)
	if !underAny(pol.containedPaths, root) {
		add(pol.containedPaths)
	}
	return skip
}

// buildNames walks root. built is the time the walk STARTED, so a file created
// while it ran counts as newer than the snapshot and a miss can pick it up.
func (s *Server) buildNames(root string, nr nameRootWalk) *nameSnap {
	started := s.nameClock()
	b := walkBounds{
		root:       root,
		maxPaths:   maxIndexPaths,
		maxPerRoot: maxPerRootPaths,
		maxDepth:   maxIndexDepth,
		budget:     preferIndexBudget,
		// maxDirs and maxPerRootDirs stay 0: this walk records no folders.
		relPrefix: nr.relPrefix,
		noRelSkip: nr.noRelSkip,
		maxBytes:  maxIndexBytes,
		skipTrees: nr.skip,
		// root is resolved and was judged by its path: a link swapped in above it since is not followed.
		linkFree: true,
	}
	// One checkout is one project: its own folders get no per-top-level cap.
	if isCheckoutTop(root) {
		b.maxPerRoot = maxIndexPaths
	}
	files, trunc, _, _ := nameWalk(b)
	byName := make(map[string][]string, len(files))
	held := 0
	for _, f := range files {
		// rel is in the OS spelling; baseStart is a byte offset that ToSlash
		// does not move.
		rel := filepath.ToSlash(f.rel)
		name := rel[f.baseStart:]
		// A file named .git is a linked worktree's or a submodule's pointer, kept by git, never a file an agent names: the
		// walk lists it (Go to file's own file index shares that walk and keeps it), the name index, which the resolver
		// uses (Go to file's resolver call included), does not.
		if name == ".git" {
			continue
		}
		byName[name] = append(byName[name], rel)
		held += len(rel)
	}
	for _, paths := range byName {
		slices.Sort(paths)
	}
	return &nameSnap{root: root, byName: byName, truncated: trunc, built: started, bytes: held}
}

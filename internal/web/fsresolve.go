package web

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/culiops/culibox/internal/wsroots"
)

// BoxTrees is the box-writable host trees the fs API must not trust.
type BoxTrees struct {
	Denied    []string // refused outright: the data dir, the box state root
	Contained []string // boxed workspace roots; served only through os.Root
}

// fsTarget is where an fs request lands. A host target (Strict false) is fully
// resolved below a served root, as the old EvalSymlinks check did. A strict target is inside a
// boxed workspace: Rel is the UNRESOLVED remainder and must only be opened
// through os.Root(Root), which refuses any box-planted link that leaves it.
type fsTarget struct {
	Root   string // resolved dir the os.Root opens (the served root for host paths, W for strict)
	Rel    string // below Root, "." for Root; host: fully resolved; strict: unresolved remainder
	Abs    string // filepath.Join(Root, Rel), returned to the client
	Strict bool
	// ReadOnly is set once the walk touched a scratch root (the folder itself, a
	// path under it, or a link through it), wherever links led afterwards. Every
	// mutation refuses it, so a scratch path can never be used to write — not
	// into the scratch folder and not into $HOME through a link in it.
	ReadOnly bool
}

// fileKey is a directory's identity. Tree membership is decided by identity, not
// by path string: on macOS (APFS, case- and normalization-insensitive by default)
// two different strings can name the same directory, and a prefix check would let
// one of them past.
type fileKey struct {
	dev uint64
	ino uint64
}

func keyOf(fi os.FileInfo) (fileKey, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fileKey{}, fmt.Errorf("no stat identity for %s", fi.Name())
	}
	// Dev is int32 on darwin and uint64 on linux.
	return fileKey{dev: uint64(st.Dev), ino: st.Ino}, nil
}

// statKey is the identity of path after following links; ok is false when the
// path cannot be stat'ed.
func statKey(path string) (fileKey, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return fileKey{}, false
	}
	k, err := keyOf(fi)
	return k, err == nil
}

// fsPolicy is a snapshot of the boxed trees, keyed by identity, for one request
// (or one batch, see handleFsSearch). It is not the boundary for strict paths —
// os.Root is — so a box racing the snapshot gains nothing.
type fsPolicy struct {
	// roots is every served root, resolved, home first. Anything outside all of
	// them (and the scratch folders) is refused; see rootOf.
	roots     []string
	denied    map[fileKey]struct{}
	contained map[fileKey]struct{}
	// scratch is the accepted Claude Code temp folders (claude-<uid>), identity
	// to resolved path. Readable, never writable.
	scratch map[fileKey]string
	// guarded is every kept denied or contained root plus all of its ancestors.
	// Removing or renaming one of those directories would change what the policy
	// sees (a renamed workspace is no longer contained, a renamed data dir no
	// longer denied), so rename and delete refuse them; see guardsTree.
	guarded map[fileKey]struct{}
	// deniedOrAbove is every denied root plus all of its ancestors, by
	// identity: a directory in it would carry a denied tree along if it were
	// handed out whole (the git status mounts, see gitapi.go).
	deniedOrAbove map[fileKey]struct{}
	// spellings is how home, the kept roots and the kept scratch folders were written before they were resolved (home
	// through a link, macOS's /tmp for /private/tmp), plus each one's spelling through a link at the top of the
	// filesystem (topLinkAliases), since an extra root is stored resolved. It decides nothing about access: linkMayLead only uses it to say a
	// link's target text may lead in, which the full walk then judges.
	spellings []string
	// deniedPaths and containedPaths are the kept denied and contained roots, resolved, as text. They decide
	// nothing on their own (identity does, above): the name resolver uses them to drop index hits it would refuse
	// before it spends its confirm budget on them (fsmention.go, refusedByPath).
	deniedPaths, containedPaths []string
}

// linkAlias is a symlink directly under the filesystem's top (link, e.g. /tmp) and the path its text names, read
// lexically (target, e.g. /private/tmp).
type linkAlias struct{ link, target string }

// readTopLinks lists the symlinks directly in dir (in production "/"): one directory read and one Readlink per link,
// nothing below them is followed or stat'ed.
func readTopLinks(dir string) []linkAlias {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []linkAlias
	for _, e := range ents {
		if e.Type()&os.ModeSymlink == 0 {
			continue
		}
		link := filepath.Join(dir, e.Name())
		text, err := os.Readlink(link)
		if err != nil || text == "" {
			continue
		}
		if !filepath.IsAbs(text) {
			text = filepath.Join(dir, text)
		}
		out = append(out, linkAlias{link: link, target: filepath.Clean(text)})
	}
	return out
}

// topLinkAliases is the symlinks directly under "/" (macOS: /tmp, /var and /etc into /private), read once per process;
// a variable so a test can stand a temp dir in for "/".
var topLinkAliases = sync.OnceValue(func() []linkAlias { return readTopLinks("/") })

// touchesAny reports whether resolved path p is, is inside, or contains any of
// the resolved dirs, compared by whole path components (so /a/data2 is not
// inside /a/data).
func touchesAny(p string, dirs []string) bool {
	sep := string(os.PathSeparator)
	for _, d := range dirs {
		if p == d || strings.HasPrefix(p, d+sep) || strings.HasPrefix(d, p+sep) {
			return true
		}
	}
	return false
}

// newFsPolicy is newFsPolicyLive with each root's liveness checked directly
// (rootIsLiveDir), for callers without a health cache.
func newFsPolicy(home string, roots []string, trees BoxTrees, scratch ...string) (fsPolicy, error) {
	return newFsPolicyLive(home, roots, nil, trees, scratch...)
}

// newFsPolicyLive builds the policy for home, the extra workspace roots and
// the box trees. live reports whether a root is still the directory it was
// (nil: rootIsLiveDir); it is the only root rule that touches the root itself,
// so the server answers it from a cache (rootHealth) and a hung mount cannot
// stall the build.
//
// An extra root is dropped, silently, when:
//   - it is not live: it no longer resolves, is not a directory, or has been
//     redirected. The store holds the path resolved at add time, so a root
//     that now resolves elsewhere (a box replaced a folder inside its
//     workspace with a link) is no longer the folder the operator added;
//   - wsroots.Refusal names a reason (the file API never serves what the
//     workspace picker would refuse);
//   - it is, sits in or holds a denied tree (spec 5, "CuliBox's own");
//   - it is home or under home (home already serves it);
//   - it repeats a root already kept (a duplicate in a hand-edited file).
//
// Entries of trees that do not exist are skipped. A contained entry that is
// $HOME, an ancestor of $HOME, or that holds a denied tree (or is one) is
// ignored: treating it as a workspace root would make everything under it
// strict, or would serve the denied tree through os.Root.
//
// scratch lists candidate Claude Code temp folders; each is checked here, per
// request, because Claude Code creates the folder lazily after the server
// started. One is kept only if scratchRoot accepts it and it is not $HOME, not
// inside $HOME (already served), not an ancestor of $HOME or of a denied tree.
func newFsPolicyLive(home string, roots []string, live func(root string) bool, trees BoxTrees, scratch ...string) (fsPolicy, error) {
	if live == nil {
		live = rootIsLiveDir
	}
	rhome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return fsPolicy{}, err
	}
	p := fsPolicy{roots: []string{rhome}, denied: map[fileKey]struct{}{}, contained: map[fileKey]struct{}{},
		scratch: map[fileKey]string{}, guarded: map[fileKey]struct{}{}, deniedOrAbove: map[fileKey]struct{}{},
		spellings: []string{filepath.Clean(home)}}

	forbidden := map[fileKey]struct{}{}
	addSelfAndAncestors := func(dir string) {
		for {
			if k, ok := statKey(dir); ok {
				forbidden[k] = struct{}{}
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				return
			}
			dir = parent
		}
	}
	addSelfAndAncestors(rhome)
	// The denied trees (CuliBox's data dir, the box state root), resolved: an extra root that is, sits in or
	// holds one of them is dropped below, so a hand-edited list cannot widen the Files reach over them.
	var rdenied []string
	for _, d := range trees.Denied {
		if rd, err := filepath.EvalSymlinks(d); err == nil {
			rdenied = append(rdenied, rd)
		}
	}
	for _, r := range roots {
		rr := filepath.Clean(r)
		if !live(r) {
			continue
		}
		if wsroots.Refusal(rr, wsroots.Env{Home: rhome}) != "" {
			continue
		}
		if touchesAny(rr, rdenied) {
			continue
		}
		// Home already serves everything under it, so such a root adds no reach.
		if rr == rhome || strings.HasPrefix(rr, rhome+string(os.PathSeparator)) {
			continue
		}
		if p.hasRoot(rr) {
			continue
		}
		// Contained trees are unchanged under every root: a box workspace that
		// is, holds, or sits in an extra root stays contained (and guarded), so
		// the walk never follows its box-planted links in host mode.
		p.roots = append(p.roots, rr)
		p.spellings = append(p.spellings, rr)
	}
	for _, d := range trees.Denied {
		rd, err := filepath.EvalSymlinks(d)
		if err != nil {
			continue
		}
		k, ok := statKey(rd)
		if !ok {
			continue
		}
		p.denied[k] = struct{}{}
		p.deniedPaths = append(p.deniedPaths, rd)
		addSelfAndAncestors(rd)
		addGuarded(p.guarded, rd)
		addGuarded(p.deniedOrAbove, rd)
	}
	for _, c := range trees.Contained {
		fi, err := os.Stat(c)
		if err != nil || !fi.IsDir() {
			continue
		}
		k, err := keyOf(fi)
		if err != nil {
			continue
		}
		if _, bad := forbidden[k]; bad {
			continue
		}
		if _, bad := p.denied[k]; bad {
			continue
		}
		p.contained[k] = struct{}{}
		// Ancestors are walked on the resolved path: the lexical parents of a
		// path that crosses a link are not the directory's real ancestors.
		rc, err := filepath.EvalSymlinks(c)
		if err != nil {
			rc = c
		}
		p.containedPaths = append(p.containedPaths, filepath.Clean(rc))
		addGuarded(p.guarded, rc)
	}
	for _, c := range scratch {
		real, k, ok := scratchRoot(c)
		if !ok {
			continue
		}
		if _, bad := forbidden[k]; bad {
			continue
		}
		if _, bad := p.denied[k]; bad {
			continue
		}
		if _, served := p.rootOf(real); served {
			continue
		}
		p.scratch[k] = real
		p.spellings = append(p.spellings, filepath.Clean(c))
		addGuarded(p.guarded, real)
	}
	// An extra root is stored resolved, so the spelling it was reached by is gone: a root in /private/tmp (macOS) is
	// also /tmp/..., the way a link's target text may write it. Every kept root and scratch folder gets the spelling
	// through each link at the top of the filesystem that leads into it, so linkMayLead lets such a target on to the walk.
	resolved := append([]string{}, p.roots...)
	for _, real := range p.scratch {
		resolved = append(resolved, real)
	}
	for _, a := range topLinkAliases() {
		for _, r := range resolved {
			if r == a.target || strings.HasPrefix(r, a.target+string(os.PathSeparator)) {
				p.spellings = append(p.spellings, a.link+r[len(a.target):])
			}
		}
	}
	return p, nil
}

// addGuarded adds dir and every ancestor of dir up to "/" to set, by identity.
func addGuarded(set map[fileKey]struct{}, dir string) {
	for {
		if k, ok := statKey(dir); ok {
			set[k] = struct{}{}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return
		}
		dir = parent
	}
}

// guardsTree reports whether fi (a directory's Lstat info) is a denied or
// contained root, or holds one. A symlink's Lstat info is the link's own, never
// its target's, so a link pointing at a guarded tree is not guarded.
func (p fsPolicy) guardsTree(fi os.FileInfo) bool {
	if !fi.IsDir() {
		return false
	}
	k, err := keyOf(fi)
	if err != nil {
		return false
	}
	_, ok := p.guarded[k]
	return ok
}

// treeOf reports whether fi (a directory's info) is a denied tree or a boxed
// workspace root, by identity. A walk that starts outside the boxed trees uses it
// to notice when it is about to enter one.
func (p fsPolicy) treeOf(fi os.FileInfo) (denied, contained bool) {
	k, err := keyOf(fi)
	if err != nil {
		return false, false
	}
	_, denied = p.denied[k]
	_, contained = p.contained[k]
	return denied, contained
}

// fsPolicy snapshots the server's boxed trees and workspace roots. A nil
// BoxTrees means none: every path resolves as a host path. Whether each added
// root is still a live directory comes from s.rootHealth, so a root on a hung
// mount is dropped instead of stalling the request.
func (s *Server) fsPolicy() (fsPolicy, error) {
	var trees BoxTrees
	if s.BoxTrees != nil {
		trees = s.BoxTrees()
	}
	var roots []string
	var live func(string) bool
	if s.Roots != nil {
		roots = s.Roots.Paths()
		ok := s.rootHealth.live(roots)
		live = func(r string) bool { return ok[r] }
	}
	return newFsPolicyLive(s.Home, roots, live, trees, s.ScratchDirs...)
}

// resolveFs resolves one request path against the server's current boxed trees.
func (s *Server) resolveFs(req string) (fsTarget, error) {
	p, err := s.fsPolicy()
	if err != nil {
		return fsTarget{}, err
	}
	return p.resolve(req)
}

// maxLinkHops matches the kernel's symlink limit (MAXSYMLINKS).
const maxLinkHops = 40

// resolve walks the clean absolute req one component at a time with its own
// Lstat/Readlink loop instead of EvalSymlinks, because EvalSymlinks would follow a
// box-planted link out of a box-writable tree to any host file it names.
//
// Outside the boxed trees, links are host-owned and followed as before, and the
// final path must be under a served root ($HOME or a workspace root) or a scratch
// root (served ReadOnly). The moment the walk stands on a denied tree it
// fails with errDenied. The moment it stands on a contained root W — whether
// the request named W or a host link's target led into it — it stops: whatever
// is left, including components still pending from that link's target, is
// returned unresolved as Rel for os.Root(W) to resolve. The first contained root
// met is the outermost one, so nested roots are opened through the outer root.
//
// Errors: errBadPath (empty, relative, too many links), os.ErrNotExist (a missing
// component, or a non-directory with components after it), errDenied (a denied
// tree), errOutsideHome (outside every served root and every scratch root, or a remainder
// that climbs out of W).
func (p fsPolicy) resolve(req string) (fsTarget, error) {
	return p.resolveChecked(req, nil)
}

// resolveLstat is the Lstat the walk below takes each component with, a variable so a test can count or record what
// the walk touches.
var resolveLstat = os.Lstat

// linkCheck judges a link the walk is about to follow, from its text alone and before anything under it is touched:
// dir is the (real) folder holding the link, target its text, rest the components still to walk after the link.
type linkCheck func(dir, target string, rest []string) bool

// resolveChecked is resolve, asking check (when not nil) about every link before following it; a link it refuses
// ends the walk with errOutsideHome.
func (p fsPolicy) resolveChecked(req string, check linkCheck) (fsTarget, error) {
	if req == "" || !filepath.IsAbs(req) {
		return fsTarget{}, errBadPath
	}
	clean := filepath.Clean(req)

	cur := "/"
	curKey, err := lstatKey(cur)
	if err != nil {
		return fsTarget{}, err
	}
	pending := strings.Split(clean[1:], "/")
	hops := 0
	readOnly := false
	// passed holds the scratch roots the walk stood on, by identity. Only
	// those may claim the final path: a path STRING under a root proves
	// nothing if another directory was moved into that path after the snapshot.
	var passed map[string]bool
	for {
		if _, ok := p.denied[curKey]; ok {
			return fsTarget{}, errDenied
		}
		if root, ok := p.scratch[curKey]; ok {
			readOnly = true
			if passed == nil {
				passed = map[string]bool{}
			}
			passed[root] = true
		}
		if _, ok := p.contained[curKey]; ok {
			rel := filepath.Clean(filepath.Join(pending...))
			if rel != "." && !filepath.IsLocal(rel) {
				return fsTarget{}, errOutsideHome
			}
			// W is served when it is under a root, or when the target inside it
			// is (a root nested in W, W being only an ancestor of that root).
			// The target stays Strict under W either way. The served-root
			// boundary inside W is lexical: a link in W/api to ../other.txt
			// opens W/other.txt, outside every served root. That reach is
			// bounded by os.Root(W) to W's own content, which the box already
			// reads and writes, so it is accepted.
			_, inRoot := p.rootOf(cur)
			if !inRoot {
				_, inRoot = p.rootOf(filepath.Join(cur, rel))
			}
			if !inRoot {
				if s, inScratch := p.underScratch(cur); !inScratch || !passed[s] {
					return fsTarget{}, errOutsideHome
				}
			}
			return fsTarget{Root: cur, Rel: rel, Abs: filepath.Join(cur, rel), Strict: true, ReadOnly: readOnly}, nil
		}
		if len(pending) == 0 {
			break
		}
		c := pending[0]
		pending = pending[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			// cur never contains a link, so its lexical parent is its real parent.
			cur = filepath.Dir(cur)
			if curKey, err = lstatKey(cur); err != nil {
				return fsTarget{}, err
			}
			continue
		}
		next := filepath.Join(cur, c)
		fi, err := resolveLstat(next)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fsTarget{}, os.ErrNotExist
			}
			return fsTarget{}, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxLinkHops {
				return fsTarget{}, errBadPath
			}
			t, err := os.Readlink(next)
			if err != nil {
				return fsTarget{}, err
			}
			if check != nil && !check(cur, t, pending) {
				return fsTarget{}, errOutsideHome
			}
			pending = append(strings.Split(t, "/"), pending...)
			if filepath.IsAbs(t) {
				cur = "/"
				if curKey, err = lstatKey(cur); err != nil {
					return fsTarget{}, err
				}
			}
			continue
		}
		if !fi.IsDir() && len(pending) > 0 {
			return fsTarget{}, os.ErrNotExist
		}
		cur = next
		if curKey, err = keyOf(fi); err != nil {
			return fsTarget{}, err
		}
	}
	root, inRoot := p.rootOf(cur)
	if !inRoot {
		s, ok := p.underScratch(cur)
		if !ok || !passed[s] {
			return fsTarget{}, errOutsideHome
		}
		root, readOnly = s, true
	}
	rel, err := filepath.Rel(root, cur)
	if err != nil {
		return fsTarget{}, errOutsideHome
	}
	return fsTarget{Root: root, Rel: rel, Abs: cur, Strict: false, ReadOnly: readOnly}, nil
}

// rootOf returns the served root holding path (the root itself counts), the
// longest one when roots nest, matched by whole components. path must be clean
// and resolved.
func (p fsPolicy) rootOf(path string) (string, bool) {
	best, found := "", false
	for _, r := range p.roots {
		if path == r || strings.HasPrefix(path, r+string(os.PathSeparator)) {
			if !found || len(r) > len(best) {
				best, found = r, true
			}
		}
	}
	return best, found
}

// hasRoot reports whether r is already a served root, exactly.
func (p fsPolicy) hasRoot(r string) bool {
	for _, x := range p.roots {
		if x == r {
			return true
		}
	}
	return false
}

func lstatKey(path string) (fileKey, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return fileKey{}, err
	}
	return keyOf(fi)
}

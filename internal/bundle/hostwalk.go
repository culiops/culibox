package bundle

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// HostFile is one file HostGuard.Walk visits.
type HostFile struct {
	// Rel is the file's slash path under the walked folder; "." when the
	// folder turned out to be a file.
	Rel string
	// Info is its Lstat, read through the folder the walk holds open.
	Info os.FileInfo
	// Open opens the file through the folder the walk holds open: read-only,
	// without blocking and without following a last-step link. It is valid
	// only while visit runs.
	Open func() (*os.File, error)
}

// HostLinkOut is a link the walk followed out of the walked folder: Rel is the
// link's own path under the folder (a file or a folder link), Origin where it
// leads, "~/<path>" below the home (else the real path). Rel "." is the
// walked folder itself, when it is a link (always the first one returned).
type HostLinkOut struct {
	Rel, Origin string
}

// ErrWalkChanged is a folder that changed while the walk read it (swapped for
// a link or for another folder between its Lstat and its open).
var ErrWalkChanged = errors.New("bundle: a folder changed while it was read")

// ErrWalkTooManyDirs is a walked folder that holds more folders than the
// walk's cap (Walk's maxDirs, the top folder counted).
var ErrWalkTooManyDirs = errors.New("bundle: the folder holds too many folders")

// MaxLinksOut is how many links may lead out of a walked folder: Walk refuses
// the folder at the next one (ReasonTooManyLinksOut), so the lines a copy
// shows for them (one each, never cut) stay few enough to read, and decoys
// cannot hide a real one by volume (controller ruling, final review).
const MaxLinksOut = 20

// ReasonTooManyLinksOut is why a walk refuses a folder with more than
// MaxLinksOut links leading out of it. A log text: the copy shows its own
// unsafe-link words.
const ReasonTooManyLinksOut = "has more than 20 links that lead out of it"

// ReasonLinkIntoGit is why a walk refuses a link whose resolved place has a
// .git step: it would copy git metadata (a remote url with a token in
// .git/config, say) under another name. A log text: the copy shows its own
// unsafe-link words.
const ReasonLinkIntoGit = "leads into a .git folder"

// maxResolveHops bounds the links one resolution follows (Linux's MAXSYMLINKS
// is 40); past it the link is a loop.
const maxResolveHops = 40

// maxResolveSteps bounds the folders one resolution holds open at once (one
// descriptor each); a deeper path is refused as a loop (ELOOP).
const maxResolveSteps = 256

// HasGitStep is true when the slash or OS path p has a .git step, in any
// letter case.
func HasGitStep(p string) bool {
	for _, s := range strings.Split(filepath.ToSlash(p), "/") {
		if strings.EqualFold(s, ".git") {
			return true
		}
	}
	return false
}

// heldDir is a folder the walk holds open, with its real path (no link in
// it) and the identities of every folder from "/" down to it.
type heldDir struct {
	root  *os.Root
	path  string
	chain []fs.FileInfo
}

// resolved is where a path ends: a folder (leaf "") or the file leaf in the
// last folder. dirs[0] is the walk's "/" Root, which it does not own.
type resolved struct {
	dirs []heldDir
	leaf string
	fi   fs.FileInfo
	path string
}

func (r *resolved) dir() heldDir { return r.dirs[len(r.dirs)-1] }

func (r *resolved) chain() []fs.FileInfo {
	c := r.dir().chain
	if r.leaf == "" {
		return c
	}
	return append(append([]fs.FileInfo{}, c...), r.fi)
}

func (r *resolved) close() {
	for i := len(r.dirs) - 1; i > 0; i-- {
		r.dirs[i].root.Close()
	}
	r.dirs = r.dirs[:1]
}

// Walk visits every file under dir, held to this guard, with every folder held
// open while it is read: a folder is opened through the one above it and must
// be the folder its Lstat saw, and a link is resolved one step at a time from
// "/" through folders held the same way, so a folder swapped for a link
// mid-walk cannot lead the walk anywhere the guard did not check
// (ErrWalkChanged). Each file is visited with its Lstat and an Open through
// its held folder.
//
// The rules, the same as the bundle's own walk run strict: dir's resolved
// place is held to the guard, link or not (a refusal is a LinkError at ".");
// links are followed, each one's resolved place held to LinkRefused's rule
// (pathologicalTarget and R6) checked on the identities of the folders it
// went through as well as on its spelling, and refused when that place has a
// .git step; links and folders nest at most maxLinkDepth deep
// (ErrLinkTooDeep); a link that cannot be resolved for a reason other than
// its target being absent is ErrLinkUnresolved; a file whose identity is a
// deny file (a hard link to a credential file) is refused; no .git is
// entered; an unreadable folder or an error visit returns ends the walk with
// that error. It skips, as the bundle does, a link to nothing and a target
// already reached through another link. A dir whose resolved place has a .git
// step is refused as a link into one is. More than maxDirs folders (dir
// itself counted, and a folder reached through a link) is ErrWalkTooManyDirs.
// Nothing is written.
//
// It returns every link it followed out of the walked folder (HostLinkOut),
// in walk order: one whose resolved place is not inside the folder, by the
// identity of the folders it went through, not by spelling. One more than
// MaxLinksOut of them refuses the folder (a LinkError at that link, reason
// ReasonTooManyLinksOut) and ends the walk there.
func (g *HostGuard) Walk(dir string, maxDirs int, visit func(HostFile) error) ([]HostLinkOut, error) {
	notResolved := &LinkError{Rel: ".", Reason: "does not resolve", Err: ErrLinkRefused}
	if g == nil {
		return nil, &LinkError{Rel: ".", Reason: ReasonImportOutsideHome, Err: ErrLinkRefused}
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || filepath.Dir(dir) == dir {
		return nil, notResolved
	}
	slash, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	defer slash.Close()
	w := &hostWalk{g: g, slash: slash, seen: map[string]bool{}, visit: visit, maxDirs: maxDirs}
	parent, err := w.resolve(filepath.Dir(dir))
	if err != nil {
		if errors.Is(err, ErrWalkChanged) {
			return nil, err
		}
		return nil, notResolved
	}
	defer parent.close()
	if parent.leaf != "" {
		return nil, notResolved
	}
	if err := w.entry(parent.dir(), filepath.Base(dir), ".", 0); err != nil {
		return nil, err
	}
	if w.top != nil {
		return append([]HostLinkOut{*w.top}, w.out...), nil
	}
	return w.out, nil
}

type hostWalk struct {
	g     *HostGuard
	slash *os.Root
	topID fs.FileInfo // the walked folder, once it is open
	seen  map[string]bool
	visit func(HostFile) error
	out   []HostLinkOut
	// top is the walked folder itself when it is a link (Rel "."): shown, but
	// not one of the links MaxLinksOut counts.
	top *HostLinkOut
	// dirs is how many folders the walk has listed; maxDirs its cap.
	dirs, maxDirs int
}

// inside is true when chain (a held place) goes through the walked folder.
func (w *hostWalk) inside(chain []fs.FileInfo) bool {
	for _, fi := range chain {
		if w.topID != nil && os.SameFile(fi, w.topID) {
			return true
		}
	}
	return false
}

// entry walks the entry name of the held folder parent, which is rel under
// the walked folder, depth links and folders deep.
func (w *hostWalk) entry(parent heldDir, name, rel string, depth int) error {
	if depth > maxLinkDepth {
		return &LinkError{Rel: rel, Err: ErrLinkTooDeep}
	}
	fi, err := parent.root.Lstat(name)
	if err != nil {
		if rel == "." {
			return &LinkError{Rel: ".", Reason: "does not resolve", Err: ErrLinkRefused}
		}
		return err
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return w.link(parent, name, rel, depth)
	case fi.IsDir():
		d, err := w.openChild(parent, name, fi)
		if err != nil {
			return err
		}
		defer d.root.Close()
		if reason, bad := w.g.heldRefused(d.path, d.chain); bad {
			return &LinkError{Rel: rel, Reason: reason, Err: ErrLinkRefused}
		}
		if rel == "." && HasGitStep(d.path) {
			return &LinkError{Rel: rel, Reason: ReasonLinkIntoGit, Err: ErrLinkRefused}
		}
		return w.dir(d, rel, depth)
	}
	return w.file(parent, name, fi, rel)
}

// link follows the link name in parent, at rel.
func (w *hostWalk) link(parent heldDir, name, rel string, depth int) error {
	target, err := parent.root.Readlink(name)
	if err != nil {
		return w.unresolved(rel, err)
	}
	abs := target
	if !filepath.IsAbs(target) {
		abs = parent.path + "/" + target
	}
	r, err := w.resolve(abs)
	if err != nil {
		switch {
		case errors.Is(err, ErrWalkChanged):
			return err
		case errors.Is(err, fs.ErrNotExist) && rel != ".":
			return nil // a link to nothing, as in the bundle's walk
		}
		return w.unresolved(rel, err)
	}
	defer r.close()
	if reason, bad := w.g.heldRefused(r.path, r.chain()); bad {
		return &LinkError{Rel: rel, Reason: reason, Err: ErrLinkRefused}
	}
	// The walked folder itself too: a skill folder that is a link into a
	// .git folder copies git metadata as surely as a link inside it does.
	if HasGitStep(r.path) {
		return &LinkError{Rel: rel, Reason: ReasonLinkIntoGit, Err: ErrLinkRefused}
	}
	if w.seen[r.path] {
		return nil
	}
	w.seen[r.path] = true
	if rel == "." {
		w.top = &HostLinkOut{Rel: ".", Origin: w.g.heldHomeRel(r.path, r.chain())}
	} else if !w.inside(r.chain()) {
		if len(w.out) >= MaxLinksOut {
			return &LinkError{Rel: rel, Reason: ReasonTooManyLinksOut, Err: ErrLinkRefused}
		}
		w.out = append(w.out, HostLinkOut{Rel: rel, Origin: w.g.heldHomeRel(r.path, r.chain())})
	}
	if depth+1 > maxLinkDepth {
		return &LinkError{Rel: rel, Err: ErrLinkTooDeep}
	}
	if r.leaf != "" {
		return w.file(r.dir(), r.leaf, r.fi, rel)
	}
	return w.dir(r.dir(), rel, depth+1)
}

func (w *hostWalk) unresolved(rel string, err error) error {
	if rel == "." {
		return &LinkError{Rel: ".", Reason: "does not resolve", Err: ErrLinkRefused}
	}
	return &LinkError{Rel: rel, Reason: err.Error(), Err: ErrLinkUnresolved}
}

// dir lists the held folder d, which is rel under the walked folder.
func (w *hostWalk) dir(d heldDir, rel string, depth int) error {
	if rel == "." {
		w.topID = d.chain[len(d.chain)-1]
	}
	if w.dirs++; w.dirs > w.maxDirs {
		return ErrWalkTooManyDirs
	}
	f, err := d.root.Open(".")
	if err != nil {
		return err
	}
	ents, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return err
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	for _, ent := range ents {
		if strings.EqualFold(ent.Name(), ".git") {
			continue // dir, or the gitlink file of a worktree or submodule
		}
		if err := w.entry(d, ent.Name(), path.Join(rel, ent.Name()), depth+1); err != nil {
			return err
		}
	}
	return nil
}

// file visits the file name of the held folder parent (fi its Lstat).
func (w *hostWalk) file(parent heldDir, name string, fi fs.FileInfo, rel string) error {
	if w.g.FileDenied(fi) {
		return &LinkError{Rel: rel, Reason: ReasonImportDenied, Err: ErrLinkRefused}
	}
	return w.visit(HostFile{Rel: rel, Info: fi, Open: func() (*os.File, error) {
		return parent.root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	}})
}

// openChild opens the folder name of parent (fi its Lstat) through parent.
// The trailing slash makes the open refuse anything but a folder before it
// opens it (an os.Root opens its last step without O_DIRECTORY, so a pipe
// swapped in would block it), and what opened must be the folder fi saw.
func (w *hostWalk) openChild(parent heldDir, name string, fi fs.FileInfo) (heldDir, error) {
	r, err := parent.root.OpenRoot(name + "/")
	if err != nil {
		return heldDir{}, err
	}
	st, err := r.Stat(".")
	if err != nil || !st.IsDir() || !os.SameFile(st, fi) {
		r.Close()
		return heldDir{}, ErrWalkChanged
	}
	chain := append(append([]fs.FileInfo{}, parent.chain...), st)
	return heldDir{root: r, path: filepath.Join(parent.path, name), chain: chain}, nil
}

// resolve follows the absolute path abs one step at a time from "/", each
// folder opened through the one before it (openChild), each link read where
// it is and spliced in, as the kernel resolves a path. It ends at a folder or
// a file; a missing step is fs.ErrNotExist, a file used as a folder (a step
// or a slash after it) ENOTDIR, more than maxResolveHops links or more than
// maxResolveSteps folders deep ELOOP.
func (w *hostWalk) resolve(abs string) (*resolved, error) {
	st, err := w.slash.Stat(".")
	if err != nil {
		return nil, err
	}
	r := &resolved{dirs: []heldDir{{root: w.slash, path: "/", chain: []fs.FileInfo{st}}}}
	steps := strings.Split(filepath.ToSlash(abs), "/")
	hops := 0
	fail := func(err error) (*resolved, error) {
		r.close()
		return nil, err
	}
	for len(steps) > 0 {
		s := steps[0]
		steps = steps[1:]
		switch s {
		case "", ".":
			continue
		case "..":
			if n := len(r.dirs); n > 1 {
				r.dirs[n-1].root.Close()
				r.dirs = r.dirs[:n-1]
			}
			continue
		}
		top := r.dir()
		fi, err := top.root.Lstat(s)
		if err != nil {
			return fail(err)
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			if hops++; hops > maxResolveHops {
				return fail(syscall.ELOOP)
			}
			t, err := top.root.Readlink(s)
			if err != nil {
				return fail(err)
			}
			if filepath.IsAbs(t) {
				r.close()
			}
			steps = append(strings.Split(filepath.ToSlash(t), "/"), steps...)
		case fi.IsDir():
			if len(r.dirs) > maxResolveSteps {
				return fail(syscall.ELOOP)
			}
			d, err := w.openChild(top, s, fi)
			if err != nil {
				return fail(err)
			}
			r.dirs = append(r.dirs, d)
		default:
			if len(steps) > 0 {
				return fail(syscall.ENOTDIR) // "file/", "file/x": a file used as a folder
			}
			r.leaf, r.fi, r.path = s, fi, filepath.Join(top.path, s)
			return r, nil
		}
	}
	r.path = r.dir().path
	return r, nil
}

// heldRefused is placeRefused (and pathologicalTarget) for the place p that a
// walk holds: chain is the identity of every folder from "/" down to it (and
// of the file, last, when p is one). The identities are the ones the walk
// opened, not a second lookup of p, so a step swapped since cannot pass.
func (g *HostGuard) heldRefused(p string, chain []fs.FileInfo) (string, bool) {
	if g == nil || g.homeID == nil || len(chain) == 0 {
		return ReasonImportOutsideHome, true
	}
	if reason, bad := pathologicalTarget(g.source, p); bad {
		return reason, true
	}
	clean := filepath.Clean(p)
	for _, d := range g.deny {
		if within(clean, d) || within(d, clean) {
			return ReasonImportDenied, true
		}
	}
	last := len(chain) - 1
	underHome := false
	for i, fi := range chain {
		for _, d := range g.denyIDs {
			if os.SameFile(fi, d) {
				return ReasonImportDenied, true
			}
		}
		if i < last && os.SameFile(fi, g.homeID) {
			underHome = true
		}
	}
	for _, a := range g.aboveIDs {
		if os.SameFile(chain[last], a) {
			return ReasonImportDenied, true
		}
	}
	if !underHome {
		return ReasonImportOutsideHome, true
	}
	return "", false
}

// heldHomeRel is the held place p as "~/<path>": the steps of p after the
// folder of chain that is the home by identity, so a second spelling of the
// home (a bind mount, a macOS firmlink) still reads as the home. Without one
// it is p itself, never "".
func (g *HostGuard) heldHomeRel(p string, chain []fs.FileInfo) string {
	var steps []string
	for _, s := range strings.Split(filepath.ToSlash(p), "/") {
		if s != "" {
			steps = append(steps, s)
		}
	}
	if g == nil || g.homeID == nil || len(steps) != len(chain)-1 {
		return p
	}
	for i := 0; i < len(chain)-1; i++ {
		if os.SameFile(chain[i], g.homeID) {
			return "~/" + strings.Join(steps[i:], "/")
		}
	}
	return p
}

package bundle

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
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
	// Open opens the file through the folder the walk holds open: read-only and
	// without blocking. A link put in its place since may be followed when it
	// stays inside that folder (an os.Root does so whatever the flags), so what
	// opened must be the file of Info, else it is ErrWalkChanged. It is valid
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

// maxNames bounds the names one folder is remembered by (heldDir.also).
const maxNames = 64

// maxKeptFolders bounds the folders the bundle's walk keeps open between links
// (hostWalk.held).
const maxKeptFolders = 64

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
// it) and the identities of every folder from "/" down to it. root is nil only
// in the bundle's walk, for a folder that can be entered but not listed
// (othersOnly): what is in it is reached by its path.
type heldDir struct {
	root  *os.Root
	path  string
	chain []fs.FileInfo
	place string   // why the folder itself is no place to go into, "" when it is (HostGuard.placeOf)
	also  []string // other paths outside this home it was reached by, with the names of the links on the way (known)
	up    *heldDir // the folder above, as it was reached (its names; its root can be closed)
	// isHome is true for the home, inHome for it and everything in it.
	isHome, inHome bool
	// in is why nothing under it is followed, from a place above it, and shared
	// the entry of Codex's folder it was reached by; for resolve only.
	in, shared string
	kept       bool // the walk closes root at its end (hostWalk.held)
}

func (d heldDir) lstat(name string) (fs.FileInfo, error) {
	if d.root == nil {
		return os.Lstat(filepath.Join(d.path, name))
	}
	return d.root.Lstat(name)
}

func (d heldDir) readlink(name string) (string, error) {
	if d.root == nil {
		return os.Readlink(filepath.Join(d.path, name))
	}
	return d.root.Readlink(name)
}

// openRoot opens the folder name. The trailing slash is the caller's.
func (d heldDir) openRoot(name string) (*os.Root, error) {
	if d.root == nil {
		return os.OpenRoot(d.path + "/" + name)
	}
	return d.root.OpenRoot(name)
}

func (d heldDir) openFile(name string, flag int) (*os.File, error) {
	if d.root == nil {
		return os.OpenFile(filepath.Join(d.path, name), flag, 0)
	}
	return d.root.OpenFile(name, flag, 0)
}

func (d heldDir) list() ([]fs.DirEntry, error) {
	if d.root == nil {
		return nil, fs.ErrPermission
	}
	f, err := d.root.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func (d heldDir) close() {
	if d.root != nil && !d.kept {
		d.root.Close()
	}
}

// called is a path something was reached by, and whether that name is one in
// this home.
type called struct {
	path string
	home bool
}

// names is what the entry name of d can be called: by its real path, and by
// each name d was reached by.
func (d heldDir) names(name string) []called {
	out := make([]called, 0, 1+len(d.also))
	out = append(out, called{filepath.Join(d.path, name), d.inHome})
	for _, a := range d.also {
		out = append(out, called{filepath.Join(a, name), false})
	}
	return out
}

// known adds names to what d was reached by, the ones that say something about
// d or what is below it that its real path does not: one outside this home with
// a tail (nameTail) no other has. More than maxNames is refused like a loop:
// each link on the way can add as many as there are.
func (g *HostGuard) known(d *heldDir, names []called) error {
	for _, n := range names {
		tail := g.nameTail(n.path)
		if n.home || tail == "" || slices.ContainsFunc(d.also, func(a string) bool { return g.nameTail(a) == tail }) {
			continue
		}
		d.also = append(slices.Clip(d.also), n.path)
	}
	if len(d.also) > maxNames {
		return syscall.ELOOP
	}
	return nil
}

// nameTail is what placeNamed can still make of p and of any path below it: the
// longest end of p that is the start of a name of the list (/.config of
// /mnt/me/.config), in lower case, or all of p when a place of systemPlaces is
// there. "" when neither is: only what is below p counts then.
func (g *HostGuard) nameTail(p string) string {
	if systemPlace(p) {
		return p
	}
	p = strings.ToLower(filepath.ToSlash(p))
	tail := ""
	for i := strings.LastIndexByte(p, '/'); i >= 0; i = strings.LastIndexByte(p[:i], '/') {
		if g.nameStart[p[i:]] {
			tail = p[i:]
		}
	}
	return tail
}

// resolved is where a path ends: a folder (leaf "") or the file leaf in the
// last folder. dirs[0] is the walk's "/" Root, which it does not own.
type resolved struct {
	dirs []heldDir
	leaf string
	fi   fs.FileInfo
	path string
	// passed is why the way here is refused, whatever the end is: it went
	// through a place of the list and out again by a link in it, or ended at
	// one known by the name of a link.
	passed string
	git    bool // the way has a .git step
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
		r.dirs[i].close()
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
// The rules, stricter than the bundle's own walk (walkBundle), which goes on
// past what it refuses: dir's resolved place is held to the guard, link or not
// (a refusal is a LinkError at "."); links are followed, each one's resolved
// place held to LinkRefused's rule (pathologicalTarget and R6) checked on the
// identities of the folders it went through as well as on its spelling, and
// refused when that place has a .git step; links and folders nest at most maxLinkDepth deep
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
	if g == nil {
		return nil, &LinkError{Rel: ".", Reason: ReasonImportOutsideHome, Err: ErrLinkRefused}
	}
	w := &hostWalk{g: g, seen: map[string]bool{}, visit: visit, maxDirs: maxDirs}
	if err := w.run(dir); err != nil {
		return nil, err
	}
	if w.top != nil {
		return append([]HostLinkOut{*w.top}, w.out...), nil
	}
	return w.out, nil
}

// walkBundle is the walk the config bundle is built with (walkAllowed), for
// CLAUDE.md, agents/ and commands/: the same held folders and the same list as
// Walk, but it goes on past what it cannot take. Each such entry is handed to
// left with why (a LinkError, ErrWalkChanged, or the error of the file system)
// and the rest still comes along, because it runs at every spawn with nobody
// there to fix the folder first. Only a walkStop from visit ends it. What else differs from Walk, and why:
//
//   - A link may lead outside the home: a repo on another disk and a package
//     store are normal places to keep agents in. Out there it refuses systemPlaces
//     and what the list names in any other home (anotherHome).
//   - An ordinary folder (no link) is refused for what it is, not for where it
//     lies: the config folder is the user's choice, wherever they keep it. The
//     place a link leads to is held to the whole list.
//   - There is no cap on links out or on folders: a link per file is what
//     dotfiles tools make, and nobody reads these links as a list.
//   - A file with more than one name is refused only when it is the user's own
//     (ownHardLink), and never when it is the entry itself: CLAUDE.md may be
//     kept under a second name for another agent, and leaving it out would cost
//     the user all their rules. A deny file is refused in every case.
//   - A folder on the way that cannot be opened is passed through by its path
//     when only somebody else can change it (othersOnly).
func (g *HostGuard) walkBundle(dir string, visit func(HostFile) error, left func(rel string, err error)) error {
	w := &hostWalk{g: g, seen: map[string]bool{}, visit: visit, left: left, held: map[string]heldDir{}}
	err := w.run(dir)
	for _, d := range w.held {
		d.root.Close()
	}
	var le *LinkError
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil // most people lack one of the three
	case errors.As(err, &le), errors.Is(err, ErrWalkChanged):
		left(".", err)
		return nil
	}
	return err
}

// run walks dir from "/" down.
func (w *hostWalk) run(dir string) error {
	notResolved := &LinkError{Rel: ".", Reason: "does not resolve", Err: ErrLinkRefused}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || filepath.Dir(dir) == dir {
		return notResolved
	}
	slash, err := os.OpenRoot("/")
	if err != nil {
		return err
	}
	defer slash.Close()
	w.slash = slash
	parent, err := w.resolve(heldDir{}, filepath.Dir(dir))
	if err != nil {
		switch {
		case errors.Is(err, ErrWalkChanged), w.lax() && errors.Is(err, fs.ErrNotExist):
			return err
		case w.lax():
			return w.unresolved(".", err)
		}
		return notResolved
	}
	defer parent.close()
	if parent.leaf != "" {
		return notResolved
	}
	return w.entry(parent.dir(), filepath.Base(dir), ".", 0)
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
	// left makes this the bundle's walk (walkBundle): it is told each entry the
	// walk leaves out, and the walk goes on. nil ends the walk there instead.
	left func(rel string, err error)
	// held keeps the folders links were resolved through open for the rest of
	// the bundle's walk, by path (at most maxKeptFolders of them): a link per
	// file into one repo goes through the same folders every time, and opening
	// them again for each link made a spawn wait. One is used again only while
	// the entry of that name still is the folder held.
	held map[string]heldDir
}

// lax is true for the bundle's walk.
func (w *hostWalk) lax() bool { return w.left != nil }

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
	fi, err := parent.lstat(name)
	if err != nil {
		if rel == "." && !w.lax() {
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
		defer d.close()
		// Being in a place of the list, or holding one, is refused to a copy
		// only: for the bundle that is where the config folder lies.
		reason, bad := d.place, d.place != ""
		if !w.lax() {
			reason, bad = w.g.heldRefused(d.path, d.chain)
		}
		if bad {
			return &LinkError{Rel: rel, Reason: reason, Err: ErrLinkRefused}
		}
		if rel == "." && !w.lax() && HasGitStep(d.path) {
			return &LinkError{Rel: rel, Reason: ReasonLinkIntoGit, Err: ErrLinkRefused}
		}
		return w.dir(d, rel, depth)
	}
	return w.file(parent, name, fi, rel)
}

// link follows the link name in parent, at rel.
func (w *hostWalk) link(parent heldDir, name, rel string, depth int) error {
	if reason := w.g.placeNamed(parent.names(name)); reason != "" {
		return &LinkError{Rel: rel, Reason: reason, Err: ErrLinkRefused}
	}
	target, err := parent.readlink(name)
	if err != nil {
		return w.unresolved(rel, err)
	}
	r, err := w.resolve(parent, target)
	if err != nil {
		switch {
		case errors.Is(err, ErrWalkChanged):
			return err
		case errors.Is(err, fs.ErrNotExist) && (rel != "." || w.lax()):
			return nil // a link to nothing
		}
		return w.unresolved(rel, err)
	}
	defer r.close()
	refused := w.g.heldRefused
	if w.lax() {
		refused = w.g.bundleLinkRefused
	}
	reason, bad := refused(r.path, r.chain())
	if r.passed != "" && (!bad || r.passed == ReasonLinkOtherAgent) {
		reason, bad = r.passed, true // the more exact of the two
	}
	if bad {
		return &LinkError{Rel: rel, Reason: reason, Err: ErrLinkRefused}
	}
	// The walked folder itself too: a skill folder that is a link into a
	// .git folder copies git metadata as surely as a link inside it does.
	if r.git || HasGitStep(r.path) {
		return &LinkError{Rel: rel, Reason: ReasonLinkIntoGit, Err: ErrLinkRefused}
	}
	if w.seen[r.path] {
		return nil
	}
	w.seen[r.path] = true
	if w.lax() {
		// nobody is shown these links: none is recorded or counted
	} else if rel == "." {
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
	d := r.dir()
	if err := w.g.known(&d, parent.names(name)); err != nil {
		return w.unresolved(rel, err)
	}
	return w.dir(d, rel, depth+1)
}

func (w *hostWalk) unresolved(rel string, err error) error {
	if rel == "." && !w.lax() {
		return &LinkError{Rel: ".", Reason: "does not resolve", Err: ErrLinkRefused}
	}
	return &LinkError{Rel: rel, Reason: err.Error(), Err: ErrLinkUnresolved}
}

// dir lists the held folder d, which is rel under the walked folder.
func (w *hostWalk) dir(d heldDir, rel string, depth int) error {
	if rel == "." {
		w.topID = d.chain[len(d.chain)-1]
	}
	if w.dirs++; w.dirs > w.maxDirs && !w.lax() {
		return ErrWalkTooManyDirs
	}
	ents, err := d.list()
	if err != nil {
		return err
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	for _, ent := range ents {
		if strings.EqualFold(ent.Name(), ".git") {
			continue // dir, or the gitlink file of a worktree or submodule
		}
		sub := path.Join(rel, ent.Name())
		if err := w.entry(d, ent.Name(), sub, depth+1); err != nil {
			var stop walkStop
			if !w.lax() || errors.As(err, &stop) {
				return err
			}
			w.left(sub, err)
		}
	}
	return nil
}

// file visits the file name of the held folder parent (fi its Lstat).
func (w *hostWalk) file(parent heldDir, name string, fi fs.FileInfo, rel string) error {
	refused := func(fi fs.FileInfo) error {
		if w.g.FileDenied(fi) {
			return &LinkError{Rel: rel, Reason: ReasonImportDenied, Err: ErrLinkRefused}
		}
		if !w.lax() {
			return nil // the copy holds a file to its own rules (library hostCopy.add)
		}
		if !fi.Mode().IsRegular() {
			return &LinkError{Rel: rel, Reason: ReasonImportNotRegular, Err: ErrLinkRefused}
		}
		if rel != "." && ownHardLink(fi, uint32(os.Geteuid())) {
			return &LinkError{Rel: rel, Reason: ReasonHardLinked, Err: ErrLinkRefused}
		}
		return nil
	}
	if err := refused(fi); err != nil {
		return err
	}
	if w.lax() {
		if reason := w.g.anotherHome(parent.names(name)); reason != "" {
			return &LinkError{Rel: rel, Reason: reason, Err: ErrLinkRefused}
		}
	}
	return w.visit(HostFile{Rel: rel, Info: fi, Open: func() (*os.File, error) {
		f, err := parent.openFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK)
		if err != nil {
			return nil, err
		}
		// What opened need not be what the Lstat saw.
		st, err := f.Stat()
		if err == nil {
			err = refused(st)
		}
		if err == nil && !os.SameFile(fi, st) {
			err = ErrWalkChanged
		}
		if err != nil {
			f.Close()
			return nil, err
		}
		return f, nil
	}})
}

// openChild opens the folder name of parent (fi its Lstat) through parent.
// The trailing slash makes the open refuse anything but a folder before it
// opens it (an os.Root opens its last step without O_DIRECTORY, so a pipe
// swapped in would block it), and what opened must be the folder fi saw.
func (w *hostWalk) openChild(parent heldDir, name string, fi fs.FileInfo) (heldDir, error) {
	d, err := w.open(parent, name, fi)
	if err != nil {
		return heldDir{}, err
	}
	return w.childOf(d, parent, name), nil
}

// childOf is d as the entry name of parent: with parent's other names, and what
// they make of it.
func (w *hostWalk) childOf(d, parent heldDir, name string) heldDir {
	d.up, d.shared = &parent, parent.shared
	d.also = nil
	for _, a := range parent.also {
		if a = filepath.Join(a, name); w.g.nameTail(a) != "" {
			d.also = append(d.also, a)
		}
	}
	if d.place == "" {
		d.place = w.g.placeAlso(d)
	}
	return d
}

func (w *hostWalk) open(parent heldDir, name string, fi fs.FileInfo) (heldDir, error) {
	at := filepath.Join(parent.path, name)
	r, err := parent.openRoot(name + "/")
	if err != nil {
		chain := append(append([]fs.FileInfo{}, parent.chain...), fi)
		if w.lax() && errors.Is(err, fs.ErrPermission) && othersOnly(chain) {
			return w.g.held(heldDir{path: at, chain: chain}, parent), nil
		}
		return heldDir{}, err
	}
	st, err := r.Stat(".")
	if err != nil || !st.IsDir() || !os.SameFile(st, fi) {
		r.Close()
		return heldDir{}, ErrWalkChanged
	}
	chain := append(append([]fs.FileInfo{}, parent.chain...), st)
	return w.g.held(heldDir{root: r, path: at, chain: chain}, parent), nil
}

// othersOnly is true when nobody but another user (root, in practice) can
// change any folder of chain, from "/" down: a folder that cannot be opened
// may then be passed through by its path (/home at mode 0711 on a shared
// machine), because nothing in it can be swapped for a link while the walk
// looks. A box runs as the user, so a folder the user owns is never one. A var
// for a test.
var othersOnly = func(chain []fs.FileInfo) bool {
	for _, fi := range chain {
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid == uint32(os.Geteuid()) || fi.Mode().Perm()&0o022 != 0 {
			return false
		}
	}
	return len(chain) > 0
}

// ownHardLink is true for a file of the user uid that has more than one name:
// its other name may be in a credential folder, and nothing on this one says
// so. Another user's file passes: a package store (Nix, Guix) keeps equal files
// as one file with many names, and a credential the user's own tools wrote is
// the user's file.
func ownHardLink(fi fs.FileInfo, uid uint32) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return !ok || uint64(st.Nlink) > 1 && st.Uid == uid
}

// step is openChild for resolve: the folder held from an earlier link when it
// is the one fi saw, else newly opened (and held, when the walk holds any).
func (w *hostWalk) step(parent heldDir, name string, fi fs.FileInfo) (heldDir, error) {
	at := filepath.Join(parent.path, name)
	if d, ok := w.held[at]; ok && os.SameFile(d.chain[len(d.chain)-1], fi) {
		// Its own chain may be from before a folder above it was replaced.
		d.chain = append(append([]fs.FileInfo{}, parent.chain...), fi)
		return w.childOf(d, parent, name), nil
	}
	d, err := w.open(parent, name, fi)
	if err != nil {
		return heldDir{}, err
	}
	if w.held != nil && d.root != nil && len(w.held) < maxKeptFolders {
		if _, taken := w.held[at]; !taken {
			d.kept = true
			w.held[at] = d
		}
	}
	return w.childOf(d, parent, name), nil
}

// wayStep is one step of a path being resolved. known, on a step with no name,
// marks the end of a link's target: the folder reached is also called that.
type wayStep struct {
	name  string
	own   bool // a folder the link itself lies in: not part of where it leads
	known []called
}

func waySteps(p string, own bool) []wayStep {
	var out []wayStep
	for _, s := range strings.Split(filepath.ToSlash(p), "/") {
		out = append(out, wayStep{name: s, own: own})
	}
	return out
}

// resolve follows the path to, relative to the held folder from unless it is
// absolute, one step at a time from "/": each folder opened through the one
// before it (open), each link read where it is and spliced in, as the kernel
// resolves a path. It ends at a folder or a file; a missing step is
// fs.ErrNotExist, a file used as a folder (a step or a slash after it) ENOTDIR,
// more than maxResolveHops links or more than maxResolveSteps folders deep
// ELOOP. What it went through that the guard has on its list is
// resolved.passed.
func (w *hostWalk) resolve(from heldDir, to string) (*resolved, error) {
	st, err := w.slash.Stat(".")
	if err != nil {
		return nil, err
	}
	r := &resolved{dirs: []heldDir{{root: w.slash, path: "/", chain: []fs.FileInfo{st}}}}
	steps := waySteps(to, false)
	above := map[string]*heldDir{} // the folders the link lies in, by path
	if !filepath.IsAbs(to) {
		steps = append(waySteps(from.path, true), steps...)
		for d := &from; d != nil; d = d.up {
			above[d.path] = d
		}
	}
	hops, shared := 0, from.shared
	fail := func(err error) (*resolved, error) {
		r.close()
		return nil, err
	}
	for len(steps) > 0 {
		step := steps[0]
		steps = steps[1:]
		s := step.name
		if step.known != nil {
			d := &r.dirs[len(r.dirs)-1]
			if err := w.g.known(d, step.known); err != nil {
				return fail(err)
			}
			if d.place == "" {
				d.place = w.g.placeAlso(*d)
			}
			continue
		}
		switch s {
		case "", ".":
			continue
		case "..":
			if n := len(r.dirs); n > 1 {
				r.dirs[n-1].close()
				r.dirs = r.dirs[:n-1]
			}
			continue
		}
		top := r.dir()
		fi, err := top.lstat(s)
		if err != nil {
			return fail(err)
		}
		in := top.in // why what is under top is refused, and then s too
		switch {
		case top.place == "":
		case w.g.sharedEntry(top, s):
			shared = s
		case s == shared && top.place == ReasonLinkOtherAgent:
			// Codex's shared entry leads on to the same entry of a .codex folder
			// elsewhere: a home-manager store, a stow repo.
		default:
			in = top.place
		}
		if !step.own {
			r.git = r.git || strings.EqualFold(s, ".git")
			if r.passed == "" {
				r.passed = in
			}
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			names := top.names(s)
			if r.passed == "" && !step.own {
				if why := w.g.placeNamed(names); why != ReasonLinkOtherAgent || shared == "" {
					r.passed = why
				}
			}
			if hops++; hops > maxResolveHops {
				return fail(syscall.ELOOP)
			}
			t, err := top.readlink(s)
			if err != nil {
				return fail(err)
			}
			if filepath.IsAbs(t) {
				r.close()
				r.dirs[0].also = nil
			}
			steps = append(append(waySteps(t, false), wayStep{known: names}), steps...)
		case fi.IsDir():
			if len(r.dirs) > maxResolveSteps {
				return fail(syscall.ELOOP)
			}
			d, err := w.step(top, s, fi)
			if err != nil {
				return fail(err)
			}
			if was := above[d.path]; step.own && was != nil {
				d.also, d.place = was.also, was.place
			}
			if !d.isHome { // what is in this home is told by the list itself
				d.in = in
			}
			r.dirs = append(r.dirs, d)
		default:
			names := top.names(s)
			for _, next := range steps {
				if next.known == nil {
					return fail(syscall.ENOTDIR) // "file/", "file/x": a file used as a folder
				}
				names = append(names, next.known...)
			}
			if r.passed == "" {
				r.passed = w.g.placeNamed(names)
			}
			r.leaf, r.fi, r.path = s, fi, filepath.Join(top.path, s)
			return r, nil
		}
	}
	end := &r.dirs[len(r.dirs)-1]
	end.shared, r.path = shared, end.path
	if r.passed == "" {
		r.passed = end.place
	}
	return r, nil
}

// wayRefused is why a copy does not follow p, when p is a link, for a place it
// goes through and not for where it ends (ReachRefused).
func (g *HostGuard) wayRefused(p string) (string, bool) {
	const unresolved = "does not resolve"
	slash, err := os.OpenRoot("/")
	if err != nil {
		return unresolved, true
	}
	defer slash.Close()
	w := &hostWalk{g: g, slash: slash}
	parent, err := w.resolve(heldDir{}, filepath.Dir(p))
	if err != nil {
		return unresolved, true
	}
	defer parent.close()
	if fi, err := parent.dir().lstat(filepath.Base(p)); parent.leaf != "" || err != nil {
		return unresolved, true
	} else if fi.Mode()&os.ModeSymlink == 0 {
		return "", false
	}
	target, err := parent.dir().readlink(filepath.Base(p))
	if err != nil {
		return unresolved, true
	}
	r, err := w.resolve(parent.dir(), target)
	if err != nil {
		return unresolved, true
	}
	defer r.close()
	if r.git {
		return ReasonLinkIntoGit, true
	}
	return r.passed, r.passed != ""
}

// heldRefused is placeRefused (and pathologicalTarget) for the place p that a
// walk holds: chain is the identity of every folder from "/" down to it (and
// of the file, last, when p is one). The identities are the ones the walk
// opened, not a second lookup of p, so a step swapped since cannot pass.
func (g *HostGuard) heldRefused(p string, chain []fs.FileInfo) (string, bool) {
	if g == nil || g.homeID == nil || len(chain) == 0 {
		return ReasonImportOutsideHome, true
	}
	if reason, bad := g.heldDenied(p, chain); bad {
		return reason, true
	}
	for _, fi := range chain[:len(chain)-1] {
		if os.SameFile(fi, g.homeID) {
			return "", false
		}
	}
	return ReasonImportOutsideHome, true
}

// systemPlaces are folders a link of the bundle never leads into, and that no
// rule about the home names: /proc shows what running programs hold
// (/proc/self/environ is CuliBox's own environment), /dev/fd, where it is a
// folder of its own (macOS), the files CuliBox has open, and the three under
// /run hold the sockets and secrets of the user's session, of containers and
// of services; the rest is where sops-nix and agenix put what they decrypt (a
// link and the folder it leads to). Not /run itself: removable disks are under
// /run/media.
var systemPlaces = []string{"/proc", "/dev/fd", "/run/user", "/run/secrets", "/run/credentials",
	"/run/secrets.d", "/run/agenix", "/run/agenix.d"}

// systemPlace is true when p is one of systemPlaces, in one or holds one. The
// letter case is not looked at: a volume that folds it (macOS) takes /DEV/fd.
func systemPlace(p string) bool {
	p = strings.ToLower(p)
	for _, s := range systemPlaces {
		s = strings.ToLower(s)
		if within(p, s) || within(s, p) {
			return true
		}
	}
	return false
}

// anotherHome is why something is a place of the list in some other home
// (another user's, a Windows one, a backup disk): the last steps of one of its
// names outside this home are the names of one (.aws, .config/gh), in any
// letter case; "" when none is. In this home the list itself says what is
// refused. What lies in such a folder is told by the way there
// (resolved.passed), or by not going into it (heldDir.place).
func (g *HostGuard) anotherHome(names []called) string {
	for _, c := range names {
		if c.home {
			continue
		}
		at := strings.ToLower(filepath.ToSlash(c.path))
		for _, n := range g.homeNames[path.Base(at)] {
			if !strings.HasSuffix(at, n) {
				continue
			}
			if slices.ContainsFunc(otherAgentFolders, func(d string) bool { return within(n[1:], d) }) {
				return ReasonLinkOtherAgent
			}
			return ReasonImportDenied
		}
	}
	return ""
}

// placeNamed is why something with these names is a place by name: one of
// systemPlaces, or of the list in another home.
func (g *HostGuard) placeNamed(names []called) string {
	if slices.ContainsFunc(names, func(c called) bool {
		return slices.ContainsFunc(systemPlaces, func(s string) bool { return strings.EqualFold(c.path, s) })
	}) {
		return ReasonLinkSystem
	}
	return g.anotherHome(names)
}

// placeAlso is placeNamed for the other names d was reached by.
func (g *HostGuard) placeAlso(d heldDir) string {
	names := make([]called, len(d.also))
	for i, a := range d.also {
		names[i].path = a
	}
	return g.placeNamed(names)
}

// held fills in what the guard knows of the folder d, just opened in parent.
func (g *HostGuard) held(d, parent heldDir) heldDir {
	if g == nil {
		d.place = ReasonImportDenied
		return d
	}
	d.isHome = g.homeID != nil && os.SameFile(d.chain[len(d.chain)-1], g.homeID)
	d.place = g.placeOf(called{d.path, parent.inHome}, d.chain)
	d.inHome = d.isHome || parent.inHome
	return d
}

// placeOf is why the held folder c is itself a place of the list (by identity,
// so a bind mount or a second name of one is), of systemPlaces, or of the list
// in another home; "" when it is none.
func (g *HostGuard) placeOf(c called, chain []fs.FileInfo) string {
	same := func(id fs.FileInfo) bool { return os.SameFile(chain[len(chain)-1], id) }
	switch {
	case slices.ContainsFunc(g.agentIDs, same):
		return ReasonLinkOtherAgent
	case slices.ContainsFunc(g.denyIDs, same):
		return ReasonImportDenied
	}
	return g.placeNamed([]called{c})
}

// sharedEntry is true for the entry name of the held folder d when d is this
// home's Codex folder and name one of the two a link may lead to.
func (g *HostGuard) sharedEntry(d heldDir, name string) bool {
	return (name == codexSharedFile || name == codexSharedFolder) &&
		slices.ContainsFunc(g.agentIDs, func(id fs.FileInfo) bool { return os.SameFile(d.chain[len(d.chain)-1], id) })
}

// inShared is true when the held place p is Codex's AGENTS.md, a file, or its
// prompts folder or something in it. chain has one identity for each step of p
// and one for "/".
func (g *HostGuard) inShared(p string, chain []fs.FileInfo) bool {
	steps := strings.Split(strings.Trim(filepath.ToSlash(p), "/"), "/")
	if len(steps) != len(chain)-1 {
		return false
	}
	for i, s := range steps {
		if !g.sharedEntry(heldDir{chain: chain[:i+1]}, s) {
			continue
		}
		return s == codexSharedFolder && chain[i+1].IsDir() || i == len(steps)-1 && s == codexSharedFile && chain[i+1].Mode().IsRegular()
	}
	return false
}

// inAnotherAgents is true when the held place is another agent's folder of
// this home, or in one.
func (g *HostGuard) inAnotherAgents(p string, chain []fs.FileInfo) bool {
	for _, d := range g.agentDirs {
		if within(filepath.Clean(p), d) {
			return true
		}
	}
	return slices.ContainsFunc(chain, func(fi fs.FileInfo) bool {
		return slices.ContainsFunc(g.agentIDs, func(d fs.FileInfo) bool { return os.SameFile(fi, d) })
	})
}

// bundleLinkRefused is heldRefused for a link the bundle's walk follows: the
// whole list, without the home rule (walkBundle says why). With no home known
// there is no list, so no link is followed.
func (g *HostGuard) bundleLinkRefused(p string, chain []fs.FileInfo) (string, bool) {
	if len(g.homes) == 0 {
		return ReasonLinkUnresolved, true
	}
	if reason, bad := g.heldDenied(p, chain); bad {
		if reason == ReasonImportDenied && g.inAnotherAgents(p, chain) {
			reason = ReasonLinkOtherAgent
		}
		return reason, true
	}
	if systemPlace(p) {
		return ReasonLinkSystem, true
	}
	inHome := g.homeID != nil && slices.ContainsFunc(chain, func(fi fs.FileInfo) bool { return os.SameFile(fi, g.homeID) })
	reason := g.anotherHome([]called{{p, inHome}})
	return reason, reason != ""
}

// heldDenied is the part of heldRefused that is not about the home.
func (g *HostGuard) heldDenied(p string, chain []fs.FileInfo) (string, bool) {
	if reason, bad := enclosingTree(g.source, p); bad {
		return reason, true
	}
	clean, shared := filepath.Clean(p), g.inShared(p, chain)
	for _, d := range g.deny {
		if (within(clean, d) || within(d, clean)) && !(shared && slices.Contains(g.agentDirs, d)) {
			return ReasonImportDenied, true
		}
	}
	for _, fi := range chain {
		for _, d := range g.denyIDs {
			if os.SameFile(fi, d) && !(shared && slices.ContainsFunc(g.agentIDs, func(id fs.FileInfo) bool { return os.SameFile(id, d) })) {
				return ReasonImportDenied, true
			}
		}
	}
	for _, a := range g.aboveIDs {
		if os.SameFile(chain[len(chain)-1], a) {
			return ReasonImportDenied, true
		}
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

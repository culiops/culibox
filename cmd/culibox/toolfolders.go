package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// toolGuard holds which folders are program folders of the Library now, and
// where boxes can write (#437). Programs of such a folder run in boxes by name,
// so a box must never write there: the box layer refuses a workspace over one of
// Dirs, nothing a box wrote comes home into one of Paths by itself, and the
// checks of a folder get their view of this machine from Env. A folder that left
// the Library counts for as long as a live session has it mounted (Mounted).
//
// An add takes Pending before it checks the folder, and a spawn records its
// workspace before it asks Dirs, so of an add and a spawn that race one always
// sees the other.
type toolGuard struct {
	mu      sync.Mutex
	unread  *unreadList     // why the Library's list is not known; nil once it is
	added   map[string]bool // in the Library
	pending map[string]int  // how many adds check the folder now
	places  *toolPlaces     // nil until use
	mounted map[string]int  // how many live sessions have the folder in their box
}

func newToolGuard() *toolGuard {
	return &toolGuard{unread: &unreadList{}, added: map[string]bool{}, pending: map[string]int{}}
}

// unreadList is why the program folders of the Library are not known. Nothing
// reads the list again before a restart. The zero value: not read yet.
type unreadList struct {
	path string // what to repair or remove
	err  error
}

func (e *unreadList) Error() string {
	if e.err == nil {
		return "it is not read yet"
	}
	return fmt.Sprintf("repair or remove %s and restart CuliBox (%v)", e.path, e.err)
}

func (e *unreadList) Unwrap() error { return e.err }

// noBox is what the user reads of it.
func (e *unreadList) noBox() error {
	return fmt.Errorf("CuliBox cannot tell which %ss your Library holds, so no box can start: %w", box.ToolFolderKind, e)
}

// fill takes the folders the Library holds. Call it once at boot, before
// anything can record or start a boxed session. st is nil when the Library is
// off. When library.json was not loaded (it is damaged, or from a newer
// CuliBox) the folders come from the rows that can still be read; if that
// cannot be all of them the list stays unknown, see Paths.
func (g *toolGuard) fill(st *library.Store, dataDir string) {
	var paths []string
	var unread *unreadList
	if st != nil && st.LoadErr() == nil {
		for _, e := range st.List() {
			if e.Kind == library.KindFolder {
				paths = append(paths, e.Source.Path)
			}
		}
	} else {
		if paths, unread = foldersOnDisk(filepath.Join(dataDir, library.DirName)); unread != nil {
			log.Printf("library: cannot tell which %ss it holds, so no box starts and nothing a box wrote comes home by itself: %v", box.ToolFolderKind, unread)
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.unread = unread
	for _, p := range paths {
		g.added[p] = true
	}
}

// foldersOnDisk is foldersInFile for the Library's folder dir, which the store
// did not open or load. No file is no folder only in a real folder or where dir
// is not there itself: behind a link that leads elsewhere now, nobody knows.
func foldersOnDisk(dir string) ([]string, *unreadList) {
	file := filepath.Join(dir, library.FileName)
	paths, err := foldersInFile(file)
	if err == nil {
		return paths, nil
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		fi, derr := os.Lstat(dir)
		switch {
		case errors.Is(derr, fs.ErrNotExist):
			return nil, nil
		case derr != nil:
			return nil, &unreadList{dir, derr}
		case !fi.IsDir():
			return nil, &unreadList{dir, errors.New("it is not a real folder")}
		}
		if _, lerr := os.Lstat(file); errors.Is(lerr, fs.ErrNotExist) {
			return nil, nil
		}
	}
	return paths, &unreadList{file, err}
}

// foldersInFile reads the program folders from a library.json the store did not
// load. It asks no more of the file than it needs: a list of rows, each with a
// kind, a folder with a path a box could mount. An error says that a folder may
// be missing from paths.
func foldersInFile(file string) (paths []string, err error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64<<20)) // a file cut here does not parse
	if err != nil {
		return nil, err
	}
	var ff struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(b, &ff); err != nil {
		return nil, err
	}
	if ff.Entries == nil {
		return nil, errors.New("it has no entries")
	}
	for i, raw := range ff.Entries {
		var row struct {
			Kind   library.Kind    `json:"kind"`
			Source json.RawMessage `json:"source"`
		}
		if jerr := json.Unmarshal(raw, &row); jerr != nil || row.Kind == "" {
			err = fmt.Errorf("entry %d has no kind", i+1)
			continue
		}
		if row.Kind != library.KindFolder {
			continue
		}
		var src struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(row.Source, &src) != nil || config.CheckToolFolderShape(src.Path) != nil {
			err = fmt.Errorf("entry %d is a %s with no usable path", i+1, box.ToolFolderKind)
			continue
		}
		paths = append(paths, src.Path)
	}
	return paths, err
}

// Pending protects p while an add checks it. Call it before the check, with a
// path that passed config.CheckToolFolderShape, and call release when the add is
// over, whatever came of it: Commit is what keeps the folder.
func (g *toolGuard) Pending(p string) (release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pending[p]++
	return sync.OnceFunc(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.pending[p]--; g.pending[p] == 0 {
			delete(g.pending, p)
		}
	})
}

// Mounted protects paths while a session's box has them mounted, until release.
// A box keeps its mounts for as long as it runs, so a folder that has left the
// Library stays here until the last session that runs its programs ended: else
// another box could take it as its workspace and write those programs.
func (g *toolGuard) Mounted(paths []string) (release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.mounted == nil {
		g.mounted = map[string]int{}
	}
	for _, p := range paths {
		g.mounted[p]++
	}
	return sync.OnceFunc(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, p := range paths {
			if g.mounted[p]--; g.mounted[p] == 0 {
				delete(g.mounted, p)
			}
		}
	})
}

// protected is p as a directory no workspace may overlap. Of a folder that only
// sessions still hold, the refusal says that and the step: it is not in the
// Library any more.
func (g *toolGuard) protected(p string) box.ProtectedDir {
	d := box.ToolsDirProtected(p)
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.added[p] && g.pending[p] == 0 && g.mounted[p] > 0 {
		d.What = "a " + box.ToolFolderKind + " that running sessions use"
		d.Why = "holds programs they run, so no box may write there; end those sessions first" + mountedListStep
		d.UnreadStep = mountedUnreadStep
	}
	return d
}

// mountedUnreadStep is unreadableToolsStep (internal/box) for a folder that only
// sessions still hold.
const mountedUnreadStep = "make that folder readable or end those sessions" + mountedListStep

// mountedListStep ends both refusals over a removed folder: a restart ends no
// session, and gives one that runs on without a row its row back, so it can be
// ended.
const mountedListStep = "; if one is not in the list, restart CuliBox to get it back"

// Commit keeps p protected: it is in the Library now.
func (g *toolGuard) Commit(p string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.added[p] = true
}

// Drop lets p go: it is no longer in the Library. An add that checks the same
// folder at this moment still holds it.
func (g *toolGuard) Drop(p string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.added, p)
}

// list is every folder known, sorted: the Library's, the ones an add checks, and
// the ones live sessions have mounted.
func (g *toolGuard) list() (paths []string, unread *unreadList) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for p := range g.added {
		paths = append(paths, p)
	}
	for p := range g.pending {
		if !g.added[p] {
			paths = append(paths, p)
		}
	}
	for p := range g.mounted {
		if !g.added[p] && g.pending[p] == 0 {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return paths, g.unread
}

// Dirs is the folders as directories no workspace may overlap. While the list
// is unknown it holds the ones that could be read; SpawnGate refuses every box
// for the rest, with a reason of its own.
func (g *toolGuard) Dirs() []box.ProtectedDir {
	paths, _ := g.list()
	var out []box.ProtectedDir
	for _, p := range paths {
		out = append(out, g.protected(p))
	}
	return out
}

// Paths is the folders nothing a box wrote may come home into by itself
// (cloneHooks.toolDirs). While the list is unknown it holds "/" too: every path
// is held back, for the reason ListErr gives.
func (g *toolGuard) Paths() []string {
	paths, unread := g.list()
	if unread != nil {
		paths = append([]string{"/"}, paths...)
	}
	return paths
}

// ListErr is why Paths cannot name every folder, nil when it can
// (cloneHooks.toolDirsErr).
func (g *toolGuard) ListErr() error {
	if _, unread := g.list(); unread != nil {
		return unread
	}
	return nil
}

// SpawnGate refuses a boxed spawn while the list is unknown: its workspace could
// be a program folder, and nobody could say so (launcher.SetBoxGate; a host
// session never asks).
func (g *toolGuard) SpawnGate() error {
	if _, unread := g.list(); unread != nil {
		return fmt.Errorf("%w: %w", box.ErrBoxUnavailable, unread.noBox())
	}
	return nil
}

// bothGates is a and then b, for the launcher's one box gate.
func bothGates(a, b func() error) func() error {
	return func() error {
		if err := a(); err != nil {
			return err
		}
		return b()
	}
}

// toolPlaces is what the checks of a folder read of this machine. Every func is
// called at each check.
type toolPlaces struct {
	home      string
	protected []box.ProtectedDir // CuliBox's own directories
	shares    box.SharesFunc     // the box VM's folder list; nil without a VM

	registry func() []string          // folders a box ever worked in
	sessions func() []string          // folders of the boxed sessions
	projects func() []string          // default_cwd of the box projects
	desk     func() []string          // Desk's folder, once there is one
	clones   func() []config.Clone    // the projects' private copies
	recorded func() ([]string, error) // every private copy ever made
	data     []string                 // CuliBox's data folder and the box state root
}

// use sets where the checks of a folder look. Call it once at boot.
func (g *toolGuard) use(p *toolPlaces) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.places = p
}

// Env is what library.CheckFolder asks of this machine. own is the workspace of
// the spawn that asks, which counts even before it is recorded. Before use it is
// empty, and a check with an empty one is an error, never a pass.
func (g *toolGuard) Env(own ...string) library.FolderEnv {
	g.mu.Lock()
	p := g.places
	g.mu.Unlock()
	if p == nil {
		return library.FolderEnv{}
	}
	return library.FolderEnv{
		// A readable folder's own checks. The folders of the Library are not in
		// protected: this one may be in the Library already.
		Disk:     func(dir string) (*box.FileID, error) { return box.CheckContextPathID(dir, p.home, p.protected, nil) },
		Shared:   p.shared,
		Writable: func() []library.WritablePlace { return p.writable(own) },
	}
}

func (p *toolPlaces) shared(dir string) error {
	if p.shares == nil {
		return nil
	}
	v, err := p.shares()
	if err != nil {
		return fmt.Errorf("cannot read the box VM's folder list: %w", err)
	}
	return v.Check(dir, false) // a box only reads the folder
}

// writable lists every place a box can write, each once, under the first of its
// meanings. clone_of of a private copy is not one: its box only reads it. The
// list is empty when the record of the copies cannot be read, which
// library.CheckFolder takes for a broken list, not for "nowhere".
func (p *toolPlaces) writable(own []string) []library.WritablePlace {
	copies, err := p.recorded()
	if err != nil {
		log.Printf("library: a %s cannot be checked: the record of private copies cannot be read: %v", box.ToolFolderKind, err)
		return nil
	}
	seen := map[string]bool{}
	var out []library.WritablePlace
	add := func(what string, dirs ...string) {
		for _, d := range dirs {
			if d == "" {
				continue
			}
			if abs, err := filepath.Abs(d); err == nil { // as a spawn makes it
				d = abs
			}
			if !seen[d] {
				seen[d] = true
				out = append(out, library.WritablePlace{Path: d, What: what})
			}
		}
	}
	for _, c := range p.clones() {
		add("copy", c.Dir)
	}
	add("copy", copies...)
	add("workspace", own...)
	add("workspace", p.registry()...)
	add("workspace", p.sessions()...)
	add("workspace", p.projects()...)
	add("workspace", p.desk()...)
	add("data", p.data...)
	return out
}

// folderProbe asks the box image which of names it has as programs, in one
// container of the exact image that is there now.
func folderProbe(p bundle.ImageProber) func(names []string) (map[string]bool, error) {
	return func(names []string) (map[string]bool, error) {
		id, err := p.ImageID()
		if err != nil {
			return nil, err
		}
		facts, err := p.Probe(id, names)
		if err != nil {
			return nil, err
		}
		return facts.Resolves, nil
	}
}

// libraryFolderPath is the path of a program folder of the Library by its entry
// name.
func libraryFolderPath(st *library.Store) func(name string) (path string, ok bool) {
	return func(name string) (string, bool) {
		e, ok := st.Get(library.KindFolder, name)
		return e.Source.Path, ok
	}
}

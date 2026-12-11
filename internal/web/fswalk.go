package web

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// The walk behind walkTree. filepath.WalkDir opens every folder by its path, so a folder a box swaps for a link
// between the listing of its parent and its own open is entered at the link's target, and a .git read by path goes
// there too. This walk holds every folder by a descriptor instead: a folder is opened relative to its parent's
// descriptor, never following a link and never waiting on a FIFO, and everything below it is reached through that
// descriptor. Order, SkipDir, SkipAll and the second visit on a folder that cannot be read are filepath.WalkDir's.

// walkReadChunk is how many entries one read of a folder asks for: the clock is checked between chunks, so one huge
// folder cannot carry a walk past its budget.
const walkReadChunk = 256

// walkDirFlags open a folder: nothing but a folder (O_DIRECTORY), no link (O_NOFOLLOW), and an open that cannot wait
// (O_NONBLOCK) should the kernel open a FIFO before judging it.
const walkDirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC

// errWalkCut ends a folder read that ran past the walk's deadline.
var errWalkCut = errors.New("walk: past its deadline")

// walkOpenHook, when set, is called with a folder's path right before the walk opens it: a test swaps the folder there.
var walkOpenHook func(dir string)

// walkHandle is a folder entry of the walk, opened on first use: a visit that wants to look inside (a .git file) and
// the walk descending into it share the one descriptor, so both see the same folder.
type walkHandle struct {
	parent     *os.File
	name, path string
	f          *os.File
	err        error
	opened     bool
}

// open opens the folder relative to its parent's descriptor (walkDirFlags), once.
func (h *walkHandle) open() (*os.File, error) {
	if !h.opened {
		h.opened = true
		if walkOpenHook != nil {
			walkOpenHook(h.path)
		}
		h.f, h.err = openDirAt(h.parent, h.name, h.path)
	}
	return h.f, h.err
}

func (h *walkHandle) close() {
	if h.f != nil {
		h.f.Close()
		h.f = nil
	}
}

// openDirAt opens the folder name in the open folder parent with walkDirFlags; path is only its name for errors.
func openDirAt(parent *os.File, name, path string) (*os.File, error) {
	fd, err := openat(int(parent.Fd()), name, walkDirFlags)
	if err != nil {
		return nil, &fs.PathError{Op: "openat", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

func openat(dfd int, name string, flags int) (int, error) {
	for {
		fd, err := unix.Openat(dfd, name, flags, 0)
		if err != unix.EINTR {
			return fd, err
		}
	}
}

// openWalkRoot opens the walk's root folder. linkFree: root is absolute and has no link anywhere on it (a name
// index root, judged by its path), so it is opened one component at a time from "/" with walkDirFlags and a link
// swapped in above it after that judgment is refused. Otherwise only the root itself must not be a link (as
// filepath.WalkDir, which Lstats it); the path above it is the host's and resolves as written.
func openWalkRoot(root string, linkFree bool) (*os.File, error) {
	if !linkFree {
		fd, err := openat(unix.AT_FDCWD, root, walkDirFlags)
		if err != nil {
			return nil, &fs.PathError{Op: "open", Path: root, Err: err}
		}
		return os.NewFile(uintptr(fd), root), nil
	}
	if !filepath.IsAbs(root) {
		return nil, &fs.PathError{Op: "open", Path: root, Err: fs.ErrInvalid}
	}
	fd, err := openat(unix.AT_FDCWD, "/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: "/", Err: err}
	}
	cur := os.NewFile(uintptr(fd), "/")
	for _, c := range strings.Split(filepath.Clean(root), string(filepath.Separator)) {
		if c == "" {
			continue
		}
		next, err := openDirAt(cur, c, root)
		cur.Close()
		if err != nil {
			return nil, err
		}
		cur = next
	}
	return cur, nil
}

// walkVisit is one visit of the walk: p the entry's path (root joined with the names below it), d its entry as the
// folder listing typed it, h the entry's handle when d is a folder (nil otherwise), err set on the second visit of a
// folder that could not be opened or read. Its return is filepath.WalkDir's: SkipDir, SkipAll or nil.
type walkVisit func(p string, d fs.DirEntry, h *walkHandle, err error) error

type walker struct {
	deadline time.Time
	visit    walkVisit
	n        int  // entries visited below the root
	cut      bool // the deadline ended the walk
}

// walkHandles walks root in lexical order, a folder before its contents, as filepath.WalkDir does, holding each
// folder by its handle (see the top of this file). The clock is checked every 512 entries visited and after every
// full chunk of a folder read; past deadline the walk ends and walkHandles returns false. A root that cannot be
// opened as a folder is visited once with its error and walks nothing.
func walkHandles(root string, linkFree bool, deadline time.Time, visit walkVisit) (complete bool) {
	f, err := openWalkRoot(root, linkFree)
	if err != nil {
		visit(root, nil, nil, err)
		return true
	}
	h := &walkHandle{path: root, f: f, opened: true}
	defer h.close()
	fi, err := f.Stat()
	if err != nil {
		visit(root, nil, nil, err)
		return true
	}
	w := &walker{deadline: deadline, visit: visit}
	w.walk(root, fs.FileInfoToDirEntry(fi), h, true)
	return !w.cut
}

// walk visits p and, when it is a folder the visit does not skip, everything below it.
func (w *walker) walk(p string, d fs.DirEntry, h *walkHandle, isRoot bool) error {
	if !isRoot {
		if w.n++; w.n%512 == 0 && time.Now().After(w.deadline) {
			w.cut = true
			return fs.SkipAll
		}
	}
	if err := w.visit(p, d, h, nil); err != nil || !d.IsDir() {
		if err == fs.SkipDir && d.IsDir() {
			err = nil
		}
		return err
	}
	f, err := h.open()
	var ents []fs.DirEntry
	if err == nil {
		ents, err = w.read(f)
	}
	if err == errWalkCut {
		return fs.SkipAll
	}
	if err != nil {
		// Second visit, to report the folder could not be opened or read.
		if err = w.visit(p, d, h, err); err != nil {
			if err == fs.SkipDir {
				err = nil
			}
			return err
		}
	}
	for _, e := range ents {
		p1 := filepath.Join(p, e.Name())
		var h1 *walkHandle
		if e.IsDir() {
			h1 = &walkHandle{parent: f, name: e.Name(), path: p1}
		}
		err := w.walk(p1, e, h1, false)
		if h1 != nil {
			h1.close()
		}
		if err != nil {
			if err == fs.SkipDir {
				break
			}
			return err
		}
	}
	return nil
}

// read lists the open folder f sorted by name, walkReadChunk entries at a time; past the deadline after a full
// chunk it stops with errWalkCut. An error mid-read returns the entries read so far with it, as os.ReadDir does.
func (w *walker) read(f *os.File) ([]fs.DirEntry, error) {
	var all []fs.DirEntry
	var err error
	for {
		var ents []fs.DirEntry
		ents, err = f.ReadDir(walkReadChunk)
		all = append(all, ents...)
		if err == io.EOF {
			err = nil
			break
		}
		if err != nil {
			break
		}
		if len(ents) == walkReadChunk && time.Now().After(w.deadline) {
			w.cut = true
			return nil, errWalkCut
		}
	}
	slices.SortFunc(all, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return all, err
}

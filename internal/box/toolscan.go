package box

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// What a library folder of programs is checked for beyond a context path: a
// file or folder in it that is changed through another path, and its size.

// HostMounts is this machine's mount table as one check of a folder read it
// (ReadHostMounts). The zero value was never read, and what is asked of it is
// an error.
type HostMounts struct {
	read bool
	ms   []mountEntry // nil where the OS has no table (macOS)
}

// ReadHostMounts reads the mount table, all of it or an error: a mount left out
// could be the one that leads to a folder a box can write. On an OS without a
// table (see hostMountInfo) the result holds none.
func ReadHostMounts() (HostMounts, error) {
	if hostMountInfo == nil {
		return HostMounts{read: true}, nil
	}
	b, err := hostMountInfo()
	if err != nil {
		return HostMounts{}, &mountTableError{err}
	}
	return ParseHostMounts(b)
}

// ParseHostMounts is ReadHostMounts for the bytes of a table.
func ParseHostMounts(b []byte) (HostMounts, error) {
	ms, err := parseTable(b, true)
	if err != nil {
		return HostMounts{}, &mountTableError{err}
	}
	return HostMounts{read: true, ms: ms}, nil
}

var errMountsNotRead = &mountTableError{errors.New("it was not read")}

// below is a mount point strictly below the folder p, a file mounted there
// included, or "". p is a physical path, as the table's are.
func (h HostMounts) below(p string) string {
	for _, m := range h.ms {
		if rel, ok := relUnder(m.point, p); ok && rel != "." {
			return m.point
		}
	}
	return ""
}

// MountedAt reports whether something is mounted at p itself.
func (h HostMounts) MountedAt(p string) bool {
	return slices.ContainsFunc(h.ms, func(m mountEntry) bool { return m.point == p })
}

// MountsIn reports whether something is mounted strictly below the folder dir.
func (h HostMounts) MountsIn(dir string) bool { return h.below(dir) != "" }

// Alias reports whether p is dir, or is in it, under another path: a bind mount
// shows one folder at two places, and neither the spelling nor the parents of
// one say so (#308, wsAlias). What two paths say by themselves is not asked
// here, that is clone.BoxOwned. p need not exist. Without a mount table there
// are no such mounts and the answer is no.
func (h HostMounts) Alias(p, dir string) (bool, error) {
	if !h.read {
		return false, errMountsNotRead
	}
	if h.ms == nil {
		return false, nil
	}
	pd, err := readDiskPath(p)
	if err != nil {
		return false, err
	}
	dw, err := WalkPath(dir)
	if err != nil {
		return false, err
	}
	return h.alias(pd, dw.Folder)
}

// alias is Alias for a p that was read, the physical path of dir and a table.
func (h HostMounts) alias(p diskPath, dir string) (bool, error) {
	rel, err := wsAlias(h.ms, p.there, dir)
	return rel != "", err
}

// diskPath is what the disk says of a path, for the comparisons with the mount
// table: read once and compared with many folders.
type diskPath struct {
	folder string     // WalkPath's
	there  string     // folder, or the nearest folder above it that is there
	up     []folderID // there and each folder above it; only readFolderIDs fills it
}

// folderID is a physical path and what is there.
type folderID struct {
	path string
	fi   fs.FileInfo
}

// readDiskPath reads p. What is not there yet is where its nearest folder is, and
// only a folder that is there can be compared on disk.
func readDiskPath(p string) (diskPath, error) {
	w, err := WalkPath(p)
	if err != nil {
		return diskPath{}, err
	}
	d := diskPath{folder: w.Folder, there: w.Folder}
	for {
		_, err := diskLstat(d.there)
		if err == nil {
			return d, nil
		}
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return diskPath{}, err
		}
		d.there = filepath.Dir(d.there)
	}
}

// readFolderIDs is readDiskPath with up.
func readFolderIDs(p string) (diskPath, error) {
	d, err := readDiskPath(p)
	if err != nil {
		return diskPath{}, err
	}
	for at := d.there; ; at = filepath.Dir(at) {
		fi, err := diskLstat(at)
		if err != nil {
			return diskPath{}, err
		}
		d.up = append(d.up, folderID{at, fi})
		if at == filepath.Dir(at) {
			return d, nil
		}
	}
}

// unreadDirError is a protected directory whose path cannot be read, so nothing
// can be compared with it.
type unreadDirError struct{ err error }

func (e *unreadDirError) Error() string { return e.err.Error() }
func (e *unreadDirError) Unwrap() error { return e.err }

// dirOnDisk is what the disk says of a protected directory: where its path leads,
// and each folder a link on the way there sits in. A box that can write one of
// those can swap the link.
type dirOnDisk struct {
	diskPath
	links []diskPath
}

func readDirOnDisk(p string) (dirOnDisk, error) {
	w, err := WalkPath(p)
	if err != nil {
		return dirOnDisk{}, err
	}
	at, err := readFolderIDs(w.Folder)
	if err != nil {
		return dirOnDisk{}, err
	}
	d := dirOnDisk{diskPath: at}
	for _, f := range w.Looked {
		// One that another of them is in says nothing of its own.
		if slices.ContainsFunc(w.Forms(), func(in string) bool { return in != f && pathWithin(in, f, false) }) || f == w.Folder {
			continue
		}
		l, err := readFolderIDs(f)
		if err != nil {
			return dirOnDisk{}, err
		}
		d.links = append(d.links, l)
	}
	return d, nil
}

// overlap says how a workspace is d, in it or holds it though their paths do not
// say so: "it is", "it is inside", "it contains", each with the way, or "" when
// it does not. ws is what the disk says of the workspace, wsErr why that is not
// known.
func (h HostMounts) overlap(ws diskPath, wsErr error, d ProtectedDir) (string, error) {
	on, err := readDirOnDisk(d.Path)
	if errors.Is(err, syscall.ELOOP) {
		return "", nil // it leads to no folder now
	} else if err != nil {
		return "", &unreadDirError{err}
	}
	if !h.read {
		return "", errMountsNotRead
	}
	if wsErr != nil {
		return "", wsErr
	}
	how, err := h.shows(ws, on, d)
	if err != nil {
		return "", err
	}
	if how != "" {
		return how + ", through a bind mount", nil
	}
	if how = h.sameFolder(ws, on, d.Inside); how != "" {
		return how + ", under another name", nil
	}
	return "", nil
}

// sameFolder is overlap by the identity of the folders. A disk can take two names
// for one folder, and neither path says so: the Unicode forms of a letter on
// macOS, upper and lower case on some Linux disks (vfat, a network share). Two
// paths that the mount table shows to be one folder are left to shows: another
// disk mounted below one of them is not below the other. inside asks for a
// workspace in d too.
func (h HostMounts) sameFolder(ws diskPath, d dirOnDisk, inside bool) string {
	same := func(a, b folderID) bool {
		if !os.SameFile(a.fi, b.fi) {
			return false
		}
		ma, mb := mountOf(h.ms, a.path), mountOf(h.ms, b.path)
		return ma == nil || mb == nil || ma.dev != mb.dev || fsPath(ma, a.path) != fsPath(mb, b.path)
	}
	wsIs, dIs := ws.there == ws.folder, d.there == d.folder // else up is of what would hold it
	if wsIs && dIs && same(ws.up[0], d.up[0]) {
		return "it is"
	}
	if wsIs {
		for _, at := range append([]diskPath{d.diskPath}, d.links...) {
			if slices.ContainsFunc(at.up, func(above folderID) bool { return same(ws.up[0], above) }) {
				return "it contains"
			}
		}
	}
	if inside && dIs && slices.ContainsFunc(ws.up, func(above folderID) bool { return same(above, d.up[0]) }) {
		return "it is inside"
	}
	return ""
}

// shows is overlap by the mount table. A part of d in the workspace reads as
// "it contains", a part of the workspace in d as "it is inside".
func (h HostMounts) shows(ws diskPath, on dirOnDisk, d ProtectedDir) (string, error) {
	if h.ms == nil {
		return "", nil
	}
	in, err := h.aliasOf(ws, on.folder, d)
	if err != nil {
		return "", err
	}
	holds, err := h.holds(ws, on, d.Strict)
	if err != nil {
		return "", err
	}
	in = in && (holds || d.Inside) // else it says nothing
	if !in && !holds {
		if holds, err = h.partOf(on.folder, ws.folder, d, on.folder); err != nil {
			return "", err
		}
	}
	if !in && !holds && !d.OwnFiles {
		part, err := h.partOf(ws.folder, on.folder, d, on.folder)
		if err != nil {
			return "", err
		}
		in, holds = part && d.Inside, part && !d.Inside
	}
	switch {
	case in && holds:
		return "it is", nil
	case in:
		return "it is inside", nil
	case holds:
		return "it contains", nil
	}
	return "", nil
}

// holds reports whether the workspace shows d, or a folder a link on the way to d
// sits in.
func (h HostMounts) holds(ws diskPath, d dirOnDisk, strict bool) (bool, error) {
	for _, at := range append([]diskPath{d.diskPath}, d.links...) {
		if in, err := h.showsAt(at.there, ws.folder, strict, false); in || err != nil {
			return in, err
		}
	}
	return false, nil
}

// covers reports whether the folder ws is d, or holds it or a folder a link on the
// way to d sits in, by the mount table or by identity.
func (h HostMounts) covers(ws diskPath, d dirOnDisk) bool {
	if h.ms != nil {
		if in, err := h.holds(ws, d, false); in && err == nil {
			return true
		}
	}
	return h.sameFolder(ws, d, false) != ""
}

// aliasOf is whether the workspace is d or in it. Where only d's own files count
// (OwnFiles), a folder from elsewhere that is mounted in d is not in it.
func (h HostMounts) aliasOf(ws diskPath, dir string, d ProtectedDir) (bool, error) {
	return h.showsAt(ws.there, dir, d.Strict, d.OwnFiles)
}

// showsAt is alias, and with own only through the mount dir itself is on. strict
// makes a place the disk does not confirm an error. Else it is none: a network
// mount can give / as its root whatever folder of the server it shows, and two
// unrelated ones then look like one to the table.
func (h HostMounts) showsAt(x, dir string, strict, own bool) (bool, error) {
	at, err := aliasPaths(h.ms, x, dir)
	if err != nil {
		return false, err
	}
	for _, a := range at {
		if (!own || !a.below) && sameHostDir(x, a.path) {
			return true, nil
		}
	}
	if strict && len(at) > 0 {
		return false, notSameDir(x, at[len(at)-1].path)
	}
	return false, nil
}

// partOf reports whether something mounted below the folder in shows a part of
// the folder of, one of which is d at dir. For a Strict d the table alone decides,
// for any other the disk confirms it, as in showsAt. A d without Inside holds what
// matters directly in it, so there only a file of its own counts. With OwnFiles it
// is asked only about what the workspace shows of d, and one file is not counted:
// people mount /dev/null over a file no tool should read, and /etc/hosts in a
// chroot.
func (h HostMounts) partOf(of, in string, d ProtectedDir, dir string) (bool, error) {
	if !d.Inside && d.OwnFiles {
		return false, nil
	}
	parts, err := h.mountedParts(of, in)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(parts, func(p mountedPart) bool {
		inDir := p.of
		if dir == in {
			inDir = p.in
		}
		switch {
		case d.Strict:
			return true
		case d.OwnFiles && p.other:
			return false
		case d.OwnFiles && singleFile(inDir):
			return false
		case !d.Inside && filepath.Dir(inDir) != dir:
			return false
		case !d.Inside:
			if fi, err := diskLstat(inDir); err != nil || fi.IsDir() {
				return false
			}
		}
		return sameHostDir(p.of, p.in)
	}), nil
}

// singleFile is whether p is a plain file or a character device (/dev/null). A
// socket is not one: what listens on it is reached through any name of it.
func singleFile(p string) bool {
	fi, err := diskLstat(p)
	return err == nil && (fi.Mode().IsRegular() || fi.Mode()&os.ModeCharDevice != 0)
}

// PartMountedIn reports whether something mounted below the folder ws shows a
// folder or a file of dir there, or holds dir. Alias does not say it: neither
// path is in the other then. What is mounted below dir is a part of it too, so
// one folder mounted in both is found. The table alone decides, the disk is not
// asked. What two paths say by themselves is not asked here.
func (h HostMounts) PartMountedIn(dir, ws string) (bool, error) {
	if !h.read {
		return false, errMountsNotRead
	}
	if h.ms == nil {
		return false, nil
	}
	ww, err := WalkPath(ws)
	if err != nil {
		return false, err
	}
	if h.below(ww.Folder) == "" {
		return false, nil // the usual case, asked for every place a box can write
	}
	dw, err := WalkPath(dir)
	if err != nil {
		return false, err
	}
	return h.partMountedIn(dw.Folder, ww.Folder)
}

// partMountedIn is PartMountedIn for two physical paths.
func (h HostMounts) partMountedIn(dir, ws string) (bool, error) {
	parts, err := h.mountedParts(dir, ws)
	return len(parts) > 0, err
}

// mountedPart is one folder or file at two paths, as the mount table has it: in a
// folder, and in another where it, or what holds it, is mounted. other says that it
// is mounted in the first one too.
type mountedPart struct {
	of, in string
	other  bool
}

// mountedParts is every part of the folder dir that something mounted below ws
// shows there. Both are physical paths.
func (h HostMounts) mountedParts(dir, ws string) ([]mountedPart, error) {
	if h.below(ws) == "" {
		return nil, nil
	}
	md := mountOf(h.ms, dir)
	if md == nil { // also a table without /, in which nothing can be seen
		return nil, &mountTableError{fmt.Errorf("it holds no mount for %s", dir)}
	}
	type source struct {
		dev, path, at string
		other         bool
	}
	parts := []source{{md.dev, fsPath(md, dir), dir, false}}
	for _, m := range h.mountedBelow(dir) {
		parts = append(parts, source{m.dev, m.root, m.point, true})
	}
	var out []mountedPart
	for _, m := range h.mountedBelow(ws) {
		for _, part := range parts {
			if m.dev != part.dev {
				continue
			}
			if rel, ok := relUnder(m.root, part.path); ok {
				out = append(out, mountedPart{filepath.Join(part.at, rel), m.point, part.other})
			} else if rel, ok := relUnder(part.path, m.root); ok {
				out = append(out, mountedPart{part.at, filepath.Join(m.point, rel), part.other})
			}
		}
	}
	return out, nil
}

// mountedBelow is the mounts strictly below the folder p that can be seen there.
// p is a physical path.
func (h HostMounts) mountedBelow(p string) []*mountEntry {
	var out []*mountEntry
	for i := range h.ms {
		m := &h.ms[i]
		if rel, ok := relUnder(m.point, p); ok && rel != "." && m.visibleIn(h.ms) {
			out = append(out, m)
		}
	}
	return out
}

// ToolScan is what ScanToolFolder found. A path in it is the first one of its
// kind, in walk order, or "".
type ToolScan struct {
	Entries int // everything seen, the folder itself included
	Direct  int // entries directly in the folder
	// HardLink is a regular file with more than one name: a write through the
	// other name changes the program.
	HardLink string
	// MountPoint is a folder or file in the folder where something else is
	// mounted. A scan that finds one in the mount table reports nothing else.
	MountPoint string
	IPC        string // a unix socket or named pipe
}

var (
	// ErrToolFolderTooLarge marks a folder with more entries than a scan reads.
	ErrToolFolderTooLarge = errors.New("too large to scan")
	// ErrToolFolderUnreadable marks a folder with something in it that CuliBox
	// cannot read.
	ErrToolFolderUnreadable = errors.New("cannot be read")
)

// ScanToolFolder walks the folder p once, no symlink followed, over at most
// socketScanMaxEntries entries. It fails closed: a tree over the limit and a
// folder it cannot read are errors, because either could hide what it looks
// for, and an error comes with no result.
//
// Mounts are read from the mount table, which also shows one from the same
// disk. Without a table (macOS) a folder on another device is one. Only a
// folder's device is compared: on an overlay file system the files of one plain
// folder can be on another device than the folder.
func ScanToolFolder(p string, mounts HostMounts) (ToolScan, error) {
	if !mounts.read {
		return ToolScan{}, errMountsNotRead
	}
	if point := mounts.below(p); point != "" {
		return ToolScan{MountPoint: point}, nil
	}
	var scan ToolScan
	var top *syscall.Stat_t
	unreadable := func(path string, err error) error {
		return fmt.Errorf("%s %q: %q %w: %q", ToolFolderKind, p, path, ErrToolFolderUnreadable, err)
	}
	err := filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return unreadable(path, err)
		}
		if scan.Entries >= socketScanMaxEntries {
			return fmt.Errorf("%s %q: %w (over %d entries)", ToolFolderKind, p, ErrToolFolderTooLarge, socketScanMaxEntries)
		}
		scan.Entries++
		if path != p && filepath.Dir(path) == p {
			scan.Direct++
		}
		fi, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) && path != p && !d.IsDir() {
			return nil // deleted since its folder was listed: an editor's temporary file
		}
		if err != nil {
			return unreadable(path, err)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return unreadable(path, errors.New("no device and link count"))
		}
		if path == p {
			if !fi.IsDir() {
				return unreadable(path, syscall.ENOTDIR)
			}
			top = st
		}
		switch {
		case fi.IsDir() && mounts.ms == nil && st.Dev != top.Dev:
			if scan.MountPoint == "" {
				scan.MountPoint = path
			}
			return fs.SkipDir
		case fi.Mode().IsRegular() && st.Nlink > 1 && scan.HardLink == "":
			scan.HardLink = path
		case fi.Mode()&(fs.ModeSocket|fs.ModeNamedPipe) != 0 && scan.IPC == "":
			scan.IPC = path
		}
		return nil
	})
	if err != nil {
		return ToolScan{}, err
	}
	return scan, nil
}

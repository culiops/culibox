//go:build linux

package box

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// ctxWalkHook, when set (tests only), runs after leafID opens each directory
// above the leaf, with that directory's path.
var ctxWalkHook func(dir string)

// statxID is the identity of what path names relative to dirfd (statx(2) with
// flags), with its birth time where the filesystem keeps one (STATX_BTIME in the
// answer's mask), else Birth 0. Dev is built as GNU stat builds %d (makedev of
// the major and minor), so it matches the in-box stat's.
func statxID(dirfd int, path string, flags int) (FileID, error) {
	var stx unix.Statx_t
	if err := unix.Statx(dirfd, path, flags|unix.AT_STATX_SYNC_AS_STAT, unix.STATX_TYPE|unix.STATX_INO|unix.STATX_BTIME, &stx); err != nil {
		return FileID{}, err
	}
	id := FileID{Dev: unix.Mkdev(stx.Dev_major, stx.Dev_minor), Ino: stx.Ino}
	if stx.Mask&unix.STATX_BTIME != 0 && stx.Btime.Sec >= 0 && stx.Btime.Sec <= maxBirthSec {
		id.Birth = stx.Btime.Sec*1e9 + int64(stx.Btime.Nsec)
	}
	return id, nil
}

// noFollowStat returns the Stat_t of the leaf p names, reached without following
// any symlink, and its birth time (statxID on the same descriptor, 0 when
// unknown). It opens one component at a time, each relative to the
// directory opened before it and with O_NOFOLLOW, so a component swapped for a
// symlink during the walk is refused or never consulted: the leaf found sits
// in the directories that were really there. A Lstat of the whole path would
// not do: it follows symlinks in every component but the last.
//
// On an openat failure at is the path walked so far, up to and including the
// component that failed; it is "" when opening "/" or the final Fstat failed.
// ctxWalkHook runs after each directory above the leaf is opened.
func noFollowStat(p string) (st unix.Stat_t, birth int64, at string, err error) {
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return st, 0, "", err
	}
	parts := strings.Split(strings.Trim(p, "/"), "/")
	cur := "/"
	for i, part := range parts {
		if part == "" {
			continue
		}
		flags := unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if i < len(parts)-1 {
			flags |= unix.O_DIRECTORY // an intermediate symlink fails here
		}
		next, err := unix.Openat(fd, part, flags, 0)
		unix.Close(fd)
		cur = filepath.Join(cur, part)
		if err != nil {
			return st, 0, cur, err
		}
		fd = next
		if i < len(parts)-1 && ctxWalkHook != nil {
			ctxWalkHook(cur)
		}
	}
	defer unix.Close(fd)
	if err = unix.Fstat(fd, &st); err != nil {
		return st, 0, "", err
	}
	// The same descriptor, so the same file: only the birth time is taken from it.
	if bid, berr := statxID(fd, "", unix.AT_EMPTY_PATH); berr == nil && bid.Dev == uint64(st.Dev) && bid.Ino == st.Ino {
		birth = bid.Birth
	}
	return st, birth, "", nil
}

// leafID returns the identity of the leaf p names, reached without following
// any symlink (see noFollowStat).
func leafID(p string) (*FileID, error) {
	st, birth, at, err := noFollowStat(p)
	if err != nil {
		if at != "" {
			return nil, ctxPathRefuse("", p, "changed while it was checked (%s: %v)", at, err)
		}
		return nil, ctxPathRefuse(PathUnreadable, p, "cannot be read (%v)", err)
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR, unix.S_IFREG:
	case unix.S_IFLNK:
		return nil, ctxPathRefuse(PathLink, p, "%s is a symlink; list the real path", p)
	default:
		return nil, ctxPathRefuse(PathNotFolder, p, "must be a directory or a regular file")
	}
	return &FileID{Dev: uint64(st.Dev), Ino: uint64(st.Ino), Birth: birth}, nil
}

// workspaceID returns the identity of the workspace directory p, which the
// caller has already resolved (absolute, no symlink in it). The same no-follow
// walk as leafID, so a component that has become a symlink since the
// resolution, the leaf included, is refused as ErrWorkspaceMountChanged rather
// than followed: the identity is that of the directory p was resolved to, never
// of where a link now leads. A leaf that is not a directory is the user's to
// fix and is an ErrUnboxableWorkspace.
func workspaceID(p string) (*FileID, error) {
	st, birth, at, err := noFollowStat(p)
	if err != nil {
		if at != "" {
			return nil, wsChanged(p, fmt.Sprintf("its path changed while it was being checked (%s: %v)", at, err))
		}
		return nil, wsChanged(p, fmt.Sprintf("it cannot be read (%v)", err))
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
	case unix.S_IFLNK:
		return nil, wsChanged(p, "its path is now a symlink")
	default:
		return nil, fmt.Errorf("%w: %s: it is not a directory", ErrUnboxableWorkspace, p)
	}
	return &FileID{Dev: uint64(st.Dev), Ino: uint64(st.Ino), Birth: birth}, nil
}

// MountID is the identity for Mount.ID of fi, the caller's Lstat of host path
// p: fi's device and inode, and the birth time a FileInfo does not carry, read
// by a statx of p that follows no symlink at the leaf. That read must find the
// same device and inode, else p changed between the two and it is an error.
// Nil off Linux, where the box VM reads the identity (see leafID).
func MountID(p string, fi fs.FileInfo) (*FileID, error) {
	id := fileInfoID(fi)
	if id == nil {
		return nil, nil
	}
	got, err := statxID(unix.AT_FDCWD, p, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOSYS) {
		return id, nil // a kernel before statx (4.11): no birth time to read
	}
	if err != nil {
		return nil, err
	}
	if got.Dev != id.Dev || got.Ino != id.Ino {
		return nil, fmt.Errorf("it changed while it was read")
	}
	id.Birth = got.Birth
	return id, nil
}

// fileInfoID is the identity of an open file's FileInfo, nil when it carries
// none. A FileInfo has no birth time (Birth 0, unknown); MountID adds it.
func fileInfoID(fi fs.FileInfo) *FileID {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return &FileID{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}
}

// hostChanged reports whether the host path p no longer shows born, the file a
// box's bind was made on (#400): nothing is there, or another file is. It reads
// the identity as MountID does at creation, a statx of p that follows no symlink
// at the leaf, and compares with Same, never with dev:ino alone (ext4 reuses an
// inode number, so a replaced file can bring the old one back). known is false
// when p cannot be read for another reason than "not found" or "not a
// directory" (permission, I/O): that is not a file that changed, and the caller
// keeps what it found on the pass before, so an unreadable workspace neither
// raises nor clears a warning.
func hostChanged(p string, born FileID) (changed, known bool) {
	got, err := statxID(unix.AT_FDCWD, p, unix.AT_SYMLINK_NOFOLLOW)
	switch {
	case err == nil:
		return !got.Same(born), true
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR):
		return true, true
	case errors.Is(err, unix.ENOSYS): // a kernel before statx: dev and inode only
		fi, lerr := os.Lstat(p)
		if lerr != nil {
			if errors.Is(lerr, fs.ErrNotExist) || errors.Is(lerr, unix.ENOTDIR) {
				return true, true
			}
			return false, false
		}
		id := fileInfoID(fi)
		return id != nil && !id.Same(born), true
	}
	return false, false
}

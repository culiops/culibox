//go:build linux

package box

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// lookUpNoFollow looks host path p up as the kernel walks it, one component at
// a time, each opened (O_PATH, O_NOFOLLOW) relative to the directory opened
// before it, the directories above the leaf with O_DIRECTORY, and keeps nothing
// it finds: what counts is that every component down to the leaf was looked up
// (see readProcMountTables). The leaf is looked up as itself, a symlink
// included, as lstat does.
//
// A path that is gone was looked up too: a component that is not there
// (ENOENT), or that is not a directory where the path goes on below it
// (ENOTDIR, a file where a folder was), ends the walk with nil, and the mount
// table decides. Any other failure is an error, so the check refuses as one
// that could not run: a folder made unsearchable (EACCES) stops the walk above
// the leaf, and a bind about to be dropped would stay in the table. So is a
// symlink above the leaf: every checked host path was resolved and walked with
// no symlink in it when its mount was made (the workspace by resolvePath and
// workspaceID, a guard below it, a context path by CheckContextPathID, Desk's
// by its own check), so a link there now is a change, and following it would
// look up another path than the bind's source.
//
// A path that is not absolute or holds a NUL byte names nothing the kernel
// could look up as given and is left out, as MountTables leaves it out in the
// box VM.
func lookUpNoFollow(p string) error {
	if !filepath.IsAbs(p) || strings.IndexByte(p, 0) >= 0 {
		return nil
	}
	fail := func(at string, err error) error {
		return fmt.Errorf("looking up %s on the host: %s: %w", p, at, err)
	}
	fd, err := openPathAt(unix.AT_FDCWD, "/", unix.O_DIRECTORY)
	if err != nil {
		return fail("/", err)
	}
	parts := strings.Split(strings.Trim(p, "/"), "/")
	cur := "/"
	for i, part := range parts {
		if part == "" {
			continue
		}
		above := i < len(parts)-1
		flags := 0
		if above {
			flags = unix.O_DIRECTORY
		}
		next, err := openPathAt(fd, part, flags)
		if above && (errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP)) {
			err = notADirectory(fd, part)
		}
		unix.Close(fd)
		cur = filepath.Join(cur, part)
		switch {
		case errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR):
			return nil
		case err != nil:
			return fail(cur, err)
		}
		fd = next
	}
	unix.Close(fd)
	return nil
}

// openPathAt opens name relative to dirfd with O_PATH and O_NOFOLLOW, plus
// flags, and opens it again when a signal interrupted the open (EINTR, which a
// FUSE or network filesystem can return).
func openPathAt(dirfd int, name string, flags int) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC|flags, 0)
		if err != unix.EINTR {
			return fd, err
		}
	}
}

// notADirectory says why name, in the directory dirfd, could not be opened as
// a directory to walk through: ENOTDIR for a file or anything else that is not
// a folder or a symlink (the path is gone below it), ENOENT for nothing there
// any more, and an error for a symlink, or for a folder, which means it
// changed between the two looks.
func notADirectory(dirfd int, name string) error {
	var st unix.Stat_t
	for {
		err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFLNK:
		return errors.New("it is a symlink")
	case unix.S_IFDIR:
		return errors.New("it changed while it was looked up")
	}
	return unix.ENOTDIR
}

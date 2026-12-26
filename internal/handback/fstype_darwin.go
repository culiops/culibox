package handback

import (
	"os"

	"golang.org/x/sys/unix"
)

// forcesExecType reports whether statfs's f_fstypename is a filesystem that can
// give every file the exec bit.
func forcesExecType(name string) bool {
	switch name {
	case "msdos", "exfat", "ntfs", "smbfs",
		"macfuse", "osxfuse": // ntfs-3g and friends
		return true
	}
	return false
}

// execForcingFS looks up the filesystem the opened folder is on; false when that
// cannot be told.
func execForcingFS(dir *os.File) bool {
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(dir.Fd()), &st); err != nil {
		return false
	}
	return forcesExecType(unix.ByteSliceToString(st.Fstypename[:]))
}

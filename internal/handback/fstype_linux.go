package handback

import (
	"os"

	"golang.org/x/sys/unix"
)

// forcesExecType reports whether statfs's type is a filesystem that can give
// every file the exec bit (linux/magic.h and the drivers' own numbers).
func forcesExecType(magic uint32) bool {
	switch magic {
	case 0x5346544e, // ntfs
		0x7366746e, // ntfs3
		0x2011bab0, // exfat
		0x4d44,     // msdos, vfat
		0x517b,     // smbfs
		0xff534d42, // cifs
		0xfe534d42, // smb2
		0x01021997, // 9p: a Windows drive under WSL
		0x65735546: // fuse: ntfs-3g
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
	// Statfs_t.Type is signed, and of another width on some machines.
	return forcesExecType(uint32(st.Type))
}

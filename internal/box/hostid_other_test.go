//go:build !linux

package box

import (
	"fmt"
	"os"
	"syscall"
)

// statID is p's device and inode (no birth time off Linux: the box layer reads
// none on the host there, and Same then compares device and inode only).
func statID(p string, follow bool) (FileID, error) {
	stat := os.Lstat
	if follow {
		stat = os.Stat
	}
	fi, err := stat(p)
	if err != nil {
		return FileID{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return FileID{}, fmt.Errorf("no identity for %s", p)
	}
	return FileID{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}, nil
}

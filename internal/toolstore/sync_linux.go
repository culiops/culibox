package toolstore

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// Linux writes a whole tree out with one syncfs, so no file is synced alone.
const syncEach = false

// syncTree writes out everything on the tree's file system, and reports a write
// that failed.
func syncTree(tree *os.Root) error {
	d, err := tree.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(unix.Syncfs(int(d.Fd())), d.Close())
}

func syncFile(f *os.File) error { return f.Sync() }

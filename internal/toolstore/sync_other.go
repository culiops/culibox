//go:build !linux

package toolstore

import (
	"os"

	"golang.org/x/sys/unix"
)

// There is no syncfs here, so each file and folder of a tree is synced.
const syncEach = true

// syncFile is a plain fsync. On a Mac os.File.Sync also empties the drive's
// cache, which for each of many thousands of files could take longer than an
// install may; syncTree does that once, after all of them.
func syncFile(f *os.File) error { return unix.Fsync(int(f.Fd())) }

// syncTree is the last step of a tree's sync: its own folder, with os.File.Sync.
func syncTree(tree *os.Root) error { return syncDir(tree, ".") }

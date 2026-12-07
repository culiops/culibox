package clone

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

// maxVerifyEntries and maxVerifyBytes bound copyHolds over all shares of one
// call: the folder entries it looks at and the file bytes it hashes. A share
// that cannot be checked whole within them is not named.
const (
	maxVerifyEntries = maxFilterPaths
	maxVerifyBytes   = 64 << 20
	readDirBatch     = 256
)

// verifyBudget is what is left of maxVerifyEntries and maxVerifyBytes.
type verifyBudget struct {
	entries int
	bytes   int64
}

// copyHolds is whether the copy holds everything share shows on the host: the
// share is a regular file, or a folder whose every regular file and symlink
// (at any depth) is a path HEAD tracks as the same kind, with the same content
// (its git blob id) and, for a file, the same execute bit; an empty subfolder
// is not in the copy either. A file the repo does not track (ignored, untracked), a
// tracked file with edits not committed, a share that is itself a symlink, any
// other kind of file, or anything that cannot be read or checked within b
// gives false: the line must never be a false "the copy already has it".
//
// It reads the host folder through os.Root, so no link leads out of the repo,
// and runs no git, so no filter or hook of the repo runs. The blob id is worked
// out from the bytes on the host; an end-of-line or other conversion git would
// apply makes it differ, and the share is then not named.
func (m *shareMatcher) copyHolds(ctx context.Context, root *os.Root, share string, b *verifyBudget) bool {
	name, ok := m.resolve(root, share)
	if !ok {
		return false
	}
	fi, err := root.Lstat(name)
	if err != nil {
		return false
	}
	switch {
	case fi.Mode().IsRegular():
		return m.sameFile(root, name, fi, b) && m.inCopy(name, b)
	case !fi.IsDir():
		return false
	}
	dirs := []string{name}
	for len(dirs) > 0 {
		dir := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		d, err := root.Open(dir)
		if err != nil {
			return false
		}
		ok := m.walkDir(ctx, root, d, dir, dir != name, &dirs, b)
		d.Close()
		if !ok {
			return false
		}
	}
	return true
}

// walkDir checks the entries of the open folder d (named dir in root) in
// batches, and adds its subfolders to dirs. A subfolder (sub) with no entry is
// not in the copy, which git makes only for the folders of tracked files.
func (m *shareMatcher) walkDir(ctx context.Context, root *os.Root, d *os.File, dir string, sub bool, dirs *[]string, b *verifyBudget) bool {
	seen := false
	for {
		names, err := d.Readdirnames(readDirBatch)
		seen = seen || len(names) > 0
		for _, n := range names {
			if ctx.Err() != nil {
				return false
			}
			if b.entries--; b.entries < 0 {
				return false
			}
			child := dir + "/" + n
			fi, err := root.Lstat(child)
			if err != nil {
				return false
			}
			switch mode := fi.Mode(); {
			case mode.IsDir():
				*dirs = append(*dirs, child)
			case mode.IsRegular():
				if !m.sameFile(root, child, fi, b) || !m.inCopy(child, b) {
					return false
				}
			case mode&fs.ModeSymlink != 0:
				if !m.sameLink(root, child) || !m.inCopy(child, b) {
					return false
				}
			default:
				return false
			}
		}
		if errors.Is(err, io.EOF) {
			return seen || !sub
		}
		if err != nil {
			return false
		}
	}
}

// inCopy is whether the copy, when it exists, holds HEAD's version of name
// (a file or symlink the host share shows and that matched HEAD there): the
// same kind, content and execute bit. With no copy yet, the copy will be HEAD.
// The copy is box-written: it is only read, through os.Root, as the host is.
func (m *shareMatcher) inCopy(name string, b *verifyBudget) bool {
	if m.copy == nil {
		return true
	}
	// os.Root follows a symlink that stays inside the copy; HEAD's folders are
	// real folders, so every folder on the way must be one.
	for i := 0; i < len(name); i++ {
		if name[i] != '/' {
			continue
		}
		if st, err := m.copy.Lstat(name[:i]); err != nil || !st.IsDir() || st.Mode()&fs.ModeSymlink != 0 {
			return false
		}
	}
	fi, err := m.copy.Lstat(name)
	if err != nil {
		return false
	}
	switch mode := fi.Mode(); {
	case mode.IsRegular():
		return m.sameFile(m.copy, name, fi, b)
	case mode&fs.ModeSymlink != 0:
		return m.sameLink(m.copy, name)
	}
	return false
}

// resolve gives the name of share in root as the host spells it. Without fold
// that is share. With fold, a component not found as written is looked up in
// its folder ignoring case (the copy's file system folds case); a component
// that matches no entry, or more than one, gives false.
func (m *shareMatcher) resolve(root *os.Root, share string) (string, bool) {
	if !m.fold {
		return share, true
	}
	cur := ""
	for _, c := range strings.Split(share, "/") {
		next := path.Join(cur, c)
		if _, err := root.Lstat(next); err == nil {
			cur = next
			continue
		}
		dir := cur
		if dir == "" {
			dir = "."
		}
		d, err := root.Open(dir)
		if err != nil {
			return "", false
		}
		names, err := d.Readdirnames(maxVerifyEntries + 1)
		d.Close()
		if (err != nil && !errors.Is(err, io.EOF)) || len(names) > maxVerifyEntries {
			return "", false
		}
		found := ""
		for _, n := range names {
			if m.norm(n) == m.norm(c) {
				if found != "" {
					return "", false
				}
				found = n
			}
		}
		if found == "" {
			return "", false
		}
		cur = path.Join(cur, found)
	}
	return cur, true
}

// head is HEAD's entry for the host name, if HEAD tracks it and only once.
func (m *shareMatcher) head(name string) (headEntry, bool) {
	e, ok := m.heads[m.norm(name)]
	return e, ok && !e.ambiguous
}

// sameFile is whether the regular file name (fi from Lstat) is HEAD's blob of a
// tracked regular file. The open does not block on a FIFO swapped in since the
// Lstat, and the file must still be regular and of the same size.
func (m *shareMatcher) sameFile(root *os.Root, name string, fi fs.FileInfo, b *verifyBudget) bool {
	e, ok := m.head(name)
	if !ok || (e.mode != "100644" && e.mode != "100755") {
		return false
	}
	// git's own rule for the mode: the owner's execute bit. A chmod not
	// committed is an edit the copy lacks.
	if (fi.Mode()&0o100 != 0) != (e.mode == "100755") {
		return false
	}
	size := fi.Size()
	if size > b.bytes {
		return false
	}
	b.bytes -= size
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() != size {
		return false
	}
	h := blobHash(e.oid)
	if h == nil {
		return false
	}
	fmt.Fprintf(h, "blob %d\x00", size)
	n, err := io.Copy(h, io.LimitReader(f, size+1))
	return err == nil && n == size && hex.EncodeToString(h.Sum(nil)) == e.oid
}

// sameLink is whether the symlink name is HEAD's blob of a tracked symlink
// (a symlink's blob is its target).
func (m *shareMatcher) sameLink(root *os.Root, name string) bool {
	e, ok := m.head(name)
	if !ok || e.mode != "120000" {
		return false
	}
	target, err := root.Readlink(name)
	if err != nil {
		return false
	}
	h := blobHash(e.oid)
	if h == nil {
		return false
	}
	fmt.Fprintf(h, "blob %d\x00%s", len(target), target)
	return hex.EncodeToString(h.Sum(nil)) == e.oid
}

// blobHash is the hash of the repo's object format, told by the length of a
// hex object id; nil for any other.
func blobHash(oid string) hash.Hash {
	switch len(oid) {
	case 2 * sha1.Size:
		return sha1.New()
	case 2 * sha256.Size:
		return sha256.New()
	}
	return nil
}

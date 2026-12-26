package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// walkStop ends the bundle's walk, which goes on past any other error of one file.
type walkStop struct{ error }

func (e walkStop) Unwrap() error { return e.error }

// errBundleFull: a cap was reached, and nothing more is read or copied.
var errBundleFull = errors.New("bundle: the size cap is reached")

// bundleCopy copies the files the walk visits into the bundle being made, up to
// maxBundleFiles files and max bytes.
type bundleCopy struct {
	to    string            // the folder of the bundle
	max   int64             // bytes, all files together
	sums  map[string]string // slash path in the bundle -> SHA-256
	files int
	bytes int64 // read so far: the size a file says it has can be wrong (/proc says 0)
}

// add copies f to rel in the bundle. entry is the allowlisted entry it is of. A
// file that does not come along whole is not in the bundle at all, and a drop or
// the LinkError says why. At a cap it returns errBundleFull, as a walkStop.
func (c *bundleCopy) add(entry, rel string, f HostFile, drop func(Drop)) error {
	c.files++
	if c.files > maxBundleFiles {
		drop(Drop{Kind: "symlink", Name: filepath.ToSlash(entry), Reason: ReasonOverCaps})
		return walkStop{errBundleFull}
	}
	if f.Info.Size() > c.max-c.bytes {
		drop(Drop{Kind: "symlink", Name: filepath.ToSlash(rel), Reason: ReasonOverCap})
		return walkStop{errBundleFull}
	}
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	to, left := filepath.Join(c.to, rel), c.max-c.bytes
	sum, n, err := copyFile(io.LimitReader(in, left+1), to)
	c.bytes += n
	if err == nil && n <= left {
		c.sums[filepath.ToSlash(rel)] = sum
		return nil
	}
	if err := os.Remove(to); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return walkStop{fmt.Errorf("bundle: removing a part of a file: %w", err)} // never published
	}
	if n > left {
		drop(Drop{Kind: "symlink", Name: filepath.ToSlash(rel), Reason: ReasonOverCap})
		return walkStop{errBundleFull}
	}
	return &LinkError{Rel: f.Rel, Reason: ReasonNotCopied, Err: ErrLinkRefused}
}

// copyFile copies with a fixed 0600/0700 mode: source modes are irrelevant in
// the box and a restrictive host mode would make the file unreadable there. It
// returns the SHA-256 and how many bytes it read. After an error, or when the
// caller finds n too large, what it wrote is the caller's to remove.
func copyFile(in io.Reader, to string) (sum string, n int64, err error) {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return "", 0, err
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	n, err = io.Copy(io.MultiWriter(out, h), in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

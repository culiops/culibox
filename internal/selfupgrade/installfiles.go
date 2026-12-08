package selfupgrade

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// staleWorkAge is how old a work directory left by an interrupted install must be
// before the next install removes it.
const staleWorkAge = 24 * time.Hour

// cleanStale removes work directories (".<base>-upgrade-*") an interrupted install
// left beside the binary. Only real directories older than staleWorkAge qualify: a
// symlink, a file, the writability probe's files and a fresh directory (which may
// belong to an install running now) are left alone.
func (in *Installer) cleanStale(dir, base string) {
	prefix := "." + base + "-upgrade-"
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || strings.HasPrefix(name, ".culibox-upgrade-probe-") {
			continue
		}
		path := filepath.Join(dir, name)
		fi, err := os.Lstat(path)
		if err != nil || !fi.IsDir() || time.Since(fi.ModTime()) < staleWorkAge {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			in.logf("could not remove the old work directory %s: %v", path, underlying(err))
			continue
		}
		in.logf("removed the old work directory %s", path)
	}
}

// openRegular opens path for reading, through a symlink if it is one, and only if
// it is a regular file. O_NONBLOCK keeps an open of a FIFO from waiting for a writer.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, errNotRegular
	}
	return f, nil
}

var errNotRegular = errors.New("not a regular file")

// copyFile copies src to dst (created exclusively), mode 0755, fsynced. src is read
// through a symlink if it is one.
func copyFile(src, dst string) error {
	in, err := openRegular(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(0o755)
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

// sameContent reports whether both files hold the same bytes. An error means a file
// could not be opened as a regular file.
func sameContent(a, b string) (bool, error) {
	fa, err := openRegular(a)
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := openRegular(b)
	if err != nil {
		return false, err
	}
	defer fb.Close()
	ia, errA := fa.Stat()
	ib, errB := fb.Stat()
	if errA != nil || errB != nil || ia.Size() != ib.Size() {
		return false, nil
	}
	bufA, bufB := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		na, ea := io.ReadFull(fa, bufA)
		nb, eb := io.ReadFull(fb, bufB)
		if na != nb || !bytes.Equal(bufA[:na], bufB[:nb]) {
			return false, nil
		}
		if ea != nil || eb != nil {
			return ea == eb || (isEOF(ea) && isEOF(eb)), nil
		}
	}
}

func isEOF(err error) bool {
	return err == io.EOF || err == io.ErrUnexpectedEOF
}

// installAbduco puts the new abduco next to the binary, as setup.sh's install_abduco
// does. It never fails the upgrade: every problem is a note. The bundled abduco goes
// only to dest; one on PATH or from a package manager is never touched.
//
// When dest is a symlink, its target is read (for the comparison and for
// abduco.prev) but never written: the rename replaces the link itself.
func (in *Installer) installAbduco(newPath, dest, work string) []string {
	fi, err := os.Lstat(dest)
	exists := err == nil
	switch {
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return []string{fmt.Sprintf("%s could not be checked, so the bundled abduco was not installed: %v", dest, underlying(err))}
	case exists && fi.IsDir():
		return []string{fmt.Sprintf("%s is a directory, so the bundled abduco was not installed", dest)}
	case exists && fi.Mode()&os.ModeSymlink == 0 && !fi.Mode().IsRegular():
		return []string{dest + " is not a regular file, so the bundled abduco was not installed"}
	}
	isLink := exists && fi.Mode()&os.ModeSymlink != 0

	var notes []string
	if exists {
		same, err := sameContent(newPath, dest)
		switch {
		case err == nil && same && isLink:
			return []string{dest + " is a link to this abduco already"}
		case err == nil && same:
			return []string{dest + " is already this abduco"}
		case err == nil:
			tmp := filepath.Join(work, "abduco.prev.tmp")
			if err := copyFile(dest, tmp); err != nil {
				return []string{fmt.Sprintf("could not keep %s.prev, so the bundled abduco was not installed: %v", dest, underlying(err))}
			}
			if err := os.Rename(tmp, dest+".prev"); err != nil {
				return []string{fmt.Sprintf("could not keep %s.prev, so the bundled abduco was not installed: %v", dest, underlying(err))}
			}
			if isLink {
				notes = append(notes, "kept the bytes of the file "+dest+" points at as "+dest+".prev")
			} else {
				notes = append(notes, "kept the previous abduco as "+dest+".prev")
			}
		case isLink && errors.Is(err, os.ErrNotExist):
			notes = append(notes, dest+" is a link to nothing, so no .prev was kept")
		case errors.Is(err, errNotRegular):
			return []string{dest + " does not lead to a regular file, so the bundled abduco was not installed"}
		default:
			return []string{fmt.Sprintf("could not read %s, so the bundled abduco was not installed: %v", dest, underlying(err))}
		}
	}
	if err := os.Rename(newPath, dest); err != nil {
		return append(notes, fmt.Sprintf("the bundled abduco could not be installed at %s: %v", dest, underlying(err)))
	}
	if isLink {
		notes = append(notes, dest+" was a link; the bundled abduco replaced the link and the file it pointed at is untouched")
	}
	return notes
}

// syncDir flushes a directory entry change; best effort.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

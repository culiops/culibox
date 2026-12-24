package unattended

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

const (
	keysFolder = "unattended"
	keyFile    = "ca.pem"
	stateFile  = "state.json"
	// usedFile lies beside keysFolder. The first Set up writes it, and nothing
	// removes it: it says that there was one when that folder is lost.
	usedFile = "unattended-used"
	nameFile = "connection" // the connection's name, kept beside the state for when that is lost
)

// folders reaches <dataDir>/unattended/<id>, where a setup keeps its state and,
// except on macOS, its key: a folder only this user can enter, with files only
// this user can read. A place that is not so is refused, not repaired: somebody
// else may have read or put what is in it.
type folders struct {
	dataDir string
	uid     int
}

func foldersOf(dataDir string) folders { return folders{dataDir: dataDir, uid: os.Getuid()} }

// check refuses what another user owns or can reach.
func (k folders) check(name string, fi fs.FileInfo) error {
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != k.uid {
		return fmt.Errorf("%s belongs to another user", name)
	}
	if p := fi.Mode().Perm(); p&0o077 != 0 {
		want := 0o600
		if fi.IsDir() {
			want = 0o700
		}
		return fmt.Errorf("%s has mode %04o, which lets other users in: see who could change it, then set it to %04o", name, p, want)
	}
	return nil
}

// folder opens a folder inside parent, never through a symlink.
func (k folders) folder(parent *os.Root, name string, create bool) (*os.Root, error) {
	if create {
		if err := parent.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	fi, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a folder (a link is refused)", name)
	}
	if err := k.check(name, fi); err != nil {
		return nil, err
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if now, err := dir.Stat("."); err != nil || !os.SameFile(fi, now) {
		dir.Close()
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	return dir, nil
}

// all opens the folder that holds every setup.
func (k folders) all() (*os.Root, error) {
	data, err := os.OpenRoot(k.dataDir)
	if err != nil {
		return nil, err
	}
	defer data.Close()
	return k.folder(data, keysFolder, false)
}

// open returns the folder of one setup. A missing one is fs.ErrNotExist.
func (k folders) open(id string, create bool) (*os.Root, error) {
	data, err := os.OpenRoot(k.dataDir)
	if err != nil {
		return nil, err
	}
	defer data.Close()
	all, err := k.folder(data, keysFolder, create)
	if err != nil {
		return nil, err
	}
	defer all.Close()
	dir, err := k.folder(all, id, create)
	if err == nil && create {
		if err := errors.Join(syncFolder(all), syncFolder(data)); err != nil {
			dir.Close()
			return nil, err
		}
	}
	return dir, err
}

// markUsed leaves usedFile.
func (k folders) markUsed() error {
	data, err := os.OpenRoot(k.dataDir)
	if err != nil {
		return err
	}
	defer data.Close()
	f, err := data.OpenFile(usedFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(f.Close(), syncFolder(data))
}

// used reports whether anything in the data folder says that there ever was a
// setup. What cannot be looked at counts as a yes.
func (k folders) used() bool {
	for _, name := range []string{keysFolder, usedFile} {
		if _, err := os.Lstat(filepath.Join(k.dataDir, name)); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}

// read returns a file of a setup, at most limit bytes of it.
func (k folders) read(dir *os.Root, name string, limit int64) ([]byte, error) {
	was, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !was.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file (a link is refused)", name)
	}
	// A pipe or a link put there after the Lstat must not block or be followed.
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(was, fi) {
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	if err := k.check(name, fi); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

func syncFolder(dir *os.Root) error {
	d, err := dir.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

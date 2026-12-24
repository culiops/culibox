//go:build !darwin

package unattended

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

const (
	keysFolder = "unattended"
	keyFile    = "ca.pem"
	keyFileNew = "ca.pem.new" // while it is being written
	maxKeyFile = 16 << 10
)

// NewKeys keeps the keys in <dataDir>/unattended/<id>/ca.pem.
func NewKeys(dataDir string) Keys { return fileKeys{dataDir: dataDir, uid: os.Getuid()} }

// fileKeys keeps each key in a file only this user can read, in a folder only
// this user can enter. A place that is not so is refused, not repaired: somebody
// else may have read or put what is in it.
type fileKeys struct {
	dataDir string
	uid     int
}

// check refuses what another user owns or can reach.
func (k fileKeys) check(name string, fi fs.FileInfo) error {
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != k.uid {
		return fmt.Errorf("%s belongs to another user", name)
	}
	if p := fi.Mode().Perm(); p&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o, which lets other users in", name, p)
	}
	return nil
}

// folder opens a folder inside parent, never through a symlink.
func (k fileKeys) folder(parent *os.Root, name string, create bool) (*os.Root, error) {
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

// open returns the folder of one key. A missing one is fs.ErrNotExist.
func (k fileKeys) open(id string, create bool) (*os.Root, error) {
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

func (k fileKeys) Save(id string, ca *CA) error {
	if err := checkID(id); err != nil {
		return err
	}
	text, err := ca.marshal()
	if err != nil {
		return err
	}
	dir, err := k.open(id, true)
	if err != nil {
		return fmt.Errorf("keep the key: %w", err)
	}
	defer dir.Close()
	if _, err := dir.Lstat(keyFile); err == nil {
		return errKeyExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("keep the key: %w", err)
	}
	if err := writeKey(dir, text); err != nil {
		dir.Remove(keyFileNew)
		return fmt.Errorf("keep the key: %w", err)
	}
	return nil
}

// writeKey writes the whole file under another name first, so that ca.pem is
// either complete or not there.
func writeKey(dir *os.Root, text []byte) error {
	if err := dir.Remove(keyFileNew); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := dir.OpenFile(keyFileNew, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(text)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := dir.Rename(keyFileNew, keyFile); err != nil {
		return err
	}
	return syncFolder(dir)
}

func syncFolder(dir *os.Root) error {
	d, err := dir.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func (k fileKeys) Load(id string) (*CA, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	dir, err := k.open(id, false)
	if err == nil {
		defer dir.Close()
		var text []byte
		if text, err = k.read(dir); err == nil {
			return parseCAPEM(text)
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoKey
	}
	return nil, fmt.Errorf("the key is not used: %w", err)
}

func (k fileKeys) read(dir *os.Root) ([]byte, error) {
	was, err := dir.Lstat(keyFile)
	if err != nil {
		return nil, err
	}
	if !was.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file (a link is refused)", keyFile)
	}
	// A pipe or a link put there after the Lstat must not block or be followed.
	f, err := dir.OpenFile(keyFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(was, fi) {
		return nil, fmt.Errorf("%s changed while it was opened", keyFile)
	}
	if err := k.check(keyFile, fi); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, maxKeyFile))
}

// Delete does not ask whether the place is safe to read from: getting rid of a
// key must work there most of all. It only refuses to follow a link.
func (k fileKeys) Delete(id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	data, err := os.OpenRoot(k.dataDir)
	if err != nil {
		return fmt.Errorf("delete the key: %w", err)
	}
	defer data.Close()
	fi, err := data.Lstat(keysFolder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete the key: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("delete the key: %s is not a folder (a link is refused)", keysFolder)
	}
	all, err := data.OpenRoot(keysFolder)
	if err != nil {
		return fmt.Errorf("delete the key: %w", err)
	}
	defer all.Close()
	if now, err := all.Stat("."); err != nil || !os.SameFile(fi, now) {
		return fmt.Errorf("delete the key: %s changed while it was opened", keysFolder)
	}
	if err := errors.Join(all.RemoveAll(id), syncFolder(all)); err != nil {
		return fmt.Errorf("delete the key: %w", err)
	}
	return nil
}

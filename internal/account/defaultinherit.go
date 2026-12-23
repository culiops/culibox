package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"syscall"
)

// DefaultAccountFile holds the default account's "inherit personal config"
// tick: {"inherit_personal": bool}, 0600, in the data dir. The default account
// has no row in accounts.json (a "default" row fails Validate, and every
// build, older ones too, would then refuse to open that file), so its tick
// lives here. No file means ON: what every install did before the tick existed
// (Library slice 2). culibox init writes OFF on a fresh install.
const DefaultAccountFile = "default-account.json"

// maxDefaultAccountFile bounds the tick file read: the document is one member.
const maxDefaultAccountFile = 64 << 10

type defaultAccountDoc struct {
	InheritPersonal *bool `json:"inherit_personal"`
}

// readDefaultInherit is the tick as root holds it: ON when the file is absent;
// OFF, with a log line, when it cannot be read as the tick (the user's own
// config then never reaches a box by accident, and ticking it again rewrites
// the file). Only a regular file of at most maxDefaultAccountFile bytes is
// read, opened without blocking and without following a link, and it must be
// the file the Lstat saw: a named pipe there never holds up serve start.
func readDefaultInherit(root *os.Root) bool {
	b, err := readSmallFile(root, DefaultAccountFile)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	var doc defaultAccountDoc
	if err == nil {
		err = json.Unmarshal(b, &doc)
		if err == nil && doc.InheritPersonal == nil {
			err = errors.New("no inherit_personal member")
		}
	}
	if err != nil {
		log.Printf("account: %s cannot be read (%v); the default account's personal config stays out of boxes until its tick is set again", DefaultAccountFile, err)
		return false
	}
	return *doc.InheritPersonal
}

// readSmallFile reads one of the data dir's one-document files (the tick,
// PersonalFile) under the rules readDefaultInherit states.
func readSmallFile(root *os.Root, name string) ([]byte, error) {
	fi, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if fi.Size() > maxDefaultAccountFile {
		return nil, fmt.Errorf("larger than %d bytes", maxDefaultAccountFile)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("removed while it was read")
		}
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || !os.SameFile(st, fi) {
		return nil, errors.New("changed while it was read")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxDefaultAccountFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxDefaultAccountFile {
		return nil, fmt.Errorf("larger than %d bytes", maxDefaultAccountFile)
	}
	return b, nil
}

func defaultAccountJSON(on bool) ([]byte, error) {
	return json.MarshalIndent(defaultAccountDoc{InheritPersonal: &on}, "", "  ")
}

// SetDefaultInherit sets the default account's tick and writes it to
// DefaultAccountFile (atomically, 0600, through the data dir's root). Nothing
// is provisioned: the default account's config dir is the user's own.
func (s *Store) SetDefaultInherit(on bool) (Resolved, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeDefaultInheritLocked(on); err != nil {
		return Resolved{}, err
	}
	return s.defaultLocked(), nil
}

func (s *Store) writeDefaultInheritLocked(on bool) error {
	b, err := defaultAccountJSON(on)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(s.root, DefaultAccountFile, b, 0o600); err != nil {
		return fmt.Errorf("account: writing %s: %w", DefaultAccountFile, err)
	}
	s.defaultInherit = on
	return nil
}

// WriteDefaultInherit writes the default account's tick into dataDir only when
// no tick is stored yet (O_EXCL through an os.Root), so a choice already made
// is never overwritten: culibox init sets OFF on a fresh install with it.
// wrote is false when the file was already there.
func WriteDefaultInherit(dataDir string, on bool) (wrote bool, err error) {
	b, err := defaultAccountJSON(on)
	if err != nil {
		return false, err
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	f, err := root.OpenFile(DefaultAccountFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		_ = root.Remove(DefaultAccountFile)
		return false, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = root.Remove(DefaultAccountFile)
		return false, err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(DefaultAccountFile)
		return false, err
	}
	return true, nil
}

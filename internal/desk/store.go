package desk

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/culiops/culibox/internal/datacompat"
)

// FileName is Desk's record, under the data dir. Only CuliBox writes it.
const FileName = "desk.json"

const fileVersion = 1

// File is desk.json. Path and ID are empty until Desk is created; an empty
// Path means the derived default. OneClickProfile and ProfileName are for the
// profile and the one-click setting, which later code owns.
type File struct {
	Version         int    `json:"version"`
	Path            string `json:"path"`
	ID              string `json:"id"`
	ProfileName     string `json:"profile_name"`
	OneClickProfile string `json:"one_click_profile"`
}

// Load reads desk.json. A missing file (or data dir) is (File{}, false, nil).
// A file from a newer CuliBox is an error that is datacompat.ErrNewer; a bad
// file is an error too (and exists is true): it is never rewritten silently.
func Load(dataDir string) (File, bool, error) {
	path := filepath.Join(dataDir, FileName)
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return File{}, false, nil
		}
		return File{}, false, err
	}
	defer root.Close()
	fh, err := root.Open(FileName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return File{}, false, nil
		}
		return File{}, true, err
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, 1<<20))
	if err != nil {
		return File{}, true, err
	}
	damaged := func(why string) error {
		return fmt.Errorf("%s is damaged (%s). Fix or remove it and CuliBox will start Desk's record again.", path, why)
	}
	// Probe the version first: a newer CuliBox may have changed other fields'
	// types, and that must read as "newer", not damaged.
	var probe struct{ Version int }
	if json.Unmarshal(b, &probe) == nil && probe.Version > fileVersion {
		return File{}, true, datacompat.Newer(path, fmt.Sprintf("version %d, this build understands %d", probe.Version, fileVersion))
	}
	var f File
	if err := json.Unmarshal(b, &f); err != nil {
		return File{}, true, damaged(err.Error())
	}
	if f.Version != fileVersion {
		return File{}, true, damaged(fmt.Sprintf("unknown version %d", f.Version))
	}
	if f.Path != "" && !filepath.IsAbs(f.Path) {
		return File{}, true, damaged(fmt.Sprintf("path %q is not absolute", f.Path))
	}
	return f, true, nil
}

// Save writes desk.json atomically, 0600, always at the current version. It
// goes through os.Root with an O_EXCL temp file so a link planted in the data
// dir is never followed (same pattern as wsroots.Save).
func Save(dataDir string, f File) error {
	f.Version = fileVersion
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return err
	}
	defer root.Close()
	// A random suffix, not the pid: two Desks in one process may save at once.
	var salt [4]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d.%s", FileName, os.Getpid(), hex.EncodeToString(salt[:]))
	fh, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := fh.Write(b); err != nil {
		fh.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := fh.Sync(); err != nil {
		fh.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := fh.Close(); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, FileName); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

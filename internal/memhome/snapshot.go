package memhome

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/culiops/culibox/internal/boxread"
)

// Snapshot caps (spec values).
const (
	SnapshotMaxFiles = 2000
	SnapshotMaxFile  = 256 << 10
	SnapshotMaxTotal = 16 << 20
)

// SnapshotResult says what SyncSnapshot kept and what a cap left out.
type SnapshotResult struct {
	Files int
	Left  []string // names left out by a cap, sorted
}

type snapCand struct {
	name string
	size int64
}

func snapName(n string) bool {
	return strings.HasSuffix(n, ".md") && !strings.HasPrefix(n, ".") && !strings.ContainsAny(n, "/\x00")
}

// SyncSnapshot makes dst hold exactly the top-level regular *.md files of the
// host memory dir src, within the caps. src is read without following any link
// and dst entries that are not kept are removed. A changed file is replaced by
// rename; an unchanged one is not touched.
func SyncSnapshot(src string, dst *os.Root) (SnapshotResult, error) {
	var res SnapshotResult
	sroot, err := os.OpenRoot(src)
	if err != nil {
		return res, err
	}
	defer sroot.Close()
	ents, _, ok := boxread.ReadDirIn(sroot, ".", SnapshotMaxFiles*4)
	if !ok {
		return res, errors.New("memhome: cannot list " + src)
	}
	var cands []snapCand
	for _, e := range ents {
		if e.Mode != 0 || !snapName(e.Name) {
			continue
		}
		if e.Size > SnapshotMaxFile {
			res.Left = append(res.Left, e.Name)
			continue
		}
		cands = append(cands, snapCand{e.Name, e.Size})
	}
	sort.Slice(cands, func(i, j int) bool {
		if (cands[i].name == "MEMORY.md") != (cands[j].name == "MEMORY.md") {
			return cands[i].name == "MEMORY.md"
		}
		if cands[i].size != cands[j].size {
			return cands[i].size < cands[j].size
		}
		return cands[i].name < cands[j].name
	})
	// MEMORY.md is always taken (it is <= SnapshotMaxFile); the rest smallest first.
	type kept struct {
		name string
		data []byte
	}
	var keep []kept
	var total int64
	for _, c := range cands {
		if len(keep) >= SnapshotMaxFiles || (c.name != "MEMORY.md" && total+c.size > SnapshotMaxTotal) {
			res.Left = append(res.Left, c.name)
			continue
		}
		f, _, ok := boxread.OpenIn(sroot, c.name)
		if !ok {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f, SnapshotMaxFile+1))
		f.Close()
		if err != nil || len(b) > SnapshotMaxFile {
			res.Left = append(res.Left, c.name)
			continue
		}
		total += int64(len(b))
		keep = append(keep, kept{c.name, b})
	}
	sort.Strings(res.Left)
	want := map[string]bool{}
	for _, k := range keep {
		want[k.name] = true
	}
	// Remove what is not kept (gone files, stale temp files, anything foreign).
	cur, _, ok := boxread.ReadDirIn(dst, ".", 1<<20)
	if !ok {
		return res, errors.New("memhome: cannot list snapshot dir")
	}
	for _, e := range cur {
		if !want[e.Name] {
			if err := dst.RemoveAll(e.Name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return res, err
			}
		}
	}
	for _, k := range keep {
		if f, _, ok := boxread.OpenIn(dst, k.name); ok {
			old, err := io.ReadAll(io.LimitReader(f, SnapshotMaxFile+1))
			f.Close()
			if err == nil && bytes.Equal(old, k.data) {
				res.Files++
				continue
			}
		}
		if err := writeReplace(dst, k.name, k.data); err != nil {
			return res, err
		}
		res.Files++
	}
	return res, nil
}

// writeReplace writes data to name through a temp file and rename, mode 0600.
func writeReplace(root *os.Root, name string, data []byte) error {
	dir, base := path.Split(name)
	tmp := dir + ".culibox-" + base + ".tmp"
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(0o600)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

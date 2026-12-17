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
	"time"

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

// snapListMax bounds how many src entries are listed; SnapshotOverflow is put
// in Left when the directory held more.
const SnapshotOverflow = "(more entries than the listing limit)"

// snapListMax is a var so a test can use a tiny limit.
var snapListMax = SnapshotMaxFiles * 4

// staleTemp is how old a temp file must be before a sync removes it: a
// younger one may belong to a concurrent sync of the same dst.
const staleTemp = 10 * time.Minute

func isTempName(n string) bool {
	return strings.HasPrefix(n, ".tmp-") || (strings.HasPrefix(n, ".culibox-") && strings.HasSuffix(n, ".tmp"))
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
	ents, more, ok := boxread.ReadDirIn(sroot, ".", snapListMax)
	if !ok {
		return res, errors.New("memhome: cannot list " + src)
	}
	if more {
		// The listing is partial: MEMORY.md must still be considered.
		res.Left = append(res.Left, SnapshotOverflow)
		listed := false
		for _, e := range ents {
			if e.Name == "MEMORY.md" {
				listed = true
			}
		}
		if fi, err := sroot.Lstat("MEMORY.md"); !listed && err == nil && fi.Mode().IsRegular() {
			ents = append(ents, boxread.Entry{Name: "MEMORY.md", Size: fi.Size()})
		}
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
	// Remove what is not kept: gone files, stale (> 10 min) temp leftovers, anything foreign (dst only).
	cur, _, ok := boxread.ReadDirIn(dst, ".", 1<<20)
	if !ok {
		return res, errors.New("memhome: cannot list snapshot dir")
	}
	for _, e := range cur {
		if isTempName(e.Name) && time.Since(e.ModTime) < staleTemp {
			continue // maybe a concurrent sync's live temp
		}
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

// hookBeforeRename lets a test interleave a second writer.
var hookBeforeRename func()

// writeReplace writes data to name through a private random temp file in the
// same directory and a rename, mode 0600. It never touches another writer's temp.
func writeReplace(root *os.Root, name string, data []byte) error {
	dir, _ := path.Split(name)
	tmp, err := writeTemp(root, dir, data)
	if err != nil {
		return err
	}
	if hookBeforeRename != nil {
		hookBeforeRename()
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

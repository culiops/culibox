package account

import (
	"archive/tar"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/boxread"
	"github.com/culiops/culibox/internal/memhome"
)

// The Claude side of the split-memory merge: a project's memory folder holds
// notes (*.md) and their index, MEMORY.md.

const (
	indexName = "MEMORY.md"
	// Backup caps: a memory folder past them is left split, with the reason.
	tarMaxFiles = 5000
	tarMaxBytes = 64 << 20
	tarMaxDepth = 32
	// mergeIndexMax caps an index read for the merge.
	mergeIndexMax = 1 << 20
	// projectsMax caps the project folders looked at per account.
	projectsMax = 10000
)

// memRel is projects/<slug>/memory, slash-separated, as boxread wants it.
func memRel(slug string) string { return path.Join(projectsDir, slug, memoryDir) }

// isSplit reports whether the account's projects/<slug>/memory is a plain
// folder with at least one entry. Nothing on the way is followed.
func isSplit(cr *os.Root, slug string) bool {
	for _, rel := range []string{projectsDir, path.Join(projectsDir, slug), memRel(slug)} {
		if ok, _, err := realDirOrAbsent(cr, rel); err != nil || !ok {
			return false
		}
	}
	ents, _, ok := boxread.ReadDirIn(cr, memRel(slug), 1)
	return ok && len(ents) > 0
}

// splitSlugs lists the account's split projects, sorted.
func splitSlugs(cr *os.Root) []string {
	if ok, _, err := realDirOrAbsent(cr, projectsDir); err != nil || !ok {
		return nil
	}
	ents, more, ok := boxread.ReadDirIn(cr, projectsDir, projectsMax)
	if !ok {
		return nil
	}
	if more {
		log.Printf("memory merge: more than %d project folders; only the first are looked at", projectsMax)
	}
	var out []string
	for _, e := range ents {
		if e.Mode == fs.ModeDir && isSplit(cr, e.Name) {
			out = append(out, e.Name)
		}
	}
	sort.Strings(out)
	return out
}

// mergeProjectLocked merges the account's split projects/<slug>/memory into
// the default's (spec E): tar it into the backup folder, copy each note under
// a name that never replaces one (<stem>.<account>.md when the name holds other
// content), append the index lines the default lacks, move the folder into the
// backup folder and link it. Any failure before the move leaves the account's
// folder where it is; a later run repeats the steps, which copy nothing twice.
func (s *Store) mergeProjectLocked(cr *os.Root, acct, slug string, now time.Time) MergeOutcome {
	out := MergeOutcome{Account: acct, Slug: slug}
	fail := func(format string, a ...any) MergeOutcome {
		out.Reason = fmt.Sprintf(format, a...)
		return out
	}
	mem := memRel(slug)
	before, err := cr.Lstat(mem)
	if err != nil || !before.IsDir() {
		return fail("the memory folder could not be read: %v", err)
	}
	if err := s.ensureDefaultMemory(slug); err != nil {
		return fail("the default memory folder could not be made: %v", err)
	}
	// The default dir is the user's own: a link in it is followed (R16).
	real, err := filepath.EvalSymlinks(s.defaultMemory(slug))
	if err != nil {
		return fail("the default memory folder could not be found: %v", err)
	}
	dr, err := os.OpenRoot(real)
	if err != nil {
		return fail("the default memory folder could not be opened: %v", err)
	}
	defer dr.Close()

	bdir := filepath.Join("backups", mergeBackupPrefix+now.UTC().Format("2006-01-02"))
	if err := s.root.MkdirAll(bdir, 0o700); err != nil {
		return fail("the backup folder could not be made: %v", err)
	}
	if ok, _, err := realDirOrAbsent(s.root, bdir); err != nil || !ok {
		return fail("the backup folder %s is not a plain folder", filepath.Join(s.dataDir, bdir))
	}
	if err := s.root.Chmod(bdir, 0o700); err != nil {
		return fail("the backup folder could not be narrowed: %v", err)
	}
	base, err := freeBackupName(s.root, bdir, acct+"-"+slug)
	if err != nil {
		return fail("%v", err)
	}
	if err := writeMemoryTar(cr, mem, s.root, filepath.Join(bdir, base+".tar")); err != nil {
		return fail("the backup could not be written: %v", err)
	}

	written, lines, left, newNotes, err := copyNotes(cr, dr, mem, acct)
	if err != nil {
		return fail("%v", err)
	}
	if err := appendMissingLines(cr, dr, mem, written, lines); err != nil {
		return fail("the index could not be updated: %v", err)
	}
	if len(left) > 0 {
		log.Printf("memory merge: account %q project %s: %d entries are not notes CuliBox copies and stay in the backup only: %s",
			acct, slug, len(left), quoteNames(left, 5))
	}

	// The folder the data root renames must be the very one read above.
	from := filepath.Join(accountsDir, acct, "claude", projectsDir, slug, memoryDir)
	now2, err := s.root.Lstat(from)
	if err != nil || !now2.IsDir() || !os.SameFile(before, now2) {
		return fail("the memory folder changed during the merge")
	}
	if err := s.root.Rename(from, filepath.Join(bdir, base)); err != nil {
		return fail("the memory folder could not be moved into the backup: %v", err)
	}
	if err := s.linkMemory(cr, slug); err != nil {
		return fail("moved into the backup, but the link could not be made: %v", err)
	}
	if t, err := cr.Readlink(mem); err != nil || t != s.defaultMemory(slug) {
		return fail("moved into the backup, but the link could not be made")
	}
	out.Merged, out.Notes, out.Backup = true, newNotes, filepath.Join(s.dataDir, bdir)
	return out
}

// freeBackupName is base, or base-2, base-3, ... : the first for which neither
// <name>.tar nor <name> exists in bdir.
func freeBackupName(root *os.Root, bdir, base string) (string, error) {
	for i := 1; i <= 1000; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		_, e1 := root.Lstat(filepath.Join(bdir, name+".tar"))
		_, e2 := root.Lstat(filepath.Join(bdir, name))
		if errors.Is(e1, fs.ErrNotExist) && errors.Is(e2, fs.ErrNotExist) {
			return name, nil
		}
	}
	return "", fmt.Errorf("no free backup name for %s in %s", base, bdir)
}

// tarBudget bounds one backup.
type tarBudget struct{ files, bytes int }

// writeMemoryTar writes every regular file under cr/mem into dst/rel (0600),
// read with no link followed; links, devices and FIFOs are left out. It is
// written to a temp file and renamed into place.
func writeMemoryTar(cr *os.Root, mem string, dst *os.Root, rel string) (err error) {
	var r [6]byte
	if _, err := rand.Read(r[:]); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(rel), ".tmp-"+hex.EncodeToString(r[:]))
	f, err := dst.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if f != nil {
			f.Close()
		}
		if err != nil {
			_ = dst.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	tw := tar.NewWriter(f)
	if err := tarDir(cr, mem, "", tw, &tarBudget{}, 0); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	cerr := f.Close()
	f = nil
	if cerr != nil {
		return cerr
	}
	return dst.Rename(tmp, rel)
}

func tarDir(cr *os.Root, mem, sub string, tw *tar.Writer, b *tarBudget, depth int) error {
	if depth > tarMaxDepth {
		return fmt.Errorf("the memory folder is nested deeper than %d folders", tarMaxDepth)
	}
	dir := mem
	if sub != "" {
		dir = path.Join(mem, sub)
	}
	ents, more, ok := boxread.ReadDirIn(cr, dir, tarMaxFiles+1)
	if !ok {
		return fmt.Errorf("%s could not be read", dir)
	}
	if more {
		return fmt.Errorf("the memory folder holds more than %d entries", tarMaxFiles)
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name < ents[j].Name })
	for _, e := range ents {
		name := e.Name
		if sub != "" {
			name = path.Join(sub, e.Name)
		}
		switch e.Mode {
		case fs.ModeDir:
			if err := tarDir(cr, mem, name, tw, b, depth+1); err != nil {
				return err
			}
		case 0:
			b.files++
			if b.files > tarMaxFiles {
				return fmt.Errorf("the memory folder holds more than %d files", tarMaxFiles)
			}
			f, fi, ok := boxread.OpenIn(cr, path.Join(mem, name))
			if !ok {
				return fmt.Errorf("%s could not be read", name)
			}
			data, err := io.ReadAll(io.LimitReader(f, int64(tarMaxBytes-b.bytes)+1))
			f.Close()
			if err != nil {
				return err
			}
			b.bytes += len(data)
			if b.bytes > tarMaxBytes {
				return fmt.Errorf("the memory folder holds more than %d MiB", tarMaxBytes>>20)
			}
			h := &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: fi.ModTime()}
			if err := tw.WriteHeader(h); err != nil {
				return err
			}
			if _, err := tw.Write(data); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyNotes copies each top-level note of cr/mem into dr. written maps an
// account note name to the name it has in the default (new or equal there);
// lines holds a generated index line per written note; left names the entries
// that are not copied (MEMORY.md aside); n counts the notes newly written.
func copyNotes(cr, dr *os.Root, mem, acct string) (written, lines map[string]string, left []string, n int, err error) {
	ents, more, ok := boxread.ReadDirIn(cr, mem, tarMaxFiles)
	if !ok || more {
		return nil, nil, nil, 0, errors.New("the memory folder could not be listed")
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name < ents[j].Name })
	written, lines = map[string]string{}, map[string]string{}
	for _, e := range ents {
		if strings.EqualFold(e.Name, indexName) {
			continue
		}
		if e.Mode != 0 || !memhome.NoteNameOK(e.Name) || e.Size > memhome.NoteMax {
			left = append(left, e.Name)
			continue
		}
		f, _, ok := boxread.OpenIn(cr, path.Join(mem, e.Name))
		if !ok {
			return nil, nil, nil, 0, fmt.Errorf("%s could not be read", e.Name)
		}
		data, rerr := io.ReadAll(io.LimitReader(f, memhome.NoteMax+1))
		f.Close()
		if rerr != nil {
			return nil, nil, nil, 0, fmt.Errorf("%s could not be read: %v", e.Name, rerr)
		}
		if len(data) > memhome.NoteMax {
			left = append(left, e.Name)
			continue
		}
		names := memhome.ClashNames(e.Name, acct)
		host, same, cerr := memhome.CopyNote(dr, names, data)
		if errors.Is(cerr, memhome.ErrNoRoom) {
			return nil, nil, nil, 0, fmt.Errorf("%s could not be copied: %s and %s in the default memory hold other notes", e.Name, names[0], names[1])
		}
		if cerr != nil {
			return nil, nil, nil, 0, fmt.Errorf("%s could not be copied: %v", e.Name, cerr)
		}
		if !same {
			n++
		}
		written[e.Name] = host
		lines[e.Name] = memhome.NoteLine(e.Name, host, data, "note from account "+acct)
	}
	return written, lines, left, n, nil
}

// readIndex reads root/rel (a regular file, no link followed); a missing file
// is empty.
func readIndex(root *os.Root, rel string) ([]byte, error) {
	if _, err := root.Lstat(rel); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	f, _, ok := boxread.OpenIn(root, rel)
	if !ok {
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, mergeIndexMax+1))
	if err != nil {
		return nil, err
	}
	if len(b) > mergeIndexMax {
		return nil, fmt.Errorf("%s is larger than %d bytes", rel, mergeIndexMax)
	}
	return b, nil
}

// appendMissingLines appends to the default index one line for each written
// note it does not link yet: the account's own line with its link pointed at
// the written name, in the account index's order, else the generated line.
func appendMissingLines(cr, dr *os.Root, mem string, written, lines map[string]string) error {
	acctIdx, err := readIndex(cr, path.Join(mem, indexName))
	if err != nil {
		return err
	}
	defIdx, err := readIndex(dr, indexName)
	if err != nil {
		return err
	}
	linked := map[string]bool{}
	for _, e := range memhome.IndexLinks(defIdx) {
		linked[e.Target] = true
	}
	add := func(host, line string) error {
		if linked[host] {
			return nil
		}
		if err := memhome.AppendIndexLine(dr, line); err != nil {
			return err
		}
		linked[host] = true
		return nil
	}
	for _, e := range memhome.IndexLinks(acctIdx) {
		host, ok := written[e.Target]
		if !ok {
			continue
		}
		if err := add(host, memhome.RewriteLinkTarget(e.Line, e.Target, host)); err != nil {
			return err
		}
	}
	names := make([]string, 0, len(written))
	for n := range written {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := add(written[n], lines[n]); err != nil {
			return err
		}
	}
	return nil
}

// quoteNames is up to max names, quoted, then "and N more".
func quoteNames(names []string, max int) string {
	var b strings.Builder
	for i, n := range names {
		if i == max {
			fmt.Fprintf(&b, " and %d more", len(names)-max)
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%q", n)
	}
	return b.String()
}

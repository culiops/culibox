package account

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/url"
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

// afterMemoryMove lets a test act between the move and the link.
var afterMemoryMove func()

// memRel is projects/<slug>/memory, slash-separated, as boxread wants it.
func memRel(slug string) string { return path.Join(projectsDir, slug, memoryDir) }

// isSplit reports whether the account's projects/<slug>/memory is a plain
// folder with at least one entry, or one that cannot be read: the merge then
// says so, where "not split" would hide notes. Nothing on the way is followed.
func isSplit(cr *os.Root, slug string) bool {
	for _, rel := range []string{projectsDir, path.Join(projectsDir, slug), memRel(slug)} {
		if ok, _, err := realDirOrAbsent(cr, rel); err != nil || !ok {
			return err != nil
		}
	}
	ents, _, ok := boxread.ReadDirIn(cr, memRel(slug), 1)
	return !ok || len(ents) > 0
}

// splitSlugs lists the account's split projects, sorted.
func splitSlugs(cr *os.Root) ([]string, error) {
	if ok, _, err := realDirOrAbsent(cr, projectsDir); err != nil || !ok {
		return nil, err
	}
	ents, more, ok := boxread.ReadDirIn(cr, projectsDir, projectsMax)
	if !ok {
		return nil, errors.New("its projects folder could not be read")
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
	return out, nil
}

// mergeProjectLocked merges the account's split projects/<slug>/memory into
// the default's (spec E). A dry check comes first (every top-level note
// readable and given a free name, both indexes readable, the default index not
// a link), so a project that cannot merge stays split with no backup written.
// Then: tar it into the backup folder, copy each note under a name that never
// replaces one (<stem>.<account>.md when the name holds other content), append
// the index lines the default lacks, move the folder into the backup folder
// and link it. Any failure before the move leaves the account's folder where it
// is; a later run repeats the steps, which copy nothing twice. The person's own
// notes keep any file name and size up to ownNoteMax: only a name no file
// should have (a path separator, a control character) keeps the project split.
func (s *Store) mergeProjectLocked(cr *os.Root, acct, slug string, now time.Time) MergeOutcome {
	s.memMu.Lock() // no note is written into the folder while it moves
	defer s.memMu.Unlock()
	out := MergeOutcome{Account: acct, Slug: slug}
	fail := func(format string, a ...any) MergeOutcome {
		out.Reason = fmt.Sprintf(format, a...)
		return out
	}
	if s.defaultInAccounts() {
		return fail("the default config folder is inside CuliBox's accounts folder")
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

	plan, err := planMerge(cr, dr, mem, acct)
	if err != nil {
		return fail("%v", err)
	}
	out.Kept = len(plan.kept)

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

	written := map[string]string{}
	for _, n := range plan.notes {
		host, same, err := memhome.CopyOwnNote(dr, memhome.ClashNames(n.name, acct), n.data)
		if err != nil {
			return fail("%q could not be copied: %v", n.name, err)
		}
		if !same {
			out.Notes++
		}
		written[n.name] = host
	}
	if err := appendMissingLines(dr, plan, written, acct); err != nil {
		return fail("the index could not be updated: %v", err)
	}
	if len(plan.kept) > 0 {
		log.Printf("memory merge: account %q project %s: %d entries are not notes and stay in the backup only: %s",
			acct, slug, len(plan.kept), quoteNames(plan.kept, 5))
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
	// From here the notes have moved: the outcome is merged (audited) even
	// when the link fails, and the reason keeps a status entry.
	out.Merged, out.Backup = true, filepath.Join(s.dataDir, bdir)
	if afterMemoryMove != nil {
		afterMemoryMove()
	}
	if err := s.linkMemory(cr, slug); err != nil {
		out.Reason = fmt.Sprintf("the notes were moved, but the memory link could not be made: %v", err)
		return out
	}
	if t, err := cr.Readlink(mem); err != nil || t != s.defaultMemory(slug) {
		out.Reason = "the notes were moved, but the memory link could not be made: something else is at " +
			filepath.Join(s.Root(acct), "claude", projectsDir, slug, memoryDir)
	}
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

// ownNoteMax caps one of the person's own notes the merge copies.
const ownNoteMax = 16 << 20

type planNote struct {
	name string
	data []byte
}

// mergePlan is what the dry check found: the notes to copy with their bytes,
// the top-level entries that are not notes (kept in the backup only), and the
// account's index.
type mergePlan struct {
	notes   []planNote
	kept    []string
	acctIdx []byte
}

// isNoteName reports whether a top-level entry name is a note: *.md (any
// letter case), MEMORY.md aside.
func isNoteName(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), ".md") && !strings.EqualFold(name, indexName)
}

// planMerge reads every top-level note of cr/mem and checks, writing nothing,
// that the merge can finish: each regular *.md is readable, within ownNoteMax
// and has a free name in dr, the account index is readable, and the default
// MEMORY.md is a regular file (or missing) within mergeIndexMax. A failure
// names the notes it is about.
func planMerge(cr, dr *os.Root, mem, acct string) (*mergePlan, error) {
	ents, more, ok := boxread.ReadDirIn(cr, mem, tarMaxFiles)
	if !ok || more {
		return nil, errors.New("the memory folder could not be listed")
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name < ents[j].Name })
	p := &mergePlan{}
	reserved := map[string][]byte{} // names the notes planned before take, with their bytes
	var bad, tooBig, noRoom []string
	total := 0
	for _, e := range ents {
		switch {
		case strings.EqualFold(e.Name, indexName):
			continue
		case !isNoteName(e.Name) || e.Mode != 0:
			p.kept = append(p.kept, e.Name) // a folder, a link, another file
			continue
		case !memhome.OwnNoteNameOK(e.Name):
			bad = append(bad, e.Name)
			continue
		case e.Size > ownNoteMax:
			tooBig = append(tooBig, e.Name)
			continue
		}
		f, _, ok := boxread.OpenIn(cr, path.Join(mem, e.Name))
		if !ok {
			return nil, fmt.Errorf("%q could not be read", e.Name)
		}
		data, err := io.ReadAll(io.LimitReader(f, ownNoteMax+1))
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("%q could not be read: %v", e.Name, err)
		}
		if len(data) > ownNoteMax {
			tooBig = append(tooBig, e.Name)
			continue
		}
		if total += len(data); total > tarMaxBytes {
			return nil, fmt.Errorf("the notes are larger than %d MiB in all", tarMaxBytes>>20)
		}
		names := memhome.ClashNames(e.Name, acct)
		if _, err := planPick(dr, names, data, reserved); errors.Is(err, memhome.ErrNoRoom) {
			noRoom = append(noRoom, e.Name)
			continue
		} else if err != nil {
			return nil, fmt.Errorf("%q has no name it can take in the default memory: %v", e.Name, err)
		}
		p.notes = append(p.notes, planNote{e.Name, data})
	}
	var why []string
	if len(bad) > 0 {
		why = append(why, "notes with a name CuliBox does not copy (a path separator, a control character or over 255 bytes): "+quoteNames(bad, 5))
	}
	if len(tooBig) > 0 {
		why = append(why, fmt.Sprintf("notes over %d MiB: %s", ownNoteMax>>20, quoteNames(tooBig, 5)))
	}
	if len(noRoom) > 0 {
		why = append(why, "notes whose name and <name>."+acct+".md both hold other notes in the default memory: "+quoteNames(noRoom, 5))
	}
	if len(why) > 0 {
		return nil, errors.New(strings.Join(why, "; "))
	}
	var err error
	if p.acctIdx, err = readIndex(cr, path.Join(mem, indexName)); err != nil {
		return nil, fmt.Errorf("the account's MEMORY.md could not be read: %v", err)
	}
	if _, err := readIndex(dr, indexName); err != nil {
		return nil, fmt.Errorf("the default MEMORY.md could not be read: %v", err)
	}
	return p, nil
}

// planPick is the name the copy step will give data, as CopyOwnNote does in
// the same order: the first of names that is free or holds these bytes, in dr
// or among the names the notes before it were given (reserved). It reserves
// the name, so two notes never plan the same one.
func planPick(dr *os.Root, names []string, data []byte, reserved map[string][]byte) (string, error) {
	for _, n := range names {
		if got, ok := reserved[n]; ok {
			if bytes.Equal(got, data) {
				return n, nil
			}
			continue
		}
		name, _, err := memhome.PickName(dr, []string{n}, data)
		if errors.Is(err, memhome.ErrNoRoom) {
			continue
		}
		if err != nil {
			return "", err
		}
		reserved[name] = data
		return name, nil
	}
	return "", memhome.ErrNoRoom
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

// linkedTargets is every relative link target of index, as written and
// percent-decoded.
func linkedTargets(index []byte) map[string]bool {
	linked := map[string]bool{}
	for _, l := range strings.Split(string(index), "\n") {
		for _, t := range memhome.LineTargets(l) {
			linked[t] = true
			if u, err := url.PathUnescape(t); err == nil {
				linked[u] = true
			}
		}
	}
	return linked
}

// appendMissingLines appends to the default index the lines for the written
// notes it does not link yet: each account index line that links one or more
// of them, once, with every such link pointed at the written name, in the
// account index's order; then a generated line for each note no account line
// covered.
func appendMissingLines(dr *os.Root, p *mergePlan, written map[string]string, acct string) error {
	defIdx, err := readIndex(dr, indexName)
	if err != nil {
		return err
	}
	linked := linkedTargets(defIdx)
	covered := map[string]bool{}
	for _, l := range strings.Split(string(p.acctIdx), "\n") {
		l = strings.TrimRight(l, "\r")
		line, missing := l, false
		var hit bool
		for _, t := range memhome.LineTargets(l) {
			name := t
			if u, err := url.PathUnescape(t); err == nil {
				name = u
			}
			host, ok := written[name]
			if !ok {
				continue
			}
			hit, covered[name] = true, true
			if to := memhome.LinkPath(host); to != t {
				line = memhome.RewriteLinkTarget(line, t, to)
			}
			if !linked[host] {
				missing = true
			}
		}
		if !hit || !missing {
			continue
		}
		if err := memhome.AppendIndexLine(dr, line); err != nil {
			return err
		}
		for k, v := range linkedTargets([]byte(line)) {
			linked[k] = v
		}
	}
	for _, n := range p.notes {
		host := written[n.name]
		if covered[n.name] || linked[host] {
			continue
		}
		line := memhome.NoteLine(n.name, memhome.LinkPath(host), n.data, "note from account "+acct)
		if err := memhome.AppendIndexLine(dr, line); err != nil {
			return err
		}
		linked[host] = true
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

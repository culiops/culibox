package clone

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxread"
	"github.com/culiops/culibox/internal/memhome"
)

// NotesResult is what one NotesHome run brought home: how many notes it wrote
// (new or replaced), their host names (sanitized) and the first error.
type NotesResult struct {
	Copied int
	Names  []string
	Error  string
}

const (
	notesPerRun  = 500
	noteMax      = memhome.NoteMax
	notesListMax = 600
	notesIdxMax  = 1 << 20
)

// NotesHome brings the notes a box saved in its own memory dir for cloneDir
// into the host memory dir named by each spawn record of that clone, with
// their index lines. It never overwrites a file the host wrote: a note whose
// name is taken lands as <stem>.box.md (then <stem>.box-<key6>.md).
func NotesHome(dataDir, stateRoot, cloneDir string) NotesResult {
	var res NotesResult
	if dataDir == "" || stateRoot == "" || cloneDir == "" {
		return res
	}
	want := resolvedDir(cloneDir)
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			res.Error = Sanitize(err.Error())
		}
		return res
	}
	defer root.Close()
	ents, _, ok := boxread.ReadDirIn(root, memRecordDir, 10000)
	if !ok {
		return res
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		if k, ok := strings.CutSuffix(e.Name, ".json"); ok && e.Mode.IsRegular() && box.ValidConversationsKey(k) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	for _, key := range names {
		if res.Copied >= notesPerRun {
			break
		}
		rec, err := readMemRecord(dataDir, key)
		if err != nil || rec.CloneDir == "" || resolvedDir(rec.CloneDir) != want {
			continue
		}
		if err := notesHomeRecord(dataDir, stateRoot, key, rec, &res); err != nil && res.Error == "" {
			res.Error = Sanitize(err.Error())
		}
	}
	return res
}

// ownedName is the host name the ledger may claim for a note CopyNote placed
// at written. A box owns only a file it wrote: a name that already held the
// same bytes (the host's note, another clone's, a racing writer's) is never
// claimed, or the box's next edit would replace it. An entry that already
// owned written from an earlier real write keeps it. "" claims nothing: the
// note counts as home under the host's name and a later edit gets a clash name.
func ownedName(entry noteEntry, has bool, written string, same bool) string {
	if !same || (has && entry.Host == written) {
		return written
	}
	return ""
}

func resolvedDir(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func slugOK(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}

// hookBeforeIndexAppend lets a test race a writer in before the index re-read.
var hookBeforeIndexAppend func()

// hostIndexLinks is the set of relative link targets in dst/MEMORY.md now.
func hostIndexLinks(dst *os.Root) map[string]bool {
	out := map[string]bool{}
	if b := readRoot(dst, "MEMORY.md", notesIdxMax); b != nil {
		for _, l := range memhome.IndexLinks(b) {
			out[l.Target] = true
		}
	}
	return out
}

func notesHomeRecord(dataDir, stateRoot, key string, rec memRecord, res *NotesResult) error {
	if !slugOK(rec.Slug) || rec.Source == "" {
		return errors.New("memory record is incomplete")
	}
	conv, err := os.OpenRoot(box.ConversationsDir(stateRoot, key))
	if err != nil {
		return nil // no conversations folder, nothing to bring home
	}
	defer conv.Close()
	memRel := rec.Slug + "/memory"
	ents, more, ok := boxread.ReadDirIn(conv, memRel, notesListMax)
	if !ok {
		return nil
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name < ents[j].Name })
	var cands []string
	for _, e := range ents {
		if e.Mode.IsRegular() && memhome.NoteNameOK(e.Name) && e.Size <= noteMax {
			cands = append(cands, e.Name)
		}
	}
	var firstErr error
	fail := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	if more {
		fail(fmt.Errorf("box memory holds more than %d entries; some notes were not looked at", notesListMax))
	}
	if len(cands) == 0 {
		return firstErr
	}
	boxIndex := readRoot(conv, memRel+"/MEMORY.md", notesIdxMax)

	var dst *os.Root
	defer func() {
		if dst != nil {
			dst.Close()
		}
	}()
	var hostLinks map[string]bool
	openDst := func() error {
		if dst != nil {
			return nil
		}
		if st, err := os.Lstat(rec.Source); err == nil && !st.IsDir() {
			return fmt.Errorf("host memory dir %s is not a plain directory", rec.Source)
		}
		if err := os.MkdirAll(rec.Source, 0o700); err != nil {
			return err
		}
		st, err := os.Lstat(rec.Source)
		if err != nil {
			return err
		}
		if !st.IsDir() { // a symlink, even to a directory
			return fmt.Errorf("host memory dir %s is not a plain directory", rec.Source)
		}
		r, err := os.OpenRoot(rec.Source)
		if err != nil {
			return err
		}
		dst = r
		return nil
	}

	changes := map[string]noteEntry{}
	for _, name := range cands {
		if res.Copied >= notesPerRun {
			break
		}
		data := readRoot(conv, memRel+"/"+name, noteMax)
		if data == nil {
			continue
		}
		sum := memhome.SHA(data)
		entry, has := rec.Notes[name]
		if has && entry.SHA == sum {
			continue
		}
		if err := openDst(); err != nil {
			fail(err)
			break
		}
		if has && entry.Host != "" {
			done, err := memhome.ReplaceNote(dst, entry.Host, data, entry.SHA)
			if err != nil {
				fail(err)
				continue
			}
			if done {
				changes[name] = noteEntry{Host: entry.Host, SHA: sum}
				res.Copied++
				res.Names = append(res.Names, Sanitize(entry.Host))
				continue
			}
		}
		written, same, err := memhome.CopyNote(dst, memhome.ClashNames(name, "box", "box-"+key[:6]), data)
		if err != nil {
			fail(err)
			continue
		}
		if !same {
			res.Copied++
			res.Names = append(res.Names, Sanitize(written))
		}
		// Another writer may have added the line since the record was opened.
		if hookBeforeIndexAppend != nil {
			hookBeforeIndexAppend()
		}
		hostLinks = hostIndexLinks(dst)
		if !hostLinks[written] {
			if err := memhome.AppendIndexLine(dst, memhome.IndexLine(boxIndex, name, written, data)); err != nil {
				fail(err)
				continue // not in the ledger: the next run adds the line
			}
		}
		changes[name] = noteEntry{Host: ownedName(entry, has, written, same), SHA: sum}
	}
	if len(changes) > 0 {
		if err := updateMemRecord(dataDir, key, func(r *memRecord) error {
			if r.Notes == nil {
				r.Notes = map[string]noteEntry{}
			}
			for k, v := range changes {
				r.Notes[k] = v
			}
			return nil
		}); err != nil {
			fail(err)
		}
	}
	return firstErr
}

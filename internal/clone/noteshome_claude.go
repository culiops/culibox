package clone

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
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

// MemoryPlace calls write with the folder notes for source go to now, and with
// a folder of an earlier account whose notes are still to be merged into it.
type MemoryPlace func(source string, write func(dir, old string) error) error

// NotesHome brings the notes a box saved in its own memory dir for cloneDir
// into the host memory dir named by each spawn record of that clone, with
// their index lines. It never overwrites a file the host wrote: a note whose
// name is taken lands as <stem>.box.md (then <stem>.box-<key6>.md). place says
// where the notes of a record go now, and the record says the same after it;
// nil: where the record says.
func NotesHome(dataDir, stateRoot, cloneDir string, place MemoryPlace) NotesResult {
	var res NotesResult
	if dataDir == "" || stateRoot == "" || cloneDir == "" {
		return res
	}
	recs, err := cloneRecords(dataDir, cloneDir)
	if err != nil {
		res.Error = Sanitize(err.Error())
		return res
	}
	for _, r := range recs {
		if res.Copied >= notesPerRun {
			break
		}
		bring := func(dir, old string) error {
			return notesHomeRecord(dataDir, stateRoot, r.key, r.rec, dir, old, &res)
		}
		var err error
		switch {
		case r.rec.Source == "": // memory off for this record: nothing comes home
		case place == nil:
			err = bring(r.rec.Source, "")
		default:
			err = place(r.rec.Source, bring)
		}
		if err != nil && res.Error == "" {
			res.Error = Sanitize(err.Error())
		}
	}
	return res
}

type keyedRecord struct {
	key string
	rec memRecord
}

// cloneRecords is every spawn record of cloneDir, by key. No data dir yet is
// no record.
func cloneRecords(dataDir, cloneDir string) ([]keyedRecord, error) {
	want := resolvedDir(cloneDir)
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer root.Close()
	ents, _, ok := boxread.ReadDirIn(root, memRecordDir, 10000)
	if !ok {
		return nil, nil
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		if k, ok := strings.CutSuffix(e.Name, ".json"); ok && e.Mode.IsRegular() && box.ValidConversationsKey(k) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	var out []keyedRecord
	for _, key := range names {
		rec, err := readMemRecord(dataDir, key)
		if err != nil || rec.CloneDir == "" || resolvedDir(rec.CloneDir) != want {
			continue
		}
		out = append(out, keyedRecord{key, rec})
	}
	return out, nil
}

// MemoryOff is a return with memory off (bundle_source "off"): every spawn
// record of cloneDir stops naming a host memory dir, so no note of it comes
// home, and the managed block leaves the box's MEMORY.md. A box spawned while
// memory was on keeps its read-only snapshot mount until it is recreated.
func MemoryOff(dataDir, stateRoot, cloneDir string) {
	if dataDir == "" || stateRoot == "" || cloneDir == "" {
		return
	}
	recs, err := cloneRecords(dataDir, cloneDir)
	if err != nil {
		log.Printf("clone: memory records of %s: %s", Sanitize(cloneDir), Sanitize(err.Error()))
		return
	}
	for _, r := range recs {
		memoryOffKey(dataDir, stateRoot, r.key, r.rec.Slug)
	}
}

// memoryOffKey removes the managed block from conversations folder key (never
// creating it) and clears the source of its record, when there is one.
func memoryOffKey(dataDir, stateRoot, key, slug string) {
	if slugOK(slug) {
		if conv, err := os.OpenRoot(box.ConversationsDir(stateRoot, key)); err == nil {
			if _, err := memhome.WriteBlock(conv, slug+"/memory", nil); err != nil {
				log.Printf("clone: host memory index block of %s: %s", key, Sanitize(err.Error()))
			}
			conv.Close()
		}
	}
	if dataDir == "" {
		return
	}
	if rec, err := readMemRecord(dataDir, key); err != nil || rec.Source == "" {
		return
	}
	if err := updateMemRecord(dataDir, key, func(r *memRecord) error {
		r.Source = ""
		return nil
	}); err != nil {
		log.Printf("clone: memory record %s: %s", key, Sanitize(err.Error()))
	}
}

// ownedName is the host name the ledger may claim for a note CopyNote placed
// at written: only a file this run wrote. A name that already held the same
// bytes (the host's note, another clone's, a racing writer's, or a note the
// host edited to match the box) is never claimed or kept, or the box's next
// edit would replace it. Ownership carries over only through ReplaceNote. ""
// claims nothing: the note counts as home and a later edit gets a clash name.
func ownedName(written string, same bool) string {
	if same {
		return ""
	}
	return written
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

// ourCopy is the name in old, a folder that is still to be merged, of the box
// note the ledger entry e is about: under its own name, or the one a merge as acct
// would have given it. "" when it is not there as we wrote it.
func ourCopy(old *os.Root, e noteEntry, acct string) string {
	names := []string{e.Host}
	if stem, ok := strings.CutSuffix(e.Host, "."+acct+".md"); ok && acct != "" {
		names = append(names, stem+".md")
	}
	for _, n := range names {
		if b := readRoot(old, n, noteMax); b != nil && memhome.SHA(b) == e.SHA {
			return n
		}
	}
	return ""
}

// replaceOne puts data into the first of names that still holds what we wrote
// (sha), and says which; "" when none does.
func replaceOne(dst *os.Root, names []string, data []byte, sha string) (string, error) {
	for _, n := range names {
		if ok, err := memhome.ReplaceNote(dst, n, data, sha); err != nil || ok {
			return n, err
		}
	}
	return "", nil
}

// notesHomeRecord brings the notes of one record into dir. old is an earlier
// account's folder of the same project that may still have to be merged into dir.
func notesHomeRecord(dataDir, stateRoot, key string, rec memRecord, dir, old string, res *NotesResult) error {
	if !slugOK(rec.Slug) {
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
	var oldDir *os.Root // old, while it is a folder of its own
	defer func() {
		if oldDir != nil {
			oldDir.Close()
		}
	}()
	moved := dir != rec.Source // the record, and the names in it, are about another folder
	var hostLinks map[string]bool
	openDst := func() error {
		if dst != nil {
			return nil
		}
		if moved { // the person's own link there is followed, as at a spawn
			d, _, err := resolveMemDir(dir)
			if err != nil {
				return err
			}
			dir = d
		}
		if st, err := os.Lstat(dir); err == nil && !st.IsDir() {
			return fmt.Errorf("host memory dir %s is not a plain directory", dir)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		st, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !st.IsDir() { // a symlink, even to a directory
			return fmt.Errorf("host memory dir %s is not a plain directory", dir)
		}
		r, err := os.OpenRoot(dir)
		if err != nil {
			return err
		}
		dst = r
		if was, err := os.Lstat(old); err == nil && was.IsDir() && !os.SameFile(was, st) {
			if o, err := os.OpenRoot(old); err == nil { // else the merge says why it cannot be read
				oldDir = o
			}
		}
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
		names := memhome.ClashNames(name, "box", "box-"+key[:6])
		unmerged := "" // our copy in the old folder: the merge will bring it too
		if has && entry.Host != "" {
			// A merge of the account's folder keeps the name, or puts the account in it.
			hosts := []string{entry.Host}
			if rec.Account != "" {
				hosts = slices.DeleteFunc(memhome.ClashNames(entry.Host, rec.Account), func(n string) bool { return !memhome.NoteNameOK(n) })
			}
			if oldDir != nil {
				unmerged = ourCopy(oldDir, entry, rec.Account)
			}
			done, err := "", error(nil)
			if !moved || unmerged == "" { // else a file here with the same bytes is not ours
				done, err = replaceOne(dst, hosts, data, entry.SHA)
			}
			if err != nil {
				fail(err)
				continue
			}
			if done != "" {
				changes[name] = noteEntry{Host: done, SHA: sum}
				res.Copied++
				res.Names = append(res.Names, Sanitize(done))
				if unmerged != "" {
					if _, err := memhome.ReplaceNote(oldDir, unmerged, data, entry.SHA); err != nil {
						fail(err)
					}
				}
				continue
			}
			if unmerged != "" {
				names = append(hosts, names...) // the merge's own choice: it then finds the note there
			}
		}
		written, same, err := memhome.CopyNote(dst, names, data)
		if err != nil {
			fail(err)
			continue
		}
		if unmerged != "" { // the older text must not come home next to this one
			if _, err := memhome.ReplaceNote(oldDir, unmerged, data, entry.SHA); err != nil {
				fail(err)
			}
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
		changes[name] = noteEntry{Host: ownedName(written, same), SHA: sum}
	}
	if len(changes) > 0 {
		if err := updateMemRecord(dataDir, key, func(r *memRecord) error {
			if r.Notes == nil {
				r.Notes = map[string]noteEntry{}
			}
			for k, v := range changes {
				r.Notes[k] = v
			}
			if moved {
				r.Source = dir
			}
			return nil
		}); err != nil {
			fail(err)
		}
	}
	return firstErr
}

// cloneDirsName is the daemon's list of every folder it made a clone in, under
// its data folder (cmd/culibox writes it).
const cloneDirsName = "clone-dirs"

// boxNamesMax bounds the records, and the files of one box's memory folder,
// that BoxNoteNames lists.
const boxNamesMax = 10000

// BoxNoteNames is every note file name a box may have brought into the Host's
// memory: every name of every record in memory-home, the box's and the Host's,
// whatever its repository, and what lies in the memory folder of each record's
// box now (a record that was started again knows nothing of it). Each also as a
// merge of an account's memory folder into the person's would name it. sure is
// false when some name may be missing: then any note may be a box's.
func BoxNoteNames(dataDir string, stop func() bool) (names map[string]bool, sure bool) {
	names = map[string]bool{}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return names, false
	}
	defer root.Close()
	ents, more, ok := boxread.ReadDirIn(root, memRecordDir, boxNamesMax)
	if !ok {
		// No record at all is right only where there never was a clone.
		return names, absentIn(root, memRecordDir) && absentIn(root, cloneDirsName)
	}
	sure = !more
	// boxstate itself may be a link: its parent is the Host's alone.
	state, err := os.OpenRoot(filepath.Join(dataDir, "boxstate"))
	switch {
	case err == nil:
		defer state.Close()
	case !errors.Is(err, fs.ErrNotExist):
		sure = false
	}
	known, accounts := map[string]bool{}, map[string]bool{}
	if dirs, _, ok := boxread.ReadDirIn(root, "accounts", boxNamesMax); ok {
		for _, d := range dirs {
			accounts[d.Name] = d.Mode.IsDir()
		}
	}
	for _, e := range ents {
		if stop() {
			return names, false
		}
		key, isRecord := strings.CutSuffix(e.Name, ".json")
		if !isRecord || strings.HasPrefix(key, ".tmp-") { // a record being written
			continue
		}
		rec, err := readMemRecord(dataDir, key) // refuses a name that is no key
		if err != nil || !e.Mode.IsRegular() {
			sure = false
			continue
		}
		accounts[rec.Account] = true
		for boxName, n := range rec.Notes {
			known[boxName], known[n.Host] = true, true
		}
		if state == nil || !slugOK(rec.Slug) {
			continue
		}
		memory := ".conversations/" + key + "/" + rec.Slug + "/memory"
		files, more, ok := boxread.ReadDirIn(state, memory, boxNamesMax)
		if more || !ok && !absentIn(state, memory) {
			sure = false
		}
		for _, f := range files {
			if strings.HasSuffix(strings.ToLower(f.Name), ".md") && !strings.EqualFold(f.Name, "MEMORY.md") {
				known[f.Name] = true
			}
		}
	}
	delete(known, "") // a note that owns no Host file
	for n := range known {
		names[n] = true
		for account, is := range accounts {
			if is && account != "" {
				for _, merged := range memhome.ClashNames(n, account) {
					names[merged] = true
				}
			}
		}
	}
	return names, sure
}

// absentIn reports that rel, a slash path under root, is not there: nothing is
// at it, and no link or file stands in its way.
func absentIn(root *os.Root, rel string) bool {
	for i := 0; i <= len(rel); i++ {
		if i < len(rel) && rel[i] != '/' {
			continue
		}
		switch fi, err := root.Lstat(rel[:i]); {
		case errors.Is(err, fs.ErrNotExist):
			return true
		case err != nil || i < len(rel) && !fi.IsDir():
			return false
		}
	}
	return false
}

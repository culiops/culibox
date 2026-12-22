package toolstore

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/datacompat"
)

// DirName is the tool store's folder under the data root.
const DirName = "tools"

// The layout under <data>/tools. A box mounts one version folder,
// store/<arch>/<entry>/<vid>, never store/ or store/<arch> whole, and nothing
// else here: work happens in tmp/, and only a finished tree is renamed into
// store/.
const (
	storeDir   = "store"
	tmpDir     = "tmp"
	logsDir    = "logs"
	stateFile  = "state.json"
	recordFile = "install.json"
	filesDir   = "files" // the tool as unpacked
	binDir     = "bin"   // the programs CuliBox names

	stateVersion = 1
	maxJSONBytes = 1 << 20
)

var (
	// ErrExists: the store already holds that version.
	ErrExists = errors.New("toolstore: that version is already there")
	// ErrNotFound: the store holds no such version, or not a whole one.
	ErrNotFound = errors.New("toolstore: not found")
	// ErrInUse: the version is held (Hold), so it stays.
	ErrInUse = errors.New("toolstore: that version is in use")
	// ErrCorrupt: state.json exists but cannot be trusted. It is never
	// rewritten; the user fixes or removes it.
	ErrCorrupt = errors.New("tools/state.json is damaged")
)

// Record is a version's install.json: where it came from and what it holds.
type Record struct {
	Entry     string `json:"entry"`
	Vid       string `json:"vid"`
	Arch      Arch   `json:"arch"`
	Installer string `json:"installer"`
	Version   string `json:"version"` // the label shown
	// Shipped: installed from a pin of CuliBox's own list. A name alone does not
	// say: a later CuliBox can ship one the user gave a download.
	Shipped bool `json:"shipped,omitempty"`

	// Only the host of the address: a box reads this file, and an address can hold
	// a secret in its path that no check knows.
	SourceHost string `json:"source_host"`
	Size       int64  `json:"size"`   // of the download
	SHA256     string `json:"sha256"` // of the download

	ImageID string `json:"image_id"`

	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	Inventory string    `json:"inventory"` // digest of the file list
	Programs  []Program `json:"programs"`

	FinishedAt time.Time `json:"finished_at"`
	Actor      string    `json:"actor"`
}

// Failure is the last install of a tool that did not work, for one processor.
type Failure struct {
	Vid  string    `json:"vid"`
	Code string    `json:"code"`
	Text string    `json:"text,omitempty"` // Refusal's
	At   time.Time `json:"at"`
	// Shipped is Record's: the install was of a pin of CuliBox's own list.
	Shipped bool `json:"shipped,omitempty"`
}

// InstallState is state.json: the version in use and the last failure, by
// entry and processor. It is not under store/, so no box sees it.
type InstallState struct {
	Current map[string]map[Arch]string
	Failed  map[string]map[Arch]Failure
}

type stateJSON struct {
	Version int                         `json:"version"`
	Current map[string]map[Arch]string  `json:"current"`
	Failed  map[string]map[Arch]Failure `json:"failed"`
}

// Store is the tool store under <data>/tools. Every read and write goes through
// an os.Root on that folder and refuses a symlink where a folder or a file of
// the store belongs. Only CuliBox writes it. A box runs as the same user, so the
// modes here protect nothing from a box: the read-only mount does.
//
// A walk of a large tool takes many seconds and a session start reads the
// store, so there are two locks. writers is held by whatever walks the trees or
// changes which versions there are or which is current (ClearCurrent alone
// does not need it). mu is held only to check, to rename and to read or write
// state.json, never over a walk: Ready, State, VersionDir and Hold take it
// alone. Take writers before mu.
type Store struct {
	// Limits are DefaultLimits unless a caller changes them before first use.
	Limits Limits

	writers sync.Mutex
	mu      sync.Mutex
	holds   map[string]int // by the version's path under the store; under mu

	dir    string
	now    func() time.Time
	free   func(dir string) (uint64, error)
	rename func(root *os.Root, from, to string) error

	syncTree func(tree *os.Root) error
	syncDir  func(root *os.Root, name string) error
	syncEach bool // each file and folder of a tree is synced on its own
	syncFile func(f *os.File) error
	visit    func(rel string) // set by tests: called for everything a walk meets
}

// Open opens (and creates) <dataDir>/tools, and gives it and its three folders
// mode 0700. now may be nil. A damaged or newer state.json does not fail Open:
// State and every change then do.
func Open(dataDir string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	dir, err := filepath.Abs(filepath.Join(dataDir, DirName))
	if err != nil {
		return nil, err
	}
	s := &Store{Limits: DefaultLimits(), dir: dir, now: now, free: freeBytes, holds: map[string]int{},
		rename:   func(r *os.Root, from, to string) error { return r.Rename(from, to) },
		syncTree: syncTree, syncDir: syncDir, syncEach: syncEach, syncFile: syncFile}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// openRoot has refused a link, so no mode is set through one.
	if err := root.Chmod(".", 0o700); err != nil {
		return nil, err
	}
	for _, d := range []string{storeDir, tmpDir, logsDir} {
		if err := root.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if err := root.Chmod(d, 0o700); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// openRoot opens the store's folder for one operation. It refuses a link, or
// anything but a folder, at tools itself and at the store's own three folders.
func (s *Store) openRoot() (*os.Root, error) {
	before, err := os.Lstat(s.dir)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, fmt.Errorf("toolstore: %s is not a real folder", s.dir)
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	// os.OpenRoot follows a link: what it opened must be the folder just seen.
	after, err := root.Stat(".")
	if err == nil && !os.SameFile(before, after) {
		err = fmt.Errorf("toolstore: %s changed while it was opened", s.dir)
	}
	for _, d := range []string{storeDir, tmpDir, logsDir} {
		if err == nil {
			_, err = realDirs(root, d)
		}
	}
	if err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

// Ready returns the record of a version that is there and whole.
func (s *Store) Ready(arch, entry, vid string) (Record, bool) {
	rel, err := versionRel(arch, entry, vid)
	if err != nil {
		return Record{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return Record{}, false
	}
	defer root.Close()
	rec, err := ready(root, rel)
	return rec, err == nil
}

// ready reads the version at rel: real folders down to its files/ and bin/, and
// an install.json that names it. ErrNotFound when it is not there or not whole.
// The caller holds mu.
func ready(root *os.Root, rel string) (Record, error) {
	for _, d := range []string{rel, path.Join(rel, filesDir), path.Join(rel, binDir)} {
		ok, err := realDirs(root, d)
		if err != nil {
			return Record{}, err
		}
		if !ok {
			return Record{}, ErrNotFound
		}
	}
	b, err := readFile(root, path.Join(rel, recordFile))
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, err
	}
	var rec Record
	// rel is versionRel's: store/<arch>/<entry>/<vid>, each part checked.
	if p := strings.Split(rel, "/"); json.Unmarshal(b, &rec) != nil || string(rec.Arch) != p[1] || rec.Entry != p[2] || rec.Vid != p[3] {
		return Record{}, fmt.Errorf("%w: %s/%s does not name that version", ErrNotFound, rel, recordFile)
	}
	return rec, nil
}

// Place puts the finished tree at tmpRel (a folder under tmp/ holding files/
// and bin/ and nothing else) into the store as this version and makes it the
// current one. It sets every mode, writes install.json, and refuses a version
// that is already there or one that passes the store's bounds. On an error the
// tree stays in tmp/ for the caller to remove.
//
// The tree is on the disk before it shows in store/, in one rename, so a box
// never sees half of it and a power loss leaves none either. The rename and the
// current entry happen under one hold of mu. A crash between the two leaves a
// whole version that is not current: the next Sweep removes it, unless keep
// holds it.
func (s *Store) Place(arch, entry, vid, tmpRel string, rec Record) error {
	return s.place(arch, entry, vid, tmpRel, rec, func() error { return nil })
}

// place is Place that asks commit once all the slow work is done, right before
// the version shows. An error of commit stops it there. commit runs under
// writers and not under mu.
func (s *Store) place(arch, entry, vid, tmpRel string, rec Record, commit func() error) error {
	rel, err := versionRel(arch, entry, vid)
	if err != nil {
		return err
	}
	// Clean removes "..", so a path that names another folder is not equal.
	if tmpRel != path.Clean(tmpRel) || !strings.HasPrefix(tmpRel, tmpDir+"/") {
		return fmt.Errorf("toolstore: %q is not a folder under %s/", tmpRel, tmpDir)
	}
	s.writers.Lock()
	defer s.writers.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	// What the last step would refuse is refused before the tree is touched.
	if err := s.vacantNow(root, rel); err != nil {
		return err
	}
	if err := checkStaged(root, tmpRel); err != nil {
		return err
	}
	tree, err := root.OpenRoot(tmpRel)
	if err != nil {
		return err
	}
	defer tree.Close()
	if err := s.seal(tree); err != nil {
		return err
	}
	rec.Entry, rec.Vid, rec.Arch = entry, vid, Arch(arch)
	if rec.FinishedAt.IsZero() {
		rec.FinishedAt = s.now().UTC()
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := s.writeFile(tree, recordFile, append(b, '\n'), 0o400); err != nil {
		return err
	}
	if err := s.syncTree(tree); err != nil {
		return fmt.Errorf("toolstore: sync %s: %w", tmpRel, err)
	}
	// The tree is on the disk by now, so there is nothing more to add.
	if err := s.room(root, 0); err != nil {
		return err
	}
	if err := commit(); err != nil {
		return err
	}
	return s.publish(root, arch, entry, vid, tmpRel, rel)
}

// vacantNow is vacant for a caller without mu.
func (s *Store) vacantNow(root *os.Root, rel string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.vacant(root, rel)
	return err
}

// vacant reads state.json and refuses a version that is already at rel. The
// caller holds mu.
func (s *Store) vacant(root *os.Root, rel string) (InstallState, error) {
	st, err := loadState(root, s.dir)
	if err != nil {
		return st, err
	}
	if _, err := realDirs(root, path.Dir(rel)); err != nil {
		return st, err
	}
	if _, err := root.Lstat(rel); err == nil {
		return st, ErrExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return st, err
	}
	return st, nil
}

// checkStaged refuses a staged tree that is not files/ and bin/, both real
// folders. The install.json of an earlier try may be there too.
func checkStaged(root *os.Root, tmpRel string) error {
	for _, d := range []string{tmpRel, path.Join(tmpRel, filesDir), path.Join(tmpRel, binDir)} {
		ok, err := realDirs(root, d)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("toolstore: the staged folder %s is not there", d)
		}
	}
	ents, err := readDir(root, tmpRel)
	if err != nil {
		return err
	}
	for _, d := range ents {
		if n := d.Name(); n != filesDir && n != binDir && (n != recordFile || !d.Type().IsRegular()) {
			return fmt.Errorf("toolstore: the staged folder %s holds %q", tmpRel, n)
		}
	}
	return nil
}

// publish renames the sealed tree into store/ and makes it current, as one step
// for everything that takes mu. When the second half fails the tree goes back.
func (s *Store) publish(root *os.Root, arch, entry, vid, tmpRel, rel string) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.vacant(root, rel)
	if err != nil {
		return err
	}
	entryDir := path.Dir(rel)
	archDir := path.Dir(entryDir)
	// The parents made here go again if the version does not stay.
	var made []string
	defer func() {
		if err != nil {
			for i := len(made) - 1; i >= 0; i-- {
				_ = root.Remove(made[i])
			}
		}
	}()
	for _, d := range []string{archDir, entryDir} {
		switch err := mkdir(root, d); {
		case err == nil:
			made = append(made, d)
		case !errors.Is(err, fs.ErrExist):
			return err
		}
	}
	if err := s.rename(root, tmpRel, rel); err != nil {
		return err
	}
	// The folders that name the version, down from store/ itself.
	for _, d := range []string{entryDir, archDir, storeDir} {
		if err = s.syncDir(root, d); err != nil {
			break
		}
	}
	if err == nil {
		a := Arch(arch)
		setCurrent(&st, a, entry, vid)
		err = s.saveState(root, st)
	}
	if err != nil {
		return errors.Join(err, s.rename(root, rel, tmpRel))
	}
	return nil
}

// Remove deletes a version and what state.json says about it. The version
// leaves store/ in one rename before anything is deleted, so a delete that stops
// part way leaves no half tool there. A held version is ErrInUse and nothing
// changes. A version that is not there is no error. Remove asks no keep (Sweep): it
// is for a version that was placed just now.
func (s *Store) Remove(arch, entry, vid string) error {
	s.writers.Lock()
	defer s.writers.Unlock()
	return s.remove(arch, entry, vid)
}

// remove is Remove for a caller that holds writers.
func (s *Store) remove(arch, entry, vid string) error {
	rel, err := versionRel(arch, entry, vid)
	if err != nil {
		return err
	}
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	gone, err := s.retire(root, Arch(arch), entry, vid, rel)
	if err != nil || gone == "" {
		return err
	}
	return removeTree(root, gone, s.visit)
}

// retire takes a version out of state.json and out of store/, and returns
// where in tmp/ it now is, or "" when there was none.
func (s *Store) retire(root *os.Root, a Arch, entry, vid, rel string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := loadState(root, s.dir)
	if err != nil {
		return "", err
	}
	if s.holds[rel] > 0 {
		return "", ErrInUse
	}
	there, err := realDirs(root, rel)
	if err != nil {
		return "", err
	}
	// state.json first: it never names a version that is gone.
	changed := false
	if st.Current[entry][a] == vid {
		drop(st.Current, entry, a)
		changed = true
	}
	if st.Failed[entry][a].Vid == vid {
		drop(st.Failed, entry, a)
		changed = true
	}
	if changed {
		if err := s.saveState(root, st); err != nil {
			return "", err
		}
	}
	if !there {
		return "", nil
	}
	if err := mkdir(root, tmpDir); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	var id [8]byte
	rand.Read(id[:])
	// No job can have this name: a job's starts with a letter or a digit.
	gone := path.Join(tmpDir, ".del-"+hex.EncodeToString(id[:]))
	if err := s.rename(root, rel, gone); err != nil {
		return "", err
	}
	// Empty parents go; Remove fails on one that still holds a version.
	_ = root.Remove(path.Dir(rel))
	return gone, nil
}

// Hold keeps a version where it is until release is called: Remove answers
// ErrInUse and Sweep passes over it. Take the hold first and then call
// VersionDir, so nothing can remove the version in between, and release it when
// the mount is no longer being made or used. Holds are counted, and are in
// memory only: after a restart, the keep of a Sweep must cover the versions that
// running boxes mount. Holding a version that is not there does no harm.
func (s *Store) Hold(arch, entry, vid string) (release func()) {
	rel, err := versionRel(arch, entry, vid)
	if err != nil {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holds[rel]++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.holds[rel]--; s.holds[rel] == 0 {
			delete(s.holds, rel)
		}
	})
}

// Sweep removes every version that is not current, not held (Hold) and not
// kept by keep. It reads state.json itself, once no version can be placed or
// made current any more, so what keep knows about current versions does not
// matter: keep is asked only about the others. An entry that is gone keeps its
// current version until ClearCurrent. Anything in store/ that the store did not
// name is left alone.
//
// A session's start writes the record that keep reads and then ends its hold. So
// the hold is looked at before keep: the other way round, a start that does both
// in between would lose its version. retire looks at the hold once more.
//
// keep runs under writers. It may only read the store (Ready, State,
// VersionDir, Hold): anything else in it would wait for itself. It must not
// take a session or Library lock either, if a caller of Remove, Place or Room
// may hold that lock: each would wait for the other.
func (s *Store) Sweep(keep func(arch, entry, vid string) bool) error {
	s.writers.Lock()
	defer s.writers.Unlock()
	all, st, err := s.sweepList()
	if err != nil {
		return err
	}
	var errs []error
	for _, v := range all {
		arch, entry, vid := v[0], v[1], v[2]
		if st.Current[entry][Arch(arch)] == vid || s.held(arch, entry, vid) || keep(arch, entry, vid) {
			continue
		}
		if err := s.remove(arch, entry, vid); !errors.Is(err, ErrInUse) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// held reports whether a start holds the version (Hold).
func (s *Store) held(arch, entry, vid string) bool {
	rel, err := versionRel(arch, entry, vid)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.holds[rel] > 0
}

// sweepList is the versions in store/ and state.json as of now.
func (s *Store) sweepList() ([][3]string, InstallState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return nil, InstallState{}, err
	}
	defer root.Close()
	// A newer CuliBox's store may hold versions this one knows nothing about.
	st, err := loadState(root, s.dir)
	if err != nil {
		return nil, st, err
	}
	all, err := versions(root)
	return all, st, err
}

// Usage is the sum of the lengths of the files under store/ and tmp/, not of
// the disk blocks they take.
func (s *Store) Usage() (int64, error) {
	s.writers.Lock()
	defer s.writers.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	return s.usage(root)
}

// Room refuses when need more bytes would take the store past its bound
// (CodeStoreFull) or leave less than the floor free on the disk (CodeDisk). An
// install asks before the download; Place asks again.
func (s *Store) Room(need int64) error {
	if need < 0 {
		return fmt.Errorf("toolstore: a negative size")
	}
	s.writers.Lock()
	defer s.writers.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	return s.room(root, need)
}

// room is Room for a caller that holds writers.
func (s *Store) room(root *os.Root, need int64) error {
	used, err := s.usage(root)
	if err != nil {
		return err
	}
	if max := s.Limits.StoreBytes; used > max || need > max-used {
		return &Refusal{Code: CodeStoreFull, Detail: "the tool store would pass its size limit", Limit: max}
	}
	free, err := s.free(s.dir)
	if err != nil {
		return err
	}
	// Both are non-negative, so the sum fits uint64.
	if want := uint64(need) + uint64(s.Limits.FreeBytes); free < want {
		return &Refusal{Code: CodeDisk, Detail: "not enough free disk", Limit: int64(min(want, math.MaxInt64))}
	}
	return nil
}

// VersionDir is the host path of a version that is there and whole, and its
// identity, which a box mount is checked against (the identity is nil off Linux,
// where the box VM reads it). A caller that mounts it takes a Hold first.
func (s *Store) VersionDir(arch, entry, vid string) (string, *box.FileID, error) {
	rel, err := versionRel(arch, entry, vid)
	if err != nil {
		return "", nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	if _, err := ready(root, rel); err != nil {
		return "", nil, err
	}
	fi, err := root.Lstat(rel)
	if err != nil {
		return "", nil, err
	}
	host := filepath.Join(s.dir, filepath.FromSlash(rel))
	id, err := box.MountID(host, fi)
	if err != nil {
		return "", nil, fmt.Errorf("toolstore: %s: %w", host, err)
	}
	return host, id, nil
}

// NewTmp makes tmp/<job>, the folder one job works in, and returns its path
// under the store. It refuses a job that already has one.
func (s *Store) NewTmp(job string) (string, error) {
	if !ValidName(job) {
		return "", fmt.Errorf("toolstore: bad job id %q", job)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := mkdir(root, tmpDir); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	rel := path.Join(tmpDir, job)
	if err := mkdir(root, rel); err != nil {
		return "", err
	}
	return rel, nil
}

// RemoveTmp deletes one job's folder, tmp/<job>: what a failed job staged. The
// other jobs' folders stay. A folder that is not there is no error.
func (s *Store) RemoveTmp(job string) error {
	if !ValidName(job) {
		return fmt.Errorf("toolstore: bad job id %q", job)
	}
	s.writers.Lock()
	defer s.writers.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	return removeTree(root, path.Join(tmpDir, job), s.visit)
}

// ClearTmp deletes everything in tmp/: what a job or a removal left behind. It
// takes a running job's folder too, so it is for a start, before any job.
func (s *Store) ClearTmp() error {
	s.writers.Lock()
	defer s.writers.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	ents, err := readDir(root, tmpDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	var errs []error
	for _, d := range ents {
		errs = append(errs, removeTree(root, path.Join(tmpDir, d.Name()), s.visit))
	}
	return errors.Join(errs...)
}

// tmpJobs is the ids of the jobs with a folder in tmp/.
func (s *Store) tmpJobs() ([]string, error) {
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	ents, err := readDir(root, tmpDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, d := range ents {
		if ValidName(d.Name()) { // not what a removal left
			ids = append(ids, d.Name())
		}
	}
	return ids, nil
}

// logRel is the log of one version, beside the store/ folder of the same shape.
func logRel(arch, entry, vid string) (string, error) {
	if _, err := versionRel(arch, entry, vid); err != nil {
		return "", err
	}
	return path.Join(logsDir, arch, entry, vid+".log"), nil
}

// saveLog writes a version's log, in place of the one of an earlier try.
func (s *Store) saveLog(arch, entry, vid, text string) error {
	rel, err := logRel(arch, entry, vid)
	if err != nil {
		return err
	}
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	dir := path.Dir(rel)
	for _, d := range []string{logsDir, path.Dir(dir), dir} {
		if err := mkdir(root, d); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	if _, err := realDirs(root, dir); err != nil {
		return err
	}
	return s.writeFile(root, rel, []byte(text), 0o600)
}

// Log is the saved log of a version's last install, at most LogBytes of it, or
// ErrNotFound. Its lines are safe to show as text.
func (s *Store) Log(arch, entry, vid string) (string, error) {
	rel, err := logRel(arch, entry, vid)
	if err != nil {
		return "", err
	}
	root, err := s.openRoot()
	if err != nil {
		return "", err
	}
	defer root.Close()
	there, err := realDirs(root, path.Dir(rel))
	if err != nil {
		return "", err
	}
	if !there {
		return "", ErrNotFound
	}
	b, err := readFile(root, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if over := int64(len(b)) - s.Limits.LogBytes; over > 0 {
		_, b, _ = bytes.Cut(b[over:], []byte("\n"))
	}
	return string(b), nil
}

// State reads state.json. A file from a newer CuliBox is datacompat.ErrNewer,
// a damaged one ErrCorrupt.
func (s *Store) State() (InstallState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return InstallState{}, err
	}
	defer root.Close()
	return loadState(root, s.dir)
}

// SetCurrent makes a version that is there and whole the one in use for one
// processor, and forgets that processor's failure. ErrNotFound otherwise.
func (s *Store) SetCurrent(arch, entry, vid string) error {
	rel, err := versionRel(arch, entry, vid)
	if err != nil {
		return err
	}
	// writers: a Sweep must not remove what became current after its keep.
	s.writers.Lock()
	defer s.writers.Unlock()
	return s.change(arch, entry, vid, func(root *os.Root, st *InstallState) error {
		if _, err := ready(root, rel); err != nil {
			return err
		}
		setCurrent(st, Arch(arch), entry, vid)
		return nil
	})
}

// ClearCurrent leaves an entry with no version in use for one processor. No
// file goes: a box that holds the version keeps it, and a Sweep removes it once
// nothing does. It takes mu alone, so it does not wait for a walk: it only
// makes a version removable, and a Sweep that is running read what was current
// before.
func (s *Store) ClearCurrent(arch, entry string) error {
	if !ValidArch(Arch(arch)) || !ValidName(entry) {
		return fmt.Errorf("toolstore: bad entry %q %q", arch, entry)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	st, err := loadState(root, s.dir)
	if err != nil {
		return err
	}
	if _, ok := st.Current[entry][Arch(arch)]; !ok {
		return nil
	}
	drop(st.Current, entry, Arch(arch))
	return s.saveState(root, st)
}

// Uninstall removes an entry: every version of it, for every processor, with what
// state.json says about it and its logs. No version is in use from the first
// step on. A version that is held (Hold) or that keep names is no error: it stays on
// the disk until a Sweep finds that neither does any more. keep is as Sweep's (and
// is asked after the hold for the same reason), and
// nil keeps none. The caller sees to it that no job installs the entry meanwhile.
func (s *Store) Uninstall(entry string, keep func(arch, entry, vid string) bool) error {
	if !ValidName(entry) {
		return fmt.Errorf("toolstore: bad entry %q", entry)
	}
	s.writers.Lock()
	defer s.writers.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	all, err := s.forget(root, entry)
	if err != nil {
		return err
	}
	var errs []error
	for _, v := range all {
		if v[1] != entry || s.held(v[0], entry, v[2]) || keep != nil && keep(v[0], entry, v[2]) {
			continue
		}
		if err := s.remove(v[0], entry, v[2]); !errors.Is(err, ErrInUse) {
			errs = append(errs, err)
		}
	}
	for _, a := range []Arch{ArchAMD64, ArchARM64} {
		dir := path.Join(logsDir, string(a))
		if there, err := realDirs(root, dir); err != nil || !there {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, removeTree(root, path.Join(dir, entry), s.visit))
	}
	return errors.Join(errs...)
}

// forget takes an entry out of state.json and returns every version in store/.
func (s *Store) forget(root *os.Root, entry string) ([][3]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := loadState(root, s.dir)
	if err != nil {
		return nil, err
	}
	all, err := versions(root)
	if err != nil {
		return nil, err
	}
	if len(st.Current[entry])+len(st.Failed[entry]) == 0 {
		return all, nil
	}
	delete(st.Current, entry)
	delete(st.Failed, entry)
	return all, s.saveState(root, st)
}

// Entries is the names the store knows, sorted: those with a version on the disk
// and those state.json tells something about.
func (s *Store) Entries() ([]string, error) {
	all, st, err := s.sweepList()
	if err != nil {
		return nil, err
	}
	names := slices.Concat(slices.Collect(maps.Keys(st.Current)), slices.Collect(maps.Keys(st.Failed)))
	for _, v := range all {
		names = append(names, v[1])
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// NewVid is a version id for version, a text for people, that no folder of the
// entry has: Place refuses one that is there, and a version a box still holds
// stays after an uninstall. The ids of two calls can be equal until one is placed.
func (s *Store) NewVid(arch, entry, version string) (string, error) {
	base := strings.TrimLeft(strings.Map(func(r rune) rune {
		switch {
		case r >= '0' && r <= '9', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', strings.ContainsRune("._+-", r):
			return r
		}
		return '-'
	}, version), "._+-")
	if base == "" {
		base = "v"
	}
	const most = 64 // VidPattern's
	vid := base[:min(len(base), most)]
	rel, err := versionRel(arch, entry, vid)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return "", err
	}
	defer root.Close()
	ents, err := readDir(root, path.Dir(rel))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	for n := 2; ; n++ {
		// A Mac's disk does not tell capitals apart.
		if !slices.ContainsFunc(ents, func(d os.DirEntry) bool { return strings.EqualFold(d.Name(), vid) }) {
			return vid, nil
		}
		tail := fmt.Sprintf("-%d", n)
		vid = base[:min(len(base), most-len(tail))] + tail
	}
}

// SetFailed records that the install of vid for one processor did not work, one
// of a download a person added.
func (s *Store) SetFailed(arch, entry, vid, code string) error {
	return s.SetFailure(arch, entry, Failure{Vid: vid, Code: code})
}

// SetFailure is SetFailed with all that is known. It sets the time itself.
func (s *Store) SetFailure(arch, entry string, f Failure) error {
	f.At = s.now().UTC()
	return s.change(arch, entry, f.Vid, func(_ *os.Root, st *InstallState) error {
		if st.Failed[entry] == nil {
			st.Failed[entry] = map[Arch]Failure{}
		}
		st.Failed[entry][Arch(arch)] = f
		return nil
	})
}

func (s *Store) change(arch, entry, vid string, f func(*os.Root, *InstallState) error) error {
	if _, err := versionRel(arch, entry, vid); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	st, err := loadState(root, s.dir)
	if err != nil {
		return err
	}
	if err := f(root, &st); err != nil {
		return err
	}
	return s.saveState(root, st)
}

func setCurrent(st *InstallState, a Arch, entry, vid string) {
	if st.Current[entry] == nil {
		st.Current[entry] = map[Arch]string{}
	}
	st.Current[entry][a] = vid
	drop(st.Failed, entry, a)
}

func drop[V any](m map[string]map[Arch]V, entry string, a Arch) {
	delete(m[entry], a)
	if len(m[entry]) == 0 {
		delete(m, entry)
	}
}

func loadState(root *os.Root, dir string) (InstallState, error) {
	empty := InstallState{Current: map[string]map[Arch]string{}, Failed: map[string]map[Arch]Failure{}}
	file := filepath.Join(dir, stateFile)
	corrupt := func(why any) error { return fmt.Errorf("%w: %s: %v", ErrCorrupt, file, why) }
	b, err := readFile(root, stateFile)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return InstallState{}, corrupt(err)
	}
	// Probe the version before the typed decode: a newer CuliBox may have
	// changed the other fields' types, and that must read as "newer".
	var probe struct{ Version int }
	if json.Unmarshal(b, &probe) == nil && probe.Version > stateVersion {
		return InstallState{}, datacompat.Newer(file, fmt.Sprintf("version %d, this build understands %d", probe.Version, stateVersion))
	}
	var f stateJSON
	if err := json.Unmarshal(b, &f); err != nil {
		return InstallState{}, corrupt(err)
	}
	if f.Version != stateVersion {
		return InstallState{}, corrupt(fmt.Sprintf("unknown version %d", f.Version))
	}
	for entry, m := range f.Current {
		for a, vid := range m {
			if _, err := versionRel(string(a), entry, vid); err != nil {
				return InstallState{}, corrupt(err)
			}
		}
	}
	for entry, m := range f.Failed {
		for a, v := range m {
			if _, err := versionRel(string(a), entry, v.Vid); err != nil {
				return InstallState{}, corrupt(err)
			}
		}
	}
	if f.Current != nil {
		empty.Current = f.Current
	}
	if f.Failed != nil {
		empty.Failed = f.Failed
	}
	return empty, nil
}

func (s *Store) saveState(root *os.Root, st InstallState) error {
	b, err := json.Marshal(stateJSON{Version: stateVersion, Current: st.Current, Failed: st.Failed})
	if err != nil {
		return err
	}
	if len(b) >= maxJSONBytes {
		return errors.New("toolstore: the change would make state.json too large")
	}
	return s.writeFile(root, stateFile, append(b, '\n'), 0o600)
}

// writeFile writes name by temp file and rename, the temp file created
// exclusively so a planted link is never followed.
func (s *Store) writeFile(root *os.Root, name string, b []byte, mode fs.FileMode) error {
	tmp := fmt.Sprintf("%s.tmp.%d", name, os.Getpid())
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	err = errors.Join(werr, f.Chmod(mode), f.Sync(), f.Close())
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// readFile reads a small file of the store, never through a link.
func readFile(root *os.Root, name string) ([]byte, error) {
	fi, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxJSONBytes+1))
	if err == nil && len(b) > maxJSONBytes {
		err = fmt.Errorf("%s is too large", name)
	}
	return b, err
}

func versionRel(arch, entry, vid string) (string, error) {
	if !ValidArch(Arch(arch)) || !ValidName(entry) || !ValidVid(vid) {
		return "", fmt.Errorf("toolstore: bad version %q %q %q", arch, entry, vid)
	}
	return path.Join(storeDir, arch, entry, vid), nil
}

// realDirs reports whether every component of rel exists as a real folder
// under root. A missing component is (false, nil); a symlink or a non-folder is
// an error. Lstat through the Root never follows the last component.
func realDirs(root *os.Root, rel string) (bool, error) {
	cur := ""
	for _, part := range strings.Split(rel, "/") {
		cur = path.Join(cur, part)
		st, err := root.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !st.IsDir() {
			return false, fmt.Errorf("toolstore: %s is not a real folder", cur)
		}
	}
	return true, nil
}

// mkdir makes one folder of the store, 0700 whatever the umask.
func mkdir(root *os.Root, rel string) error {
	if err := root.Mkdir(rel, 0o700); err != nil {
		return err
	}
	return root.Chmod(rel, 0o700)
}

// readDir lists dir. os.Root's own FS refuses a name that is not UTF-8, which a
// downloaded tool may hold, so the store does not walk through it.
func readDir(root *os.Root, dir string) ([]os.DirEntry, error) {
	f, err := root.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

// walk calls fn for everything in dir, a folder before its contents, and never
// follows a link. Each folder is opened once, as its own Root, and fn works by
// name in it: a path from the top would be opened part by part for every file.
// rel is dir's path, for errors: a name in it comes from a download, so an error
// holds it quoted and only there. Something that goes away during the walk is
// skipped: a running job writes in tmp/. visit, when not nil, is told of
// everything the walk meets, before fn: a store's test hook.
func walk(dir *os.Root, rel string, visit func(rel string), fn func(parent *os.Root, name string, typ fs.FileMode) error) error {
	ents, err := readDir(dir, ".")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return walkError(rel, err)
	}
	for _, d := range ents {
		name := d.Name()
		at := path.Join(rel, name)
		if visit != nil {
			visit(at)
		}
		if err := fn(dir, name, d.Type()); err != nil {
			return walkError(at, err)
		}
		if !d.IsDir() {
			continue
		}
		sub, err := dir.OpenRoot(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return walkError(at, err)
		}
		err = walk(sub, at, visit, fn)
		sub.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func walkError(at string, err error) error {
	return fmt.Errorf("toolstore: %s: %w", quoteToolName(at), diskCause(err))
}

// seal gives a staged tree the store's modes: folders 0700, files 0500 when
// executable and 0400 otherwise, which drops setuid, setgid and sticky. A link
// stays as it is; anything else does not belong in a tool. With syncEach it
// also syncs each file and folder; syncTree does the tree's own folder.
func (s *Store) seal(tree *os.Root) error {
	if err := tree.Chmod(".", 0o700); err != nil {
		return err
	}
	return walk(tree, "", s.visit, func(parent *os.Root, name string, typ fs.FileMode) error {
		mode := fs.FileMode(0o700)
		switch {
		case typ&fs.ModeSymlink != 0:
			return nil
		case typ.IsRegular():
			fi, err := parent.Lstat(name)
			if err != nil {
				return err
			}
			mode = 0o400
			if fi.Mode()&0o111 != 0 {
				mode = 0o500
			}
		case !typ.IsDir():
			return errors.New("not a file, a folder or a link")
		}
		if err := parent.Chmod(name, mode); err != nil {
			return err
		}
		if !s.syncEach {
			return nil
		}
		f, err := parent.Open(name)
		if err != nil {
			return err
		}
		return errors.Join(s.syncFile(f), f.Close())
	})
}

// syncDir makes the names in one folder of the store durable.
func syncDir(root *os.Root, name string) error {
	d, err := root.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// removeTree is the one deletion of the store: rel and everything below it,
// inside the Root. A link is removed as a link and never followed. Folders get
// their owner write bit back first, or what they hold cannot be deleted. visit
// is walk's.
func removeTree(root *os.Root, rel string, visit func(rel string)) error {
	if fi, err := root.Lstat(rel); err == nil && fi.IsDir() {
		// Best effort: RemoveAll reports what could not be deleted.
		_ = root.Chmod(rel, 0o700)
		if tree, err := root.OpenRoot(rel); err == nil {
			_ = walk(tree, rel, visit, func(parent *os.Root, name string, typ fs.FileMode) error {
				if typ.IsDir() {
					_ = parent.Chmod(name, 0o700)
				}
				return nil
			})
			tree.Close()
		}
	}
	if err := root.RemoveAll(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// versions lists every version in store/. A link where a folder of the layout
// belongs, or one named like it, is an error. Anything else the store did not
// name (a .DS_Store) is passed over.
func versions(root *os.Root) ([][3]string, error) {
	valid := []func(string) bool{
		func(n string) bool { return ValidArch(Arch(n)) },
		ValidName,
		ValidVid,
	}
	var out [][3]string
	var list func(dir string, parts []string) error
	list = func(dir string, parts []string) error {
		ents, err := readDir(root, dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, d := range ents {
			rel := path.Join(dir, d.Name())
			if d.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("toolstore: %s is not a real folder", rel)
			}
			if !valid[len(parts)](d.Name()) {
				continue
			}
			if !d.IsDir() {
				return fmt.Errorf("toolstore: %s is not a real folder", rel)
			}
			next := append(parts[:len(parts):len(parts)], d.Name())
			if len(next) == len(valid) {
				out = append(out, [3]string(next))
			} else if err := list(rel, next); err != nil {
				return err
			}
		}
		return nil
	}
	return out, list(storeDir, nil)
}

func (s *Store) usage(root *os.Root) (int64, error) {
	// The layout is checked first, so a planted link fails the count.
	if _, err := versions(root); err != nil {
		return 0, err
	}
	var total int64
	for _, dir := range []string{storeDir, tmpDir} {
		tree, err := root.OpenRoot(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		err = walk(tree, dir, s.visit, func(parent *os.Root, name string, typ fs.FileMode) error {
			if !typ.IsRegular() {
				return nil
			}
			fi, err := parent.Lstat(name)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			total += fi.Size()
			return nil
		})
		tree.Close()
		if err != nil {
			return 0, err
		}
	}
	return total, nil
}

// freeBytes is the space a normal user can still use on dir's filesystem.
// Statfs field types differ between Linux and macOS, so both go through uint64.
func freeBytes(dir string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("toolstore: statfs %s: %w", dir, err)
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

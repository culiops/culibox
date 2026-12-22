package toolstore

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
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
	// ErrNotFound: the store holds no such version.
	ErrNotFound = errors.New("toolstore: not found")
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

	SourceHost string `json:"source_host"`
	SourcePath string `json:"source_path"` // never with a query string
	Size       int64  `json:"size"`        // of the download
	SHA256     string `json:"sha256"`      // of the download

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
	At   time.Time `json:"at"`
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
type Store struct {
	// Limits are DefaultLimits unless a caller changes them before first use.
	Limits Limits

	mu     sync.Mutex
	dir    string
	now    func() time.Time
	free   func(dir string) (uint64, error)
	rename func(root *os.Root, from, to string) error
}

// Open opens (and creates, 0700) <dataDir>/tools. now may be nil. A damaged or
// newer state.json does not fail Open: State and every change then do.
func Open(dataDir string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	dir, err := filepath.Abs(filepath.Join(dataDir, DirName))
	if err != nil {
		return nil, err
	}
	s := &Store{Limits: DefaultLimits(), dir: dir, now: now, free: freeBytes,
		rename: func(r *os.Root, from, to string) error { return r.Rename(from, to) }}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, d := range []string{storeDir, tmpDir, logsDir} {
		if err := mkdir(root, d); err != nil && !errors.Is(err, fs.ErrExist) {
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
	for _, d := range []string{rel, path.Join(rel, filesDir), path.Join(rel, binDir)} {
		if ok, err := realDirs(root, d); err != nil || !ok {
			return Record{}, false
		}
	}
	b, err := readFile(root, path.Join(rel, recordFile))
	if err != nil {
		return Record{}, false
	}
	var rec Record
	if json.Unmarshal(b, &rec) != nil || rec.Entry != entry || rec.Vid != vid || rec.Arch != Arch(arch) {
		return Record{}, false
	}
	return rec, true
}

// Place puts the finished tree at tmpRel (a folder under tmp/ holding files/
// and bin/) into the store as this version, in one rename, so a box never sees
// half of it. It sets every mode, writes install.json, and refuses a version
// that is already there or one that passes the store's bounds. On an error the
// tree stays in tmp/ for the caller to remove.
func (s *Store) Place(arch, entry, vid, tmpRel string, rec Record) error {
	rel, err := versionRel(arch, entry, vid)
	if err != nil {
		return err
	}
	// Clean removes "..", so a path that names another folder is not equal.
	if tmpRel != path.Clean(tmpRel) || !strings.HasPrefix(tmpRel, tmpDir+"/") {
		return fmt.Errorf("toolstore: %q is not a folder under %s/", tmpRel, tmpDir)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := loadState(root, s.dir); err != nil {
		return err
	}
	for _, d := range []string{tmpRel, path.Join(tmpRel, filesDir), path.Join(tmpRel, binDir)} {
		ok, err := realDirs(root, d)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("toolstore: the staged folder %s is not there", d)
		}
	}
	if _, err := realDirs(root, path.Dir(rel)); err != nil {
		return err
	}
	if _, err := root.Lstat(rel); err == nil {
		return ErrExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	if err := seal(root, tmpRel); err != nil {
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
	if err := s.writeFile(root, path.Join(tmpRel, recordFile), append(b, '\n'), 0o400); err != nil {
		return err
	}
	// The tree is on the disk by now, so there is nothing more to add.
	if err := s.room(root, 0); err != nil {
		return err
	}

	// The parents made here go again if the rename fails.
	var made []string
	for _, d := range []string{path.Dir(path.Dir(rel)), path.Dir(rel)} {
		switch err = mkdir(root, d); {
		case err == nil:
			made = append(made, d)
		case errors.Is(err, fs.ErrExist):
			err = nil
		}
		if err != nil {
			break
		}
	}
	if err == nil {
		err = s.rename(root, tmpRel, rel)
	}
	if err != nil {
		for i := len(made) - 1; i >= 0; i-- {
			_ = root.Remove(made[i])
		}
		return err
	}
	return nil
}

// Remove deletes a version and what state.json says about it. The version
// leaves store/ in one rename before anything is deleted, so a delete that stops
// part way leaves no half tool there. A version that is not there is no error.
func (s *Store) Remove(arch, entry, vid string) error {
	rel, err := versionRel(arch, entry, vid)
	if err != nil {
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
	there, err := realDirs(root, rel)
	if err != nil {
		return err
	}
	// state.json first: it never names a version that is gone.
	a, changed := Arch(arch), false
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
			return err
		}
	}
	if !there {
		return nil
	}
	if err := mkdir(root, tmpDir); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	var id [8]byte
	rand.Read(id[:])
	// No job can have this name: a job's starts with a letter or a digit.
	gone := path.Join(tmpDir, ".del-"+hex.EncodeToString(id[:]))
	if err := s.rename(root, rel, gone); err != nil {
		return err
	}
	// Empty parents go; Remove fails on one that still holds a version.
	_ = root.Remove(path.Dir(rel))
	return removeTree(root, gone)
}

// Sweep removes every version keep does not hold. keep may call the store.
// Anything in store/ that the store did not name is left alone.
func (s *Store) Sweep(keep func(arch, entry, vid string) bool) error {
	all, err := s.sweepList()
	if err != nil {
		return err
	}
	var errs []error
	for _, v := range all {
		if !keep(v[0], v[1], v[2]) {
			errs = append(errs, s.Remove(v[0], v[1], v[2]))
		}
	}
	return errors.Join(errs...)
}

func (s *Store) sweepList() ([][3]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// A newer CuliBox's store may hold versions this one knows nothing about.
	if _, err := loadState(root, s.dir); err != nil {
		return nil, err
	}
	return versions(root)
}

// Usage is the bytes of the files under store/ and tmp/.
func (s *Store) Usage() (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	return usage(root)
}

// Room refuses, with CodeDisk, when need more bytes would take the store past
// its bound or leave less than the floor free on the disk. An install asks
// before the download; Place asks again.
func (s *Store) Room(need int64) error {
	if need < 0 {
		return fmt.Errorf("toolstore: a negative size")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	return s.room(root, need)
}

func (s *Store) room(root *os.Root, need int64) error {
	used, err := usage(root)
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

// VersionDir is a version's host path and its identity, which a box mount is
// checked against (the identity is nil off Linux, where the box VM reads it).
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
	ok, err := realDirs(root, rel)
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return "", nil, ErrNotFound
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

// ClearTmp deletes everything in tmp/: what a job or a removal left behind.
func (s *Store) ClearTmp() error {
	s.mu.Lock()
	defer s.mu.Unlock()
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
		errs = append(errs, removeTree(root, path.Join(tmpDir, d.Name())))
	}
	return errors.Join(errs...)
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

// SetCurrent makes vid the version in use for one processor, and forgets that
// processor's failure.
func (s *Store) SetCurrent(arch, entry, vid string) error {
	return s.change(arch, entry, vid, func(st *InstallState) {
		if st.Current[entry] == nil {
			st.Current[entry] = map[Arch]string{}
		}
		st.Current[entry][Arch(arch)] = vid
		drop(st.Failed, entry, Arch(arch))
	})
}

// SetFailed records that the install of vid for one processor did not work.
func (s *Store) SetFailed(arch, entry, vid, code string) error {
	return s.change(arch, entry, vid, func(st *InstallState) {
		if st.Failed[entry] == nil {
			st.Failed[entry] = map[Arch]Failure{}
		}
		st.Failed[entry][Arch(arch)] = Failure{Vid: vid, Code: code, At: s.now().UTC()}
	})
}

func (s *Store) change(arch, entry, vid string, f func(*InstallState)) error {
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
	f(&st)
	return s.saveState(root, st)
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

// walk calls fn for everything below dir, a folder before its contents, and
// never follows a link. Something that goes away during the walk is skipped: a
// running job writes and deletes in tmp/.
func walk(root *os.Root, dir string, fn func(rel string, typ fs.FileMode) error) error {
	ents, err := readDir(root, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, d := range ents {
		rel := path.Join(dir, d.Name())
		if err := fn(rel, d.Type()); err != nil {
			return err
		}
		if d.IsDir() {
			if err := walk(root, rel, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// seal gives a staged tree the store's modes: folders 0700, files 0500 when
// executable and 0400 otherwise, which drops setuid, setgid and sticky. A link
// stays as it is; anything else does not belong in a tool.
func seal(root *os.Root, dir string) error {
	if err := root.Chmod(dir, 0o700); err != nil {
		return err
	}
	return walk(root, dir, func(rel string, typ fs.FileMode) error {
		switch {
		case typ.IsDir():
			return root.Chmod(rel, 0o700)
		case typ&fs.ModeSymlink != 0:
			return nil
		case typ.IsRegular():
			fi, err := root.Lstat(rel)
			if err != nil {
				return err
			}
			if fi.Mode()&0o111 != 0 {
				return root.Chmod(rel, 0o500)
			}
			return root.Chmod(rel, 0o400)
		}
		return fmt.Errorf("toolstore: %s is not a file, a folder or a link", rel)
	})
}

// removeTree is the one deletion of the store: rel and everything below it,
// inside the Root. A link is removed as a link and never followed. Folders get
// their owner write bit back first, or what they hold cannot be deleted.
func removeTree(root *os.Root, rel string) error {
	if fi, err := root.Lstat(rel); err == nil && fi.IsDir() {
		// Best effort: RemoveAll reports what could not be deleted.
		_ = root.Chmod(rel, 0o700)
		_ = walk(root, rel, func(p string, typ fs.FileMode) error {
			if typ.IsDir() {
				_ = root.Chmod(p, 0o700)
			}
			return nil
		})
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

func usage(root *os.Root) (int64, error) {
	// The layout is checked first, so a planted link fails the count.
	if _, err := versions(root); err != nil {
		return 0, err
	}
	var total int64
	for _, dir := range []string{storeDir, tmpDir} {
		err := walk(root, dir, func(rel string, typ fs.FileMode) error {
			if !typ.IsRegular() {
				return nil
			}
			fi, err := root.Lstat(rel)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			total += fi.Size()
			return nil
		})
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

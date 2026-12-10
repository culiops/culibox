package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
)

const (
	// DirName is the Library's folder under the data root.
	DirName = "library"
	// FileName is the list of added entries, inside DirName. Only CuliBox
	// writes it, and a box never sees it.
	FileName = "library.json"
	// MaxPerKind is how many added entries one kind can hold.
	MaxPerKind = 64

	maxFileBytes = 8 << 20
)

// FormatVersion is the library.json version this build writes and reads. A
// higher one loads nothing and refuses writes (datacompat).
var FormatVersion = 1

var (
	// ErrReserved: an MCP entry may not take a name CuliBox itself uses.
	ErrReserved = errors.New("library: that name is reserved")
	// ErrNameTaken: the kind already has an entry of that name.
	ErrNameTaken = errors.New("library: an entry with that name already exists")
	// ErrTooMany: the kind already holds MaxPerKind added entries.
	ErrTooMany = errors.New("library: too many entries of that kind")
	// ErrShipped: a shipped entry cannot be removed.
	ErrShipped = errors.New("library: a shipped entry cannot be removed")
	// ErrNotFound: there is no such entry, or no such version folder.
	ErrNotFound = errors.New("library: not found")
	// ErrNewerFile: library.json was written by a newer CuliBox. Every error
	// from it is also datacompat.ErrNewer.
	ErrNewerFile = errors.New("library.json was written by a newer CuliBox")
	// ErrCorrupt: library.json exists but cannot be trusted. It is never
	// rewritten; the user fixes or removes it.
	ErrCorrupt = errors.New("library.json is damaged")
)

// newerError is the load error for a file from a newer CuliBox.
type newerError struct{ err error }

func (e newerError) Error() string        { return e.err.Error() }
func (e newerError) Unwrap() error        { return e.err }
func (e newerError) Is(target error) bool { return target == ErrNewerFile }

// AuditFunc is called before each write with the action ("created" or
// "deleted"), the entry and the actor. A failed row aborts the write.
type AuditFunc func(action string, e Entry, actor string) error

type fileFormat struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

// Store is the host-side Library under <data>/library. Shipped entries come
// from the compiled table; added ones from library.json, with one folder per
// version under versions/<kind>/<name>/<commit>/ (files/ and inventory.json).
// Every read and write of that tree goes through an os.Root on <data>/library
// and refuses a symlink anywhere below it.
type Store struct {
	mu           sync.Mutex
	dir          string
	audit        AuditFunc
	now          func() time.Time
	imageServers func() []string
	added        []Entry // sorted by kind, then name
	loadErr      error
}

// Open opens (and creates, 0700) <dataDir>/library and loads library.json. A
// file from a newer CuliBox or a damaged one does not fail Open: the store
// lists the shipped entries only, refuses every write with LoadErr, and leaves
// the file as it is. audit and now may be nil.
func Open(dataDir string, audit AuditFunc, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	s := &Store{dir: filepath.Join(dataDir, DirName), audit: audit, now: now}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(s.dir)
	if err != nil {
		return nil, err
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return nil, fmt.Errorf("library: %s is not a real folder", s.dir)
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	s.added, s.loadErr = s.load(root)
	return s, nil
}

// SetImageServers sets the func that names the MCP servers the box image
// declares; their names are reserved. The default names none.
func (s *Store) SetImageServers(f func() []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.imageServers = f
}

// LoadErr is why writes are refused (ErrNewerFile or ErrCorrupt), or nil.
func (s *Store) LoadErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadErr
}

func (s *Store) load(root *os.Root) ([]Entry, error) {
	file := filepath.Join(s.dir, FileName)
	f, err := root.Open(FileName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %s: %v", ErrCorrupt, file, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil || len(b) > maxFileBytes {
		return nil, fmt.Errorf("%w: %s: unreadable or too large", ErrCorrupt, file)
	}
	// Probe the version before the typed decode: a newer CuliBox may have
	// changed the other fields' types, and that must read as "newer".
	var probe struct{ Version int }
	if json.Unmarshal(b, &probe) == nil && probe.Version > FormatVersion {
		return nil, newerError{datacompat.Newer(file, fmt.Sprintf("version %d, this build understands %d", probe.Version, FormatVersion))}
	}
	corrupt := func(why string) error { return fmt.Errorf("%w: %s: %s", ErrCorrupt, file, why) }
	var ff fileFormat
	if err := json.Unmarshal(b, &ff); err != nil {
		return nil, corrupt(err.Error())
	}
	if ff.Version != FormatVersion {
		return nil, corrupt(fmt.Sprintf("unknown version %d", ff.Version))
	}
	seen := map[[2]string]bool{}
	perKind := map[Kind]int{}
	for _, e := range ff.Entries {
		if err := e.Validate(); err != nil {
			return nil, corrupt(err.Error())
		}
		if e.Origin != OriginAdded {
			return nil, corrupt(fmt.Sprintf("%s %q is not an added entry", e.Kind, e.Name))
		}
		k := [2]string{string(e.Kind), e.Name}
		if seen[k] || (e.Kind == KindMCP && slices.Contains(shippedNames(), e.Name)) {
			return nil, corrupt(fmt.Sprintf("%s %q is listed twice or is reserved", e.Kind, e.Name))
		}
		seen[k] = true
		if perKind[e.Kind]++; perKind[e.Kind] > MaxPerKind {
			return nil, corrupt("too many " + string(e.Kind) + " entries")
		}
	}
	sortEntries(ff.Entries)
	return ff.Entries, nil
}

func sortEntries(es []Entry) {
	sort.SliceStable(es, func(i, j int) bool {
		if es[i].Kind != es[j].Kind {
			return es[i].Kind < es[j].Kind
		}
		return es[i].Name < es[j].Name
	})
}

func shippedNames() []string {
	var out []string
	for _, e := range shipped {
		out = append(out, e.Name)
	}
	return out
}

// List is every entry: the shipped ones in table order, then the added ones
// sorted by kind, then name. The entries are copies.
func (s *Store) List() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := Shipped()
	for _, e := range s.added {
		out = append(out, e.clone())
	}
	return out
}

// Get returns the entry of that kind and name, shipped or added.
func (s *Store) Get(k Kind, name string) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.get(k, name)
}

func (s *Store) get(k Kind, name string) (Entry, bool) {
	for _, e := range Shipped() {
		if e.Kind == k && e.Name == name {
			return e, true
		}
	}
	for _, e := range s.added {
		if e.Kind == k && e.Name == name {
			return e.clone(), true
		}
	}
	return Entry{}, false
}

// Reserved is every name an added MCP entry may not take: the shipped names,
// then the servers the box image declares.
func (s *Store) Reserved() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reserved()
}

func (s *Store) reserved() []string {
	out := shippedNames()
	if s.imageServers != nil {
		img := slices.Clone(s.imageServers())
		sort.Strings(img)
		for _, n := range img {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// Add adds an entry. A skill needs filesDir, a staged folder under the same
// data dir (so the move is a rename), which becomes
// versions/skill/<name>/<commit>/files with inventory.json beside it; an MCP
// entry has none. The audit row is written first, and a failed row aborts
// everything with the staged folder untouched.
func (s *Store) Add(e Entry, filesDir, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	e.Origin = OriginAdded
	if err := e.Validate(); err != nil {
		return err
	}
	switch e.Kind {
	case KindSkill:
		if e.Source.Type != "git" {
			return errors.New("library: an added skill comes from a git source")
		}
		if e.Version.Inventory == nil {
			return errors.New("library: an added skill needs its inventory")
		}
		if filesDir == "" {
			return errors.New("library: an added skill needs its staged files")
		}
	case KindMCP:
		if e.Source.Type != "url" {
			return errors.New("library: an added MCP server comes from a url source")
		}
		if filesDir != "" {
			return errors.New("library: an MCP entry holds no files")
		}
	}
	if e.Kind == KindMCP && slices.Contains(s.reserved(), e.Name) {
		return fmt.Errorf("%w: %s", ErrReserved, e.Name)
	}
	if _, ok := s.get(e.Kind, e.Name); ok {
		return fmt.Errorf("%w: %s %s", ErrNameTaken, e.Kind, e.Name)
	}
	n := 0
	for _, a := range s.added {
		if a.Kind == e.Kind {
			n++
		}
	}
	if n >= MaxPerKind {
		return fmt.Errorf("%w: %s (limit %d)", ErrTooMany, e.Kind, MaxPerKind)
	}
	if e.Kind == KindSkill {
		if err := checkStaged(filesDir); err != nil {
			return err
		}
	}
	e.Added = &Added{At: s.now(), By: actor}
	if s.audit != nil {
		if err := s.audit("created", e, actor); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var undo func()
	if e.Kind == KindSkill {
		if undo, err = s.placeSkill(root, e, filesDir); err != nil {
			return err
		}
	}
	next := append(slices.Clone(s.added), e.clone())
	sortEntries(next)
	if err := s.writeIndex(root, next); err != nil {
		if undo != nil {
			undo()
		}
		return err
	}
	s.added = next
	return nil
}

// Remove removes an added entry and then every version folder of it. Sessions
// read their own copies (Task 10), so no running session reads these folders.
func (s *Store) Remove(k Kind, name, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	for _, sh := range shipped {
		if sh.Kind == k && sh.Name == name {
			return fmt.Errorf("%w: %s", ErrShipped, name)
		}
	}
	idx := slices.IndexFunc(s.added, func(a Entry) bool { return a.Kind == k && a.Name == name })
	if idx < 0 {
		return fmt.Errorf("%w: %s %s", ErrNotFound, k, name)
	}
	e := s.added[idx].clone()
	if s.audit != nil {
		if err := s.audit("deleted", e, actor); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	next := slices.Delete(slices.Clone(s.added), idx, idx+1)
	if err := s.writeIndex(root, next); err != nil {
		return err
	}
	s.added = next
	if err := removeVersions(root, k, name); err != nil {
		return fmt.Errorf("library: removed %s %s but could not delete its files: %w", k, name, err)
	}
	return nil
}

// VersionDir is the files folder of one version of a skill. Every component
// below <data>/library is checked to be a real folder, never a symlink; a
// version that is not there is ErrNotFound.
func (s *Store) VersionDir(k Kind, name, commit string) (string, error) {
	if k != KindSkill {
		return "", fmt.Errorf("%w: a %s has no version folder", ErrNotFound, k)
	}
	if !ValidName(name) || !commitRE.MatchString(commit) {
		return "", errors.New("library: bad entry name or commit")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	rel := path.Join(versionsRel(k, name), commit, "files")
	ok, err := realDirs(root, rel)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%w: %s %s at %s", ErrNotFound, k, name, commit)
	}
	return filepath.Join(s.dir, filepath.FromSlash(rel)), nil
}

func versionsRel(k Kind, name string) string { return path.Join("versions", string(k), name) }

// realDirs reports whether every component of rel exists as a real folder
// under root. A missing component is (false, nil); a symlink or a non-folder
// is an error. Lstat through the Root never follows the last component.
func realDirs(root *os.Root, rel string) (bool, error) {
	cur := ""
	for _, part := range splitPath(rel) {
		cur = path.Join(cur, part)
		st, err := root.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
			return false, fmt.Errorf("library: %s is not a real folder", cur)
		}
	}
	return true, nil
}

func splitPath(rel string) []string {
	var out []string
	for rel != "" && rel != "." {
		var last string
		rel, last = path.Dir(rel), path.Base(rel)
		out = append([]string{last}, out...)
	}
	return out
}

// removeVersions deletes versions/<kind>/<name> and everything in it. The path
// is built from a validated name, and its parents are checked to be real
// folders first; Root.RemoveAll never leaves the Library folder.
func removeVersions(root *os.Root, k Kind, name string) error {
	rel := versionsRel(k, name)
	if _, err := realDirs(root, path.Dir(rel)); err != nil {
		return err
	}
	if err := root.RemoveAll(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// checkStaged refuses a staged folder that is not a real folder or holds
// anything but real folders and regular files. It reads only.
func checkStaged(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("library: staged folder: %w", err)
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return errors.New("library: the staged files are not a real folder")
	}
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if t := d.Type(); !t.IsRegular() && !t.IsDir() {
			return fmt.Errorf("library: the staged files hold something that is not a file or folder: %s", p)
		}
		return nil
	})
}

// placeSkill moves the staged folder to versions/skill/<name>/<commit>/files,
// sets the modes, and writes inventory.json. The folder of this name can only
// be an orphan (the entry did not exist), so it is cleared first. undo puts
// the staged folder back and clears what was made.
func (s *Store) placeSkill(root *os.Root, e Entry, filesDir string) (undo func(), err error) {
	if err := removeVersions(root, KindSkill, e.Name); err != nil {
		return nil, err
	}
	rel := path.Join(versionsRel(KindSkill, e.Name), e.Version.Commit)
	if err := root.MkdirAll(rel, 0o700); err != nil {
		return nil, err
	}
	if ok, err := realDirs(root, rel); err != nil || !ok {
		_ = removeVersions(root, KindSkill, e.Name)
		if err == nil {
			err = errors.New("library: the version folder vanished")
		}
		return nil, err
	}
	moved := false
	undo = func() {
		if moved {
			_ = os.Rename(filepath.Join(s.dir, filepath.FromSlash(rel), "files"), filesDir)
		}
		_ = removeVersions(root, KindSkill, e.Name)
	}
	if err := os.Rename(filesDir, filepath.Join(s.dir, filepath.FromSlash(rel), "files")); err != nil {
		undo()
		return nil, fmt.Errorf("library: moving the staged files in: %w", err)
	}
	moved = true
	if err := setModes(root, path.Join(rel, "files")); err != nil {
		undo()
		return nil, err
	}
	b, err := json.Marshal(e.Version.Inventory)
	if err != nil {
		undo()
		return nil, err
	}
	if err := writeFile(root, path.Join(rel, "inventory.json"), append(b, '\n')); err != nil {
		undo()
		return nil, err
	}
	return undo, nil
}

// setModes makes every folder 0700 and every file 0600, or 0700 when it was
// executable, walking through the Root and refusing anything else.
func setModes(root *os.Root, rel string) error {
	if err := root.Chmod(rel, 0o700); err != nil {
		return err
	}
	d, err := root.Open(rel)
	if err != nil {
		return err
	}
	ents, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return err
	}
	for _, ent := range ents {
		p := path.Join(rel, ent.Name())
		switch t := ent.Type(); {
		case t.IsDir():
			if err := setModes(root, p); err != nil {
				return err
			}
		case t.IsRegular():
			st, err := root.Lstat(p)
			if err != nil {
				return err
			}
			mode := fs.FileMode(0o600)
			if st.Mode()&0o111 != 0 {
				mode = 0o700
			}
			if err := root.Chmod(p, mode); err != nil {
				return err
			}
		default:
			return fmt.Errorf("library: %s is not a file or folder", p)
		}
	}
	return nil
}

func (s *Store) writeIndex(root *os.Root, entries []Entry) error {
	if entries == nil {
		entries = []Entry{}
	}
	b, err := json.Marshal(fileFormat{Version: FormatVersion, Entries: entries})
	if err != nil {
		return err
	}
	return writeFile(root, FileName, append(b, '\n'))
}

// writeFile writes name (a slash path under root) by temp file and rename, the
// temp file created exclusively so a planted link is never followed.
func writeFile(root *os.Root, name string, b []byte) error {
	tmp := fmt.Sprintf("%s.tmp.%d", name, os.Getpid())
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

// clone is a deep copy of e.
func (e Entry) clone() Entry {
	e.Source.Args = slices.Clone(e.Source.Args)
	if e.Source.Follows != nil {
		f := *e.Source.Follows
		e.Source.Follows = &f
	}
	e.Version = e.Version.clone()
	if e.Previous != nil {
		p := e.Previous.clone()
		e.Previous = &p
	}
	e.Needs.Hosts = slices.Clone(e.Needs.Hosts)
	if e.Needs.Vars != nil {
		vars := make([]VarMap, len(e.Needs.Vars))
		for i, v := range e.Needs.Vars {
			v.From = slices.Clone(v.From)
			vars[i] = v
		}
		e.Needs.Vars = vars
	}
	if e.Added != nil {
		a := *e.Added
		e.Added = &a
	}
	if e.Update != nil {
		u := *e.Update
		e.Update = &u
	}
	return e
}

func (v Version) clone() Version {
	if v.Inventory != nil {
		inv := *v.Inventory
		inv.Files = slices.Clone(inv.Files)
		inv.Scripts = slices.Clone(inv.Scripts)
		inv.Extra = slices.Clone(inv.Extra)
		v.Inventory = &inv
	}
	return v
}

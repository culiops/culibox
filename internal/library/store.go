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
	"strings"
	"sync"
	"syscall"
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
	// maxPlugins is how many added plugins the Library holds: 16 plugins of
	// 16 MiB keep a session's copy at 256 MiB, as 64 skills of 4 MiB do.
	maxPlugins = 16

	maxFileBytes = 8 << 20
)

// FormatVersion is the highest library.json version this build reads. A higher
// one loads nothing and refuses writes (datacompat). Version 2 adds the bearer
// sign-in of a remote MCP entry (Needs.Auth). Version 3 adds the token recipe
// (Needs.Recipe). Version 4 adds the plugin kind. Version 5 adds the "host"
// source of a skill or plugin copied from this machine. Version 6 adds the
// folder kind. Version 7 adds the tool kind. The file is written as version 7
// only while a row is a tool, as version 6 only while a row is a folder,
// as version 5 only while a row has a host source, as version 4 only while a row
// is a plugin, as version 3 only while a row carries
// a recipe, as version 2 only while a row carries an auth, and as version 1
// otherwise, so a file with none of them stays readable by a build that knows
// only version 1. An older build reads a newer version as "newer", never as
// "damaged", and never rewrites the file without the plugin or the recipe.
var FormatVersion = 7

// maxPerKind is how many added entries kind k can hold.
func maxPerKind(k Kind) int {
	switch k {
	case KindPlugin:
		return maxPlugins
	case KindApp:
		return 0 // an app is never added
	case KindMCP, KindSkill, KindFolder, KindTool:
		return MaxPerKind
	}
	return 0 // a kind this build does not know holds nothing
}

var (
	// ErrReserved: an MCP entry or a plugin may not take a name CuliBox itself uses.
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
	// ErrIndexTooLarge: the change would make library.json larger than load
	// reads (maxFileBytes). Nothing is written, so the file on disk stays the
	// one that loads; the change is refused instead of making the store damaged.
	ErrIndexTooLarge = errors.New("library: the change would make library.json too large")
	// ErrListNotRead: library.json is on the disk and this run has not read it: it
	// was put back, or came, after the start. Writing would lose what it names.
	ErrListNotRead = errors.New(ListNotReadText)
)

// newerError is the load error for a file from a newer CuliBox.
type newerError struct{ err error }

func (e newerError) Error() string        { return e.err.Error() }
func (e newerError) Unwrap() error        { return e.err }
func (e newerError) Is(target error) bool { return target == ErrNewerFile }

// AuditFunc is called before each write with the action ("created" or
// "deleted"), the entry and the actor. A failed row aborts the write.
type AuditFunc func(action string, e Entry, actor string) error

// fileFormat keeps each row as raw JSON so a row this build leaves out is
// written back exactly as it was read.
type fileFormat struct {
	Version int               `json:"version"`
	Entries []json.RawMessage `json:"entries"`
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
	catalog      []Entry              // built once by SetCatalog; read-only
	logf         func(string, ...any) // SetLogf; nil logs nothing
	added        []Entry              // sorted by kind, then name
	kept         []json.RawMessage    // rows left out of added, written back untouched
	leftOut      []string
	loadErr      error
	listed       bool // library.json was read or written by this run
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
	s.added, s.kept, s.leftOut, s.loadErr = s.load(root)
	return s, nil
}

// SetImageServers sets the func that names the MCP servers the box image
// declares; their names are reserved. The default names none.
func (s *Store) SetImageServers(f func() []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.imageServers = f
}

// CatalogApp is one app of the catalog shipped inside CuliBox, as the Library
// lists it. The catalog package (internal/apps/catalog) is not imported here:
// the wiring in cmd/culibox turns its apps into these.
type CatalogApp struct {
	Name, Summary, Version string
}

// SetCatalog sets the func that lists the apps shipped inside CuliBox. Each is
// listed as a read-only entry of kind app, source builtin, origin shipped (it
// cannot be removed). A row whose name or shape no entry may have is left out.
// The func is called once, here: the catalog does not change at run time. The
// default (nil) lists no app.
func (s *Store) SetCatalog(f func() []CatalogApp) {
	var entries []Entry
	if f != nil {
		for _, a := range f() {
			e := Entry{Name: a.Name, Kind: KindApp, Origin: OriginShipped, Description: a.Summary,
				Source: Source{Type: SourceBuiltin}, Version: Version{Label: a.Version}}
			if e.Validate() == nil {
				entries = append(entries, e)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.catalog = entries
}

// SetLogf sets where the store logs what it cannot return to its caller: a
// switch that is done but could not delete the version folders nothing uses
// any more. The default (nil) logs nothing.
func (s *Store) SetLogf(f func(string, ...any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logf = f
}

// LoadErr is why writes are refused (ErrNewerFile or ErrCorrupt), or nil.
func (s *Store) LoadErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadErr
}

// LeftOut says, one line each, which rows of library.json this build did not
// load and why. They stay in the file. It also holds one line for each row
// whose update bookkeeping was damaged (sanitizeUpdate): that row is not left
// out, it loads without the damaged part, and the damage is gone from the
// file at the next write.
func (s *Store) LeftOut() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.leftOut)
}

// load reads library.json, and sets listed when it did: a second look at the disk
// could find what load did not read.
func (s *Store) load(root *os.Root) (entries []Entry, kept []json.RawMessage, leftOut []string, err error) {
	file := filepath.Join(s.dir, FileName)
	f, err := root.Open(FileName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// A link to nothing is a list that is gone, not one never made.
			if _, lerr := root.Lstat(FileName); errors.Is(lerr, fs.ErrNotExist) {
				return nil, nil, nil, nil
			}
		}
		return nil, nil, nil, fmt.Errorf("%w: %s: %v", ErrCorrupt, file, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil || len(b) > maxFileBytes {
		return nil, nil, nil, fmt.Errorf("%w: %s: unreadable or too large", ErrCorrupt, file)
	}
	// Probe the version before the typed decode: a newer CuliBox may have
	// changed the other fields' types, and that must read as "newer".
	var probe struct{ Version int }
	if json.Unmarshal(b, &probe) == nil && probe.Version > FormatVersion {
		return nil, nil, nil, newerError{datacompat.Newer(file, fmt.Sprintf("version %d, this build understands %d", probe.Version, FormatVersion))}
	}
	corrupt := func(why string) error { return fmt.Errorf("%w: %s: %s", ErrCorrupt, file, why) }
	var ff fileFormat
	if err := json.Unmarshal(b, &ff); err != nil {
		return nil, nil, nil, corrupt(err.Error())
	}
	if ff.Version < 1 || ff.Version > FormatVersion {
		return nil, nil, nil, corrupt(fmt.Sprintf("unknown version %d", ff.Version))
	}
	seen := map[[2]string]bool{}
	perKind := map[Kind]int{}
	for _, raw := range ff.Entries {
		e, updateDropped, err := decodeRow(raw)
		if err != nil {
			return nil, nil, nil, corrupt(err.Error())
		}
		if err := e.Validate(); err != nil {
			return nil, nil, nil, corrupt(err.Error())
		}
		if e.Origin != OriginAdded {
			return nil, nil, nil, corrupt(fmt.Sprintf("%s %q is not an added entry", e.Kind, e.Name))
		}
		if e.Kind == KindMCP && slices.Contains(shippedNames(), e.Name) || e.Kind == KindPlugin && !pluginNameOK(e.Name) ||
			e.Kind == KindTool && shippedToolName(e.Name) {
			// A later CuliBox started to use this name (for a plugin: the one
			// a session's Library skills come in, #453). The row is not loaded
			// and not dropped: it stays in the file for the user to sort out.
			kept = append(kept, raw)
			leftOut = append(leftOut, e.Name+" is now a name CuliBox uses")
			continue
		}
		k := [2]string{string(e.Kind), e.Name}
		if seen[k] {
			return nil, nil, nil, corrupt(fmt.Sprintf("%s %q is listed twice", e.Kind, e.Name))
		}
		seen[k] = true
		if perKind[e.Kind]++; perKind[e.Kind] > maxPerKind(e.Kind) {
			return nil, nil, nil, corrupt("too many " + string(e.Kind) + " entries")
		}
		var damaged string
		if e, damaged = sanitizeUpdate(e); damaged == "" && updateDropped {
			damaged = updateDamagedLine(e.Name)
		}
		if damaged != "" {
			leftOut = append(leftOut, damaged)
		}
		entries = append(entries, e)
	}
	sortEntries(entries)
	s.listed = true
	return entries, kept, leftOut, nil
}

// decodeRow decodes one row of library.json. The bookkeeping slice 1c adds
// never makes the file damaged: an update member that does not decode (a
// member of the wrong JSON type, a date that does not parse), and a seen or
// since date of the version or the previous version that does not decode,
// are dropped (an update member whose only fault is its gone_since date
// loses that date alone), the row loads without them (a version without
// seen or since reads as a 1a row's: SeenOf falls back to the add time),
// and updateDropped says so: the bookkeeping starts again (a wait restarts,
// which fails closed) and the store stays writable. Any other decode error
// is the row's, as slice 1a treats it (ErrCorrupt for the file).
func decodeRow(raw json.RawMessage) (e Entry, updateDropped bool, err error) {
	if err = json.Unmarshal(raw, &e); err == nil {
		return e, false, nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return Entry{}, false, err
	}
	found := false
	// encoding/json matches a member name to the field in any case.
	for k, v := range m {
		switch strings.ToLower(k) {
		case "update":
			var u Update
			if json.Unmarshal(v, &u) == nil {
				continue
			}
			found = true
			// A gone_since that does not decode goes alone: the pending
			// "not there" answer is forgotten, the next one marks again.
			var um map[string]json.RawMessage
			if json.Unmarshal(v, &um) == nil {
				for uk, uv := range um {
					var at time.Time
					if strings.ToLower(uk) == "gone_since" && json.Unmarshal(uv, &at) != nil {
						delete(um, uk)
					}
				}
				if b, merr := json.Marshal(um); merr == nil && json.Unmarshal(b, &u) == nil {
					m[k] = b
					continue
				}
			}
			delete(m, k)
		case "version", "previous":
			var vm map[string]json.RawMessage
			if json.Unmarshal(v, &vm) != nil {
				continue // slice 1a's damage
			}
			cut := false
			for vk, vv := range vm {
				if lk := strings.ToLower(vk); lk == "seen" || lk == "since" {
					var at time.Time
					if json.Unmarshal(vv, &at) != nil {
						delete(vm, vk)
						cut = true
					}
				}
			}
			if cut {
				b, merr := json.Marshal(vm)
				if merr != nil {
					return Entry{}, false, err
				}
				m[k] = b
				found = true
			}
		}
	}
	if !found {
		return Entry{}, false, err
	}
	b, merr := json.Marshal(m)
	var again Entry
	if merr != nil || json.Unmarshal(b, &again) != nil {
		return Entry{}, false, err
	}
	return again, true, nil
}

// updateDamagedLine is the LeftOut line of a row whose update bookkeeping
// was dropped or repaired at load.
func updateDamagedLine(name string) string {
	return name + ": update bookkeeping was damaged and starts again"
}

// badSighting is a sighting that cannot be read: a commit that is not a full
// commit id, or, for a tag-line follower, a tag that is not a release name.
func badSighting(mode string, sg Sighting) bool {
	return !commitRE.MatchString(sg.Commit) || (mode == followTags && !releaseTagRE.MatchString(sg.Tag))
}

// sanitizeUpdate drops the update bookkeeping of e that cannot be trusted, so
// it starts again: a wait restarts, which fails closed. It never makes the
// store read-only: only damage of the fields slice 1a validates does. The
// whole Update goes when a commit in it is not a full commit id, when Ready
// has no inventory or is not the candidate, or when it holds more than
// MaxSightings sightings, or a ReadyHead that is not a full commit id; a
// sighting with a bad commit (or, on a tag line, a tag that is not a release
// name) goes alone; a Previous
// with a bad commit goes. A GoneSince is kept as it is (a date that does not
// decode is dropped alone at decode, and Decide starts a mark ahead of the
// clock again). The second result is the LeftOut line, or "".
func sanitizeUpdate(e Entry) (Entry, string) {
	changed := false
	if e.Previous != nil && !commitRE.MatchString(e.Previous.Commit) {
		e.Previous = nil
		changed = true
	}
	if u := e.Update; u != nil {
		bad := (u.Candidate != "" && !commitRE.MatchString(u.Candidate)) ||
			(u.WentBackFrom != "" && !commitRE.MatchString(u.WentBackFrom)) ||
			(u.ReadyHead != "" && !commitRE.MatchString(u.ReadyHead)) ||
			len(u.Sightings) > MaxSightings
		if r := u.Ready; r != nil {
			bad = bad || !commitRE.MatchString(r.Commit) || r.Inventory == nil || r.Commit != u.Candidate
		}
		if bad {
			e.Update = nil
			changed = true
		} else if mode, _ := FollowsOf(e); slices.ContainsFunc(u.Sightings, func(sg Sighting) bool { return badSighting(mode, sg) }) {
			// Do not write through the pointer: it came from the decode.
			c := *u
			c.Sightings = slices.DeleteFunc(slices.Clone(u.Sightings), func(sg Sighting) bool { return badSighting(mode, sg) })
			if len(c.Sightings) == 0 {
				c.Sightings = nil
			}
			e.Update = &c
			changed = true
		}
	}
	if !changed {
		return e, ""
	}
	return e, updateDamagedLine(e.Name)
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

// List is every entry: the shipped ones in table order, then the catalog's
// apps (read-only, see SetCatalog), then the added ones sorted by kind, then
// name. The entries are copies.
func (s *Store) List() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := Shipped()
	for _, e := range s.catalog {
		out = append(out, e.clone())
	}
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
	for _, e := range s.catalog {
		if e.Kind == k && e.Name == name {
			return e.clone(), true
		}
	}
	for _, e := range s.added {
		if e.Kind == k && e.Name == name {
			return e.clone(), true
		}
	}
	return Entry{}, false
}

// keptRow reports whether library.json has a row of that kind and name that this
// build did not load. The name is taken: what belongs to it may be on the disk.
func (s *Store) keptRow(k Kind, name string) bool {
	return slices.ContainsFunc(s.kept, func(raw json.RawMessage) bool {
		var r struct {
			Kind Kind   `json:"kind"`
			Name string `json:"name"`
		}
		return json.Unmarshal(raw, &r) == nil && r.Kind == k && r.Name == name
	})
}

// toolRowKept reports that library.json has a tool of that name which was not
// loaded, because CuliBox ships the name: the store's files are that row's.
func (s *Store) toolRowKept(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keptRow(KindTool, name)
}

// vacant is nil when an entry of that kind and name can be added. Without a list
// that was read, or for a name in a row that was not, "there is none" means nothing.
func (s *Store) vacant(k Kind, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writableLocked(); err != nil {
		return err
	}
	if _, ok := s.get(k, name); ok || s.keptRow(k, name) {
		return fmt.Errorf("%w: %s %s", ErrNameTaken, k, name)
	}
	return nil
}

// failedRow writes a second row, action, after the row of a change to a tool that
// then did not happen, and returns err. For the other kinds the first row stands
// alone, as before.
func (s *Store) failedRow(action string, e Entry, actor string, err error) error {
	if e.Kind == KindTool && s.audit != nil {
		if aerr := s.audit(action, e, actor); aerr != nil {
			return errors.Join(err, aerr)
		}
	}
	return err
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

// Add adds an entry. A skill or a plugin needs filesDir, a staged folder under
// the same data dir (so the move is a rename), which becomes
// versions/<kind>/<name>/<commit>/files with inventory.json beside it; an MCP
// entry has none. The audit row is written first, and a failed row aborts
// everything with the staged folder untouched.
func (s *Store) Add(e Entry, filesDir, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writableLocked(); err != nil {
		return err
	}
	e.Origin = OriginAdded
	if err := e.Validate(); err != nil {
		return err
	}
	switch e.Kind {
	case KindSkill:
		if e.Source.Type != "git" && e.Source.Type != SourceHost {
			return errors.New("library: an added skill comes from a git source or this machine")
		}
		if e.Version.Inventory == nil {
			return errors.New("library: an added skill needs its inventory")
		}
		if filesDir == "" {
			return errors.New("library: an added skill needs its staged files")
		}
	case KindPlugin:
		if e.Source.Type != "git" && e.Source.Type != SourceHost {
			return errors.New("library: an added plugin comes from a git source or this machine")
		}
		if e.Version.Inventory == nil {
			return errors.New("library: an added plugin needs its inventory")
		}
		if filesDir == "" {
			return errors.New("library: an added plugin needs its staged files")
		}
	case KindMCP:
		if e.Source.Type != "url" && e.Source.Type != SourceTool {
			return errors.New("library: an added MCP server comes from a url source or runs from a tool")
		}
		if filesDir != "" {
			return errors.New("library: an MCP entry holds no files")
		}
	case KindFolder:
		if filesDir != "" {
			return errors.New("library: a folder entry holds no files: boxes read the folder itself")
		}
	case KindTool:
		if filesDir != "" {
			return errors.New("library: a tool entry holds no files: its programs are in the tool store")
		}
	case KindApp:
		// Validate refuses an added app above; this arm keeps the switch
		// explicit for every kind: an app comes from the catalog, never an Add.
		return errors.New("library: an app is shipped with CuliBox, it is never added")
	}
	if e.Kind == KindMCP && slices.Contains(s.reserved(), e.Name) || e.Kind == KindPlugin && !pluginNameOK(e.Name) {
		return fmt.Errorf("%w: %s", ErrReserved, e.Name)
	}
	if _, ok := s.get(e.Kind, e.Name); ok || s.keptRow(e.Kind, e.Name) {
		return fmt.Errorf("%w: %s %s", ErrNameTaken, e.Kind, e.Name)
	}
	n := 0
	for _, a := range s.added {
		if a.Kind == e.Kind {
			n++
		}
	}
	if limit := maxPerKind(e.Kind); n >= limit {
		return fmt.Errorf("%w: %s (limit %d)", ErrTooMany, e.Kind, limit)
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var stagedRel string
	hasFiles := e.Kind == KindSkill || e.Kind == KindPlugin
	if hasFiles {
		if stagedRel, err = s.stagedRel(filesDir); err != nil {
			return err
		}
		if err := checkStaged(root, stagedRel); err != nil {
			return err
		}
	}
	e.Added = &Added{At: s.now(), By: actor}
	if e.Source.Type == "git" {
		e.Version.Seen, e.Version.Since = e.Added.At, e.Added.At
	}
	if s.audit != nil {
		if err := s.audit("created", e, actor); err != nil {
			return err
		}
	}
	e.FromHost = false
	var undo func()
	if hasFiles {
		if undo, err = s.placeVersion(root, e, stagedRel); err != nil {
			return err
		}
	}
	next := append(slices.Clone(s.added), e.clone())
	sortEntries(next)
	if err := s.writeIndex(root, next); err != nil {
		if undo != nil {
			undo()
		}
		return s.failedRow("create_failed", e, actor, err)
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
	for _, sh := range Shipped() {
		if sh.Kind == k && sh.Name == name {
			return fmt.Errorf("%w: %s", ErrShipped, name)
		}
	}
	for _, ca := range s.catalog {
		if ca.Kind == k && ca.Name == name {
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
		return s.failedRow("delete_failed", e, actor, err)
	}
	defer root.Close()
	next := slices.Delete(slices.Clone(s.added), idx, idx+1)
	if err := s.writeIndex(root, next); err != nil {
		return s.failedRow("delete_failed", e, actor, err)
	}
	s.added = next
	if err := removeVersions(root, k, name); err != nil {
		return fmt.Errorf("library: removed %s %s but could not delete its files: %w", k, name, err)
	}
	return nil
}

// VersionDir is the files folder of one version of a skill or a plugin. Every component
// below <data>/library is checked to be a real folder, never a symlink; a
// version that is not there is ErrNotFound.
func (s *Store) VersionDir(k Kind, name, commit string) (string, error) {
	if k != KindSkill && k != KindPlugin {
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
	return removeRel(root, rel)
}

// removeRel is the one deletion of the store: rel and everything below it,
// inside the Root. A link at rel is removed as a link and never followed.
func removeRel(root *os.Root, rel string) error {
	if err := root.RemoveAll(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// stagedRel is where filesDir is under <data>/library, as a slash path. A
// staged folder must be inside the Library folder (Task 10 stages under
// staging/, the fetch under tmp/), so that every step below goes through the
// Root; one outside it, or inside versions/, is refused with nothing touched.
func (s *Store) stagedRel(filesDir string) (string, error) {
	abs, err := filepath.Abs(filesDir)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(s.dir, abs)
	if err != nil || filepath.IsAbs(rel) || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("library: the staged files must be inside %s", s.dir)
	}
	rel = filepath.ToSlash(rel)
	if top := splitPath(rel)[0]; top == "versions" || top == FileName {
		return "", fmt.Errorf("library: the staged files cannot be inside %s", top)
	}
	return rel, nil
}

// checkStaged refuses a staged folder that is not a real folder, or that holds
// anything but real folders and regular files with one link each (a symlink, a
// hard link, a device, a pipe). It reads only, through the Root, and opens
// nothing but folders.
func checkStaged(root *os.Root, rel string) error {
	ok, err := realDirs(root, rel)
	if err != nil {
		return fmt.Errorf("library: the staged files: %w", err)
	}
	if !ok {
		return errors.New("library: the staged files are not there")
	}
	return checkStagedDir(root, rel)
}

func checkStagedDir(root *os.Root, rel string) error {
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
			if err := checkStagedDir(root, p); err != nil {
				return err
			}
		case t.IsRegular():
			st, err := root.Lstat(p)
			if err != nil {
				return err
			}
			if sys, ok := st.Sys().(*syscall.Stat_t); ok && uint64(sys.Nlink) > 1 {
				return fmt.Errorf("library: the staged files hold a hard link: %s", p)
			}
		default:
			return fmt.Errorf("library: the staged files hold something that is not a file or folder: %s", p)
		}
	}
	return nil
}

// placeVersion moves the staged folder to
// versions/<kind>/<name>/<commit>/files (kind is skill or plugin), sets the
// modes, and writes inventory.json. The folder of this name can only be an
// orphan (the entry did not exist), so it is cleared first; no other entry's
// folder is touched. undo puts the staged folder back and clears what was
// made.
func (s *Store) placeVersion(root *os.Root, e Entry, stagedRel string) (undo func(), err error) {
	if err := removeVersions(root, e.Kind, e.Name); err != nil {
		return nil, err
	}
	in, err := moveIn(root, path.Join(versionsRel(e.Kind, e.Name), e.Version.Commit), stagedRel, e.Version.Inventory)
	if err != nil {
		_ = removeVersions(root, e.Kind, e.Name)
		return nil, err
	}
	return func() {
		in()
		_ = removeVersions(root, e.Kind, e.Name)
	}, nil
}

// moveIn makes the version folder rel (versions/<kind>/<name>/<commit>, which
// must not exist yet), moves the staged folder to rel/files, sets the modes,
// and writes rel/inventory.json. On an error it puts the staged folder back
// and removes rel; undo does the same later. It touches no other version
// folder. Shared by Add (placeVersion) and PlaceVersion.
func moveIn(root *os.Root, rel, stagedRel string, inv *Inventory) (undo func(), err error) {
	if err := root.MkdirAll(rel, 0o700); err != nil {
		return nil, err
	}
	moved := false
	undo = func() {
		if moved {
			_ = root.Rename(path.Join(rel, "files"), stagedRel)
		}
		_ = removeVersionDir(root, rel)
	}
	if ok, err := realDirs(root, rel); err != nil || !ok {
		undo()
		if err == nil {
			err = errors.New("library: the version folder vanished")
		}
		return nil, err
	}
	if err := root.Rename(stagedRel, path.Join(rel, "files")); err != nil {
		undo()
		return nil, fmt.Errorf("library: moving the staged files in: %w", err)
	}
	moved = true
	if err := setModes(root, path.Join(rel, "files")); err != nil {
		undo()
		return nil, err
	}
	if err := writeInventory(root, rel, inv); err != nil {
		undo()
		return nil, err
	}
	return undo, nil
}

// writeInventory writes rel/inventory.json.
func writeInventory(root *os.Root, rel string, inv *Inventory) error {
	b, err := json.Marshal(inv)
	if err != nil {
		return err
	}
	return writeFile(root, path.Join(rel, "inventory.json"), append(b, '\n'))
}

// removeVersionDir removes one version folder (versions/<kind>/<name>/<commit>)
// after checking its parents are real folders, so the removal never passes a
// link.
func removeVersionDir(root *os.Root, rel string) error {
	if _, err := realDirs(root, path.Dir(rel)); err != nil {
		return err
	}
	return removeRel(root, rel)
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
	rows := make([]json.RawMessage, 0, len(entries)+len(s.kept))
	for _, e := range entries {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		rows = append(rows, b)
	}
	rows = append(rows, s.kept...)
	version := 1
	if slices.ContainsFunc(rows, rowHasAuth) {
		version = 2
	}
	if slices.ContainsFunc(rows, rowHasRecipe) {
		version = 3
	}
	if slices.ContainsFunc(rows, rowIsPlugin) {
		version = 4
	}
	if slices.ContainsFunc(rows, rowIsHost) {
		version = 5
	}
	if slices.ContainsFunc(rows, rowIsFolder) {
		version = 6
	}
	if slices.ContainsFunc(rows, rowIsTool) {
		version = 7
	}
	b, err := json.Marshal(fileFormat{Version: version, Entries: rows})
	if err != nil {
		return err
	}
	b = append(b, '\n')
	// load refuses a file over maxFileBytes as damaged, which would hide every
	// entry: such a file is never written, whatever field made it so big.
	if len(b) > maxFileBytes {
		return ErrIndexTooLarge
	}
	// Asked again: it can have come since the change began.
	if err := s.writableLocked(); err != nil {
		return err
	}
	if err := writeFile(root, FileName, b); err != nil {
		return err
	}
	s.listed = true
	return nil
}

// hasList reports whether library.json is on the disk and this run knows what it
// says. Without that, an entry that is not here may be in a file somebody moved
// aside to repair it.
func (s *Store) hasList() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hasListLocked()
}

func (s *Store) hasListLocked() bool { return s.listed && s.fileThere() }

// fileThere reports whether something is at library.json's place, a link too.
func (s *Store) fileThere() bool {
	_, err := os.Lstat(filepath.Join(s.dir, FileName))
	return err == nil
}

// writableLocked is why library.json must not be written now, or nil: it did not
// load, or it is there and this run neither read nor wrote it. No file at all is a
// new library, and the first write makes the file this run's own.
func (s *Store) writableLocked() error {
	if s.loadErr != nil {
		return s.loadErr
	}
	if !s.listed && s.fileThere() {
		return ErrListNotRead
	}
	return nil
}

// rowHasAuth reports whether a row of the file carries an auth: an entry this
// build marshalled, or a kept row it did not load. A version 1 reader would
// call a file with such a row damaged, so the file is then written as 2.
func rowHasAuth(raw json.RawMessage) bool {
	var r struct {
		Needs struct {
			Auth string `json:"auth"`
		} `json:"needs"`
	}
	return json.Unmarshal(raw, &r) == nil && r.Needs.Auth != ""
}

// rowHasRecipe reports whether a row of the file carries a token recipe: an
// entry this build marshalled, or a kept row it did not load. An older reader
// would ignore the recipe and drop it on its next write, so the file is then
// written as 3, which that reader refuses as newer.
func rowHasRecipe(raw json.RawMessage) bool {
	var r struct {
		Needs struct {
			Recipe json.RawMessage `json:"recipe"`
		} `json:"needs"`
	}
	return json.Unmarshal(raw, &r) == nil && len(r.Needs.Recipe) > 0 && string(r.Needs.Recipe) != "null"
}

// rowIsPlugin reports whether a row of the file is a plugin: an entry this
// build marshalled, or a kept row it did not load. A build before slice 2 would
// not know the kind, so the file is then written as 4, which that reader
// refuses as newer.
func rowIsPlugin(raw json.RawMessage) bool {
	var r struct {
		Kind Kind `json:"kind"`
	}
	return json.Unmarshal(raw, &r) == nil && r.Kind == KindPlugin
}

// rowIsHost reports whether a row of the file has a host source: an entry this
// build marshalled, or a kept row it did not load. A build before Part B would
// refuse the source, so the file is then written as 5, which that reader
// refuses as newer.
func rowIsHost(raw json.RawMessage) bool {
	var r struct {
		Source struct {
			Type string `json:"type"`
		} `json:"source"`
	}
	return json.Unmarshal(raw, &r) == nil && r.Source.Type == SourceHost
}

// rowIsFolder reports whether a row of the file is a folder of programs: an
// entry this build marshalled, or a kept row it did not load. An older build
// would not know the kind, so the file is then written as 6, which that reader
// refuses as newer.
func rowIsFolder(raw json.RawMessage) bool {
	var r struct {
		Kind Kind `json:"kind"`
	}
	return json.Unmarshal(raw, &r) == nil && r.Kind == KindFolder
}

// rowIsTool reports whether a row of the file is a tool or an MCP server that runs
// from one: an entry this build marshalled, or a kept row it did not load. An older
// build would not know the kind or the source, so the file is then written as 7,
// which that reader refuses as newer.
func rowIsTool(raw json.RawMessage) bool {
	var r struct {
		Kind   Kind `json:"kind"`
		Source struct {
			Type string `json:"type"`
		} `json:"source"`
	}
	return json.Unmarshal(raw, &r) == nil && (r.Kind == KindTool || r.Source.Type == SourceTool)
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
	e.Needs.LeaveOut = slices.Clone(e.Needs.LeaveOut)
	if e.Needs.Recipe != nil {
		r := e.Needs.Recipe.Clone()
		e.Needs.Recipe = &r
	}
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
		if u.Ready != nil {
			r := u.Ready.clone()
			u.Ready = &r
		}
		u.Sightings = slices.Clone(u.Sightings)
		e.Update = &u
	}
	if e.Facts != nil {
		f := *e.Facts
		f.BoxHas = slices.Clone(f.BoxHas)
		e.Facts = &f
	}
	if e.Tool != nil {
		t := e.Tool.clone()
		e.Tool = &t
	}
	return e
}

func (v Version) clone() Version {
	if v.Inventory != nil {
		inv := *v.Inventory
		inv.Files = slices.Clone(inv.Files)
		inv.Scripts = slices.Clone(inv.Scripts)
		inv.Extra = slices.Clone(inv.Extra)
		inv.Plugin = inv.Plugin.clone()
		v.Inventory = &inv
	}
	return v
}

// SweepVersions removes version folders no loaded entry references: a
// versions/<kind>/<name> of no entry, a commit folder that is not one of the
// entry's live versions (liveCommits: current, previous and the stored
// candidate), and a link or file where a folder belongs (removed as itself,
// never followed). The folders of a row the file keeps but this build left
// out are left alone. It is cleanup after a failed removal and is not audited. It
// refuses to run when library.json was not loaded, since then nothing says
// what is live. The same without a list (hasList), which is no error: it removes
// nothing and logs one line when there is something it keeps. Kind folders this
// build does not know are left alone.
func (s *Store) SweepVersions() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if ok, err := realDirs(root, "versions"); err != nil || !ok {
		return err
	}
	live := map[[2]string]Entry{}
	for _, e := range s.added {
		live[[2]string{string(e.Kind), e.Name}] = e
	}
	// A row kept in the file but not loaded (a name CuliBox now uses) keeps
	// its folders: a build that loads it again still has its copy.
	kept := map[[2]string]bool{}
	for _, raw := range s.kept {
		var r struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &r) == nil {
			kept[[2]string{r.Kind, r.Name}] = true
		}
	}
	var errs []error
	list := func(rel string) []fs.DirEntry {
		ents, err := readDir(root, rel)
		if err != nil {
			errs = append(errs, err)
		}
		return ents
	}
	remove := func(rel string) {
		if err := removeRel(root, rel); err != nil {
			errs = append(errs, err)
		}
	}
	if !s.hasListLocked() {
		if s.logf != nil && slices.ContainsFunc(list("versions"), func(kd fs.DirEntry) bool {
			return kd.IsDir() && Kind(kd.Name()).Known() && len(list(path.Join("versions", kd.Name()))) > 0
		}) {
			s.logf("library: keeping the version folders of skills and plugins the Library does not name: %s was not there to read", FileName)
		}
		return errors.Join(errs...)
	}
	for _, kd := range list("versions") {
		k := Kind(kd.Name())
		if !k.Known() {
			continue
		}
		kRel := path.Join("versions", kd.Name())
		if !kd.IsDir() {
			remove(kRel)
			continue
		}
		for _, nd := range list(kRel) {
			if kept[[2]string{kd.Name(), nd.Name()}] && nd.IsDir() {
				continue
			}
			e, isLive := live[[2]string{kd.Name(), nd.Name()}]
			if !isLive || !nd.IsDir() {
				remove(path.Join(kRel, nd.Name()))
				continue
			}
			if err := pruneVersions(root, e); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// liveCommits are the commits of e whose version folders are kept: the
// current version, the previous one and the stored candidate (Update.Ready).
// A skill holds at most these three.
func liveCommits(e Entry) []string {
	commits := []string{e.Version.Commit}
	if e.Previous != nil {
		commits = append(commits, e.Previous.Commit)
	}
	if e.Update != nil && e.Update.Ready != nil {
		commits = append(commits, e.Update.Ready.Commit)
	}
	return commits
}

// pruneVersions removes every child of versions/<kind>/<name> of e that is not
// the folder of one of its liveCommits: another commit's folder, a file, a
// link (removed as itself, never followed). A missing name folder is nothing
// to do; one that is not a real folder is an error.
func pruneVersions(root *os.Root, e Entry) error {
	rel := versionsRel(e.Kind, e.Name)
	if ok, err := realDirs(root, rel); err != nil || !ok {
		return err
	}
	ents, err := readDir(root, rel)
	live := liveCommits(e)
	errs := []error{err}
	for _, c := range ents {
		if !c.IsDir() || !slices.Contains(live, c.Name()) {
			errs = append(errs, removeRel(root, path.Join(rel, c.Name())))
		}
	}
	return errors.Join(errs...)
}

// readDir lists the folder rel under root.
func readDir(root *os.Root, rel string) ([]fs.DirEntry, error) {
	d, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.ReadDir(-1)
}

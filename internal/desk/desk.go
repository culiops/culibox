package desk

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// MarkerName is the ownership marker, inside Desk. It is proof that CuliBox
// made the folder; nothing trusts it for more.
const MarkerName = ".culibox-desk"

const markerVersion = 1

// settleWait is how long a Create that lost a race waits for the winner to
// record the Desk in desk.json (another process: the marker is written first).
var settleWait = 1500 * time.Millisecond

// freshMarker is how young a marker file must be for a mismatch to be read as
// "a concurrent create is still writing desk.json" and not as a foreign marker.
const freshMarker = 30 * time.Second

// ErrForeign: the folder exists and CuliBox did not make it. ErrInvalid: the
// folder, the path or desk.json cannot be used as they are. Errors that wrap
// them are full sentences; they reach the UI.
var (
	ErrForeign = errors.New("the folder was not made by CuliBox")
	ErrInvalid = errors.New("Desk cannot be used as it is")
)

type deskError struct {
	kind  error
	msg   string
	cause error
}

func (e *deskError) Error() string        { return e.msg }
func (e *deskError) Is(target error) bool { return target == e.kind }
func (e *deskError) Unwrap() error        { return e.cause }

func foreignErr(path string) error {
	return &deskError{kind: ErrForeign, msg: foreignText(path)}
}

func foreignText(path string) string {
	return path + " already exists and was not made by CuliBox. CuliBox never takes over a folder. Move it away, or choose another folder for Desk."
}

// StateKind is what is at Desk's path.
type StateKind string

const (
	// Absent: nothing is there (or an empty folder, which Create adopts).
	Absent StateKind = "absent"
	// Ours: CuliBox made it and desk.json agrees with its marker.
	Ours StateKind = "ours"
	// Foreign: something else is there; CuliBox never touches it.
	Foreign StateKind = "foreign"
	// Invalid: desk.json records Desk here but the marker is missing or
	// changed (Repair), or the path or desk.json cannot be used.
	Invalid StateKind = "invalid"
)

// State is what Desk is right now. Reason is a full sentence for Foreign and
// Invalid, "" otherwise.
type State struct {
	Kind         StateKind
	Path, Reason string
}

// Options builds a Desk. Home is the user's home folder; DataDir is
// CuliBox's data dir (where desk.json lives); DefaultInstance picks ~/culibox
// over the hashed name; Protected adds folders Desk must not overlap. Now is
// the clock (nil = time.Now).
type Options struct {
	Home, DataDir   string
	DefaultInstance bool
	Protected       []box.ProtectedDir
	Now             func() time.Time
}

// Desk is the Desk folder of one CuliBox instance. Create and Repair are
// serialized by a mutex; across processes the marker's O_EXCL create decides.
type Desk struct {
	opts Options
	mu   sync.Mutex
	// profileName is the Desk profile's name when known; Save copies it into
	// desk.json. The accessors live with the profile.
	profileName string
}

// New returns the Desk for o. It reads and writes nothing.
func New(o Options) *Desk {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Desk{opts: o}
}

// Path is the folder recorded in desk.json, else the derived default.
func (d *Desk) Path() string {
	if f, _, err := Load(d.opts.DataDir); err == nil && f.Path != "" {
		return f.Path
	}
	return DefaultPath(d.opts.Home, d.opts.DataDir, d.opts.DefaultInstance)
}

// State inspects Desk's path. It never writes.
func (d *Desk) State() State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.inspect(d.Path()).state()
}

// Create makes Desk at path (empty = Path()): an absent folder, or an empty
// real one. Anything else that exists is refused with ErrForeign and left
// alone. On success the marker, README.md and CLAUDE.md are written inside
// and desk.json records the path and id; a failure undoes what it wrote.
func (d *Desk) Create(path string) (State, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if path == "" {
		path = d.Path()
	}
	for range 3 {
		in := d.inspect(path)
		switch in.kind {
		case Ours:
			return in.state(), nil
		case Absent:
			st, retry, err := d.createNew(path, in)
			if !retry {
				return st, err
			}
			continue
		}
		if in.racing() {
			return d.settle(path)
		}
		return in.state(), in.err()
	}
	in := d.inspect(path)
	return in.state(), in.err()
}

// Repair writes a new marker for a Desk that desk.json records at this path
// but whose marker is missing or changed, and changes nothing else. A folder
// with no such record is never repaired: ErrForeign.
func (d *Desk) Repair() (State, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	path := d.Path()
	in := d.inspect(path)
	switch {
	case in.kind == Ours:
		return in.state(), nil
	case in.kind == Invalid && in.markerProblem:
	case in.kind == Absent:
		return in.state(), invalidf("There is nothing to repair at %s. Use Create to make Desk there.", path)
	default:
		return in.state(), in.err()
	}
	root, err := os.OpenRoot(in.rp)
	if err != nil {
		return in.state(), invalidf("CuliBox cannot open %s (%v).", path, err)
	}
	defer root.Close()
	if _, lerr := root.Lstat(MarkerName); lerr == nil {
		if err := root.Remove(MarkerName); err != nil {
			return in.state(), &deskError{kind: ErrInvalid, cause: err,
				msg: fmt.Sprintf("CuliBox cannot replace the marker in %s (%v). Remove %s yourself, then press Repair again.", path, err, MarkerName)}
		}
	}
	id, err := d.writeMarker(root)
	if errors.Is(err, fs.ErrExist) {
		return d.settle(path)
	}
	if err != nil {
		return in.state(), &deskError{kind: ErrInvalid, cause: err, msg: fmt.Sprintf("CuliBox could not write the new marker in %s (%v).", path, err)}
	}
	rec := d.record(in.file, path, id)
	if err := Save(d.opts.DataDir, rec); err != nil {
		// The new marker does not match desk.json yet: still Invalid, and
		// Repair can be pressed again.
		return d.inspect(path).state(), &deskError{kind: ErrInvalid, cause: err,
			msg: fmt.Sprintf("CuliBox wrote the new marker but could not save %s (%v). Press Repair again.", FileName, err)}
	}
	return d.inspect(path).state(), nil
}

// createNew makes the folder and its files. retry means the path changed under
// us (it appeared between the inspection and the mkdir): inspect again.
func (d *Desk) createNew(path string, in inspection) (State, bool, error) {
	fail := func(cause error, format string, a ...any) (State, bool, error) {
		return State{Kind: Invalid, Path: path, Reason: fmt.Sprintf(format, a...)},
			false, &deskError{kind: ErrInvalid, cause: cause, msg: fmt.Sprintf(format, a...)}
	}
	var made []string // names written inside, in order
	createdDir := false
	if !in.exists {
		var rerr error
		createdDir, rerr = d.makeDir(in.rp)
		if rerr != nil {
			if errors.Is(rerr, fs.ErrExist) {
				return State{}, true, nil
			}
			var de *deskError
			if errors.As(rerr, &de) {
				return State{Kind: Invalid, Path: path, Reason: de.msg}, false, rerr
			}
			return fail(rerr, "CuliBox could not create %s (%v).", path, rerr)
		}
	}
	root, err := os.OpenRoot(in.rp)
	if err != nil {
		if createdDir {
			_ = os.Remove(in.rp)
		}
		return fail(err, "CuliBox cannot open %s (%v).", path, err)
	}
	defer root.Close()
	rollback := func() {
		for i := len(made) - 1; i >= 0; i-- {
			_ = root.Remove(made[i])
		}
		if createdDir {
			_ = os.Remove(in.rp)
		}
	}
	id, err := d.writeMarker(root)
	if errors.Is(err, fs.ErrExist) {
		// Another process won the marker. Its folder is not ours to undo.
		st, err := d.settle(path)
		return st, false, err
	}
	if err != nil {
		rollback()
		return fail(err, "CuliBox could not write the marker in %s (%v).", path, err)
	}
	made = append(made, MarkerName)
	for _, f := range []struct{ name, text string }{{"README.md", readmeText}, {"CLAUDE.md", claudeText}} {
		wrote, werr := writeIfAbsent(root, f.name, f.text)
		if werr != nil {
			rollback()
			return fail(werr, "CuliBox could not write %s in %s (%v).", f.name, path, werr)
		}
		if wrote {
			made = append(made, f.name)
		}
	}
	if err := Save(d.opts.DataDir, d.record(in.file, path, id)); err != nil {
		rollback()
		return fail(err, "CuliBox could not save %s (%v), so Desk was not created.", FileName, err)
	}
	return d.inspect(path).state(), false, nil
}

// makeDir creates the Desk folder 0700 at rp. Missing parents are created
// only when every one of them is inside the resolved home.
func (d *Desk) makeDir(rp string) (bool, error) {
	anc := filepath.Dir(rp)
	for {
		if _, err := os.Lstat(anc); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		next := filepath.Dir(anc)
		if next == anc {
			break
		}
		anc = next
	}
	rel, err := filepath.Rel(anc, filepath.Dir(rp))
	if err != nil {
		return false, err
	}
	if rel != "." && !within(anc, resolve(d.opts.Home)) {
		return false, invalidf("%s cannot be Desk's folder because %s does not exist. CuliBox only creates missing folders inside your home folder.", rp, filepath.Dir(rp))
	}
	root, err := os.OpenRoot(anc)
	if err != nil {
		return false, err
	}
	defer root.Close()
	if rel != "." {
		if err := root.MkdirAll(rel, 0o755); err != nil {
			return false, err
		}
	}
	base := filepath.Join(rel, filepath.Base(rp))
	if err := root.Mkdir(base, 0o700); err != nil {
		return false, err
	}
	// The umask may have narrowed it, never widened; make it exact.
	_ = root.Chmod(base, 0o700)
	return true, nil
}

// settle is for a Create or Repair that found another writer's marker: wait
// briefly for desk.json to catch up, then report whatever is there.
func (d *Desk) settle(path string) (State, error) {
	deadline := time.Now().Add(settleWait)
	for {
		in := d.inspect(path)
		if in.kind == Ours {
			return in.state(), nil
		}
		if time.Now().After(deadline) {
			return in.state(), in.err()
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// record is the desk.json to write: the existing one's fields kept, the path
// and id replaced, and the profile name set when this Desk knows one.
func (d *Desk) record(old File, path, id string) File {
	f := old
	f.Version = fileVersion
	f.Path = path
	f.ID = id
	if d.profileName != "" {
		f.ProfileName = d.profileName
	}
	return f
}

type markerFile struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	Created string `json:"created"`
}

// writeMarker creates the marker with O_EXCL and returns its new id. An
// existing marker is fs.ErrExist.
func (d *Desk) writeMarker(root *os.Root) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b[:])
	body, err := json.Marshal(markerFile{Version: markerVersion, ID: id, Created: d.opts.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		return "", err
	}
	f, err := root.OpenFile(MarkerName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(append(body, '\n')); err != nil {
		f.Close()
		_ = root.Remove(MarkerName)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(MarkerName)
		return "", err
	}
	return id, nil
}

// writeIfAbsent creates name with text, never overwriting: an existing entry
// (a file the user already has) is left as it is.
func writeIfAbsent(root *os.Root, name, text string) (bool, error) {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := io.WriteString(f, text); err != nil {
		f.Close()
		_ = root.Remove(name)
		return false, err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(name)
		return false, err
	}
	return true, nil
}

var markerID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// inspection is everything State, Create and Repair need to know about the
// path, from one look.
type inspection struct {
	kind   StateKind
	path   string
	rp     string // path with home resolved: where the folder really is
	reason string
	exists bool // a real directory is there (empty or not)
	file   File // desk.json as read
	// markerProblem: desk.json records Desk at this path and the marker is
	// missing, not a plain file, unreadable or has another id (Repair applies).
	markerProblem bool
	// fresh: the marker file was written within the last freshMarker, by file
	// time (not the marker's own created field, which is the injectable clock).
	fresh bool
}

func (in inspection) state() State {
	return State{Kind: in.kind, Path: in.path, Reason: in.reason}
}

func (in inspection) err() error {
	switch in.kind {
	case Foreign:
		return foreignErr(in.path)
	case Invalid:
		return &deskError{kind: ErrInvalid, msg: in.reason}
	}
	return nil
}

// racing reports a young marker that desk.json does not (yet) match, or one
// that is still being written: another Create is probably in progress.
func (in inspection) racing() bool { return in.fresh }

const repairText = "Desk's marker is missing or changed. If %s is your Desk, press Repair; CuliBox writes a new marker and changes nothing else."

func (d *Desk) inspect(path string) inspection {
	in := inspection{path: path}
	invalid := func(reason string) inspection {
		in.kind, in.reason = Invalid, reason
		return in
	}
	f, _, err := Load(d.opts.DataDir)
	if err != nil {
		return invalid(err.Error())
	}
	in.file = f
	rp, err := check(path, d.opts.Home, d.opts.DataDir, d.opts.Protected)
	if err != nil {
		return invalid(err.Error())
	}
	in.rp = rp
	st, err := os.Lstat(rp)
	if errors.Is(err, fs.ErrNotExist) {
		in.kind = Absent
		return in
	}
	if err != nil {
		return invalid(fmt.Sprintf("CuliBox cannot look at %s (%v).", path, err))
	}
	foreign := func() inspection {
		in.kind, in.reason = Foreign, foreignText(path)
		return in
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return foreign()
	}
	in.exists = true
	recorded := f.ID != "" && f.Path == path
	root, err := os.OpenRoot(rp)
	if err != nil {
		return invalid(fmt.Sprintf("CuliBox cannot open %s (%v).", path, err))
	}
	defer root.Close()
	// bad: the marker is not usable. With a record for this path that is a
	// Desk to repair; without one it is somebody else's folder.
	bad := func() inspection {
		if recorded {
			in.markerProblem = true
			return invalid(fmt.Sprintf(repairText, path))
		}
		return foreign()
	}
	mst, err := root.Lstat(MarkerName)
	if errors.Is(err, fs.ErrNotExist) {
		if recorded {
			return bad()
		}
		if empty(root) {
			in.kind = Absent // an empty folder holds nothing to adopt
			return in
		}
		// Not empty and no marker: foreign, unless a concurrent Create wrote
		// its marker between the look above and the listing. Look once more.
		mst, err = root.Lstat(MarkerName)
		if errors.Is(err, fs.ErrNotExist) {
			return foreign()
		}
	}
	if err != nil || !mst.Mode().IsRegular() {
		return bad()
	}
	if age := time.Since(mst.ModTime()); age > -freshMarker && age < freshMarker {
		in.fresh = true
	}
	m, ok := readMarker(root)
	if !ok {
		return bad()
	}
	if recorded && m.ID == f.ID {
		in.kind, in.fresh = Ours, false
		return in
	}
	return bad()
}

func readMarker(root *os.Root) (markerFile, bool) {
	fh, err := root.Open(MarkerName)
	if err != nil {
		return markerFile{}, false
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, 4096))
	if err != nil {
		return markerFile{}, false
	}
	var m markerFile
	if json.Unmarshal(b, &m) != nil || m.Version != markerVersion || !markerID.MatchString(m.ID) {
		return markerFile{}, false
	}
	return m, true
}

func empty(root *os.Root) bool {
	dir, err := root.Open(".")
	if err != nil {
		return false
	}
	defer dir.Close()
	names, err := dir.Readdirnames(1)
	return err == io.EOF && len(names) == 0
}

const readmeText = `# Desk

This is your CuliBox Desk, a folder CuliBox made for you and your agents.

- Notes in here are what you and the agents wrote. They may be wrong or rewritten.
- What actually happened is in the audit log (Settings > Audit), not in these notes.
- guides/ belongs to CuliBox. It holds the user guides for the version you run and is replaced when CuliBox updates. Do not keep your own files there.
- CuliBox never deletes this folder. Anything else in it is yours.
`

const claudeText = `This folder is CuliBox's Desk. You are running inside a CuliBox box.
The user guides for the running CuliBox version are in guides/ (start with guides/README.md).
Look answers about CuliBox up there before guessing.
`

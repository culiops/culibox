package desk

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// MarkerName is the ownership marker, inside Desk. It is proof that CuliBox
// made the folder; nothing trusts it for more.
const MarkerName = ".culibox-desk"

const markerVersion = 1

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
// over the hashed name; Protected adds folders Desk must not overlap, and
// LiveProtected (nil: none) lists the ones that come and go while CuliBox runs:
// Desk is not made or repaired over one of them. A spawn asks its box about
// those, so State and Prepare do not. Now is the clock (nil = time.Now).
type Options struct {
	Home, DataDir   string
	DefaultInstance bool
	Protected       []box.ProtectedDir
	LiveProtected   func() []box.ProtectedDir
	Now             func() time.Time
}

// Desk is the Desk folder of one CuliBox instance. Create and Repair are
// serialized by a mutex; across processes the marker's O_EXCL create decides.
type Desk struct {
	opts Options
	mu   sync.Mutex
	// profileName is the Desk profile's name when known; Save copies it into
	// desk.json. The accessors live with the profile. nmu guards it on its own,
	// so reading the name never waits for a Create.
	nmu         sync.Mutex
	profileName string
	// guides is where SetGuides said the user guides come from; gmu guards it.
	gmu    sync.Mutex
	guides *guidesSource
	// beforeVerify is a test hook, run before the final look of a Create or
	// Repair.
	beforeVerify func()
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

// Recorded says desk.json names a Desk path: Desk was made (or repaired) here at
// some point, so its folder is Desk's even when the folder has since gone wrong.
// A desk.json that exists but cannot be read counts as recorded (the safe side:
// the spawn gate then reports why Desk is not ready). False before any Desk is
// made, when a folder at the default path is the user's own.
func (d *Desk) Recorded() bool {
	f, exists, err := Load(d.opts.DataDir)
	if err != nil {
		return exists
	}
	return f.Path != ""
}

// State inspects Desk's path. It never writes.
func (d *Desk) State() State {
	d.mu.Lock()
	defer d.mu.Unlock()
	in := d.inspect(d.Path())
	defer in.close()
	return in.state()
}

// Inspect is State for any path: it runs the path checks, applies the
// one-Desk rule (Invalid when Desk is Ours at another recorded path) and looks
// at the folder. It writes nothing in the folder, but it reads under the same
// lock Create and Repair hold (mutex plus flock on desk.lock), so it never sees
// a Desk half made (folder and marker written, desk.json not yet saved) and
// calls it Foreign; a second create of the same Desk waits and then finds it
// Ours. The lock is released before it returns. A relative or otherwise
// unusable path is Invalid with the reason; a folder that is not Desk's is
// Foreign. The create route uses it to refuse before it audits or touches the VM.
func (d *Desk) Inspect(path string) State {
	// The cheap refusal first, as in Create: a bad path never touches the lock file.
	if err := d.checkNew(path); err != nil {
		return State{Kind: Invalid, Path: path, Reason: err.Error()}
	}
	unlock, err := d.lock()
	if err != nil {
		return State{Kind: Invalid, Path: path, Reason: err.Error()}
	}
	defer unlock()
	if _, err := d.ownedElsewhere(path); err != nil {
		return State{Kind: Invalid, Path: path, Reason: err.Error()}
	}
	in := d.inspect(path)
	defer in.close()
	return in.state()
}

// checkNew is check for a Desk that Create or Repair is about to write, with
// what LiveProtected lists now. Not under the lock: it reads the disk.
func (d *Desk) checkNew(path string) error {
	protected := d.opts.Protected
	if d.opts.LiveProtected != nil {
		protected = append(slices.Clip(protected), d.opts.LiveProtected()...)
	}
	_, err := check(path, d.opts.Home, d.opts.DataDir, protected)
	return err
}

// lockName is the cross-process lock, in the data dir. Create and Repair hold
// it from the first look to the last write, so a second process waits and then
// simply finds Desk Ours (or refused), never half made.
const lockName = "desk.lock"

// lock takes d.mu and then an exclusive flock on <data dir>/desk.lock (it
// blocks; the kernel drops it when the process dies). flock is per open file
// description, so two Desks in one process exclude each other too. The
// returned func releases both.
func (d *Desk) lock() (func(), error) {
	d.mu.Lock()
	root, err := os.OpenRoot(d.opts.DataDir)
	if err != nil {
		d.mu.Unlock()
		return nil, invalidf("CuliBox cannot open its data folder %s to lock Desk (%v).", d.opts.DataDir, err)
	}
	f, err := root.OpenFile(lockName, os.O_RDWR|os.O_CREATE, 0o600)
	root.Close()
	if err != nil {
		d.mu.Unlock()
		return nil, invalidf("CuliBox cannot open %s in its data folder (%v).", lockName, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		d.mu.Unlock()
		return nil, invalidf("CuliBox cannot lock %s (%v).", lockName, err)
	}
	return func() { f.Close(); d.mu.Unlock() }, nil
}

// Create makes Desk at path (empty = Path()): an absent folder, or an empty
// real one. Anything else that exists is refused with ErrForeign and left
// alone. On success the marker, README.md and CLAUDE.md are written inside
// and desk.json records the path and id; a failure undoes what it wrote. It
// never returns a state other than Ours with a nil error. While Desk is Ours
// at another path, a different path is refused: that is the "folder is not
// ours" flow, not a way to move Desk.
func (d *Desk) Create(path string) (State, error) {
	explicit := path != ""
	if !explicit {
		path = d.Path()
	}
	// The cheap refusals first, so a bad path never touches the lock file.
	if err := d.checkNew(path); err != nil {
		return State{Kind: Invalid, Path: path, Reason: err.Error()}, err
	}
	unlock, err := d.lock()
	if err != nil {
		return State{Kind: Invalid, Path: path, Reason: err.Error()}, err
	}
	defer unlock()
	if explicit {
		if rec, err := d.ownedElsewhere(path); err != nil {
			return rec, err
		}
	}
	in := d.inspect(path)
	defer in.close()
	switch in.kind {
	case Ours:
		return in.state(), nil
	case Absent:
		st, err := d.createNew(path, &in)
		if err == nil {
			d.refreshNew(st.Path)
		}
		return st, err
	}
	return in.state(), in.err()
}

// ownedElsewhere is the one-Desk rule: when desk.json records a Desk that is
// Ours at a path other than path, it returns that Desk's state and the refusal
// (ErrInvalid, a full sentence); else zero and nil. Create and Inspect both apply it under
// the lock.
func (d *Desk) ownedElsewhere(path string) (State, error) {
	f, _, err := Load(d.opts.DataDir)
	if err != nil || f.ID == "" || f.Path == "" || f.Path == path {
		return State{}, nil
	}
	rec := d.inspect(f.Path)
	defer rec.close()
	if rec.kind != Ours {
		return State{}, nil
	}
	return rec.state(), invalidf("Desk already exists at %s. CuliBox keeps one Desk, so it will not make another at %s. Move %s away first if you want Desk elsewhere.", f.Path, path, f.Path)
}

// Repair writes a new marker for a Desk that desk.json records at this path
// but whose marker is missing or changed, and changes nothing else. A folder
// with no such record is never repaired: ErrForeign.
func (d *Desk) Repair() (State, error) {
	path := d.Path()
	if err := d.checkNew(path); err != nil {
		return State{Kind: Invalid, Path: path, Reason: err.Error()}, err
	}
	unlock, err := d.lock()
	if err != nil {
		return State{Kind: Invalid, Path: path, Reason: err.Error()}, err
	}
	defer unlock()
	path = d.Path()
	in := d.inspect(path)
	defer in.close()
	switch {
	case in.kind == Ours:
		return in.state(), nil
	case in.kind == Invalid && in.markerProblem:
	case in.kind == Absent:
		return in.state(), invalidf("There is nothing to repair at %s. Use Create to make Desk there.", path)
	default:
		return in.state(), in.err()
	}
	if _, lerr := in.root.Lstat(MarkerName); lerr == nil {
		if err := in.root.Remove(MarkerName); err != nil {
			return in.state(), &deskError{kind: ErrInvalid, cause: err,
				msg: fmt.Sprintf("CuliBox cannot replace the marker in %s (%v). On a Mac, CuliBox locks it while a Desk box runs: end the Desk sessions and press Repair again. Otherwise remove %s yourself, then press Repair again.", path, err, MarkerName)}
		}
	}
	id, err := d.writeMarker(in.root)
	if err != nil {
		return in.state(), &deskError{kind: ErrInvalid, cause: err, msg: fmt.Sprintf("CuliBox could not write the new marker in %s (%v).", path, err)}
	}
	if err := Save(d.opts.DataDir, d.record(in.file, path, id)); err != nil {
		// The new marker does not match desk.json yet: still Invalid, and
		// Repair can be pressed again.
		return d.verify(path, &deskError{kind: ErrInvalid, cause: err,
			msg: fmt.Sprintf("CuliBox wrote the new marker but could not save %s (%v). Press Repair again.", FileName, err)})
	}
	return d.verify(path, nil)
}

// refreshNew writes the guides and the placeholders into the Desk that Create
// just made. A failure here does not undo Create: the folder is Desk, and the
// next Prepare (before a spawn) does the same work again. Caller holds the lock.
func (d *Desk) refreshNew(path string) {
	in := d.inspect(path)
	defer in.close()
	if in.kind != Ours {
		return
	}
	if p, err := d.prepareIn(&in); err != nil {
		log.Printf("desk: after create: %v", err)
	} else if p.Notice != "" {
		log.Printf("desk: after create: %s", p.Notice)
	}
}

// verify looks at path once more and returns that state. A state other than
// Ours always comes with an error (cause when given, else the state's own).
func (d *Desk) verify(path string, cause error) (State, error) {
	if d.beforeVerify != nil {
		d.beforeVerify()
	}
	in := d.inspect(path)
	defer in.close()
	if in.kind == Ours {
		return in.state(), cause
	}
	if cause != nil {
		return in.state(), cause
	}
	if err := in.err(); err != nil {
		return in.state(), err
	}
	return in.state(), invalidf("CuliBox wrote Desk at %s but it does not read back as Desk. Check the folder and try again.", path)
}

// createNew makes the folder and its files, all through one handle on the
// folder. in.root is the inspected folder when it existed (an empty one).
func (d *Desk) createNew(path string, in *inspection) (State, error) {
	fail := func(cause error, format string, a ...any) (State, error) {
		return State{Kind: Invalid, Path: path, Reason: fmt.Sprintf(format, a...)},
			&deskError{kind: ErrInvalid, cause: cause, msg: fmt.Sprintf(format, a...)}
	}
	var made []string // names written inside, in order
	createdDir := false
	root := in.root
	if !in.exists {
		var rerr error
		createdDir, rerr = d.makeDir(in.rp)
		if rerr != nil {
			var de *deskError
			if errors.As(rerr, &de) {
				return State{Kind: Invalid, Path: path, Reason: de.msg}, rerr
			}
			return fail(rerr, "CuliBox could not create %s (%v).", path, rerr)
		}
		var oerr error
		root, oerr = openDesk(in.rp)
		if oerr != nil {
			return fail(oerr, "CuliBox cannot open %s (%v).", path, oerr)
		}
		defer root.Close()
	} else if err := root.Chmod(".", 0o700); err != nil {
		// An adopted empty folder becomes Desk: 0700 like a new one.
		return fail(err, "CuliBox could not make %s private (%v).", path, err)
	}
	rollback := func() {
		for i := len(made) - 1; i >= 0; i-- {
			_ = root.Remove(made[i])
		}
		if createdDir {
			_ = os.Remove(in.rp)
		}
	}
	id, err := d.writeMarker(root)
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
	return d.verify(path, nil)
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
	root, err := openDesk(anc)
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

// openDesk is the one way this package opens a folder it is about to read or
// write in: os.OpenRoot follows a link in the last component, so after opening
// it requires that the handle and an Lstat of the path are the same real
// directory. A link swapped in after the earlier look is refused here, and
// everything after goes through the handle, not the path.
func openDesk(path string) (*os.Root, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	hst, herr := root.Stat(".")
	lst, lerr := os.Lstat(path)
	if herr != nil || lerr != nil || !lst.IsDir() || lst.Mode()&fs.ModeSymlink != 0 || !os.SameFile(hst, lst) {
		root.Close()
		return nil, fmt.Errorf("%s changed while CuliBox was opening it", path)
	}
	return root, nil
}

// record is the desk.json to write: the existing one's fields kept, the path
// and id replaced, and the profile name set when this Desk knows one.
func (d *Desk) record(old File, path, id string) File {
	f := old
	f.Version = fileVersion
	f.Path = path
	f.ID = id
	if name := d.ProfileName(); name != "" {
		f.ProfileName = name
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
	// root is the open handle on the folder when it is a real directory; the
	// caller closes it (close). The emptiness check and every later write use
	// this handle, not the path.
	root *os.Root
}

func (in inspection) close() {
	if in.root != nil {
		in.root.Close()
	}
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
	root, err := openDesk(rp)
	if err != nil {
		return invalid(fmt.Sprintf("CuliBox cannot open %s (%v).", path, err))
	}
	in.root = root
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
		return foreign()
	}
	if err != nil || !mst.Mode().IsRegular() {
		return bad()
	}
	m, ok := readMarker(root)
	if !ok {
		return bad()
	}
	if recorded && m.ID == f.ID {
		in.kind = Ours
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

const claudeText = `This folder is CuliBox's Desk. Desk sessions run in a CuliBox box unless the user started one on the host; CuliBox tells a host session so when it starts.
The user guides for the running CuliBox version are in guides/ (start with guides/README.md).
Look answers about CuliBox up there before guessing.
`

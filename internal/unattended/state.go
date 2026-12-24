package unattended

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/awsscope"
)

// Phase says how far a connection is with running apps without a sign-in.
type Phase string

const (
	PhaseOff       Phase = "off"        // not set up, or turned off
	PhaseWaiting   Phase = "waiting"    // the file was given; nothing is approved
	PhaseTurningOn Phase = "turning_on" // a person pressed Turn on; the approvals are being written
	PhaseOn        Phase = "on"
	PhaseBroken    Phase = "broken" // on, but nothing may run until a person looks
)

// State is what CuliBox keeps about one setup. It holds no secret, and it is
// not proof of anything in AWS: Check reads that from AWS each time.
type State struct {
	ID         string    `json:"id"`
	Connection string    `json:"connection"`
	DefHash    string    `json:"def_hash"` // the connection as it was when this was set up or last turned on
	Region     string    `json:"region"`
	Partition  string    `json:"partition"`
	Account    string    `json:"account"`
	Phase      Phase     `json:"phase"`
	AnchorARN  string    `json:"anchor_arn,omitempty"`
	ProfileARN string    `json:"profile_arn,omitempty"`
	Applied    []AppRole `json:"applied,omitempty"` // the roles that were in AWS, and approved, at Turn on
	NotAfter   time.Time `json:"not_after,omitzero"`
	CheckedAt  time.Time `json:"checked_at,omitzero"`
	// AcceptedUnpinned are the roles without a pin that the person accepted.
	AcceptedUnpinned []string `json:"accepted_unpinned,omitempty"`
	Broken           string   `json:"broken,omitempty"` // why the phase is broken, in words

	// Noted is what the check said about AWS beside its steps when this was turned
	// on. The person accepted that, and no more.
	Noted Noted `json:"noted,omitzero"`

	// Digest names what was approved at Turn on: the same press again is no
	// second approval.
	Digest string `json:"digest,omitempty"`
	// Before is the state a Turn on started from, only while it is going on.
	Before *State `json:"before,omitempty"`
	// Undoing: that Turn on failed after the approvals were written, and they are
	// being put back. Until then no app gets a role.
	Undoing bool `json:"undoing,omitempty"`
	// MayPass: only the weekly check made the phase broken, and for something
	// that lets nobody do more than was approved. When it is over, the apps go on.
	MayPass bool `json:"may_pass,omitempty"`
	// Records is, while turning on, the role that each live approval named before
	// that, by project and app, "" for the person's own sign-in.
	Records map[string]string `json:"records,omitempty"`
	// TurningOff: Turn off was pressed and is not finished; the phase is broken.
	TurningOff bool `json:"turning_off,omitempty"`
	// KeyGone: this Turn off deleted the key itself, so not finding one later is
	// no surprise.
	KeyGone bool `json:"key_gone,omitempty"`
	// Note is what the person should still know after a Turn off.
	Note string `json:"note,omitempty"`
}

// Noted are facts of AWS that no step refuses and that a person has to accept.
type Noted struct {
	// From are the addresses that only_from holds a role to, by the role's ARN;
	// none for a role that works from any.
	From map[string][]string `json:"only_from,omitempty"`
	// Anchors are the enabled trust anchors beside the file's own that accept our
	// certificate too.
	Anchors []string `json:"other_anchors,omitempty"`
}

const (
	newSuffix    = ".new" // of a file while it is written
	maxStateFile = 1 << 20
)

// valid refuses a state that no Setup wrote. The texts end up in ARNs that are
// compared, never in a command, so their form is all that counts.
func (st State) valid(id string) error {
	known := []Phase{PhaseOff, PhaseWaiting, PhaseTurningOn, PhaseOn, PhaseBroken}
	switch {
	case st.ID != id || !idRE.MatchString(id):
		return errors.New("it belongs to another setup")
	case st.Connection == "" || !slices.Contains(known, st.Phase):
		return errors.New("a part is missing or not known")
	case !tfAccountRE.MatchString(st.Account) || !trustPartitionOK(st.Partition) || awsscope.ValidRegion(st.Region) != nil:
		return errors.New("it names no AWS account and region")
	case (st.Phase == PhaseOn || st.Phase == PhaseTurningOn) && (st.AnchorARN == "" || st.ProfileARN == "" || len(st.Applied) == 0):
		return errors.New("it is on without a role")
	case st.Phase == PhaseTurningOn && st.Before == nil:
		return errors.New("it does not say what it was before")
	}
	return nil
}

// roleARN is the ARN of a role of this setup.
func (st State) roleARN(r AppRole) string {
	return "arn:" + st.Partition + ":iam::" + st.Account + ":role/" + r.Name(st.ID)
}

// applied is the applied role with this ARN.
func (st State) applied(arn string) (AppRole, bool) {
	for _, r := range st.Applied {
		if st.roleARN(r) == arn {
			return r, true
		}
	}
	return AppRole{}, false
}

// states keeps the State of every setup in <dataDir>/unattended/<id>/state.json,
// read as carefully as a key: who can write it can say which role an app gets.
type states struct {
	folders
	keys Keys
}

// damagedSetup is a setup whose state is lost or cannot be trusted. connection is
// what its name file says, "" when that is lost too. That name is good enough to
// refuse, to show and to turn off, and never makes anything run.
type damagedSetup struct{ id, connection, why string }

// load returns every state, by id, and the damaged ones; err means that not even
// their list can be read.
func (s states) load() (list []State, damaged []damagedSetup, err error) {
	all, err := s.all()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errFolder, err)
	}
	defer all.Close()
	entries, err := fs.ReadDir(all.FS(), ".")
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errFolder, err)
	}
	for _, e := range entries {
		id := e.Name()
		if !idRE.MatchString(id) {
			continue
		}
		st, err := s.one(all, id)
		switch {
		case err == nil:
			list = append(list, st)
		case errors.Is(err, errNoSetup):
		default:
			damaged = append(damaged, damagedSetup{id, s.name(all, id), printable(err.Error())})
		}
	}
	return list, damaged, nil
}

// errFolder: no setup can be read at all.
var errFolder = errors.New("the folder of the setups, in CuliBox's data folder, cannot be used")

var errNoSetup = errors.New("there is no setup here")

// one reads one state. errNoSetup is a folder with neither a state nor a name,
// which a stop can leave behind, when there is no key of that id either. The key
// need not be in the folder: on macOS it is in the Keychain, so Keys is asked.
func (s states) one(all *os.Root, id string) (State, error) {
	dir, err := s.folder(all, id, false)
	if err != nil {
		return State{}, err
	}
	defer dir.Close()
	b, err := s.read(dir, stateFile, maxStateFile)
	if errors.Is(err, fs.ErrNotExist) {
		if _, nameErr := dir.Lstat(nameFile); errors.Is(nameErr, fs.ErrNotExist) {
			if _, keyErr := s.keys.Load(id); errors.Is(keyErr, ErrNoKey) {
				return State{}, errNoSetup
			}
		}
		return State{}, errors.New("its state file is gone")
	}
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return State{}, errors.New("it cannot be read")
	}
	return st, st.valid(id)
}

// name reads a setup's name file as it is, whoever could have written it. It
// follows no link and waits for no pipe.
func (s states) name(all *os.Root, id string) string {
	file := id + "/" + nameFile
	for _, p := range []struct {
		name string
		ok   func(fs.FileMode) bool
	}{{id, fs.FileMode.IsDir}, {file, fs.FileMode.IsRegular}} {
		if fi, err := all.Lstat(p.name); err != nil || !p.ok(fi.Mode()) {
			return ""
		}
	}
	f, err := all.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxReason+1))
	if err != nil || len(b) > maxReason {
		return ""
	}
	name := strings.TrimSuffix(string(b), "\n")
	if printable(name) != name {
		return ""
	}
	return name
}

// create keeps a new setup, before it has a key. The state comes first: a name
// alone is a setup that lost its state, and a stop in between must not look like
// one.
func (s states) create(st State) error {
	if err := s.markUsed(); err != nil {
		return fmt.Errorf("note that there is a setup: %w", err)
	}
	if err := s.write(st); err != nil {
		return err
	}
	if err := s.replace(st.ID, nameFile, []byte(st.Connection+"\n")); err != nil {
		return errors.Join(fmt.Errorf("keep the setup's name: %w", err), s.remove(st.ID))
	}
	return nil
}

// write replaces the state whole: after a stop at any moment there is the old
// one or the new one. Writers take turns (Setup.mu).
func (s states) write(st State) error {
	if err := st.valid(st.ID); err != nil {
		return fmt.Errorf("the state is not kept: %w", err)
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := s.replace(st.ID, stateFile, append(b, '\n')); err != nil {
		return fmt.Errorf("keep the state: %w", err)
	}
	return nil
}

func (s states) replace(id, name string, text []byte) error {
	dir, err := s.open(id, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Remove(name + newSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := dir.OpenFile(name+newSuffix, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(text)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := dir.Rename(name+newSuffix, name); err != nil {
		return err
	}
	return syncFolder(dir)
}

// remove forgets a setup whose key is gone. The state goes last, for the same
// reason as in create.
func (s states) remove(id string) error {
	all, err := s.all()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer all.Close()
	for _, name := range []string{id + "/" + nameFile + newSuffix, id + "/" + nameFile, id + "/" + stateFile + newSuffix, id + "/" + stateFile, id} {
		if err := all.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("forget the setup: %w", err)
		}
	}
	return syncFolder(all)
}

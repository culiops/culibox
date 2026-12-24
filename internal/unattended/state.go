package unattended

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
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

	// Digest names what was approved at Turn on: the same press again is no
	// second approval.
	Digest string `json:"digest,omitempty"`
	// Before is the state a Turn on started from, only while it is going on.
	Before *State `json:"before,omitempty"`
	// TurningOff: Turn off was pressed and is not finished; the phase is broken.
	TurningOff bool `json:"turning_off,omitempty"`
	// KeyGone: this Turn off deleted the key itself, so not finding one later is
	// no surprise.
	KeyGone bool `json:"key_gone,omitempty"`
	// Note is what the person should still know after a Turn off.
	Note string `json:"note,omitempty"`
}

const (
	stateFileNew = "state.json.new"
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
type states struct{ folders }

// load returns every state, by id. damaged are the setups whose state is lost
// or cannot be trusted; err means that not even their list can be read.
func (s states) load() (list []State, damaged []string, err error) {
	all, err := s.all()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read the setups: %w", err)
	}
	defer all.Close()
	entries, err := fs.ReadDir(all.FS(), ".")
	if err != nil {
		return nil, nil, fmt.Errorf("read the setups: %w", err)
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
			damaged = append(damaged, id)
		}
	}
	return list, damaged, nil
}

var errNoSetup = errors.New("there is no setup here")

// one reads one state. A folder with neither a state nor a key is errNoSetup: a
// stop can leave one behind.
func (s states) one(all *os.Root, id string) (State, error) {
	dir, err := s.folder(all, id, false)
	if err != nil {
		return State{}, err
	}
	defer dir.Close()
	b, err := s.read(dir, stateFile, maxStateFile)
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := dir.Lstat(keyFile); errors.Is(err, fs.ErrNotExist) {
			return State{}, errNoSetup
		}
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
	if err := s.replace(st.ID, append(b, '\n')); err != nil {
		return fmt.Errorf("keep the state: %w", err)
	}
	return nil
}

func (s states) replace(id string, text []byte) error {
	dir, err := s.open(id, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Remove(stateFileNew); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := dir.OpenFile(stateFileNew, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(text)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := dir.Rename(stateFileNew, stateFile); err != nil {
		return err
	}
	return syncFolder(dir)
}

// remove forgets a setup whose key is gone.
func (s states) remove(id string) error {
	all, err := s.all()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer all.Close()
	for _, name := range []string{id + "/" + stateFileNew, id + "/" + stateFile, id} {
		if err := all.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("forget the setup: %w", err)
		}
	}
	return syncFolder(all)
}

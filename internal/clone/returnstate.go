package clone

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"syscall"
	"time"
)

// The return state is the host's own memory of which of a clone's branches did
// not come home on the last auto-return run, and why. Like the base record it
// lives in the host data dir and is only ever reached through os.Root, so
// nothing a box writes can forge or redirect it.
const (
	returnStateDir     = "clone-return" // <dataDir>/clone-return/<cloneKeyHash>.json, 0600, dir 0700
	maxReturnStateFile = 64 << 10
	maxNotHome         = 100
)

// Reason values, mirrored verbatim in workhome.js.
const (
	ReasonOff        = "off"         // auto-return is off for the profile
	ReasonNotFF      = "not-ff"      // host box/<b> has commits the branch lacks
	ReasonCheckedOut = "checked-out" // box/<b> is checked out in a worktree of clone_of
	ReasonRefused    = "refused"     // a history or object guard of Fetch refused it
	ReasonTooLarge   = "too-large"   // bundle over maxBundleBytes
	ReasonName       = "name"        // the clone's branch name fails ValidBranch
	ReasonDeferred   = "deferred"    // not tried this run (time budget or attempt cap)
	ReasonFailed     = "failed"      // anything else (container, git error)
)

type NotHome struct {
	Branch string `json:"branch"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"` // sanitized, <= 200 runes
	// Overridable: a refused history that ReturnRequest.AllowOldHistory would
	// let through (Refusal.Overridable), so the page may offer to bring it home anyway.
	Overridable bool `json:"overridable,omitempty"`
}

type ReturnState struct {
	V       int       `json:"v"` // 1
	At      time.Time `json:"at"`
	Base    string    `json:"base,omitempty"`
	NotHome []NotHome `json:"not_home,omitempty"`
	Error   string    `json:"error,omitempty"` // the last run could not check the clone
	// Uncommitted is the clone's changed or untracked file count at the last
	// listing; nil when unknown (an older state file, an image that did not say,
	// a status that failed or timed out).
	Uncommitted    *int `json:"uncommitted,omitempty"`
	UncommittedCut bool `json:"uncommitted_cut,omitempty"` // the count is a floor: the listing was cut
	// Merge is the last result of merging into the checked-out branch; absent
	// when the profile never opted in or the last word was "nothing to do".
	Merge *MergeResult `json:"merge,omitempty"`
	// Overrides are the tips that came home over a refusal, oldest first, at
	// most maxOverrideMarks: merge-home never merges them by itself.
	Overrides []OverrideMark `json:"overrides,omitempty"`
}

// maxOverrideMarks bounds the override marks a clone's state keeps: the newest.
// That many with the longest names fit the file's cap (the writer gives up
// not-home entries first, and a write over the cap fails, closed).
const maxOverrideMarks = 100

// OverrideMark is a tip that came home over a refusal (#426): an override (an
// overwrite of a box/<b> the host moved on, or a refused history let through)
// moved refs/heads/box/<Branch> to Tip. Deleted work a person asked back
// (ReturnRequest.BringBack) is marked the same way. It is written before the
// ref moves.
// MergeHome never merges a box/X whose tip is, or descends from, a marked tip
// the host's X does not contain: the user reviews it and merges it by hand.
// The mark goes once the host's checked-out branch contains its tip, its
// commit is gone, or newer marks push it out.
type OverrideMark struct {
	Branch string    `json:"branch"`
	Tip    string    `json:"tip"` // a full commit id; anything else is dropped
	At     time.Time `json:"at"`
}

// AddOverrideMark adds m to cloneDir's state under the state's lock, keeping the
// rest of the state as it was (its time too: what is not home did not change).
// With no state yet it makes one. A tip that is not a full commit id is an error.
func AddOverrideMark(dataDir, cloneDir string, m OverrideMark) error {
	if !shaRE.MatchString(m.Tip) {
		return fmt.Errorf("override mark: %q is not a commit id", sanitize(m.Tip))
	}
	name, err := returnStateName(cloneDir)
	if err != nil {
		return err
	}
	dir, unlock, err := lockReturnState(dataDir)
	if err != nil {
		return err
	}
	defer unlock()
	st, _, err := readReturnStateIn(dir, name)
	if err != nil {
		return err
	}
	st.Overrides = append(st.Overrides, m)
	return writeReturnStateIn(dir, name, st)
}

// cleanOverrides keeps the marks whose tip is a full commit id (only those are
// ever handed to git), one per tip (the last), the newest maxOverrideMarks,
// with the branch sanitized.
func cleanOverrides(in []OverrideMark) []OverrideMark {
	var out []OverrideMark
	for i, m := range in {
		if !shaRE.MatchString(m.Tip) || slices.ContainsFunc(in[i+1:], func(n OverrideMark) bool { return n.Tip == m.Tip }) {
			continue
		}
		out = append(out, OverrideMark{Branch: sanitize(m.Branch), Tip: m.Tip, At: m.At})
	}
	if len(out) > maxOverrideMarks {
		out = out[len(out)-maxOverrideMarks:]
	}
	return out
}

// ReadReturnState reads the state of cloneDir. ok is false when there is no
// file. A symlink, a non-regular file or a file over the cap is an error.
func ReadReturnState(dataDir, cloneDir string) (st ReturnState, ok bool, err error) {
	name, err := returnStateName(cloneDir)
	if err != nil {
		return ReturnState{}, false, err
	}
	root, err := os.OpenRoot(dataDir)
	if errors.Is(err, fs.ErrNotExist) {
		return ReturnState{}, false, nil
	}
	if err != nil {
		return ReturnState{}, false, err
	}
	defer root.Close()
	dir, err := root.OpenRoot(returnStateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return ReturnState{}, false, nil
	}
	if err != nil {
		return ReturnState{}, false, err
	}
	defer dir.Close()
	return readReturnStateIn(dir, name)
}

// WriteReturnState replaces the state of cloneDir.
func WriteReturnState(dataDir, cloneDir string, st ReturnState) error {
	name, err := returnStateName(cloneDir)
	if err != nil {
		return err
	}
	dir, unlock, err := lockReturnState(dataDir)
	if err != nil {
		return err
	}
	defer unlock()
	return writeReturnStateIn(dir, name, st)
}

// marksNotIn is the marks of in whose tip none of known has: what another
// process marked since known was read.
func marksNotIn(in, known []OverrideMark) []OverrideMark {
	var out []OverrideMark
	for _, m := range in {
		if shaRE.MatchString(m.Tip) && !slices.ContainsFunc(known, func(k OverrideMark) bool { return k.Tip == m.Tip }) {
			out = append(out, m)
		}
	}
	return out
}

// writeReturnStateKeepingMarks replaces the state of cloneDir with st as a
// read-modify-write under the state's lock. A run builds st from a read made
// when it started; the CLI's fetch may have marked a tip since (AddOverrideMark
// is its own locked write), and a plain replace would erase that mark and let
// merge-home merge the tip unreviewed. So the marks on disk that are not in
// known (the marks the run saw: the ones it dropped stay dropped) are added to
// st's. A state on disk that cannot be read is left as it was, with an error:
// the marks in it are unknown.
func writeReturnStateKeepingMarks(dataDir, cloneDir string, st ReturnState, known []OverrideMark) error {
	name, err := returnStateName(cloneDir)
	if err != nil {
		return err
	}
	dir, unlock, err := lockReturnState(dataDir)
	if err != nil {
		return err
	}
	defer unlock()
	cur, _, err := readReturnStateIn(dir, name)
	if err != nil {
		return fmt.Errorf("the return state changed and cannot be read: %w", err)
	}
	st.Overrides = slices.Concat(st.Overrides, marksNotIn(cur.Overrides, known))
	return writeReturnStateIn(dir, name, st)
}

// ForgetNotHome drops one branch's entry, leaving the rest of the state as it
// was, except its time, which becomes now: a session's older return that still
// lists the branch must lose to this state, which no longer does. A branch that
// is not listed changes nothing. No file is not an error and creates none.
func ForgetNotHome(dataDir, cloneDir, branch string) error {
	name, err := returnStateName(cloneDir)
	if err != nil {
		return err
	}
	dir, unlock, err := lockReturnState(dataDir)
	if err != nil {
		return err
	}
	defer unlock()
	st, ok, err := readReturnStateIn(dir, name)
	if err != nil || !ok {
		return err
	}
	kept := st.NotHome[:0]
	for _, n := range st.NotHome {
		if n.Branch != branch {
			kept = append(kept, n)
		}
	}
	if len(kept) == len(st.NotHome) {
		return nil
	}
	st.NotHome, st.At = kept, time.Now()
	return writeReturnStateIn(dir, name, st)
}

func returnStateName(cloneDir string) (string, error) {
	h, err := cloneKeyHash(cloneDir)
	if err != nil {
		return "", err
	}
	return h + ".json", nil
}

// lockReturnState opens <dataDir>/clone-return as a Root and takes an exclusive
// lock for a read-modify-write: the daemon and the CLI are separate processes.
// Closing the lock file drops it.
func lockReturnState(dataDir string) (*os.Root, func(), error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	if err := root.MkdirAll(returnStateDir, 0o700); err != nil {
		return nil, nil, err
	}
	dir, err := root.OpenRoot(returnStateDir)
	if err != nil {
		return nil, nil, err
	}
	// A first creation of .lock racing another writer can fail with a spurious
	// ENOENT on macOS (#293, #346); see openCreateRetryENOENT.
	f, err := openCreateRetryENOENT(func() (*os.File, error) {
		return dir.OpenFile(".lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	})
	if err != nil {
		dir.Close()
		return nil, nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		dir.Close()
		return nil, nil, err
	}
	return dir, func() { f.Close(); dir.Close() }, nil
}

func readReturnStateIn(dir *os.Root, name string) (ReturnState, bool, error) {
	fi, err := dir.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return ReturnState{}, false, nil
	}
	if err != nil {
		return ReturnState{}, false, err
	}
	if !fi.Mode().IsRegular() {
		return ReturnState{}, false, fmt.Errorf("return state %s is not a regular file", name)
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ReturnState{}, false, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxReturnStateFile+1))
	if err != nil {
		return ReturnState{}, false, err
	}
	if len(raw) > maxReturnStateFile {
		return ReturnState{}, false, fmt.Errorf("return state %s is larger than %d bytes", name, maxReturnStateFile)
	}
	var st ReturnState
	if err := json.Unmarshal(raw, &st); err != nil {
		return ReturnState{}, false, fmt.Errorf("return state %s: %w", name, err)
	}
	return cleanReturnState(st), true, nil
}

// cleanReturnState makes a state safe to hand on: every string re-sanitized
// (the file is host-owned, but the strings began as box text) and the entries
// capped.
func cleanReturnState(st ReturnState) ReturnState {
	st.Overrides = cleanOverrides(st.Overrides)
	st.Base = sanitize(st.Base)
	st.Error = sanitize(st.Error)
	if len(st.NotHome) > maxNotHome {
		st.NotHome = st.NotHome[:maxNotHome]
	}
	for i, n := range st.NotHome {
		st.NotHome[i] = NotHome{Branch: sanitize(n.Branch), Reason: sanitize(n.Reason), Detail: sanitize(n.Detail), Overridable: n.Overridable}
	}
	if m := st.Merge; m != nil {
		c := *m
		c.Branch = sanitizeN(m.Branch, maxErrRunes)
		c.From, c.To = sanitize(m.From), sanitize(m.To)
		c.Reason = sanitize(m.Reason)
		c.Detail = sanitizeN(m.Detail, maxErrRunes)
		c.Paths = nil
		for i, p := range m.Paths {
			if i == maxMergePaths {
				break
			}
			c.Paths = append(c.Paths, sanitizeN(p, maxErrRunes))
		}
		st.Merge = &c
	}
	return st
}

// writeReturnStateIn replaces name with st (replaceFileIn).
func writeReturnStateIn(dir *os.Root, name string, st ReturnState) error {
	st = cleanReturnState(st)
	st.V = 1
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	// Sanitized strings can still be multi-byte; drop the tail rather than write
	// a file the reader would refuse.
	for len(data) > maxReturnStateFile && len(st.NotHome) > 0 {
		st.NotHome = st.NotHome[:len(st.NotHome)-1]
		if data, err = json.Marshal(st); err != nil {
			return err
		}
	}
	if len(data) > maxReturnStateFile {
		return fmt.Errorf("return state is larger than %d bytes", maxReturnStateFile)
	}
	return replaceFileIn(dir, name, data)
}

// replaceFileIn writes data (0600) to a temp file in dir, syncs it and renames it
// over name, so a reader sees the old file or the new one, never a part. The
// rename replaces a symlink at name, it never follows one.
func replaceFileIn(dir *os.Root, name string, data []byte) error {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmpName := name + ".tmp-" + hex.EncodeToString(rnd[:])
	tmp, err := dir.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			dir.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := dir.Rename(tmpName, name); err != nil {
		return err
	}
	ok = true
	return nil
}

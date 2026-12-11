package library

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
)

// ErrChanged is a store write based on an entry that changed meanwhile: its
// current version is no longer the one the caller read, or it was removed
// (then the error is also ErrNotFound). The caller drops its result.
var ErrChanged = errors.New("library: the entry changed meanwhile")

// basedOnLocked is the index in s.added of the added skill name whose current
// commit is still basedOn. s.mu must be held.
func (s *Store) basedOnLocked(k Kind, name, basedOn string) (int, error) {
	if s.loadErr != nil {
		return -1, s.loadErr
	}
	if k != KindSkill {
		return -1, fmt.Errorf("library: a %s has no versions", k)
	}
	i := slices.IndexFunc(s.added, func(a Entry) bool { return a.Kind == k && a.Name == name })
	if i < 0 {
		return -1, fmt.Errorf("%w: %w: %s %s", ErrChanged, ErrNotFound, k, name)
	}
	if s.added[i].Version.Commit != basedOn {
		return -1, fmt.Errorf("%w: %s %s", ErrChanged, k, name)
	}
	return i, nil
}

// PlaceVersion stores v, a fetched version of the added skill name, beside
// the versions already stored: staged (a folder under <data>/library, as Add
// takes it) becomes versions/skill/<name>/<v.Commit>/files with
// inventory.json. It refuses, with nothing touched, when the store did not
// load its file, when the entry is gone or its current commit is no longer
// basedOn (ErrChanged), when v has no full commit id or no inventory, or when
// v is the current version (whose folder is never replaced).
//
// v of the previous version's commit is refused unless v.Inventory is the
// previous version's own: the previous folder is never replaced by other
// files (fail closed).
//
// A folder of that commit already there (an earlier candidate, or the
// previous version) is kept when its files still give v.Inventory; the staged
// folder is then left where it is. Otherwise it is removed and v placed
// again. What is placed is inventoried again after the move: staged files
// that do not give v.Inventory are refused and put back. Never touches
// another version's folder, writes no library.json and no audit row:
// SetUpdate records the candidate.
//
// Crash window: re-placing the folder of a live commit (the ready or the
// previous version) removes it before the move. A crash between the two
// leaves that commit's folder missing or partial; the boot sweep keeps it,
// since the commit is live. Nothing trusts it as it is: the switch
// inventories a folder again before it uses it (Task 9), and a session's copy
// checks every file's sha256 against the inventory (copySkill). The next
// PlaceVersion of that commit replaces it.
func (s *Store) PlaceVersion(k Kind, name, basedOn string, v Version, staged string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.basedOnLocked(k, name, basedOn)
	if err != nil {
		return err
	}
	return s.placeVersionLocked(i, v, staged)
}

// PlaceVersionOf is PlaceVersion based on the whole entry prev, as the caller
// read it (Get or List): it refuses with ErrChanged, under the store's lock,
// unless the stored entry is still prev in every field library.json holds
// (its version, previous version, add record and update bookkeeping), so an
// entry switched and switched back, or removed and added again at the same
// commit, is not written for.
func (s *Store) PlaceVersionOf(prev Entry, v Version, staged string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.unchangedLocked(prev)
	if err != nil {
		return err
	}
	return s.placeVersionLocked(i, v, staged)
}

// unchangedLocked is the index of prev in s.added when the stored entry is
// still prev (sameEntry), else ErrChanged. s.mu must be held.
func (s *Store) unchangedLocked(prev Entry) (int, error) {
	i, err := s.basedOnLocked(prev.Kind, prev.Name, prev.Version.Commit)
	if err != nil {
		return -1, err
	}
	if !sameEntry(s.added[i], prev) {
		return -1, fmt.Errorf("%w: %s %s", ErrChanged, prev.Kind, prev.Name)
	}
	return i, nil
}

// sameEntry compares two reads of an entry as library.json holds them.
func sameEntry(a, b Entry) bool {
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ja, jb)
}

// placeVersionLocked is PlaceVersion of the entry s.added[i]. s.mu must be
// held.
func (s *Store) placeVersionLocked(i int, v Version, staged string) error {
	k, name := s.added[i].Kind, s.added[i].Name
	if !commitRE.MatchString(v.Commit) || v.Inventory == nil || len(v.Inventory.Files) == 0 {
		return errors.New("library: a version to store needs a full commit id and its inventory")
	}
	if v.Commit == s.added[i].Version.Commit {
		return errors.New("library: the current version's folder is never replaced")
	}
	if p := s.added[i].Previous; p != nil && v.Commit == p.Commit && (p.Inventory == nil || !sameInventory(*p.Inventory, *v.Inventory)) {
		return errors.New("library: the previous version's folder is never replaced by other files")
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	stagedRel, err := s.stagedRel(staged)
	if err != nil {
		return err
	}
	if err := checkStaged(root, stagedRel); err != nil {
		return err
	}
	rel := path.Join(versionsRel(k, name), v.Commit)
	if _, err := realDirs(root, path.Dir(rel)); err != nil {
		return err
	}
	switch _, err := root.Lstat(rel); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		if got, err := inventoryAt(root, path.Join(rel, "files")); err == nil && sameInventory(got, *v.Inventory) {
			return writeInventory(root, rel, v.Inventory)
		}
		if err := removeVersionDir(root, rel); err != nil {
			return err
		}
	}
	undo, err := moveIn(root, rel, stagedRel, v.Inventory)
	if err != nil {
		return err
	}
	if got, err := inventoryAt(root, path.Join(rel, "files")); err != nil || !sameInventory(got, *v.Inventory) {
		undo()
		return errors.New("library: the staged files are not the version's inventory")
	}
	return nil
}

// inventoryAt is the inventory of the store folder rel: every component a
// real folder (realDirs), opened with a trailing slash so nothing but a folder
// opens.
func inventoryAt(root *os.Root, rel string) (Inventory, error) {
	ok, err := realDirs(root, rel)
	if err != nil {
		return Inventory{}, err
	}
	if !ok {
		return Inventory{}, fmt.Errorf("library: %s is not there", rel)
	}
	sub, err := root.OpenRoot(rel + "/")
	if err != nil {
		return Inventory{}, err
	}
	defer sub.Close()
	return inventoryOf(sub)
}

// sameInventory compares two inventories field by field; an empty list and
// no list are the same.
func sameInventory(a, b Inventory) bool {
	return slices.Equal(a.Files, b.Files) && slices.Equal(a.Scripts, b.Scripts) &&
		slices.Equal(a.Extra, b.Extra) && a.Lines == b.Lines
}

// MarkReady records v, stored by PlaceVersion, as the candidate the fetch of
// w proved. For a branch follower (w.Ancestor set) ReadyHead becomes the head
// the proof was made from (w.Commit): a later check that lists another head
// withdraws the candidate, and SetUpdate refuses a branch follower's Ready
// without it. For a tag, ReadyHead is "".
func (u *Update) MarkReady(v Version, w FetchWant) {
	c := v.clone()
	u.Ready = &c
	u.ReadyHead = ""
	if w.Ancestor != "" {
		u.ReadyHead = w.Commit
	}
}

// SetUpdate replaces the update bookkeeping of the added skill name (nil
// clears it), if its current commit is still basedOn (ErrChanged otherwise),
// and writes library.json. It is bookkeeping: no audit row. It refuses an
// Update the next load would not keep as it is (sanitizeUpdate), a Ready
// whose version folder is not stored, a branch follower's Ready without
// ReadyHead and a ReadyHead on any other entry. Then it removes the version
// folders of the entry that are not its current, previous or ready version
// (pruneVersions); an error there comes after the write succeeded.
func (s *Store) SetUpdate(k Kind, name, basedOn string, u *Update) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.basedOnLocked(k, name, basedOn)
	if err != nil {
		return err
	}
	_, err = s.setUpdateLocked(i, u)
	return err
}

// SetUpdateOf is SetUpdate based on the whole entry prev (see PlaceVersionOf):
// ErrChanged unless the stored entry is still prev, checked under the store's
// lock. It returns the entry as stored.
func (s *Store) SetUpdateOf(prev Entry, u *Update) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.unchangedLocked(prev)
	if err != nil {
		return Entry{}, err
	}
	return s.setUpdateLocked(i, u)
}

// setUpdateLocked is SetUpdate of the entry s.added[i]; it returns the entry
// as stored. s.mu must be held.
func (s *Store) setUpdateLocked(i int, u *Update) (Entry, error) {
	k, name := s.added[i].Kind, s.added[i].Name
	e := s.added[i]
	e.Update = u
	e = e.clone() // the store keeps its own copy of u
	if _, damaged := sanitizeUpdate(e); damaged != "" {
		return Entry{}, errors.New("library: the update bookkeeping is not valid")
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return Entry{}, err
	}
	defer root.Close()
	if r := e.Update; r != nil && r.Ready != nil {
		if mode, _ := FollowsOf(e); (mode == followBranch) != (r.ReadyHead != "") {
			return Entry{}, errors.New("library: a branch follower's candidate needs the head it was proven at, and only it")
		}
		ok, err := realDirs(root, path.Join(versionsRel(k, name), r.Ready.Commit, "files"))
		if err != nil {
			return Entry{}, err
		}
		if !ok {
			return Entry{}, fmt.Errorf("%w: the candidate %s of %s is not stored", ErrNotFound, r.Ready.Commit, name)
		}
	}
	next := slices.Clone(s.added)
	next[i] = e
	if err := s.writeIndex(root, next); err != nil {
		return Entry{}, err
	}
	s.added = next
	if err := pruneVersions(root, e); err != nil {
		return e.clone(), fmt.Errorf("library: saved the update of %s but could not delete its unused versions: %w", name, err)
	}
	return e.clone(), nil
}

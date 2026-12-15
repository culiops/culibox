package library

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"
)

// ErrChanged is a store write based on an entry that changed meanwhile: its
// current version is no longer the one the caller read, or it was removed
// (then the error is also ErrNotFound). The caller drops its result.
var ErrChanged = errors.New("library: the entry changed meanwhile")

// hasVersions reports a kind whose entries keep versions on disk and are
// updated: a skill and a plugin (an MCP entry holds no files).
func hasVersions(k Kind) bool { return k == KindSkill || k == KindPlugin }

// basedOnLocked is the index in s.added of the added skill or plugin name whose current
// commit is still basedOn. s.mu must be held.
func (s *Store) basedOnLocked(k Kind, name, basedOn string) (int, error) {
	if s.loadErr != nil {
		return -1, s.loadErr
	}
	if !hasVersions(k) {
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
// checks every file's sha256 against the inventory (copyTree). The next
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
		if copyMatches(root, path.Join(rel, "files"), *v.Inventory) == nil {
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
	if copyMatches(root, path.Join(rel, "files"), *v.Inventory) != nil {
		undo()
		return errors.New("library: the staged files are not the version's inventory")
	}
	return nil
}

// copyMatches checks the store folder rel, a version's files folder, against
// inv, as a session's copy (copyTree) would: its inventory (inventoryAt)
// must be inv exactly, and every folder in it must hold an inventoried file
// below it. An empty folder, or one holding only such folders, is a
// difference: the inventory does not list folders, and copyTree refuses
// them.
func copyMatches(root *os.Root, rel string, inv Inventory) error {
	got, err := inventoryAt(root, rel)
	if err != nil {
		return err
	}
	if !sameInventory(got, inv) {
		return errors.New("its files differ")
	}
	dirs := map[string]bool{}
	for _, f := range inv.Files {
		for d := path.Dir(f.Path); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	sub, err := root.OpenRoot(rel + "/")
	if err != nil {
		return err
	}
	defer sub.Close()
	return fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p == "." || !d.IsDir():
			return nil
		case !dirs[p]:
			return fmt.Errorf("the folder %s is not in the inventory", p)
		}
		return nil
	})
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

// RecheckReadyOf inventories the stored copy of prev's ready version again,
// under the store's lock, and returns the entry as stored afterwards. prev
// must still be the stored entry (ErrChanged otherwise, as SetUpdateOf). A
// copy that no longer gives its inventory (copyMatches), or that cannot be
// compared with the current version any more, is withdrawn: Ready,
// ReadyHead and Review go, while Candidate, FirstSeen and Sightings stay (the
// wait is not reset), and its folder is removed (pruneVersions), so the
// check fetches that version again (and blocks it if it still cannot be
// compared). A copy that matches gets Review as this build's comparison
// finds it (the row and "What is new" then agree). An entry with no ready
// version, or with nothing to change, is returned as it is. As SetUpdateOf,
// an error deleting the folder comes with the entry as stored.
func (s *Store) RecheckReadyOf(prev Entry) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i, err := s.unchangedLocked(prev)
	if err != nil {
		return Entry{}, err
	}
	e := s.added[i]
	if e.Update == nil || e.Update.Ready == nil {
		return e.clone(), nil
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return Entry{}, err
	}
	r := e.Update.Ready
	var matchErr error
	if r.Inventory == nil {
		matchErr = errors.New("no inventory")
	} else {
		matchErr = copyMatches(root, path.Join(versionsRel(e.Kind, e.Name), r.Commit, "files"), *r.Inventory)
	}
	root.Close()
	u := *e.clone().Update
	review := false
	if matchErr == nil {
		review, matchErr = s.reviewLocked(e, *r)
	}
	switch {
	case matchErr != nil:
		u.Ready, u.ReadyHead, u.Review = nil, "", false
	case review != u.Review:
		u.Review = review
	default:
		return e.clone(), nil
	}
	return s.setUpdateLocked(i, &u)
}

// reviewLocked is Compare(e's current version, v).Review() of their stored
// copies: whether v gains power over what e has. s.mu must be held.
func (s *Store) reviewLocked(e Entry, v Version) (bool, error) {
	if e.Version.Inventory == nil || v.Inventory == nil {
		return false, errors.New("no inventory to compare")
	}
	dir := func(commit string) string {
		return filepath.Join(s.dir, filepath.FromSlash(path.Join(versionsRel(e.Kind, e.Name), commit, "files")))
	}
	ch, err := Compare(*e.Version.Inventory, *v.Inventory, dir(e.Version.Commit), dir(v.Commit))
	if err != nil {
		return false, err
	}
	return ch.Review(), nil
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

// SwitchKind is what Switch does: update to the ready version, or go back to
// the previous one.
type SwitchKind int

const (
	SwitchUpdate SwitchKind = iota + 1
	SwitchBack
)

// The audit actions of a switch.
const (
	auditUpdated  = "updated"
	auditWentBack = "went_back"
	// auditDeclined is the row of "What is new" closed without updating
	// (Decline). It records the answer; nothing about the entry changes.
	auditDeclined = "declined"
)

var (
	// ErrNoPrevious is a go back to a version that is not the kept previous
	// one (none is kept, or the caller saw another).
	ErrNoPrevious = errors.New("library: that previous version is not kept")
	// ErrCopyDamaged is a switch to a stored copy that no longer gives its
	// version's inventory: a file changed, added, missing, made executable or
	// replaced by a link, or the folder gone. Nothing is switched.
	ErrCopyDamaged = errors.New("library: the stored copy of that version does not match its inventory")
)

// Switch changes the current version of the added skill name, on the user's
// click only (the two browser-only routes; nothing else calls it), and
// returns the version left and the version now current. Everything, from the
// checks to the prune, runs under the store's lock, so a daily pass, a
// removal or another switch cannot come between: a pass that read the entry
// before writes nothing for it afterwards (SetUpdateOf, PlaceVersionOf).
//
//   - SwitchUpdate: only with updates checked (on), while StateOf by now and
//     wait is "offer", the ready version is to and its stored Review is
//     review, the one the page showed (else ErrChanged: the user saw another
//     offer, or its wait is not over by this clock). review is ignored for
//     SwitchBack. The version
//     becomes Ready with Since now; the version left becomes the previous
//     one (the earlier previous version's folder goes); the offer and the
//     sightings not newer than the new version are cleared, and
//     WentBackFrom.
//   - SwitchBack: only to the kept previous version (ErrNoPrevious), whether
//     updates are checked or not. The version becomes the previous one with
//     Since now; no previous version is kept; WentBackFrom is the version
//     left, which is never offered again; the offer is cleared and its folder
//     goes, so the next pass decides again. Sightings keep their clocks (the
//     time this CuliBox first saw a version does not change by going back).
//
// Before anything is written, the folder switched to is inventoried again
// through the store's Root, refusing links, and must give the version's
// inventory exactly, with no folder that holds no inventoried file
// (copyMatches; else ErrCopyDamaged): the copy that was compared is the copy
// that is switched to, and a session's copy (copyTree) takes it. Then the audit row (action "updated" or "went_back")
// is written; a failed row aborts with nothing changed. The audited entry is
// the entry as it is after the switch, except that for a go back its
// Previous is the version left (as read before the switch, with its tag), so
// both rows name <from> by Previous and <to> by Version. A shipped entry is
// ErrShipped; an MCP server or a name not added, ErrNotFound.
//
// The versions nothing references any more are removed after the write; a
// failure there goes to the store's logf (SetLogf), not to the caller: the
// switch is done, and an error would tell the user it was not. The boot sweep
// and the next SetUpdate remove them.
func (s *Store) Switch(k Kind, name string, how SwitchKind, to string, review bool, actor string, now time.Time, wait time.Duration, on bool) (from, toV Version, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return Version{}, Version{}, s.loadErr
	}
	if slices.ContainsFunc(shipped, func(e Entry) bool { return e.Kind == k && e.Name == name }) {
		return Version{}, Version{}, fmt.Errorf("%w: %s", ErrShipped, name)
	}
	i := slices.IndexFunc(s.added, func(a Entry) bool { return a.Kind == k && a.Name == name })
	if !hasVersions(k) || i < 0 {
		return Version{}, Version{}, fmt.Errorf("%w: %s %s", ErrNotFound, k, name)
	}
	cur := s.added[i].clone()
	next := cur.clone()
	var u Update
	if cur.Update != nil {
		u = *next.Update
	}
	withdraw(&u)
	var target Version
	var action string
	audited := Entry{}
	switch how {
	case SwitchUpdate:
		if !on || StateOf(cur, on, now, wait).State != "offer" || cur.Update.Ready.Commit != to {
			return Version{}, Version{}, fmt.Errorf("%w: %s %s has no such update ready", ErrChanged, k, name)
		}
		if review != cur.Update.Review {
			// The page showed this update with another review (text only,
			// or "What is new" first): not the update the user was shown.
			return Version{}, Version{}, fmt.Errorf("%w: %s %s: the page showed another review", ErrChanged, k, name)
		}
		target, action = cur.Update.Ready.clone(), auditUpdated
		left := cur.Version.clone()
		next.Previous = &left
		next.Version = target.clone()
		next.Version.Since = now
		u.WentBackFrom = ""
		next.Update = &u
		u.Sightings = newerSightings(next, u.Sightings)
		audited = next.clone()
	case SwitchBack:
		if cur.Previous == nil || cur.Previous.Commit != to {
			return Version{}, Version{}, fmt.Errorf("%w: %s %s", ErrNoPrevious, k, name)
		}
		target, action = cur.Previous.clone(), auditWentBack
		next.Previous = nil
		next.Version = target.clone()
		next.Version.Since = now
		u.WentBackFrom = cur.Version.Commit
		next.Update = &u
		u.Sightings = newerSightings(next, u.Sightings)
		audited = next.clone()
		left := cur.Version.clone()
		audited.Previous = &left
	default:
		return Version{}, Version{}, fmt.Errorf("library: unknown switch %d", how)
	}
	if _, damaged := sanitizeUpdate(next); damaged != "" {
		return Version{}, Version{}, errors.New("library: the update bookkeeping is not valid")
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return Version{}, Version{}, err
	}
	defer root.Close()
	if target.Inventory == nil {
		return Version{}, Version{}, fmt.Errorf("%w: %s %s at %.12s has no inventory", ErrCopyDamaged, k, name, target.Commit)
	}
	if err := copyMatches(root, path.Join(versionsRel(k, name), target.Commit, "files"), *target.Inventory); err != nil {
		return Version{}, Version{}, fmt.Errorf("%w: %s %s at %.12s: %w", ErrCopyDamaged, k, name, target.Commit, err)
	}
	if how == SwitchUpdate {
		// The row promised what the stored Review says: an update this
		// build's comparison finds new power in, while the row says text
		// only, is not the update the user was shown (the next daily check
		// sets Review right).
		review, err := s.reviewLocked(cur, target)
		if err != nil {
			return Version{}, Version{}, fmt.Errorf("library: %s %s at %.12s could not be compared: %v", k, name, target.Commit, err)
		}
		if review && !cur.Update.Review {
			return Version{}, Version{}, fmt.Errorf("%w: %s %s: the update needs a review the row did not ask for", ErrChanged, k, name)
		}
	}
	if s.audit != nil {
		if err := s.audit(action, audited, actor); err != nil {
			return Version{}, Version{}, err
		}
	}
	all := slices.Clone(s.added)
	all[i] = next
	if err := s.writeIndex(root, all); err != nil {
		return Version{}, Version{}, err
	}
	s.added = all
	if err := pruneVersions(root, next); err != nil && s.logf != nil {
		s.logf("library: switched %s %s but could not delete its unused versions: %v", k, name, err)
	}
	return cur.Version.clone(), next.Version.clone(), nil
}

// Decline records that the user closed "What is new" for the update of the
// added skill name on offer, without updating (#446): one audit row (action
// "declined", the detail of an update, <from> the current version and <to> the
// ready one) and nothing else. It never writes library.json, never changes a
// version and never switches. It records only what the page shows "What is
// new" for: updates checked (on), StateOf by now and wait "offer", the stored
// Review set and the ready version is to; anything else is ErrChanged with
// nothing written, so a request cannot put a row in the log for an update
// that is not on offer. A shipped entry is ErrShipped; an MCP server or a name
// not added, ErrNotFound. It runs under the store's lock, so it reads the same
// entry a switch would. A failed row is returned.
func (s *Store) Decline(k Kind, name, to, actor string, now time.Time, wait time.Duration, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return s.loadErr
	}
	if slices.ContainsFunc(shipped, func(e Entry) bool { return e.Kind == k && e.Name == name }) {
		return fmt.Errorf("%w: %s", ErrShipped, name)
	}
	i := slices.IndexFunc(s.added, func(a Entry) bool { return a.Kind == k && a.Name == name })
	if !hasVersions(k) || i < 0 {
		return fmt.Errorf("%w: %s %s", ErrNotFound, k, name)
	}
	cur := s.added[i].clone()
	if !on || StateOf(cur, on, now, wait).State != "offer" || cur.Update == nil || cur.Update.Ready == nil ||
		!cur.Update.Review || cur.Update.Ready.Commit != to {
		return fmt.Errorf("%w: %s %s has no such update on offer with a review", ErrChanged, k, name)
	}
	if s.audit == nil {
		return nil
	}
	// The row names <from> by Previous and <to> by Version, as an update's.
	audited := cur.clone()
	left := cur.Version.clone()
	audited.Previous = &left
	audited.Version = cur.Update.Ready.clone()
	return s.audit(auditDeclined, audited, actor)
}

// newerSightings is ss without the sightings that are not newer than e's
// current version: its own commit, the commit gone back from, and on a tag
// line every tag not above the pinned one. The row then never waits for or
// offers a version it has, or one older (the next check would drop them too).
func newerSightings(e Entry, ss []Sighting) []Sighting {
	mode, _ := FollowsOf(e)
	var went string
	if e.Update != nil {
		went = e.Update.WentBackFrom
	}
	out := slices.DeleteFunc(slices.Clone(ss), func(sg Sighting) bool {
		return sg.Commit == e.Version.Commit || (went != "" && sg.Commit == went) ||
			(mode == followTags && cmpTags(sg.Tag, e.Version.Tag) <= 0)
	})
	if len(out) == 0 {
		return nil
	}
	return out
}

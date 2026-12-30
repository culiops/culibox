// Package pastsessions is the host's own record of the conversations CuliBox
// started: how each was started, kept in one file in the data folder. It holds
// no message text and no secret value.
//
// A box chooses the conversation id it reports, so an entry belongs to a place
// (chosen by the host) plus the id: no id reaches an entry of another place. In
// its own place a reported id never changes an entry that is there, and it is
// the first to go: what boxes report costs no conversation the host gave its id.
// Each place is bounded. Past the bound over all places the largest place
// loses an entry, so a place never loses one to a place larger than itself.
package pastsessions

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// Place is where a conversation lives: "host:<account>" or
// "box:<conversations key>".
type Place string

const (
	hostPrefix = "host:"
	boxPrefix  = "box:"
)

// HostPlace is the place of a Host account's conversations.
func HostPlace(name string) Place {
	if name == "" {
		name = account.Default
	}
	return Place(hostPrefix + name)
}

// BoxPlace is the place of one box conversations folder.
func BoxPlace(key string) Place { return Place(boxPrefix + key) }

// runtime is the only runtime an entry of p may have, "" for a malformed place.
// A box conversation is never a Host one, and the reverse.
func (p Place) runtime() string {
	if name, ok := strings.CutPrefix(string(p), hostPrefix); ok {
		if name == account.Default || account.ValidName(name) == nil {
			return config.RuntimeHost
		}
		return ""
	}
	if conv, ok := strings.CutPrefix(string(p), boxPrefix); ok && len(conv) == 12 && strings.Trim(conv, "0123456789abcdef") == "" {
		return config.RuntimeBox
	}
	return ""
}

// ErrNewerVersion is in Err when a newer CuliBox wrote the file. The record
// then lives in memory only.
var ErrNewerVersion = errors.New("written by a newer CuliBox")

// Entry is one conversation and how it was started.
type Entry struct {
	Place          Place          `json:"place"`
	AgentSessionID string         `json:"agent_session_id"`
	Project        string         `json:"project"`
	Cwd            string         `json:"cwd"`
	Workspace      string         `json:"workspace,omitempty"` // real path the box key was made of
	Runtime        string         `json:"runtime"`
	CloneOf        string         `json:"clone_of,omitempty"`
	Account        string         `json:"account"` // canonical name
	Options        map[string]any `json:"options,omitempty"`
	Replyable      *bool          `json:"replyable,omitempty"` // nil: not known
	Name           string         `json:"name,omitempty"`      // only one the person gave
	HostOwnLogin   []string       `json:"host_own_login,omitempty"`
	HostOwnActor   string         `json:"host_own_actor,omitempty"`
	// HostAckSaved: the Host start relied on the project being saved as Host, so
	// nobody confirmed it then. Records from before lack it and read false.
	HostAckSaved bool `json:"host_ack_saved,omitempty"`
	// HostAckKinds: the credential kinds covered by the acknowledgement of the
	// Host start. Empty is "none"; absent (nil) is not known, as in records from
	// before.
	HostAckKinds []string        `json:"host_ack_kinds,omitzero"`
	Launch       json.RawMessage `json:"-"` // stored once per content, under "launches"
	Started      time.Time       `json:"started"`
	LastActivity time.Time       `json:"last_activity"`
	Seen         bool            `json:"seen,omitempty"` // its transcript was found once
	// Reported: a boxed agent named the id, the host did not give it. It says
	// nothing about how the conversation was started.
	Reported bool `json:"reported,omitempty"`
}

const (
	maxPerPlace = 300
	maxEntries  = 2000
	// Never-seen entries a full place keeps before the oldest of them goes: an
	// id is known before its file exists, and a session nobody used has none.
	maxNeverSeen = 20

	maxPath    = 4096 // Cwd, Workspace
	maxName    = 1024
	maxOptions = 16 << 10 // as JSON
	maxLaunch  = 64 << 10

	fileVersion = 1
	touchEvery  = time.Minute
	flushEvery  = 5 * time.Second
)

type record struct {
	Entry
	seq uint64 // order of arrival, for equal times
}

// diskEntry is an Entry in the file, with its launch facts by hash.
type diskEntry struct {
	Entry
	LaunchRef string `json:"launch,omitempty"`
}

type diskFile struct {
	Version  int                        `json:"version"`
	Launches map[string]json.RawMessage `json:"launches"`
	Entries  []diskEntry                `json:"entries"`
}

// Store is the record. Only Open and Flush touch the disk.
type Store struct {
	path string

	flushMu sync.Mutex // one write at a time; never taken under mu
	unread  bool       // reading failed, the content is unknown; under flushMu

	mu      sync.Mutex
	places  map[Place]map[string]*record
	total   int
	seq     uint64
	dirty   bool
	gen     uint64 // counts the changes
	readErr error
	newer   bool // a newer CuliBox wrote the file: never write over it
	aside   bool // the file on disk is corrupt: keep it as .bad first
}

// Open reads the record at path. It never fails: see Err.
func Open(path string) *Store {
	s := &Store{path: path, places: map[Place]map[string]*record{}}
	s.load()
	return s
}

// Err is why the file could not be read, nil when it was read or is missing.
func (s *Store) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readErr
}

// load reads the file and merges it under what was recorded meanwhile. The
// error is one that says nothing about the content (permission, I/O): the file
// is then left as it is and read again before the first write.
func (s *Store) load() error {
	b, err := os.ReadFile(s.path)
	missing := errors.Is(err, fs.ErrNotExist)
	s.unread = err != nil && !missing
	var entries []Entry
	if err == nil {
		entries, err = parse(b)
	}
	if missing {
		err = nil
	}
	if err != nil {
		err = fmt.Errorf("past sessions: %s: %w", s.path, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.readErr = err
	s.newer = errors.Is(err, ErrNewerVersion)
	s.aside = err != nil && !s.unread && !s.newer
	s.merge(entries)
	s.gen++
	if s.unread {
		return err
	}
	return nil
}

// merge adds what the file holds; what is already in memory is newer.
func (s *Store) merge(entries []Entry) {
	for _, e := range entries {
		if r := s.places[e.Place][e.AgentSessionID]; r != nil {
			mem := r.Entry
			r.Entry = e
			s.put(mem)
		} else {
			s.put(e)
		}
	}
	for p := range s.places {
		s.trim(p, "")
	}
	s.trimTotal("", "")
}

func parse(b []byte) ([]Entry, error) {
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return nil, err
	}
	if head.Version > fileVersion {
		return nil, fmt.Errorf("%w (version %d)", ErrNewerVersion, head.Version)
	}
	if head.Version != fileVersion {
		return nil, fmt.Errorf("no known version (%d)", head.Version)
	}
	var f struct {
		Launches map[string]json.RawMessage `json:"launches"`
		Entries  []json.RawMessage          `json:"entries"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	var out []Entry
	for _, raw := range f.Entries {
		var d diskEntry
		if json.Unmarshal(raw, &d) != nil || !valid(d.Entry) {
			continue
		}
		d.Launch = compact(f.Launches[d.LaunchRef])
		out = append(out, d.Entry)
	}
	return out, nil
}

func valid(e Entry) bool {
	rt := e.Place.runtime()
	if rt == "" || e.Runtime != rt || !launcher.ValidResumeID(e.AgentSessionID) {
		return false
	}
	if len(e.Cwd) > maxPath || len(e.Workspace) > maxPath || len(e.Name) > maxName {
		return false
	}
	o, err := json.Marshal(e.Options)
	return err == nil && len(o) <= maxOptions
}

// compact is a private copy of raw in one form, nil when there is none or it is
// too large to keep.
func compact(raw json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	if len(raw) == 0 || json.Compact(&b, raw) != nil || b.Len() > maxLaunch || b.String() == "null" {
		return nil
	}
	return b.Bytes()
}

func cloneValue(v any) any {
	switch v := v.(type) {
	case map[string]any:
		return cloneMap(v)
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = cloneValue(v[i])
		}
		return out
	case []string:
		return slices.Clone(v)
	}
	return v
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneValue(v)
	}
	return out
}

// copyEntry shares nothing a caller could change.
func copyEntry(e Entry) Entry {
	e.Options = cloneMap(e.Options)
	e.HostAckKinds = slices.Clone(e.HostAckKinds)
	if e.Replyable != nil {
		on := *e.Replyable
		e.Replyable = &on
	}
	e.HostOwnLogin = slices.Clone(e.HostOwnLogin)
	e.Launch = slices.Clone(e.Launch)
	return e
}

// put merges e into its place without applying a bound. A reported entry changes
// nothing that is there.
func (s *Store) put(e Entry) {
	m := s.places[e.Place]
	if m == nil {
		m = map[string]*record{}
		s.places[e.Place] = m
	}
	old := m[e.AgentSessionID]
	if old == nil {
		s.seq++
		m[e.AgentSessionID] = &record{Entry: e, seq: s.seq}
		s.total++
		return
	}
	if e.Reported {
		return
	}
	if e.Started.IsZero() || (!old.Started.IsZero() && old.Started.Before(e.Started)) {
		e.Started = old.Started
	}
	if old.LastActivity.After(e.LastActivity) {
		e.LastActivity = old.LastActivity
	}
	if e.Name == "" {
		e.Name = old.Name
	}
	e.Seen = e.Seen || old.Seen
	old.Entry = e
}

// older orders entries by last activity, then by arrival.
func older(a, b *record) int {
	at := func(r *record) time.Time {
		if r.LastActivity.IsZero() {
			return r.Started
		}
		return r.LastActivity
	}
	return cmp.Or(at(a).Compare(at(b)), cmp.Compare(a.seq, b.seq))
}

// dropOne removes one entry of p, never the one named keep if another can go: the
// oldest reported one, whatever else is known of it. With none, the oldest
// never-seen one when there are more than maxNeverSeen of them, else the oldest
// seen one.
func (s *Store) dropOne(p Place, keep string) {
	var reported, seen, unseen *record
	n := 0
	for id, r := range s.places[p] {
		worst := &seen
		switch {
		case r.Reported:
			worst = &reported
		case !r.Seen:
			worst = &unseen
			n++
		}
		if id != keep && (*worst == nil || older(r, *worst) < 0) {
			*worst = r
		}
	}
	worst := seen
	kept := s.places[p][keep]
	if reported != nil {
		worst = reported
	} else if kept != nil && kept.Reported {
		worst = kept
	} else if unseen != nil && (n > maxNeverSeen || seen == nil) {
		worst = unseen
	}
	if worst == nil {
		worst = kept
	}
	if worst != nil {
		s.remove(p, worst.AgentSessionID)
	}
}

func (s *Store) trim(p Place, keep string) {
	for len(s.places[p]) > maxPerPlace {
		s.dropOne(p, keep)
	}
}

// trimTotal takes from the largest place until the bound over all holds: from the
// one with the most reported entries while there are any. put and keep are the
// entry just recorded: on a tie its place pays.
func (s *Store) trimTotal(put Place, keep string) {
	for s.total > maxEntries {
		size, reported := map[Place]int{}, map[Place]int{}
		for p, m := range s.places {
			size[p] = len(m)
			for _, r := range m {
				if r.Reported {
					reported[p]++
				}
			}
		}
		if len(reported) > 0 {
			size = reported
		}
		var largest Place
		for p, n := range size {
			if n > size[largest] || (n == size[largest] && p < largest) {
				largest = p
			}
		}
		id := ""
		if size[put] == size[largest] {
			largest = put
		}
		if largest == put {
			id = keep
		}
		s.dropOne(largest, id)
	}
}

func (s *Store) remove(p Place, id string) {
	delete(s.places[p], id)
	s.total--
	if len(s.places[p]) == 0 {
		delete(s.places, p)
	}
}

// Put records e, merged with what its place already holds for the id: the
// earliest Started, the given Name and Seen stay. A reported e leaves an entry
// that is there as it is. Launch facts over 64 KiB are dropped. false means
// nothing was recorded: the place, id or runtime is malformed, or Cwd, Workspace,
// Name or Options is too large. That is a caller's mistake to log, not a full
// record.
func (s *Store) Put(e Entry) bool {
	if !valid(e) {
		return false
	}
	e = copyEntry(e)
	e.Launch = compact(e.Launch)
	// Wall clock: a monotonic reading stops while a laptop sleeps.
	e.Started, e.LastActivity = e.Started.Round(0), e.LastActivity.Round(0)
	s.mu.Lock()
	defer s.mu.Unlock()
	added := s.places[e.Place][e.AgentSessionID] == nil
	s.put(e)
	if added {
		s.trim(e.Place, e.AgentSessionID)
		s.trimTotal(e.Place, e.AgentSessionID)
	}
	s.changedLocked()
	return true
}

// Get returns a copy of the entry of id at p.
func (s *Store) Get(p Place, id string) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.places[p][id]
	if r == nil {
		return Entry{}, false
	}
	return copyEntry(r.Entry), true
}

// List returns copies of all entries, the latest activity first.
func (s *Store) List() []Entry {
	s.mu.Lock()
	out := make([]Entry, 0, s.total)
	for _, m := range s.places {
		for _, r := range m {
			out = append(out, copyEntry(r.Entry))
		}
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b Entry) int {
		return cmp.Or(b.LastActivity.Compare(a.LastActivity),
			cmp.Compare(a.Place, b.Place), cmp.Compare(a.AgentSessionID, b.AgentSessionID))
	})
	return out
}

// change runs f on an existing entry; f reports whether it changed it.
func (s *Store) change(p Place, id string, f func(*record) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.places[p][id]; r != nil && f(r) {
		s.changedLocked()
	}
}

// Touch moves the last activity forward, at most once a minute.
func (s *Store) Touch(p Place, id string, at time.Time) {
	at = at.Round(0)
	s.change(p, id, func(r *record) bool {
		if at.Sub(r.LastActivity) < touchEvery {
			return false
		}
		r.LastActivity = at
		return true
	})
}

// SetName records the name the person gave; one too large is ignored.
func (s *Store) SetName(p Place, id, name string) {
	if len(name) > maxName {
		return
	}
	s.change(p, id, func(r *record) bool {
		changed := r.Name != name
		r.Name = name
		return changed
	})
}

// MarkSeen records that the transcript was found.
func (s *Store) MarkSeen(p Place, id string) {
	s.change(p, id, func(r *record) bool {
		changed := !r.Seen
		r.Seen = true
		return changed
	})
}

// SetReplyable records whether replies are on now. Of a reported entry nothing is
// known of its start, this included.
func (s *Store) SetReplyable(p Place, id string, on bool) {
	s.change(p, id, func(r *record) bool {
		if r.Reported || r.Replyable != nil && *r.Replyable == on {
			return false
		}
		r.Replyable = &on
		return true
	})
}

// Generation is another number after each change of the record.
func (s *Store) Generation() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen
}

// changedLocked notes a change: there is something to write. mu is held.
func (s *Store) changedLocked() {
	s.dirty = true
	s.gen++
}

// Remove drops the entry of id at p.
func (s *Store) Remove(p Place, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.places[p][id] != nil {
		s.remove(p, id)
		s.changedLocked()
	}
}

// Rekey moves the entries of one place to another of the same kind; an entry
// already at to wins, unless it is only reported and the other is not. A Host
// entry takes the account of to. A box key does not name its account, so for box
// places Account stays and the caller maps it.
func (s *Store) Rekey(from, to Place) {
	if from == to || to.runtime() == "" || from.runtime() != to.runtime() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, r := range s.places[from] {
		if won := s.places[to][id]; won == nil || won.Reported {
			e := r.Entry
			e.Place = to
			if name, ok := strings.CutPrefix(string(to), hostPrefix); ok {
				e.Account = name
			}
			s.put(e)
		}
		s.remove(from, id)
		s.changedLocked()
	}
	s.trim(to, "")
}

// Flush writes the record if it changed. A file a newer CuliBox wrote is left
// alone, a corrupt one is first kept as <path>.bad, and one that cannot be read
// is read again and not written over until that works.
func (s *Store) Flush() error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	if s.unread {
		if err := s.load(); err != nil {
			return err
		}
	}

	s.mu.Lock()
	if !s.dirty || s.newer {
		s.mu.Unlock()
		return nil
	}
	entries := make([]Entry, 0, s.total)
	for _, m := range s.places {
		for _, r := range m {
			entries = append(entries, r.Entry) // maps and slices in it are never changed in place
		}
	}
	aside := s.aside
	s.dirty = false
	s.mu.Unlock()

	err := s.write(entries, aside)
	if err != nil {
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
	}
	return err
}

func (s *Store) write(entries []Entry, aside bool) error {
	slices.SortFunc(entries, func(a, b Entry) int {
		return cmp.Or(cmp.Compare(a.Place, b.Place), cmp.Compare(a.AgentSessionID, b.AgentSessionID))
	})
	f := diskFile{Version: fileVersion, Launches: map[string]json.RawMessage{}, Entries: make([]diskEntry, len(entries))}
	for i, e := range entries {
		f.Entries[i].Entry = e
		if e.Launch != nil {
			sum := sha256.Sum256(e.Launch)
			ref := hex.EncodeToString(sum[:])
			f.Launches[ref] = e.Launch
			f.Entries[i].LaunchRef = ref
		}
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	// The new file is on disk before the corrupt one moves, so a failed write
	// leaves it where the next run finds it.
	tmp := s.path + ".tmp"
	if err := writeSynced(tmp, b); err != nil {
		return err
	}
	if aside {
		if err := os.Rename(s.path, s.path+".bad"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		s.mu.Lock()
		s.aside = false
		s.mu.Unlock()
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(s.path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// writeSynced makes a new 0600 file at path.
func writeSynced(path string, b []byte) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Run writes changes at most every 5 s, and once more when ctx ends.
func (s *Store) Run(ctx context.Context) {
	t := time.NewTicker(flushEvery)
	defer t.Stop()
	last := ""
	flush := func() {
		msg := ""
		if err := s.Flush(); err != nil {
			msg = err.Error()
		}
		if msg != "" && msg != last {
			log.Printf("past sessions: not written: %s", msg)
		}
		last = msg
	}
	for {
		select {
		case <-ctx.Done():
			flush()
			return
		case <-t.C:
			flush()
		}
	}
}

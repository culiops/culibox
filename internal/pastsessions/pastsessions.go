// Package pastsessions is the host's own record of the conversations CuliBox
// started: how each was started, kept in one file in the data folder. It holds
// no message text and no secret value.
//
// A box chooses the conversation id it reports, so an entry belongs to a place
// (chosen by the host) plus the id, and nothing done in one place changes
// another place's entries.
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

// Entry is one conversation and how it was started.
type Entry struct {
	Place          Place           `json:"place"`
	AgentSessionID string          `json:"agent_session_id"`
	Project        string          `json:"project"`
	Cwd            string          `json:"cwd"`
	Workspace      string          `json:"workspace,omitempty"` // real path the box key was made of
	Runtime        string          `json:"runtime"`
	CloneOf        string          `json:"clone_of,omitempty"`
	Account        string          `json:"account"` // canonical name
	Options        map[string]any  `json:"options,omitempty"`
	Name           string          `json:"name,omitempty"` // only one the person gave
	HostOwnLogin   []string        `json:"host_own_login,omitempty"`
	HostOwnActor   string          `json:"host_own_actor,omitempty"`
	Launch         json.RawMessage `json:"-"` // stored once per content, under "launches"
	Started        time.Time       `json:"started"`
	LastActivity   time.Time       `json:"last_activity"`
	Seen           bool            `json:"seen,omitempty"` // its transcript was found once
}

const (
	maxPerPlace = 300
	// Past maxEntries in all, the place that takes a new entry drops one of
	// its own, down to minPerPlace. Another place never pays, so the file can
	// hold maxEntries plus minPerPlace per place; the host chooses the places.
	maxEntries  = 2000
	minPerPlace = 30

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
	path    string
	openErr error // set by Open only
	newer   bool  // a newer CuliBox wrote the file: never write over it

	flushMu sync.Mutex // one write at a time; never taken under mu

	mu     sync.Mutex
	places map[Place]map[string]*record
	total  int
	seq    uint64
	dirty  bool
	aside  bool // the file on disk was not read: keep it as .bad first
}

// Open reads the record at path. It never fails: see Err.
func Open(path string) *Store {
	s := &Store{path: path, places: map[Place]map[string]*record{}}
	if err := s.load(); err != nil {
		s.openErr = fmt.Errorf("past sessions: %s: %w", path, err)
		s.aside = !s.newer
	}
	return s
}

// Err is why the file could not be read, nil when it was read or is missing.
func (s *Store) Err() error { return s.openErr }

func (s *Store) load() error {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return err
	}
	if head.Version > fileVersion {
		s.newer = true
		return fmt.Errorf("written by a newer CuliBox (version %d)", head.Version)
	}
	if head.Version != fileVersion {
		return fmt.Errorf("no known version (%d)", head.Version)
	}
	var f struct {
		Launches map[string]json.RawMessage `json:"launches"`
		Entries  []json.RawMessage          `json:"entries"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	for _, raw := range f.Entries {
		var d diskEntry
		if json.Unmarshal(raw, &d) != nil || !valid(d.Entry) {
			continue
		}
		d.Launch = compact(f.Launches[d.LaunchRef])
		s.put(d.Entry)
	}
	for p := range s.places {
		s.trim(p, "")
	}
	return nil
}

func valid(e Entry) bool {
	rt := e.Place.runtime()
	return rt != "" && e.Runtime == rt && launcher.ValidResumeID(e.AgentSessionID)
}

// compact is a private copy of raw in one form, nil when there is none.
func compact(raw json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	if len(raw) == 0 || json.Compact(&b, raw) != nil || b.String() == "null" {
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
	e.HostOwnLogin = slices.Clone(e.HostOwnLogin)
	e.Launch = slices.Clone(e.Launch)
	return e
}

// put merges e into its place without applying a bound.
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

// older orders entries for removal: never-seen first, then the oldest.
func older(a, b *record) int {
	if a.Seen != b.Seen {
		if a.Seen {
			return 1
		}
		return -1
	}
	at := func(r *record) time.Time {
		if r.LastActivity.IsZero() {
			return r.Started
		}
		return r.LastActivity
	}
	return cmp.Or(at(a).Compare(at(b)), cmp.Compare(a.seq, b.seq))
}

// dropOldest removes one entry of p, never the one named keep.
func (s *Store) dropOldest(p Place, keep string) {
	var worst *record
	for id, r := range s.places[p] {
		if id != keep && (worst == nil || older(r, worst) < 0) {
			worst = r
		}
	}
	if worst != nil {
		s.remove(p, worst.AgentSessionID)
	}
}

func (s *Store) trim(p Place, keep string) {
	for len(s.places[p]) > maxPerPlace {
		s.dropOldest(p, keep)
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
// earliest Started, the given Name and Seen stay. A malformed entry is ignored.
func (s *Store) Put(e Entry) {
	if !valid(e) {
		return
	}
	e = copyEntry(e)
	e.Launch = compact(e.Launch)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.put(e)
	s.trim(e.Place, e.AgentSessionID)
	for s.total > maxEntries && len(s.places[e.Place]) > minPerPlace {
		s.dropOldest(e.Place, e.AgentSessionID)
	}
	s.dirty = true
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
		s.dirty = true
	}
}

// Touch moves the last activity forward, at most once a minute.
func (s *Store) Touch(p Place, id string, at time.Time) {
	s.change(p, id, func(r *record) bool {
		if at.Sub(r.LastActivity) < touchEvery {
			return false
		}
		r.LastActivity = at
		return true
	})
}

// SetName records the name the person gave.
func (s *Store) SetName(p Place, id, name string) {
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

// Remove drops the entry of id at p.
func (s *Store) Remove(p Place, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.places[p][id] != nil {
		s.remove(p, id)
		s.dirty = true
	}
}

// Rekey moves the entries of one place to another of the same kind; an entry
// already at to wins.
func (s *Store) Rekey(from, to Place) {
	if from == to || to.runtime() == "" || from.runtime() != to.runtime() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, r := range s.places[from] {
		if s.places[to][id] == nil {
			e := r.Entry
			e.Place = to
			s.put(e)
		}
		s.remove(from, id)
		s.dirty = true
	}
	s.trim(to, "")
}

// Flush writes the record if it changed. A file a newer CuliBox wrote is left
// alone; one that could not be read is first kept as <path>.bad.
func (s *Store) Flush() error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	s.mu.Lock()
	if !s.dirty || s.newer {
		s.mu.Unlock()
		return nil
	}
	entries := make([]Entry, 0, s.total)
	for _, m := range s.places {
		for _, r := range m {
			entries = append(entries, r.Entry) // stored values are never changed in place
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
	if aside {
		if err := os.Rename(s.path, s.path+".bad"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		s.mu.Lock()
		s.aside = false
		s.mu.Unlock()
	}
	return writeFile(s.path, b)
}

// writeFile replaces path atomically with a 0600 file.
func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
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

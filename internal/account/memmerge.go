package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/boxread"
)

// An inheriting account whose project memory is still a folder of its own
// ("split", from before #459 or made while inherit was off) is merged into the
// default account's same project memory. It is a migration (docs/UPGRADING.md,
// "the migration rule"): it runs only once serve has set the hooks, after the
// upgrade backup, never from Open, and so never from init or doctor.

const (
	// mergeStatusFile records, per "<account>/<slug>", why a project stays
	// split. culibox doctor reads it; an entry goes away once merged.
	mergeStatusFile = "memory-merge-status.json"
	// mergeBackupPrefix names <data>/backups/memory-merge-<YYYY-MM-DD>. It must
	// never end in upgradebackup's "-<UTC stamp>", or its retention removes it.
	mergeBackupPrefix = "memory-merge-"
	// ReasonLive is why an account with a running host session is skipped.
	ReasonLive = "a host session of this account is running"
	// statusReadMax caps the status file a reader loads.
	statusReadMax = 1 << 20
)

// MergeHooks are what serve hands the Store so it may merge split memory:
// Live says whether a host session of the account runs (asked without the
// Store's lock held), Audit records one memory_merge row, Now is the clock.
type MergeHooks struct {
	Live  func(account string) bool
	Audit func(account, detail string) error
	Now   func() time.Time
}

func (h *MergeHooks) live(name string) bool { return h.Live != nil && h.Live(name) }

func (h *MergeHooks) now() time.Time {
	if h.Now == nil {
		return time.Now()
	}
	return h.Now()
}

// MergeOutcome is what happened to one split project. Merged means the notes
// moved into the default memory (audited); Reason, when set, is why the
// project is not shared yet: not merged, or merged but not linked. It keeps a
// status entry either way.
type MergeOutcome struct {
	Account, Slug, Reason string
	Merged                bool
	Notes                 int    // notes newly written into the default memory
	Kept                  int    // top-level entries that are not notes, kept in the backup only
	Backup                string // the backup folder holding the tar and the old folder
}

// LogLine is the outcome as one log line.
func (o MergeOutcome) LogLine() string {
	if o.Merged && o.Reason != "" {
		return fmt.Sprintf("memory merge: account %q project %s: %s; backup in %s", o.Account, o.Slug, o.Reason, o.Backup)
	}
	if o.Merged {
		return fmt.Sprintf("memory merge: account %q project %s: %s written into the default memory; backup in %s",
			o.Account, o.Slug, o.detail(), o.Backup)
	}
	return fmt.Sprintf("memory merge: account %q project %s keeps its own memory: %s", o.Account, o.Slug, o.Reason)
}

// detail is the audit row's text: counts only, never content.
func (o MergeOutcome) detail() string {
	d := notesWord(o.Notes)
	switch {
	case o.Kept == 1:
		d += ", 1 other file kept in backup"
	case o.Kept > 1:
		d += fmt.Sprintf(", %d other files kept in backup", o.Kept)
	}
	return d
}

func notesWord(n int) string {
	if n == 1 {
		return "1 note"
	}
	return fmt.Sprintf("%d notes", n)
}

// SetMemoryMerge turns the merge on. Only serve calls it.
func (s *Store) SetMemoryMerge(h MergeHooks) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.merge = &h
}

func (s *Store) currentMerge() *MergeHooks {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.merge == nil {
		return nil
	}
	h := *s.merge
	return &h
}

// mergeableLocked reports whether a's memory should be the default's: a Claude
// account that inherits, or the combined claude-box whatever its tick.
func (s *Store) mergeableLocked(a Account) bool {
	return a.Provider == ProviderClaude && (a.InheritPersonal || s.personalNow().Canonical(a.Name) == Default)
}

// MergeSplitMemory merges every split project of every inheriting Claude
// account and returns what happened to each; nil when the hooks are not set. The
// status file is rewritten to hold exactly the projects that stay split. The
// combined claude-box is left to MergeCombinedMemory, its entries too.
func (s *Store) MergeSplitMemory() []MergeOutcome {
	h := s.currentMerge()
	if h == nil {
		return nil
	}
	s.mu.Lock()
	var names []string
	for n, a := range s.byName {
		if s.mergeableLocked(a) && s.personalNow().Canonical(n) == n {
			names = append(names, n)
		}
	}
	s.mu.Unlock()
	sort.Strings(names)
	live := make(map[string]bool, len(names))
	unread := map[string]bool{}
	for _, n := range names {
		live[n] = h.live(n) // never under s.mu: Live may ask the Store
	}
	now := h.now()
	s.mu.Lock()
	var outs []MergeOutcome
	for _, n := range names {
		o, err := s.mergeAccountLocked(n, live[n], now)
		if err != nil {
			unread[n] = true
			log.Printf("memory merge: account %q: %v", n, err)
		}
		outs = append(outs, o...)
	}
	s.recordStatusLocked(outs, func(k string) bool {
		acct, _, _ := strings.Cut(k, "/")
		return !unread[acct] && s.personalNow().Canonical(acct) == acct
	}, now)
	s.mu.Unlock()
	auditMerged(h, outs)
	return outs
}

// MergeCombinedMemory is MergeSplitMemory for the combined claude-box alone;
// nil when not combined or the hooks are not set. With an error its projects
// could not be looked at.
func (s *Store) MergeCombinedMemory() ([]MergeOutcome, error) {
	if s.Canonical(BoxAccount) != Default {
		return nil, nil
	}
	return s.mergeAccount(BoxAccount)
}

// WithMemory calls write with the folder notes meant for the memory folder
// source go to: source itself, but the default account's folder of the same
// project for one of the combined claude-box. No memory folder is merged until
// write returns: a note written into a folder that is being moved away would be
// in the backup only. old is claude-box's own folder of that project ("" when it
// can have none): what is in it still has to be merged, or it is gone or a link.
// write must not call the Store.
func (s *Store) WithMemory(source string, write func(dir, old string) error) error {
	s.memMu.Lock()
	defer s.memMu.Unlock()
	if from := s.CombinedDir(); from != "" { // asked with memMu held: until write returns nothing is merged
		from, def := filepath.Join(from, projectsDir), filepath.Join(s.defaultDir, projectsDir)
		if rel, ok := below(source, from); ok {
			return write(filepath.Join(def, rel), source)
		}
		if rel, ok := below(source, def); ok {
			return write(source, filepath.Join(from, rel))
		}
	}
	return write(source, "")
}

// below is p's path under base, by base's name or by what it resolves to.
func below(p, base string) (rel string, ok bool) {
	bases := []string{base}
	if real, err := filepath.EvalSymlinks(base); err == nil {
		bases = append(bases, real)
	}
	for _, b := range bases {
		if rel, err := filepath.Rel(b, p); err == nil && rel != "." && filepath.IsLocal(rel) {
			return rel, true
		}
	}
	return "", false
}

// mergeInherited is mergeAccount for a caller that has no use for the error: it
// is logged.
func (s *Store) mergeInherited(name string) {
	if _, err := s.mergeAccount(name); err != nil {
		log.Printf("memory merge: account %q: %v", name, err)
	}
}

// mergeAccount is MergeSplitMemory for one account, with each outcome logged.
// The error is the caller's to log: the worker comes back every 20 s.
func (s *Store) mergeAccount(name string) ([]MergeOutcome, error) {
	h := s.currentMerge()
	if h == nil {
		return nil, nil
	}
	live := h.live(name)
	now := h.now()
	s.mu.Lock()
	outs, err := s.mergeAccountLocked(name, live, now)
	s.recordStatusLocked(outs, func(k string) bool { return err == nil && strings.HasPrefix(k, name+"/") }, now)
	s.mu.Unlock()
	for _, o := range outs {
		log.Print(o.LogLine())
	}
	auditMerged(h, outs)
	return outs, err
}

func auditMerged(h *MergeHooks, outs []MergeOutcome) {
	if h.Audit == nil {
		return
	}
	for _, o := range outs {
		if !o.Merged {
			continue
		}
		if err := h.Audit(o.Account, o.Slug+": "+o.detail()); err != nil {
			log.Printf("memory merge: audit row for account %q project %s not written: %v", o.Account, o.Slug, err)
		}
	}
}

// mergeAccountLocked merges each split project of name, or reports each as
// skipped when live. An account that is not mergeable or has no plain config
// folder has nothing to merge. An error means its projects could not be listed.
func (s *Store) mergeAccountLocked(name string, live bool, now time.Time) ([]MergeOutcome, error) {
	a, ok := s.byName[name]
	if !ok || !s.mergeableLocked(a) {
		return nil, nil
	}
	cr, err := s.openAccountClaude(name)
	if err != nil || cr == nil {
		return nil, err
	}
	defer cr.Close()
	slugs, err := splitSlugs(cr)
	if err != nil {
		return nil, err
	}
	var outs []MergeOutcome
	for _, slug := range slugs {
		switch {
		case s.sharedMemory(cr, slug): // the default's folder leads here: nothing to merge
		case live:
			outs = append(outs, MergeOutcome{Account: name, Slug: slug, Reason: ReasonLive})
		default:
			outs = append(outs, s.mergeProjectLocked(cr, name, slug, now))
		}
	}
	return outs, nil
}

// sharedMemory reports whether the account's memory folder of slug and the
// default's are one folder.
func (s *Store) sharedMemory(cr *os.Root, slug string) bool {
	own, err := cr.Lstat(memRel(slug))
	if err != nil {
		return false
	}
	def, err := os.Stat(s.defaultMemory(slug))
	return err == nil && os.SameFile(own, def)
}

// openAccountClaude opens <data>/accounts/<name>/claude when every part of it
// is a plain folder; nil when any part is missing or is not one.
func (s *Store) openAccountClaude(name string) (*os.Root, error) {
	rels := []string{accountsDir, filepath.Join(accountsDir, name), filepath.Join(accountsDir, name, "claude")}
	for _, rel := range rels {
		ok, _, err := realDirOrAbsent(s.root, rel)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
	}
	return s.root.OpenRoot(rels[2])
}

type splitEntry struct {
	Reason string `json:"reason"`
	At     string `json:"at"`
}

type mergeStatus struct {
	Version int                   `json:"version"`
	Split   map[string]splitEntry `json:"split"`
}

// readMergeStatus loads the status file from root. present is false when it
// does not exist.
func readMergeStatus(root *os.Root) (st mergeStatus, present bool, err error) {
	if _, err := root.Lstat(mergeStatusFile); errors.Is(err, fs.ErrNotExist) {
		return mergeStatus{Version: 1, Split: map[string]splitEntry{}}, false, nil
	} else if err != nil {
		return st, true, err
	}
	f, _, ok := boxread.OpenIn(root, mergeStatusFile)
	if !ok {
		return st, true, fmt.Errorf("%s is not a regular file", mergeStatusFile)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, statusReadMax+1))
	if err != nil {
		return st, true, err
	}
	if len(b) > statusReadMax {
		return st, true, fmt.Errorf("%s is larger than %d bytes", mergeStatusFile, statusReadMax)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, true, fmt.Errorf("%s: %w", mergeStatusFile, err)
	}
	if st.Version != 1 {
		return st, true, fmt.Errorf("%s has version %d, this build reads 1", mergeStatusFile, st.Version)
	}
	if st.Split == nil {
		st.Split = map[string]splitEntry{}
	}
	return st, true, nil
}

// recordStatusLocked drops every entry drop matches, then adds one for each
// outcome with a reason (not merged, or moved but not linked). An unreadable
// file is kept aside as <name>.bad, never emptied in place.
func (s *Store) recordStatusLocked(outs []MergeOutcome, drop func(key string) bool, now time.Time) {
	st, present, err := readMergeStatus(s.root)
	if err != nil {
		if rerr := s.root.Rename(mergeStatusFile, mergeStatusFile+".bad"); rerr != nil {
			log.Printf("memory merge: %v; it could not be kept aside (%v), so it is left as it is", err, rerr)
			return
		}
		log.Printf("memory merge: %v; kept aside as %s.bad, a new one is written", err, mergeStatusFile)
		st, present, err = mergeStatus{Split: map[string]splitEntry{}}, false, nil
	}
	st.Version = 1
	before := len(st.Split)
	for k := range st.Split {
		if drop(k) {
			delete(st.Split, k)
		}
	}
	for _, o := range outs {
		if o.Reason != "" {
			st.Split[o.Account+"/"+o.Slug] = splitEntry{Reason: o.Reason, At: now.UTC().Format(time.RFC3339)}
		}
	}
	if !present && len(st.Split) == 0 {
		return
	}
	if present && before == 0 && len(st.Split) == 0 {
		return // nothing was split and nothing is
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	if err := writeFileAtomic(s.root, mergeStatusFile, append(b, '\n'), 0o600); err != nil {
		log.Printf("memory merge: %s not written: %v", mergeStatusFile, err)
	}
}

// SplitProject is one project the status file says stays split.
type SplitProject struct{ Account, Slug, Reason, At string }

// ReadSplitStatus reads <dataDir>/memory-merge-status.json for culibox doctor.
// It reads nothing else and writes nothing. A missing file is no projects.
func ReadSplitStatus(dataDir string) ([]SplitProject, error) {
	root, err := os.OpenRoot(dataDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	st, _, err := readMergeStatus(root)
	if err != nil {
		return nil, err
	}
	out := make([]SplitProject, 0, len(st.Split))
	for k, e := range st.Split {
		acct, slug, _ := strings.Cut(k, "/")
		out = append(out, SplitProject{Account: acct, Slug: slug, Reason: e.Reason, At: e.At})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Account != out[j].Account {
			return out[i].Account < out[j].Account
		}
		return out[i].Slug < out[j].Slug
	})
	return out, nil
}

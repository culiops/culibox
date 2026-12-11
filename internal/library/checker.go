package library

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// The bounds of one daily pass (plan, Global Constraints "Limits"; basis: 1a's
// own limits). Each step has its own bound besides: ProbeSource 15 s and
// 64 KiB, each ls-remote ListTime and 1 MiB, each fetch FetchTime and
// FetchBytes.
const (
	// passSources is the most sources (groups) one pass checks.
	passSources = 32
	// passFetches is the most candidate fetches (Version calls) one pass makes.
	passFetches = 2
)

// passTime is how long a pass starts new work; a step already running ends
// under its own bound. A variable only so a test can make it short.
var passTime = 10 * time.Minute

// Checker is the daily look at each added git skill's source (design §22.2):
// it keeps each entry's update bookkeeping (Store.SetUpdate) and stores the
// candidates that have waited (Store.PlaceVersion). It never switches a
// version and writes nothing else.
type Checker struct {
	Store   *Store
	Fetcher Fetcher
	// Client is the probe's HTTP client for a host (egress.PinnedClient).
	Client func(host string) *http.Client
	Now    func() time.Time
	// Wait is how long a version waits from its first sighting; 0 is
	// DefaultUpdateWait.
	Wait time.Duration
	// On reports whether the check may run (config library_update_check);
	// nil is off.
	On   func() bool
	Logf func(string, ...any)

	mu sync.Mutex // one pass at a time
	// tried is when each fetch was last tried (by fetchKey), so the order of
	// fetches rotates across passes and the cap cannot hide one forever.
	tried map[string]time.Time
	// alone marks fetch groups whose shared fetch was refused: their entries
	// are fetched one by one, so one skill's refusal is not its siblings'.
	alone map[string]time.Time
}

// passGroup is the entries checked through one probe and one listing: one
// repository address, follow mode and followed name.
type passGroup struct {
	repo, mode, name string
	entries          []Entry
	oldest           time.Time
}

// fetchUnit is one Version call: entries of one fetch group (repository,
// mode, followed name, pinned commit and the version wanted, R2), at most
// AddSkills of them.
type fetchUnit struct {
	key     string
	repo    string
	want    FetchWant
	entries []Entry // as last saved by this pass (their Update is the Decide result)
}

// Pass is one run of the check: it does nothing when On is false, the store
// did not load its file, or the fetch is off (no git or no fetch folder).
// Due entries (an added git skill FollowsOf can read, not SourceChanged (R30),
// checked never, CheckEvery ago or later than now) are grouped by
// repository, mode and followed name; at most passSources groups, oldest
// check first. Per group: one ProbeSource, one Refs (when the probe reached
// it), Decide and SetUpdate per entry. Then at most passFetches Version calls
// for the candidates that waited. ctx ends the pass (a shutdown); a pass
// stops starting new work after passTime.
func (c *Checker) Pass(ctx context.Context) {
	if c.On == nil || !c.On() || c.Store == nil || c.Store.LoadErr() != nil {
		return
	}
	if c.Fetcher.Git == nil || c.Fetcher.TmpRoot == "" || c.Client == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	start := time.Now()
	over := func() bool { return ctx.Err() != nil || time.Since(start) >= passTime }

	now := c.now()
	c.prune(now)
	groups := dueGroups(c.Store.List(), now)
	var units []*fetchUnit
	for _, g := range groups {
		if over() {
			return
		}
		got, stop := c.checkGroup(ctx, g)
		if stop {
			return
		}
		units = append(units, got...)
	}
	c.fetchAll(ctx, units, over)
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Checker) wait() time.Duration {
	if c.Wait > 0 {
		return c.Wait
	}
	return DefaultUpdateWait
}

func (c *Checker) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

// prune forgets rotation and split marks older than three checks, or later
// than now (the clock went back).
func (c *Checker) prune(now time.Time) {
	for _, m := range []map[string]time.Time{c.tried, c.alone} {
		for k, t := range m {
			if now.Sub(t) > 3*CheckEvery || t.After(now) {
				delete(m, k)
			}
		}
	}
}

// due reports whether e is checked at now.
func due(e Entry, now time.Time) bool {
	if e.Kind != KindSkill || e.Origin != OriginAdded {
		return false
	}
	if mode, _ := FollowsOf(e); mode == "" {
		return false
	}
	if e.Update == nil {
		return true
	}
	if e.Update.SourceChanged {
		return false // sticky until the entry is added again: no network (R30)
	}
	at := e.Update.CheckedAt
	return at.IsZero() || now.Sub(at) >= CheckEvery || at.After(now)
}

// dueGroups is the due entries of es, grouped, oldest check first (never
// checked first), at most passSources groups.
func dueGroups(es []Entry, now time.Time) []*passGroup {
	by := map[string]*passGroup{}
	var out []*passGroup
	for _, e := range es {
		if !due(e, now) {
			continue
		}
		mode, name := FollowsOf(e)
		key := e.Source.Repo + "\x00" + mode + "\x00" + name
		g := by[key]
		if g == nil {
			g = &passGroup{repo: e.Source.Repo, mode: mode, name: name}
			if e.Update != nil {
				g.oldest = e.Update.CheckedAt
			}
			by[key] = g
			out = append(out, g)
		}
		g.entries = append(g.entries, e)
		if e.Update == nil || e.Update.CheckedAt.Before(g.oldest) {
			g.oldest = time.Time{}
			if e.Update != nil {
				g.oldest = e.Update.CheckedAt
			}
		}
	}
	slices.SortStableFunc(out, func(a, b *passGroup) int {
		if c := a.oldest.Compare(b.oldest); c != 0 {
			return c
		}
		return cmp.Compare(a.repo+"\x00"+a.mode+"\x00"+a.name, b.repo+"\x00"+b.mode+"\x00"+b.name)
	})
	if len(out) > passSources {
		out = out[:passSources]
	}
	return out
}

// checkGroup probes and lists g's source once and saves each entry's Decide.
// It returns the fetches the plans want, and stop when the pass must end (a
// shutdown, or the fetch turned off): nothing of g is saved then, since a
// cancelled step is not an unreachable source.
func (c *Checker) checkGroup(ctx context.Context, g *passGroup) (units []*fetchUnit, stop bool) {
	reach := ReachDown
	var refs RemoteRefs
	a, err := ParseAddress(g.repo)
	if err != nil {
		c.logf("library updates: a stored skill address is no longer valid; its source is not checked")
	} else {
		reach = ProbeSource(ctx, a, c.Client(a.Host))
		if ctx.Err() != nil {
			return nil, true
		}
		if reach == ReachOK {
			wantHeads := g.mode == followBranch && slices.ContainsFunc(g.entries, func(e Entry) bool {
				return e.Source.Follows.Kind == "ref"
			})
			refs, err = c.Fetcher.Refs(ctx, a, wantHeads)
			if ctx.Err() != nil || errors.Is(err, ErrFetchOff) {
				return nil, true
			}
			if err != nil {
				c.logf("library updates: a skill source answered but could not be listed; it counts as not reached")
				reach, refs = ReachDown, RemoteRefs{}
			}
		}
	}
	now := c.now()
	byKey := map[string]*fetchUnit{}
	for _, e := range g.entries {
		plan := Decide(e, reach, refs, now, c.wait())
		saved, ok := c.save(e, plan.Update)
		if !ok || plan.Fetch == nil {
			continue
		}
		key := fetchKey(g.repo, g.mode, g.name, e.Version.Commit, *plan.Fetch)
		u := byKey[key]
		if u == nil {
			u = &fetchUnit{key: key, repo: g.repo, want: *plan.Fetch}
			byKey[key] = u
			units = append(units, u)
		}
		u.entries = append(u.entries, saved)
	}
	return units, false
}

// fetchKey names one fetch group (R2): the repository, the mode and followed
// name, the pinned commit (an ancestry verdict is about one pin) and every
// field of the version wanted.
func fetchKey(repo, mode, name, pinned string, w FetchWant) string {
	return strings.Join([]string{repo, mode, name, pinned, w.Ref, w.Object, w.Commit, w.Tag, w.Offer, w.Ancestor}, "\x00")
}

// save writes u as e's bookkeeping when the stored entry is still e as this
// pass read it (SetUpdate checks the current commit; save also refuses an
// entry removed and added again at the same commit, or changed in any other
// way). It returns the entry as saved. A change meanwhile drops the result
// silently: the user changed it.
func (c *Checker) save(e Entry, u Update) (Entry, bool) {
	cur, ok := c.Store.Get(KindSkill, e.Name)
	if !ok || !sameEntry(cur, e) {
		return Entry{}, false
	}
	if err := c.Store.SetUpdate(KindSkill, e.Name, e.Version.Commit, &u); err != nil {
		if !errors.Is(err, ErrChanged) {
			c.logf("library updates: %s: the update bookkeeping could not be saved", e.Name)
		}
		return Entry{}, false
	}
	saved, ok := c.Store.Get(KindSkill, e.Name)
	return saved, ok
}

// sameEntry compares two reads of an entry as library.json holds them.
func sameEntry(a, b Entry) bool {
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ja, jb)
}

// fetchAll runs at most passFetches fetches of units: never tried (in this
// process) first, then the least recently tried, so a fetch that keeps
// failing cannot hold the cap for ever. A group's shared fetch refused for
// one skill is split, and its entries are fetched one by one, now if the cap
// allows, else at their next check.
func (c *Checker) fetchAll(ctx context.Context, units []*fetchUnit, over func() bool) {
	lim := c.Fetcher.Limits.withDefaults()
	var queue []*fetchUnit
	for _, u := range units {
		size := int(lim.AddSkills)
		if _, split := c.alone[u.key]; split {
			size = 1
		}
		for part := range slices.Chunk(u.entries, size) {
			queue = append(queue, &fetchUnit{key: u.key, repo: u.repo, want: u.want, entries: part})
		}
	}
	slices.SortStableFunc(queue, func(a, b *fetchUnit) int {
		return c.tried[a.unitKey()].Compare(c.tried[b.unitKey()])
	})
	done := 0
	for len(queue) > 0 && done < passFetches {
		if over() {
			return
		}
		u := queue[0]
		queue = queue[1:]
		fetched, split, stop := c.fetchUnit(ctx, u)
		if stop {
			return
		}
		if fetched {
			done++
		}
		if split {
			var alone []*fetchUnit
			for _, e := range u.entries {
				alone = append(alone, &fetchUnit{key: u.key, repo: u.repo, want: u.want, entries: []Entry{e}})
			}
			queue = append(alone, queue...)
		}
	}
}

// unitKey is a fetch's rotation key: its group and its entries.
func (u *fetchUnit) unitKey() string {
	k := u.key
	for _, e := range u.entries {
		k += "\x00" + e.Name
	}
	return k
}

// fetchUnit runs one Version call for u and saves what it means for each
// entry. fetched is false when nothing was fetched (every entry changed
// meanwhile); split asks for the entries one by one; stop ends the pass.
func (c *Checker) fetchUnit(ctx context.Context, u *fetchUnit) (fetched, split, stop bool) {
	var live []Entry
	for _, e := range u.entries {
		if cur, ok := c.Store.Get(KindSkill, e.Name); ok && sameEntry(cur, e) {
			live = append(live, e)
		}
	}
	if len(live) == 0 {
		return false, false, false
	}
	a, err := ParseAddress(u.repo)
	if err != nil {
		return false, false, false
	}
	want := make([]FoundSkill, len(live))
	for i, e := range live {
		want[i] = FoundSkill{Name: e.Name, Path: e.Source.Path}
	}
	if c.tried == nil {
		c.tried = map[string]time.Time{}
	}
	c.tried[(&fetchUnit{key: u.key, entries: live}).unitKey()] = c.now()
	found, err := c.Fetcher.Version(ctx, a, u.want, want)
	defer c.Fetcher.dropFound(found.Dir)
	if ctx.Err() != nil || errors.Is(err, ErrFetchOff) {
		return true, false, true
	}
	if err != nil {
		var ref *Refusal
		if errors.As(err, &ref) && len(live) > 1 {
			// Which skill is refused is not known: each is fetched alone.
			if c.alone == nil {
				c.alone = map[string]time.Time{}
			}
			c.alone[u.key] = c.now()
			return true, true, false
		}
		for _, e := range live {
			nu := *e.clone().Update // a deep copy: FetchFailed edits Sightings in place
			switch {
			case nu.FetchFailed(err):
			case ref != nil:
				nu.Ready, nu.Review, nu.ReadyHead = nil, false, ""
				nu.Blocked = blockedKeyOf(ref)
			default:
				c.logf("library updates: %s: the newer version could not be fetched; it is tried again at the next check", e.Name)
				continue
			}
			c.save(e, nu)
		}
		return true, false, false
	}
	for _, e := range live {
		c.place(e, u.want, found)
	}
	return true, false, false
}

// place inventories e's staged folder of found, compares it with e's current
// version, stores it beside it and saves it as Ready. A staged folder or a
// comparison that cannot be read blocks the candidate (a fixed reason): it is
// not fetched again every day. A store error is tried again at the next check.
func (c *Checker) place(e Entry, w FetchWant, found Found) {
	nu := *e.clone().Update // a deep copy: FetchFailed edits Sightings in place
	block := func(key string) {
		nu.Ready, nu.Review, nu.ReadyHead = nil, false, ""
		nu.Blocked = key
		c.save(e, nu)
	}
	staged := filepath.Join(found.Dir, e.Name)
	inv, err := BuildInventory(staged)
	if err != nil {
		if errors.Is(err, errHeaderUnreadable) {
			block(blockedSkillHeader)
		} else {
			block(blockedOddFile)
		}
		return
	}
	if e.Version.Inventory == nil {
		block(blockedNotCompared)
		return
	}
	cur, err := c.Store.VersionDir(KindSkill, e.Name, e.Version.Commit)
	if err != nil {
		block(blockedNotCompared)
		return
	}
	ch, err := Compare(*e.Version.Inventory, inv, cur, staged)
	switch {
	case errors.Is(err, errHeaderUnreadable):
		block(blockedSkillHeader)
		return
	case errors.Is(err, ErrFileTooLarge):
		block(blockedTooLarge)
		return
	case err != nil:
		block(blockedNotCompared)
		return
	}
	v := Version{Commit: found.Commit, Tag: found.Tag, Seen: nu.FirstSeen, Inventory: &inv}
	if err := c.Store.PlaceVersion(KindSkill, e.Name, e.Version.Commit, v, staged); err != nil {
		if !errors.Is(err, ErrChanged) {
			c.logf("library updates: %s: the newer version could not be stored; it is tried again at the next check", e.Name)
		}
		return
	}
	nu.Blocked = ""
	nu.MarkReady(v, w)
	nu.Review = ch.Review()
	c.save(e, nu)
}

// dropFound removes a found-* folder Version made: a direct child of TmpRoot
// with that prefix, through an os.Root on TmpRoot (removeTemp), never a path.
func (f Fetcher) dropFound(dir string) {
	if dir == "" || f.TmpRoot == "" {
		return
	}
	tmp, err := filepath.Abs(f.TmpRoot)
	if err != nil {
		return
	}
	abs, err := filepath.Abs(dir)
	if err != nil || filepath.Dir(abs) != tmp || !strings.HasPrefix(filepath.Base(abs), "found-") {
		return
	}
	tr, err := os.OpenRoot(tmp)
	if err != nil {
		return
	}
	defer tr.Close()
	removeTemp(tr, abs)
}

// The Update.Blocked keys the pass writes, besides BlockedNotProven. Each
// stands for one <reason> of Words W14 ("<label> cannot be offered:
// <reason>."); BlockedWords gives it.
const (
	blockedSkillMoved   = RefusalSkillMoved
	blockedSkillRenamed = RefusalSkillRenamed
	blockedTooLarge     = "too_large"
	blockedSkillHeader  = "skill_header"
	blockedOddFile      = "odd_file"
	blockedNotCompared  = "not_compared"
	blockedRefused      = "refused"
)

// The W14 reasons 1a has no constant for. Words W14, draft (plan): the plan's
// own words; the founder has not seen them.
const (
	SkillMovedWords   = "its skill is no longer in the same folder"
	SkillRenamedWords = "its skill has another name now"
	TooLargeWords     = "it is too large"
)

// NotComparedWords is the <reason> when the candidate's files or the
// current version's cannot be compared (a SKILL.md that is not its
// inventory's, a current folder that cannot be read).
// draft (founder): proposed by the Task 8 implementer, shaped as W14's other
// reasons; the founder has not seen it.
const NotComparedWords = "CuliBox could not compare it with the one you have"

// RefusedWords is the <reason> of a refusal this build has no reason for.
// draft (founder): proposed by the Task 8 implementer; the founder has not
// seen it.
const RefusedWords = "it holds something CuliBox does not add"

// blockedReasons is every Blocked key with its words: the 1a refusal reasons
// a candidate can meet (gitfetch.go, inventory.go; not reasonCommit, which
// only a browse address causes), then the ones a candidate adds.
var blockedReasons = []struct{ key, words string }{
	{"symlink", reasonSymlink},
	{"gitlink", reasonGitlink},
	{blockedOddFile, reasonOddFile},
	{"escape", reasonEscape},
	{"git_dir", reasonGitDir},
	{"characters", reasonCharacters},
	{"backslash", reasonBackslash},
	{"case_clash", reasonCaseClash},
	{"attributes", reasonAttributes},
	{"git_refused", reasonGitRefused},
	{blockedSkillHeader, reasonSkillHeader},
	{blockedSkillMoved, SkillMovedWords},
	{blockedSkillRenamed, SkillRenamedWords},
	{blockedTooLarge, TooLargeWords},
	{BlockedNotProven, NotProvenWords},
	{blockedNotCompared, NotComparedWords},
	{blockedRefused, RefusedWords},
}

// BlockedWords is the <reason> of Words W14 for a stored Blocked key, or ""
// for a key this build does not know.
func BlockedWords(key string) string {
	for _, r := range blockedReasons {
		if r.key == key {
			return r.words
		}
	}
	return ""
}

// blockedKeys lists every key BlockedWords knows.
func blockedKeys() []string {
	out := make([]string, len(blockedReasons))
	for i, r := range blockedReasons {
		out[i] = r.key
	}
	return out
}

// blockedKeyOf is the Blocked key of a refused candidate fetch: an unsafe
// content refusal by its reason (its Text is UnsafeFormat of one of the 1a
// reasons), the others by their code, anything else blockedRefused.
func blockedKeyOf(r *Refusal) string {
	switch r.Code {
	case RefusalSkillMoved, RefusalSkillRenamed, "too_large":
		return r.Code
	case "unsafe_content":
		for _, b := range blockedReasons {
			if r.Text == fmt.Sprintf(UnsafeFormat, b.words) {
				return b.key
			}
		}
	}
	return blockedRefused
}

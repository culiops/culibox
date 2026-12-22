package main

import (
	"context"
	"errors"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/handback"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

const (
	hostFilesCacheMax = 200
	hostFilesCacheTTL = 5 * time.Minute
	// cameHomeHostRows is how many host-run paths a came-home row carries; the
	// rest are in the review panel.
	cameHomeHostRows = 3
)

// hostFilesKey is what a cached list was made from. A commit id changes when
// the branch gets a commit or is force-updated, and the base's when the host
// moves it, so an old list is never served for a new tip. tools is the program
// folders the host-run list was made with (toolsKey), "" for a list that does
// not read them, so a folder added to the Library changes the list at once.
type hostFilesKey struct{ of, base, tip, tools string }

// toolsKey is one string for a set of folders, whatever their order. No path
// holds a NUL, so two sets never share one.
func toolsKey(dirs []string) string {
	return strings.Join(slices.Sorted(slices.Values(dirs)), "\x00")
}

type ttlEntry[V any] struct {
	at time.Time
	v  V
}

// ttlCache holds at most max values for ttl, keyed by hostFilesKey, evicting
// the oldest first. The host-run lists and the edited-script lists each have
// their own.
type ttlCache[V any] struct {
	max int
	ttl time.Duration
	now func() time.Time

	mu    sync.Mutex
	m     map[hostFilesKey]ttlEntry[V]
	order []hostFilesKey // oldest first
}

type hostFilesCache = ttlCache[clone.HostFiles]
type editedCache = ttlCache[clone.EditedScripts]

func newTTLCache[V any](max int, ttl time.Duration) *ttlCache[V] {
	return &ttlCache[V]{max: max, ttl: ttl, now: time.Now, m: map[hostFilesKey]ttlEntry[V]{}}
}

func newHostFilesCache(max int, ttl time.Duration) *hostFilesCache {
	return newTTLCache[clone.HostFiles](max, ttl)
}

func (c *ttlCache[V]) get(k hostFilesKey) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	if !ok || c.now().Sub(e.at) >= c.ttl {
		var zero V
		return zero, false
	}
	return e.v, true
}

func (c *ttlCache[V]) put(k hostFilesKey, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[k]; ok {
		c.drop(k)
	}
	// Room first: the expired go, then the oldest.
	now := c.now()
	for len(c.order) > 0 && (len(c.order) >= c.max || now.Sub(c.m[c.order[0]].at) >= c.ttl) {
		c.drop(c.order[0])
	}
	c.m[k] = ttlEntry[V]{at: now, v: v}
	c.order = append(c.order, k)
}

func (c *ttlCache[V]) drop(k hostFilesKey) {
	delete(c.m, k)
	for i, o := range c.order {
		if o == k {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
}

func (c *ttlCache[V]) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// cloneReview is the read-only review of a box branch of a private copy's repo
// (#405): the files of its change host tools run by themselves, and each
// changed file's diff or metadata. It runs only host git, hardened, in clone_of
// after the guard every other host git there passes (checkOf); it writes
// nothing and merges nothing.
type cloneReview struct {
	hooks   *cloneHooks
	flagged *flaggedView
	cloneOf func(profile string) (config.Clone, error)
	list    func(ctx context.Context, g clone.Git, of, home, base, ref string, lim clone.HostFileLimits) clone.HostFiles // clone.ListHostFiles
	cache   *hostFilesCache
	// listEdited is clone.ListEditedScripts; editedCache holds its answers (#420).
	listEdited  func(ctx context.Context, g clone.Git, of, baseSha, tip string) clone.EditedScripts
	editedCache *editedCache
}

func newCloneReview(h *cloneHooks, f *flaggedView, cloneOf func(string) (config.Clone, error)) *cloneReview {
	return &cloneReview{hooks: h, flagged: f, cloneOf: cloneOf, list: clone.ListHostFiles,
		cache:      newHostFilesCache(hostFilesCacheMax, hostFilesCacheTTL),
		listEdited: clone.ListEditedScripts, editedCache: newTTLCache[clone.EditedScripts](hostFilesCacheMax, hostFilesCacheTTL)}
}

// reviewTarget is a resolved selection: the repo and the branch's name after "box/".
type reviewTarget struct {
	profile string // "" for a record whose profile is gone
	of      string
	name    string
}

// resolve turns a profile and branch, or a hand-back record id, into the repo
// and branch. The branch name is checked by ValidBranch (the rule the came-home
// list applies) before anything is asked of git; a record is only ever a clone
// record of the store, so an in-place record or an unknown id is not found.
func (c *cloneReview) resolve(sel web.CloneReviewSel) (reviewTarget, error) {
	if sel.Record != "" {
		if c.flagged == nil {
			return reviewTarget{}, web.ErrCloneReviewNotFound
		}
		recs, err := c.flagged.Pending()
		if err != nil {
			log.Printf("clone review: some hand-back records could not be read: %v", err)
		}
		for _, r := range recs {
			if r.ID != sel.Record || r.Kind != handback.KindClone {
				continue
			}
			name, ok := strings.CutPrefix(r.Branch, "box/")
			if !ok || clone.ValidBranch(name) != nil || r.CloneOf == "" {
				return reviewTarget{}, web.ErrCloneReviewNotFound
			}
			t := reviewTarget{of: r.CloneOf, name: name}
			if c.hooks.clones != nil {
				for _, cl := range c.hooks.clones() {
					if cl.Of == r.CloneOf {
						t.profile = cl.Profile
						break
					}
				}
			}
			return t, nil
		}
		return reviewTarget{}, web.ErrCloneReviewNotFound
	}
	cl, err := c.cloneOf(sel.Profile)
	if err != nil {
		return reviewTarget{}, err
	}
	if err := clone.ValidBranch(sel.Branch); err != nil {
		return reviewTarget{}, web.ErrCloneReviewBadInput
	}
	return reviewTarget{profile: sel.Profile, of: cl.Of, name: sel.Branch}, nil
}

// git is the host git runner, after the box-owned guard on the repo.
func (c *cloneReview) git(of string) (clone.Git, error) {
	if err := c.hooks.checkOf(of); err != nil {
		return nil, err
	}
	if g := c.hooks.env.Git; g != nil {
		return g, nil
	}
	eg, err := clone.NewExecGit()
	if err != nil {
		return nil, &web.CameHomeUnavailable{Reason: err.Error()}
	}
	return eg, nil
}

// errNoBase says the repo has neither main nor master.
func errNoBase(of string) string { return "no main or master branch in " + of }

// Review lists the host-run files of the branch. A state the user can read
// (a box-owned repo, no base branch, a list that could not be made) is the
// view's Error, with the rows empty; an unknown branch is not found.
func (c *cloneReview) Review(ctx context.Context, sel web.CloneReviewSel) (web.CloneReviewView, error) {
	t, err := c.resolve(sel)
	if err != nil {
		return web.CloneReviewView{}, err
	}
	v := web.CloneReviewView{Profile: t.profile, Branch: t.name, Repo: t.of, Rows: []clone.HostFile{}}
	g, err := c.git(t.of)
	if err != nil {
		var unavailable *web.CameHomeUnavailable
		if errors.As(err, &unavailable) {
			return web.CloneReviewView{}, err
		}
		v.Error = clone.Sanitize(err.Error())
		return v, nil
	}
	base, baseSha, err := clone.BaseBranch(ctx, g, t.of)
	if err != nil {
		v.Error = "could not read the base branch: " + clone.Sanitize(err.Error())
		return v, nil
	}
	if base == "" {
		v.Error = errNoBase(t.of)
		return v, nil
	}
	v.Base = base
	tip, err := clone.BoxBranchTip(ctx, g, t.of, t.name)
	if err != nil {
		v.Error = "could not read the branch: " + clone.Sanitize(err.Error())
		return v, nil
	}
	if tip == "" {
		return web.CloneReviewView{}, web.ErrCloneReviewNotFound
	}
	v.Tip = web.ShortCommit(tip)
	hf := c.hostFiles(ctx, g, t.of, baseSha, tip)
	if hf.Rows != nil {
		v.Rows = hf.Rows
	}
	v.More, v.Error = hf.More, clone.Sanitize(hf.Error)
	// The scripts the box only edited ride along whenever base and tip were
	// read; a list that failed says so beside the host-run rows, not instead.
	ed := c.edited(ctx, g, t.of, baseSha, tip)
	v.Edited = &web.CloneEdited{Rows: ed.Paths, Count: ed.Count, Error: clone.Sanitize(ed.Error)}
	if v.Edited.Rows == nil {
		v.Edited.Rows = []string{}
	}
	return v, nil
}

// File opens one path of the branch's change; a path the branch does not change
// is not found. base and tip are resolved here, once, so the file is read at
// the same commits a list would be cached for.
func (c *cloneReview) File(ctx context.Context, sel web.CloneReviewSel, path string) (web.CloneReviewFile, error) {
	t, err := c.resolve(sel)
	if err != nil {
		return web.CloneReviewFile{}, err
	}
	g, err := c.git(t.of)
	if err != nil {
		var unavailable *web.CameHomeUnavailable
		if errors.As(err, &unavailable) {
			return web.CloneReviewFile{}, err
		}
		return web.CloneReviewFile{}, &web.CameHomeUnavailable{Reason: clone.Sanitize(err.Error())}
	}
	base, baseSha, err := clone.BaseBranch(ctx, g, t.of)
	if err != nil {
		return web.CloneReviewFile{}, err
	}
	if base == "" {
		return web.CloneReviewFile{}, &web.CameHomeUnavailable{Reason: errNoBase(t.of)}
	}
	tip, err := clone.BoxBranchTip(ctx, g, t.of, t.name)
	if err != nil {
		return web.CloneReviewFile{}, err
	}
	if tip == "" {
		return web.CloneReviewFile{}, web.ErrCloneReviewNotFound
	}
	bf, err := clone.ReadBranchFile(ctx, g, t.of, baseSha, tip, path)
	if errors.Is(err, clone.ErrNotChanged) {
		return web.CloneReviewFile{}, web.ErrCloneReviewNotFound
	}
	return web.CloneReviewFile{BranchFile: bf, Repo: t.of, Profile: t.profile, Base: base, Tip: web.ShortCommit(tip)}, err
}

// Changes lists the commits and every changed file of the branch against the
// base (#426): what the review panel shows first. Bounded by the clone package
// (200 commits, 2000 files, cut flags set); nothing is cached, it is one log and
// one diff-tree. A state the user can read (no base branch, a list that could
// not be made) is the error the way File words it; an unknown branch is not found.
func (c *cloneReview) Changes(ctx context.Context, sel web.CloneReviewSel) (web.CloneReviewChanges, error) {
	t, err := c.resolve(sel)
	if err != nil {
		return web.CloneReviewChanges{}, err
	}
	g, err := c.git(t.of)
	if err != nil {
		var unavailable *web.CameHomeUnavailable
		if errors.As(err, &unavailable) {
			return web.CloneReviewChanges{}, err
		}
		return web.CloneReviewChanges{}, &web.CameHomeUnavailable{Reason: clone.Sanitize(err.Error())}
	}
	base, baseSha, err := clone.BaseBranch(ctx, g, t.of)
	if err != nil {
		return web.CloneReviewChanges{}, err
	}
	if base == "" {
		return web.CloneReviewChanges{}, &web.CameHomeUnavailable{Reason: errNoBase(t.of)}
	}
	tip, err := clone.BoxBranchTip(ctx, g, t.of, t.name)
	if err != nil {
		return web.CloneReviewChanges{}, err
	}
	if tip == "" {
		return web.CloneReviewChanges{}, web.ErrCloneReviewNotFound
	}
	bc, err := clone.ListBranchChanges(ctx, g, t.of, baseSha, tip)
	if err != nil {
		return web.CloneReviewChanges{}, err
	}
	out := web.CloneReviewChanges{Base: base, CommitsCut: bc.CommitsCut, FilesCut: bc.FilesCut,
		Commits: make([]web.CloneChangeCommit, 0, len(bc.Commits)), Files: make([]web.CloneChangeFile, 0, len(bc.Files))}
	for _, cm := range bc.Commits {
		out.Commits = append(out.Commits, web.CloneChangeCommit{ID: cm.ID, Subject: cm.Subject})
	}
	for _, f := range bc.Files {
		out.Files = append(out.Files, web.CloneChangeFile{Path: f.Path, Status: f.Status})
	}
	return out, nil
}

// hostFiles is the list for commits base..tip of the repo, from the cache while
// it is fresh and keyed by both commit ids and the program folders. The list is
// made from the commit ids, not the ref names, so a branch that moves while it
// runs cannot put new rows under an old key. A list that failed is never
// cached: the next look asks again.
func (c *cloneReview) hostFiles(ctx context.Context, g clone.Git, of, baseSha, tip string) clone.HostFiles {
	tools := c.hooks.toolFolders()
	k := hostFilesKey{of: of, base: baseSha, tip: tip, tools: toolsKey(tools)}
	if hf, ok := c.cache.get(k); ok {
		return hf
	}
	hf := c.list(ctx, g, of, c.hooks.env.Home, baseSha, tip, clone.HostFileLimits{ToolDirs: tools, ToolDirsErr: c.hooks.toolFoldersErr()})
	if hf.Error == "" {
		c.cache.put(k, hf)
	}
	return hf
}

// edited is the list of the scripts the commits baseSha..tip only edited (#420),
// from its own cache while fresh, keyed like the host-run list. A list that
// failed is never cached: the next look asks again.
func (c *cloneReview) edited(ctx context.Context, g clone.Git, of, baseSha, tip string) clone.EditedScripts {
	k := hostFilesKey{of: of, base: baseSha, tip: tip}
	if ed, ok := c.editedCache.get(k); ok {
		return ed
	}
	ed := c.listEdited(ctx, g, of, baseSha, tip)
	if ed.Error == "" {
		c.editedCache.put(k, ed)
	}
	return ed
}

// forBranches is the came-home rows' host_files for the branches in tips (name
// -> the tip the row was listed at) of the repo, all against baseSha: the first
// cameHomeHostRows paths and the count. The caller holds the snapshot, so a
// row's list describes the same base..tip as the row. A branch whose list could
// not be made carries the sentence, never an empty list; once ctx is spent the
// remaining branches say so.
func (c *cloneReview) forBranches(ctx context.Context, g clone.Git, of, baseSha string, tips map[string]string) map[string]*web.CameHomeHostFiles {
	out := make(map[string]*web.CameHomeHostFiles, len(tips))
	if len(tips) == 0 {
		return out
	}
	names := sortedKeys(tips)
	fail := func(n, msg string) { out[n] = &web.CameHomeHostFiles{Rows: []clone.HostFile{}, Error: msg} }
	for _, n := range names {
		switch {
		case ctx.Err() != nil:
			fail(n, "the check did not finish in time; open the page again to continue")
			continue
		case baseSha == "":
			fail(n, "could not read the base branch to list the files host tools run")
			continue
		case tips[n] == "":
			fail(n, "could not read the branch to list the files host tools run")
			continue
		}
		hf := c.hostFiles(ctx, g, of, baseSha, tips[n])
		if hf.Error != "" {
			fail(n, clone.Sanitize(hf.Error))
			continue
		}
		rows := hf.Rows
		if len(rows) > cameHomeHostRows {
			rows = rows[:cameHomeHostRows]
		}
		if rows == nil {
			rows = []clone.HostFile{}
		}
		out[n] = &web.CameHomeHostFiles{Rows: rows, Count: len(hf.Rows) + hf.More}
	}
	return out
}

// editedForBranches is the came-home rows' edited count for the branches in tips
// (#420), against the same baseSha and tips as forBranches: how many scripts
// each only edited. A branch with none has no entry. A branch whose list could
// not be made carries the sentence, never a zero; once ctx is spent the
// remaining branches say so. Run it after forBranches, on the same ctx: the
// host-run lists keep what they made.
func (c *cloneReview) editedForBranches(ctx context.Context, g clone.Git, of, baseSha string, tips map[string]string) map[string]*web.CameHomeEdited {
	out := make(map[string]*web.CameHomeEdited, len(tips))
	const late = "not checked in time; open the tab again"
	for _, n := range sortedKeys(tips) {
		switch {
		case ctx.Err() != nil:
			out[n] = &web.CameHomeEdited{Error: late}
			continue
		case baseSha == "":
			out[n] = &web.CameHomeEdited{Error: "could not read the base branch to list the edited scripts"}
			continue
		case tips[n] == "":
			out[n] = &web.CameHomeEdited{Error: "could not read the branch to list the edited scripts"}
			continue
		}
		ed := c.edited(ctx, g, of, baseSha, tips[n])
		switch {
		case ed.Error != "" && ctx.Err() != nil:
			out[n] = &web.CameHomeEdited{Error: late}
		case ed.Error != "":
			out[n] = &web.CameHomeEdited{Error: clone.Sanitize(ed.Error)}
		case ed.Count > 0:
			out[n] = &web.CameHomeEdited{Count: ed.Count}
		}
	}
	return out
}

// sortedKeys is the keys of m, sorted.
func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// hostRunBudget bounds the host-run listings of one return; once spent every
// branch not yet listed is Failed.
const hostRunBudget = 5 * time.Second

// hostRunBudgetOf is the time the host-run listings of one return may take:
// hostRunBudget, and never more than a quarter of what is left of ctx. The
// return before a Host spawn shares one budget across clones, and a clone it
// does not reach is deferred, so a phone line must not cost a clone its turn.
func hostRunBudgetOf(ctx context.Context) time.Duration {
	if dl, ok := ctx.Deadline(); ok {
		if q := time.Until(dl) / 4; q < hostRunBudget {
			return q
		}
	}
	return hostRunBudget
}

// hostRunNotes is, for the branches of home ("box/<b>" refs) and the ones the
// session's last return carried (prev, bare names) that have no flagged note,
// the host-run files they change (#405): one note per branch with a count above
// zero or whose list could not be made (Failed, never a silent empty), sorted
// by branch. A branch with a flagged note is left out: its flagged line already
// opens a panel that lists them. A carried branch (in prev, not in home) is
// dropped when it has no host-run file now (merged on the host: an empty range)
// or its box/<b> is gone; one whose list fails stays, as Failed. Same counting
// as forBranches (rows plus More), same cache.
func (c *cloneReview) hostRunNotes(ctx context.Context, g clone.Git, of string, home, prev []string, flagged []session.HandbackNote) []session.HostRunNote {
	skip := make(map[string]bool, len(flagged))
	for _, n := range flagged {
		skip[strings.TrimPrefix(n.Branch, "box/")] = true
	}
	came := map[string]bool{}
	var names []string
	for _, h := range home {
		if n := strings.TrimPrefix(h, "box/"); !skip[n] {
			names = append(names, n)
			came[n] = true
		}
	}
	for _, p := range prev {
		if n := strings.TrimPrefix(p, "box/"); !skip[n] {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	names = slices.Compact(names)
	ctx, cancel := context.WithTimeout(ctx, hostRunBudgetOf(ctx))
	defer cancel()
	out := make([]session.HostRunNote, 0, len(names))
	failAll := func() []session.HostRunNote {
		out = out[:0]
		for _, n := range names {
			out = append(out, session.HostRunNote{Branch: n, Failed: true})
		}
		return out
	}
	_, baseSha, err := clone.BaseBranch(ctx, g, of)
	if err != nil || baseSha == "" {
		return failAll()
	}
	for _, n := range names {
		if ctx.Err() != nil {
			out = append(out, session.HostRunNote{Branch: n, Failed: true})
			continue
		}
		tip, err := clone.BoxBranchTip(ctx, g, of, n)
		if err == nil && tip == "" && !came[n] {
			continue // a carried branch that was deleted or pruned
		}
		if err != nil || tip == "" {
			out = append(out, session.HostRunNote{Branch: n, Failed: true})
			continue
		}
		hf := c.hostFiles(ctx, g, of, baseSha, tip)
		switch cnt := len(hf.Rows) + hf.More; {
		case hf.Error != "":
			out = append(out, session.HostRunNote{Branch: n, Failed: true})
		case cnt > 0:
			out = append(out, session.HostRunNote{Branch: n, Count: cnt})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var _ web.CloneReviewService = (*cloneReview)(nil)

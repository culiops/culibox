package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/handback"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

// cameHomeListMax bounds the not-merged side of the list one page load reads
// from the user's repo. Names, tips and dates are cheap, so it is large.
const cameHomeListMax = 500

// cameHomeDetailMax is how many of the newest waiting branches get the reads
// that cost a git call each: the commit count, the host-run files, the edited
// scripts and the same-changes check.
const cameHomeDetailMax = 50

// cameHomeHostReserve is the time of a list request kept for the host-run
// files and the edited-script count of the waiting rows: the verdict wait never
// reaches into it.
const cameHomeHostReserve = 2 * time.Second

// cameHomeMergedMax bounds the merged side of the list.
const cameHomeMergedMax = 500

// cameHomeLockWait is how long a delete waits for the clone's lock before it
// answers busy.
const cameHomeLockWait = 3 * time.Second

// cameHome is the profile page's "Came home" list and its "Bring work home
// now": the box/* branches of a private copy's repo against main, and the
// existing clone return (hooks.ReturnWork). It merges nothing.
type cameHome struct {
	hooks   *cloneHooks
	flagged *flaggedView
	jobs    *onBaseJobs                                                                   // the on-base checks and their cached verdicts (#421)
	review  *cloneReview                                                                  // the host-run files of each branch (#405)
	list    func(context.Context, clone.Git, string) (clone.BoxBranchList, error)         // clone.ListBoxBranches
	ret     func(context.Context, config.Clone, session.ReturnOpts) session.ReturnSummary // hooks.ReturnWork

	// countList is the sidebar's listing, without commit counts; countBound the
	// time of one count (cameHomeCountBound; tests shorten it).
	countList  func(context.Context, clone.Git, string) (clone.BoxBranchList, error)
	countBound time.Duration
	// countCheck is the guard the count runs on every spelling of a repo
	// (hooks.checkOf).
	countCheck func(of string) error

	// lockWait is the most a delete waits for the clone's lock (cameHomeLockWait;
	// tests shorten it).
	lockWait time.Duration

	// verdictWait is the most a list waits for the on-base checks
	// (cameHomeVerdictWait; tests shorten it).
	verdictWait time.Duration

	mu        sync.Mutex
	returning map[string]bool              // profile -> a bring-home is running
	last      map[string]*web.CameHomeLast // profile -> its latest bring-home that did not do its job
	// tried is, per deleted work, the copies (by profile) a "Bring it back" ran in
	// without bringing it.
	tried     map[string]map[string]bool
	counting  *countFlight // the running count, nil when none
	nextCount *countFlight // the one asked for while it ran
}

func newCameHome(h *cloneHooks, f *flaggedView) *cameHome {
	c := &cameHome{
		hooks:   h,
		flagged: f,
		list: func(ctx context.Context, g clone.Git, of string) (clone.BoxBranchList, error) {
			return clone.ListBoxBranches(ctx, g, of, cameHomeListMax, cameHomeMergedMax, cameHomeDetailMax)
		},
		ret: h.ReturnWork,
		countList: func(ctx context.Context, g clone.Git, of string) (clone.BoxBranchList, error) {
			// The merged side is not counted: its bound is the least allowed.
			return clone.ListBoxBranches(ctx, g, of, cameHomeListMax, 1, 0)
		},
		countBound:  cameHomeCountBound,
		countCheck:  h.checkOf,
		jobs:        newOnBaseJobs(),
		verdictWait: cameHomeVerdictWait,
		lockWait:    cameHomeLockWait,
		returning:   map[string]bool{},
		last:        map[string]*web.CameHomeLast{},
		tried:       map[string]map[string]bool{},
	}
	c.jobs.useGit(func() clone.Git { return h.env.Git })
	c.review = newCloneReview(h, f, c.cloneOf)
	return c
}

// cloneOf is the clone of the profile; ErrCameHomeNotClone when it has none.
func (c *cameHome) cloneOf(profile string) (config.Clone, error) {
	if c.hooks.clones != nil {
		for _, cl := range c.hooks.clones() {
			if cl.Profile == profile {
				return cl, nil
			}
		}
	}
	return config.Clone{}, web.ErrCameHomeNotClone
}

// Branches lists the repo's box/* branches. Listing needs no box layer, only
// the hardened host git, and only runs after the same box-owned guard every
// other host git on a clone_of passes (checkOf).
func (c *cameHome) Branches(ctx context.Context, profile string) (web.CameHomeView, error) {
	cl, err := c.cloneOf(profile)
	if err != nil {
		return web.CameHomeView{}, err
	}
	v := web.CameHomeView{Repo: cl.Of, Branches: []web.CameHomeBranch{}, OnBase: []web.CameHomeOnBase{}, Deleted: []web.CameHomeDeletedBranch{}}
	if err := c.hooks.checkOf(cl.Of); err != nil {
		v.Error = clone.Sanitize(err.Error())
		return v, nil
	}
	g, err := c.git()
	if err != nil {
		return web.CameHomeView{}, &web.CameHomeUnavailable{Reason: err.Error()}
	}
	res, err := c.list(ctx, g, cl.Of)
	if err != nil {
		v.Error = "could not list the box/* branches: " + clone.Sanitize(err.Error())
		return v, nil
	}
	if res.Base == "" {
		v.Error = "no main or master branch in " + cl.Of
		return v, nil
	}
	v.Base, v.Skipped, v.Cut, v.OnBaseCut = res.Base, res.Skipped, res.CutAhead, res.CutMerged

	// What each branch flagged for review: the records a return left for this
	// repo. A record names its branch as the host sees it, box/<name>.
	flags := map[string]branchFlags{}
	if c.flagged != nil {
		recs, err := c.flagged.Pending()
		if err != nil {
			log.Printf("came home: some hand-back records could not be read: %v", err)
		}
		same := sameRepo(cl.Of)
		for _, r := range recs {
			if r.Kind == handback.KindClone && same(r.CloneOf) {
				// Two spellings of one repo make two records of one
				// branch. recs is newest first: the record the row opens is
				// the newest that has flags, else the newest.
				e := flags[r.Branch]
				if e.record == "" || (e.count == 0 && len(r.Flags) > 0) {
					e.record = r.ID
				}
				e.count += len(r.Flags)
				flags[r.Branch] = e
			}
		}
	}
	// Read before the verdict wait, like the worktrees: it needs git too.
	v.Deleted, v.DeletedError = c.deletedRows(ctx, g, cl.Of)
	// A branch a worktree has checked out is never offered for delete; with the
	// worktree list unreadable every entry counts as checked out. It is read
	// before the verdict wait, which may use up the request's time.
	var checkedOut map[string]bool
	var worktreesErr error
	if len(res.Ahead) > 0 || len(res.Merged) > 0 {
		checkedOut, worktreesErr = clone.CheckedOutRefs(ctx, g, cl.Of)
		if worktreesErr != nil {
			log.Printf("came home: the worktrees of %q could not be listed: %v", cl.Of, worktreesErr)
		}
	}

	// Which of the not-merged branches have all their work on the base under
	// other commits: the exact-patch check runs in the background, and this
	// request waits for it no longer than verdictWait, and never into the last
	// cameHomeHostReserve of its own ctx, which the host-run list needs.
	// Checks are started for the newest branches only; an answer cached for an
	// older one still counts.
	detailed := res.Ahead[:min(len(res.Ahead), cameHomeDetailMax)]
	tips := make(map[string]string, len(detailed))
	for _, b := range detailed {
		tips[b.Name] = b.Tip
	}
	wait := c.verdictWait
	if dl, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(dl)-cameHomeHostReserve)
	}
	wait = max(wait, 0)
	verdicts, _ := c.jobs.Verdicts(ctx, cl.Of, res.BaseSha, tips, wait)
	older := make(map[string]string, len(res.Ahead)-len(detailed))
	for _, b := range res.Ahead[len(detailed):] {
		older[b.Name] = b.Tip
	}
	maps.Copy(verdicts, c.jobs.Cached(cl.Of, res.BaseSha, older))

	var waiting []clone.BoxBranch
	details := map[string]bool{}
	for i, b := range res.Ahead {
		switch verdict, decided := verdicts[b.Name]; {
		case decided && verdict == clone.OnBaseSame:
			v.OnBase = append(v.OnBase, web.CameHomeOnBase{Branch: b.Name, Tip: b.Tip, How: "same-changes"})
			continue
		case !decided:
			if i < cameHomeDetailMax {
				v.Unchecked++
			}
		case verdict == clone.OnBaseTooLarge:
			v.TooLarge++
		}
		waiting = append(waiting, b)
		details[b.Name] = i < cameHomeDetailMax
	}
	for _, m := range res.Merged {
		v.OnBase = append(v.OnBase, web.CameHomeOnBase{Branch: m.Name, Tip: m.Tip, How: "merged"})
	}
	sort.Slice(v.OnBase, func(i, j int) bool { return v.OnBase[i].Branch < v.OnBase[j].Branch })

	v.WorktreesUnknown = worktreesErr != nil
	out := func(name string) bool { return worktreesErr != nil || checkedOut["refs/heads/box/"+name] }
	for i, e := range v.OnBase {
		v.OnBase[i].CheckedOut = out(e.Branch)
		if r, ok := flags["box/"+e.Branch]; ok {
			v.OnBase[i].Flagged = r.count
		}
	}

	// The host-run files are listed for the newest waiting rows only.
	// Both read the base and tips this list was made at, the same commits the
	// row's ahead count and verdict describe.
	waitingTips := make(map[string]string, len(waiting))
	for _, b := range waiting {
		if details[b.Name] {
			waitingTips[b.Name] = b.Tip
		}
	}
	hostFiles := c.review.forBranches(ctx, g, cl.Of, res.BaseSha, waitingTips)
	edited := c.review.editedForBranches(ctx, g, cl.Of, res.BaseSha, waitingTips)
	// A check that ran out of time was not made: its row says so like a row
	// past cameHomeDetailMax, not with an error of its own.
	v.Unfinished = v.Unchecked > 0 || ctx.Err() != nil
	if ctx.Err() != nil {
		for name, hf := range hostFiles {
			if hf.Error != "" {
				delete(hostFiles, name)
				delete(edited, name)
				details[name] = false
			}
		}
	}
	for _, b := range waiting {
		row := web.CameHomeBranch{
			HostFiles:  hostFiles[b.Name],
			Edited:     edited[b.Name],
			Branch:     b.Name,
			Tip:        b.Tip,
			When:       b.When,
			CheckedOut: out(b.Name),
			Details:    details[b.Name],
			Review:     reviewCommand(cl.Of, res.Base, "box/"+b.Name),
		}
		if row.Details {
			row.Ahead = b.Ahead
			v.Unfinished = v.Unfinished || (!b.Counted && res.BaseSha != "")
		}
		if r, ok := flags["box/"+b.Name]; ok {
			row.Flagged, row.Record = r.count, r.record
		}
		if row.HostFiles == nil {
			v.Undetailed++
		}
		v.Branches = append(v.Branches, row)
	}
	c.mu.Lock()
	v.Returning = c.returning[profile]
	last := c.last[profile]
	c.mu.Unlock()
	if last == nil || last.Back == "" || c.backNoteHolds(cl.Of, *last, v) {
		v.Last = last
	}
	return v, nil
}

// backNoteHolds reports whether what a "Bring it back" said is still about
// something: its entry (branch and commit) is in the list v shows, which leaves
// out commits the host has. A note of a run that itself dropped the entry
// explains a row that went, and holds until the branch is deleted again or the
// host has the commit. With the list unreadable it holds.
func (c *cameHome) backNoteHolds(of string, n web.CameHomeLast, v web.CameHomeView) bool {
	if v.DeletedError != "" {
		return true
	}
	listed := func(sameTip bool) bool {
		return slices.ContainsFunc(v.Deleted, func(e web.CameHomeDeletedBranch) bool {
			return e.Branch == n.Back && (!sameTip || e.Tip == n.Tip)
		})
	}
	if !n.Dropped {
		return listed(true)
	}
	has, err := c.hostHas(of, n.Tip)
	return !listed(false) && (err != nil || !has)
}

// git is the host git the page's reads run.
func (c *cameHome) git() (clone.Git, error) {
	if g := c.hooks.env.Git; g != nil {
		return g, nil
	}
	eg, err := clone.NewExecGit()
	if err != nil {
		return nil, err
	}
	return eg, nil
}

// sameRepo matches a hand-back record's repo to of: as spelled, or by the path
// both resolve to. Two projects of one repo may spell it differently, and a
// flagged file must hold for both.
func sameRepo(of string) func(string) bool {
	real := cloneKey(of)
	return func(other string) bool { return other == of || cloneKey(other) == real }
}

// deletedRows is the repo's deleted list as the page shows it, newest first.
// An entry whose commit the host has again is left out, since no return needs
// to leave it anymore; with that check unable to run all are shown.
func (c *cameHome) deletedRows(ctx context.Context, g clone.Git, of string) ([]web.CameHomeDeletedBranch, string) {
	rows := []web.CameHomeDeletedBranch{}
	if c.hooks.dataDir == "" {
		return rows, ""
	}
	list, err := clone.ReadDeleted(c.hooks.dataDir, of)
	if err != nil {
		log.Printf("came home: the list of deleted branches of %q could not be read: %v", of, err)
		return rows, "could not read the list of deleted branches: " + clone.Sanitize(err.Error())
	}
	var inHost map[string]bool
	if sg, ok := g.(clone.StdinGit); ok && len(list) > 0 {
		tips := make([]string, len(list))
		for i, e := range list {
			tips[i] = e.Tip
		}
		if inHost, err = clone.TipsInHost(ctx, sg, of, tips); err != nil {
			log.Printf("came home: cannot tell which deleted branches %q has again: %v", of, err)
		}
	}
	for _, e := range slices.Backward(list) { // the list is oldest first
		if !inHost[e.Tip] {
			rows = append(rows, web.CameHomeDeletedBranch{Branch: e.Branch, Tip: e.Tip, At: e.At.UTC().Format(time.RFC3339)})
		}
	}
	return rows, ""
}

// branchFlags is what the pending hand-back records say of one box/<b>: how many
// files they flag together, and the record a row opens.
type branchFlags struct {
	count  int
	record string
}

// BringHome starts a return like the session menu's "Bring work home now" but
// fast-forward only (session.ReturnNowFastForward): a box/<b> the host has
// moved on is reported not-ff and kept, never overwritten. It runs in the
// background and bounded by session.BackgroundReturnTimeout. ReturnWork takes
// the clone's lock, records what a branch flagged and never moves a checked-out
// box/<b>. The return is audited before it starts; with no audit sink nothing
// starts (fail closed, as mergeAudit does).
func (c *cameHome) BringHome(profile, actor string) error {
	return c.start(profile, actor, nil, nil)
}

// BringHomeOverride is BringHome with the one override a not-home row offers
// (#426). Only o's branch name and word come from the page: the return state is
// read again here, and o must match it (overwrite: the branch is listed not-ff;
// old-history: it is listed refused and overridable), else *web.CameHomeStale
// and nothing is audited or started. The run is forced (returnModeFor: no
// merge-home in this run, and the tip is marked so no later run merges it by
// itself) and may override that branch only, every other branch only fast-forwards, and every
// check of Fetch runs again on a fresh bundle; the override is audited
// (clone_override, in actor's name) right before the ref moves and is a
// compare-and-swap on the tip the row names (overrideAudit, clone.Fetch).
func (c *cameHome) BringHomeOverride(profile, actor string, o web.CameHomeOverride) error {
	return c.start(profile, actor, &o, nil)
}

// start is BringHome, BringHomeOverride when o is set, and BringBack when back
// is. Order: the clone and its copy, the repo guard, busy (taken before
// anything is read or audited, so two clicks cannot both pass), the override's
// re-read of the return state or back's of the deleted list, the
// clone_bring_home row, then the run. back's entry stays in the deleted list:
// the run is told to bring the branch all the same, and the entry goes once the
// host has the tip (the return's tidy), so a run that fails or never happens
// loses nothing and the row stays.
func (c *cameHome) start(profile, actor string, o *web.CameHomeOverride, back *web.CameHomeDelete) error {
	cl, err := c.cloneOf(profile)
	if err != nil {
		return err
	}
	if c.hooks.unavailable != "" {
		return &web.CameHomeUnavailable{Reason: c.hooks.unavailable}
	}
	// Bring it back may run in another copy of the repo (holderOf), so only a
	// plain bring-home needs this one's folder here.
	if back == nil && !hasFolder(cl.Dir) {
		return web.ErrCameHomeNoCopy
	}
	if err := c.hooks.checkOf(cl.Of); err != nil {
		return &web.CameHomeUnavailable{Reason: clone.Sanitize(err.Error())}
	}
	// Busy is taken before the audit so two clicks cannot both pass the check.
	c.mu.Lock()
	if c.returning[profile] {
		c.mu.Unlock()
		return web.ErrCameHomeBusy
	}
	c.returning[profile] = true
	c.mu.Unlock()
	// profile and cl may move to another copy below (back).
	done := func() {
		c.mu.Lock()
		delete(c.returning, profile)
		c.mu.Unlock()
	}
	opts := session.ReturnOpts{Trigger: session.ReturnNowFastForward, Actor: actor}
	if o != nil {
		if err := c.overrideHolds(cl, *o); err != nil {
			done()
			return err
		}
		if o.Override == web.CameHomeOverwrite {
			opts.Overwrite = []string{o.Branch}
		} else {
			opts.AllowOldHistory = []string{o.Branch}
		}
	}
	detail := "now"
	if back != nil {
		holder, err := c.holderOf(cl, *back)
		if err != nil {
			done()
			return err
		}
		cl, profile = holder, holder.Profile
		opts.BringBack = []clone.Asked{{Branch: back.Branch, Tip: back.Tip}}
		detail = "back " + sha12(back.Tip) + " box/" + back.Branch
	}
	if c.hooks.audit == nil {
		done()
		return errors.New("no audit store")
	}
	if err := c.hooks.audit(broker.CredEvent{Action: "clone_bring_home", Kind: "clone", Name: profile, Actor: actor, Detail: detail}); err != nil {
		done()
		return err
	}
	if back != nil {
		c.mu.Lock()
		c.forgetBackNotes(cl.Of, back.Branch)
		c.mu.Unlock()
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), session.BackgroundReturnTimeout)
		defer cancel()
		sum := c.ret(ctx, cl, opts)
		if back != nil {
			c.finishBack(cl, *back, sum)
			return
		}
		c.finish(profile, sum)
	}()
	return nil
}

// overrideHolds reads cl's return state again and reports whether it still
// lists o's branch the way o's word needs: not-ff for an overwrite, refused
// and overridable for an old history. A state that is missing or no longer
// matches is *web.CameHomeStale; one that cannot be read refuses.
func (c *cameHome) overrideHolds(cl config.Clone, o web.CameHomeOverride) error {
	stale := &web.CameHomeStale{Branch: o.Branch, Override: o.Override}
	// The route checked the name; a state row can hold a sanitized name
	// ValidBranch refuses (reason "name"), which is never one to override.
	if clone.ValidBranch(o.Branch) != nil || c.hooks.dataDir == "" {
		return stale
	}
	st, ok, err := clone.ReadReturnState(c.hooks.dataDir, cl.Dir)
	if err != nil {
		log.Printf("came home: the return state of %q could not be read: %v", cl.Profile, err)
		return &web.CameHomeUnavailable{Reason: "cannot read what is not home: " + clone.Sanitize(err.Error())}
	}
	if !ok {
		return stale
	}
	for _, n := range st.NotHome {
		if n.Branch != o.Branch {
			continue
		}
		switch {
		case o.Override == web.CameHomeOverwrite && n.Reason == clone.ReasonNotFF,
			o.Override == web.CameHomeOldHistory && n.Reason == clone.ReasonRefused && n.Overridable:
			return nil
		}
		return stale
	}
	return stale
}

// DeleteBranches deletes the box/* branches of the profile's repo that the page
// listed as merged, at the tip the page saw. Order: the repo guard (checkOf),
// busy when a return from this page runs, the clone's lock (the one every
// return and refresh holds), then the base; entries with a pending hand-back
// record are kept; clone.DeleteMergedBoxBranches re-checks every remaining one
// (still at its tip, an ancestor of the base, checked out nowhere) and deletes
// them in one transaction. One audit row per branch is written first, and with
// no audit sink or a row that cannot be written nothing is deleted (fail
// closed). Same-changes branches are never deleted: they are not merged.
func (c *cameHome) DeleteBranches(ctx context.Context, profile, actor string, want []web.CameHomeDelete) (web.CameHomeDeleted, error) {
	out := web.CameHomeDeleted{Deleted: []string{}, Kept: []web.CameHomeKept{}}
	cl, err := c.cloneOf(profile)
	if err != nil {
		return out, err
	}
	if err := c.hooks.checkOf(cl.Of); err != nil {
		return out, &web.CameHomeUnavailable{Reason: clone.Sanitize(err.Error())}
	}
	c.mu.Lock()
	busy := c.returning[profile]
	c.mu.Unlock()
	if busy {
		return out, web.ErrCameHomeBusy
	}
	lctx, cancel := context.WithTimeout(ctx, c.lockWait)
	defer cancel()
	release, locked := c.hooks.lockClone(lctx, cloneKey(cl.Dir))
	defer release()
	if !locked {
		return out, web.ErrCameHomeBusy
	}
	g, base, baseSha, err := c.deleteBase(ctx, cl.Of)
	if err != nil {
		return out, err
	}

	// A branch with a pending hand-back record is never deleted. With the
	// records unreadable nothing is.
	flagged, err := c.flaggedIn(cl.Of)
	if err != nil {
		return out, err
	}
	var ask []clone.BoxBranch
	for _, w := range want {
		if flagged["box/"+w.Branch] {
			out.Kept = append(out.Kept, web.CameHomeKept{Branch: w.Branch, Why: "has files flagged for review"})
			continue
		}
		ask = append(ask, clone.BoxBranch{Name: w.Branch, Tip: w.Tip})
	}

	audited := 0
	res, err := clone.DeleteMergedBoxBranches(ctx, g, c.hooks.dataDir, cl.Of, base, baseSha, ask, func(del []clone.BoxBranch) error {
		if c.hooks.audit == nil {
			return fmt.Errorf("%w: no audit store", web.ErrCameHomeAudit)
		}
		for _, b := range del {
			if err := c.hooks.audit(broker.CredEvent{Action: "clone_delete_box_branch", Kind: "clone", Name: profile, Actor: actor,
				Detail: b.Tip + " box/" + b.Name + " " + cl.Of}); err != nil {
				return fmt.Errorf("%w: %v", web.ErrCameHomeAudit, err)
			}
			audited++
		}
		return nil
	})
	if err != nil {
		if audited > 0 {
			// "nothing deleted" is said only where it is known: a failure that
			// left a ref gone may have deleted some, so that row says to check.
			detail := fmt.Sprintf("nothing deleted: %d branches: failed", audited)
			switch {
			case errors.Is(err, clone.ErrBranchesMoved):
				detail = fmt.Sprintf("nothing deleted: %d branches: moved", audited)
			case errors.Is(err, clone.ErrDeleteUnconfirmed):
				detail = fmt.Sprintf("not confirmed: %d branches: failed: check the repo", audited)
			}
			if aerr := c.hooks.audit(broker.CredEvent{Action: "clone_delete_box_branch_failed", Kind: "clone", Name: profile, Actor: actor, Detail: detail}); aerr != nil {
				log.Printf("came home: the failed delete of %q could not be audited: %v", profile, aerr)
			}
		}
		empty := web.CameHomeDeleted{Deleted: []string{}, Kept: []web.CameHomeKept{}}
		switch {
		case errors.Is(err, clone.ErrBranchesMoved):
			return empty, web.ErrCameHomeMoved
		case errors.Is(err, clone.ErrDeleteUnconfirmed):
			log.Printf("came home: delete in %q not confirmed: %v", cl.Of, err)
			return empty, &web.CameHomeUnavailable{Reason: clone.ErrDeleteUnconfirmed.Error()}
		case errors.Is(err, clone.ErrBoxRefsLinked):
			return empty, &web.CameHomeUnavailable{Reason: err.Error() + "; nothing was deleted"}
		}
		return empty, err
	}
	out.Deleted = append(out.Deleted, res.Deleted...)
	for _, k := range res.Kept {
		out.Kept = append(out.Kept, web.CameHomeKept{Branch: k.Branch, Why: k.Why})
	}
	return out, nil
}

// finish records how a return ended and frees the profile, in one step so the
// page never sees "not returning" without the reason. A return that was skipped
// (clone mode unavailable, a session using the clone, docker down, a refused
// clone_of) or failed returns a summary, not an error: the click answered 202
// before it ran, so without this nothing would say why no branch came home. A
// return that did its job clears the earlier note.
func (c *cameHome) finish(profile string, sum session.ReturnSummary) {
	skipped, errText := clone.Sanitize(sum.Skipped), clone.Sanitize(sum.Error)
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.returning, profile)
	if skipped == "" && errText == "" {
		delete(c.last, profile)
		return
	}
	log.Printf("came home: bring %q home did not finish: skipped=%q error=%q", profile, skipped, errText)
	c.last[profile] = &web.CameHomeLast{At: time.Now().UTC().Format(time.RFC3339), Skipped: skipped, Error: errText}
}

// finishBack ends the run of a "Bring it back". It worked when the host has the
// listed commit: not when the run merely said nothing (a branch the copy does
// not have ends a run in silence), nor when the branch came home at another
// commit, since the entry and its row then stay. Only when the host cannot be
// asked does the run's Home count. Otherwise the page is told why, and the
// entry, still there, keeps the row and its button.
func (c *cameHome) finishBack(cl config.Clone, b web.CameHomeDelete, sum session.ReturnSummary) {
	came, err := c.hostHas(cl.Of, b.Tip)
	if err == nil && came {
		// The return's tidy does not run after a cut listing or a failed
		// check, and an entry left behind would keep the branch away if it
		// later left the host another way.
		ctx, cancel := context.WithTimeout(context.Background(), cameHomeLockWait)
		defer cancel()
		if _, err := clone.ForgetDeleted(ctx, c.hooks.dataDir, cl.Of, b.Branch, b.Tip); err != nil {
			log.Printf("came home: could not take %q off the list of deleted branches of %q: %v", b.Branch, cl.Of, err)
		}
	}
	if err != nil {
		log.Printf("came home: cannot tell whether %q has box/%s back: %v", cl.Of, b.Branch, err)
		came = slices.Contains(sum.Home, "box/"+b.Branch)
	}
	var last *web.CameHomeLast
	if !came {
		last = &web.CameHomeLast{At: time.Now().UTC().Format(time.RFC3339), Back: b.Branch, Tip: b.Tip, Dropped: c.entryGone(cl.Of, b),
			Skipped: clone.Sanitize(sum.Skipped), Error: clone.Sanitize(sum.Error)}
		if last.Skipped == "" && last.Error == "" {
			last.Error = c.whyNotBack(cl, b, sum)
		}
		log.Printf("came home: box/%s did not come back from %q: skipped=%q %q", b.Branch, cl.Profile, last.Skipped, last.Error)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.returning, cl.Profile)
	if came {
		delete(c.tried, triedKey(b))
		delete(c.last, cl.Profile)
		c.forgetBackNotes(cl.Of, b.Branch)
		return
	}
	c.markTried(cl.Profile, b)
	c.last[cl.Profile] = last
}

// triedKey is the deleted work a press is about; the commit makes it one repo's.
func triedKey(b web.CameHomeDelete) string { return b.Branch + "@" + b.Tip }

// markTried records that a press ran in profile's copy and did not bring b, so
// the next one goes to another copy first (holderOf). c.mu is held. Unlike the
// notes in c.last, a later press does not drop it.
func (c *cameHome) markTried(profile string, b web.CameHomeDelete) {
	k := triedKey(b)
	if c.tried[k] == nil {
		c.tried[k] = map[string]bool{}
	}
	c.tried[k][profile] = true
}

// forgetBackNotes drops what an earlier "Bring it back" of branch said in any
// copy of the repo of. c.mu is held.
func (c *cameHome) forgetBackNotes(of, branch string) {
	same := sameRepo(of)
	for _, o := range c.hooks.clones() {
		if l := c.last[o.Profile]; l != nil && l.Back == branch && same(o.Of) {
			delete(c.last, o.Profile)
		}
	}
}

// hostHas reports whether a branch of the repo of reaches tip.
func (c *cameHome) hostHas(of, tip string) (bool, error) {
	g, err := c.git()
	if err != nil {
		return false, err
	}
	sg, ok := g.(clone.StdinGit)
	if !ok {
		return false, errors.New("the host git cannot take commands on stdin")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cameHomeHostReserve)
	defer cancel()
	in, err := clone.TipsInHost(ctx, sg, of, []string{tip})
	return in[tip], err
}

// hostHasBranch reports whether the repo of has a box/<branch>; false when that
// cannot be told.
func (c *cameHome) hostHasBranch(of, branch string) bool {
	g, err := c.git()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), cameHomeHostReserve)
	defer cancel()
	list, err := clone.ListBoxBranches(ctx, g, of, cameHomeListMax, cameHomeMergedMax, 0)
	named := func(b clone.BoxBranch) bool { return b.Name == branch }
	return err == nil && (slices.ContainsFunc(list.Ahead, named) || slices.ContainsFunc(list.Merged, named))
}

// entryGone reports that the deleted list was read and has no entry of b.
func (c *cameHome) entryGone(of string, b web.CameHomeDelete) bool {
	list, err := clone.ReadDeleted(c.hooks.dataDir, of)
	return err == nil && !slices.ContainsFunc(list, func(e clone.DeletedBranch) bool { return e.Branch == b.Branch && e.Tip == b.Tip })
}

// whyNotBack is the sentence for a run that ran and did not bring b.
func (c *cameHome) whyNotBack(cl config.Clone, b web.CameHomeDelete, sum session.ReturnSummary) string {
	ref := "box/" + b.Branch
	// The branch taken for its commit, when the run took one, is the one that
	// holds the work: its reason comes before the asked name's.
	for _, name := range []string{sum.ByTip[b.Branch], b.Branch} {
		i := slices.IndexFunc(sum.NotHome, func(n session.NotHomeBranch) bool { return n.Branch == name })
		if i < 0 {
			continue
		}
		n := sum.NotHome[i]
		why := n.Detail
		if why == "" {
			why = notBackWhy[n.Reason]
		}
		if why == "" {
			why = n.Reason
		}
		return clone.Sanitize("box/" + name + " did not come home: " + why)
	}
	// The run did not list it, and neither the name nor the commit was in what
	// it brought. Say only what is known: that cl's copy does not have the work
	// once its return marked it (Gone), and that no copy has it once all are.
	// The branch may be home at another commit, from this run or an earlier one.
	marked, nowhere, again := c.copiesAfter(cl, b)
	what := ref + " did not come home from " + cl.Profile + "'s copy."
	if marked {
		what = ref + " is not in " + cl.Profile + "'s copy any more."
	}
	none := " The work is not in any copy."
	if slices.Contains(sum.Home, ref) || c.hostHasBranch(cl.Of, b.Branch) {
		what = ref + " came home at another commit."
		none = " The deleted one (" + b.Tip[:min(len(b.Tip), 7)] + ") is not in any copy."
	}
	switch {
	case nowhere:
		return what + none
	case again:
		which := "the other copy"
		if len(c.otherCopies(cl)) > 1 {
			which = "another copy"
		}
		return what + " Press Bring it back again to try " + which + "."
	}
	return what
}

// notBackWhy words a not-home reason that came without a detail.
var notBackWhy = map[string]string{
	clone.ReasonNotFF:      "the box/ branch here has commits the copy lacks",
	clone.ReasonCheckedOut: "it is checked out in this repo",
	clone.ReasonRefused:    "its history was refused",
	clone.ReasonTooLarge:   "it is too large",
	clone.ReasonDeferred:   "the run ran out of time",
	clone.ReasonFailed:     "the run failed",
}

var _ web.CameHomeService = (*cameHome)(nil)

// reviewCommand is the one review command both Came home and `clone fetch`
// print (#424): the repo and the base..ref range, each shell-quoted.
func reviewCommand(of, base, ref string) string {
	return "git -C " + shellQuote(of) + " log -p " + shellQuote(base+".."+ref)
}

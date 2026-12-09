package main

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/handback"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

// cameHomeMax bounds each side of the list (not merged, merged) one page load
// reads from the user's repo.
const cameHomeMax = 50

// cameHomeMergedMax bounds the merged side of the list.
const cameHomeMergedMax = 500

// cameHome is the profile page's "Came home" list and its "Bring work home
// now": the box/* branches of a private copy's repo against main, and the
// existing clone return (hooks.ReturnWork). It merges nothing.
type cameHome struct {
	hooks   *cloneHooks
	flagged *flaggedView
	review  *cloneReview                                                                  // the host-run files of each branch (#405)
	list    func(context.Context, clone.Git, string) (clone.BoxBranchList, error)         // clone.ListBoxBranches
	ret     func(context.Context, config.Clone, session.ReturnOpts) session.ReturnSummary // hooks.ReturnWork

	mu        sync.Mutex
	returning map[string]bool              // profile -> a bring-home is running
	last      map[string]*web.CameHomeLast // profile -> its latest bring-home that did not do its job
}

func newCameHome(h *cloneHooks, f *flaggedView) *cameHome {
	c := &cameHome{
		hooks:   h,
		flagged: f,
		list: func(ctx context.Context, g clone.Git, of string) (clone.BoxBranchList, error) {
			return clone.ListBoxBranches(ctx, g, of, cameHomeMax, cameHomeMergedMax, true)
		},
		ret:       h.ReturnWork,
		returning: map[string]bool{},
		last:      map[string]*web.CameHomeLast{},
	}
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
	v := web.CameHomeView{Repo: cl.Of, Branches: []web.CameHomeBranch{}, Merged: []string{}}
	if err := c.hooks.checkOf(cl.Of); err != nil {
		v.Error = clone.Sanitize(err.Error())
		return v, nil
	}
	var g clone.Git = c.hooks.env.Git
	if g == nil {
		eg, err := clone.NewExecGit()
		if err != nil {
			return web.CameHomeView{}, &web.CameHomeUnavailable{Reason: err.Error()}
		}
		g = eg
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
	v.Base, v.Skipped, v.Cut = res.Base, res.Skipped, res.CutAhead || res.CutMerged
	of := shellQuote(cl.Of)

	// What each branch flagged for review: the records a return left for this
	// repo. A record names its branch as the host sees it, box/<name>.
	flags := map[string]handback.Record{}
	if c.flagged != nil {
		recs, err := c.flagged.Pending()
		if err != nil {
			log.Printf("came home: some hand-back records could not be read: %v", err)
		}
		for _, r := range recs {
			if r.Kind == handback.KindClone && r.CloneOf == cl.Of {
				flags[r.Branch] = r
			}
		}
	}
	names := make([]string, len(res.Ahead))
	for i, b := range res.Ahead {
		names[i] = b.Name
	}
	hostFiles := c.review.forBranches(ctx, g, cl.Of, names)
	for _, b := range res.Ahead {
		row := web.CameHomeBranch{
			HostFiles: hostFiles[b.Name],
			Branch:    b.Name,
			Ahead:     b.Ahead,
			Review:    "git -C " + of + " log -p " + shellQuote(res.Base+"..box/"+b.Name),
		}
		if r, ok := flags["box/"+b.Name]; ok {
			row.Flagged, row.Record = len(r.Flags), r.ID
		}
		v.Branches = append(v.Branches, row)
	}
	if len(res.Merged) > 0 {
		refs := make([]string, len(res.Merged))
		for i, m := range res.Merged {
			v.Merged = append(v.Merged, m.Name)
			refs[i] = shellQuote("box/" + m.Name)
		}
		v.Prune = "git -C " + of + " branch -d " + strings.Join(refs, " ")
	}
	c.mu.Lock()
	v.Returning = c.returning[profile]
	v.Last = c.last[profile]
	c.mu.Unlock()
	return v, nil
}

// BringHome starts a return like the session menu's "Bring work home now" but
// fast-forward only (session.ReturnNowFastForward): a box/<b> the host has
// moved on is reported not-ff and kept, never overwritten. It runs in the
// background and bounded by session.BackgroundReturnTimeout. ReturnWork takes
// the clone's lock, records what a branch flagged and never moves a checked-out
// box/<b>. The return is audited before it starts; with no audit sink nothing
// starts (fail closed, as mergeAudit does).
func (c *cameHome) BringHome(profile, actor string) error {
	cl, err := c.cloneOf(profile)
	if err != nil {
		return err
	}
	if c.hooks.unavailable != "" {
		return &web.CameHomeUnavailable{Reason: c.hooks.unavailable}
	}
	if fi, err := os.Lstat(cl.Dir); err != nil || !fi.IsDir() {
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
	done := func() {
		c.mu.Lock()
		delete(c.returning, profile)
		c.mu.Unlock()
	}
	if c.hooks.audit == nil {
		done()
		return errors.New("no audit store")
	}
	if err := c.hooks.audit(broker.CredEvent{Action: "clone_bring_home", Kind: "clone", Name: profile, Actor: actor, Detail: "now"}); err != nil {
		done()
		return err
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), session.BackgroundReturnTimeout)
		defer cancel()
		sum := c.ret(ctx, cl, session.ReturnOpts{Trigger: session.ReturnNowFastForward})
		c.finish(profile, sum)
	}()
	return nil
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

var _ web.CameHomeService = (*cameHome)(nil)

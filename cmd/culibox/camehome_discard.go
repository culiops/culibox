package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/handback"
	"github.com/culiops/culibox/internal/web"
)

// DiscardBranch deletes one box/* branch of the profile's repo although its
// commits may be on no other branch. The order is DeleteBranches': the repo
// guard, busy, the clone's lock, the base, the flagged records (with them
// unreadable nothing is deleted); clone.DiscardBoxBranch then re-checks the
// branch and deletes it. The audit row is written before anything changes, and
// without one nothing is deleted.
func (c *cameHome) DiscardBranch(ctx context.Context, profile, actor string, b web.CameHomeDelete) error {
	cl, err := c.cloneOf(profile)
	if err != nil {
		return err
	}
	if err := c.hooks.checkOf(cl.Of); err != nil {
		return &web.CameHomeUnavailable{Reason: clone.Sanitize(err.Error())}
	}
	ref := "box/" + b.Branch
	refuse := func(code, why string) error { return &web.CameHomeRefused{Code: code, Msg: ref + why} }
	busy := &web.CameHomeRefused{Code: web.CameHomeBusy, Msg: "work is being brought home to this repo; try again when it has finished"}
	if c.returningFor(cl.Of) {
		return busy
	}
	lctx, cancel := context.WithTimeout(ctx, c.lockWait)
	defer cancel()
	release, locked := c.hooks.lockClone(lctx, cloneKey(cl.Dir))
	defer release()
	if !locked {
		return busy
	}
	if c.hooks.dataDir == "" {
		return &web.CameHomeUnavailable{Reason: "there is no data folder to remember the delete in"}
	}
	g, base, baseSha, err := c.deleteBase(ctx, cl.Of)
	if err != nil {
		return err
	}
	flagged, err := c.flaggedIn(cl.Of)
	if err != nil {
		return err
	}
	if flagged[ref] {
		return refuse(web.CameHomeFlagged, " has files flagged for your review, so it was not deleted. Review them first.")
	}

	audited := false
	row := func(action, detail string) error {
		return c.hooks.audit(broker.CredEvent{Action: action, Kind: "clone", Name: profile, Actor: actor, Detail: detail})
	}
	kept, err := clone.DiscardBoxBranch(ctx, g, c.hooks.dataDir, cl.Of, base, baseSha, clone.BoxBranch{Name: b.Branch, Tip: b.Tip}, func() error {
		if c.hooks.audit == nil {
			return fmt.Errorf("%w: no audit store", web.ErrCameHomeAudit)
		}
		if err := row("clone_discard_box_branch", b.Tip+" "+ref+" "+cl.Of); err != nil {
			return fmt.Errorf("%w: %v", web.ErrCameHomeAudit, err)
		}
		audited = true
		return nil
	})
	if err != nil && audited {
		// "nothing deleted" is said only where it is known.
		detail := "nothing deleted: " + ref + ": failed"
		switch {
		case errors.Is(err, clone.ErrBranchesMoved):
			detail = "nothing deleted: " + ref + ": moved"
		case errors.Is(err, clone.ErrDeleteUnconfirmed):
			detail = "not confirmed: " + ref + ": check the repo"
		}
		if aerr := row("clone_discard_box_branch_failed", detail); aerr != nil {
			log.Printf("came home: the failed delete of %q could not be audited: %v", profile, aerr)
		}
	}
	moved := func() error {
		return refuse(web.CameHomeMoved, " changed since the page was read, or is gone, so nothing was deleted.")
	}
	switch {
	case errors.Is(err, clone.ErrBranchesMoved):
		return moved()
	case errors.Is(err, clone.ErrDeleteUnconfirmed):
		log.Printf("came home: delete in %q not confirmed: %v", cl.Of, err)
		return &web.CameHomeUnavailable{Reason: clone.ErrDeleteUnconfirmed.Error()}
	case errors.Is(err, clone.ErrBoxRefsLinked):
		return &web.CameHomeUnavailable{Reason: err.Error() + "; nothing was deleted"}
	case err != nil:
		return err
	}
	switch kept {
	case "":
		return nil
	case "moved":
		return moved()
	case "checked out":
		return refuse(web.CameHomeCheckedOut, " is checked out in this repo or one of its worktrees, so it was not deleted.")
	case "not a plain branch":
		return refuse(web.CameHomeNotPlain, " points at another branch, so it was not deleted.")
	}
	return fmt.Errorf("box/%s was kept: %s", b.Branch, kept)
}

// BringBack starts one return, fast-forward only, that may not leave b out
// although it is in the deleted list (start).
func (c *cameHome) BringBack(profile, actor string, b web.CameHomeDelete) error {
	return c.start(profile, actor, nil, &b)
}

// holderOf is the copy whose return brings back b, with the busy mark moved to
// it from cl (start put it there). It is one that has a folder and may still
// have the work (not in the entry's Gone, set when a complete listing did not
// have it), cl first and then by profile name, taking those where no press has
// failed for b before any where one has: a copy that has only part of the work,
// or whose listing was cut, is never marked, and must not be picked for ever.
// With none that may have it, cl: the run then finds nothing, which finishBack
// says. Without cl's folder, any copy with one.
func (c *cameHome) holderOf(cl config.Clone, b web.CameHomeDelete) (config.Clone, error) {
	stale := &web.CameHomeStale{Branch: b.Branch, Override: web.CameHomeBringBack}
	if c.hooks.dataDir == "" {
		return cl, stale
	}
	list, err := clone.ReadDeleted(c.hooks.dataDir, cl.Of)
	if err != nil {
		log.Printf("came home: the list of deleted branches of %q could not be read: %v", cl.Of, err)
		return cl, &web.CameHomeUnavailable{Reason: "could not read the list of deleted branches: " + clone.Sanitize(err.Error())}
	}
	i := slices.IndexFunc(list, func(e clone.DeletedBranch) bool { return e.Branch == b.Branch && e.Tip == b.Tip })
	if i < 0 {
		return cl, stale
	}
	gone := goneIn(list[i])
	here := hasFolder(cl.Dir)
	others := c.otherCopies(cl)
	may := others
	if here {
		may = append([]config.Clone{cl}, others...)
	}
	may = slices.DeleteFunc(slices.Clone(may), func(o config.Clone) bool { return gone(o.Dir) })
	if len(may) == 0 {
		switch {
		case here:
			return cl, nil
		case len(others) == 0:
			return cl, web.ErrCameHomeNoCopy
		}
		may = others
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	tried := c.tried[triedKey(b)]
	untried := slices.DeleteFunc(slices.Clone(may), func(o config.Clone) bool { return tried[o.Profile] })
	if len(untried) == 0 {
		delete(c.tried, triedKey(b)) // every one was tried: start over
		untried = may
	}
	for _, o := range untried {
		if o.Profile == cl.Profile || !c.returning[o.Profile] {
			delete(c.returning, cl.Profile)
			c.returning[o.Profile] = true
			return o, nil
		}
	}
	return cl, web.ErrCameHomeBusy
}

// copiesAfter is what the deleted list says after a run of cl that did not
// bring b: whether cl's copy is marked as without it; whether no copy has it
// (the entry went, or every copy with a folder is marked); and whether the next
// press has another copy to try. With the list unreadable nothing is known. An
// entry that is gone went because no copy needs it.
func (c *cameHome) copiesAfter(cl config.Clone, b web.CameHomeDelete) (marked, nowhere, again bool) {
	list, err := clone.ReadDeleted(c.hooks.dataDir, cl.Of)
	if err != nil {
		return false, false, false
	}
	i := slices.IndexFunc(list, func(e clone.DeletedBranch) bool { return e.Branch == b.Branch && e.Tip == b.Tip })
	if i < 0 {
		return true, true, false
	}
	gone := goneIn(list[i])
	// Every profile of the repo counts for "no copy", also one a press would
	// not run in.
	same := sameRepo(cl.Of)
	nowhere = !slices.ContainsFunc(c.hooks.clones(), func(o config.Clone) bool {
		return same(o.Of) && hasFolder(o.Dir) && !gone(o.Dir)
	})
	others := c.otherCopies(cl)
	c.mu.Lock()
	defer c.mu.Unlock()
	tried := c.tried[triedKey(b)]
	again = slices.ContainsFunc(others, func(o config.Clone) bool { return !gone(o.Dir) && !tried[o.Profile] })
	return gone(cl.Dir), nowhere, again
}

// otherCopies is the other private copies of cl's repo that have a folder and
// pass the repo guard, by profile name.
func (c *cameHome) otherCopies(cl config.Clone) []config.Clone {
	same := sameRepo(cl.Of)
	var others []config.Clone
	for _, o := range c.hooks.clones() {
		if o.Profile == "" || o.Profile == cl.Profile || !same(o.Of) || !hasFolder(o.Dir) || c.hooks.checkOf(o.Of) != nil {
			continue
		}
		others = append(others, o)
	}
	slices.SortFunc(others, func(a, b config.Clone) int { return strings.Compare(a.Profile, b.Profile) })
	return others
}

// goneIn reports for a copy dir whether e marks it as no longer having the work.
func goneIn(e clone.DeletedBranch) func(dir string) bool {
	return func(dir string) bool {
		k, err := clone.CopyKey(dir)
		return err == nil && slices.Contains(e.Gone, k)
	}
}

// hasFolder reports whether a copy has been made at dir.
func hasFolder(dir string) bool {
	fi, err := os.Lstat(dir)
	return err == nil && fi.IsDir()
}

// returningFor reports whether a return started from the page runs for any copy
// of the repo of.
func (c *cameHome) returningFor(of string) bool {
	same := sameRepo(of)
	var copies []config.Clone
	if c.hooks.clones != nil {
		copies = c.hooks.clones()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(copies, func(o config.Clone) bool { return c.returning[o.Profile] && same(o.Of) })
}

// deleteBase is what both deletes need once the clone's lock is held: a git
// that takes commands on stdin, and the repo's base.
func (c *cameHome) deleteBase(ctx context.Context, of string) (g clone.StdinGit, base, baseSha string, err error) {
	hg, err := c.git()
	if err != nil {
		return nil, "", "", &web.CameHomeUnavailable{Reason: err.Error()}
	}
	g, ok := hg.(clone.StdinGit)
	if !ok {
		return nil, "", "", errors.New("the host git cannot take commands on stdin")
	}
	base, baseSha, err = clone.BaseBranch(ctx, g, of)
	if err != nil {
		return nil, "", "", fmt.Errorf("find the base branch: %s", clone.Sanitize(err.Error()))
	}
	if base == "" {
		return nil, "", "", &web.CameHomeUnavailable{Reason: "no main or master branch in " + of}
	}
	return g, base, baseSha, nil
}

// flaggedIn is the branches ("box/<name>") of the repo of with a pending
// hand-back record, which are never deleted. With the records unreadable it is
// an error: nothing may be deleted then. The repo is matched by resolved path
// too.
func (c *cameHome) flaggedIn(of string) (map[string]bool, error) {
	flagged := map[string]bool{}
	if c.flagged == nil {
		return flagged, nil
	}
	recs, err := c.flagged.Pending()
	if err != nil {
		log.Printf("came home: the hand-back records of %q could not be read; nothing was deleted: %v", of, err)
		return nil, &web.CameHomeUnavailable{Reason: "could not read this project's review records; nothing was deleted"}
	}
	same := sameRepo(of)
	for _, r := range recs {
		if r.Kind == handback.KindClone && same(r.CloneOf) {
			flagged[r.Branch] = true
		}
	}
	return flagged, nil
}

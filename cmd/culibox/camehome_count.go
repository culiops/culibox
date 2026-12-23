package main

import (
	"context"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/web"
)

const (
	// cameHomeCountBound is how long one count may take, all repos together.
	cameHomeCountBound = 10 * time.Second
	// cameHomeCountWorkers is how many repos one count reads at once.
	cameHomeCountWorkers = 4
)

// countFlight is the one count that is running.
type countFlight struct {
	done  chan struct{}
	repos []web.CameHomeRepoCount // set before done closes, then read only
}

// Counts is the sidebar's light read: per repo of a private copy, how many
// box/* branches wait. It lists names, tips and dates and leaves out the ones
// an earlier page load found to hold the same changes; it starts no check, no
// file listing and no commit count, so it can only be too high, never too low.
//
// One count runs at a time. Who asks meanwhile does not get it, since it may
// have read the repo before what they ask about happened (a return that just
// ended): they all share the next one. It runs on its own context: a closed
// page must not fail the others' answer.
func (c *cameHome) Counts(ctx context.Context) ([]web.CameHomeRepoCount, error) {
	c.mu.Lock()
	var f *countFlight
	switch {
	case c.counting == nil:
		f = &countFlight{done: make(chan struct{})}
		c.counting = f
		go c.fly(f)
	case c.nextCount == nil:
		f = &countFlight{done: make(chan struct{})}
		c.nextCount = f
	default:
		f = c.nextCount
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.repos, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// fly runs the count f, then the one that was asked for meanwhile, if any.
func (c *cameHome) fly(f *countFlight) {
	for f != nil {
		ctx, cancel := context.WithTimeout(context.Background(), c.countBound)
		f.repos = c.countRepos(ctx)
		cancel()
		c.mu.Lock()
		next := c.nextCount
		c.counting, c.nextCount = next, nil
		c.mu.Unlock()
		close(f.done)
		f = next
	}
}

// repoCopies is one repo and the projects that are private copies of it.
type repoCopies struct {
	profiles []string // sorted
	ofs      []string // every spelling of the repo, the first project's first
}

// countedRepos groups the private copies by the resolved path of their source.
func (c *cameHome) countedRepos() []repoCopies {
	var clones []config.Clone
	if c.hooks.clones != nil {
		clones = slices.Clone(c.hooks.clones())
	}
	slices.SortStableFunc(clones, func(a, b config.Clone) int { return strings.Compare(a.Profile, b.Profile) })
	var repos []repoCopies
	at := map[string]int{}
	for _, cl := range clones {
		if cl.Profile == "" {
			continue // the entry of an invalid config: no project to open
		}
		key := cloneKey(cl.Of)
		i, ok := at[key]
		if !ok {
			i = len(repos)
			at[key] = i
			repos = append(repos, repoCopies{})
		}
		repos[i].profiles = append(repos[i].profiles, cl.Profile)
		if !slices.Contains(repos[i].ofs, cl.Of) {
			repos[i].ofs = append(repos[i].ofs, cl.Of)
		}
	}
	return repos
}

// countRepos reads every repo, a few at once, each with its own part of ctx's
// time, so one that does not answer cannot use up the others'.
func (c *cameHome) countRepos(ctx context.Context) []web.CameHomeRepoCount {
	repos := c.countedRepos()
	out := make([]web.CameHomeRepoCount, len(repos))
	if len(repos) == 0 {
		return out
	}
	rounds := (len(repos) + cameHomeCountWorkers - 1) / cameHomeCountWorkers
	each := c.countBound / time.Duration(rounds)
	slots := make(chan struct{}, cameHomeCountWorkers)
	var wg sync.WaitGroup
	for i, r := range repos {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			rctx, cancel := context.WithTimeout(ctx, each)
			defer cancel()
			out[i] = c.countRepo(rctx, r)
		})
	}
	wg.Wait()
	return out
}

func (c *cameHome) countRepo(ctx context.Context, r repoCopies) web.CameHomeRepoCount {
	n := web.CameHomeRepoCount{Repo: r.ofs[0], Profiles: r.profiles}
	// The guard of every host git in a clone_of, before any runs.
	for _, of := range r.ofs {
		if err := c.countCheck(of); err != nil {
			n.Error = clone.Sanitize(err.Error())
			return n
		}
	}
	g, err := c.git()
	if err != nil {
		n.Error = clone.Sanitize(err.Error())
		return n
	}
	res, err := c.countList(ctx, g, n.Repo)
	if err != nil {
		log.Printf("came home: count the branches of %q: %v", n.Repo, err)
		n.Error = "could not list the box/* branches: " + clone.Sanitize(err.Error())
		return n
	}
	if res.Base == "" {
		n.Error = "no main or master branch in " + n.Repo
		return n
	}
	n.Base, n.Cut = res.Base, res.CutAhead
	tips := make(map[string]string, len(res.Ahead))
	for _, b := range res.Ahead {
		tips[b.Name] = b.Tip
	}
	// The verdicts are cached under the path each project's own page lists.
	verdicts := map[string]clone.OnBase{}
	for _, of := range r.ofs {
		for name, v := range c.jobs.Cached(of, res.BaseSha, tips) {
			if v == clone.OnBaseSame {
				verdicts[name] = v
			}
		}
	}
	for _, b := range res.Ahead {
		if verdicts[b.Name] != clone.OnBaseSame {
			n.Waiting++
			n.Newest = max(n.Newest, b.When)
		}
	}
	return n
}

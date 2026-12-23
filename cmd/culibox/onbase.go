package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/clone"
)

const (
	// onBaseWorkers is how many on-base checks one repo's job runs at once.
	onBaseWorkers = 4
	// onBaseJobBound is how long one repo's background job may run. It is not
	// tied to the request that started it, so the next page open finds the
	// answers in the cache.
	onBaseJobBound = 2 * time.Minute
	// onBaseCacheMax bounds the verdict cache; a full cache drops an entry.
	onBaseCacheMax = 512
	// cameHomeVerdictWait is the most a list request waits for the job.
	cameHomeVerdictWait = 6 * time.Second
)

// onBaseKey is one verdict's identity: a commit id fixes the answer, so the
// cache needs no expiry.
type onBaseKey struct{ of, base, tip string }

// onBaseJob is the one running job of a repo: a queue the workers drain.
type onBaseJob struct {
	queue   []onBaseKey
	queued  map[onBaseKey]bool // queued or being checked
	busy    int                // checks in flight
	workers int
	done    chan struct{} // closed when the job ends
	ctx     context.Context
	cancel  context.CancelFunc
}

// onBaseJobs keeps the verdicts of box branches against the base and runs the
// checks that fill them, one background job per repo (single flight).
type onBaseJobs struct {
	// check decides one tip; an error means "not decided" and is never cached.
	check func(ctx context.Context, of, base, tip string) (clone.OnBase, error)
	// bound is how long one job may run (onBaseJobBound; tests shorten it).
	bound time.Duration

	mu    sync.Mutex
	cache map[onBaseKey]clone.OnBase
	order []onBaseKey           // cache keys, oldest first
	jobs  map[string]*onBaseJob // by of
}

func newOnBaseJobs() *onBaseJobs {
	return &onBaseJobs{
		check: defaultOnBaseCheck,
		bound: onBaseJobBound,
		cache: map[onBaseKey]clone.OnBase{},
		jobs:  map[string]*onBaseJob{},
	}
}

func defaultOnBaseCheck(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
	return (&onBaseGit{}).check(ctx, of, base, tip)
}

// onBaseGit picks the git an on-base check runs: the one get returns when it is
// a clone.StreamGit (the hooks' git, the one the rest of the page uses), else
// the host's own, looked up once and kept, not per check.
type onBaseGit struct {
	get      func() clone.Git
	once     sync.Once
	fallback clone.StreamGit
	err      error
}

func (o *onBaseGit) git() (clone.StreamGit, error) {
	if o.get != nil {
		if sg, ok := o.get().(clone.StreamGit); ok {
			return sg, nil
		}
	}
	o.once.Do(func() {
		g, err := clone.NewExecGit()
		o.fallback, o.err = g, err
	})
	return o.fallback, o.err
}

func (o *onBaseGit) check(ctx context.Context, of, base, tip string) (clone.OnBase, error) {
	g, err := o.git()
	if err != nil {
		return clone.OnBaseWaiting, err
	}
	return clone.BranchOnBase(ctx, g, of, base, tip, clone.OnBaseLimits{})
}

// useGit makes the checks run on the git get returns (read at each check, so a
// git set after construction counts); see onBaseGit.
func (j *onBaseJobs) useGit(get func() clone.Git) {
	j.check = (&onBaseGit{get: get}).check
}

// store caches one decided verdict; a full cache drops its oldest answer
// first. j.mu is held.
func (j *onBaseJobs) store(k onBaseKey, v clone.OnBase) {
	if _, ok := j.cache[k]; !ok {
		if len(j.cache) >= onBaseCacheMax {
			delete(j.cache, j.order[0])
			j.order = j.order[1:]
		}
		j.order = append(j.order, k)
	}
	j.cache[k] = v
}

// Verdicts returns the decided verdict of each tip (branch name to tip sha) and
// how many are not decided yet. Undecided keys are checked by one background
// job per repo (onBaseWorkers at a time, bounded by onBaseJobBound, not tied to
// ctx); Verdicts waits for that job up to wait or until ctx ends, then reports
// what the cache holds. A check that failed is not cached, so a later call tries
// it again; OnBaseTooLarge is a decision and is kept, as is the verdict of a
// check that ran the whole job bound by itself.
func (j *onBaseJobs) Verdicts(ctx context.Context, of, baseSha string, tips map[string]string, wait time.Duration) (map[string]clone.OnBase, int) {
	j.mu.Lock()
	var missing []onBaseKey
	for _, tip := range tips {
		k := onBaseKey{of, baseSha, tip}
		if _, ok := j.cache[k]; !ok {
			missing = append(missing, k)
		}
	}
	var job *onBaseJob
	if len(missing) > 0 {
		job = j.enqueue(of, missing)
	}
	j.mu.Unlock()

	if job != nil && wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-job.done:
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}

	done := make(map[string]clone.OnBase, len(tips))
	pending := 0
	j.mu.Lock()
	defer j.mu.Unlock()
	for name, tip := range tips {
		if v, ok := j.cache[onBaseKey{of, baseSha, tip}]; ok {
			done[name] = v
		} else {
			pending++
		}
	}
	return done, pending
}

// Cached returns the verdicts already decided among tips (branch name to tip
// sha), starting no check.
func (j *onBaseJobs) Cached(of, baseSha string, tips map[string]string) map[string]clone.OnBase {
	done := make(map[string]clone.OnBase, len(tips))
	j.mu.Lock()
	defer j.mu.Unlock()
	for name, tip := range tips {
		if v, ok := j.cache[onBaseKey{of, baseSha, tip}]; ok {
			done[name] = v
		}
	}
	return done
}

// enqueue adds keys the repo's job has not queued yet, starting the job when
// none runs, and returns the job. j.mu is held.
func (j *onBaseJobs) enqueue(of string, keys []onBaseKey) *onBaseJob {
	job := j.jobs[of]
	if job == nil {
		ctx, cancel := context.WithTimeout(context.Background(), j.bound)
		job = &onBaseJob{queued: map[onBaseKey]bool{}, done: make(chan struct{}), ctx: ctx, cancel: cancel}
		j.jobs[of] = job
	}
	for _, k := range keys {
		if !job.queued[k] {
			job.queued[k] = true
			job.queue = append(job.queue, k)
		}
	}
	for want := min(onBaseWorkers, len(job.queue)+job.busy); job.workers < want; {
		job.workers++
		go j.work(of, job)
	}
	return job
}

// work drains the job's queue; the last worker out ends the job.
func (j *onBaseJobs) work(of string, job *onBaseJob) {
	for {
		j.mu.Lock()
		if job.ctx.Err() != nil {
			job.queue = nil // out of time: what is left stays undecided
		}
		if len(job.queue) == 0 {
			job.workers--
			if job.workers == 0 {
				delete(j.jobs, of)
				job.cancel()
				close(job.done)
			}
			j.mu.Unlock()
			return
		}
		k := job.queue[0]
		job.queue = job.queue[1:]
		job.busy++
		j.mu.Unlock()

		start := time.Now()
		v, err := j.check(job.ctx, k.of, k.base, k.tip)
		ran := time.Since(start)

		j.mu.Lock()
		job.busy--
		delete(job.queued, k)
		switch {
		case err == nil:
			j.store(k, v)
		case errors.Is(job.ctx.Err(), context.DeadlineExceeded) && ran >= j.bound-j.bound/4:
			// This check alone used the whole bound (it started within the
			// first quarter of it): the branch is too large, a decision.
			// A check that started late and was cut stays undecided.
			j.store(k, clone.OnBaseTooLarge)
		}
		j.mu.Unlock()
	}
}

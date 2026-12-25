// Package schedule decides when each app instance runs: the cron slots of its
// app in the host's time zone (D7), slots missed while CuliBox was down
// (caught up once or skipped, per manifest), a slot that comes while the
// previous run still runs (skipped_overlap), a paused instance or one whose
// approval ended (a skipped row per slot, spec §5.2), at most two runs at once
// across all instances, and the Run now limit (spec §8 row 6). The runs
// themselves are runner.Run.
//
// Every slot ends in exactly one of: a run claimed by the runner, a skipped
// row, or a quiet slot (the instance was turned off or its gate was closed for
// something other than an approval that ended; store.NoteQuietSlot). After a restart the scheduler starts from the latest
// of those (store.LastSlot), so only slots CuliBox really was not there for
// count as missed.
//
// Before a slot runs or a Run now starts, the scheduler asks the gate (E5:
// trial and approval). A closed gate runs nothing, and records a row for the
// slot only when the approval ended; a Run now is refused with the gate's words. Run trial is the other
// way round: allowed only while the gate is closed, and it shares Run now's
// daily allowance (a trial is a manual run, and the limit bounds cost).
package schedule

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
)

// Triggers of the runs the scheduler asks for (runs.trigger).
const (
	TriggerSchedule = "schedule"
	TriggerNow      = "now"
	TriggerCatchUp  = "catch_up"
	// TriggerTrial is a supervised trial run (plan §8 A2): the runner gives it
	// no backfill and does not use the backfill up.
	TriggerTrial = store.TriggerTrial
)

const (
	// DefaultMaxRuns is how many runs may run at once across every instance.
	DefaultMaxRuns = 2
	// DefaultRunNowPerDay is the Run now allowance of one instance per host
	// day (spec §8 row 6).
	DefaultRunNowPerDay = 3
	// LateAfter: a slot first seen this long after its time was missed (CuliBox
	// was down or the computer asleep), not run on time. The ticker looks at
	// least once a minute, so an on-time slot is seen well inside it.
	LateAfter = 10 * time.Minute
	// maxRows is how many skipped rows one look at an instance writes one by
	// one; older slots of the same kind share one summary row.
	maxRows = 10
	// pollMax bounds the ticker's wait, so a changed instance, a wall-clock jump
	// or a wake from sleep is seen within a minute. pollMin keeps it from
	// spinning.
	pollMax = time.Minute
	pollMin = time.Second

	auditKind = "app"
	// systemActor is the actor of a row CuliBox writes itself.
	systemActor = "culibox"
)

// One look at an instance walks every slot of the last lookBack one by one
// (at most 8784 at the once-an-hour minimum the manifest allows), so the
// newest slot is always found and caught up once. Slots older than that are
// only counted for the summary row, and at most maxSlotsPerLook of them; past
// that the summary says "more". Variables so a test can shrink them.
var (
	lookBack        = 366 * 24 * time.Hour
	maxSlotsPerLook = 1_000_000
)

// Store is what the scheduler needs of the apps store. *store.Store is the
// real one.
type Store interface {
	ListInstances() ([]store.Instance, error)
	GetInstance(id string) (store.Instance, error)
	InsertRun(store.Run) error
	LastSlot(instanceID string) (time.Time, error)
	LatestRequest(instanceID string) (permission.Request, error)
	NoteQuietSlot(instanceID string, slot time.Time) error
	RunsToday(instanceID, trigger string, loc *time.Location) (int, error)
}

// Runner runs one run to its end. *runner.Runner is the real one.
type Runner interface {
	Run(ctx context.Context, req runner.Request) (store.Run, error)
}

// Clock is the time source and its timers; nil in Config is the real clock.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

// Timer is a one-shot timer of a Clock.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
}

// Gate says whether an instance may run (E5: trial and approval), from the
// instance and what Config.Live read of its project (apps.ApprovalDecision).
// ok false: its slots run nothing and record no row unless the approval ended
// (lv.Ended), Run now is refused with reason, and Run trial is allowed (unless lv.Hold); ok true: Run trial is
// refused. It is called with the scheduler's lock held: it must not read
// files, block or call back into the Scheduler.
type Gate func(in store.Instance, lv apps.Live) (ok bool, reason string)

// Config wires a Scheduler.
type Config struct {
	Store  Store
	Runner Runner
	// App returns the catalog's app of this name (the same function the runner
	// gets).
	App func(name string) (*catalog.App, bool)
	// Resume ends a budget_ceiling pause when a new month has room
	// (apps.Service.ResumeIfNewMonth); it is asked before a pause is read, in a
	// slot's look and in Run now, and returns the instance as it is after. nil:
	// the pause only ends by a raise. An error leaves the instance as it was.
	Resume func(store.Instance, time.Time) (store.Instance, error)
	// Audit writes the app_run_now rows. nil: every Run now is refused (a
	// started one must be recorded first).
	Audit apps.Recorder
	// Live reads what the gate needs from the live project
	// (apps.LiveApproval). It reads the host's AWS files for an sso_direct
	// account, so it is never called with the scheduler's lock held: its
	// answer is read first and Gate decides under the lock. nil: nothing is
	// known (apps.Live{}).
	Live func(store.Instance) apps.Live
	// Gate is asked before a slot runs and before a Run now. nil: always open.
	Gate Gate
	// Tick is called before each look at the instances, so once at the start and
	// then at least once a minute (apps.Service.Tick: approvals whose end came).
	// BeforeTrial is called before a Run trial is judged, and may pause the
	// instance (apps.Service.BeforeTrial: the project changed since the confirm).
	// Neither is called with the scheduler's lock held. nil: nothing is done.
	Tick        func(now time.Time) error
	BeforeTrial func(store.Instance) error
	// OwnRole says why the role made for the app that its record p names cannot be
	// used now, "" when it can or there is none (apps.Service.OwnRoleTrouble). It is
	// asked before a Run now or a Run trial, not with the scheduler's lock held: it
	// reads the setup. nil: not asked, and the run says it.
	OwnRole func(app string, p permission.Power) string
	// Clock nil = the real clock. Location nil = time.Local, the host's zone
	// (D7). The store must count "today" on the same clock (store.SetClock).
	Clock    Clock
	Location *time.Location
	// MaxRuns 0 = DefaultMaxRuns; RunNowPerDay 0 = DefaultRunNowPerDay.
	MaxRuns      int
	RunNowPerDay int

	// The sign-in check ahead of a slot (E4). SignInConns returns the AWS
	// connections an instance's next run will use, as the project has them now;
	// nil: no check. SignInLead is how far ahead of its slot an instance is
	// looked at (0 = DefaultSignInLead, negative = never). SignInRead reads one
	// connection's sign-in (nil = broker.SignInOf, or SignInOfDirect for an
	// sso_direct one); SignInRenew refreshes an expired but renewable one
	// (nil: nothing is renewed ahead; the SDK still renews at the run). None of
	// them is called with the scheduler's lock held.
	SignInLead  time.Duration
	SignInConns func(store.Instance) ([]config.AWSConnection, error)
	SignInRead  func(ctx context.Context, c config.AWSConnection, now time.Time) broker.SignIn
	SignInRenew func(ctx context.Context, c config.AWSConnection) error
}

// Refused is a Run now that was not started; Reason is the person's words.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return r.Reason }

// job is one run asked for: queued until a place is free, then running.
type job struct {
	instanceID string
	trigger    string
	slot       time.Time
	running    bool
}

// Scheduler runs the slots of every instance. It is safe for concurrent use.
type Scheduler struct {
	cfg    Config
	loc    *time.Location
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	last    map[string]time.Time // by instance, the latest slot answered in this process
	pending map[string]*job      // by instance, its queued or running run
	queue   []*job               // waiting for a free place, oldest first
	active  int                  // runs started and not returned
	signIns map[string]signInRec // by instance, what the sign-in pre-check did for its next slot
	// notStarted is, by instance, the last run that was taken and then could not start;
	// asking for another one clears it.
	notStarted map[string]NotStart
	// renewFailed is, by source profile, the end of the token a press could not renew (SignInNow).
	renewFailed map[string]time.Time
	started     bool // Start was called
	stopped     bool

	loopWG sync.WaitGroup
	runWG  sync.WaitGroup
}

// New returns a Scheduler. Nothing runs until Start; RunNow works from New
// until Stop.
func New(cfg Config) *Scheduler {
	if cfg.Clock == nil {
		cfg.Clock = realClock{}
	}
	if cfg.Live == nil {
		cfg.Live = func(store.Instance) apps.Live { return apps.Live{} }
	}
	if cfg.Gate == nil {
		cfg.Gate = func(store.Instance, apps.Live) (bool, string) { return true, "" }
	}
	if cfg.MaxRuns <= 0 {
		cfg.MaxRuns = DefaultMaxRuns
	}
	if cfg.RunNowPerDay <= 0 {
		cfg.RunNowPerDay = DefaultRunNowPerDay
	}
	loc := cfg.Location
	if loc == nil {
		loc = time.Local
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{cfg: cfg, loc: loc, ctx: ctx, cancel: cancel,
		last: map[string]time.Time{}, pending: map[string]*job{}, signIns: map[string]signInRec{},
		renewFailed: map[string]time.Time{}, notStarted: map[string]NotStart{}}
}

// ---- slots ----

// CronLine is the cron line an instance runs on: the manifest's, with the
// instance's time of day ("HH:MM", R16) in place of the minute and hour when
// both are single numbers in the manifest. Anything else keeps the manifest's.
func CronLine(def, hhmm string) string {
	f := strings.Fields(def)
	if len(f) != 5 || !oneNumber(f[0]) || !oneNumber(f[1]) {
		return def
	}
	var h, m int
	if len(hhmm) != 5 || hhmm[2] != ':' || !oneNumber(hhmm[:2]) || !oneNumber(hhmm[3:]) {
		return def
	}
	fmt.Sscanf(hhmm, "%d:%d", &h, &m)
	if h > 23 || m > 59 {
		return def
	}
	f[0], f[1] = fmt.Sprint(m), fmt.Sprint(h)
	return strings.Join(f, " ")
}

func oneNumber(s string) bool {
	if s == "" || len(s) > 2 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func parse(sch manifest.Schedule, hhmm string) (cron.Schedule, error) {
	return cron.ParseStandard(CronLine(sch.Default, hhmm))
}

// NextSlot is the first slot of the schedule (with the instance's time of day
// hhmm, "" for the manifest's) strictly after t, read on loc's wall clock (nil
// = time.Local). E4 and the card use it for "next run".
func NextSlot(sch manifest.Schedule, hhmm string, after time.Time, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.Local
	}
	c, err := parse(sch, hhmm)
	if err != nil {
		return time.Time{}, err
	}
	return nextAfter(c, after, loc), nil
}

// wallKey is t's wall clock in loc to the minute.
func wallKey(t time.Time, loc *time.Location) string { return t.In(loc).Format("2006-01-02 15:04") }

// nextAfter is c.Next(t) on loc's wall clock, skipping a slot whose wall
// clock (to the minute) is t's: when the clock falls back, robfig gives 01:30
// EDT and then 01:30 EST, and that is one slot, not two.
func nextAfter(c cron.Schedule, t time.Time, loc *time.Location) time.Time {
	prev := wallKey(t, loc)
	n := c.Next(t.In(loc))
	for !n.IsZero() && wallKey(n, loc) == prev {
		n = c.Next(n)
	}
	return n
}

// due is the slots in (base, now]: how many were counted, the first, and the
// newest few. more: older slots went past maxSlotsPerLook and were not all
// counted. seenTo is how far the slots are answered (the newest slot, or the
// start of the look-back window when it is later).
type due struct {
	n      int
	first  time.Time
	newest []time.Time // the last maxRows+2 at most, oldest first
	more   bool
	seenTo time.Time
}

func (d *due) add(t time.Time) {
	if d.n == 0 {
		d.first = t
	}
	d.n++
	d.newest = append(d.newest, t)
	if len(d.newest) > maxRows+2 {
		d.newest = d.newest[1:]
	}
}

func dueSlots(c cron.Schedule, base, now time.Time, loc *time.Location) due {
	var d due
	t := base
	if cut := now.Add(-lookBack); cut.After(base) {
		for {
			n := nextAfter(c, t, loc)
			if n.IsZero() || n.After(cut) {
				break
			}
			if d.n >= maxSlotsPerLook {
				d.more, t = true, cut
				break
			}
			d.add(n)
			t = n
		}
	}
	for {
		n := nextAfter(c, t, loc)
		if n.IsZero() || n.After(now) {
			break
		}
		d.add(n)
		t = n
	}
	if d.n > 0 {
		d.seenTo = d.newest[len(d.newest)-1]
	}
	if d.more && t.After(d.seenTo) {
		d.seenTo = t // no slot in the window: never walk the uncounted ones again
	}
	return d
}

// tick looks at every instance once and returns the earliest next slot (zero
// when there is none).
func (s *Scheduler) tick() time.Time {
	lives := s.lives()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return time.Time{}
	}
	list, err := s.cfg.Store.ListInstances()
	if err != nil {
		log.Printf("apps: schedule: listing instances: %v", err)
		return time.Time{}
	}
	now := s.cfg.Clock.Now()
	var next time.Time
	seen := map[string]bool{}
	for _, in := range list {
		seen[in.ID] = true
		if n := s.look(in, now, lives[in.ID]); !n.IsZero() && (next.IsZero() || n.Before(next)) {
			next = n
		}
	}
	for id := range s.last {
		if !seen[id] {
			delete(s.last, id) // deleted instance
			delete(s.notStarted, id)
		}
	}
	return next
}

// lives reads Config.Live of every instance that is on, without s.mu (it
// reads the host's AWS files). An instance added since is looked at with
// nothing known (apps.Live{}); the claim and the runner still check it.
func (s *Scheduler) lives() map[string]apps.Live {
	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	if stopped {
		return nil
	}
	list, err := s.cfg.Store.ListInstances()
	if err != nil {
		return nil // tick logs it under the lock
	}
	out := map[string]apps.Live{}
	for _, in := range list {
		if in.Enabled {
			out[in.ID] = s.cfg.Live(in)
		}
	}
	return out
}

// look answers the slots of one instance that are due by now; lv is what
// Config.Live read of it before s.mu was taken; s.mu held.
func (s *Scheduler) look(in store.Instance, now time.Time, lv apps.Live) (next time.Time) {
	app, ok := s.cfg.App(in.App)
	if !ok || app.Manifest == nil {
		return time.Time{} // not in the catalog (the card says so); its slots wait
	}
	c, err := parse(app.Manifest.Schedule, in.ScheduleHHMM)
	if err != nil {
		log.Printf("apps: schedule of %s/%s: %v", in.Project, in.App, err)
		return time.Time{}
	}
	base, known := s.last[in.ID]
	if !known {
		last, err := s.cfg.Store.LastSlot(in.ID)
		if err != nil {
			log.Printf("apps: schedule of %s/%s: %v", in.Project, in.App, err)
			return time.Time{}
		}
		base = in.CreatedAt
		if last.After(base) {
			base = last
		}
	}
	next = nextAfter(c, now, s.loc)
	d := dueSlots(c, base, now, s.loc)
	if d.n == 0 {
		s.last[in.ID] = base
		return next
	}
	newest := d.newest[len(d.newest)-1]
	s.last[in.ID] = d.seenTo
	if !in.Enabled {
		s.quiet(in, newest)
		return next
	}
	in = s.resumed(in, now)
	// A pause is recorded even before approval (spec §5.2 "never silent"), and so
	// is an approval that ended; any other instance the gate keeps closed stays
	// quiet. Run now checks in the same order.
	if in.Paused != "" {
		class, reason := pausedRow(in)
		s.skipped(in, d, class, reason)
		return next
	}
	if ok, _ := s.cfg.Gate(in, lv); !ok {
		if end, ended := lv.Ended(); ended {
			s.ended(in, c, base, now, end)
		} else {
			s.quiet(in, newest)
		}
		return next
	}
	s.live(in, app.Manifest.Schedule.Missed, d, now)
	return next
}

// resumed gives the instance a new month's chance to end its budget_ceiling
// pause before anything reads the pause; s.mu held.
func (s *Scheduler) resumed(in store.Instance, now time.Time) store.Instance {
	if s.cfg.Resume == nil || in.Paused != apps.PausedBudgetCeiling {
		return in
	}
	got, err := s.cfg.Resume(in, now)
	if err != nil {
		log.Printf("apps: %s/%s: ending the monthly pause: %v", in.Project, in.App, err)
		return in
	}
	return got
}

func (s *Scheduler) quiet(in store.Instance, slot time.Time) {
	if err := s.cfg.Store.NoteQuietSlot(in.ID, slot); err != nil {
		log.Printf("apps: schedule of %s/%s: noting a quiet slot: %v", in.Project, in.App, err)
	}
}

// ended records the slots in (base, now] of an instance whose approval ended at
// end (zero: not known): one CuliBox was not there for before the end was
// missed, every other one is the end's; s.mu held.
func (s *Scheduler) ended(in store.Instance, c cron.Schedule, base, now, end time.Time) {
	if !end.IsZero() {
		missedTo := end.Add(-time.Nanosecond)
		if late := now.Add(-LateAfter); late.Before(missedTo) {
			missedTo = late
		}
		// On from the last of these slots, not from missedTo: nextAfter needs the slot
		// before to know a wall-clock time that comes twice.
		if d := dueSlots(c, base, missedTo, s.loc); d.n > 0 {
			s.skipped(in, d, store.ClassSkippedMissed, reasonMissed)
			base = d.seenTo
		}
	}
	s.skipped(in, dueSlots(c, base, now, s.loc), store.ClassSkippedEnded, apps.EndedRow(end))
}

func pausedRow(in store.Instance) (class, reason string) {
	why := in.PauseReason
	if in.Paused == apps.PausedNeedReconfirm {
		if why == "" {
			why = "waiting for you to confirm what the new version asks for"
		}
		return store.ClassSkippedReconf, "paused: " + why
	}
	if why == "" {
		why = in.Paused
	}
	return store.ClassSkippedPaused, "paused: " + why
}

const (
	reasonMissed  = "missed: CuliBox was not running or the computer was asleep at this time"
	reasonQueued  = "missed: two app runs were already running until the next slot came"
	reasonStopped = "missed: CuliBox stopped before a run place was free"
	// reasonStoppedStarting: CuliBox stopped while the run was being readied,
	// before its claim (the runner returned the cancelled context's error).
	reasonStoppedStarting = "missed: CuliBox stopped before the run started"
	reasonOverlap         = "the previous run of this app was still running"
	// reasonVMOff: the person stopped the box VM by hand, and a scheduled run
	// does not start it (F5; runner.ErrVMOff). Run now still does.
	reasonVMOff = "box VM is off: it was stopped by hand, and scheduled runs do not start it (Run now does)"
)

// live answers the due slots of an instance that may run; s.mu held.
func (s *Scheduler) live(in store.Instance, missedPolicy string, d due, now time.Time) {
	newest := d.newest[len(d.newest)-1]
	onTime := now.Sub(newest) < LateAfter
	missed := d
	var want *job
	switch {
	case onTime:
		missed = dropNewest(d)
		want = &job{instanceID: in.ID, trigger: TriggerSchedule, slot: newest}
	case missedPolicy == "catch_up_once":
		want = &job{instanceID: in.ID, trigger: TriggerCatchUp, slot: newest}
	}
	// A run still waiting for a place when its next slot comes was missed.
	if p := s.pending[in.ID]; p != nil && !p.running && !manual(p.trigger) {
		s.unqueue(p)
		if p.trigger == TriggerSchedule { // a catch_up's slot already has its row
			s.skipped(in, one(p.slot), store.ClassSkippedMissed, reasonQueued)
		}
	}
	s.skipped(in, missed, store.ClassSkippedMissed, reasonMissed)
	if want == nil {
		return
	}
	if s.pending[in.ID] != nil {
		// One run at a time per instance (spec §8 layer 6). A catch_up's slot is
		// already recorded missed.
		if want.trigger == TriggerSchedule {
			s.skipped(in, one(want.slot), store.ClassSkippedOverlap, reasonOverlap)
		}
		return
	}
	s.enqueue(want)
}

func dropNewest(d due) due {
	out := due{n: d.n - 1, first: d.first, newest: d.newest[:len(d.newest)-1], more: d.more, seenTo: d.seenTo}
	if out.n == 0 {
		out.first = time.Time{}
	}
	return out
}

func one(t time.Time) due { return due{n: 1, first: t, newest: []time.Time{t}} }

// skipped writes one skipped row per slot of d, the newest maxRows one by one
// and one summary row for the older ones; s.mu held.
func (s *Scheduler) skipped(in store.Instance, d due, class, reason string) {
	if d.n == 0 {
		return
	}
	now := s.cfg.Clock.Now()
	rows := d.newest
	if len(rows) > maxRows {
		rows = rows[len(rows)-maxRows:]
	}
	switch older := d.n - len(rows); {
	case d.more:
		// Too many old slots to count: the summary has no slot of its own.
		why := fmt.Sprintf("%s (and more earlier slots of the same kind since %s, not listed one by one)",
			reason, d.first.In(s.loc).Format("2006-01-02 15:04"))
		s.insertSkipped(in, TriggerSchedule, time.Time{}, class, why, now)
	case older > 0:
		last := d.newest[len(d.newest)-len(rows)-1]
		why := fmt.Sprintf("%s (and %d earlier slots of the same kind, %s to %s, not listed one by one)",
			reason, older, d.first.In(s.loc).Format("2006-01-02 15:04"), last.In(s.loc).Format("2006-01-02 15:04"))
		s.insertSkipped(in, TriggerSchedule, last, class, why, now)
	}
	for _, slot := range rows {
		s.insertSkipped(in, TriggerSchedule, slot, class, reason, now)
	}
}

func (s *Scheduler) insertSkipped(in store.Instance, trigger string, slot time.Time, class, reason string, now time.Time) {
	err := s.cfg.Store.InsertRun(store.Run{ID: newID(), InstanceID: in.ID, Trigger: trigger, Slot: slot,
		State: store.StateSkipped, Class: class, Reason: reason, AppVersion: in.Version, CreatedAt: now})
	if err != nil {
		log.Printf("apps: schedule of %s/%s: recording a skipped slot: %v", in.Project, in.App, err)
	}
}

// ---- runs ----

// enqueue adds j and starts what fits; s.mu held.
func (s *Scheduler) enqueue(j *job) {
	delete(s.notStarted, j.instanceID)
	s.pending[j.instanceID] = j
	s.queue = append(s.queue, j)
	s.dispatch()
}

func (s *Scheduler) unqueue(j *job) {
	for i, q := range s.queue {
		if q == j {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			break
		}
	}
	if s.pending[j.instanceID] == j {
		delete(s.pending, j.instanceID)
	}
}

// dispatch starts queued runs while a place is free; s.mu held.
func (s *Scheduler) dispatch() {
	for !s.stopped && s.active < s.cfg.MaxRuns && len(s.queue) > 0 {
		j := s.queue[0]
		s.queue = s.queue[1:]
		j.running = true
		s.active++
		s.runWG.Add(1)
		go s.run(j)
	}
}

func (s *Scheduler) run(j *job) {
	defer s.runWG.Done()
	row, err := s.cfg.Runner.Run(s.ctx, runner.Request{InstanceID: j.instanceID, Trigger: j.trigger, Slot: j.slot})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active--
	if s.pending[j.instanceID] == j {
		delete(s.pending, j.instanceID)
	}
	switch {
	case err == nil:
	case row.ID != "":
		// After the claim: the run has its row (ended by the runner as far as the
		// store let it), so the slot needs no other.
		log.Printf("apps: %s run %s of %s: %v", j.trigger, row.ID, j.instanceID, err)
	default:
		s.refusedByRunner(j, err)
	}
	s.dispatch()
}

// refusedByRunner answers a run the runner refused before its claim (no row
// was written); s.mu held.
func (s *Scheduler) refusedByRunner(j *job, err error) {
	in, gerr := s.cfg.Store.GetInstance(j.instanceID)
	if gerr != nil {
		log.Printf("apps: run of %s refused (%v); the instance: %v", j.instanceID, err, gerr)
		return
	}
	log.Printf("apps: %s run of %s/%s not started: %v", j.trigger, in.Project, in.App, err)
	// Halt cancelled the run while it was being readied: CuliBox stopped.
	stopping := s.stopped && errors.Is(err, context.Canceled)
	if manual(j.trigger) {
		why := notStartedWords(in, err)
		if stopping {
			why = "CuliBox stopped before the run started"
		}
		s.noteNotStarted(j, in, err)
		s.lostManual(in, j.trigger, why)
		return
	}
	if errors.Is(err, runner.ErrVMOff) {
		// A catch_up's slot has its missed row already; this row says why its
		// catch-up did not run either, so it carries the catch_up trigger.
		s.insertSkipped(in, j.trigger, j.slot, store.ClassSkippedVMOff, reasonVMOff, s.cfg.Clock.Now())
		return
	}
	if j.trigger != TriggerSchedule {
		s.noteNotStarted(j, in, err)
		return // a catch_up's slot already has its row
	}
	switch {
	case stopping:
		s.skipped(in, one(j.slot), store.ClassSkippedMissed, reasonStoppedStarting)
	case errors.Is(err, store.ErrBusy):
		s.skipped(in, one(j.slot), store.ClassSkippedOverlap, reasonOverlap)
	case errors.Is(err, store.ErrNotRunnable) && in.Paused != "":
		class, reason := pausedRow(in)
		s.skipped(in, one(j.slot), class, reason)
	case errors.Is(err, store.ErrNotRunnable):
		s.quiet(in, j.slot) // turned off since
	case errors.Is(err, permission.ErrEnded):
		lv := apps.Live{Now: s.cfg.Clock.Now()}
		if r, err := s.cfg.Store.LatestRequest(in.ID); err == nil {
			lv.Request = &r
		}
		end, _ := lv.Ended()
		s.skipped(in, one(j.slot), store.ClassSkippedEnded, apps.EndedRow(end))
	case notApproved(err):
		s.quiet(in, j.slot) // back in trial since: the closed gate's quiet slot (E5)
	default:
		// ErrNoApp, ErrVersion, the store failing: the slot ends with no run.
		s.noteNotStarted(j, in, err)
		s.skipped(in, one(j.slot), store.ClassSkippedMissed, "missed: the run could not start: "+notStartedWords(in, err))
	}
}

// NotStart is a run that was taken and then could not start. Text says why, for the
// app's card: a known reason, or reasonUnknown. The server log has the error.
type NotStart struct {
	At      time.Time
	Slot    time.Time // of a scheduled run or its catch-up, else zero
	Trigger string
	Text    string
}

// reasonUnknown stands for an error that is not in a person's words, and may name a path.
const reasonUnknown = "CuliBox hit an error before the run began. Its server log says which one"

// noteNotStarted keeps why j could not start, for the card. Not a reason that the card
// says by itself while it lasts: it would come back once the app is on again. s.mu held.
func (s *Scheduler) noteNotStarted(j *job, in store.Instance, err error) {
	if s.stopped && errors.Is(err, context.Canceled) || errors.Is(err, store.ErrBusy) || errors.Is(err, store.ErrNotRunnable) || notApproved(err) {
		return
	}
	why := knownWords(in, err)
	if why == "" {
		why = reasonUnknown
	}
	s.notStarted[j.instanceID] = NotStart{At: s.cfg.Clock.Now(), Slot: j.slot, Trigger: j.trigger, Text: why}
}

// NotStarted is the last run of the instance that could not start, when none was asked
// for since. It is known only as long as CuliBox runs: no row of the store says it.
func (s *Scheduler) NotStarted(instanceID string) (NotStart, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.notStarted[instanceID]
	return n, ok
}

// ---- Run now ----

// manual says whether a run was asked for by a person (Run now, Run trial):
// it has an audit row and counts toward the daily allowance.
func manual(trigger string) bool { return trigger == TriggerNow || trigger == TriggerTrial }

// manualAction is the audit action of a person's run: app_run_trial for a
// trial, app_run_now for a Run now.
func manualAction(trigger string) string {
	if trigger == TriggerTrial {
		return apps.ActionRunTrial
	}
	return apps.ActionRunNow
}

func manualWords(trigger string) string {
	if trigger == TriggerTrial {
		return "Run trial"
	}
	return "Run now"
}

// internalPrefixes are the package prefixes of the store's and the runner's
// errors, which are not the person's words.
var internalPrefixes = strings.NewReplacer("apps store: ", "", "runner: ", "")

// notApproved says whether the claim was refused because no approval lets the
// run start now.
func notApproved(err error) bool {
	for _, e := range []error{store.ErrNotApproved, store.ErrNoRequest, permission.ErrTrialOnly, permission.ErrNotApproved,
		permission.ErrEnded, permission.ErrNotYet} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// notStartedWords is why the runner refused an accepted Run now or Run trial
// before its claim, in the words an up-front refusal (manualRun's refuse)
// uses for the same reason; in is the instance as read after the refusal.
// Another error keeps its text without the internal prefixes (slice E review
// m7); the log has the error as it was. For rows only: the card says less
// (noteNotStarted).
func notStartedWords(in store.Instance, err error) string {
	if why := knownWords(in, err); why != "" {
		return why
	}
	return internalPrefixes.Replace(err.Error())
}

// knownWords is why a run could not start, in a person's words, "" for an error that
// has none.
func knownWords(in store.Instance, err error) string {
	var unready *runner.Unready
	switch {
	case errors.As(err, &unready):
		return unready.Words
	case errors.Is(err, store.ErrNotRunnable) && !in.Enabled:
		return "this app is turned off in this project"
	case errors.Is(err, store.ErrNotRunnable) && in.Paused != "":
		_, why := pausedRow(in)
		return "this app is " + why
	case errors.Is(err, store.ErrNotRunnable):
		return "this app was turned off or paused before the run started"
	case notApproved(err):
		var why *apps.Refusal
		errors.As(apps.Refused(err, time.Time{}), &why)
		return why.Words
	case errors.Is(err, store.ErrAlreadyApproved):
		return reasonApproved
	case errors.Is(err, store.ErrBusy):
		return "this app is already running"
	case errors.Is(err, runner.ErrNoApp):
		return "the app is no longer in the catalog"
	case errors.Is(err, runner.ErrVersion):
		return "the app's version is not the one confirmed for this project"
	case errors.Is(err, runner.ErrVMOff):
		return reasonVMOff
	}
	return ""
}

// lostManual writes the second row of an accepted Run now or Run trial that
// never started, so the started row is not left alone; s.mu held.
func (s *Scheduler) lostManual(in store.Instance, trigger, reason string) {
	if err := s.audit(in, manualAction(trigger), systemActor, "not started: "+reason); err != nil {
		log.Printf("apps: %s of %s/%s not started (%s); the audit row could not be written: %v", manualWords(trigger), in.Project, in.App, reason, err)
	}
}

// reasonApproved refuses a Run trial of an instance approved for what it may
// do now.
const reasonApproved = "this app's trial is already approved: use Run now, or let the schedule run it"

// RunNow starts one run of the instance now, or queues it for a free place.
// It is refused up front, with an audited app_run_now row, when the
// instance is turned off, paused, closed by the gate (in trial: "Waiting for
// your trial and approval"), already running, or has used its allowance for
// the host's day (Run now and Run trial share it), and with *SignInNeeded when an
// AWS connection it uses is signed out (SignInNow). Neither that nor an own role that
// cannot be used (Config.OwnRole) counts as one of the day's runs. A started Run now is
// audited first; when that row cannot be written nothing starts.
// store.ErrNotFound for an unknown instance.
func (s *Scheduler) RunNow(instanceID, actor string) error {
	return s.manualRun(instanceID, actor, TriggerNow)
}

// RunTrial starts the supervised trial run of an instance (plan §8 A2): a
// real run with trigger trial, which the runner gives no backfill. It is
// allowed only while the instance is in trial (the gate is closed: never
// approved, or approved for another live needs hash) and not held (an
// sso_direct account that cannot be read refuses it, as it refuses Run now,
// with those words), and goes through the same checks as Run now otherwise: turned off, paused (with the pause's
// words), already running or waiting, and the daily allowance it shares with
// Run now. Audited like Run now, as app_run_trial. store.ErrNotFound for an
// unknown instance.
func (s *Scheduler) RunTrial(instanceID, actor string) error {
	return s.manualRun(instanceID, actor, TriggerTrial)
}

func (s *Scheduler) manualRun(instanceID, actor, trigger string) error {
	// Live reads the host's AWS files, and a renew asks AWS: outside the lock.
	in, err := s.cfg.Store.GetInstance(instanceID)
	if err != nil {
		return err
	}
	if trigger == TriggerTrial && s.cfg.BeforeTrial != nil {
		if err := s.cfg.BeforeTrial(in); err != nil {
			log.Printf("apps: %s/%s: comparing the project with the confirm before a trial: %v", in.Project, in.App, err)
		}
	}
	lv, noRole := s.liveManual(in)
	s.mu.Lock()
	in, _, err = s.mayRunManual(instanceID, actor, trigger, lv, noRole)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	// Only now, so that AWS is asked nothing, and nobody signs in, for a run that
	// is refused all the same. A renew can take a while: judge again after it.
	need, signedOut := s.SignInNow(s.ctx, in.ID)
	lv, noRole = s.liveManual(in)
	s.mu.Lock()
	defer s.mu.Unlock()
	in, n, err := s.mayRunManual(instanceID, actor, trigger, lv, noRole)
	if err != nil {
		return err
	}
	if signedOut {
		_ = s.refuseManual(in, trigger, actor, need.Text)
		return &SignInNeeded{need}
	}
	if err := s.audit(in, manualAction(trigger), actor, fmt.Sprintf("started · %d of %d today", n+1, s.cfg.RunNowPerDay)); err != nil {
		return fmt.Errorf("apps: the audit row could not be written, so the run was not started: %w", err)
	}
	s.enqueue(&job{instanceID: in.ID, trigger: trigger})
	return nil
}

// liveManual is what a Run now or Run trial is judged by, read without s.mu: the live
// half, and why an own role that its record names cannot be used (Config.OwnRole).
func (s *Scheduler) liveManual(in store.Instance) (lv apps.Live, noRole string) {
	if lv = s.cfg.Live(in); s.cfg.OwnRole != nil && lv.Request != nil {
		noRole = s.cfg.OwnRole(in.App, lv.Request.Power)
	}
	return lv, noRole
}

// refuseManual writes the row of a refused Run now or Run trial; s.mu held.
func (s *Scheduler) refuseManual(in store.Instance, trigger, actor, reason string) error {
	if err := s.audit(in, manualAction(trigger), actor, "refused: "+reason); err != nil {
		log.Printf("apps: %s of %s/%s refused (%s); the audit row could not be written: %v", manualWords(trigger), in.Project, in.App, reason, err)
	}
	return &Refused{Reason: reason}
}

// mayRunManual is every check of a Run now or Run trial but the sign-in, on the
// instance as it is now and what liveManual read for it: nil when it may start, with
// the runs already asked for today. A refusal has its audit row. s.mu held.
func (s *Scheduler) mayRunManual(instanceID, actor, trigger string, lv apps.Live, noRole string) (in store.Instance, today int, err error) {
	if in, err = s.cfg.Store.GetInstance(instanceID); err != nil {
		return in, 0, err
	}
	refuse := func(reason string) (store.Instance, int, error) {
		return in, 0, s.refuseManual(in, trigger, actor, reason)
	}
	if s.stopped {
		return refuse("CuliBox is stopping")
	}
	if !in.Enabled {
		return refuse("this app is turned off in this project")
	}
	in = s.resumed(in, s.cfg.Clock.Now())
	if in.Paused != "" {
		_, why := pausedRow(in)
		return refuse("this app is " + why)
	}
	switch open, why := s.cfg.Gate(in, lv); {
	case lv.Hold != "":
		return refuse(lv.Hold) // not runnable at all, trial or not (an unread account)
	case trigger == TriggerTrial && open:
		return refuse(reasonApproved)
	case trigger == TriggerTrial && lv.Request != nil && lv.Request.State != permission.Trial:
		return refuse(why) // it ended or was stopped: another trial is not the way on
	case trigger != TriggerTrial && !open:
		return refuse(why)
	}
	if p := s.pending[in.ID]; p != nil {
		if p.running {
			return refuse("this app is already running")
		}
		return refuse("this app is already waiting to run")
	}
	n, err := s.manualToday(in.ID)
	if err != nil {
		return in, 0, err
	}
	if limit := s.cfg.RunNowPerDay; n >= limit {
		if trigger == TriggerTrial {
			return refuse(fmt.Sprintf("a trial run counts toward the Run now limit of %d runs a day, and today's are used", limit))
		}
		return refuse(fmt.Sprintf("Run now is limited to %d runs a day, and today's are used; the schedule still runs", limit))
	}
	if noRole != "" { // the run would end at its first step, and be one of today's
		return refuse(noRole)
	}
	return in, n, nil
}

// manualToday is how many runs a person asked for today (host day): Run now
// and Run trial together.
func (s *Scheduler) manualToday(instanceID string) (int, error) {
	n, err := s.cfg.Store.RunsToday(instanceID, TriggerNow, s.loc)
	if err != nil {
		return 0, err
	}
	t, err := s.cfg.Store.RunsToday(instanceID, TriggerTrial, s.loc)
	return n + t, err
}

// RunNowLeft is how many Run now or Run trial clicks the instance has left
// today (host day), for the card.
func (s *Scheduler) RunNowLeft(instanceID string) (int, error) {
	n, err := s.manualToday(instanceID)
	if err != nil {
		return 0, err
	}
	return max(s.cfg.RunNowPerDay-n, 0), nil
}

func (s *Scheduler) audit(in store.Instance, action, actor, detail string) error {
	if s.cfg.Audit == nil {
		return errors.New("apps: no audit log")
	}
	if len(detail) > 200 {
		detail = strings.ToValidUTF8(detail[:197], "") + "…"
	}
	return s.cfg.Audit.RecordCred(broker.CredEvent{Action: action, Kind: auditKind,
		Name: in.Project + "/" + in.App, Actor: actor, Detail: detail})
}

// ---- lifecycle ----

// Start starts the ticker: it looks at every instance at once, then at the
// next slot and at least once a minute. A second Start, or one after Stop,
// does nothing.
func (s *Scheduler) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopped {
		return
	}
	s.started = true
	s.loopWG.Add(1)
	go s.loop()
	if s.signInOn() {
		s.loopWG.Add(1)
		go s.signInLoop()
	}
}

// minute is Config.Tick. The same error every minute is logged once.
func (s *Scheduler) minute(said *string) {
	if s.cfg.Tick == nil || s.ctx.Err() != nil {
		return
	}
	now := ""
	if err := s.cfg.Tick(s.cfg.Clock.Now()); err != nil {
		now = err.Error()
	}
	if now != "" && now != *said {
		log.Printf("apps: schedule: the approvals: %s", now)
	}
	*said = now
}

func (s *Scheduler) loop() {
	defer s.loopWG.Done()
	said := ""
	for {
		s.minute(&said)
		next := s.tick()
		now := s.cfg.Clock.Now()
		wait := pollMax
		if !next.IsZero() && next.Sub(now) < wait {
			wait = next.Sub(now)
		}
		wait = max(wait, pollMin)
		t := s.cfg.Clock.NewTimer(wait)
		select {
		case <-s.ctx.Done():
			t.Stop()
			return
		case <-t.C():
		}
	}
}

// Stop stops the ticker, records each queued slot as skipped_missed (a queued
// Run now or Run trial gets a "not started" row), cancels the running runs (the runner ends
// them failed/crash "CuliBox stopped") and waits until the ticker and every
// run have returned. Call it before the box layer, broker and egress stop.
// Safe to call more than once.
func (s *Scheduler) Stop() {
	s.Halt()
	s.loopWG.Wait()
	s.runWG.Wait()
}

// Halt is Stop without the wait: when it returns no run starts any more, a
// Run now is refused, the queued slots are recorded and the running runs are
// cancelled. Stop after it only waits. Safe to call more than once.
func (s *Scheduler) Halt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopped {
		s.stopped = true
		for _, j := range s.queue {
			delete(s.pending, j.instanceID)
			in, err := s.cfg.Store.GetInstance(j.instanceID)
			if err != nil {
				log.Printf("apps: a queued %s run of %s was dropped: %v", j.trigger, j.instanceID, err)
				continue
			}
			switch j.trigger {
			case TriggerSchedule:
				s.skipped(in, one(j.slot), store.ClassSkippedMissed, reasonStopped)
			case TriggerNow, TriggerTrial:
				s.lostManual(in, j.trigger, "CuliBox stopped before a run place was free")
			default: // a catch_up's slot already has its row
				log.Printf("apps: a queued %s run of %s/%s was dropped: CuliBox is stopping", j.trigger, in.Project, in.App)
			}
		}
		s.queue = nil
		s.cancel()
	}
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("schedule: crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) NewTimer(d time.Duration) Timer { return realTimer{time.NewTimer(d)} }

type realTimer struct{ t *time.Timer }

func (r realTimer) C() <-chan time.Time { return r.t.C }
func (r realTimer) Stop() bool          { return r.t.Stop() }

// Retime changes an instance's time of day (R16): save writes the new time
// (apps.Service.SetScheduleTime, which audits it) and runs under the
// scheduler's lock, so no look sees the new time with the old start point.
// After a save that worked the scheduler forgets the start point it kept in
// memory and notes a quiet slot (E1 carry), so the change never runs a slot
// twice in a day and never catches up at once a time already past today:
//   - when the day of the next slot at the new time already had its slot at
//     the old time answered (a run, a skipped row, a slot passed while off),
//     that next slot is the quiet one: no second run that day;
//   - otherwise now is: the next slot at the new time runs, and a new time
//     earlier than now today is not caught up.
//
// A failed save changes nothing and is returned. A quiet slot that cannot be
// noted is logged (the time is changed; at worst one extra run).
func (s *Scheduler) Retime(instanceID string, save func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	before, err := s.cfg.Store.GetInstance(instanceID)
	if err != nil {
		return err
	}
	if err := save(); err != nil {
		return err
	}
	delete(s.last, instanceID)
	delete(s.signIns, instanceID)
	in, err := s.cfg.Store.GetInstance(instanceID)
	if err != nil {
		log.Printf("apps: schedule of %s: reading it after its time changed: %v", instanceID, err)
		return nil
	}
	now := s.cfg.Clock.Now()
	quiet := now
	if app, ok := s.cfg.App(in.App); ok && app.Manifest != nil {
		if next, ok := s.answeredDay(app.Manifest.Schedule, before.ScheduleHHMM, in, now); ok {
			quiet = next
		}
	}
	if err := s.cfg.Store.NoteQuietSlot(in.ID, quiet); err != nil {
		log.Printf("apps: schedule of %s/%s: noting the time change: %v", in.Project, in.App, err)
	}
	return nil
}

// answeredDay returns the next slot of in at its (new) time after now, and
// whether the slot of the old time of day oldHHMM on that same day is already
// answered (LastSlot at or after it); s.mu held.
func (s *Scheduler) answeredDay(sch manifest.Schedule, oldHHMM string, in store.Instance, now time.Time) (time.Time, bool) {
	next, err := NextSlot(sch, in.ScheduleHHMM, now, s.loc)
	if err != nil || next.IsZero() {
		return time.Time{}, false
	}
	y, m, d := next.In(s.loc).Date()
	dayStart := time.Date(y, m, d, 0, 0, 0, 0, s.loc)
	old, err := NextSlot(sch, oldHHMM, dayStart.Add(-time.Nanosecond), s.loc)
	if err != nil || old.IsZero() {
		return time.Time{}, false
	}
	if oy, om, od := old.In(s.loc).Date(); oy != y || om != m || od != d {
		return time.Time{}, false // the old time has no slot that day
	}
	last, err := s.cfg.Store.LastSlot(in.ID)
	if err != nil || last.Before(old) {
		return time.Time{}, false
	}
	return next, true
}

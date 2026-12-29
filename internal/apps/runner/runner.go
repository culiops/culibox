package runner

// This file is the run: claim, snapshot, migration, then the app's steps in
// their listed order (the manifest refuses an input, a `when` or a checker
// that points at a later step), with the one agent retry (D9), `when` (D10),
// the paid accounting shared across the run (R14), the needs checked again
// before each step, and the run row ended last.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/skillruns"
)

// RunStore is what a run needs of the apps store. *store.Store is the real one.
type RunStore interface {
	StepStore
	// FeedbackFor is the instance's answers, newest first, at most limit (the
	// run's feedback snapshot).
	FeedbackFor(instanceID string, limit int) ([]store.Feedback, error)
	GetInstance(id string) (store.Instance, error)
	// ClaimRun is the claim: the id of the approval record that lets the run
	// start. ClaimRefusal is its answer about the approval, asked ahead.
	ClaimRun(store.Run) (requestID string, err error)
	ClaimRefusal(store.Instance, store.Run) error
	GetRequest(id string) (permission.Request, error)
	UpdateRun(store.Run) error
	GetRun(id string) (store.Run, error)
	SetPausedIfClear(id, paused, reason string) (bool, error)
	SetStateVersion(id, version string) error
	// NoteNeedsYou records the findings of a run that need the person.
	NoteNeedsYou(instanceID, runID string, ids []string, now time.Time) error
}

// RunBox is the step box runner with the run's own cleanup. *stepbox.Runner is
// the real one.
type RunBox interface {
	StepBox
	// RemoveRun removes the run's folder of step folders.
	RemoveRun(runID string) error
}

// Config wires a Runner.
type Config struct {
	Box   RunBox
	Store RunStore
	// Auth is the launcher's headless capability (agent steps).
	Auth AgentAuth
	// Egress gives each step box its own egress principal
	// (NewServiceEgress). nil: no egress service, so every step is refused
	// as need_unmet (R23).
	Egress StepEgress
	// Broker gives each code step that uses AWS or GitHub its own broker principal
	// (NewServiceBroker, D4). nil: every such step is refused as need_unmet.
	Broker StepBroker
	// App returns the catalog's app of this name.
	App func(name string) (*catalog.App, bool)
	// Project returns what a project allows now (the one adapter in
	// cmd/culibox, R13), or apps.ErrNoProject.
	Project func(name string) (needs.Project, error)
	// Audit writes the app_paused row of a pause the run causes. nil: the pause
	// still holds and the missing row is logged.
	Audit   apps.Recorder
	DataDir string
	Now     func() time.Time // nil = time.Now
	// Ready readies the box layer for a run (cmd/culibox: on macOS the box VM
	// is started). It is asked before the claim, and only for a run that would
	// start: after the refusals above, for an instance turned on and not
	// paused whose project exists. trigger is the run's (Request.Trigger): a
	// scheduled run (schedule, catch_up) does not start a box VM the person
	// stopped by hand, and is refused with ErrVMOff (F5). Its error refuses
	// the run with no row. nil: nothing to ready.
	Ready func(ctx context.Context, in store.Instance, trigger string) error
	// BeforeStep says whether a step may start under the approval the run was
	// claimed under, and pauses the app when the way it signs in is not what was
	// approved (apps.Service.BeforeStep). It is asked before every attempt of
	// every step, the migration included; its error refuses the step. nil: every
	// step is refused.
	BeforeStep func(a broker.StepApproval) error
	// GitHubRepos lists the repositories an app of a project covers and the ones it
	// does not, read before each attempt of a step that uses a GitHub source. Its
	// error, nil here, and a list that covers nothing fail that step.
	GitHubRepos func(project, app string) (GitHubRepos, error)
	// SkillRuns collects the records of past runs of the picked skills in a
	// project, read before each attempt of the step whose source has
	// skill_runs. Its error, and nil here, fail that step.
	SkillRuns func(ctx context.Context, project string, skills []string) (in skillruns.Input, folder string, err error)
}

var (
	_ RunStore = (*store.Store)(nil)
	_ RunBox   = (*stepbox.Runner)(nil)
)

// ErrVersion: the instance was confirmed for another version than the
// catalog has (an upgrade is being handled); no run is claimed.
var ErrVersion = errors.New("runner: the app's version is not the one confirmed for this project")

// ErrNoApp: the catalog has no app of the instance's name; no run is claimed.
var ErrNoApp = errors.New("runner: the app is not in the catalog")

// ErrVMOff: the person stopped the box VM by hand and it is still off, so a
// scheduled run (schedule or catch_up) does not start it (founder decision
// F5). Config.Ready returns it; no run is claimed, and the scheduler records
// the slot skipped (store.ClassSkippedVMOff). A Run now or Run trial still
// starts the VM: the person pressed the button.
var ErrVMOff = errors.New("box VM is off")

// Unready is a run that cannot start on this computer now; no run is claimed. Words
// say why and what to do, for the app's card. Err is for errors.Is.
type Unready struct {
	Words string
	Err   error
}

func (u *Unready) Error() string { return u.Words }
func (u *Unready) Unwrap() error { return u.Err }

// systemActor is the actor of the audit rows CuliBox writes itself; auditKind
// is the kind of an app's rows (as internal/apps writes them).
const (
	systemActor = "culibox"
	auditKind   = "app"
)

// Runner runs an instance's runs. One run per instance at a time is the
// store's claim (ClaimRun); the steps of a run run one after the other, so
// the state calls of one instance never overlap.
type Runner struct {
	cfg        Config
	code       *CodeExecutor
	agent      *AgentExecutor
	askTimeout time.Duration // per question to BeforeStep; New sets askTimeout, tests shrink it
}

// askTimeout bounds one question to BeforeStep. It reads the project, with the
// host's AWS files, and can write a pause: each write waits up to 5 s for the
// store, and another change of an app goes first.
const askTimeout = 30 * time.Second

// New returns a Runner.
func New(cfg Config) *Runner {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	code := NewCodeExecutor(cfg.Box, cfg.Store, cfg.Egress, cfg.DataDir, cfg.Now)
	code.broker = cfg.Broker
	code.repos = cfg.GitHubRepos
	code.skillRuns = cfg.SkillRuns
	return &Runner{cfg: cfg, code: code, agent: NewAgentExecutor(code, cfg.Auth), askTimeout: askTimeout}
}

// PrepareOpen readies an Open session over a copy of an agent step's kept
// conversation (AgentExecutor.PrepareOpen). It runs no step and claims no run.
func (r *Runner) PrepareOpen(ctx context.Context, req OpenRequest) (*OpenBox, error) {
	return r.agent.PrepareOpen(ctx, req)
}

// Request asks for one run.
type Request struct {
	InstanceID string
	Trigger    string    // schedule | now | catch_up | trial (store.TriggerTrial)
	Slot       time.Time // the schedule slot it is for; zero for a run now
}

// Run claims a run of the instance and runs it to its end. Before the claim
// it refuses an unknown instance (store.ErrNotFound), one turned off or paused
// (store.ErrNotRunnable), one that already has a running run (store.ErrBusy),
// an app the catalog no longer has (ErrNoApp), a version that is not the
// confirmed one (ErrVersion) and a box layer that cannot be readied
// (Config.Ready's error); none of those leaves a row. After the claim the
// run always ends in the store, and the ended row is returned. The error is
// then only the store failing; the run failing is the row's state and class.
func (r *Runner) Run(ctx context.Context, req Request) (store.Run, error) {
	in, err := r.cfg.Store.GetInstance(req.InstanceID)
	if err != nil {
		return store.Run{}, err
	}
	app, ok := r.cfg.App(in.App)
	if !ok || app.Manifest == nil {
		return store.Run{}, ErrNoApp
	}
	if app.Version != in.Version {
		return store.Run{}, ErrVersion
	}
	instDir, err := apps.InstanceDir(r.cfg.DataDir, in.ID)
	if err != nil {
		return store.Run{}, err
	}
	hash := in.NeedsHash
	if req.Trigger == store.TriggerTrial {
		hash = r.trialHash(in, app)
	}
	if err := r.ready(ctx, in, req.Trigger, hash); err != nil {
		return store.Run{}, err
	}
	now := r.cfg.Now()
	row := store.Run{
		ID: newRunID(), InstanceID: in.ID, Trigger: req.Trigger, Slot: req.Slot,
		State: store.StateRunning, AppVersion: app.Version, NeedsHash: hash, CreatedAt: now, StartedAt: now,
	}
	// The claim, before anything else: a crash from here on leaves a running
	// row that blocks the next run until the boot sweep ends it (§8 layer 6).
	requestID, err := r.cfg.Store.ClaimRun(row)
	if err != nil {
		return store.Run{}, err
	}
	// What the claim was let through by, for the whole run: every step and every
	// credential is judged by this record, never by one that came since.
	approval := broker.StepApproval{RequestID: requestID, NeedsHash: hash, Trial: req.Trigger == store.TriggerTrial}
	// A copy of its end, which can only end a step earlier: the record itself is
	// asked each time, so one that cannot be read here refuses there.
	if q, err := r.cfg.Store.GetRequest(requestID); err == nil {
		approval.Ends = q.EndsAt
	}
	x := &run{
		r: r, ctx: ctx, in: in, app: app, row: row, instDir: instDir, approval: approval,
		ends: map[string]stepEnd{}, attempts: map[string]int{}, schemas: map[string]*SchemaCache{}, retried: map[string]bool{},
		lastRow: map[string]store.Step{},
		paid:    map[string]int{}, prompts: map[string]string{},
		needs: map[string]stepNeeds{}, tunnels: map[string]int{}, containment: &ContainmentCheck{},
	}
	fatal := x.steps()
	if fatal == nil {
		x.noteNeedsYou() // before the run row can say succeeded
	}
	if err := r.cfg.Box.RemoveRun(row.ID); err != nil {
		log.Printf("apps: removing the step folders of run %s: %v", row.ID, err)
	}
	// The run row is ended last, after every output was kept and the state
	// committed: a delete waiting for the run never sees an ended run whose
	// folder is still being written.
	x.end(fatal)
	if err := r.cfg.Store.UpdateRun(x.row); err != nil {
		return x.row, errors.Join(fatal, err)
	}
	if fatal != nil {
		return x.row, fatal
	}
	// The row is in the store already; when only the read-back fails the
	// caller still gets the ended row, never an empty one it would take for a
	// refusal before the claim.
	got, err := r.cfg.Store.GetRun(x.row.ID)
	if err != nil {
		return x.row, err
	}
	return got, nil
}

// trialHash is the needs hash a trial runs under: the live one, the
// instance's confirmed choices against the project as it is now (E5). The
// scheduler allows a trial while the gate is closed, which includes an
// approved instance whose project changed since; that trial is claimed under
// the live hash (not the approved one) and its first step pauses the
// instance for a reconfirm. When the live hash cannot be worked out the
// stored one is used: the claim and the steps decide.
func (r *Runner) trialHash(in store.Instance, app *catalog.App) string {
	if r.cfg.Project == nil {
		return in.NeedsHash
	}
	p, err := r.cfg.Project(in.Project)
	if err != nil {
		return in.NeedsHash
	}
	res, _, err := apps.LiveNeeds(app.Manifest, p, in)
	if err != nil {
		return in.NeedsHash
	}
	return res.NeedsHash
}

// ready asks Config.Ready for a run that would start. A run the claim
// refuses (turned off, paused, no approval that lets it run now for hash, or a
// trial of an approved hash) or whose steps are all refused (the project is gone) does
// not ready the box layer: on macOS that would start the box VM for nothing.
// It returns the claim's approval refusal itself, with no row. The store has
// the last word at the claim either way.
func (r *Runner) ready(ctx context.Context, in store.Instance, trigger, hash string) error {
	if !in.Enabled || in.Paused != "" {
		return nil
	}
	if err := r.cfg.Store.ClaimRefusal(in, store.Run{InstanceID: in.ID, Trigger: trigger, State: store.StateRunning, NeedsHash: hash}); err != nil {
		return err
	}
	if r.cfg.Ready == nil {
		return nil
	}
	if _, err := r.cfg.Project(in.Project); errors.Is(err, apps.ErrNoProject) {
		return nil
	}
	return r.cfg.Ready(ctx, in, trigger)
}

// stepEnd is how a step ended, as the run sees it.
type stepEnd struct {
	state  string // store.StateSucceeded | StateFailed | StateSkipped | StateNotRun
	class  Class  // check_failed for an agent answer the checks refused
	reason string
}

// usable says whether a dependant may run after this input: it finished
// (ok), its answer was refused by the checks (check_failed: the dependant runs
// without it, §6.3), or its `when` was false (skipped: no input from it, D10).
func (e stepEnd) usable() bool {
	return e.state == store.StateSkipped || e.class == ClassOK || e.class == ClassCheckFailed
}

// hasOutput says whether dependants see this step's outputs.
func (e stepEnd) hasOutput() bool { return e.class == ClassOK }

// run is one run in progress.
type run struct {
	r       *Runner
	ctx     context.Context
	in      store.Instance
	app     *catalog.App
	row     store.Run
	instDir string
	// approval is the approval record the run was claimed under.
	approval broker.StepApproval

	ends     map[string]stepEnd
	attempts map[string]int        // by step id, the last attempt number used
	retried  map[string]bool       // agent steps that used their one retry (D9)
	charged  map[string]bool       // paid sources with a ledger row at run start (R14)
	lastRow  map[string]store.Step // by agent step, its last attempt's row
	paid     map[string]int        // by source, what the run was charged (R14)
	needs    map[string]stepNeeds  // by code step, what its principals allow
	tunnels  map[string]int        // by host, the tunnels of every step principal (D16)
	// containment is the run's one containment check (I1).
	containment *ContainmentCheck
	prompts     map[string]string       // by agent step, sha256[:12] of its prompt file
	schemas     map[string]*SchemaCache // by agent step, its output schema compiled once
	models      []string
	cost        float64
	retries     int
	check       string

	failStep, failReason string
	failClass            Class
}

// fail notes the run's failure: the first one in time is the run's class.
func (x *run) fail(step string, c Class, reason string) {
	if x.failClass == "" {
		x.failStep, x.failClass, x.failReason = step, c, reason
	}
}

// steps runs the snapshot, the migration and the app's steps. The error is
// fatal for the run (the store failing); everything else is in x.
func (x *run) steps() error {
	m := x.app.Manifest
	// The run's one backfill decision (R14): which paid sources were paid for
	// before this run. Every step of the run uses it.
	x.charged = map[string]bool{}
	for name, src := range m.Sources {
		if src.PaidAPI == nil {
			continue
		}
		ok, err := x.r.cfg.Store.HasLedger(x.in.ID, name)
		if err != nil {
			return err
		}
		x.charged[name] = ok
	}
	// The run's one snapshot (§7 point 4), before any step can write.
	unlock := x.r.code.locks.lock(x.in.ID)
	err := state.BeginRun(x.instDir, x.row.ID)
	unlock()
	if err != nil {
		log.Printf("apps: run %s: the state snapshot: %v", x.row.ID, err)
		x.fail("", ClassCrash, "the state could not be saved aside before the run")
		return x.notRun(m.Steps, "the state could not be saved aside before the run")
	}

	// The run's one feedback snapshot, before the first step: every code step
	// gets this file, so a click made during the run waits for the next one.
	// Fail closed: a lost answer would bring back a finding the person
	// dismissed.
	if err := x.snapshotFeedback(); err != nil {
		log.Printf("apps: run %s: the feedback snapshot: %v", x.row.ID, err)
		x.fail("", ClassCrash, "feedback could not be read")
		return x.notRun(m.Steps, "feedback could not be read")
	}

	if x.in.StateVersion != x.app.Version {
		ok, err := x.migrate()
		if err != nil {
			return err
		}
		if !ok {
			return x.notRun(m.Steps, "the state migration did not finish")
		}
	}
	for i, st := range m.Steps {
		// CuliBox stopping (R19) ends the run at the step it was in.
		if x.ctx.Err() != nil {
			x.fail("", ClassCrash, "CuliBox stopped")
			return x.notRun(m.Steps[i:], "CuliBox stopped")
		}
		if err := x.step(st); err != nil {
			return err
		}
	}
	return nil
}

// migrate runs state.migrate as a state-writing code step (D12) and records
// the version the state is at. The commit and the version are two writes: a
// crash between them runs the migration again, which is why a migrate command
// must be idempotent (manifest.StateSpec). ok is false when the run must stop: the
// migration failed (the instance pauses, the state is as it was) or it could
// not start.
func (x *run) migrate() (ok bool, err error) {
	m := x.app.Manifest
	if len(m.State.Migrate) == 0 {
		return true, x.r.cfg.Store.SetStateVersion(x.in.ID, x.app.Version)
	}
	st := manifest.Step{ID: manifest.MigrateStepID, Kind: "code", Command: m.State.Migrate, State: "write", Sources: "none"}
	res, err := x.runCode(st)
	if err != nil {
		return false, err
	}
	o := res.Outcome
	if o.OK() {
		x.ends[st.ID] = stepEnd{state: store.StateSucceeded, class: ClassOK}
		return true, x.r.cfg.Store.SetStateVersion(x.in.ID, x.app.Version)
	}
	x.ends[st.ID] = stepEnd{state: store.StateFailed, class: o.Class, reason: o.Reason}
	why := "the state migration failed: " + o.Reason
	if no := (*ApprovalError)(nil); errors.As(o.Err, &no) {
		why = o.Reason // it did not run
	}
	x.fail(st.ID, o.Class, why)
	// Only a migration that ran and failed pauses the instance: a refused box
	// layer or CuliBox stopping is not the app's migration failing.
	if o.Class != ClassNeedUnmet && x.ctx.Err() == nil {
		x.pause(apps.PausedMigrationFailed, "the state migration to v"+x.app.Version+" failed: "+o.Reason)
	}
	return false, nil
}

// step runs one manifest step, or records why it did not run.
func (x *run) step(st manifest.Step) error {
	deps := slices.Clone(st.Inputs)
	var when *manifest.When
	if st.When != "" {
		w, err := manifest.ParseWhen(st.When)
		if err != nil { // the manifest check refuses this; never run on it
			x.fail(st.ID, ClassCrash, "its condition cannot be read")
			return x.record(st, store.StateFailed, ClassCrash, "its condition cannot be read")
		}
		when = &w
		if !slices.Contains(deps, w.Step) {
			deps = append(deps, w.Step)
		}
	}
	for _, d := range deps {
		if !x.ends[d].usable() {
			return x.record(st, store.StateNotRun, "", "input step "+d+" did not finish")
		}
	}
	if when != nil {
		holds, why, broken := x.whenHolds(*when)
		if broken != "" {
			x.fail(st.ID, broken, why)
			return x.record(st, store.StateFailed, broken, why)
		}
		if !holds {
			return x.record(st, store.StateSkipped, "", why)
		}
	}
	if ok, err := x.readNeeds(st); !ok {
		return err
	}
	// Dependants see only inputs that finished: a skipped step left nothing and
	// an answer the checks refused is not handed on (§6.3, the code-only part).
	st.Inputs = slices.DeleteFunc(slices.Clone(st.Inputs), func(d string) bool { return !x.ends[d].hasOutput() })

	switch st.Kind {
	case "agent":
		_, err := x.agentStep(st, "", true)
		return err
	default:
		res, err := x.runCode(st)
		if err != nil {
			return err
		}
		x.endCode(st, res.Outcome)
		if res.Outcome.OK() && st.RetryAgent != nil {
			return x.checker(st)
		}
		return nil
	}
}

// readNeeds reads what the project gives st now, for the attempt that comes next
// (x.needs). ok is false when it is not what the step needs, or cannot be read: the
// step is recorded as failed then, and nothing was started for it.
func (x *run) readNeeds(st manifest.Step) (ok bool, err error) {
	reason, gets, err := x.unmet(st)
	if err != nil {
		log.Printf("apps: run %s: reading the project for step %s: %v", x.row.ID, st.ID, err)
		why := "this project's settings could not be read"
		if errors.Is(err, errChoices) {
			why = "the choices confirmed for this app could not be read"
		}
		x.fail(st.ID, ClassCrash, why)
		return false, x.record(st, store.StateFailed, ClassCrash, why)
	}
	if reason != "" {
		x.fail(st.ID, ClassNeedUnmet, reason)
		return false, x.record(st, store.StateFailed, ClassNeedUnmet, reason)
	}
	x.needs[st.ID] = gets
	return true, nil
}

// endCode notes how a code step ended.
func (x *run) endCode(st manifest.Step, o Outcome) {
	if o.OK() {
		x.ends[st.ID] = stepEnd{state: store.StateSucceeded, class: ClassOK}
		return
	}
	x.ends[st.ID] = stepEnd{state: store.StateFailed, class: o.Class, reason: o.Reason}
	x.fail(st.ID, o.Class, o.Reason)
}

// mayStart asks, before an attempt of a step, whether the approval the run was
// claimed under still lets it start (Config.BeforeStep). When not, the attempt is
// recorded as refused and o says why; nothing was started for it.
func (x *run) mayStart(st manifest.Step) (o Outcome, ok bool, err error) {
	o, ok = x.mayGoOn()
	if ok {
		return o, true, nil
	}
	if st.Kind == "agent" && x.attempts[st.ID] > 0 {
		// The answer before this attempt was refused, and none takes its place.
		x.setAsideAnswer(st)
	}
	log.Printf("apps: run %s: step %s was not started: %v", x.row.ID, st.ID, o.Err)
	return o, false, x.record(st, store.StateFailed, o.Class, o.Reason)
}

// mayGoOn asks the same of a step that is already running (each): nothing is
// recorded here, the step's own row ends with the answer.
func (x *run) mayGoOn() (o Outcome, ok bool) {
	no := x.askApproval()
	switch {
	case no == nil:
		return Outcome{}, true
	case errors.Is(no, errAskClosing): // R19: a stop is not a refusal
		return Outcome{Class: ClassCrash, Reason: "CuliBox stopped", Err: no}, false
	}
	return approvalError(no, x.approval.Ends).outcome(), false
}

// askApproval is the question of mayStart. No answer is a refusal: BeforeStep
// panicked, or did not return before askTimeout or the end of the run's context.
func (x *run) askApproval() error {
	if x.r.cfg.BeforeStep == nil {
		return errNothingToAsk
	}
	got := make(chan error, 1) // buffered: a late answer ends its goroutine and is dropped
	go func() {
		err := errAskFailed // what stays when BeforeStep does not return
		defer func() {
			if p := recover(); p != nil {
				log.Printf("apps: run %s: asking about the approval panicked: %v\n%s", x.row.ID, p, debug.Stack())
			}
			got <- err
		}()
		err = x.r.cfg.BeforeStep(x.approval)
	}()
	late := time.NewTimer(x.r.askTimeout)
	defer late.Stop()
	select {
	case err := <-got:
		return err
	case <-late.C:
		return errAskTimeout
	case <-x.ctx.Done():
		return errAskClosing
	}
}

// Why there is no answer about the approval. None of them says anything about
// the approval itself.
var (
	errNothingToAsk = errors.New("there is nothing to check the approval with")
	errAskFailed    = errors.New("checking the approval failed")
	errAskTimeout   = errors.New("checking the approval took too long")
	errAskClosing   = errors.New("CuliBox is shutting down, so the approval was not checked")
)

// runCode runs one attempt of a code step with the run's paid state.
func (x *run) runCode(st manifest.Step) (CodeResult, error) {
	if o, ok, err := x.mayStart(st); !ok {
		return CodeResult{Outcome: o}, err
	}
	x.attempts[st.ID]++
	soFar := make(map[string]int, len(x.paid))
	for k, v := range x.paid {
		soFar[k] = v
	}
	gets := x.needs[st.ID] // nothing for the migration
	res, err := x.r.code.Run(x.ctx, CodeStep{
		Instance: x.in, App: x.app, RunID: x.row.ID, Step: st, Attempt: x.attempts[st.ID],
		PaidSoFar: soFar, Charged: x.charged, Trial: x.row.Trigger == store.TriggerTrial,
		Hosts: gets.hosts, AWS: gets.aws, GitHub: gets.github, Containment: x.containment, Approval: x.approval,
		SkillFolder: gets.skillFolder,
	})
	for k, n := range res.Paid {
		x.paid[k] += n
	}
	for h, n := range res.Tunnels {
		x.tunnels[h] += n
	}
	if res.CeilingReached {
		x.pause(apps.PausedBudgetCeiling, "this month's paid-API limit is reached")
	}
	if res.Uncounted {
		x.pause(apps.PausedNeedReconfirm, store.ReasonPaidUncountedPause)
	}
	if !res.Outcome.OK() && res.Outcome.Err != nil {
		log.Printf("apps: run %s: step %s: %s: %v", x.row.ID, st.ID, res.Outcome.Reason, res.Outcome.Err)
	}
	return res, err
}

// isShape is a failure of the agent's answer's shape, which gets the one retry
// (D9).
func isShape(c Class) bool { return c == ClassSchemaInvalid || c == ClassMissingFile }

// agentStep runs an agent step and notes how it ended. With shapeRetry a
// shape failure gets the step's one retry, if it is still unused. ok reports
// whether the answer passed the shape checks.
func (x *run) agentStep(st manifest.Step, msg string, shapeRetry bool) (ok bool, err error) {
	o, err := x.runAgent(st, msg)
	if err != nil {
		return false, err
	}
	if isShape(o.Class) && shapeRetry && !x.retried[st.ID] {
		if x.ctx.Err() != nil { // R19: a stop is not a refused answer
			return false, x.stopped(st.ID)
		}
		x.retried[st.ID] = true
		x.retries++
		if o, err = x.runAgent(st, shapeMessage(o)); err != nil {
			return false, err
		}
	}
	switch {
	case o.OK():
		x.ends[st.ID] = stepEnd{state: store.StateSucceeded, class: ClassOK}
		return true, nil
	case isShape(o.Class):
		// A second shape failure: the run's analysis failed its checks; the
		// rest of the run goes on without this answer (§6.3).
		x.checkFailed(st.ID, "its answer failed the shape check after its one retry: "+o.Reason)
		return false, nil
	default:
		x.ends[st.ID] = stepEnd{state: store.StateFailed, class: o.Class, reason: o.Reason}
		x.fail(st.ID, o.Class, o.Reason)
		return false, nil
	}
}

// stopped notes an agent step whose retry CuliBox stopping prevented (R19).
// Its last attempt's row says so too, so the step row and the run row agree.
func (x *run) stopped(step string) error {
	x.ends[step] = stepEnd{state: store.StateFailed, class: ClassCrash, reason: "CuliBox stopped"}
	x.fail(step, ClassCrash, "CuliBox stopped")
	if row, ok := x.lastRow[step]; ok && row.State == store.StateFailed {
		row.Class, row.Reason = string(ClassCrash), "CuliBox stopped"
		return x.r.cfg.Store.UpdateStep(row)
	}
	return nil
}

// checkFailed notes an agent step whose answer the checks refused.
func (x *run) checkFailed(step, reason string) {
	for _, st := range x.app.Manifest.Steps {
		if st.ID == step && st.Kind == "agent" {
			x.setAsideAnswer(st)
		}
	}
	x.ends[step] = stepEnd{state: store.StateFailed, class: ClassCheckFailed, reason: reason}
	x.fail(step, ClassCheckFailed, reason)
}

// setAsideAnswer moves the refused answer of an agent step's last attempt into
// the folder of that attempt.
func (x *run) setAsideAnswer(st manifest.Step) {
	as := AgentStep{Instance: x.in, App: x.app, RunID: x.row.ID, Step: st, Attempt: x.attempts[st.ID]}
	if err := setAsideRefused(x.instDir, as); err != nil {
		log.Printf("apps: run %s: setting aside the refused answer of %s: %v", x.row.ID, st.ID, err)
	}
}

// runAgent runs one attempt of an agent step.
func (x *run) runAgent(st manifest.Step, msg string) (Outcome, error) {
	if o, ok, err := x.mayStart(st); !ok {
		return o, err
	}
	x.attempts[st.ID]++
	if _, seen := x.prompts[st.ID]; !seen {
		if b, err := readAppFile(x.app.Files(), st.Prompt, maxPromptBytes); err == nil {
			sum := sha256.Sum256(b)
			x.prompts[st.ID] = hex.EncodeToString(sum[:])[:12]
		}
	}
	if x.schemas[st.ID] == nil {
		x.schemas[st.ID] = &SchemaCache{}
	}
	res, err := x.r.agent.Run(x.ctx, AgentStep{
		Instance: x.in, App: x.app, RunID: x.row.ID, Step: st, Attempt: x.attempts[st.ID], RetryMessage: msg,
		Schema: x.schemas[st.ID], Containment: x.containment, MayGoOn: x.mayGoOn,
	})
	x.cost += res.CostUSD
	x.lastRow[st.ID] = res.row
	for h, n := range res.Tunnels {
		x.tunnels[h] += n
	}
	// The manifest's model, else the one the stream named (the account's
	// default), else "default" (§7.1: a run is compared by its model).
	model := st.Model
	if model == "" {
		model = res.Model
	}
	if model == "" {
		model = "default"
	}
	if !slices.Contains(x.models, model) {
		x.models = append(x.models, model)
	}
	if !res.Outcome.OK() && res.Outcome.Err != nil {
		log.Printf("apps: run %s: step %s: %s: %v", x.row.ID, st.ID, res.Outcome.Reason, res.Outcome.Err)
	}
	return res.Outcome, err
}

// shapeMessage is the engine's own retry message for a shape failure (D9).
func shapeMessage(o Outcome) string {
	return "Your previous answer was not accepted: " + o.Reason + ". Answer again: the structured output must " +
		"match the output schema, and every file the step declares must be written to out/."
}

// verdict is the checker's out/output.json (D9).
type verdict struct {
	Check   string `json:"check"`
	Message string `json:"message"`
}

// checker applies the verdict of a code step that carries retry_agent (D9).
// It ran ok. A `retry` with the agent step's retry unused re-runs the agent
// as a new session with the checker's message, then the checker; a second
// `retry`, a `fail` or no verdict is check_failed. The verdict judges only an
// answer that is there: a skipped agent step, or one already refused, stays
// as it is.
func (x *run) checker(chk manifest.Step) error {
	target := chk.RetryAgent.Step
	var agentStep manifest.Step
	for _, s := range x.app.Manifest.Steps {
		if s.ID == target {
			agentStep = s
		}
	}
	for {
		if !x.ends[target].hasOutput() {
			return nil
		}
		v, ok := x.readVerdict(chk.ID)
		x.check = v.Check
		switch {
		case !ok:
			x.checkFailed(target, "the checker "+chk.ID+" gave no verdict")
			return nil
		case v.Check == "pass":
			return nil
		case v.Check == "fail":
			x.checkFailed(target, "the checker "+chk.ID+" refused its answer")
			return nil
		}
		// retry
		if x.ctx.Err() != nil { // R19: a stop is not a refused answer
			return x.stopped(target)
		}
		if chk.RetryAgent.Max < 1 || x.retried[target] {
			x.checkFailed(target, "the checker "+chk.ID+" asked for another answer after its one retry")
			return nil
		}
		x.retried[target] = true
		x.retries++
		// The agent step as it first ran: only inputs that finished.
		agentStep.Inputs = slices.DeleteFunc(slices.Clone(agentStep.Inputs), func(d string) bool { return !x.ends[d].hasOutput() })
		passed, err := x.agentStep(agentStep, v.Message, false)
		if err != nil || !passed {
			return err
		}
		// The agent took minutes. A permission or a repository on GitHub that was
		// taken away meanwhile changes nothing the approval compares, so only the
		// project can say it. (An AWS connection is read again at its grant.)
		if len(x.needs[chk.ID].github) > 0 {
			if ok, err := x.readNeeds(chk); !ok {
				return err
			}
		}
		res, err := x.runCode(chk)
		if err != nil {
			return err
		}
		x.endCode(chk, res.Outcome)
		if !res.Outcome.OK() {
			return nil
		}
	}
}

// readVerdict reads the checker's kept output.json. ok is false when it holds
// no verdict word the contract knows.
func (x *run) readVerdict(step string) (verdict, bool) {
	var v verdict
	b, err := x.readKept(step)
	if err != nil || json.Unmarshal(b, &v) != nil {
		return verdict{}, false
	}
	switch v.Check {
	case "pass", "retry", "fail":
		return v, true
	}
	return verdict{}, false
}

// whenHolds evaluates a step's `when` (D10) on the when-step's kept
// output.json, read from the run folder (not from in/). A when-step that was
// skipped or whose answer was refused left nothing: the condition is false.
// A when-step that finished but whose value cannot be checked broke its
// contract: broken is schema_invalid (missing, not an object, no such field,
// not a number) or crash (not safe to read), with why.
func (x *run) whenHolds(w manifest.When) (holds bool, why string, broken Class) {
	cond := w.Step + "." + w.Field + " " + w.Op + " " + fmt.Sprint(w.Value)
	notChecked := func(c Class, what string) (bool, string, Class) {
		return false, "its condition " + cond + " could not be checked: " + what, c
	}
	if !x.ends[w.Step].hasOutput() {
		return false, "its condition " + cond + " is false: " + w.Step + " left no output", ""
	}
	b, err := x.readKept(w.Step)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return notChecked(ClassSchemaInvalid, w.Step+" wrote no output.json")
	case err != nil:
		log.Printf("apps: run %s: reading the output of %s: %v", x.row.ID, w.Step, err)
		return notChecked(ClassCrash, w.Step+"'s output.json could not be read safely")
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(b, &doc) != nil {
		return notChecked(ClassSchemaInvalid, w.Step+"'s output is not a JSON object")
	}
	raw, ok := doc[w.Field]
	if !ok {
		return notChecked(ClassSchemaInvalid, w.Step+"."+w.Field+" is not in its output")
	}
	var v float64
	if json.Unmarshal(raw, &v) != nil {
		return notChecked(ClassSchemaInvalid, w.Step+"."+w.Field+" is not a number")
	}
	if !w.Holds(v) {
		return false, "its condition " + cond + " is false", ""
	}
	return true, "", ""
}

// readKept reads runs/<run>/<step>/output.json from the instance folder,
// through the safe open (a regular file with one link, no link followed, at
// most MaxOutputJSON).
func (x *run) readKept(step string) ([]byte, error) {
	root, err := os.OpenRoot(x.instDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := state.OpenPlain(root, filepath.Join("runs", x.row.ID, step, "output.json"), MaxOutputJSON)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxOutputJSON+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxOutputJSON {
		return nil, ErrOutputTooLarge
	}
	return b, nil
}

// errChoices: the instance's stored choices (picks, sources on, acks) are not
// readable JSON.
var errChoices = apps.ErrStoredChoices

// stepNeeds is what a code step gets of the project: the hosts its box may reach
// (D2) and what its broker principal may mint, on AWS (D4) and on GitHub. All of
// it comes from the same sources (stepSources): a step that has the credential of
// one also has its hosts, and no step has only one of the two.
type stepNeeds struct {
	hosts  []string
	aws    []StepAWS
	github []StepGitHub
	// skillFolder is the confirmed folder of past skill runs (CodeStep.SkillFolder).
	skillFolder string
}

// unmet checks, just before the step, that the project still provides what
// the person confirmed and this step uses. It returns the reason when not;
// else, for a code step, what it gets: the declared hosts of the sources it uses,
// each covered by the project's ceiling (an uncovered one is already a reason),
// each connection those sources resolved to, with their declared actions, and the
// owners on GitHub. An agent step's hosts are the agent API's, which its executor
// takes itself; it never gets a credential here.
func (x *run) unmet(st manifest.Step) (reason string, gets stepNeeds, err error) {
	if x.r.cfg.Project == nil {
		return "", stepNeeds{}, errors.New("no project reader")
	}
	p, err := x.r.cfg.Project(x.in.Project)
	if errors.Is(err, apps.ErrNoProject) {
		return "this project no longer exists", stepNeeds{}, nil
	}
	if err != nil {
		return "", stepNeeds{}, err
	}
	// Stored choices that cannot be read never fail open (no source, no cap).
	res, same, err := apps.LiveNeeds(x.app.Manifest, p, x.in)
	if err != nil {
		return "", stepNeeds{}, err
	}
	// The sources the person turned on, as stored: one whose connection is
	// gone is still the step's, so its unmet stops the step.
	var on []string
	if err := json.Unmarshal([]byte(x.in.SourcesOn), &on); err != nil {
		return "", stepNeeds{}, fmt.Errorf("%w: sources on: %v", errChoices, err)
	}
	used := stepSources(st, on)
	for _, u := range res.Unmet {
		if unmetFor(x.app.Manifest, st, used, u) {
			return u.Text, stepNeeds{}, nil
		}
	}
	// Met, but not what the person confirmed (I1): the same connection name
	// now on another account or kind would mint what nobody confirmed. The
	// manifest is the confirmed version (Run refuses another), so the hashes
	// compare. Nothing is minted and no box starts; the instance waits for a
	// confirm.
	if !same {
		x.pause(apps.PausedNeedReconfirm, apps.ReasonProjectChanged)
		return apps.ReasonProjectChanged, stepNeeds{}, nil
	}
	for _, s := range used {
		for _, h := range x.app.Manifest.Sources[s].Egress {
			if p.EffectiveEgress.Covers(h) && !slices.Contains(gets.hosts, h) {
				gets.hosts = append(gets.hosts, h)
			}
		}
	}
	slices.Sort(gets.hosts)
	gets.aws, gets.github = stepAWS(x.app.Manifest, res, used), stepGitHub(res, used)
	gets.skillFolder = res.SkillFolder // confirmed: same held
	return "", gets, nil
}

// stepAWS is what a code step's broker principal may mint: for each source it
// uses that is on with an AWS connection, that connection and the source's
// declared actions, merged per connection (sorted, once each) and sorted by
// connection name. A source with a pick still open has no connection yet and
// adds nothing.
func stepAWS(m *manifest.Manifest, res *needs.Resolution, used []string) []StepAWS {
	byConn := map[string]*StepAWS{}
	for _, ss := range res.Sources {
		src := m.Sources[ss.Name]
		if !ss.On || !ss.AWS || ss.Connection == "" || src.AWS == nil || !slices.Contains(used, ss.Name) {
			continue
		}
		a := byConn[ss.Connection]
		if a == nil {
			a = &StepAWS{Connection: ss.Connection, Narrowed: true, AccountID: ss.AccountID}
			byConn[ss.Connection] = a
		}
		a.Narrowed = a.Narrowed && ss.Narrowed
		if ss.Acked {
			a.Ack = res.Acks[ss.Connection] // one connection, one acknowledgement
		}
		a.Actions = append(a.Actions, src.AWS.Actions...)
	}
	var out []StepAWS
	for _, a := range byConn {
		slices.Sort(a.Actions)
		a.Actions = slices.Compact(a.Actions)
		out = append(out, *a)
	}
	slices.SortFunc(out, func(a, b StepAWS) int { return strings.Compare(a.Connection, b.Connection) })
	return out
}

// stepSources is the sources a code step uses: those the person turned on that
// its `sources` names.
func stepSources(st manifest.Step, on []string) (used []string) {
	for _, name := range on {
		if st.Uses(name) {
			used = append(used, name)
		}
	}
	return used
}

// unmetFor says whether u stops this step. An unread account stops every
// step: the needs hash then differs from the confirmed one, so a step that
// went on would pause the instance for a reconfirm, which a config fix alone
// would never end (E5 fix round 1). An owner on GitHub that is not served stops
// every step of its source, also for the owners beside it: a step that read only
// those would leave the others out in silence.
func unmetFor(m *manifest.Manifest, st manifest.Step, used []string, u needs.Unmet) bool {
	switch u.Kind {
	case needs.UnmetAccountUnread:
		return true
	case needs.UnmetAccount:
		return st.Kind == "agent"
	case needs.UnmetConnection, needs.UnmetGitHub, needs.UnmetGitHubToken, needs.UnmetGitHubPermission, needs.UnmetFolder:
		return slices.Contains(used, u.Source)
	case needs.UnmetEgress:
		if st.Kind == "agent" {
			return slices.Contains(needs.AgentHosts, u.Host)
		}
		for _, s := range used {
			if slices.Contains(m.Sources[s].Egress, u.Host) {
				return true
			}
		}
	}
	return false
}

// record writes a step row for a step that did not run as a box: not run,
// skipped, or refused before its start.
func (x *run) record(st manifest.Step, stateWord string, c Class, reason string) error {
	if stateWord != store.StateFailed {
		x.ends[st.ID] = stepEnd{state: stateWord, reason: reason}
	} else {
		x.ends[st.ID] = stepEnd{state: stateWord, class: c, reason: reason}
	}
	x.attempts[st.ID]++
	now := x.r.cfg.Now()
	return x.r.cfg.Store.InsertStep(store.Step{RunID: x.row.ID, Step: st.ID, Attempt: x.attempts[st.ID],
		State: stateWord, Class: string(c), Reason: reason, StartedAt: now, EndedAt: now})
}

// notRun records every step in list as not run, with this reason.
func (x *run) notRun(list []manifest.Step, reason string) error {
	for _, st := range list {
		if err := x.record(st, store.StateNotRun, "", reason); err != nil {
			return err
		}
	}
	return nil
}

// pause pauses the instance, unless it is already paused, with an app_paused
// audit row. A pause only tightens, so it holds when the row cannot be written.
func (x *run) pause(kind, reason string) {
	done, err := x.r.cfg.Store.SetPausedIfClear(x.in.ID, kind, reason)
	if err != nil {
		log.Printf("apps: pausing %s/%s (%s): %v", x.in.Project, x.in.App, kind, err)
		return
	}
	if !done {
		return
	}
	if x.r.cfg.Audit == nil {
		log.Printf("apps: %s/%s paused (%s) with no audit log to record it", x.in.Project, x.in.App, kind)
		return
	}
	if err := x.r.cfg.Audit.RecordCred(broker.CredEvent{Action: apps.ActionPaused, Kind: auditKind,
		Name: x.in.Project + "/" + x.in.App, Actor: systemActor, Detail: cutReason(reason)}); err != nil {
		log.Printf("apps: %s/%s paused (%s), but the audit row could not be written: %v", x.in.Project, x.in.App, kind, err)
	}
}

// cutReason bounds an audit detail (the audit keeps 200 bytes).
func cutReason(s string) string {
	if len(s) <= 200 {
		return s
	}
	return strings.ToValidUTF8(s[:197], "") + "…"
}

// end fills the run row from what happened. fatal is the store failing.
func (x *run) end(fatal error) {
	row := &x.row
	row.EndedAt = x.r.cfg.Now()
	row.AgentRetries, row.CheckResult, row.CostUSD = x.retries, x.check, x.cost
	row.Model = strings.Join(x.models, ",")
	if b, err := json.Marshal(x.prompts); err == nil {
		row.PromptVersions = string(b)
	}
	if b, err := json.Marshal(x.paid); err == nil {
		row.PaidRequests = string(b)
	}
	if b, err := json.Marshal(x.tunnels); err == nil {
		row.Tunnels = string(b)
	}
	switch {
	case fatal != nil:
		log.Printf("apps: run %s: %v", row.ID, fatal)
		row.State, row.Class, row.Reason = store.StateFailed, string(ClassCrash), "the run could not be recorded"
	case x.failClass != "":
		row.State, row.Class, row.Reason = store.StateFailed, string(x.failClass), x.failReason
		if x.failStep != "" {
			row.Reason = "step " + x.failStep + ": " + x.failReason
		}
	default:
		row.State, row.Class, row.Reason = store.StateSucceeded, string(ClassOK), ""
	}
}

// newRunID is 16 lowercase hex from crypto/rand.
func newRunID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("runner: crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

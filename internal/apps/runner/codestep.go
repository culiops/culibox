package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/skillruns"
)

// StepBox is what a code step needs of internal/apps/stepbox. *stepbox.Runner
// is the real one.
type StepBox interface {
	Prepare(stepbox.Spec) (*stepbox.Folder, error)
	Run(context.Context, *stepbox.Folder, stepbox.Step) (stepbox.Result, error)
	Remove(*stepbox.Folder) error
}

// StepStore is what a code step needs of the apps store. *store.Store is the
// real one.
type StepStore interface {
	InsertStep(store.Step) error
	UpdateStep(store.Step) error
	// SetStepPrincipal records the step box's principal id on its row.
	SetStepPrincipal(runID, step string, attempt int, principal string) error
	// ChargeStep settles a step: its charges and the end of its caps in one
	// write, so the boot sweep never charges a settled step again.
	ChargeStep(runID, step string, attempt int, instanceID, month string, trial bool, charges []store.Charge) error
	MonthUSD(instanceID, month string) (float64, error)
	HasLedger(instanceID, source string) (bool, error)
}

const (
	// maxParamEnvBytes is the longest param value handed to a step (the
	// Service already refuses more when the person saves it).
	maxParamEnvBytes = 1024
	// maxCountedRequests bounds one reported paid count before it reaches the
	// ledger, so a step that reports 10^18 cannot overflow the sums.
	maxCountedRequests = 1_000_000
)

var (
	hex16 = regexp.MustCompile(`^[0-9a-f]{16}$`)
	names = regexp.MustCompile(manifest.NamePattern)
)

// CodeExecutor runs code steps: one throwaway box each (stepbox), the state
// copied in and committed only on success, paid-API caps handed in and counted
// back, the outputs moved home through the safe reader.
//
// Concurrency: the store admits one running run per instance, so two steps of
// one instance never overlap. The executor still takes a per-instance lock
// around every state call (CopyIn, Commit), so the calls are serialised even
// if a caller ever runs two steps of one instance at once. state.BeginRun (the
// once-per-run snapshot) is the run loop's call, not made here.
type CodeExecutor struct {
	box    StepBox
	store  StepStore
	egress StepEgress
	broker StepBroker
	repos  func(project, app string) (GitHubRepos, error) // Config.GitHubRepos
	// skillRuns is Config.SkillRuns.
	skillRuns func(ctx context.Context, project string, skills []string) (in skillruns.Input, folder string, err error)
	dataDir   string
	now       func() time.Time
	locks     instanceLocks
}

// NewCodeExecutor returns an executor over a step box runner, the store and
// the egress layer (nil: every step is refused, R23). dataDir is the data
// root; now nil = time.Now.
func NewCodeExecutor(b StepBox, s StepStore, eg StepEgress, dataDir string, now func() time.Time) *CodeExecutor {
	if now == nil {
		now = time.Now
	}
	return &CodeExecutor{box: b, store: s, egress: eg, dataDir: dataDir, now: now}
}

// CodeStep is one code step to run.
type CodeStep struct {
	// Instance is the instance row: its id, params, the sources that are on and
	// the raised ceilings.
	Instance store.Instance
	// App is the app to run (its files and manifest).
	App *catalog.App
	// RunID is the run's id, 16 lowercase hex. The caller made the run row.
	RunID string
	// Step is the manifest step. A migrate command (D12) is a synthetic code
	// step: Kind code, Command = state.migrate, State write, Sources none.
	Step manifest.Step
	// Attempt is 1 for the first try of this step in this run, 2 for the
	// checker's re-run (D9). A later attempt replaces the kept outputs.
	Attempt int
	// PaidSoFar is what earlier steps of this run were charged, by source: the
	// run's request cap is shared across its steps (spec §10.2). The caller adds
	// each CodeResult.Paid to it.
	PaidSoFar map[string]int
	// Charged is the run's one decision, taken before its first step, of which
	// paid sources already had a ledger row (R14): a source not in it gets its
	// backfill cap for the whole run, however many of the run's steps use it.
	// nil (a caller outside a run) reads the ledger now.
	Charged map[string]bool
	// Trial: the step is part of a supervised trial run (plan §8 A2). It
	// never gets the backfill cap (every paid source is capped at its
	// per_run_requests) and its charges never use the backfill up
	// (AddTrialLedger), so the first approved run with a paid charge does.
	Trial bool
	// Hosts is everything the step's box may reach (its egress principal's
	// whole allowlist): the declared hosts of the sources it uses, as the run
	// resolved them against the project. None = no principal, no egress.
	Hosts []string
	// Containment is the run's one containment check (I1); nil checks for
	// this step alone.
	Containment *ContainmentCheck
	// AWS is what the step's broker principal may mint (D4): the
	// connection(s) its sources resolved to and their declared actions. None
	// = no AWS credentials.
	AWS []StepAWS
	// GitHub is what that principal may read on GitHub: the owners its source
	// resolved to. None = no token; with no AWS either, no broker principal.
	GitHub []StepGitHub
	// SkillFolder is the folder of the Host the person confirmed, for a step that
	// takes past skill runs: records read from another one are not handed over.
	SkillFolder string
	// Approval is what the run was claimed under: the broker checks every
	// credential of the step against it.
	Approval broker.StepApproval
}

// CodeResult is how one code step ended.
type CodeResult struct {
	Outcome Outcome
	// Paid is what the step was charged, by source: its own report, or its
	// whole remaining cap when it failed with no readable count (R14).
	Paid map[string]int
	// Stdout is the step's kept stdout, for the caller's log. It is the app's
	// own text: untrusted. The step's stderr is deliberately not returned.
	Stdout []byte
	// CeilingReached: this month's paid-API ceiling is reached, either before
	// the step (a paid source had nothing left, so it did not start) or by its
	// own charge. The run pauses the instance (§8 layer 5).
	CeilingReached bool
	// Uncounted: the step used a paid source and its charge could not be
	// written. Nothing counts it until the next start's sweep charges its
	// caps, so the run pauses the instance now (R14: fail closed).
	Uncounted bool
	// Tunnels is the step principal's allowed tunnels per host, read from the
	// egress audit after its box was removed (D16); nil when it had none.
	Tunnels map[string]int
	// NotLimited: the box got a credential that was not limited to the step's
	// actions.
	NotLimited bool
}

// Run runs one code step and records it. The error is for what the caller must
// treat as fatal for the run (a bad argument, the store failing); the step
// failing is the Outcome. The step's folder is removed before Run returns.
func (e *CodeExecutor) Run(ctx context.Context, cs CodeStep) (CodeResult, error) {
	if cs.Step.Kind != "code" {
		return CodeResult{}, fmt.Errorf("runner: step %q is %q, not a code step", cs.Step.ID, cs.Step.Kind)
	}
	if !hex16.MatchString(cs.RunID) || !names.MatchString(cs.Step.ID) {
		return CodeResult{}, fmt.Errorf("runner: bad run id %q or step id %q", cs.RunID, cs.Step.ID)
	}
	if cs.App == nil || cs.App.Manifest == nil {
		return CodeResult{}, errors.New("runner: no app")
	}
	instDir, err := apps.InstanceDir(e.dataDir, cs.Instance.ID)
	if err != nil {
		return CodeResult{}, err
	}
	if cs.Attempt < 1 {
		cs.Attempt = 1
	}
	now := e.now()
	srcs, ceiling, err := e.paidSources(cs, now)
	choicesErr := err
	if err != nil && !errors.Is(err, errChoices) {
		return CodeResult{}, err
	}
	// The caps go into the row before anything can start (R14): a CuliBox
	// that stops before the step is settled is charged them at its next start
	// (store.MarkOrphansCrashed).
	row := store.Step{RunID: cs.RunID, Step: cs.Step.ID, Attempt: cs.Attempt, State: store.StateRunning, StartedAt: now,
		NotNarrowed: notNarrowed(cs.AWS), PaidCaps: paidCaps(srcs, cs.Trial)}
	if err := e.store.InsertStep(row); err != nil {
		return CodeResult{}, err
	}
	var res CodeResult
	var ledgerErr error
	if choicesErr != nil {
		// Unreadable stored sources never fail open (no source, so no cap):
		// the step crashes before anything starts.
		res.Outcome = Outcome{Class: ClassCrash, Reason: "the choices confirmed for this app could not be read", Err: choicesErr}
	} else {
		res, ledgerErr = e.attempt(ctx, cs, instDir, now, srcs)
	}
	if ledgerErr == nil && len(res.Paid) > 0 && !res.CeilingReached {
		// §8 layer 5: the charge that brings the month to its ceiling pauses
		// the instance now, not when the next run is refused.
		spent, err := e.store.MonthUSD(cs.Instance.ID, now.Format("2006-01"))
		if err != nil {
			log.Printf("apps: reading the month's paid total of %s: %v", cs.Instance.ID, err)
		}
		res.CeilingReached = err != nil || spent >= ceiling-1e-9 // an unreadable total fails closed
	}
	paid := 0
	for _, n := range res.Paid {
		paid += n
	}
	row.State, row.Class, row.Reason = store.StateFailed, string(res.Outcome.Class), res.Outcome.Reason
	if res.Outcome.OK() {
		row.State = store.StateSucceeded
	}
	row.PaidRequests, row.EndedAt = paid, e.now()
	// Until here the row said what the step may get, for a CuliBox that stops
	// meanwhile; now it says what it got.
	row.NotNarrowed = res.NotLimited
	// From the broker's own error: the reason beside it can hold any text of the app.
	var ne *broker.NarrowingError
	if errors.As(res.Outcome.Err, &ne) {
		row.NoLimit = store.NoLimit{Connection: ne.Connection, Code: ne.Code, Lost: ne.Lost}
	}
	res.Uncounted = ledgerErr != nil
	if err := e.store.UpdateStep(row); err != nil && ledgerErr == nil {
		ledgerErr = err
	}
	return res, ledgerErr
}

// paidSource is one paid API a step may use: the source's name, its price and
// the request cap this step starts with.
type paidSource struct {
	name  string
	price float64
	cap   int
	// monthLeft is the requests this month's ceiling still allows; 0 means
	// the ceiling, not the run's cap, is what stops the step.
	monthLeft int
}

// paidCaps is what the step row keeps of its paid sources; nil with none.
func paidCaps(srcs []paidSource, trial bool) *store.PaidCaps {
	if len(srcs) == 0 {
		return nil
	}
	c := &store.PaidCaps{Trial: trial}
	for _, s := range srcs {
		c.Sources = append(c.Sources, store.PaidCap{Source: s.name, Cap: s.cap, USDPerRequest: s.price})
	}
	return c
}

// paidSources works out which paid sources the step gets and each one's cap
// (R14): the run's cap (backfill while the source has no ledger row, else per_run_requests) less
// what earlier steps were charged, or the month's remainder divided by the
// price, whichever is smaller. The month's ceiling is the total of the on
// sources' per_month_usd, or this month's raised ceiling; the spend is the
// ledger's total, which is what the ceiling is checked against everywhere.
func (e *CodeExecutor) paidSources(cs CodeStep, now time.Time) ([]paidSource, float64, error) {
	m := cs.App.Manifest
	var on []string
	if err := json.Unmarshal([]byte(cs.Instance.SourcesOn), &on); err != nil {
		return nil, 0, fmt.Errorf("%w: sources on: %v", errChoices, err)
	}
	want := stepSources(cs.Step, on)
	sort.Strings(want)
	month := now.Format("2006-01")
	_, ceiling := apps.MonthCeiling(m, on, cs.Instance.CeilingOverride, month)

	var out []paidSource
	var spent float64
	haveSpent := false
	seen := map[string]bool{}
	for _, n := range want {
		pa := m.Sources[n].PaidAPI
		if pa == nil || seen[n] || !(pa.USDPerRequest > 0) {
			continue
		}
		seen[n] = true
		if !haveSpent {
			var err error
			if spent, err = e.store.MonthUSD(cs.Instance.ID, month); err != nil {
				return nil, 0, err
			}
			haveSpent = true
		}
		// A source with no ledger row is on its first paid run (R14): its cap
		// is the backfill until a request of it has been paid for. The run
		// decides it once (Charged), so all its steps share one cap.
		charged, decided := cs.Charged[n]
		if cs.Trial {
			charged, decided = true, true
		}
		if !decided && cs.Charged == nil {
			var err error
			if charged, err = e.store.HasLedger(cs.Instance.ID, n); err != nil {
				return nil, 0, err
			}
		}
		runCap := pa.PerRunRequests
		if !charged {
			runCap = pa.BackfillRequests
		}
		runLeft := max(runCap-cs.PaidSoFar[n], 0)
		monthLeft := max(int(math.Floor((ceiling-spent)/pa.USDPerRequest+1e-6)), 0)
		out = append(out, paidSource{name: n, price: pa.USDPerRequest, cap: min(runLeft, monthLeft), monthLeft: monthLeft})
	}
	return out, ceiling, nil
}

// envName makes a source or param name into its env spelling.
func envName(s string) string { return strings.ToUpper(strings.ReplaceAll(s, "-", "_")) }

// stepEnv is the step's env: APP_PARAM_<NAME> per param (but not of type skills) and
// APP_PAID_<SOURCE>_PER_RUN per paid source. Two sources whose names spell the
// same env name share the smaller cap.
func stepEnv(params string, declared map[string]manifest.Param, srcs []paidSource) ([]string, error) {
	dec := json.NewDecoder(strings.NewReader(params))
	dec.UseNumber()
	have := map[string]any{}
	if strings.TrimSpace(params) != "" {
		if err := dec.Decode(&have); err != nil {
			return nil, errors.New("the app's settings could not be read")
		}
	}
	var env []string
	keys := make([]string, 0, len(have))
	for k := range have {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		// Only what the app declared: the stored row is data, not a way to add env.
		// (The manifest check keeps two declared names from spelling one env name.)
		p, ok := declared[k]
		if !ok || !names.MatchString(k) {
			return nil, errors.New("a stored setting is not one the app declares")
		}
		// The picked skills are not put in the environment: a list of up to 500
		// names is no env value, and the step reads them from
		// in/_skill_runs/index.json.
		if p.Type == manifest.ParamSkills {
			continue
		}
		var v string
		switch x := have[k].(type) {
		case string:
			v = x
		case json.Number:
			v = x.String()
		case bool:
			v = strconv.FormatBool(x)
		default:
			continue
		}
		if len(v) > maxParamEnvBytes || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return nil, errors.New("a setting has a value that cannot be passed to a step")
		}
		env = append(env, "APP_PARAM_"+envName(k)+"="+v)
	}
	caps := map[string]int{}
	var order []string
	for _, s := range srcs {
		n := "APP_PAID_" + envName(s.name) + "_PER_RUN"
		if c, ok := caps[n]; !ok {
			order = append(order, n)
			caps[n] = s.cap
		} else {
			caps[n] = min(c, s.cap)
		}
	}
	for _, n := range order {
		env = append(env, n+"="+strconv.Itoa(caps[n]))
	}
	return env, nil
}

// attempt does the work of one step. A returned error is the store failing to
// take the paid charge; it is reported after the step row is closed.
func (e *CodeExecutor) attempt(ctx context.Context, cs CodeStep, instDir string, now time.Time, srcs []paidSource) (CodeResult, error) {
	crash := func(reason string, err error) (CodeResult, error) {
		return CodeResult{Outcome: Outcome{Class: ClassCrash, Reason: reason, Err: err}}, nil
	}
	// Whatever an earlier attempt of this step kept (declared files and
	// output.json) goes first, before anything can fail: an attempt that fails
	// at any point, even before its box runs, leaves nothing of an earlier one.
	if err := e.clearKept(instDir, cs, true); err != nil {
		return crash("the step's earlier outputs could not be cleared", err)
	}
	// A paid source with nothing left: the step never starts (no folder, no
	// box, no charge), so it cannot spend past a cap it was handed as 0.
	for _, s := range srcs {
		if s.cap > 0 {
			continue
		}
		if s.monthLeft <= 0 {
			return CodeResult{Outcome: Outcome{Class: ClassBudgetHit,
				Reason: "this month's paid-API ceiling is reached, so the step did not start"}, CeilingReached: true}, nil
		}
		return CodeResult{Outcome: Outcome{Class: ClassBudgetHit,
			Reason: "the run's paid-request cap is used up, so the step did not start"}}, nil
	}
	env, err := stepEnv(cs.Instance.Params, cs.App.Manifest.Params, srcs)
	if err != nil {
		return crash(err.Error(), nil)
	}
	env = append(env, "APP_RUN_ID="+cs.RunID)
	argv, err := stepbox.CommandArgv(cs.Step.Command)
	if err != nil {
		return crash("the step's command could not be built", err)
	}
	inputs, err := e.inputs(instDir, cs.RunID, cs.App.Manifest, cs.Step.Inputs)
	if err != nil {
		return crash("an earlier step's outputs could not be read", err)
	}
	// The run's feedback snapshot, for every code step but the migration: the
	// migration runs on the old state and must not depend on answers.
	if cs.Step.ID != manifest.MigrateStepID {
		fb, ok, err := feedbackInput(instDir, cs.RunID)
		if err != nil {
			return crash("the run's feedback could not be read", err)
		}
		if ok {
			inputs[stepbox.FeedbackInput] = fb
		}
	}
	if repos, ok, err := e.reposInput(cs); err != nil {
		return crash(reasonReposUnread, err)
	} else if ok {
		inputs[stepbox.GitHubInput] = repos
	}
	switch past, ok, err := e.skillRunsInput(ctx, cs); {
	case errors.Is(err, errStoredSkills):
		return crash("the app's settings could not be read", nil)
	case errors.Is(err, errRunsStopped):
		return crash("CuliBox stopped", ctx.Err())
	case errors.Is(err, errOtherFolder):
		return CodeResult{Outcome: Outcome{Class: ClassNeedUnmet, Reason: apps.ReasonProjectChanged}}, nil
	case err != nil:
		// The class only goes to the log: an error here can name files.
		return crash(reasonRunsUnread, errors.New(SkillRunsErrClass(err)))
	case ok:
		inputs[stepbox.SkillRunsInput] = past
	}
	usesState := cs.Step.State == "read" || cs.Step.State == "write"
	folder, err := e.box.Prepare(stepbox.Spec{
		RunID: cs.RunID, StepID: cs.Step.ID, AppInstance: cs.Instance.ID,
		App: cs.App.Files(), Inputs: inputs, State: usesState,
	})
	if err != nil {
		return crash("the step's folder could not be made", err)
	}
	defer func() {
		if err := e.box.Remove(folder); err != nil {
			log.Printf("apps: removing the step folder of %s/%s: %v", cs.RunID, cs.Step.ID, err)
		}
	}()
	if usesState {
		unlock := e.locks.lock(cs.Instance.ID)
		err := state.CopyIn(instDir, folder.Base(), folder.StateRel())
		unlock()
		if err != nil {
			return crash("the step's copy of the state could not be made", err)
		}
	}

	var timeout time.Duration
	if cs.Step.Limits.Minutes > 0 {
		timeout = time.Duration(cs.Step.Limits.Minutes) * time.Minute
	}
	// Its own principal, bound to the box's name before the box runs (D2).
	sn, refused, ok := e.openNet(ctx, cs.Hosts, timeout, cs.Containment)
	if !ok {
		return CodeResult{Outcome: refused}, nil // nothing ran, so nothing is charged
	}
	// The row names the principal before anything can use it (F1 review m4):
	// the run's minted credentials are the broker rows of these sessions.
	if err := e.store.SetStepPrincipal(cs.RunID, cs.Step.ID, cs.Attempt, principalID(sn.name)); err != nil {
		e.closeNet(ctx, sn)
		return crash("the step could not be recorded", err)
	}
	// And its own broker principal when it uses AWS or GitHub, bound to the same
	// name (D4). From here on runBox ends it.
	ba, brokerID, refused, ok := e.openBroker(cs, sn.name, timeout)
	if !ok {
		e.closeNet(ctx, sn)
		return CodeResult{Outcome: refused}, nil // nothing ran, so nothing is charged
	}
	res, creds, runErr := e.runBox(ctx, folder, stepbox.Step{Network: sn.network, EgressDir: sn.dir, Name: sn.name, Argv: argv, Env: env, Egress: sn.env,
		Broker: ba, Timeout: timeout}, brokerID)
	// The box is gone once Run returns (docker run --rm, or removed by name).
	tunnels := e.closeNet(ctx, sn)
	if runErr != nil {
		// Refused before any box started: nothing ran, so nothing is charged.
		if errors.Is(runErr, stepbox.ErrNoNetwork) {
			return CodeResult{Outcome: Outcome{Class: ClassNeedUnmet, Reason: reasonNoBoxLayer, Err: runErr}}, nil
		}
		if errors.Is(runErr, stepbox.ErrBusy) {
			return crash(stepbox.ErrBusy.Error(), runErr)
		}
		return crash("the step could not be started", runErr)
	}

	stepRel := filepath.Dir(folder.StateRel())
	var out OutFiles
	var real *stepOut
	if real, err = openStepOut(folder.Base(), stepRel); err != nil {
		out = unreadableOut{err}
	} else {
		defer real.Close()
		out = real
	}

	var o Outcome
	switch {
	case res.Fail == stepbox.FailTimeout:
		o = ClassifyCode(res.ExitCode, true, cs.Step.Files, out)
	case res.Fail == stepbox.FailCrash:
		o = Outcome{Class: ClassCrash, Reason: res.Reason, Err: res.Err}
	default:
		o = ClassifyCode(res.ExitCode, false, cs.Step.Files, out)
	}
	result := CodeResult{Outcome: o, Stdout: res.Stdout, Tunnels: tunnels, NotLimited: creds.notLimited}

	var ledgerErr error
	if res.NeverStarted {
		// No box ran (CuliBox stopped before the docker CLI started): the step
		// did nothing, so nothing is charged, not even the cap a crash
		// without a count costs. A step that ran and has no count still is.
		result.Outcome = Outcome{Class: ClassCrash, Reason: "CuliBox stopped", Err: res.Err}
		if !res.Stopped {
			result.Outcome.Reason = "the step could not be started"
		}
	} else {
		result.Paid, result.Outcome, ledgerErr = e.settlePaid(cs, now, srcs, out, result.Outcome)
		// A step CuliBox itself stopped (res.Stopped, or the run's context
		// cancelled) is not a refused answer (R19): it keeps its own class even
		// with a connection signed out, or a credential the approval refused.
		if ledgerErr == nil && !res.Stopped && ctx.Err() == nil {
			result.Outcome = signedOutOutcome(refusedOutcome(result.Outcome, creds.refused, cs.Approval.Ends), creds.signedOut)
		}
	}
	if ledgerErr != nil {
		// The step row ends with this reason and its caps still set, which is
		// what the next start's sweep charges (store.ReasonPaidUncounted).
		result.Outcome = Outcome{Class: ClassCrash, Reason: store.ReasonPaidUncounted, Err: ledgerErr}
	}

	// Success keeps every declared file and output.json (the attempt started
	// with none). A failed step keeps only output.json (the log and the
	// checker's message need it), so a partial report never reaches Export.
	if real != nil {
		files := cs.Step.Files
		if !result.Outcome.OK() {
			files = nil
		}
		if err := e.keep(real, instDir, cs.RunID, cs.Step.ID, keptNames(files)); err != nil && result.Outcome.OK() {
			result.Outcome = Outcome{Class: ClassCrash, Reason: "an output file could not be saved", Err: err}
			// Some declared files may already be copied: a crashed step keeps none.
			if err := e.clearKept(instDir, cs, false); err != nil {
				log.Printf("apps: removing the kept files of %s/%s: %v", cs.RunID, cs.Step.ID, err)
			}
		}
	}

	if result.Outcome.OK() && cs.Step.State == "write" {
		unlock := e.locks.lock(cs.Instance.ID)
		err := state.Commit(instDir, folder.Base(), folder.StateRel())
		unlock()
		switch {
		case errors.Is(err, state.ErrTooLarge):
			result.Outcome = Outcome{Class: ClassCrash, Reason: "state too large", Err: err}
		case errors.Is(err, state.ErrCorrupt):
			result.Outcome = Outcome{Class: ClassCrash, Reason: "the step left a damaged state file", Err: err}
		case err != nil:
			result.Outcome = Outcome{Class: ClassCrash, Reason: "the step's state file could not be saved", Err: err}
		}
		if !result.Outcome.OK() {
			// The step is a crash now: its declared files were kept before the
			// commit and must not outlive it.
			if err := e.clearKept(instDir, cs, false); err != nil {
				log.Printf("apps: removing the kept files of %s/%s: %v", cs.RunID, cs.Step.ID, err)
			}
		}
	}
	return result, ledgerErr
}

// inputs gives each declared input's kept outputs from the run folder: its
// output.json and its declared files, nothing else (an agent step's replay
// files and earlier attempts are the engine's, not an input). A step that left
// no folder (its `when` was false) is absent, so its dependants see no input
// from it (D10).
func (e *CodeExecutor) inputs(instDir, runID string, m *manifest.Manifest, deps []string) (map[string]fs.FS, error) {
	in := map[string]fs.FS{}
	for _, dep := range deps {
		p := filepath.Join(instDir, "runs", runID, dep)
		st, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("%s is not a folder", dep)
		}
		var files []string
		for _, s := range m.Steps {
			if s.ID == dep {
				files = s.Files
			}
		}
		in[dep] = newKeptFS(os.DirFS(p), keptNames(files))
	}
	return in, nil
}

// keptFS shows only the named files of a folder (slash paths) and the folders
// on their way. Anything else is not there.
type keptFS struct {
	fsys  fs.FS
	files map[string]bool
	dirs  map[string]bool
}

func newKeptFS(fsys fs.FS, names []string) keptFS {
	k := keptFS{fsys: fsys, files: map[string]bool{}, dirs: map[string]bool{".": true}}
	for _, n := range names {
		n = filepath.ToSlash(n)
		k.files[n] = true
		for d := path.Dir(n); d != "."; d = path.Dir(d) {
			k.dirs[d] = true
		}
	}
	return k
}

func (k keptFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) || !(k.files[name] || k.dirs[name]) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return k.fsys.Open(name)
}

func (k keptFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) || !k.dirs[name] {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	ents, err := fs.ReadDir(k.fsys, name)
	if err != nil {
		return nil, err
	}
	out := ents[:0]
	for _, e := range ents {
		child := path.Join(name, e.Name())
		if k.files[child] || k.dirs[child] {
			out = append(out, e)
		}
	}
	return out, nil
}

// settlePaid reads the step's own paid count and charges the ledger (R14).
// Per source: a readable count is charged as reported; no readable count on a
// step that did not end ok charges the whole cap it started with (a crash must
// not undercount); a count above the cap is budget_hit; a malformed count on a
// step that otherwise succeeded fails closed the same way. An absent count on
// a success is 0. The count is the app's own: the proxy cannot see requests
// (D16).
func (e *CodeExecutor) settlePaid(cs CodeStep, now time.Time, srcs []paidSource, out OutFiles, o Outcome) (map[string]int, Outcome, error) {
	if len(srcs) == 0 {
		return nil, o, nil
	}
	counts, bad := readPaid(out, srcs)
	paid := map[string]int{}
	failed := !o.OK()
	var over *paidSource
	var overN int
	for i, s := range srcs {
		n, have := counts[s.name]
		switch {
		case have:
		case failed || bad[s.name]:
			n = s.cap
			if !failed {
				o = Outcome{Class: ClassCrash, Reason: "the step's paid-request count could not be read"}
				failed = true
			}
		}
		n = min(n, maxCountedRequests)
		if n > s.cap && over == nil {
			over, overN = &srcs[i], n
		}
		if n > 0 {
			paid[s.name] = n
		}
	}
	if over != nil {
		o = Outcome{Class: ClassBudgetHit, Reason: fmt.Sprintf("the step reported %d paid requests, over its cap of %d", overN, over.cap)}
	}
	// Only a paid request makes a ledger row: a step that reported 0 leaves
	// the source's backfill as it was (R14, round 2 ruling). A failed step
	// with no readable count was charged its whole cap above. The step's caps
	// end in the same write (even with nothing charged), so the boot sweep
	// never charges it again; a trial's go to the trial ledger.
	var charges []store.Charge
	for _, s := range srcs {
		if n := paid[s.name]; n > 0 {
			charges = append(charges, store.Charge{Source: s.name, Requests: n, USD: float64(n) * s.price})
		}
	}
	err := e.store.ChargeStep(cs.RunID, cs.Step.ID, cs.Attempt, cs.Instance.ID, now.Format("2006-01"), cs.Trial, charges)
	return paid, o, err
}

// readPaid parses out/output.json's {"paid": {"<source>": N}}. counts holds
// every source with a valid count (an integer from 0); bad names the sources
// whose count is there but unreadable, or all of them when the file or the
// paid object is. A file that is missing, or has no paid key, is not bad: the
// step just reported nothing.
func readPaid(out OutFiles, srcs []paidSource) (counts map[string]int, bad map[string]bool) {
	counts, bad = map[string]int{}, map[string]bool{}
	markAll := func() {
		for _, s := range srcs {
			bad[s.name] = true
		}
	}
	b, err := out.Read("output.json", MaxOutputJSON)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return
	case err != nil:
		markAll()
		return
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(b, &doc); err != nil {
		markAll()
		return
	}
	raw, ok := doc["paid"]
	if !ok {
		return
	}
	var paid map[string]json.RawMessage
	if err := json.Unmarshal(raw, &paid); err != nil || paid == nil {
		markAll()
		return
	}
	for _, s := range srcs {
		v, ok := paid[s.name]
		if !ok {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(v))
		dec.UseNumber()
		var num json.Number
		n, perr := int64(0), dec.Decode(&num)
		if perr == nil {
			n, perr = strconv.ParseInt(num.String(), 10, 64)
		}
		if perr != nil || n < 0 {
			bad[s.name] = true
			continue
		}
		counts[s.name] = int(min(n, maxCountedRequests))
	}
	return
}

// keep copies the named files (output.json and the declared files, keptNames)
// from out/ into <instance>/runs/<run>/<step>/ through the safe reader, as new
// 0600 files in a folder only CuliBox writes: never a rename of anything the
// box could write (R11). It is where state.Export reads report.md and
// report.json. The caller has cleared the step's earlier files (clearKept).
// Every name is re-checked (clean, relative, inside out/). A declared file that
// is not there is an error; output.json is optional.
func (e *CodeExecutor) keep(out *stepOut, instDir, runID, stepID string, list []string) error {
	if err := os.MkdirAll(instDir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(instDir)
	if err != nil {
		return err
	}
	defer root.Close()
	rel := filepath.Join("runs", runID, stepID)
	if err := root.MkdirAll(rel, 0o700); err != nil {
		return err
	}
	for _, name := range list {
		if err := checkOutName(name); err != nil {
			return err
		}
	}
	for _, name := range list {
		max := MaxDeclaredFile
		if name == "output.json" {
			max = MaxOutputJSON
		}
		if keepHook != nil {
			keepHook(name)
		}
		src, err := out.open(name, int64(max))
		if errors.Is(err, fs.ErrNotExist) && name == "output.json" {
			continue
		}
		if err != nil {
			return fmt.Errorf("keeping %s: %w", name, err)
		}
		err = copyKept(root, filepath.Join(rel, name), src, int64(max))
		src.Close()
		if err != nil {
			return fmt.Errorf("keeping %s: %w", name, err)
		}
	}
	return nil
}

// keepHook, when set by a test, runs in keep before each file is opened, where
// the box (or the macOS VM) could still change out/.
var keepHook func(name string)

// keptNames is output.json and the declared files, each once, in order.
func keptNames(files []string) []string {
	list := []string{"output.json"}
	seen := map[string]bool{"output.json": true}
	for _, f := range files {
		if !seen[f] {
			seen[f] = true
			list = append(list, f)
		}
	}
	return list
}

// clearKept removes this step's kept declared files from the run folder, and
// output.json too when withOutput is set. A file that is not there is fine.
func (e *CodeExecutor) clearKept(instDir string, cs CodeStep, withOutput bool) error {
	names := cs.Step.Files
	if withOutput {
		names = keptNames(cs.Step.Files)
	}
	return clearNames(instDir, cs.RunID, cs.Step.ID, names)
}

// clearNames removes the named files from runs/<run>/<step>/. A file that is
// not there is fine.
func clearNames(instDir, runID, stepID string, names []string) error {
	root, err := os.OpenRoot(instDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	rel := filepath.Join("runs", runID, stepID)
	for _, name := range names {
		if err := checkOutName(name); err != nil {
			return err
		}
		if err := root.Remove(filepath.Join(rel, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// copyKept writes src to a new 0600 file at rel in root, at most max bytes (a
// file can grow after the size check); a partial or over-cap copy is removed.
func copyKept(root *os.Root, rel string, src io.Reader, max int64) error {
	if dir := filepath.Dir(rel); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	dst, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(dst, io.LimitReader(src, max+1))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > max {
		err = ErrOutputTooLarge
	}
	if err != nil {
		root.Remove(rel)
	}
	return err
}

// instanceLocks is a lock per instance id. An entry lives only while someone
// holds or waits for it, so the table does not grow with instances.
type instanceLocks struct {
	mu sync.Mutex
	m  map[string]*instanceLock
}

type instanceLock struct {
	mu   sync.Mutex
	refs int
}

// lock takes the instance's lock and returns the function that releases it.
func (l *instanceLocks) lock(id string) func() {
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]*instanceLock{}
	}
	e := l.m[id]
	if e == nil {
		e = &instanceLock{}
		l.m[id] = e
	}
	e.refs++
	l.mu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		l.mu.Lock()
		if e.refs--; e.refs == 0 {
			delete(l.m, id)
		}
		l.mu.Unlock()
	}
}

// size is the number of live entries, for the test.
func (l *instanceLocks) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.m)
}

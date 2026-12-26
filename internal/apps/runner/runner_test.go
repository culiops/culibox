package runner

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// player plays one step of the fixture app in its prepared folder.
type player func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error)

// countingBox is the fake step box of the run tests: real folders (Prepare,
// Remove, RemoveRun of a stepbox.Runner), the step played by the rig, and a
// count of folders made and removed.
type countingBox struct {
	*fakeBox
	mu       sync.Mutex
	prepared []string
	removed  []string
	runsGone []string
	// onRemove runs before a step folder is removed: the step's outputs are
	// kept by then.
	onRemove func(f *stepbox.Folder)
}

func (b *countingBox) Prepare(s stepbox.Spec) (*stepbox.Folder, error) {
	f, err := b.fakeBox.Prepare(s)
	if err == nil {
		b.mu.Lock()
		b.prepared = append(b.prepared, s.StepID)
		b.mu.Unlock()
	}
	return f, err
}

func (b *countingBox) Remove(f *stepbox.Folder) error {
	b.mu.Lock()
	b.removed = append(b.removed, filepath.Base(f.Dir()))
	hook := b.onRemove
	b.mu.Unlock()
	if hook != nil {
		hook(f)
	}
	return b.fakeBox.Remove(f)
}

func (b *countingBox) RemoveRun(runID string) error {
	b.mu.Lock()
	b.runsGone = append(b.runsGone, runID)
	b.mu.Unlock()
	return b.fakeBox.RemoveRun(runID)
}

type fakeRecorder struct {
	mu   sync.Mutex
	rows []broker.CredEvent
}

func (f *fakeRecorder) RecordCred(e broker.CredEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, e)
	return nil
}

type runRig struct {
	t       *testing.T
	data    string
	inst    string // instance folder
	st      *store.Store
	box     *countingBox
	eg      *fakeEgress
	br      *fakeBroker
	auth    *fakeAuth
	audit   *fakeRecorder
	app     *catalog.App
	runner  *Runner
	svc     *apps.Service // the approvals: the real service over the same store
	askErr  error         // what asking the real broker's approvals fails with (rigApprovals)
	now     time.Time
	mu      sync.Mutex
	project needs.Project
	play    map[string]player
	calls   []string            // step ids in the order the box ran them
	stdins  map[string][]string // agent prompts per step, per attempt
	envs    map[string][]map[string]string
	sawIn   map[string][]string // what a step found under in/, per attempt
}

func newRunRig(t *testing.T) *runRig {
	t.Helper()
	data := t.TempDir()
	sb, err := stepbox.New(stepbox.Options{Docker: nopDocker{}, Image: "culibox-test", Instance: "dev", DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(data, "apps"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(data, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	app, ok := catalog.New(os.DirFS("../catalog/testdata")).Get("fixture")
	if !ok {
		t.Fatal("the fixture app did not load")
	}
	r := &runRig{
		t: t, data: data, inst: filepath.Join(data, "apps", testInst), st: st, app: app,
		now:   time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
		auth:  &fakeAuth{env: []string{"CLAUDE_CODE_OAUTH_TOKEN=" + testToken}},
		audit: &fakeRecorder{},
		project: needs.Project{
			AWSConnections:  []needs.AWSConn{{Name: "main", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1"}},
			AccountHasToken: true,
			EffectiveEgress: needs.Egress{Open: true},
		},
		stdins: map[string][]string{},
		envs:   map[string][]map[string]string{},
		sawIn:  map[string][]string{},
	}
	in := store.Instance{
		ID: testInst, Project: "demo", App: "fixture", Version: app.Version, StateVersion: app.Version,
		Enabled: true, ConfirmedNeeds: "{}", NeedsHash: "h",
		Params: `{"window_days":30}`, Picks: `{"demo":"main"}`, SourcesOn: `["demo"]`, ScheduleHHMM: "07:00",
	}
	if err := st.InsertInstance(in); err != nil {
		t.Fatal(err)
	}
	r.box = &countingBox{fakeBox: &fakeBox{Runner: sb}}
	r.box.run = r.dispatch
	r.play = map[string]player{
		"migrate": func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "migrate")
			return stepbox.Result{}, nil
		},
		"collect": r.collectWith(`{"count":3,"paid":{"demo":3}}`),
		"think": func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{Stdout: []byte(stream(sessionOf(s), goodOutput, 0.25))}, nil
		},
		"check":  r.verdicts(`{"check":"pass","message":""}`),
		"report": r.reportPlayer(),
	}
	r.eg = newFakeEgress()
	r.br = newFakeBroker()
	r.runner = New(Config{
		Box: r.box, Store: st, Auth: r.auth, Egress: r.eg, Broker: r.br, Audit: r.audit, DataDir: data,
		App: func(name string) (*catalog.App, bool) {
			if name != app.Manifest.App {
				return nil, false
			}
			return app, true
		},
		Project: func(name string) (needs.Project, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if name != "demo" {
				return needs.Project{}, apps.ErrNoProject
			}
			p := r.project
			p.AWSConnections = slices.Clone(p.AWSConnections)
			for i, c := range p.AWSConnections {
				if c.Identity == "" {
					p.AWSConnections[i].Identity = testRole
					if c.Kind == needs.KindSSODirect {
						p.AWSConnections[i].Identity = "AWSReservedSSO_ReadOnly"
					}
				}
			}
			return p, nil
		},
		Now: func() time.Time { return r.clock() },
		// The closure asks the service of the test, as cmd/culibox wires it.
		BeforeStep: func(a broker.StepApproval) error { return r.svc.BeforeStep(a) },
		GitHubRepos: func(project, app string) (GitHubRepos, error) {
			return GitHubRepos{Covered: []CoveredRepo{{Repo: "acme/shop-web"}}}, nil
		},
	})
	st.SetClock(r.clock)
	r.svc = apps.New(apps.Config{Store: st, DataDir: data, Audit: &fakeRecorder{}, Project: r.runner.cfg.Project, Now: r.clock})
	r.confirm()
	return r
}

// testRole is the role the test project's connection assumes.
const testRole = "arn:aws:iam::123456789012:role/agentbox-agent"

func (r *runRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

// at moves the clock of the runner, the service and the store.
func (r *runRig) at(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = now
}

// dispatch plays the step the folder is for, and notes what it saw.
func (r *runRig) dispatch(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
	id := filepath.Base(f.Dir())
	var stdin string
	if s.Stdin != nil {
		b := new(bytes.Buffer)
		b.ReadFrom(s.Stdin)
		stdin = b.String()
		s.Stdin = strings.NewReader(stdin)
	}
	in := walk(r.t, filepath.Join(f.Dir(), "in"))
	r.mu.Lock()
	r.calls = append(r.calls, id)
	r.stdins[id] = append(r.stdins[id], stdin)
	r.envs[id] = append(r.envs[id], envOf(s))
	r.sawIn[id] = append(r.sawIn[id], strings.Join(in, ","))
	p := r.play[id]
	r.mu.Unlock()
	if p == nil {
		r.t.Errorf("no player for step %s", id)
		return stepbox.Result{ExitCode: 1}, nil
	}
	return p(f, s)
}

func (r *runRig) out(f *stepbox.Folder, name, content string) {
	r.t.Helper()
	p := filepath.Join(f.OutDir(), name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// collectWith is the collect step writing its state marker and this output.
func (r *runRig) collectWith(output string) player {
	return func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		writeDB(r.t, filepath.Join(f.Dir(), "state", "state.db"), "collect")
		r.out(f, "output.json", output)
		return stepbox.Result{}, nil
	}
}

// verdicts is a checker that gives these verdicts in turn, the last one
// again after that.
func (r *runRig) verdicts(list ...string) player {
	n := 0
	return func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		v := list[min(n, len(list)-1)]
		n++
		r.out(f, "output.json", v)
		return stepbox.Result{}, nil
	}
}

// reportPlayer writes the report, saying whether the agent's answer was in.
func (r *runRig) reportPlayer() player {
	return func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		headline := "analysis failed its checks"
		if b, err := os.ReadFile(filepath.Join(f.Dir(), "in", "think", "output.json")); err == nil {
			var doc struct{ Headline string }
			json.Unmarshal(b, &doc)
			headline = doc.Headline
		}
		r.out(f, "report.md", "# Fixture report\n\n"+headline+"\n")
		r.out(f, "report.json", `{"readings":3}`)
		return stepbox.Result{}, nil
	}
}

// confirm stores, as the person's confirm does, the NeedsHash of what the
// project gives the instance's stored picks and acceptances now, and ends a
// need_reconfirm pause.
func (r *runRig) confirm() {
	r.t.Helper()
	in := r.instance()
	var picks, acks map[string]string
	if err := json.Unmarshal([]byte(in.Picks), &picks); err != nil {
		r.t.Fatal(err)
	}
	if in.Acks != "" {
		if err := json.Unmarshal([]byte(in.Acks), &acks); err != nil {
			r.t.Fatal(err)
		}
	}
	r.mu.Lock()
	p := r.project
	r.mu.Unlock()
	res, err := needs.ResolveAcked(r.app.Manifest, p, picks, acks)
	if err != nil {
		r.t.Fatal(err)
	}
	m, err := json.Marshal(r.app.Manifest)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.SetConfirmed(testInst, store.Confirmed{Version: in.Version, ConfirmedNeeds: string(m),
		NeedsHash: res.NeedsHash, Params: in.Params, Picks: in.Picks, SourcesOn: in.SourcesOn, Acks: in.Acks,
		ClearPaused: apps.PausedNeedReconfirm}); err != nil {
		r.t.Fatal(err)
	}
	// The person approves what they confirmed (E5): most tests run "now".
	r.approve()
}

func (r *runRig) setProject(fn func(p *needs.Project)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(&r.project)
}

func (r *runRig) callsOf(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if c == id {
			n++
		}
	}
	return n
}

// runNow runs the instance once and fails the test on a run error.
func (r *runRig) runNow() store.Run {
	r.t.Helper()
	row, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "now"})
	if err != nil {
		r.t.Fatalf("Run: %v", err)
	}
	return row
}

func (r *runRig) stored(id string) store.Run {
	r.t.Helper()
	row, err := r.st.GetRun(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return row
}

// steps is the run's step rows by step id, every attempt in order.
func (r *runRig) steps(runID string) map[string][]store.Step {
	r.t.Helper()
	rows, err := r.st.ListSteps(runID)
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string][]store.Step{}
	for _, s := range rows {
		out[s.Step] = append(out[s.Step], s)
	}
	return out
}

func (r *runRig) instance() store.Instance {
	r.t.Helper()
	in, err := r.st.GetInstance(testInst)
	if err != nil {
		r.t.Fatal(err)
	}
	return in
}

func (r *runRig) kept(runID, step, name string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(r.inst, "runs", runID, step, name))
	return string(b), err == nil
}

func wantRun(t *testing.T, row store.Run, state string, class Class) {
	t.Helper()
	if row.State != state || row.Class != string(class) {
		t.Fatalf("run %s/%s (%s), want %s/%s", row.State, row.Class, row.Reason, state, class)
	}
	if row.EndedAt.IsZero() && state != store.StateRunning {
		t.Fatal("the run has no end time")
	}
}

func wantStep(t *testing.T, rows []store.Step, state string, class Class, reason string) {
	t.Helper()
	if len(rows) == 0 {
		t.Fatalf("no step row, want %s/%s", state, class)
	}
	last := rows[len(rows)-1]
	if last.State != state || last.Class != string(class) || !strings.Contains(last.Reason, reason) {
		t.Fatalf("step %s %s/%s (%q), want %s/%s with %q", last.Step, last.State, last.Class, last.Reason, state, class, reason)
	}
}

// §8 layer 6: the claim is in the store before the first step starts. A crash
// after it leaves a running run that blocks a second one; the boot sweep
// marks it failed/crash, and it is never run again.
func TestRunClaimWrittenBeforeFirstStep(t *testing.T) {
	r := newRunRig(t)
	var claimed store.Run
	var seenID string
	r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		seenID = filepath.Base(filepath.Dir(f.Dir()))
		runs, _ := r.st.ListRuns(testInst, 0)
		if len(runs) == 1 {
			claimed = runs[0]
		}
		runtime.Goexit() // CuliBox dies in the middle of the first step
		return stepbox.Result{}, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "schedule", Slot: r.now})
	}()
	<-done
	if claimed.ID == "" || claimed.ID != seenID || claimed.State != store.StateRunning || claimed.StartedAt.IsZero() {
		t.Fatalf("the first step saw %+v (folder of run %q), want the running claim", claimed, seenID)
	}
	if !hex16.MatchString(claimed.ID) || claimed.Trigger != "schedule" || claimed.AppVersion != "1.0.0" {
		t.Fatalf("claim %+v", claimed)
	}
	if got := r.stored(claimed.ID); got.State != store.StateRunning {
		t.Fatalf("after the crash the claim is %s, want running", got.State)
	}
	// The claim holds: a second run cannot start over the crashed one.
	if _, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "now"}); !errors.Is(err, store.ErrBusy) {
		t.Fatalf("second run: %v, want ErrBusy", err)
	}
	// Next start: the boot sweep marks it failed/crash.
	if n, err := r.st.MarkOrphansCrashed(r.now); err != nil || n != 1 {
		t.Fatalf("MarkOrphansCrashed: %d, %v", n, err)
	}
	got := r.stored(claimed.ID)
	wantRun(t, got, store.StateFailed, ClassCrash)

	// A new run is a new run: the crashed one is never run again.
	r.play["collect"] = r.collectWith(`{"count":3,"paid":{"demo":3}}`)
	next := r.runNow()
	if next.ID == claimed.ID {
		t.Fatal("the crashed run was run again")
	}
	wantRun(t, next, store.StateSucceeded, ClassOK)
	if again := r.stored(claimed.ID); again.State != store.StateFailed {
		t.Fatalf("the crashed run became %s", again.State)
	}
	if rows := r.steps(claimed.ID); len(rows) != 1 || len(rows["collect"]) != 1 {
		t.Fatalf("the crashed run gained steps: %v", rows)
	}
}

// §7 point 4: state.prev.db is the state from before the run, taken once,
// even when two steps write the state (the migration and collect).
func TestRunTakesPrevOnce(t *testing.T) {
	r := newRunRig(t)
	if err := os.MkdirAll(r.inst, 0o700); err != nil {
		t.Fatal(err)
	}
	writeDB(t, filepath.Join(r.inst, state.StateFile), "before")
	if err := r.st.SetStateVersion(testInst, "0.9.0"); err != nil {
		t.Fatal(err)
	}
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if got := readMarkers(t, filepath.Join(r.inst, state.PrevFile)); !slices.Equal(got, []string{"before"}) {
		t.Fatalf("state.prev.db = %v, want the state from before the run", got)
	}
	if got := readMarkers(t, filepath.Join(r.inst, state.StateFile)); !slices.Equal(got, []string{"before", "migrate", "collect"}) {
		t.Fatalf("state.db = %v", got)
	}
}

// D12: the migration runs first, as a state-writing code step, when the state
// was written by another version (and on the first run); then not again.
func TestMigrateRunsFirstOnVersionChange(t *testing.T) {
	for _, from := range []string{"0.9.0", ""} {
		t.Run("from "+from, func(t *testing.T) {
			r := newRunRig(t)
			r.st.SetStateVersion(testInst, from)
			row := r.runNow()
			wantRun(t, row, store.StateSucceeded, ClassOK)
			if len(r.calls) == 0 || r.calls[0] != "migrate" || r.callsOf("migrate") != 1 {
				t.Fatalf("calls %v, want the migration first", r.calls)
			}
			want, _ := stepbox.CommandArgv(r.app.Manifest.State.Migrate)
			if got := r.box.steps[0].Argv; !slices.Equal(got, want) {
				t.Fatalf("migrate argv %q, want %q", got, want)
			}
			wantStep(t, r.steps(row.ID)["migrate"], store.StateSucceeded, ClassOK, "")
			if v := r.instance().StateVersion; v != "1.0.0" {
				t.Fatalf("state_version %q, want 1.0.0", v)
			}
			r.calls = nil
			r.runNow()
			if r.callsOf("migrate") != 0 {
				t.Fatalf("the migration ran again: %v", r.calls)
			}
		})
	}
}

// D12: a failed migration leaves the state as it was, pauses the instance
// migration_failed (audited) and runs nothing else.
func TestMigrateFailurePauses(t *testing.T) {
	r := newRunRig(t)
	os.MkdirAll(r.inst, 0o700)
	writeDB(t, filepath.Join(r.inst, state.StateFile), "before")
	r.st.SetStateVersion(testInst, "0.9.0")
	r.play["migrate"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "half")
		return stepbox.Result{ExitCode: 1}, nil
	}
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassCrash)
	if !strings.Contains(row.Reason, "migrat") {
		t.Fatalf("run reason %q", row.Reason)
	}
	if got := readMarkers(t, filepath.Join(r.inst, state.StateFile)); !slices.Equal(got, []string{"before"}) {
		t.Fatalf("state.db = %v, want it untouched", got)
	}
	if !slices.Equal(r.calls, []string{"migrate"}) {
		t.Fatalf("calls %v, want only the migration", r.calls)
	}
	in := r.instance()
	if in.Paused != apps.PausedMigrationFailed || in.PauseReason == "" || in.StateVersion != "0.9.0" {
		t.Fatalf("instance %+v", in)
	}
	if len(r.audit.rows) != 1 || r.audit.rows[0].Action != apps.ActionPaused || r.audit.rows[0].Name != "demo/fixture" ||
		r.audit.rows[0].Kind != "app" {
		t.Fatalf("audit %+v", r.audit.rows)
	}
	steps := r.steps(row.ID)
	for _, id := range []string{"collect", "think", "check", "report"} {
		wantStep(t, steps[id], store.StateNotRun, "", "migration")
	}
	if _, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "now"}); !errors.Is(err, store.ErrNotRunnable) {
		t.Fatalf("a paused instance ran: %v", err)
	}
}

// A migration the box layer refused (or CuliBox stopping) is not the
// migration failing: no pause.
func TestMigrateRefusedDoesNotPause(t *testing.T) {
	r := newRunRig(t)
	r.st.SetStateVersion(testInst, "0.9.0")
	r.play["migrate"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{}, stepbox.ErrNoNetwork
	}
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassNeedUnmet)
	if in := r.instance(); in.Paused != "" {
		t.Fatalf("paused %q", in.Paused)
	}
}

// D10: a false `when` skips the step, visibly; its dependants run and see no
// input from it.
func TestWhenFalseSkipsVisible(t *testing.T) {
	r := newRunRig(t)
	r.play["collect"] = r.collectWith(`{"count":0,"paid":{"demo":1}}`)
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if r.callsOf("think") != 0 {
		t.Fatal("the skipped agent step ran")
	}
	steps := r.steps(row.ID)
	wantStep(t, steps["think"], store.StateSkipped, "", "collect.count > 0")
	wantStep(t, steps["check"], store.StateSucceeded, ClassOK, "")
	wantStep(t, steps["report"], store.StateSucceeded, ClassOK, "")
	if got := r.sawIn["report"][0]; strings.Contains(got, "think") {
		t.Fatalf("report saw %q, want no input from the skipped step", got)
	}
	if got := r.sawIn["check"][0]; strings.Contains(got, "think") {
		t.Fatalf("check saw %q", got)
	}
}

// D10 (I1): a `when` whose value cannot be checked is the when-step breaking
// its contract, not a false condition: the step fails schema_invalid, the run
// fails, its dependants do not start.
func TestWhenUnreadableFailsTheStep(t *testing.T) {
	for name, out := range map[string]string{
		"field missing":    `{"paid":{"demo":1}}`,
		"not a number":     `{"count":"three","paid":{"demo":1}}`,
		"no output at all": ``,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "collect")
				if out != "" {
					r.out(f, "output.json", out)
				}
				return stepbox.Result{}, nil
			}
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassSchemaInvalid)
			steps := r.steps(row.ID)
			wantStep(t, steps["think"], store.StateFailed, ClassSchemaInvalid, "collect.count")
			wantStep(t, steps["check"], store.StateNotRun, "", "input step think did not finish")
			wantStep(t, steps["report"], store.StateNotRun, "", "input step")
			if r.callsOf("think") != 0 || r.callsOf("report") != 0 {
				t.Fatalf("calls %v", r.calls)
			}
		})
	}
}

// I1: a kept output.json that is not safe to read fails the `when` step as a
// crash.
func TestWhenUnsafeReadIsCrash(t *testing.T) {
	r := newRunRig(t)
	secret := filepath.Join(t.TempDir(), "secret.json")
	os.WriteFile(secret, []byte(`{"count":5}`), 0o600)
	r.box.onRemove = func(f *stepbox.Folder) {
		if filepath.Base(f.Dir()) != "collect" {
			return
		}
		kept := filepath.Join(r.inst, "runs", filepath.Base(filepath.Dir(f.Dir())), "collect", "output.json")
		os.Remove(kept)
		if err := os.Symlink(secret, kept); err != nil {
			t.Error(err)
		}
	}
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassCrash)
	wantStep(t, r.steps(row.ID)["think"], store.StateFailed, ClassCrash, "collect")
	if r.callsOf("think") != 0 {
		t.Fatal("the agent ran on a value read through a link")
	}
}

// M1: a `when` that does not parse fails the run, not only the step row.
func TestWhenThatDoesNotParseFailsTheRun(t *testing.T) {
	r := newRunRig(t)
	r.withSteps(func(st *manifest.Step) {
		if st.ID == "think" {
			st.When = "collect.count is big"
		}
	})
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassCrash)
	wantStep(t, r.steps(row.ID)["think"], store.StateFailed, ClassCrash, "condition")
}

// D9: the checker's `retry` re-runs the agent once, as a new session with the
// checker's message, then the checker again.
func TestCheckerRetryOnce(t *testing.T) {
	r := newRunRig(t)
	r.play["check"] = r.verdicts(`{"check":"retry","message":"The headline is empty. Write one sentence."}`, `{"check":"pass","message":""}`)
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if r.callsOf("think") != 2 || r.callsOf("check") != 2 || r.callsOf("report") != 1 {
		t.Fatalf("calls %v", r.calls)
	}
	if !slices.Equal(r.calls, []string{"collect", "think", "check", "think", "check", "report"}) {
		t.Fatalf("order %v", r.calls)
	}
	if got := r.stdins["think"][1]; !strings.HasSuffix(got, "\n\nThe headline is empty. Write one sentence.") {
		t.Fatalf("retry prompt %q", got)
	}
	steps := r.steps(row.ID)
	if len(steps["think"]) != 2 || steps["think"][1].Attempt != 2 || steps["think"][0].AgentSessionID == steps["think"][1].AgentSessionID {
		t.Fatalf("think rows %+v", steps["think"])
	}
	if len(steps["check"]) != 2 || steps["check"][1].Attempt != 2 {
		t.Fatalf("check rows %+v", steps["check"])
	}
	if row.AgentRetries != 1 || row.CheckResult != "pass" || row.CostUSD != 0.5 {
		t.Fatalf("run %+v", row)
	}
	if _, err := os.Stat(filepath.Join(r.inst, "runs", row.ID, "think", "a1", "prompt.txt")); err != nil {
		t.Fatalf("the first attempt was not kept aside: %v", err)
	}
	if got := r.sawIn["report"][0]; !strings.Contains(got, "think/output.json") {
		t.Fatalf("report saw %q, want the retried answer", got)
	}
}

// D9 / §6.3: a second `retry` (or a `fail`) is check_failed; the remaining
// steps still run, and the report goes out with the code-only part.
func TestCheckerSecondRetryIsCheckFailedAndReportStillRuns(t *testing.T) {
	cases := []struct {
		name      string
		verdicts  []string
		thinks    int
		checkWord string
	}{
		{"second retry", []string{`{"check":"retry","message":"again"}`}, 2, "retry"},
		{"fail", []string{`{"check":"fail","message":"made up numbers"}`}, 1, "fail"},
		{"no verdict", []string{`{"count":1}`}, 1, ""},
		{"a verdict word the contract does not have", []string{`{"check":"maybe"}`}, 1, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRunRig(t)
			r.play["check"] = r.verdicts(c.verdicts...)
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassCheckFailed)
			if !strings.Contains(row.Reason, "think") {
				t.Fatalf("reason %q", row.Reason)
			}
			if r.callsOf("think") != c.thinks || r.callsOf("report") != 1 {
				t.Fatalf("calls %v", r.calls)
			}
			if row.CheckResult != c.checkWord {
				t.Fatalf("check result %q, want %q", row.CheckResult, c.checkWord)
			}
			if got := r.sawIn["report"][0]; strings.Contains(got, "think") {
				t.Fatalf("report saw %q, want no agent answer", got)
			}
			report, ok := r.kept(row.ID, "report", "report.md")
			if !ok || !strings.Contains(report, "analysis failed its checks") {
				t.Fatalf("report %q (%v)", report, ok)
			}
			// The refused answer stays in the run folder for review (§7.1), in
			// its attempt's own folder (review C minor 5).
			if _, ok := r.kept(row.ID, "think", fmt.Sprintf("a%d/output.json", c.thinks)); !ok {
				t.Fatal("the refused answer was not kept")
			}
		})
	}
}

// D9: a shape failure of the agent itself gets the one retry, with the
// engine's own message.
func TestAgentShapeFailureRetriedOnce(t *testing.T) {
	bad := `{"headline":"","notes":[]}`
	shapes := func(r *runRig, outs ...string) {
		n := 0
		r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			o := outs[min(n, len(outs)-1)]
			n++
			return stepbox.Result{Stdout: []byte(stream(sessionOf(s), o, 0.1))}, nil
		}
	}
	t.Run("the retry passes", func(t *testing.T) {
		r := newRunRig(t)
		shapes(r, bad, goodOutput)
		row := r.runNow()
		wantRun(t, row, store.StateSucceeded, ClassOK)
		if r.callsOf("think") != 2 || !slices.Equal(r.calls, []string{"collect", "think", "think", "check", "report"}) {
			t.Fatalf("calls %v", r.calls)
		}
		msg := r.stdins["think"][1]
		if !strings.Contains(msg, "not accepted") || !strings.Contains(msg, "schema") {
			t.Fatalf("retry prompt %q", msg)
		}
		steps := r.steps(row.ID)
		wantStep(t, steps["think"][:1], store.StateFailed, ClassSchemaInvalid, "")
		wantStep(t, steps["think"], store.StateSucceeded, ClassOK, "")
		if row.AgentRetries != 1 {
			t.Fatalf("retries %d", row.AgentRetries)
		}
	})
	t.Run("a second shape failure is check_failed, the report still goes out", func(t *testing.T) {
		r := newRunRig(t)
		shapes(r, bad)
		row := r.runNow()
		wantRun(t, row, store.StateFailed, ClassCheckFailed)
		if r.callsOf("think") != 2 || r.callsOf("check") != 1 || r.callsOf("report") != 1 {
			t.Fatalf("calls %v", r.calls)
		}
		if row.CheckResult != "" {
			t.Fatalf("check result %q: the checker had no answer to judge", row.CheckResult)
		}
		if got := r.sawIn["report"][0]; strings.Contains(got, "think") {
			t.Fatalf("report saw %q", got)
		}
	})
	t.Run("the retry is spent: a later checker retry is check_failed", func(t *testing.T) {
		r := newRunRig(t)
		shapes(r, bad, goodOutput)
		r.play["check"] = r.verdicts(`{"check":"retry","message":"again"}`)
		row := r.runNow()
		wantRun(t, row, store.StateFailed, ClassCheckFailed)
		if r.callsOf("think") != 2 || r.callsOf("check") != 1 {
			t.Fatalf("calls %v", r.calls)
		}
		if row.AgentRetries != 1 || row.CheckResult != "retry" {
			t.Fatalf("run %+v", row)
		}
	})
}

// D9: these classes are never retried; the dependants do not start.
func noRetry(t *testing.T, fixture string, want Class) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "stream", fixture))
	if err != nil {
		t.Fatal(err)
	}
	r := newRunRig(t)
	r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{Stdout: b}, nil
	}
	row := r.runNow()
	wantRun(t, row, store.StateFailed, want)
	if r.callsOf("think") != 1 {
		t.Fatalf("think ran %d times, want once", r.callsOf("think"))
	}
	steps := r.steps(row.ID)
	wantStep(t, steps["think"], store.StateFailed, want, "")
	wantStep(t, steps["check"], store.StateNotRun, "", "input step think did not finish")
	wantStep(t, steps["report"], store.StateNotRun, "", "input step")
	if row.AgentRetries != 0 {
		t.Fatalf("retries %d", row.AgentRetries)
	}
}

func TestNoRetryForDeniedTool(t *testing.T) { noRetry(t, "denied_tool.jsonl", ClassDeniedTool) }
func TestNoRetryForBudgetHit(t *testing.T)  { noRetry(t, "budget_hit.jsonl", ClassBudgetHit) }
func TestNoRetryForQuota(t *testing.T)      { noRetry(t, "quota.jsonl", ClassQuota) }
func TestNoRetryForAuth(t *testing.T)       { noRetry(t, "no_credential.jsonl", ClassAuth) }

// §7.1: the run row keeps what a later comparison needs.
func TestRunRecordsVersions(t *testing.T) {
	r := newRunRig(t)
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	prompt, err := fs.ReadFile(r.app.Files(), "prompts/think.md")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(prompt)
	got := r.stored(row.ID)
	var pv map[string]string
	if err := json.Unmarshal([]byte(got.PromptVersions), &pv); err != nil || pv["think"] != hex.EncodeToString(sum[:])[:12] || len(pv) != 1 {
		t.Fatalf("prompt versions %q", got.PromptVersions)
	}
	var paid map[string]int
	json.Unmarshal([]byte(got.PaidRequests), &paid)
	if got.AppVersion != "1.0.0" || got.Model != "sonnet" || got.AgentRetries != 0 || got.CheckResult != "pass" ||
		got.CostUSD != 0.25 || paid["demo"] != 3 || len(paid) != 1 {
		t.Fatalf("run %+v", got)
	}
	if got != row {
		t.Fatalf("returned %+v, stored %+v", row, got)
	}
}

// withSteps runs the rig on a copy of the fixture whose steps edit changed.
func (r *runRig) withSteps(edit func(st *manifest.Step)) {
	m := *r.app.Manifest
	m.Steps = slices.Clone(m.Steps)
	for i := range m.Steps {
		edit(&m.Steps[i])
	}
	app := *r.app
	app.Manifest = &m
	r.runner.cfg.App = func(string) (*catalog.App, bool) { return &app, true }
}

// M6: an agent step that leaves the model to the account records the model
// the stream's init line names, or "default" when it names none.
func TestRunRecordsTheModelTheAgentRanWith(t *testing.T) {
	for _, c := range []struct{ name, init, want string }{
		{"named in the init line", `{"type":"system","subtype":"init","model":"claude-sonnet-4-5"}`, "claude-sonnet-4-5"},
		{"not named", `{"type":"system","subtype":"init"}`, "default"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRunRig(t)
			r.withSteps(func(st *manifest.Step) {
				if st.ID == "think" {
					st.Model = ""
				}
			})
			r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				return stepbox.Result{Stdout: []byte(c.init + "\n" + stream(sessionOf(s), goodOutput, 0.25))}, nil
			}
			row := r.runNow()
			wantRun(t, row, store.StateSucceeded, ClassOK)
			if row.Model != c.want {
				t.Fatalf("model %q, want %q", row.Model, c.want)
			}
		})
	}
}

// R14 (M4 ruling): a paid source gets the backfill cap until its first ledger
// row. A run that failed before its paid step does not use the backfill up.
func TestRunFirstRunGetsTheBackfillCap(t *testing.T) {
	r := newRunRig(t)
	r.setProject(func(p *needs.Project) { p.AWSConnections = nil })
	wantRun(t, r.runNow(), store.StateFailed, ClassNeedUnmet)
	r.setProject(func(p *needs.Project) {
		p.AWSConnections = []needs.AWSConn{{Name: "main", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1"}}
	})
	r.runNow()
	r.runNow()
	if got := r.envs["collect"]; len(got) != 2 || got[0]["APP_PAID_DEMO_PER_RUN"] != "100" || got[1]["APP_PAID_DEMO_PER_RUN"] != "20" {
		t.Fatalf("caps %v", got)
	}
}

// Carry C5 #2: at the month's ceiling the paid step never starts, the
// instance pauses budget_ceiling (audited) and the run says budget_hit.
func TestRunAtCeilingPausesBeforeTheStep(t *testing.T) {
	r := newRunRig(t)
	r.st.AddLedger(testInst, "2026-12", "demo", 500, 5)
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassBudgetHit)
	if len(r.calls) != 0 {
		t.Fatalf("calls %v", r.calls)
	}
	if in := r.instance(); in.Paused != apps.PausedBudgetCeiling {
		t.Fatalf("paused %q", in.Paused)
	}
	if len(r.audit.rows) != 1 || r.audit.rows[0].Action != apps.ActionPaused {
		t.Fatalf("audit %+v", r.audit.rows)
	}
	wantStep(t, r.steps(row.ID)["think"], store.StateNotRun, "", "input step collect")
}

// Round 2 #1: "the source has a ledger row" is decided once per run. On a
// first run, a second paid step of the same source still shares the backfill
// cap, less what the first one was charged.
func TestRunFirstRunTwoPaidStepsShareTheBackfill(t *testing.T) {
	r := newRunRig(t)
	m := *r.app.Manifest
	m.Steps = slices.Clone(m.Steps)
	more := m.Steps[0]
	more.ID, more.State = "collect2", "read"
	m.Steps = slices.Insert(m.Steps, 1, more)
	app := *r.app
	app.Manifest = &m
	r.runner.cfg.App = func(string) (*catalog.App, bool) { return &app, true }
	r.play["collect"] = r.collectWith(`{"count":3,"paid":{"demo":25}}`)
	r.play["collect2"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		r.out(f, "output.json", `{"paid":{"demo":5}}`)
		return stepbox.Result{}, nil
	}
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if got := r.envs["collect2"]; len(got) != 1 || got[0]["APP_PAID_DEMO_PER_RUN"] != "75" {
		t.Fatalf("collect2 env %v, want the backfill's 100 less 25", got)
	}
	var paid map[string]int
	json.Unmarshal([]byte(row.PaidRequests), &paid)
	if paid["demo"] != 30 {
		t.Fatalf("paid %v", paid)
	}
}

// M5 ruling: the charge that brings the month to its ceiling pauses the
// instance in the same run (audited); the rest of the run, which spends
// nothing paid, still goes out.
func TestRunPausesWhenAChargeReachesTheCeiling(t *testing.T) {
	r := newRunRig(t)
	r.st.AddLedger(testInst, "2026-12", "demo", 490, 4.90)
	r.play["collect"] = r.collectWith(`{"count":3,"paid":{"demo":10}}`)
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if in := r.instance(); in.Paused != apps.PausedBudgetCeiling {
		t.Fatalf("paused %q, want budget_ceiling now", in.Paused)
	}
	if len(r.audit.rows) != 1 || r.audit.rows[0].Action != apps.ActionPaused {
		t.Fatalf("audit %+v", r.audit.rows)
	}
	if r.callsOf("report") != 1 {
		t.Fatalf("calls %v", r.calls)
	}
}

// Final review A m1: the step that used its paid source but whose charge could
// not be written pauses the instance in the same run (fail closed, R14), with
// its audit row; the sweep charges the step at the next start.
func TestRunPausesWhenAPaidChargeCannotBeWritten(t *testing.T) {
	r := newRunRig(t)
	r.runner.code.store = failCharge{r.st}
	row, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "now"})
	if err == nil || row.State != store.StateFailed {
		t.Fatalf("run %+v, %v: want a failed run with the store error", row, err)
	}
	// A confirm wait, not a budget_ceiling pause: the month has room (the uncharged step is what it lacks), so the scheduler's new-month
	// resume would end a ceiling pause at the next slot. Only the person's confirm ends this one (final re-review N1).
	if in := r.instance(); in.Paused != apps.PausedNeedReconfirm || in.PauseReason != store.ReasonPaidUncountedPause {
		t.Fatalf("paused %q (%q), want the need_reconfirm pause for an uncounted paid step", in.Paused, in.PauseReason)
	}
	if len(r.audit.rows) != 1 || r.audit.rows[0].Action != apps.ActionPaused {
		t.Fatalf("audit %+v", r.audit.rows)
	}
}

// A need the person confirmed that is gone at run time fails its step as
// need_unmet before any box starts. It is no pause: the next run after the
// project provides it again just works (the card derives the problem, R12).
func TestStepNeedUnmetAtRunTime(t *testing.T) {
	r := newRunRig(t)
	r.setProject(func(p *needs.Project) { p.AWSConnections = nil })
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassNeedUnmet)
	if len(r.calls) != 0 {
		t.Fatalf("calls %v", r.calls)
	}
	steps := r.steps(row.ID)
	wantStep(t, steps["collect"], store.StateFailed, ClassNeedUnmet, "the AWS connection main is no longer in this project")
	wantStep(t, steps["think"], store.StateNotRun, "", "input step collect did not finish")
	if in := r.instance(); in.Paused != "" {
		t.Fatalf("paused %q: need_unmet clears itself, it is not a pause", in.Paused)
	}
	if !strings.Contains(row.Reason, "no longer in this project") {
		t.Fatalf("run reason %q", row.Reason)
	}

	// Met again: the next run goes through.
	r.setProject(func(p *needs.Project) {
		p.AWSConnections = []needs.AWSConn{{Name: "main", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1"}}
	})
	wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)

	// The agent's account lost its token: only the agent step and its
	// dependants stop.
	r.calls = nil
	r.setProject(func(p *needs.Project) { p.AccountHasToken = false })
	row = r.runNow()
	wantRun(t, row, store.StateFailed, ClassNeedUnmet)
	if !slices.Equal(r.calls, []string{"collect"}) {
		t.Fatalf("calls %v", r.calls)
	}
	wantStep(t, r.steps(row.ID)["think"], store.StateFailed, ClassNeedUnmet, "no token")

	// A host the project no longer allows stops the step that declares it.
	r.calls = nil
	r.setProject(func(p *needs.Project) {
		p.AccountHasToken = true
		p.EffectiveEgress = needs.Egress{Allow: []string{"api.anthropic.com", "sts.us-east-1.amazonaws.com"}}
	})
	row = r.runNow()
	wantStep(t, r.steps(row.ID)["collect"], store.StateFailed, ClassNeedUnmet, "ce.us-east-1.amazonaws.com")
	if len(r.calls) != 0 {
		t.Fatalf("calls %v", r.calls)
	}
}

// I1: a step mints and reaches hosts only for what the person confirmed. The
// same connection name pointed at another account, or switched to
// sso_direct, is not what was confirmed: the step is refused before any
// principal or box, and the instance pauses need_reconfirm with an audit row.
func TestProjectEditAfterConfirmPausesForReconfirm(t *testing.T) {
	for name, edit := range map[string]func(c *needs.AWSConn){
		"another account": func(c *needs.AWSConn) { c.AccountID = "210987654321" },
		"sso_direct":      func(c *needs.AWSConn) { c.Kind = needs.KindSSODirect },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			r.setProject(func(p *needs.Project) { edit(&p.AWSConnections[0]) })
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassNeedUnmet)
			wantStep(t, r.steps(row.ID)["collect"], store.StateFailed, ClassNeedUnmet, "changed since you confirmed")
			if len(r.calls) != 0 || len(r.br.grantList()) != 0 || len(r.eg.grantList()) != 0 {
				t.Fatalf("boxes %v, broker grants %+v, egress grants %+v; want none", r.calls, r.br.grantList(), r.eg.grantList())
			}
			in := r.instance()
			if in.Paused != apps.PausedNeedReconfirm || !strings.Contains(in.PauseReason, "changed since you confirmed") {
				t.Fatalf("paused %q (%q), want need_reconfirm", in.Paused, in.PauseReason)
			}
			if len(r.audit.rows) != 1 || r.audit.rows[0].Action != apps.ActionPaused || r.audit.rows[0].Name != "demo/fixture" {
				t.Fatalf("audit %+v", r.audit.rows)
			}
			// Paused: the next run is refused at the claim.
			if _, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "now"}); !errors.Is(err, store.ErrNotRunnable) {
				t.Fatalf("a run while paused: %v", err)
			}
			// Confirmed again on the edited project: it runs, with what was confirmed.
			r.confirm()
			wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
			if g := r.br.grantList(); len(g) != 1 || g[0].AWS[0].Connection != "main" {
				t.Fatalf("broker grants %+v", g)
			}
		})
	}
}

// I1: a project that still gives what was confirmed runs, unpaused.
func TestUnchangedProjectStillRuns(t *testing.T) {
	r := newRunRig(t)
	// Edits outside what the confirm covers (the ceiling, the token) are not a change.
	r.setProject(func(p *needs.Project) {
		p.EffectiveEgress = needs.Egress{Allow: []string{"api.anthropic.com", "ce.us-east-1.amazonaws.com", "sts.us-east-1.amazonaws.com"}}
	})
	wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
	if in := r.instance(); in.Paused != "" || len(r.audit.rows) != 0 {
		t.Fatalf("paused %q, audit %+v", in.Paused, r.audit.rows)
	}
	if g := r.br.grantList(); len(g) != 1 || g[0].AWS[0].Connection != "main" || !g[0].AWS[0].Narrowed {
		t.Fatalf("broker grants %+v", g)
	}
}

// M2: CuliBox stopping at the retry decision is crash "CuliBox stopped"
// (R19), never check_failed "after its one retry".
func TestStopAtTheRetryDecisionIsCrash(t *testing.T) {
	t.Run("shape retry", func(t *testing.T) {
		r := newRunRig(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			cancel()
			return stepbox.Result{Stdout: []byte(stream(sessionOf(s), `{"headline":"","notes":[]}`, 0.1))}, nil
		}
		row, err := r.runner.Run(ctx, Request{InstanceID: testInst, Trigger: "now"})
		if err != nil {
			t.Fatal(err)
		}
		wantRun(t, row, store.StateFailed, ClassCrash)
		if !strings.Contains(row.Reason, "CuliBox stopped") || r.callsOf("think") != 1 {
			t.Fatalf("reason %q, calls %v", row.Reason, r.calls)
		}
		// The step row says what the run row says.
		wantStep(t, r.steps(row.ID)["think"], store.StateFailed, ClassCrash, "CuliBox stopped")
	})
	t.Run("checker retry", func(t *testing.T) {
		r := newRunRig(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.play["check"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			cancel()
			r.out(f, "output.json", `{"check":"retry","message":"again"}`)
			return stepbox.Result{}, nil
		}
		row, err := r.runner.Run(ctx, Request{InstanceID: testInst, Trigger: "now"})
		if err != nil {
			t.Fatal(err)
		}
		wantRun(t, row, store.StateFailed, ClassCrash)
		if !strings.Contains(row.Reason, "CuliBox stopped") || r.callsOf("think") != 1 {
			t.Fatalf("reason %q, calls %v", row.Reason, r.calls)
		}
	})
}

// M3: stored choices that cannot be read never fail open: the step crashes
// before any box.
func TestUnreadableStoredChoicesCrash(t *testing.T) {
	for name, c := range map[string]store.Confirmed{
		"picks":      {Picks: `{"demo":`, SourcesOn: `["demo"]`},
		"sources on": {Picks: `{"demo":"main"}`, SourcesOn: `["demo"`},
		"acks":       {Picks: `{"demo":"main"}`, SourcesOn: `["demo"]`, Acks: `{"main":`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			c.Version, c.ConfirmedNeeds, c.NeedsHash = "1.0.0", "{}", "h"
			if err := r.st.SetConfirmed(testInst, c); err != nil {
				t.Fatal(err)
			}
			r.approve()
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassCrash)
			wantStep(t, r.steps(row.ID)["collect"], store.StateFailed, ClassCrash, "")
			if len(r.calls) != 0 {
				t.Fatalf("calls %v", r.calls)
			}
		})
	}
}

// Every step's outputs are kept in the run folder, every step folder is gone
// and the run's share folder too; Export finds the report (carry C5 #10).
func TestRunOutputsMovedAndBoxGone(t *testing.T) {
	r := newRunRig(t)
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	for _, f := range [][2]string{
		{"collect", "output.json"}, {"think", "output.json"}, {"think", "stream.jsonl"},
		{"check", "output.json"}, {"report", "report.md"}, {"report", "report.json"},
	} {
		if _, ok := r.kept(row.ID, f[0], f[1]); !ok {
			t.Fatalf("%s/%s not kept", f[0], f[1])
		}
	}
	slices.Sort(r.box.prepared)
	slices.Sort(r.box.removed)
	if !slices.Equal(r.box.prepared, []string{"check", "collect", "report", "think"}) || !slices.Equal(r.box.prepared, r.box.removed) {
		t.Fatalf("prepared %v, removed %v", r.box.prepared, r.box.removed)
	}
	if !slices.Equal(r.box.runsGone, []string{row.ID}) {
		t.Fatalf("run folders removed %v", r.box.runsGone)
	}
	if _, err := os.Lstat(filepath.Join(r.data, "boxstate", ".appsteps", row.ID)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the run's step folders are still there: %v", err)
	}

	var buf bytes.Buffer
	res, err := state.Export(&buf, r.inst)
	if err != nil || res.Reports != 2 {
		t.Fatalf("Export: %+v, %v", res, err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range zr.File {
		if f.Name == "runs/"+row.ID+"/report/report.md" {
			found = true
		}
	}
	if !found {
		t.Fatal("report.md is not in the export")
	}
}

// Runner checks at claim time: an instance at another version than the
// catalog's, or turned off, gets no run row.
func TestRunRefusedAtClaim(t *testing.T) {
	r := newRunRig(t)
	r.st.SetConfirmed(testInst, store.Confirmed{Version: "0.9.0", ConfirmedNeeds: "{}", NeedsHash: "h",
		Picks: `{"demo":"main"}`, SourcesOn: `["demo"]`})
	if _, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "now"}); !errors.Is(err, ErrVersion) {
		t.Fatalf("version: %v", err)
	}
	r.st.SetConfirmed(testInst, store.Confirmed{Version: "1.0.0", ConfirmedNeeds: "{}", NeedsHash: "h",
		Picks: `{"demo":"main"}`, SourcesOn: `["demo"]`})
	r.st.SetEnabled(testInst, false)
	if _, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "now"}); !errors.Is(err, store.ErrNotRunnable) {
		t.Fatalf("off: %v", err)
	}
	if _, err := r.runner.Run(context.Background(), Request{InstanceID: "0000000000000000", Trigger: "now"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	if runs, _ := r.st.ListRuns(testInst, 0); len(runs) != 0 || len(r.calls) != 0 {
		t.Fatalf("runs %v, calls %v", runs, r.calls)
	}
}

// CuliBox stopping ends the run at the step it was in: no later step starts,
// even one that does not depend on it; the run is failed/crash, nothing is
// paused (also not when the migration was the step stopped).
func TestRunStopsWhenCancelled(t *testing.T) {
	r := newRunRig(t)
	// A copy of the fixture where think depends on nothing, so only the stop
	// keeps it from starting.
	r.withSteps(func(st *manifest.Step) {
		if st.ID == "think" {
			st.Inputs, st.When = nil, ""
		}
	})

	stopped := func(cancel func()) player {
		return func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			cancel()
			return stepbox.Result{ExitCode: -1, Fail: stepbox.FailCrash, Reason: "CuliBox stopped the step", Stopped: true}, nil
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.play["collect"] = stopped(cancel)
	row, err := r.runner.Run(ctx, Request{InstanceID: testInst, Trigger: "now"})
	if err != nil {
		t.Fatal(err)
	}
	wantRun(t, row, store.StateFailed, ClassCrash)
	if !strings.Contains(row.Reason, "CuliBox stopped") {
		t.Fatalf("reason %q", row.Reason)
	}
	if !slices.Equal(r.calls, []string{"collect"}) {
		t.Fatalf("calls %v", r.calls)
	}
	wantStep(t, r.steps(row.ID)["think"], store.StateNotRun, "", "CuliBox stopped")

	// Stopped in the migration: no migration_failed pause.
	r.calls = nil
	r.st.SetStateVersion(testInst, "0.9.0")
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	r.play["migrate"] = stopped(cancel2)
	row, err = r.runner.Run(ctx2, Request{InstanceID: testInst, Trigger: "now"})
	if err != nil {
		t.Fatal(err)
	}
	wantRun(t, row, store.StateFailed, ClassCrash)
	if !slices.Equal(r.calls, []string{"migrate"}) {
		t.Fatalf("calls %v", r.calls)
	}
	if in := r.instance(); in.Paused != "" {
		t.Fatalf("paused %q", in.Paused)
	}
}

// Review C minor 5: the answer of an agent step the checks refused must not
// reach the export: its declared report.md moves, with its output.json, into
// the attempt's own folder (a<N>/), where state.Export does not look, and
// stays in the run folder for review (§7.1).
func TestCheckFailedAgentFilesAreSetAsideAndNotExported(t *testing.T) {
	for _, c := range []struct {
		name     string
		verdicts []string
		attempt  string
	}{
		{"fail", []string{`{"check":"fail","message":"made up"}`}, "a1"},
		{"second retry", []string{`{"check":"retry","message":"again"}`}, "a2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRunRig(t)
			r.withSteps(func(st *manifest.Step) {
				if st.ID == "think" {
					st.Files = []string{"report.md"}
				}
			})
			think := r.play["think"]
			r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				r.out(f, "report.md", "REFUSED ANSWER\n")
				return think(f, s)
			}
			r.play["check"] = r.verdicts(c.verdicts...)
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassCheckFailed)
			var buf bytes.Buffer
			if _, err := state.Export(&buf, r.inst); err != nil {
				t.Fatal(err)
			}
			zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
			if err != nil {
				t.Fatal(err)
			}
			names := map[string]bool{}
			for _, f := range zr.File {
				names[f.Name] = true
				rc, _ := f.Open()
				b, _ := io.ReadAll(rc)
				rc.Close()
				if bytes.Contains(b, []byte("REFUSED ANSWER")) {
					t.Errorf("the zip entry %s holds the refused answer", f.Name)
				}
			}
			if !names["runs/"+row.ID+"/report/report.md"] {
				t.Errorf("the code-only report is not in the zip: %v", names)
			}
			for _, name := range []string{"report.md", "output.json"} {
				if got, ok := r.kept(row.ID, "think", c.attempt+"/"+name); !ok {
					t.Errorf("%s/%s was not kept for review", c.attempt, name)
				} else if name == "report.md" && got != "REFUSED ANSWER\n" {
					t.Errorf("kept %q", got)
				}
				if _, ok := r.kept(row.ID, "think", name); ok {
					t.Errorf("%s is still at the top of the step folder", name)
				}
			}
		})
	}
}

// Review C minor 6 (the C1 carry): the output schema is compiled once per step
// in a run and reused by every attempt, whether the retry comes from a shape
// failure or from the checker.
func TestOutputSchemaCompiledOncePerStep(t *testing.T) {
	var mu sync.Mutex
	compiles := 0
	orig := compileSchema
	compileSchema = func(b []byte) (*jsonschema.Schema, error) {
		mu.Lock()
		compiles++
		mu.Unlock()
		return orig(b)
	}
	t.Cleanup(func() { compileSchema = orig })

	t.Run("shape retry", func(t *testing.T) {
		compiles = 0
		r := newRunRig(t)
		n := 0
		r.play["think"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			out := goodOutput
			if n++; n == 1 {
				out = `{"headline":"","notes":[]}`
			}
			return stepbox.Result{Stdout: []byte(stream(sessionOf(s), out, 0.1))}, nil
		}
		wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
		if r.callsOf("think") != 2 || compiles != 1 {
			t.Fatalf("think ran %d times, schema compiled %d times, want 2 and 1", r.callsOf("think"), compiles)
		}
	})
	t.Run("checker retry", func(t *testing.T) {
		compiles = 0
		r := newRunRig(t)
		r.play["check"] = r.verdicts(`{"check":"retry","message":"again"}`, `{"check":"pass","message":""}`)
		wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
		if r.callsOf("think") != 2 || compiles != 1 {
			t.Fatalf("think ran %d times, schema compiled %d times, want 2 and 1", r.callsOf("think"), compiles)
		}
	})
}

// getRunFails is the run store whose read-back of the ended row fails.
type getRunFails struct{ RunStore }

func (getRunFails) GetRun(string) (store.Run, error) {
	return store.Run{}, errors.New("the store went away")
}

// A run that ended and was written to the store returns its row even when the
// read-back fails: the scheduler takes an empty row for a refusal before the
// claim and would record the slot a second time.
func TestRunReturnsItsRowWhenTheReadBackFails(t *testing.T) {
	r := newRunRig(t)
	r.runner.cfg.Store = getRunFails{r.st}
	row, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "now"})
	if err == nil {
		t.Fatal("the read-back failure was lost")
	}
	if row.ID == "" {
		t.Fatal("an empty row came back with the error: the caller takes it for a refusal before the claim")
	}
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if got, gerr := r.st.GetRun(row.ID); gerr != nil || got.State != store.StateSucceeded {
		t.Fatalf("stored run %+v, %v", got, gerr)
	}
}

// §8 layer 5: the charge that brings the month to its ceiling pauses the
// instance in the same run with an app_paused audit row naming the project and
// app; the next run is refused, adds no second row, and a pause that was there
// first is not replaced.
func TestCeilingPausesWithAudit(t *testing.T) {
	r := newRunRig(t)
	r.st.AddLedger(testInst, "2026-12", "demo", 490, 4.90)
	r.play["collect"] = r.collectWith(`{"count":3,"paid":{"demo":10}}`)
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	in := r.instance()
	if in.Paused != apps.PausedBudgetCeiling || !strings.Contains(in.PauseReason, "paid-API limit") {
		t.Fatalf("paused %q (%q)", in.Paused, in.PauseReason)
	}
	if len(r.audit.rows) != 1 {
		t.Fatalf("audit %+v", r.audit.rows)
	}
	a := r.audit.rows[0]
	if a.Action != apps.ActionPaused || a.Kind != "app" || a.Name != "demo/fixture" || a.Actor != "culibox" ||
		!strings.Contains(a.Detail, "paid-API limit") {
		t.Fatalf("audit row %+v", a)
	}
	if usd, _ := r.st.MonthUSD(testInst, "2026-12"); usd < 4.9999 || usd > 5.0001 {
		t.Fatalf("month total %v, want the ceiling's 5", usd)
	}
	// The next run is refused before its claim: no row, no step, no second audit row.
	before := len(r.calls)
	if _, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "schedule"}); !errors.Is(err, store.ErrNotRunnable) {
		t.Fatalf("run while paused: %v", err)
	}
	if runs, _ := r.st.ListRuns(testInst, 0); len(runs) != 1 || len(r.calls) != before || len(r.audit.rows) != 1 {
		t.Fatalf("runs %d, calls %v, audit %+v", len(runs), r.calls, r.audit.rows)
	}

	// A pause that is already there stays: the ceiling never replaces a reconfirm.
	r2 := newRunRig(t)
	r2.st.AddLedger(testInst, "2026-12", "demo", 490, 4.90)
	r2.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		r2.st.SetPaused(testInst, apps.PausedNeedReconfirm, "the project changed")
		return r2.collectWith(`{"count":3,"paid":{"demo":10}}`)(f, s)
	}
	r2.runNow()
	if in := r2.instance(); in.Paused != apps.PausedNeedReconfirm || in.PauseReason != "the project changed" || len(r2.audit.rows) != 0 {
		t.Fatalf("paused %q (%q), audit %+v; want the reconfirm kept and no ceiling row", in.Paused, in.PauseReason, r2.audit.rows)
	}
}

// D9 and R14: a stop for the budget is never retried. A step over its run cap
// ends the run budget_hit with one attempt and nothing after it; at the ceiling
// the paid step never starts and the pause keeps the next run from starting.
func TestNoRetryAfterBudgetStop(t *testing.T) {
	t.Run("over the run cap", func(t *testing.T) {
		r := newRunRig(t)
		r.st.AddLedger(testInst, "2026-11", "demo", 0, 0) // not the first paid run: the cap is 20
		r.play["collect"] = r.collectWith(`{"count":3,"paid":{"demo":21}}`)
		row := r.runNow()
		wantRun(t, row, store.StateFailed, ClassBudgetHit)
		if r.callsOf("collect") != 1 || len(r.calls) != 1 {
			t.Fatalf("calls %v, want collect once and nothing after", r.calls)
		}
		steps := r.steps(row.ID)
		if len(steps["collect"]) != 1 || row.AgentRetries != 0 {
			t.Fatalf("collect attempts %d, agent retries %d", len(steps["collect"]), row.AgentRetries)
		}
		wantStep(t, steps["think"], store.StateNotRun, "", "input step collect")
		// Charged as reported, but not the ceiling: the instance is not paused.
		if in := r.instance(); in.Paused != "" {
			t.Fatalf("paused %q", in.Paused)
		}
		if usd, _ := r.st.MonthUSD(testInst, "2026-12"); usd < 0.2099 || usd > 0.2101 {
			t.Fatalf("month total %v, want 0.21", usd)
		}
	})
	t.Run("at the ceiling", func(t *testing.T) {
		r := newRunRig(t)
		r.st.AddLedger(testInst, "2026-12", "demo", 500, 5)
		row := r.runNow()
		wantRun(t, row, store.StateFailed, ClassBudgetHit)
		if len(r.calls) != 0 {
			t.Fatalf("calls %v", r.calls)
		}
		if steps := r.steps(row.ID); len(steps["collect"]) != 1 {
			t.Fatalf("collect rows %d, want the one that says it did not start", len(steps["collect"]))
		}
		// Asking again, as a retry would, claims nothing.
		if _, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: "schedule"}); !errors.Is(err, store.ErrNotRunnable) {
			t.Fatalf("second run: %v", err)
		}
		if runs, _ := r.st.ListRuns(testInst, 0); len(runs) != 1 || len(r.calls) != 0 {
			t.Fatalf("runs %d, calls %v", len(runs), r.calls)
		}
	})
}

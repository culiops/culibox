package runner

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
	_ "modernc.org/sqlite"
)

const (
	testRun  = "0123456789abcdef"
	testInst = "fedcba9876543210"
)

// nopDocker is the stepbox's docker seam; the fake box below never reaches it.
type nopDocker struct{}

func (nopDocker) Run(context.Context, []string, []string, io.Reader, io.Writer, io.Writer) error {
	return errors.New("no docker in these tests")
}

// fakeBox is a real stepbox.Runner for Prepare and Remove (real step folders
// under the test's data root) with Run replaced: the test's run func plays the
// step, reading and writing the prepared folder.
type fakeBox struct {
	*stepbox.Runner
	run   func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error)
	mu    sync.Mutex
	steps []stepbox.Step
}

func (b *fakeBox) Run(ctx context.Context, f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
	b.mu.Lock()
	b.steps = append(b.steps, s)
	b.mu.Unlock()
	res, err := b.run(f, s)
	if err == nil && s.Live != nil {
		// The real runner tees the whole stdout to Live before Run returns.
		s.Live(bytes.NewReader(res.Stdout))
	}
	return res, err
}

type rig struct {
	t     *testing.T
	data  string
	inst  string // instance folder
	box   *fakeBox
	eg    *fakeEgress
	br    *fakeBroker
	st    *store.Store
	exec  *CodeExecutor
	app   *catalog.App
	now   time.Time
	instr store.Instance
}

// newRig is a rig whose demo source was charged before (a ledger row of an
// earlier month), so a step gets the per-run cap; newFirstRig has no ledger
// row, the instance's first paid run (R14 backfill).
func newRig(t *testing.T) *rig {
	t.Helper()
	r := newFirstRig(t)
	if err := r.st.AddLedger(testInst, "2026-11", "demo", 0, 0); err != nil {
		t.Fatal(err)
	}
	return r
}

func newFirstRig(t *testing.T) *rig {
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
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	in := store.Instance{
		ID: testInst, Project: "demo", App: "fixture", Version: app.Version, Enabled: true,
		ConfirmedNeeds: "{}", NeedsHash: "h",
		Params:    `{"window_days":30,"note":"hi there"}`,
		SourcesOn: `["demo"]`, ScheduleHHMM: "07:00",
	}
	if err := st.InsertInstance(in); err != nil {
		t.Fatal(err)
	}
	approveInStore(t, st, testInst, "trial-run", permission.Power{Format: permission.ReadFormat})
	if err := st.InsertRun(store.Run{ID: testRun, InstanceID: testInst, Trigger: "now", State: store.StateRunning, AppVersion: app.Version, NeedsHash: in.NeedsHash}); err != nil {
		t.Fatal(err)
	}
	b := &fakeBox{Runner: sb}
	r := &rig{t: t, data: data, inst: filepath.Join(data, "apps", testInst), box: b, st: st, app: app, now: now, instr: in}
	r.eg = newFakeEgress()
	r.exec = NewCodeExecutor(b, st, r.eg, data, func() time.Time { return now })
	r.br = newFakeBroker()
	r.exec.broker = r.br
	b.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) { return stepbox.Result{}, nil }
	return r
}

func (r *rig) step(id string) manifest.Step {
	r.t.Helper()
	for _, s := range r.app.Manifest.Steps {
		if s.ID == id {
			return s
		}
	}
	r.t.Fatalf("fixture has no step %s", id)
	return manifest.Step{}
}

func (r *rig) cs(id string) CodeStep {
	return CodeStep{Instance: r.instr, App: r.app, RunID: testRun, Step: r.step(id), Attempt: 1}
}

func (r *rig) run(id string) CodeResult {
	r.t.Helper()
	return r.runCS(r.cs(id))
}

func (r *rig) runCS(cs CodeStep) CodeResult {
	r.t.Helper()
	res, err := r.exec.Run(context.Background(), cs)
	if err != nil {
		r.t.Fatalf("Run: %v", err)
	}
	return res
}

// earlier writes an earlier step's kept outputs into the run folder.
func (r *rig) earlier(step string, files map[string]string) {
	r.t.Helper()
	dir := filepath.Join(r.inst, "runs", testRun, step)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *rig) kept(step, name string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(r.inst, "runs", testRun, step, name))
	return string(b), err == nil
}

func (r *rig) stepRow(step string) store.Step {
	r.t.Helper()
	rows, err := r.st.ListSteps(testRun)
	if err != nil {
		r.t.Fatal(err)
	}
	var got []store.Step
	for _, s := range rows {
		if s.Step == step {
			got = append(got, s)
		}
	}
	if len(got) == 0 {
		r.t.Fatalf("no step row for %s", step)
	}
	return got[len(got)-1]
}

func (r *rig) writeOut(f *stepbox.Folder, name, content string) {
	r.t.Helper()
	p := filepath.Join(f.OutDir(), name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// writeDB makes a valid SQLite file with one row: what a state-writing step leaves.
func writeDB(t *testing.T, path, marker string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`create table if not exists t (v text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into t values (?)`, marker); err != nil {
		t.Fatal(err)
	}
}

func readMarkers(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`select v from t order by rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		rows.Scan(&v)
		out = append(out, v)
	}
	return out
}

func envOf(s stepbox.Step) map[string]string {
	m := map[string]string{}
	for _, kv := range s.Env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func walk(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			rel += "/"
		}
		out = append(out, rel)
		return nil
	})
	sort.Strings(out)
	return out
}

func TestCodeStepGetsOnlyDeclaredInputs(t *testing.T) {
	r := newRig(t)
	r.earlier("collect", map[string]string{"output.json": `{"count":3}`})
	r.earlier("think", map[string]string{"output.json": `{"headline":"ok"}`})
	r.earlier("noise", map[string]string{"output.json": `{"secret":1}`})
	var in, app []string
	var argv []string
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		in = walk(t, filepath.Join(f.Dir(), "in"))
		app = walk(t, filepath.Join(f.Dir(), "app"))
		argv = s.Argv
		return stepbox.Result{}, nil
	}
	res := r.run("check") // inputs: [think]
	if !res.Outcome.OK() {
		t.Fatalf("outcome = %+v", res.Outcome)
	}
	if want := []string{"think/", "think/output.json"}; !slices.Equal(in, want) {
		t.Fatalf("in/ = %v, want %v", in, want)
	}
	if !slices.Contains(app, "scripts/check.py") || !slices.Contains(app, "app.yaml") {
		t.Fatalf("app/ = %v", app)
	}
	if len(argv) < 2 || argv[len(argv)-1] != "app/scripts/check.py" {
		t.Fatalf("argv = %v", argv)
	}
	// A dependency that left nothing (a step its `when` skipped) is simply absent.
	r2 := newRig(t)
	r2.earlier("collect", map[string]string{"output.json": `{"count":3}`})
	r2.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		in = walk(t, filepath.Join(f.Dir(), "in"))
		return stepbox.Result{}, nil
	}
	r2.run("report") // inputs: collect, think, check
	if want := []string{"collect/", "collect/output.json"}; !slices.Equal(in, want) {
		t.Fatalf("in/ with think and check absent = %v, want %v", in, want)
	}
}

func TestCodeStepStateWriteCommitsOnSuccess(t *testing.T) {
	r := newRig(t)
	if err := os.MkdirAll(r.inst, 0o700); err != nil {
		t.Fatal(err)
	}
	writeDB(t, filepath.Join(r.inst, "state.db"), "old")
	var copied []string
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		p := filepath.Join(f.Dir(), "state", "state.db")
		copied = readMarkers(t, p) // the step starts from the instance's state
		writeDB(t, p, "new")
		return stepbox.Result{}, nil
	}
	res := r.run("collect")
	if !res.Outcome.OK() {
		t.Fatalf("outcome = %+v", res.Outcome)
	}
	if !slices.Equal(copied, []string{"old"}) {
		t.Fatalf("state copy handed to the step = %v", copied)
	}
	if got := readMarkers(t, filepath.Join(r.inst, "state.db")); !slices.Equal(got, []string{"old", "new"}) {
		t.Fatalf("committed state = %v", got)
	}
}

func TestCodeStepStateWriteFirstRunCreatesState(t *testing.T) {
	r := newRig(t)
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "first")
		return stepbox.Result{}, nil
	}
	if res := r.run("collect"); !res.Outcome.OK() {
		t.Fatalf("outcome = %+v", res.Outcome)
	}
	if got := readMarkers(t, filepath.Join(r.inst, "state.db")); !slices.Equal(got, []string{"first"}) {
		t.Fatalf("committed state = %v", got)
	}
}

func TestCodeStepStateWriteFailureLeavesState(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, f *stepbox.Folder) stepbox.Result
		want Class
	}{
		{"non-zero exit after writing", func(t *testing.T, f *stepbox.Folder) stepbox.Result {
			writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "half")
			return stepbox.Result{ExitCode: 1}
		}, ClassCrash},
		{"timeout", func(t *testing.T, f *stepbox.Folder) stepbox.Result {
			writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "half")
			return stepbox.Result{ExitCode: -1, Fail: stepbox.FailTimeout}
		}, ClassTimeout},
		{"exit 0 but the state file is garbage", func(t *testing.T, f *stepbox.Folder) stepbox.Result {
			os.WriteFile(filepath.Join(f.Dir(), "state", "state.db"), bytes.Repeat([]byte("not sqlite "), 500), 0o600)
			return stepbox.Result{}
		}, ClassCrash},
		{"exit 0 but the state file is gone", func(t *testing.T, f *stepbox.Folder) stepbox.Result {
			os.Remove(filepath.Join(f.Dir(), "state", "state.db"))
			return stepbox.Result{}
		}, ClassCrash},
		{"output cap", func(t *testing.T, f *stepbox.Folder) stepbox.Result {
			writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "half")
			return stepbox.Result{Fail: stepbox.FailCrash, Reason: "the step's output was over 32 MiB", Truncated: true}
		}, ClassCrash},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			os.MkdirAll(r.inst, 0o700)
			dbPath := filepath.Join(r.inst, "state.db")
			writeDB(t, dbPath, "old")
			before, _ := os.ReadFile(dbPath)
			r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				return tc.run(t, f), nil
			}
			res := r.run("collect")
			if res.Outcome.Class != tc.want {
				t.Fatalf("class = %q (%s), want %q", res.Outcome.Class, res.Outcome.Reason, tc.want)
			}
			after, _ := os.ReadFile(dbPath)
			if !bytes.Equal(before, after) {
				t.Fatal("the instance's state changed although the step failed")
			}
			if row := r.stepRow("collect"); row.State != store.StateFailed || row.Class != string(tc.want) {
				t.Fatalf("step row = %+v", row)
			}
		})
	}
}

func TestCodeStepStateReadNeverCommits(t *testing.T) {
	r := newRig(t)
	os.MkdirAll(r.inst, 0o700)
	dbPath := filepath.Join(r.inst, "state.db")
	writeDB(t, dbPath, "old")
	before, _ := os.ReadFile(dbPath)
	var saw []string
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		p := filepath.Join(f.Dir(), "state", "state.db")
		saw = readMarkers(t, p)
		writeDB(t, p, "scribble") // a read step that writes anyway
		return stepbox.Result{}, nil
	}
	if res := r.run("check"); !res.Outcome.OK() { // state: read
		t.Fatalf("outcome = %+v", res.Outcome)
	}
	if !slices.Equal(saw, []string{"old"}) {
		t.Fatalf("a read step must still get a state copy, saw %v", saw)
	}
	if after, _ := os.ReadFile(dbPath); !bytes.Equal(before, after) {
		t.Fatal("a state: read step committed its copy")
	}
	// state: none gets no state folder at all.
	r2 := newRig(t)
	m := r2.cs("check")
	m.Step.State = "none"
	var dirs []string
	r2.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		dirs = walk(t, f.Dir())
		return stepbox.Result{}, nil
	}
	r2.runCS(m)
	if slices.Contains(dirs, "state/") {
		t.Fatalf("a state: none step got a state folder: %v", dirs)
	}
}

func TestCodeStepParamsAsEnv(t *testing.T) {
	r := newRig(t)
	m := *r.app.Manifest
	m.Params = map[string]manifest.Param{
		"window_days": {Type: "number"}, "note": {Type: "string"}, "ratio": {Type: "number"}, "flag": {Type: "bool"},
	}
	app := *r.app
	app.Manifest = &m
	r.app = &app
	r.instr.Params = `{"window_days":30,"note":"hi there","ratio":0.5,"flag":true}`
	var env map[string]string
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		env = envOf(s)
		return stepbox.Result{}, nil
	}
	r.run("check")
	want := map[string]string{"APP_PARAM_WINDOW_DAYS": "30", "APP_PARAM_NOTE": "hi there", "APP_PARAM_RATIO": "0.5", "APP_PARAM_FLAG": "true"}
	for k, v := range want {
		if env[k] != v {
			t.Fatalf("%s = %q, want %q (env %v)", k, env[k], v, env)
		}
	}
	for k := range env {
		if !strings.HasPrefix(k, "APP_PARAM_") && k != "APP_RUN_ID" {
			t.Fatalf("unexpected env name %s for a step with no paid source", k)
		}
	}
}

// paidCap runs one step and returns the APP_PAID_DEMO_PER_RUN it saw.
func paidEnv(t *testing.T, r *rig, cs CodeStep) (string, bool) {
	t.Helper()
	var env map[string]string
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		env = envOf(s)
		writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "x")
		return stepbox.Result{}, nil
	}
	r.runCS(cs)
	v, ok := env["APP_PAID_DEMO_PER_RUN"]
	return v, ok
}

func TestCodeStepPaidCapsAsEnv(t *testing.T) {
	// The fixture's demo source: per run 20, first run (backfill) 100, month
	// ceiling $5 at $0.01 a request = 500 requests.
	t.Run("a normal run gets the per-run cap", func(t *testing.T) {
		r := newRig(t)
		if v, _ := paidEnv(t, r, r.cs("collect")); v != "20" {
			t.Fatalf("cap = %q, want 20", v)
		}
	})
	t.Run("minus what earlier steps of the run reported (shared cap)", func(t *testing.T) {
		r := newRig(t)
		cs := r.cs("collect")
		cs.PaidSoFar = map[string]int{"demo": 6}
		if v, _ := paidEnv(t, r, cs); v != "14" {
			t.Fatalf("cap = %q, want 14", v)
		}
	})
	t.Run("the whole cap used up: the step does not start (never a cap of 0 or below)", func(t *testing.T) {
		r := newRig(t)
		cs := r.cs("collect")
		cs.PaidSoFar = map[string]int{"demo": 25}
		if v, ok := paidEnv(t, r, cs); ok {
			t.Fatalf("the step started with cap %q", v)
		}
	})
	t.Run("a source with no ledger row yet gets the backfill cap", func(t *testing.T) {
		r := newFirstRig(t)
		cs := r.cs("collect")
		if v, _ := paidEnv(t, r, cs); v != "100" {
			t.Fatalf("cap = %q, want 100", v)
		}
	})
	t.Run("the month's remainder can be the smaller one", func(t *testing.T) {
		r := newRig(t)
		if err := r.st.AddLedger(testInst, "2026-12", "demo", 490, 4.90); err != nil {
			t.Fatal(err)
		}
		cs := r.cs("collect")
		if v, _ := paidEnv(t, r, cs); v != "10" {
			t.Fatalf("cap = %q, want 10 ($0.10 left at $0.01)", v)
		}
	})
	t.Run("another month's spend does not count", func(t *testing.T) {
		r := newRig(t)
		r.st.AddLedger(testInst, "2026-11", "demo", 500, 5)
		if v, _ := paidEnv(t, r, r.cs("collect")); v != "20" {
			t.Fatalf("cap = %q, want 20", v)
		}
	})
	t.Run("a raised ceiling for this month widens the remainder", func(t *testing.T) {
		r := newRig(t)
		r.st.AddLedger(testInst, "2026-12", "demo", 490, 4.90)
		r.instr.CeilingOverride = `{"2026-12":10}`
		cs := r.cs("collect")
		if v, _ := paidEnv(t, r, cs); v != "20" {
			t.Fatalf("cap = %q, want the run's 20 ($5.10 left, not $0.10)", v)
		}
	})
	t.Run("a spent-out month: the step does not start", func(t *testing.T) {
		r := newRig(t)
		r.st.AddLedger(testInst, "2026-12", "demo", 500, 5)
		if v, ok := paidEnv(t, r, r.cs("collect")); ok {
			t.Fatalf("the step started with cap %q", v)
		}
	})
	t.Run("a step with no paid source gets no paid env", func(t *testing.T) {
		r := newRig(t)
		var env map[string]string
		r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			env = envOf(s)
			return stepbox.Result{}, nil
		}
		r.run("check")
		for k := range env {
			if strings.HasPrefix(k, "APP_PAID_") {
				t.Fatalf("a sources: none step got %s", k)
			}
		}
	})
	t.Run("a source the person left off gets no cap", func(t *testing.T) {
		r := newRig(t)
		r.instr.SourcesOn = `[]`
		if _, ok := paidEnv(t, r, r.cs("collect")); ok {
			t.Fatal("a source that is off still got a cap")
		}
	})
	t.Run("sources: all gives each paid source its cap", func(t *testing.T) {
		r := newRig(t)
		cs := r.cs("collect")
		cs.Step.Sources = "all"
		if v, _ := paidEnv(t, r, cs); v != "20" {
			t.Fatalf("cap = %q, want 20", v)
		}
	})
}

func TestCodeStepReportsPaidRequests(t *testing.T) {
	r := newRig(t)
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "x")
		r.writeOut(f, "output.json", `{"count":3,"paid":{"demo":4}}`)
		return stepbox.Result{}, nil
	}
	res := r.run("collect")
	if !res.Outcome.OK() || res.Paid["demo"] != 4 {
		t.Fatalf("result = %+v", res)
	}
	row := r.stepRow("collect")
	if row.PaidRequests != 4 || row.State != store.StateSucceeded || row.Class != string(ClassOK) {
		t.Fatalf("step row = %+v", row)
	}
	if row.StartedAt.IsZero() || row.EndedAt.IsZero() {
		t.Fatalf("step row has no times: %+v", row)
	}
	usd, err := r.st.MonthUSD(testInst, "2026-12")
	if err != nil || usd < 0.0399 || usd > 0.0401 {
		t.Fatalf("ledger usd = %v, %v; want 0.04", usd, err)
	}
	// A later step's cap now shows what this one used.
	cs := r.cs("collect")
	cs.Attempt = 2
	cs.PaidSoFar = res.Paid
	if v, _ := paidEnv(t, r, cs); v != "16" {
		t.Fatalf("next cap = %q, want 16", v)
	}
}

func TestCodeStepPaidAccounting(t *testing.T) {
	type tc struct {
		name     string
		res      stepbox.Result
		out      string // output.json ("" = none)
		wantOK   bool
		want     Class
		wantPaid int
	}
	cases := []tc{
		{"over the cap is budget_hit, and charged as reported", stepbox.Result{}, `{"paid":{"demo":21}}`, false, ClassBudgetHit, 21},
		{"exactly the cap is fine", stepbox.Result{}, `{"paid":{"demo":20}}`, true, ClassOK, 20},
		{"no paid key on a success is 0", stepbox.Result{}, `{"count":1}`, true, ClassOK, 0},
		{"no output.json on a success is 0", stepbox.Result{}, ``, true, ClassOK, 0},
		{"a malformed paid count on a success fails closed", stepbox.Result{}, `{"paid":{"demo":"many"}}`, false, ClassCrash, 20},
		{"a negative count is malformed", stepbox.Result{}, `{"paid":{"demo":-3}}`, false, ClassCrash, 20},
		{"a paid value that is not an object is malformed", stepbox.Result{}, `{"paid":"x"}`, false, ClassCrash, 20},
		{"failed with a readable count: that count", stepbox.Result{ExitCode: 1}, `{"paid":{"demo":5}}`, false, ClassCrash, 5},
		{"failed with no output.json: the whole remaining cap", stepbox.Result{ExitCode: 1}, ``, false, ClassCrash, 20},
		{"failed with output.json but no paid: the whole cap", stepbox.Result{ExitCode: 1}, `{"count":2}`, false, ClassCrash, 20},
		{"failed with unparsable output.json: the whole cap", stepbox.Result{ExitCode: 1}, `{nope`, false, ClassCrash, 20},
		{"timed out with no count: the whole cap", stepbox.Result{ExitCode: -1, Fail: stepbox.FailTimeout}, ``, false, ClassTimeout, 20},
		{"a stop before any box ran: nothing is charged", stepbox.Result{ExitCode: -1, Fail: stepbox.FailCrash, Reason: "CuliBox stopped the step", Stopped: true, NeverStarted: true}, ``, false, ClassCrash, 0},
		{"a stop of a box that ran, no count: the whole cap", stepbox.Result{ExitCode: -1, Fail: stepbox.FailCrash, Reason: "CuliBox stopped the step", Stopped: true}, ``, false, ClassCrash, 20},
		{"a source this step has no cap for is ignored", stepbox.Result{}, `{"paid":{"other":999}}`, true, ClassOK, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "x")
				if c.out != "" {
					r.writeOut(f, "output.json", c.out)
				}
				return c.res, nil
			}
			res := r.run("collect")
			if res.Outcome.Class != c.want || res.Outcome.OK() != c.wantOK {
				t.Fatalf("class = %q (%s), want %q", res.Outcome.Class, res.Outcome.Reason, c.want)
			}
			if got := res.Paid["demo"]; got != c.wantPaid {
				t.Fatalf("charged %d, want %d", got, c.wantPaid)
			}
			row := r.stepRow("collect")
			if row.PaidRequests != c.wantPaid {
				t.Fatalf("step row paid = %d, want %d", row.PaidRequests, c.wantPaid)
			}
			usd, _ := r.st.MonthUSD(testInst, "2026-12")
			if want := float64(c.wantPaid) * 0.01; usd < want-1e-9 || usd > want+1e-9 {
				t.Fatalf("ledger usd = %v, want %v", usd, want)
			}
			// A step that did not end ok never commits its state.
			if !c.wantOK {
				if _, err := os.Stat(filepath.Join(r.inst, "state.db")); err == nil {
					t.Fatal("state was committed by a failed step")
				}
			}
		})
	}
}

func TestCodeStepFailedPaidChargeUsesRemainingCap(t *testing.T) {
	r := newRig(t)
	r.st.AddLedger(testInst, "2026-12", "demo", 100, 1)
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{ExitCode: 2}, nil
	}
	cs := r.cs("collect")
	cs.PaidSoFar = map[string]int{"demo": 8}
	res := r.runCS(cs)
	if res.Paid["demo"] != 12 {
		t.Fatalf("charged %d, want the 12 left of the run's cap", res.Paid["demo"])
	}
}

// failCharge is a store whose ChargeStep write fails (a disk or busy error).
type failCharge struct{ StepStore }

func (failCharge) ChargeStep(string, string, int, string, string, bool, []store.Charge) error {
	return errors.New("probe: disk I/O error")
}

// Final review A m1 (R14): a paid step whose ledger write fails must not go
// uncharged and unpaused. The step row ends with store.ReasonPaidUncounted and
// its caps kept, so the next start's sweep charges them; the result says the
// count is missing, so the run pauses the instance now.
func TestCodeStepFailedChargeIsSweptAndFlagged(t *testing.T) {
	r := newRig(t)
	r.exec.store = failCharge{r.st}
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{ExitCode: 1}, nil
	}
	res, err := r.exec.Run(context.Background(), r.cs("collect"))
	if err == nil {
		t.Fatal("Run = nil error, want the ledger error")
	}
	if !res.Uncounted || res.Outcome.Class != ClassCrash || res.Outcome.Reason != store.ReasonPaidUncounted {
		t.Fatalf("result = %+v, want Uncounted and a crash with ReasonPaidUncounted", res)
	}
	row := r.stepRow("collect")
	if row.State != store.StateFailed || row.Reason != store.ReasonPaidUncounted || row.PaidCaps == nil {
		t.Fatalf("step row = %+v, want failed, uncounted, caps kept", row)
	}
	if _, err := r.st.MarkOrphansCrashedReport(r.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	usd, _ := r.st.MonthUSD(testInst, "2026-12")
	if want := float64(row.PaidCaps.Sources[0].Cap) * 0.01; want == 0 || usd < want-1e-9 || usd > want+1e-9 {
		t.Fatalf("after the sweep MonthUSD = %v, want the step's whole cap %v", usd, want)
	}
}

func TestCodeStepMovesOnlyDeclaredOutputs(t *testing.T) {
	r := newRig(t)
	r.earlier("collect", map[string]string{"output.json": `{"count":3}`})
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		r.writeOut(f, "report.md", "# Fixture report\n")
		r.writeOut(f, "report.json", `{"readings":3}`)
		r.writeOut(f, "output.json", `{"ok":true}`)
		r.writeOut(f, "scratch.txt", "not declared")
		r.writeOut(f, "sub/deep.txt", "not declared")
		return stepbox.Result{}, nil
	}
	res := r.run("report")
	if !res.Outcome.OK() {
		t.Fatalf("outcome = %+v", res.Outcome)
	}
	got := walk(t, filepath.Join(r.inst, "runs", testRun, "report"))
	if want := []string{"output.json", "report.json", "report.md"}; !slices.Equal(got, want) {
		t.Fatalf("kept = %v, want %v", got, want)
	}
	if md, _ := r.kept("report", "report.md"); md != "# Fixture report\n" {
		t.Fatalf("report.md = %q", md)
	}
	// The step folder is gone once the outputs are home.
	if _, err := os.Stat(filepath.Join(r.data, "boxstate", ".appsteps", testRun, "report")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the step folder is still there: %v", err)
	}
	// The kept file is a copy owned by the host, never the box's inode.
	st, err := os.Lstat(filepath.Join(r.inst, "runs", testRun, "report", "report.md"))
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		t.Fatalf("kept report.md = %v, %v", st, err)
	}
}

// The run folder is what state.Export reads: a run with a report step has its
// report.md in the zip.
func TestCodeStepExportFindsTheReport(t *testing.T) {
	r := newRig(t)
	r.earlier("collect", map[string]string{"output.json": `{"count":3}`})
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		r.writeOut(f, "report.md", "# R\n")
		r.writeOut(f, "report.json", `{}`)
		return stepbox.Result{}, nil
	}
	if res := r.run("report"); !res.Outcome.OK() {
		t.Fatalf("outcome = %+v", res.Outcome)
	}
	var buf bytes.Buffer
	exp, err := state.Export(&buf, r.inst)
	if err != nil {
		t.Fatal(err)
	}
	if exp.Reports != 2 || len(exp.Skipped) != 0 {
		t.Fatalf("export = %+v", exp)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, f := range zr.File {
		found[f.Name] = true
	}
	if !found["runs/"+testRun+"/report/report.md"] {
		t.Fatalf("zip entries = %v", found)
	}
}

func TestCodeStepAttemptTwoReplacesOutputs(t *testing.T) {
	r := newRig(t)
	n := 0
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		n++
		r.writeOut(f, "output.json", `{"check":"retry","message":"again"}`)
		if n == 2 {
			os.Remove(filepath.Join(f.OutDir(), "output.json")) // the second attempt writes none
		}
		return stepbox.Result{}, nil
	}
	r.run("check")
	cs := r.cs("check")
	cs.Attempt = 2
	r.runCS(cs)
	if _, ok := r.kept("check", "output.json"); ok {
		t.Fatal("attempt 2 left attempt 1's output.json in place")
	}
	rows, _ := r.st.ListSteps(testRun)
	if len(rows) != 2 || rows[0].Attempt != 1 || rows[1].Attempt != 2 {
		t.Fatalf("step rows = %+v", rows)
	}
}

func TestCodeStepRefusedBoxIsNeedUnmet(t *testing.T) {
	r := newRig(t)
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{}, stepbox.ErrNoNetwork
	}
	res := r.run("collect")
	if res.Outcome.Class != ClassNeedUnmet {
		t.Fatalf("class = %q (%s)", res.Outcome.Class, res.Outcome.Reason)
	}
	if len(res.Paid) != 0 {
		t.Fatalf("a step that never started was charged %v", res.Paid)
	}
	if row := r.stepRow("collect"); row.State != store.StateFailed || row.Class != string(ClassNeedUnmet) {
		t.Fatalf("step row = %+v", row)
	}
	// Any other refusal is a crash with the cause kept out of the words.
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{}, errors.New("stepbox: mount /secret/path is not in a folder the box VM shares")
	}
	cs := r.cs("collect")
	cs.Attempt = 2
	res = r.runCS(cs)
	if res.Outcome.Class != ClassCrash || strings.Contains(res.Outcome.Reason, "/secret/path") || res.Outcome.Err == nil {
		t.Fatalf("outcome = %+v", res.Outcome)
	}
}

func TestCodeStepResultErrors(t *testing.T) {
	t.Run("a timeout", func(t *testing.T) {
		r := newRig(t)
		r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			if s.Timeout != 10*time.Minute {
				t.Errorf("timeout = %v, want the step's 10 minutes", s.Timeout)
			}
			return stepbox.Result{ExitCode: -1, Fail: stepbox.FailTimeout}, nil
		}
		if res := r.run("collect"); res.Outcome.Class != ClassTimeout {
			t.Fatalf("class = %q", res.Outcome.Class)
		}
	})
	t.Run("CuliBox stopping is a crash with the box's words", func(t *testing.T) {
		r := newRig(t)
		r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{ExitCode: -1, Fail: stepbox.FailCrash, Reason: "CuliBox stopped the step", Stopped: true}, nil
		}
		res := r.run("collect")
		if res.Outcome.Class != ClassCrash || res.Outcome.Reason != "CuliBox stopped the step" {
			t.Fatalf("outcome = %+v", res.Outcome)
		}
	})
	t.Run("CuliBox stopping before any box ran is a crash worded CuliBox stopped", func(t *testing.T) {
		r := newRig(t)
		r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{ExitCode: -1, Fail: stepbox.FailCrash, Reason: "CuliBox stopped the step", Stopped: true, NeverStarted: true}, nil
		}
		res := r.run("collect")
		if res.Outcome.Class != ClassCrash || res.Outcome.Reason != "CuliBox stopped" || len(res.Paid) != 0 {
			t.Fatalf("outcome = %+v, paid %v", res.Outcome, res.Paid)
		}
		if row := r.stepRow("collect"); row.Class != string(ClassCrash) || row.Reason != "CuliBox stopped" || row.PaidRequests != 0 {
			t.Fatalf("step row = %+v", row)
		}
	})
	t.Run("a docker CLI that could not be started is a crash, nothing charged, not worded as a stop", func(t *testing.T) {
		r := newRig(t)
		r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{ExitCode: -1, Fail: stepbox.FailCrash, Reason: "the step box did not run to its end", NeverStarted: true}, nil
		}
		res := r.run("collect")
		if res.Outcome.Class != ClassCrash || res.Outcome.Reason != "the step could not be started" || len(res.Paid) != 0 {
			t.Fatalf("outcome = %+v, paid %v", res.Outcome, res.Paid)
		}
	})
	t.Run("a declared file that is missing", func(t *testing.T) {
		r := newRig(t)
		r.earlier("collect", map[string]string{"output.json": `{"count":3}`})
		r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			r.writeOut(f, "report.md", "x") // report.json is declared too
			return stepbox.Result{}, nil
		}
		if res := r.run("report"); res.Outcome.Class != ClassMissingFile {
			t.Fatalf("class = %q", res.Outcome.Class)
		}
	})
	t.Run("stdout is handed back, stderr is not kept", func(t *testing.T) {
		r := newRig(t)
		r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			return stepbox.Result{Stdout: []byte("hello\n"), Stderr: "secret-ish stderr"}, nil
		}
		res := r.run("check")
		if string(res.Stdout) != "hello\n" {
			t.Fatalf("stdout = %q", res.Stdout)
		}
	})
}

// The real OutFiles (C1 carry): a link, a FIFO or a hard link in out/ is never
// followed, and the success rule calls it a crash.
func TestCodeStepUnsafeOutFilesCrash(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "credentials")
	os.WriteFile(secret, []byte(`{"count":1,"secret":"AKIAxxxx"}`), 0o600)
	cases := map[string]func(t *testing.T, out string){
		"symlink to a host file": func(t *testing.T, out string) {
			if err := os.Symlink(secret, filepath.Join(out, "output.json")); err != nil {
				t.Fatal(err)
			}
		},
		"dangling symlink": func(t *testing.T, out string) {
			os.Symlink(filepath.Join(out, "nowhere"), filepath.Join(out, "output.json"))
		},
		"FIFO": func(t *testing.T, out string) {
			if err := syscall.Mkfifo(filepath.Join(out, "output.json"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"hard link to a host file": func(t *testing.T, out string) {
			if err := os.Link(secret, filepath.Join(out, "output.json")); err != nil {
				t.Skipf("no hard links here: %v", err)
			}
		},
		"folder where the file belongs": func(t *testing.T, out string) {
			os.Mkdir(filepath.Join(out, "output.json"), 0o700)
		},
		"over the size cap": func(t *testing.T, out string) {
			os.WriteFile(filepath.Join(out, "output.json"), bytes.Repeat([]byte("a"), MaxOutputJSON+1), 0o600)
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				plant(t, f.OutDir())
				return stepbox.Result{}, nil
			}
			res := r.run("check")
			if res.Outcome.Class != ClassCrash {
				t.Fatalf("class = %q (%s), want crash", res.Outcome.Class, res.Outcome.Reason)
			}
			if strings.Contains(res.Outcome.Reason, secret) {
				t.Fatalf("reason leaks a path: %s", res.Outcome.Reason)
			}
			if _, ok := r.kept("check", "output.json"); ok {
				t.Fatal("an unsafe output.json was kept")
			}
		})
	}
}

func TestCodeStepUnsafeDeclaredFileIsMissing(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "credentials")
	os.WriteFile(secret, []byte("AKIAxxxx"), 0o600)
	r := newRig(t)
	r.earlier("collect", map[string]string{"output.json": `{"count":3}`})
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		os.Symlink(secret, filepath.Join(f.OutDir(), "report.md"))
		r.writeOut(f, "report.json", "{}")
		return stepbox.Result{}, nil
	}
	res := r.run("report")
	if res.Outcome.Class != ClassMissingFile {
		t.Fatalf("class = %q (%s)", res.Outcome.Class, res.Outcome.Reason)
	}
	if got, ok := r.kept("report", "report.md"); ok {
		t.Fatalf("the symlinked report.md was copied home: %q", got)
	}
}

func TestStepOutRefusesLinkedParents(t *testing.T) {
	base := t.TempDir()
	rel := filepath.Join(".appsteps", testRun, "s")
	out := filepath.Join(base, rel, "out")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(out, "real")
	os.Mkdir(real, 0o700)
	os.WriteFile(filepath.Join(real, "x.md"), []byte("x"), 0o600)
	os.Symlink(real, filepath.Join(out, "alias"))
	o, err := openStepOut(base, filepath.Join(rel))
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	if ok, err := o.Has("real/x.md"); !ok || err != nil {
		t.Fatalf("Has(real/x.md) = %v, %v", ok, err)
	}
	if ok, _ := o.Has("alias/x.md"); ok {
		t.Fatal("a file below a symlinked folder counted as present")
	}
	if _, err := o.Read("alias/x.md", 100); err == nil {
		t.Fatal("read below a symlinked folder worked")
	}
	if _, err := o.Read("../../../etc/passwd", 100); err == nil {
		t.Fatal("read outside out/ worked")
	}
	if _, err := o.Read("missing.json", 100); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file must wrap fs.ErrNotExist, got %v", err)
	}
	os.WriteFile(filepath.Join(out, "big"), make([]byte, 50), 0o600)
	if _, err := o.Read("big", 10); !errors.Is(err, ErrOutputTooLarge) {
		t.Fatalf("an oversized file = %v", err)
	}
}

func TestStepOutOnALinkedStepFolderIsRefused(t *testing.T) {
	base := t.TempDir()
	elsewhere := t.TempDir()
	os.MkdirAll(filepath.Join(elsewhere, "out"), 0o700)
	os.MkdirAll(filepath.Join(base, ".appsteps", testRun), 0o700)
	os.Symlink(elsewhere, filepath.Join(base, ".appsteps", testRun, "s"))
	if o, err := openStepOut(base, filepath.Join(".appsteps", testRun, "s")); err == nil {
		o.Close()
		t.Fatal("a step folder that is a link was opened")
	}
}

func TestInstanceLocksSerialise(t *testing.T) {
	var l instanceLocks
	var inside, maxInside atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := l.lock(testInst)
			n := inside.Add(1)
			for {
				m := maxInside.Load()
				if n <= m || maxInside.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(2 * time.Millisecond)
			inside.Add(-1)
			unlock()
		}()
	}
	wg.Wait()
	if maxInside.Load() != 1 {
		t.Fatalf("%d callers were inside the same instance's lock at once", maxInside.Load())
	}
	// A different instance is not held up, and the table does not grow.
	u1 := l.lock("a")
	done := make(chan struct{})
	go func() { u2 := l.lock("b"); u2(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("instance b waited for instance a")
	}
	u1()
	if n := l.size(); n != 0 {
		t.Fatalf("%d lock entries left after every unlock", n)
	}
}

func TestCodeStepRefusesBadInput(t *testing.T) {
	r := newRig(t)
	cs := r.cs("collect")
	cs.RunID = "../etc"
	if res, err := r.exec.Run(context.Background(), cs); err == nil {
		t.Fatalf("a bad run id ran: %+v", res)
	}
	cs = r.cs("collect")
	cs.Step.Kind = "agent"
	if _, err := r.exec.Run(context.Background(), cs); err == nil {
		t.Fatal("an agent step ran as a code step")
	}
	cs = r.cs("collect")
	cs.Instance.ID = "../../x"
	if _, err := r.exec.Run(context.Background(), cs); err == nil {
		t.Fatal("a bad instance id ran")
	}
}

// Params the manifest does not declare are never handed to a step: the row
// is the instance's own data, and only what the app declared is the app's.
func TestCodeStepRefusesUndeclaredParam(t *testing.T) {
	r := newRig(t)
	r.instr.Params = `{"window_days":30,"sneaky":"x"}`
	ran := false
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		ran = true
		return stepbox.Result{}, nil
	}
	res := r.run("check")
	if res.Outcome.Class != ClassCrash || ran {
		t.Fatalf("outcome = %+v, ran = %v", res.Outcome, ran)
	}
	if strings.Contains(res.Outcome.Reason, "sneaky") {
		t.Fatalf("the reason echoes the setting's name: %s", res.Outcome.Reason)
	}
}

// A failed step keeps no declared output: not its own, and not an earlier
// attempt's either.
func TestCodeStepFailedAttemptKeepsNoDeclaredOutput(t *testing.T) {
	r := newRig(t)
	r.earlier("collect", map[string]string{"output.json": `{"count":3}`})
	fail := false
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		r.writeOut(f, "report.md", "# R "+map[bool]string{false: "one", true: "two"}[fail])
		r.writeOut(f, "report.json", `{}`)
		r.writeOut(f, "output.json", `{"n":1}`)
		if fail {
			return stepbox.Result{ExitCode: 1}, nil
		}
		return stepbox.Result{}, nil
	}
	if res := r.run("report"); !res.Outcome.OK() {
		t.Fatalf("attempt 1 = %+v", res.Outcome)
	}
	if _, ok := r.kept("report", "report.md"); !ok {
		t.Fatal("attempt 1 kept no report.md")
	}
	fail = true
	cs := r.cs("report")
	cs.Attempt = 2
	if res := r.runCS(cs); res.Outcome.OK() {
		t.Fatal("attempt 2 should have failed")
	}
	for _, n := range []string{"report.md", "report.json"} {
		if got, ok := r.kept("report", n); ok {
			t.Fatalf("a failed attempt left %s from an earlier one: %q", n, got)
		}
	}
	// The failed attempt's own output.json is what stays, for the log.
	if got, ok := r.kept("report", "output.json"); !ok || got != `{"n":1}` {
		t.Fatalf("output.json = %q, %v", got, ok)
	}
}

func TestCodeStepFailedCommitKeepsNoDeclaredOutput(t *testing.T) {
	r := newRig(t)
	cs := r.cs("collect")
	cs.Step.Files = []string{"data.txt"} // a state: write step that declares a file
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		os.WriteFile(filepath.Join(f.Dir(), "state", "state.db"), bytes.Repeat([]byte("not sqlite "), 500), 0o600)
		r.writeOut(f, "data.txt", "partial")
		return stepbox.Result{}, nil
	}
	res := r.runCS(cs)
	if res.Outcome.Class != ClassCrash {
		t.Fatalf("outcome = %+v", res.Outcome)
	}
	if got, ok := r.kept("collect", "data.txt"); ok {
		t.Fatalf("the declared file of a step whose state commit failed was kept: %q", got)
	}
}

func TestCodeStepDuplicateDeclaredFilesAreKeptOnce(t *testing.T) {
	r := newRig(t)
	r.earlier("collect", map[string]string{"output.json": `{"count":3}`})
	cs := r.cs("report")
	cs.Step.Files = []string{"report.md", "report.md", "report.json"}
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		r.writeOut(f, "report.md", "x")
		r.writeOut(f, "report.json", "{}")
		return stepbox.Result{}, nil
	}
	if res := r.runCS(cs); !res.Outcome.OK() {
		t.Fatalf("outcome = %+v", res.Outcome)
	}
	if got, _ := r.kept("report", "report.md"); got != "x" {
		t.Fatalf("report.md = %q", got)
	}
}

// keep re-checks every name it writes, whatever the manifest check said.
func TestKeepRefusesNamesThatEscape(t *testing.T) {
	r := newRig(t)
	base := t.TempDir()
	rel := filepath.Join(".appsteps", testRun, "s")
	os.MkdirAll(filepath.Join(base, rel, "out"), 0o700)
	o, err := openStepOut(base, rel)
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	for _, bad := range []string{"../evil", "/etc/evil", "a/../../evil", "./x", "a//b", ""} {
		cs := r.cs("report")
		err := r.exec.keep(o, r.inst, cs.RunID, cs.Step.ID, keptNames([]string{bad}))
		if err == nil || !strings.Contains(err.Error(), "not a clean relative name") {
			t.Fatalf("keep(%q) = %v, want the name check to refuse it", bad, err)
		}
	}
	if _, err := os.Stat(filepath.Join(r.inst, "evil")); err == nil {
		t.Fatal("a file was written outside the step's run folder")
	}
}

// An attempt that fails before its box ever runs (refused, bad env, no step
// folder) still leaves no declared output from an earlier attempt.
func TestCodeStepEarlyFailureKeepsNoEarlierOutput(t *testing.T) {
	early := map[string]func(r *rig, cs *CodeStep){
		"the box is refused": func(r *rig, cs *CodeStep) {
			r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				return stepbox.Result{}, stepbox.ErrNoNetwork
			}
		},
		"the box cannot start": func(r *rig, cs *CodeStep) {
			r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				return stepbox.Result{}, errors.New("stepbox: no")
			}
		},
		"a stored setting is not declared": func(r *rig, cs *CodeStep) { cs.Instance.Params = `{"sneaky":"x"}` },
		"the command cannot be built":      func(r *rig, cs *CodeStep) { cs.Step.Command = []string{"python3"} },
	}
	for name, setup := range early {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.earlier("collect", map[string]string{"output.json": `{"count":3}`})
			r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				r.writeOut(f, "report.md", "# R one")
				r.writeOut(f, "report.json", `{}`)
				r.writeOut(f, "output.json", `{"n":1}`)
				return stepbox.Result{}, nil
			}
			if res := r.run("report"); !res.Outcome.OK() {
				t.Fatalf("attempt 1 = %+v", res.Outcome)
			}
			cs := r.cs("report")
			cs.Attempt = 2
			setup(r, &cs)
			if res := r.runCS(cs); res.Outcome.OK() {
				t.Fatal("attempt 2 should have failed")
			}
			for _, n := range []string{"report.md", "report.json", "output.json"} {
				if got, ok := r.kept("report", n); ok {
					t.Fatalf("attempt 2 failed early and %s from attempt 1 is still there: %q", n, got)
				}
			}
		})
	}
}

// keep can still fail after the success rule passed (a file swapped in
// between): the step is then a crash and keeps none of its declared files,
// not the ones already copied.
func TestCodeStepKeepFailingMidwayKeepsNone(t *testing.T) {
	r := newRig(t)
	r.earlier("collect", map[string]string{"output.json": `{"count":3}`})
	secret := filepath.Join(t.TempDir(), "credentials")
	os.WriteFile(secret, []byte("AKIAxxxx"), 0o600)
	var outDir string
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		outDir = f.OutDir()
		r.writeOut(f, "report.md", "# R")
		r.writeOut(f, "report.json", "{}")
		return stepbox.Result{}, nil
	}
	keepHook = func(name string) { // after report.md was copied, before report.json is opened
		if name == "report.json" {
			os.Remove(filepath.Join(outDir, name))
			os.Symlink(secret, filepath.Join(outDir, name))
		}
	}
	t.Cleanup(func() { keepHook = nil })
	res := r.run("report")
	if res.Outcome.Class != ClassCrash || res.Outcome.Reason != "an output file could not be saved" {
		t.Fatalf("outcome = %+v", res.Outcome)
	}
	for _, n := range []string{"report.md", "report.json"} {
		if got, ok := r.kept("report", n); ok {
			t.Fatalf("a crashed step kept %s: %q", n, got)
		}
	}
}

// Carry C5 #2: a paid step whose cap is 0 never starts: no folder, no box, no
// charge. When the month's ceiling is the cause, the result says so (the run
// pauses the instance); a used-up run cap does not.
func TestCodeStepCapZeroDoesNotStart(t *testing.T) {
	cases := []struct {
		name        string
		ledgerUSD   float64
		soFar       int
		wantCeiling bool
		wantWords   string
	}{
		{"the month's ceiling is reached", 5, 0, true, "ceiling"},
		{"the month has less than one request left", 4.995, 0, true, "ceiling"},
		{"the run's cap is used up", 0, 20, false, "run"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			if c.ledgerUSD > 0 {
				r.st.AddLedger(testInst, "2026-12", "demo", 500, c.ledgerUSD)
			}
			ran, prepared := false, false
			r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				ran = true
				return stepbox.Result{}, nil
			}
			cs := r.cs("collect")
			cs.PaidSoFar = map[string]int{"demo": c.soFar}
			res := r.runCS(cs)
			if _, err := os.Stat(filepath.Join(r.data, "boxstate", ".appsteps", testRun)); err == nil {
				prepared = true
			}
			if ran || prepared {
				t.Fatalf("the step started (ran=%v, folder=%v)", ran, prepared)
			}
			if res.Outcome.Class != ClassBudgetHit || !strings.Contains(res.Outcome.Reason, c.wantWords) {
				t.Fatalf("outcome %+v", res.Outcome)
			}
			if res.CeilingReached != c.wantCeiling {
				t.Fatalf("CeilingReached = %v, want %v", res.CeilingReached, c.wantCeiling)
			}
			if len(res.Paid) != 0 {
				t.Fatalf("charged %v", res.Paid)
			}
			if usd, _ := r.st.MonthUSD(testInst, "2026-12"); usd != c.ledgerUSD {
				t.Fatalf("ledger %v, want %v", usd, c.ledgerUSD)
			}
			if row := r.stepRow("collect"); row.State != store.StateFailed || row.Class != string(ClassBudgetHit) {
				t.Fatalf("step row %+v", row)
			}
		})
	}
}

// M4 ruling (round 2): the backfill cap holds until a request was paid for:
// a step that reports 0 (or nothing) on a success writes no ledger row.
func TestCodeStepBackfillUntilTheFirstLedgerRow(t *testing.T) {
	for _, c := range []struct {
		name string
		out  string
		want []string
	}{
		{"charged 3", `{"paid":{"demo":3}}`, []string{"100", "20"}},
		{"reported 0", `{"paid":{"demo":0}}`, []string{"100", "100"}},
		{"reported nothing", `{"count":1}`, []string{"100", "100"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newFirstRig(t)
			var caps []string
			r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				caps = append(caps, envOf(s)["APP_PAID_DEMO_PER_RUN"])
				writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "x")
				r.writeOut(f, "output.json", c.out)
				return stepbox.Result{}, nil
			}
			r.run("collect")
			cs := r.cs("collect")
			cs.Attempt = 2
			r.runCS(cs)
			if !slices.Equal(caps, c.want) {
				t.Fatalf("caps %v, want %v", caps, c.want)
			}
		})
	}
}

// M5 ruling (§8 "reaching the ceiling pauses"): the charge that brings the
// month to its ceiling says so, so the run pauses at once.
func TestCodeStepChargeReachingTheCeiling(t *testing.T) {
	for _, c := range []struct {
		name  string
		paid  int
		reach bool
	}{{"to the ceiling", 10, true}, {"below it", 9, false}} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.st.AddLedger(testInst, "2026-12", "demo", 490, 4.90)
			r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "x")
				r.writeOut(f, "output.json", fmt.Sprintf(`{"paid":{"demo":%d}}`, c.paid))
				return stepbox.Result{}, nil
			}
			res := r.run("collect")
			if !res.Outcome.OK() || res.CeilingReached != c.reach {
				t.Fatalf("outcome %+v, CeilingReached %v, want %v", res.Outcome, res.CeilingReached, c.reach)
			}
		})
	}
}

// Round 2 #5: stored sources that cannot be read crash the step before any box;
// never a run with no paid source and no cap.
func TestCodeStepUnreadableSourcesOnCrash(t *testing.T) {
	r := newRig(t)
	r.instr.SourcesOn = `["demo"`
	ran := false
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		ran = true
		return stepbox.Result{}, nil
	}
	res, err := r.exec.Run(context.Background(), r.cs("collect"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ran || res.Outcome.Class != ClassCrash {
		t.Fatalf("ran %v, outcome %+v", ran, res.Outcome)
	}
	if row := r.stepRow("collect"); row.State != store.StateFailed || row.Class != string(ClassCrash) {
		t.Fatalf("step row %+v", row)
	}
}

// ledgerRows reads the ledger of the rig's instance straight from apps.db:
// "month/source" to requests and usd.
func (r *rig) ledgerRows() map[string][2]float64 {
	r.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(r.data, "apps", "apps.db")+"?mode=ro")
	if err != nil {
		r.t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT month, source, requests, usd FROM ledger WHERE instance_id = ?`, testInst)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][2]float64{}
	for rows.Next() {
		var month, source string
		var n, usd float64
		if err := rows.Scan(&month, &source, &n, &usd); err != nil {
			r.t.Fatal(err)
		}
		out[month+"/"+source] = [2]float64{n, usd}
	}
	return out
}

// withSecondPaidSource gives the rig's app a second paid source ("lens", $0.05 a
// request) that the collect step also uses, and turns it on for the instance.
func (r *rig) withSecondPaidSource() {
	r.t.Helper()
	m := *r.app.Manifest
	m.Sources = map[string]manifest.Source{}
	for k, v := range r.app.Manifest.Sources {
		m.Sources[k] = v
	}
	m.Sources["lens"] = manifest.Source{Label: "Lens", PaidAPI: &manifest.PaidAPI{
		Name: "Lens API", USDPerRequest: 0.05, PerRunRequests: 10, PerMonthUSD: 3, BackfillRequests: 10}}
	app := *r.app
	app.Manifest = &m
	r.app = &app
	r.instr.SourcesOn = `["demo","lens"]`
	m.Steps = slices.Clone(m.Steps)
	for i := range m.Steps {
		if m.Steps[i].ID == "collect" {
			m.Steps[i].Sources = "all"
		}
	}
}

// §8 layer 5: the ledger is one row per (instance, month, source), each
// charged at its own source's price and added to, never replaced.
func TestLedgerAddsPerSource(t *testing.T) {
	r := newRig(t)
	r.withSecondPaidSource()
	r.st.AddLedger(testInst, "2026-12", "lens", 1, 0.05) // an earlier run's lens charge
	out := `{"paid":{"demo":3,"lens":2}}`
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "x")
		r.writeOut(f, "output.json", out)
		return stepbox.Result{}, nil
	}
	r.run("collect")
	want := map[string][2]float64{
		"2026-11/demo": {0, 0},
		"2026-12/demo": {3, 0.03},
		"2026-12/lens": {3, 0.15}, // 1 before + 2 now, 5 cents each
	}
	got := r.ledgerRows()
	for k, w := range want {
		g := got[k]
		if g[0] != w[0] || g[1] < w[1]-1e-9 || g[1] > w[1]+1e-9 {
			t.Fatalf("%s: requests %v, usd %v; want %v, %v (ledger %v)", k, g[0], g[1], w[0], w[1], got)
		}
	}
	// A second step adds to the same rows and makes no new ones.
	out = `{"paid":{"demo":4}}`
	cs := r.cs("collect")
	cs.Attempt = 2
	r.runCS(cs)
	got = r.ledgerRows()
	if g := got["2026-12/demo"]; g[0] != 7 || g[1] < 0.0699 || g[1] > 0.0701 {
		t.Fatalf("demo after a second charge: %v", g)
	}
	if g := got["2026-12/lens"]; g[0] != 3 || g[1] < 0.1499 || g[1] > 0.1501 {
		t.Fatalf("lens changed by a step that did not use it: %v", g)
	}
	if len(got) != 3 {
		t.Fatalf("ledger %v, want 3 rows", got)
	}
	// The month's total is the sum over the sources; another month is apart.
	if usd, _ := r.st.MonthUSD(testInst, "2026-12"); usd < 0.2199 || usd > 0.2201 {
		t.Fatalf("month total %v, want 0.22", usd)
	}
	if usd, _ := r.st.MonthUSD(testInst, "2027-01"); usd != 0 {
		t.Fatalf("next month total %v", usd)
	}
}

// §8 layer 5 "raise to $1 for this month": a month's override is the ceiling of
// that month only. With the ledger at the manifest's $5 the step does not start;
// with December raised to $10 it does, with a cap that ends where the raised
// ceiling does; in January the manifest's ceiling is back.
func TestCeilingOverrideOnlyThisMonth(t *testing.T) {
	collect := func(r *rig, month string, spent float64) (CodeResult, []string) {
		t.Helper()
		var caps []string
		r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			caps = append(caps, envOf(s)["APP_PAID_DEMO_PER_RUN"])
			writeDB(t, filepath.Join(f.Dir(), "state", "state.db"), "x")
			return stepbox.Result{}, nil
		}
		r.st.AddLedger(testInst, month, "demo", int(spent*100+0.5), spent)
		return r.run("collect"), caps
	}
	at := func(r *rig, y int, mo time.Month) {
		r.exec = NewCodeExecutor(r.box, r.st, r.eg, r.data, func() time.Time { return time.Date(y, mo, 17, 9, 0, 0, 0, time.UTC) })
		r.exec.broker = r.br
	}
	t.Run("at the manifest ceiling the step does not start", func(t *testing.T) {
		r := newRig(t)
		res, caps := collect(r, "2026-12", 5)
		if res.Outcome.Class != ClassBudgetHit || !res.CeilingReached || len(caps) != 0 {
			t.Fatalf("outcome %+v, reached %v, caps %v", res.Outcome, res.CeilingReached, caps)
		}
	})
	t.Run("this month's raise lets the step start and ends where it ends", func(t *testing.T) {
		r := newRig(t)
		r.instr.CeilingOverride = `{"2026-12":10}`
		res, caps := collect(r, "2026-12", 5)
		if !res.Outcome.OK() || res.CeilingReached || len(caps) != 1 || caps[0] != "20" {
			t.Fatalf("outcome %+v, reached %v, caps %v; want a run with the per-run cap", res.Outcome, res.CeilingReached, caps)
		}
		// $9.95 spent of the raised $10: 5 requests left.
		r = newRig(t)
		r.instr.CeilingOverride = `{"2026-12":10}`
		if _, caps := collect(r, "2026-12", 9.95); len(caps) != 1 || caps[0] != "5" {
			t.Fatalf("caps %v, want 5", caps)
		}
		// The raised ceiling is reached like any other.
		r = newRig(t)
		r.instr.CeilingOverride = `{"2026-12":10}`
		if res, caps := collect(r, "2026-12", 10); res.Outcome.Class != ClassBudgetHit || !res.CeilingReached || len(caps) != 0 {
			t.Fatalf("outcome %+v, caps %v", res.Outcome, caps)
		}
	})
	t.Run("another month has the manifest's ceiling again", func(t *testing.T) {
		r := newRig(t)
		r.instr.CeilingOverride = `{"2026-12":10}`
		at(r, 2027, time.January)
		res, caps := collect(r, "2027-01", 5)
		if res.Outcome.Class != ClassBudgetHit || !res.CeilingReached || len(caps) != 0 {
			t.Fatalf("January with December's override: outcome %+v, caps %v", res.Outcome, caps)
		}
		// And the month before it is no more raised than the next.
		r = newRig(t)
		r.instr.CeilingOverride = `{"2026-12":10}`
		at(r, 2026, time.November)
		if res, _ := collect(r, "2026-11", 5); res.Outcome.Class != ClassBudgetHit {
			t.Fatalf("November with December's override: %+v", res.Outcome)
		}
	})
}

// The picked skills are not put in the environment: the step reads them from in/_skill_runs/index.json. The declared type decides, not the
// shape of the stored value.
func TestStepEnvLeavesSkillsOut(t *testing.T) {
	declared := map[string]manifest.Param{"watched": {Type: manifest.ParamSkills}, "note": {Type: "string"}}
	for name, row := range map[string]string{
		"a list":   `{"note":"hi","watched":["a","plugin:b"]}`,
		"a string": `{"note":"hi","watched":"a"}`,
		"too long": `{"note":"hi","watched":"` + strings.Repeat("a", 2000) + `"}`,
	} {
		env, err := stepEnv(row, declared, nil)
		if err != nil || !slices.Equal(env, []string{"APP_PARAM_NOTE=hi"}) {
			t.Errorf("%s: env %.200q, err %v", name, env, err)
		}
	}
}

package apps

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
)

var testNow = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

// fakeAudit records every event; failOn ("" = none, "*" = all) makes the
// recorder fail for that action; onRecord runs before each write.
type fakeAudit struct {
	mu       sync.Mutex
	events   []broker.CredEvent
	failOn   string
	onRecord func(broker.CredEvent)
}

func (f *fakeAudit) RecordCred(e broker.CredEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onRecord != nil {
		f.onRecord(e)
	}
	if f.failOn == "*" || f.failOn == e.Action {
		return errors.New("audit down")
	}
	f.events = append(f.events, e)
	return nil
}

func (f *fakeAudit) actions() []string {
	var out []string
	for _, e := range f.events {
		out = append(out, e.Action)
	}
	return out
}

// appActions is actions without the rows about the permission record, which a
// confirm, an update and a pause write beside their own row
// (TestPermissionRowsNameTheRecord).
func (f *fakeAudit) appActions() []string {
	return slices.DeleteFunc(f.actions(), func(a string) bool { return strings.HasPrefix(a, "app_permission_") })
}

// fixtureCatalog loads the fixture app from the catalog package's testdata,
// with edit applied to its app.yaml text.
func fixtureCatalog(t *testing.T, edit func(string) string) *catalog.Catalog {
	t.Helper()
	root := fstest.MapFS{}
	src := os.DirFS("catalog/testdata/fixture")
	err := fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(src, p)
		if p == "app.yaml" && edit != nil {
			b = []byte(edit(string(b)))
		}
		root["fixture/"+p] = &fstest.MapFile{Data: b}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	c := catalog.New(root)
	if errs := c.Errors(); len(errs) != 0 {
		t.Fatalf("fixture catalog: %v", errs)
	}
	return c
}

func replaceOnce(t *testing.T, s, old, new string) string {
	t.Helper()
	if !strings.Contains(s, old) {
		t.Fatalf("fixture has no %q", old)
	}
	return strings.Replace(s, old, new, 1)
}

// growing is v1.1.0: one more AWS action, so it asks for more.
func growing(t *testing.T) *catalog.Catalog {
	return fixtureCatalog(t, func(y string) string {
		y = replaceOnce(t, y, "version: 1.0.0", "version: 1.1.0")
		return replaceOnce(t, y, "        - ce:GetTags\n", "        - ce:GetTags\n        - ce:GetDimensionValues\n")
	})
}

// moved is v1.0.1: the same needs, a later time of day.
func moved(t *testing.T) *catalog.Catalog {
	return fixtureCatalog(t, func(y string) string {
		y = replaceOnce(t, y, "version: 1.0.0", "version: 1.0.1")
		return replaceOnce(t, y, `default: "0 7 * * 1"`, `default: "0 8 * * 1"`)
	})
}

type rig struct {
	svc   *Service
	st    *store.Store
	au    *fakeAudit
	data  string
	proj  needs.Project
	pmu   sync.Mutex
	known map[string]bool
	now   time.Time // the clock of the service and of the store
	perr  error     // what reading a project fails with
}

// fixtureIdentity is who a connection of a test project signs in as when the
// test does not say it.
func fixtureIdentity(c needs.AWSConn) string {
	switch {
	case c.Identity != "" || c.AccountID == "":
		return c.Identity
	case c.Kind == needs.KindSSODirect:
		return "AWSReservedSSO_ReadOnly"
	}
	return "arn:aws:iam::" + c.AccountID + ":role/reader"
}

func newRig(t *testing.T, cat *catalog.Catalog) *rig {
	t.Helper()
	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &rig{st: st, au: &fakeAudit{}, data: data, known: map[string]bool{"proj": true, "other": true}, now: testNow}
	r.proj = needs.Project{
		AWSConnections:  []needs.AWSConn{{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1"}},
		Account:         "work",
		AccountHasToken: true,
		EffectiveEgress: needs.Egress{Open: true},
	}
	r.svc = New(Config{
		Store: st, Catalog: cat, DataDir: data, Audit: r.au,
		Project: func(name string) (needs.Project, error) {
			r.pmu.Lock()
			defer r.pmu.Unlock()
			if !r.known[name] {
				return needs.Project{}, ErrNoProject
			}
			if r.perr != nil {
				return needs.Project{}, r.perr
			}
			p := r.proj
			p.AWSConnections = slices.Clone(p.AWSConnections)
			for i, c := range p.AWSConnections {
				p.AWSConnections[i].Identity = fixtureIdentity(c)
			}
			return p, nil
		},
		Now:     r.clock,
		AppRole: roleOf,
	})
	st.SetClock(r.clock)
	return r
}

func (r *rig) clock() time.Time {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	return r.now
}

func (r *rig) at(now time.Time) {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	r.now = now
}

func (r *rig) enable(t *testing.T, project string) store.Instance {
	t.Helper()
	res, err := r.svc.Preview(project, "fixture", nil)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	in, err := r.svc.Enable(project, "fixture", nil, nil, res.NeedsHash, "web")
	if err != nil {
		t.Fatalf("Enable: %v", err)
	}
	return in
}

func (r *rig) instanceDir(id string) string { return filepath.Join(r.data, "apps", id) }

func TestEnableWritesAuditBeforeInstance(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	var instanceAtAudit = -1
	r.au.onRecord = func(e broker.CredEvent) {
		list, _ := r.st.ListInstances()
		instanceAtAudit = len(list)
	}
	in, err := r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web")
	if err != nil {
		t.Fatal(err)
	}
	if instanceAtAudit != 0 {
		t.Fatalf("instances present when the audit row was written: %d, want 0", instanceAtAudit)
	}
	if len(r.au.appActions()) != 1 {
		t.Fatalf("audit rows = %+v", r.au.events)
	}
	e := r.au.events[0]
	if e.Action != "app_enable" || e.Kind != "app" || e.Name != "proj/fixture" || e.Actor != "web" {
		t.Fatalf("audit event %+v", e)
	}
	for _, want := range []string{"v1.0.0", res.NeedsHash[:12], "prod", "123456789012"[:4], "ce:GetCostAndUsage"} {
		if !strings.Contains(e.Detail, want) {
			t.Errorf("detail %q lacks %q", e.Detail, want)
		}
	}
	if len(e.Detail) > 200 {
		t.Errorf("detail is %d bytes, the audit keeps 200", len(e.Detail))
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(in.ID) {
		t.Errorf("id %q", in.ID)
	}
	got, err := r.st.GetInstance(in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || got.Paused != "" || got.Version != "1.0.0" || got.NeedsHash != res.NeedsHash ||
		got.Project != "proj" || got.App != "fixture" || got.ScheduleHHMM != "07:00" {
		t.Errorf("instance %+v", got)
	}
	if got.Picks != `{"demo":"prod"}` || got.SourcesOn != `["demo"]` || got.Params != `{"window_days":30}` {
		t.Errorf("picks %s sources %s params %s", got.Picks, got.SourcesOn, got.Params)
	}
	// What was confirmed is kept in a form Grows can use.
	m, err := ConfirmedManifest(got)
	if err != nil || m.App != "fixture" || m.Version != "1.0.0" || len(m.Sources["demo"].AWS.Actions) != 2 {
		t.Fatalf("ConfirmedManifest = %+v, %v", m, err)
	}
}

func TestEnableAuditFailureLeavesNoInstance(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	res, _ := r.svc.Preview("proj", "fixture", nil)
	r.au.failOn = "app_enable"
	if _, err := r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web"); err == nil {
		t.Fatal("Enable succeeded with the audit down")
	}
	if list, _ := r.st.ListInstances(); len(list) != 0 {
		t.Fatalf("instance written with the audit down: %+v", list)
	}
	// With the audit back, the same confirm works.
	r.au.failOn = ""
	if _, err := r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web"); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestEnableBindsWhatWasShown(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	// A hash the person never saw.
	if _, err := r.svc.Enable("proj", "fixture", nil, nil, "0000", "web"); !errors.Is(err, ErrNeedsChanged) {
		t.Fatalf("stale hash err = %v", err)
	}
	// The project changes between preview and confirm: the connection goes away.
	res, _ := r.svc.Preview("proj", "fixture", nil)
	r.pmu.Lock()
	r.proj.AWSConnections = []needs.AWSConn{{Name: "dev", Kind: needs.KindAssumeRole, AccountID: "999999999999", Region: "us-east-1"}}
	r.pmu.Unlock()
	if _, err := r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web"); !errors.Is(err, ErrNeedsChanged) {
		t.Fatalf("changed project err = %v", err)
	}
	if len(r.au.events) != 0 {
		t.Errorf("a refused confirm wrote audit rows: %+v", r.au.events)
	}
	if list, _ := r.st.ListInstances(); len(list) != 0 {
		t.Errorf("a refused confirm made an instance: %+v", list)
	}
}

func TestEnableRefusals(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	if _, err := r.svc.Preview("proj", "nope", nil); !errors.Is(err, ErrNoSuchApp) {
		t.Errorf("unknown app: %v", err)
	}
	if _, err := r.svc.Preview("ghost", "fixture", nil); !errors.Is(err, ErrNoProject) {
		t.Errorf("unknown project: %v", err)
	}
	// Two connections and no pick: the person has to choose.
	r.pmu.Lock()
	r.proj.AWSConnections = append(r.proj.AWSConnections, needs.AWSConn{Name: "dev", Kind: needs.KindAssumeRole, AccountID: "999999999999", Region: "us-east-1"})
	r.pmu.Unlock()
	res, _ := r.svc.Preview("proj", "fixture", nil)
	if _, err := r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web"); !errors.Is(err, ErrNeedsPick) {
		t.Errorf("no pick: %v", err)
	}
	picks := map[string]string{"demo": "dev"}
	res, _ = r.svc.Preview("proj", "fixture", picks)
	in, err := r.svc.Enable("proj", "fixture", picks, nil, res.NeedsHash, "web")
	if err != nil || in.Picks != `{"demo":"dev"}` {
		t.Fatalf("with a pick: %+v %v", in, err)
	}
	// Already on.
	if _, err := r.svc.Enable("proj", "fixture", picks, nil, res.NeedsHash, "web"); !errors.Is(err, ErrAlreadyEnabled) {
		t.Errorf("twice: %v", err)
	}
}

func TestEnableParams(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	res, _ := r.svc.Preview("proj", "fixture", nil)
	for name, params := range map[string]map[string]any{
		"unknown name": {"nope": 1},
		"wrong type":   {"window_days": "thirty"},
		"bool as text": {"note": true},
	} {
		if _, err := r.svc.Enable("proj", "fixture", nil, params, res.NeedsHash, "web"); !errors.Is(err, ErrBadParam) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(r.au.events) != 0 {
		t.Errorf("refused params wrote audit rows: %+v", r.au.events)
	}
	in, err := r.svc.Enable("proj", "fixture", nil, map[string]any{"window_days": 7, "note": "hi"}, res.NeedsHash, "web")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(in.Params), &got); err != nil || got["window_days"] != float64(7) || got["note"] != "hi" {
		t.Errorf("params = %s %v", in.Params, err)
	}
}

func TestDisableKeepsData(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	dir := r.instanceDir(in.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.db")
	if err := os.WriteFile(statePath, []byte("rows"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.st.InsertRun(store.Run{ID: "r1", InstanceID: in.ID, Trigger: "now", State: store.StateSucceeded, AppVersion: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	r.au.events = nil

	if err := r.svc.Disable("proj", "fixture", "web"); err != nil {
		t.Fatal(err)
	}
	got, _ := r.st.GetInstance(in.ID)
	if got.Enabled {
		t.Error("still enabled")
	}
	if b, err := os.ReadFile(statePath); err != nil || string(b) != "rows" {
		t.Errorf("state file after disable: %q %v", b, err)
	}
	if runs, _ := r.st.ListRuns(in.ID, 0); len(runs) != 1 {
		t.Errorf("runs after disable: %d", len(runs))
	}
	if a := r.au.actions(); len(a) != 1 || a[0] != "app_disable" || r.au.events[0].Name != "proj/fixture" || r.au.events[0].Actor != "web" {
		t.Errorf("audit %+v", r.au.events)
	}
	// Turning off what is off changes nothing and writes nothing.
	if err := r.svc.Disable("proj", "fixture", "web"); err != nil || len(r.au.events) != 1 {
		t.Errorf("second disable: err %v, audit %d", err, len(r.au.events))
	}
	if err := r.svc.Disable("proj", "nope", "web"); !errors.Is(err, ErrNoInstance) {
		t.Errorf("no instance: %v", err)
	}
}

func TestReenableContinues(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	dir := r.instanceDir(in.ID)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "state.db"), []byte("rows"), 0o600)
	r.st.InsertRun(store.Run{ID: "r1", InstanceID: in.ID, Trigger: "now", State: store.StateSucceeded, AppVersion: "1.0.0"})
	if err := r.svc.Disable("proj", "fixture", "web"); err != nil {
		t.Fatal(err)
	}

	again := r.enable(t, "proj")
	if again.ID != in.ID || !again.CreatedAt.Equal(in.CreatedAt) {
		t.Fatalf("re-enable made a new instance: %q then %q", in.ID, again.ID)
	}
	got, _ := r.st.GetInstance(in.ID)
	if !got.Enabled {
		t.Error("not enabled again")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "state.db")); err != nil || string(b) != "rows" {
		t.Errorf("state after re-enable: %q %v", b, err)
	}
	if runs, _ := r.st.ListRuns(in.ID, 0); len(runs) != 1 {
		t.Errorf("runs after re-enable: %d", len(runs))
	}
	if list, _ := r.st.ListInstances(); len(list) != 1 {
		t.Errorf("instances = %d", len(list))
	}
	if a := r.au.appActions(); len(a) != 3 || a[2] != "app_enable" {
		t.Errorf("audit actions %v", a)
	}
}

func seedInstanceData(t *testing.T, r *rig, in store.Instance) {
	t.Helper()
	dir := r.instanceDir(in.ID)
	if err := os.MkdirAll(filepath.Join(dir, "runs", "r1", "report"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "state.db"), []byte("rows"), 0o600)
	os.WriteFile(filepath.Join(dir, "runs", "r1", "report", "report.md"), []byte("# hi"), 0o600)
	for i, id := range []string{"r1", "r2"} {
		started := time.Date(2026, 12, 1+i, 8, 0, 0, 0, time.UTC)
		if err := r.st.InsertRun(store.Run{ID: id, InstanceID: in.ID, Trigger: "schedule", State: store.StateSucceeded,
			AppVersion: "1.0.0", StartedAt: started, CreatedAt: started}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.st.AddLedger(in.ID, "2026-12", "demo", 3, 0.03); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteNeedsFactsConfirm(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	seedInstanceData(t, r, in)
	r.au.events = nil

	facts, token, err := r.svc.DeleteFacts("proj", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if facts.Runs != 2 || facts.Reports != 1 || facts.StateBytes != 4 || token == "" {
		t.Fatalf("facts %+v token %q", facts, token)
	}
	if _, again, _ := r.svc.DeleteFacts("proj", "fixture"); again != token {
		t.Errorf("token is not stable: %q then %q", token, again)
	}

	for name, tok := range map[string]string{"none": "", "wrong": "deadbeef"} {
		if err := r.svc.Delete("proj", "fixture", tok, "web"); !errors.Is(err, ErrFactsChanged) {
			t.Errorf("%s token: err = %v", name, err)
		}
	}
	if _, err := os.Stat(r.instanceDir(in.ID)); err != nil {
		t.Errorf("folder gone after a refused delete: %v", err)
	}
	if _, err := r.st.GetInstance(in.ID); err != nil {
		t.Errorf("instance gone after a refused delete: %v", err)
	}
	if len(r.au.events) != 0 {
		t.Errorf("refused deletes wrote audit rows: %+v", r.au.events)
	}

	// The facts moved on since the warning: another run happened.
	r.st.InsertRun(store.Run{ID: "r3", InstanceID: in.ID, Trigger: "now", State: store.StateSucceeded,
		AppVersion: "1.0.0", StartedAt: testNow, CreatedAt: testNow})
	if err := r.svc.Delete("proj", "fixture", token, "web"); !errors.Is(err, ErrFactsChanged) {
		t.Fatalf("stale token: err = %v", err)
	}
	_, token, _ = r.svc.DeleteFacts("proj", "fixture")

	// The audit is down: nothing is removed.
	r.au.failOn = "app_delete"
	if err := r.svc.Delete("proj", "fixture", token, "web"); err == nil {
		t.Fatal("Delete succeeded with the audit down")
	}
	if _, err := os.Stat(r.instanceDir(in.ID)); err != nil {
		t.Errorf("folder removed with the audit down: %v", err)
	}
	if _, err := r.st.GetInstance(in.ID); err != nil {
		t.Errorf("instance removed with the audit down: %v", err)
	}
	r.au.failOn = ""

	if err := r.svc.Delete("proj", "fixture", token, "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.instanceDir(in.ID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("folder still there: %v", err)
	}
	if _, err := r.st.GetInstance(in.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("instance still there: %v", err)
	}
	if runs, _ := r.st.ListRuns(in.ID, 0); len(runs) != 0 {
		t.Errorf("runs still there: %d", len(runs))
	}
	if a := r.au.actions(); len(a) != 1 || a[0] != "app_delete" {
		t.Fatalf("audit %v", a)
	}
	if e := r.au.events[0]; e.Name != "proj/fixture" || e.Actor != "web" || !strings.Contains(e.Detail, "3 runs") {
		t.Errorf("event %+v", e)
	}
	if err := r.svc.Delete("proj", "fixture", token, "web"); !errors.Is(err, ErrNoInstance) {
		t.Errorf("delete twice: %v", err)
	}
}

func TestDeleteRefusedWhileRunning(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	if err := r.st.InsertRun(store.Run{ID: "live", InstanceID: in.ID, Trigger: store.TriggerTrial, State: store.StateRunning,
		AppVersion: "1.0.0", NeedsHash: in.NeedsHash, StartedAt: testNow}); err != nil {
		t.Fatal(err)
	}
	_, token, err := r.svc.DeleteFacts("proj", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	r.au.events = nil
	if err := r.svc.Delete("proj", "fixture", token, "web"); !errors.Is(err, store.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	if len(r.au.events) != 0 {
		t.Errorf("a refused delete wrote audit rows: %+v", r.au.events)
	}
}

func TestUpgradeGrowthPauses(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	// A second project that has the app turned off keeps the pause too.
	other := r.enable(t, "other")
	r.svc.Disable("other", "fixture", "web")
	r.au.events = nil

	r.svc.SetCatalog(growing(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{in.ID, other.ID} {
		got, _ := r.st.GetInstance(id)
		if got.Paused != "need_reconfirm" || got.PauseReason == "" {
			t.Errorf("%s: paused %q reason %q", id, got.Paused, got.PauseReason)
		}
		if got.Version != "1.0.0" {
			t.Errorf("%s: version moved to %s before the person confirmed", id, got.Version)
		}
	}
	if a := r.au.appActions(); len(a) != 2 || a[0] != "app_paused" || a[1] != "app_paused" {
		t.Fatalf("audit %v", a)
	}
	if e := r.au.events[0]; e.Kind != "app" || !strings.Contains(e.Detail, "1.1.0") {
		t.Errorf("event %+v", e)
	}
	// A second load of the same catalog does not pause or write again.
	if err := r.svc.OnCatalogLoad(); err != nil || len(r.au.appActions()) != 2 {
		t.Errorf("second load: err %v, audit rows %d", err, len(r.au.appActions()))
	}
	if strings.Contains(strings.ToLower(r.au.events[0].Detail), "profile") {
		t.Errorf("detail says profile: %q", r.au.events[0].Detail)
	}
}

func TestUpgradeWithoutGrowthUpdatesQuietly(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.au.events = nil

	r.svc.SetCatalog(moved(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got, _ := r.st.GetInstance(in.ID)
	if got.Paused != "" || got.Version != "1.0.1" || !got.Enabled {
		t.Fatalf("instance %+v", got)
	}
	m, err := ConfirmedManifest(got)
	if err != nil || m.Version != "1.0.1" || m.Schedule.Default != "0 8 * * 1" {
		t.Errorf("confirmed manifest %+v %v", m, err)
	}
	res, _ := r.svc.Preview("proj", "fixture", nil)
	if got.NeedsHash != res.NeedsHash {
		t.Errorf("needs hash %s, a fresh resolution gives %s", got.NeedsHash, res.NeedsHash)
	}
	if got.ScheduleHHMM != "07:00" {
		t.Errorf("the person's time of day changed to %s", got.ScheduleHHMM)
	}
	if got.SourcesOn != `["demo"]` || got.Picks != `{"demo":"prod"}` {
		t.Errorf("sources on %s picks %s", got.SourcesOn, got.Picks)
	}
	if a := r.au.appActions(); len(a) != 1 || a[0] != "app_upgrade" || !strings.Contains(r.au.events[0].Detail, "1.0.0") ||
		!strings.Contains(r.au.events[0].Detail, "1.0.1") {
		t.Errorf("audit %+v", r.au.events)
	}
	// Growth is measured against what was confirmed, not against the last
	// upgrade: 1.1.0 over the confirmed 1.0.1 still grows.
	r.svc.SetCatalog(growing(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "need_reconfirm" {
		t.Errorf("after growth: %+v", got)
	}
}

// A catalog that is back to something that asks for no more than was confirmed
// ends a wait the catalog caused.
func TestUpgradeBackToConfirmedEndsTheWait(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.svc.SetCatalog(growing(t))
	r.svc.OnCatalogLoad()
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "need_reconfirm" {
		t.Fatalf("growth did not pause: %+v", got)
	}
	r.svc.SetCatalog(moved(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "" || got.PauseReason != "" || got.Version != "1.0.1" {
		t.Errorf("rollback did not end the wait: %+v", got)
	}
}

func TestUpgradeEdges(t *testing.T) {
	// Same version: no change, no audit row.
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.au.events = nil
	r.svc.SetCatalog(fixtureCatalog(t, nil))
	if err := r.svc.OnCatalogLoad(); err != nil || len(r.au.events) != 0 {
		t.Errorf("same version: err %v audit %d", err, len(r.au.events))
	}
	// An app that left the catalog is left as it is.
	r.svc.SetCatalog(catalog.New(fstest.MapFS{}))
	if err := r.svc.OnCatalogLoad(); err != nil || len(r.au.events) != 0 {
		t.Errorf("app gone: err %v audit %d", err, len(r.au.events))
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "" || got.Version != "1.0.0" {
		t.Errorf("instance changed: %+v", got)
	}

	// The audit is down: a quiet upgrade changes nothing, and says so.
	r.svc.SetCatalog(moved(t))
	r.au.failOn = "*"
	if err := r.svc.OnCatalogLoad(); err == nil {
		t.Error("no error with the audit down")
	}
	if got, _ := r.st.GetInstance(in.ID); got.Version != "1.0.0" {
		t.Errorf("upgraded with the audit down: %+v", got)
	}
	// A growth pause tightens, so it holds even when the audit cannot be
	// written; the error still comes back.
	r.svc.SetCatalog(growing(t))
	if err := r.svc.OnCatalogLoad(); err == nil {
		t.Error("no error with the audit down")
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "need_reconfirm" {
		t.Errorf("not paused with the audit down: %+v", got)
	}
}

func TestReconfirmAudited(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	// Nothing to confirm yet.
	res, _ := r.svc.Preview("proj", "fixture", nil)
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); !errors.Is(err, ErrNotPaused) {
		t.Errorf("not paused: %v", err)
	}
	r.svc.SetCatalog(growing(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	r.au.events = nil
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Summary, "ce:GetDimensionValues") && !containsStr(res.Actions, "ce:GetDimensionValues") {
		t.Fatalf("preview does not show the new action: %v", res.Actions)
	}

	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, "stale", "web"); !errors.Is(err, ErrNeedsChanged) {
		t.Errorf("stale hash: %v", err)
	}
	r.au.failOn = "app_reconfirm"
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); err == nil {
		t.Error("Reconfirm succeeded with the audit down")
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "need_reconfirm" || got.Version != "1.0.0" {
		t.Errorf("changed with the audit down: %+v", got)
	}
	r.au.failOn = ""

	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "bearer"); err != nil {
		t.Fatal(err)
	}
	got, _ := r.st.GetInstance(in.ID)
	if got.Paused != "" || got.PauseReason != "" || got.Version != "1.1.0" || got.NeedsHash != res.NeedsHash || !got.Enabled {
		t.Fatalf("instance %+v", got)
	}
	m, _ := ConfirmedManifest(got)
	if m == nil || len(m.Sources["demo"].AWS.Actions) != 3 {
		t.Errorf("confirmed manifest %+v", m)
	}
	if a := r.au.appActions(); len(a) != 1 || a[0] != "app_reconfirm" || r.au.events[0].Actor != "bearer" ||
		r.au.events[0].Name != "proj/fixture" || !strings.Contains(r.au.events[0].Detail, "1.1.0") {
		t.Errorf("audit %+v", r.au.events)
	}
	// Once confirmed, the upgrade is not asked again.
	r.au.events = nil
	if err := r.svc.OnCatalogLoad(); err != nil || len(r.au.events) != 0 {
		t.Errorf("load after confirm: err %v audit %d", err, len(r.au.events))
	}
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestReenableAfterGrowthIsAFreshConfirm(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.svc.Disable("proj", "fixture", "web")
	r.svc.SetCatalog(growing(t))
	r.svc.OnCatalogLoad()
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "need_reconfirm" {
		t.Fatalf("not paused: %+v", got)
	}
	// Turning it on again shows the new summary, so that confirm clears the pause.
	again := r.enable(t, "proj")
	if again.ID != in.ID {
		t.Fatalf("new instance %s", again.ID)
	}
	got, _ := r.st.GetInstance(in.ID)
	if got.Paused != "" || got.Version != "1.1.0" || !got.Enabled {
		t.Errorf("after re-enable: %+v", got)
	}
}

func TestRaiseCeiling(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.st.SetPaused(in.ID, "budget_ceiling", "monthly limit")
	r.st.AddLedger(in.ID, "2026-12", "demo", 500, 5) // the month is at its ceiling
	r.au.events = nil

	// The fixture's ceiling is $5 a month; the raise is to twice that, this month only.
	if err := r.svc.RaiseCeiling("proj", "fixture", "2026-12", 5, "web"); !errors.Is(err, ErrCeilingMismatch) {
		t.Errorf("wrong amount: %v", err)
	}
	for _, month := range []string{"2026-11", "2027-01", "December", ""} {
		if err := r.svc.RaiseCeiling("proj", "fixture", month, 10, "web"); !errors.Is(err, ErrBadMonth) {
			t.Errorf("month %q: %v", month, err)
		}
	}
	r.au.failOn = "app_ceiling_raise"
	if err := r.svc.RaiseCeiling("proj", "fixture", "2026-12", 10, "web"); err == nil {
		t.Error("raised with the audit down")
	}
	if got, _ := r.st.GetInstance(in.ID); got.CeilingOverride != "{}" || got.Paused != "budget_ceiling" {
		t.Errorf("changed with the audit down: %+v", got)
	}
	r.au.failOn = ""

	if err := r.svc.RaiseCeiling("proj", "fixture", "2026-12", 10, "web"); err != nil {
		t.Fatal(err)
	}
	got, _ := r.st.GetInstance(in.ID)
	if got.CeilingOverride != `{"2026-12":10}` {
		t.Errorf("override %s", got.CeilingOverride)
	}
	if got.Paused != "" {
		t.Errorf("the ceiling pause stayed: %q", got.Paused)
	}
	if a := r.au.actions(); len(a) != 1 || a[0] != "app_ceiling_raise" || !strings.Contains(r.au.events[0].Detail, "2026-12") ||
		!strings.Contains(r.au.events[0].Detail, "$10.00") {
		t.Errorf("audit %+v", r.au.events)
	}
	// A different pause is not the ceiling's to clear.
	r2 := newRig(t, fixtureCatalog(t, nil))
	in2 := r2.enable(t, "proj")
	r2.st.AddLedger(in2.ID, "2026-12", "demo", 500, 5)
	r2.st.SetPaused(in2.ID, "need_reconfirm", "asks for more")
	if err := r2.svc.RaiseCeiling("proj", "fixture", "2026-12", 10, "web"); err != nil {
		t.Fatal(err)
	}
	if got, _ := r2.st.GetInstance(in2.ID); got.Paused != "need_reconfirm" || got.CeilingOverride != `{"2026-12":10}` {
		t.Errorf("another pause was cleared: %+v", got)
	}
}

func TestRaiseCeilingNeedsAPaidSource(t *testing.T) {
	cat := fixtureCatalog(t, nil)
	r := newRig(t, cat)
	in := r.enable(t, "proj")
	// The demo source is off in this instance: no paid API is on, so no ceiling.
	r.st.SetConfirmed(in.ID, store.Confirmed{Version: in.Version, ConfirmedNeeds: in.ConfirmedNeeds, NeedsHash: in.NeedsHash, SourcesOn: "[]"})
	if err := r.svc.RaiseCeiling("proj", "fixture", "2026-12", 10, "web"); !errors.Is(err, ErrNoCeiling) {
		t.Errorf("err = %v", err)
	}
}

func TestProjectDeleteRefusedWhileInstanceExists(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	if err := r.svc.CheckProjectDelete("proj"); err != nil {
		t.Fatalf("no instance: %v", err)
	}
	in := r.enable(t, "proj")
	if err := r.svc.CheckProjectDelete("proj"); !errors.Is(err, ErrProjectHasApps) {
		t.Fatalf("enabled: %v", err)
	}
	// Turned off still counts: its data and history are there.
	r.svc.Disable("proj", "fixture", "web")
	err := r.svc.CheckProjectDelete("proj")
	if !errors.Is(err, ErrProjectHasApps) {
		t.Fatalf("disabled: %v", err)
	}
	if !strings.Contains(err.Error(), "project") || strings.Contains(strings.ToLower(err.Error()), "profile") {
		t.Errorf("message %q", err)
	}
	// Another project is not held back.
	if err := r.svc.CheckProjectDelete("other"); err != nil {
		t.Errorf("other project: %v", err)
	}
	// Deleting the app frees the project.
	_, token, _ := r.svc.DeleteFacts("proj", "fixture")
	if err := r.svc.Delete("proj", "fixture", token, "web"); err != nil {
		t.Fatal(err)
	}
	if err := r.st.Close(); err != nil {
		t.Fatal(err)
	}
	_ = in
}

func TestMessagesSayProject(t *testing.T) {
	for _, err := range []error{ErrNoProject, ErrNoSuchApp, ErrNoInstance, ErrNeedsChanged, ErrNeedsPick, ErrAlreadyEnabled,
		ErrBadParam, ErrNotPaused, ErrFactsChanged, ErrCeilingMismatch, ErrBadMonth, ErrNoCeiling, ErrProjectHasApps} {
		if strings.Contains(strings.ToLower(err.Error()), "profile") {
			t.Errorf("%q says profile", err)
		}
	}
}

// withParam is the fixture with one more setting that has no default.
func withParam(t *testing.T, version string, extra string) *catalog.Catalog {
	return fixtureCatalog(t, func(y string) string {
		y = replaceOnce(t, y, "version: 1.0.0", "version: "+version)
		return replaceOnce(t, y, "params:\n", "params:\n"+extra)
	})
}

const requiredParam = "  region_label:\n    type: string\n    label: Region label\n"
const defaultedParam = "  top_n:\n    type: number\n    default: 5\n    label: How many\n"

// An upgrade that adds a setting nobody has answered cannot run as it is: it
// waits for a confirm, and the confirm takes the answer.
func TestUpgradeNewRequiredParamPausesAndReconfirmTakesIt(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.svc.SetCatalog(withParam(t, "1.0.2", requiredParam))
	r.au.events = nil
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got, _ := r.st.GetInstance(in.ID)
	if got.Paused != "need_reconfirm" || got.Version != "1.0.0" {
		t.Fatalf("instance %+v", got)
	}
	if a := r.au.actions(); len(a) != 1 || a[0] != "app_paused" {
		t.Errorf("audit %v", a)
	}
	res, _ := r.svc.Preview("proj", "fixture", nil)
	// The confirm without the answer is refused and changes nothing.
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); !errors.Is(err, ErrBadParam) {
		t.Fatalf("no answer: %v", err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "need_reconfirm" {
		t.Fatalf("changed by a refused confirm: %+v", got)
	}
	if err := r.svc.Reconfirm("proj", "fixture", nil, map[string]any{"region_label": "eu"}, res.NeedsHash, "web"); err != nil {
		t.Fatal(err)
	}
	got, _ = r.st.GetInstance(in.ID)
	var params map[string]any
	json.Unmarshal([]byte(got.Params), &params)
	if got.Paused != "" || got.Version != "1.0.2" || params["region_label"] != "eu" || params["window_days"] != float64(30) {
		t.Errorf("after confirm: %+v params %v", got, params)
	}
}

// A new setting with a default is filled in by a quiet upgrade.
func TestUpgradeNewDefaultedParamIsFilled(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.svc.SetCatalog(withParam(t, "1.0.2", defaultedParam))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got, _ := r.st.GetInstance(in.ID)
	var params map[string]any
	json.Unmarshal([]byte(got.Params), &params)
	if got.Paused != "" || got.Version != "1.0.2" || params["top_n"] != float64(5) {
		t.Errorf("instance %+v params %v", got, params)
	}
}

// Money is growth: a higher monthly limit pauses the upgrade for a confirm.
func TestUpgradeHigherCapPauses(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.svc.SetCatalog(fixtureCatalog(t, func(y string) string {
		y = replaceOnce(t, y, "version: 1.0.0", "version: 1.0.3")
		return replaceOnce(t, y, "per_month_usd: 5", "per_month_usd: 9")
	}))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "need_reconfirm" || got.Version != "1.0.0" {
		t.Fatalf("instance %+v", got)
	}
}

// The catalog going back to the version that was confirmed ends the wait, even
// though the instance's version already equals the catalog's.
func TestRollbackToConfirmedVersionClearsTheWait(t *testing.T) {
	orig := fixtureCatalog(t, nil)
	r := newRig(t, orig)
	in := r.enable(t, "proj")
	r.svc.SetCatalog(growing(t))
	r.svc.OnCatalogLoad()
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "need_reconfirm" || got.Version != "1.0.0" {
		t.Fatalf("growth did not pause: %+v", got)
	}
	r.svc.SetCatalog(orig)
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "" || got.PauseReason != "" || got.Version != "1.0.0" {
		t.Errorf("wait not cleared: %+v", got)
	}
}

// ---- slice B review fixes ----

// sourcesCatalog is the fixture with one more always-on source ("extra", a host
// only), at the given version; dropExtra leaves it out.
func sourcesCatalog(t *testing.T, version string, withExtra bool) *catalog.Catalog {
	return fixtureCatalog(t, func(y string) string {
		y = replaceOnce(t, y, "version: 1.0.0", "version: "+version)
		if !withExtra {
			return y
		}
		return replaceOnce(t, y, "sources:\n  demo:", "sources:\n  extra:\n    label: Extra\n    egress:\n      - example.com\n  demo:")
	})
}

// I1: a source the person never confirmed is not turned on by an upgrade, even
// when the project grew a connection since.
func TestUpgradeNeverTurnsOnAnUnconfirmedSource(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	// The project has no AWS connection: the demo source is off when confirmed.
	r.proj.AWSConnections = nil
	in := r.enable(t, "proj")
	if in.SourcesOn != "[]" {
		t.Fatalf("sources on = %s, want none", in.SourcesOn)
	}
	// Later the project gets a connection, then a version that asks for nothing new.
	r.proj.AWSConnections = []needs.AWSConn{{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1"}}
	r.au.events = nil
	r.svc.SetCatalog(moved(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got, _ := r.st.GetInstance(in.ID)
	if got.Paused != "need_reconfirm" || got.Version != "1.0.0" || got.NeedsHash != in.NeedsHash || got.SourcesOn != "[]" {
		t.Fatalf("an upgrade turned on or hashed a source nobody confirmed: %+v", got)
	}
	if a := r.au.actions(); len(a) != 1 || a[0] != "app_paused" {
		t.Errorf("audit %v", a)
	}
	// The person confirms what is now shown: the source is on, with the connection.
	res, _ := r.svc.Preview("proj", "fixture", nil)
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.SourcesOn != `["demo"]` || got.Picks != `{"demo":"prod"}` || got.Paused != "" {
		t.Errorf("after confirm: %+v", got)
	}
}

// A connection whose account changed since the confirm is not what was shown.
func TestUpgradePausesWhenTheConnectionChanged(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.proj.AWSConnections = []needs.AWSConn{{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"}}
	r.svc.SetCatalog(moved(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != "need_reconfirm" || got.Version != "1.0.0" || got.NeedsHash != in.NeedsHash {
		t.Fatalf("instance %+v", got)
	}
}

// A source the new version dropped does not stay in sources_on.
func TestUpgradeRewritesSourcesOnFromTheResolution(t *testing.T) {
	r := newRig(t, sourcesCatalog(t, "1.0.0", true))
	in := r.enable(t, "proj")
	if in.SourcesOn != `["demo","extra"]` {
		t.Fatalf("sources on = %s", in.SourcesOn)
	}
	r.svc.SetCatalog(sourcesCatalog(t, "1.0.1", false))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got, _ := r.st.GetInstance(in.ID)
	if got.Paused != "" || got.Version != "1.0.1" || got.SourcesOn != `["demo"]` {
		t.Fatalf("instance %+v", got)
	}
	res, _ := r.svc.Preview("proj", "fixture", nil)
	if got.NeedsHash != res.NeedsHash {
		t.Errorf("hash %s, a fresh resolution gives %s", got.NeedsHash, res.NeedsHash)
	}
}

// Minor 2: the system actor of a catalog-driven row is "culibox".
func TestCatalogRowsUseTheSystemActor(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.enable(t, "proj")
	r.au.events = nil
	r.svc.SetCatalog(moved(t))
	r.svc.OnCatalogLoad()
	r.svc.SetCatalog(growing(t))
	r.svc.OnCatalogLoad()
	if a := r.au.appActions(); len(a) != 2 || a[0] != "app_upgrade" || a[1] != "app_paused" {
		t.Fatalf("audit %v", a)
	}
	for _, e := range r.au.events {
		if e.Actor != "culibox" {
			t.Errorf("%s actor %q, want culibox", e.Action, e.Actor)
		}
	}
}

// Minor 4: one checked helper for an instance folder.
func TestInstanceDirChecksTheID(t *testing.T) {
	got, err := InstanceDir("/data", "0123456789abcdef")
	if err != nil || got != filepath.Join("/data", "apps", "0123456789abcdef") {
		t.Fatalf("InstanceDir = %q, %v", got, err)
	}
	for _, bad := range []string{"", "../etc", "0123456789ABCDEF", "0123456789abcde", "0123456789abcdef0", "01234567/9abcdef", "apps.db"} {
		if _, err := InstanceDir("/data", bad); err == nil {
			t.Errorf("id %q accepted", bad)
		}
	}
}

// Minor 8: a text setting is short and has no control characters.
func TestEnableParamsAreBoundedText(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	res, _ := r.svc.Preview("proj", "fixture", nil)
	for name, v := range map[string]string{
		"newline":  "a\nb",
		"NUL":      "a\x00b",
		"tab":      "a\tb",
		"escape":   "\x1b[31m",
		"too long": strings.Repeat("x", 1025),
	} {
		if _, err := r.svc.Enable("proj", "fixture", nil, map[string]any{"note": v}, res.NeedsHash, "web"); !errors.Is(err, ErrBadParam) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(r.au.events) != 0 {
		t.Errorf("a refused setting wrote audit rows: %+v", r.au.events)
	}
	ok := strings.Repeat("é", 512) // 1024 bytes
	if _, err := r.svc.Enable("proj", "fixture", nil, map[string]any{"note": ok}, res.NeedsHash, "web"); err != nil {
		t.Errorf("a 1024-byte setting was refused: %v", err)
	}
}

// The instance's own full-access acceptance (slice F stores it with a confirm)
// is one of the choices behind its hash: an upgrade that asks for nothing new
// keeps it and the hash it binds, and does not pause.
func TestUpgradeKeepsTheInstancesFullAccessAck(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.proj.AWSConnections = []needs.AWSConn{{Name: "sso", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1", FullAccessAck: "d1"}}
	in := r.enable(t, "proj")
	if in.Acks != "{}" {
		t.Fatalf("Enable stored acks %s; nothing accepts one yet", in.Acks)
	}
	m, err := ConfirmedManifest(in)
	if err != nil {
		t.Fatal(err)
	}
	acks := map[string]string{"sso": "d1"}
	acked, err := needs.ResolveConfirmedAcked(m, r.proj, map[string]string{"demo": "sso"}, []string{"demo"}, acks)
	if err != nil || !acked.Sources[0].Acked {
		t.Fatalf("acked resolution %+v %v", acked, err)
	}
	if err := r.st.SetConfirmed(in.ID, store.Confirmed{Version: in.Version, ConfirmedNeeds: in.ConfirmedNeeds,
		NeedsHash: acked.NeedsHash, Params: in.Params, Picks: in.Picks, SourcesOn: in.SourcesOn, Acks: `{"sso":"d1"}`}); err != nil {
		t.Fatal(err)
	}
	r.svc.SetCatalog(moved(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got, _ := r.st.GetInstance(in.ID)
	if got.Paused != "" || got.Version != "1.0.1" || got.Acks != `{"sso":"d1"}` {
		t.Fatalf("after an upgrade asking for nothing new: %+v", got)
	}
	nm, _ := ConfirmedManifest(got)
	want, _ := needs.ResolveConfirmedAcked(nm, r.proj, map[string]string{"demo": "sso"}, []string{"demo"}, acks)
	if got.NeedsHash != want.NeedsHash {
		t.Errorf("needs hash %s, the acked resolution gives %s", got.NeedsHash, want.NeedsHash)
	}
}

// Until a confirm carries the person's tick (slice F), Reconfirm keeps no
// earlier acceptance: a step on a wider-than-read-only set stays refused.
func TestReconfirmWithoutTheAckDropsIt(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.proj.AWSConnections = []needs.AWSConn{{Name: "sso", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1", FullAccessAck: "d1"}}
	in := r.enable(t, "proj")
	if err := r.st.SetConfirmed(in.ID, store.Confirmed{Version: in.Version, ConfirmedNeeds: in.ConfirmedNeeds,
		NeedsHash: in.NeedsHash, Params: in.Params, Picks: in.Picks, SourcesOn: in.SourcesOn, Acks: `{"sso":"d1"}`}); err != nil {
		t.Fatal(err)
	}
	r.svc.SetCatalog(growing(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Sources[0].AckRequired || res.Sources[0].Acked {
		t.Fatalf("preview source %+v; want the ack asked again", res.Sources[0])
	}
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.Acks != "{}" {
		t.Fatalf("acks after a Reconfirm without the tick: %s", got.Acks)
	}
}

// LiveNeeds (I1): the instance's stored choices against the project as it is
// now, and whether that is still what the person confirmed. The runner checks
// it before every step; the approval check (E5) uses the same function.
func TestLiveNeedsComparesWithTheConfirm(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	m, err := ConfirmedManifest(in)
	if err != nil {
		t.Fatal(err)
	}
	res, same, err := LiveNeeds(m, r.proj, in)
	if err != nil || !same || res.NeedsHash != in.NeedsHash {
		t.Fatalf("unchanged project: same %v, err %v", same, err)
	}
	for name, edit := range map[string]func(p *needs.Project){
		"another account":       func(p *needs.Project) { p.AWSConnections[0].AccountID = "210987654321" },
		"sso_direct":            func(p *needs.Project) { p.AWSConnections[0].Kind = needs.KindSSODirect },
		"another agent account": func(p *needs.Project) { p.Account = "home" },
	} {
		p := r.proj
		p.AWSConnections = append([]needs.AWSConn(nil), r.proj.AWSConnections...)
		edit(&p)
		if _, same, err := LiveNeeds(m, p, in); err != nil || same {
			t.Errorf("%s: same %v, err %v; want a change", name, same, err)
		}
	}
	bare := in
	bare.NeedsHash = ""
	if _, same, err := LiveNeeds(m, r.proj, bare); err != nil || same {
		t.Errorf("no stored hash: same %v, err %v; want never the same", same, err)
	}
	for name, edit := range map[string]func(in *store.Instance){
		"picks":      func(in *store.Instance) { in.Picks = `{"demo":` },
		"sources on": func(in *store.Instance) { in.SourcesOn = `["demo"` },
		"acks":       func(in *store.Instance) { in.Acks = `{"prod":` },
	} {
		bad := in
		edit(&bad)
		if _, same, err := LiveNeeds(m, r.proj, bad); !errors.Is(err, ErrStoredChoices) || same {
			t.Errorf("%s unreadable: same %v, err %v; want ErrStoredChoices", name, same, err)
		}
	}
}

// Slice F's card needs the month's money in one call: what is spent, the
// ceiling that holds this month (raised or not), and what "raise" would set.
// The pause class is the instance's own Paused.
func TestBudgetExposesWhatTheCardNeeds(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	month := testNow.Format("2006-01")

	near := func(got, want float64) bool { return got > want-1e-6 && got < want+1e-6 }
	b, err := r.svc.Budget("proj", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if b.Month != month || !b.HasCeiling || !near(b.SpentUSD, 0) || !near(b.CeilingUSD, 5) || !near(b.BaseUSD, 5) || !near(b.RaiseToUSD, 10) || b.Raised {
		t.Fatalf("fresh: %+v", b)
	}

	r.st.AddLedger(in.ID, month, "demo", 500, 5)
	r.st.AddLedger(in.ID, "2026-11", "demo", 7, 0.07) // another month is not this month's spend
	r.st.SetPaused(in.ID, PausedBudgetCeiling, "this month's paid-API limit is reached")
	b, _ = r.svc.Budget("proj", "fixture")
	if !near(b.SpentUSD, 5) || !near(b.CeilingUSD, 5) || b.Raised {
		t.Fatalf("at the ceiling: %+v", b)
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != PausedBudgetCeiling {
		t.Fatalf("pause class %q", got.Paused)
	}

	// The raise is what the card's button sends: the ceiling is now the raised one.
	if err := r.svc.RaiseCeiling("proj", "fixture", month, b.RaiseToUSD, "web"); err != nil {
		t.Fatal(err)
	}
	b, _ = r.svc.Budget("proj", "fixture")
	if !near(b.CeilingUSD, 10) || !near(b.BaseUSD, 5) || !near(b.RaiseToUSD, 10) || !b.Raised || !near(b.SpentUSD, 5) {
		t.Fatalf("after the raise: %+v", b)
	}

	// An override of another month is not this month's: the ceiling stays the
	// base and nothing is shown as raised.
	r2 := newRig(t, fixtureCatalog(t, nil))
	in2 := r2.enable(t, "proj")
	r2.st.SetCeilingOverride(in2.ID, "2026-11", 20)
	if b, _ := r2.svc.Budget("proj", "fixture"); !near(b.CeilingUSD, 5) || !near(b.BaseUSD, 5) || b.Raised {
		t.Fatalf("with November's override: %+v", b)
	}
	// Raised means above the base: an override equal to it raises nothing.
	r2.st.SetCeilingOverride(in2.ID, "2026-12", 5)
	if b, _ := r2.svc.Budget("proj", "fixture"); !near(b.CeilingUSD, 5) || b.Raised {
		t.Fatalf("with an override equal to the base: %+v", b)
	}
	// With no paid source on, there is no ceiling to show.
	r.st.SetConfirmed(in.ID, store.Confirmed{Version: in.Version, ConfirmedNeeds: in.ConfirmedNeeds, NeedsHash: in.NeedsHash, SourcesOn: "[]"})
	if b, err := r.svc.Budget("proj", "fixture"); err != nil || b.HasCeiling || b.CeilingUSD != 0 || b.RaiseToUSD != 0 {
		t.Fatalf("no paid source: %+v, %v", b, err)
	}
	if _, err := r.svc.Budget("proj", "nothing"); !errors.Is(err, ErrNoInstance) {
		t.Fatalf("unknown app: %v", err)
	}
}

func TestMonthCeiling(t *testing.T) {
	m := &manifest.Manifest{Sources: map[string]manifest.Source{
		"a": {PaidAPI: &manifest.PaidAPI{PerMonthUSD: 5}},
		"b": {PaidAPI: &manifest.PaidAPI{PerMonthUSD: 3}},
		"c": {},
	}}
	for _, c := range []struct {
		name           string
		on             []string
		override       string
		base, effectiv float64
	}{
		{"sum of the sources that are on", []string{"a", "b", "c"}, "{}", 8, 8},
		{"a source that is off adds nothing", []string{"a"}, "{}", 5, 5},
		{"this month's override", []string{"a"}, `{"2026-12":10}`, 5, 10},
		{"another month's override", []string{"a"}, `{"2026-11":10}`, 5, 5},
		{"unreadable override never raises", []string{"a"}, `{`, 5, 5},
		{"a non-positive override never lowers", []string{"a"}, `{"2026-12":-1}`, 5, 5},
		{"no paid source", []string{"c"}, "{}", 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			base, eff := MonthCeiling(m, c.on, c.override, "2026-12")
			if base != c.base || eff != c.effectiv {
				t.Fatalf("base %v, effective %v; want %v, %v", base, eff, c.base, c.effectiv)
			}
		})
	}
}

// RaiseCeiling raises only a ceiling the month has reached, and only once.
func TestRaiseCeilingRefusesWhatNeedsNoRaise(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.st.SetPaused(in.ID, PausedBudgetCeiling, "monthly limit")
	r.au.events = nil
	r.st.AddLedger(in.ID, "2026-12", "demo", 490, 4.90)
	if err := r.svc.RaiseCeiling("proj", "fixture", "2026-12", 10, "web"); !errors.Is(err, ErrNothingToRaise) {
		t.Fatalf("with room left: %v", err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.CeilingOverride != "{}" || got.Paused != PausedBudgetCeiling || len(r.au.events) != 0 {
		t.Fatalf("a refused raise changed %+v, audit %+v", got, r.au.events)
	}
	// At the ceiling it goes through; a second raise has nothing left to give.
	r.st.AddLedger(in.ID, "2026-12", "demo", 10, 0.10)
	if err := r.svc.RaiseCeiling("proj", "fixture", "2026-12", 10, "web"); err != nil {
		t.Fatal(err)
	}
	r.st.AddLedger(in.ID, "2026-12", "demo", 500, 5) // spent up to the raised $10
	r.st.SetPaused(in.ID, PausedBudgetCeiling, "monthly limit")
	if err := r.svc.RaiseCeiling("proj", "fixture", "2026-12", 10, "web"); !errors.Is(err, ErrCeilingAlreadyRaised) {
		t.Fatalf("raised twice: %v", err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.Paused != PausedBudgetCeiling {
		t.Fatalf("the pause was cleared by a refused raise: %+v", got)
	}
}

// A budget_ceiling pause is the month's: once a new month has room it ends by
// itself, audited. Nothing else that pauses an instance is touched.
func TestResumeIfNewMonth(t *testing.T) {
	const reason = "this month's paid-API limit is reached"
	dec := testNow
	jan := time.Date(2027, 1, 4, 7, 0, 0, 0, time.UTC)
	setup := func(t *testing.T, kind string) (*rig, store.Instance) {
		r := newRig(t, fixtureCatalog(t, nil))
		in := r.enable(t, "proj")
		r.st.AddLedger(in.ID, "2026-12", "demo", 500, 5) // December is at its ceiling
		r.st.SetPaused(in.ID, kind, reason)
		r.au.events = nil
		in, _ = r.st.GetInstance(in.ID)
		return r, in
	}
	t.Run("a new month clears the ceiling pause, audited", func(t *testing.T) {
		r, in := setup(t, PausedBudgetCeiling)
		got, err := r.svc.ResumeIfNewMonth(in, jan)
		if err != nil || got.Paused != "" || got.PauseReason != "" {
			t.Fatalf("got %+v, %v", got, err)
		}
		if stored, _ := r.st.GetInstance(in.ID); stored.Paused != "" {
			t.Fatalf("stored %+v", stored)
		}
		if len(r.au.events) != 1 {
			t.Fatalf("audit %+v", r.au.events)
		}
		e := r.au.events[0]
		if e.Action != ActionResumed || e.Name != "proj/fixture" || e.Detail != "a new month started" {
			t.Fatalf("audit row %+v", e)
		}
	})
	t.Run("the same month stays paused", func(t *testing.T) {
		r, in := setup(t, PausedBudgetCeiling)
		got, err := r.svc.ResumeIfNewMonth(in, dec)
		if err != nil || got.Paused != PausedBudgetCeiling || len(r.au.events) != 0 {
			t.Fatalf("got %+v, %v, audit %+v", got, err, r.au.events)
		}
		if stored, _ := r.st.GetInstance(in.ID); stored.Paused != PausedBudgetCeiling {
			t.Fatalf("stored %+v", stored)
		}
	})
	t.Run("less than one request of room stays paused", func(t *testing.T) {
		r, in := setup(t, PausedBudgetCeiling)
		r.st.AddLedger(in.ID, "2027-01", "demo", 499, 4.995)
		got, _ := r.svc.ResumeIfNewMonth(in, jan)
		if got.Paused != PausedBudgetCeiling || len(r.au.events) != 0 {
			t.Fatalf("got %+v, audit %+v", got, r.au.events)
		}
	})
	t.Run("a month raised and spent again stays paused", func(t *testing.T) {
		r, in := setup(t, PausedBudgetCeiling)
		r.st.AddLedger(in.ID, "2027-01", "demo", 500, 5)
		if got, _ := r.svc.ResumeIfNewMonth(in, jan); got.Paused != PausedBudgetCeiling {
			t.Fatalf("got %+v", got)
		}
	})
	for _, kind := range []string{PausedNeedReconfirm, "migration_failed"} {
		t.Run(kind+" is never cleared", func(t *testing.T) {
			r, in := setup(t, kind)
			got, err := r.svc.ResumeIfNewMonth(in, jan)
			if err != nil || got.Paused != kind || len(r.au.events) != 0 {
				t.Fatalf("got %+v, %v, audit %+v", got, err, r.au.events)
			}
			if stored, _ := r.st.GetInstance(in.ID); stored.Paused != kind || stored.PauseReason != reason {
				t.Fatalf("stored %+v", stored)
			}
		})
	}
	t.Run("a pause that changed since is not cleared", func(t *testing.T) {
		r, in := setup(t, PausedBudgetCeiling)
		r.st.SetPaused(in.ID, PausedNeedReconfirm, "the project changed") // in is stale
		got, _ := r.svc.ResumeIfNewMonth(in, jan)
		if got.Paused != PausedNeedReconfirm || len(r.au.events) != 0 {
			t.Fatalf("got %+v, audit %+v", got, r.au.events)
		}
		if stored, _ := r.st.GetInstance(in.ID); stored.Paused != PausedNeedReconfirm || stored.PauseReason != "the project changed" {
			t.Fatalf("stored %+v", stored)
		}
	})
	t.Run("an app with no paid source on has no ceiling to wait for", func(t *testing.T) {
		r, in := setup(t, PausedBudgetCeiling)
		r.st.SetConfirmed(in.ID, store.Confirmed{Version: in.Version, ConfirmedNeeds: in.ConfirmedNeeds, NeedsHash: in.NeedsHash, SourcesOn: "[]"})
		if got, _ := r.svc.ResumeIfNewMonth(in, dec); got.Paused != "" || len(r.au.events) != 1 {
			t.Fatalf("got %+v, audit %+v", got, r.au.events)
		}
	})
	t.Run("with the audit down it stays paused", func(t *testing.T) {
		r, in := setup(t, PausedBudgetCeiling)
		r.au.failOn = ActionResumed
		got, err := r.svc.ResumeIfNewMonth(in, jan)
		if err == nil || got.Paused != PausedBudgetCeiling {
			t.Fatalf("got %+v, %v", got, err)
		}
		if stored, _ := r.st.GetInstance(in.ID); stored.Paused != PausedBudgetCeiling {
			t.Fatalf("stored %+v", stored)
		}
	})
}

// namesOf is n different skill names of 100 characters.
func namesOf(n int) []any {
	out := []any{}
	for i := range n {
		out = append(out, fmt.Sprintf("s%03d", i)+strings.Repeat("x", 96))
	}
	return out
}

const skillsParam = "  watched:\n    type: skills\n    label: Skills\n"

// storedList is the setting watched of a stored params row, nil when the row has none.
func storedList(t *testing.T, row string) []any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(row), &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["watched"]; !ok {
		return nil
	}
	return got["watched"].([]any)
}

func TestEnableSkillsParam(t *testing.T) {
	r := newRig(t, withParam(t, "1.0.0", skillsParam))
	res, _ := r.svc.Preview("proj", "fixture", nil)
	// Nothing picked is a setting nobody answered.
	for name, params := range map[string]map[string]any{"not given": nil, "empty list": {"watched": []any{}}} {
		_, err := r.svc.Enable("proj", "fixture", nil, params, res.NeedsHash, "web")
		if !errors.Is(err, ErrBadParam) || !strings.Contains(err.Error(), `"watched" needs a value`) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for name, v := range map[string]any{
		"a string":   "a",
		"a number":   3,
		"null":       nil,
		"bad name":   []any{"a b"},
		"twice":      []any{"a", "a"},
		"501 names":  namesOf(501),
		"not a name": []any{true},
	} {
		if _, err := r.svc.Enable("proj", "fixture", nil, map[string]any{"watched": v}, res.NeedsHash, "web"); !errors.Is(err, ErrBadParam) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(r.au.events) != 0 {
		t.Errorf("a refused setting wrote audit rows: %+v", r.au.events)
	}
	// 500 names of 100 characters are far over maxParamBytes, which bounds a text only.
	in, err := r.svc.Enable("proj", "fixture", nil, map[string]any{"watched": namesOf(500)}, res.NeedsHash, "web")
	if err != nil {
		t.Fatal(err)
	}
	if got := storedList(t, in.Params); !reflect.DeepEqual(got, namesOf(500)) {
		t.Errorf("stored %d names", len(got))
	}
}

// A stored list is checked as a given one is: what breaks the rule counts as no answer.
func TestResolveStoredSkills(t *testing.T) {
	long, err := json.Marshal(map[string]any{"watched": namesOf(501)})
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{
		"a string": `{"watched":"a"}`, "bad name": `{"watched":["a/b"]}`, "twice": `{"watched":["a","a"]}`,
		"empty": `{"watched":[]}`, "501 names": string(long), "a number": `{"watched":[1]}`,
	}
	of := func(p manifest.Param) *manifest.Manifest {
		return &manifest.Manifest{Params: map[string]manifest.Param{"watched": p}}
	}
	required := of(manifest.Param{Type: "skills"})
	optional := of(manifest.Param{Type: "skills", Optional: true})
	defaulted := of(manifest.Param{Type: "skills", Default: []any{"d"}})
	for name, row := range rows {
		if _, err := resolveParams(required, row, nil); !errors.Is(err, ErrBadParam) {
			t.Errorf("%s, required: err = %v", name, err)
		}
		if got, err := resolveParams(optional, row, nil); err != nil || got != "{}" {
			t.Errorf("%s, optional: %.80s %v", name, got, err)
		}
		if got, err := resolveParams(defaulted, row, nil); err != nil || got != `{"watched":["d"]}` {
			t.Errorf("%s, default: %.80s %v", name, got, err)
		}
	}
	// A good stored list stays, in the order it was picked.
	if got, err := resolveParams(defaulted, `{"watched":["b","a"]}`, nil); err != nil || got != `{"watched":["b","a"]}` {
		t.Errorf("good row: %s %v", got, err)
	}
	// Unpicking everything does not leave the old list behind.
	if got, err := resolveParams(optional, `{"watched":["a"]}`, map[string]any{"watched": []any{}}); err != nil || got != "{}" {
		t.Errorf("cleared, optional: %s %v", got, err)
	}
	if got, err := resolveParams(required, `{"watched":["a"]}`, map[string]any{"watched": []any{}}); !errors.Is(err, ErrBadParam) {
		t.Errorf("cleared, required: %s %v", got, err)
	}
}

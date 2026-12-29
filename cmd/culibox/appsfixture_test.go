//go:build appsfixture

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
	"github.com/culiops/culibox/internal/web"
)

// fxAWSConfig is the host AWS config the fixture's sso_direct connections read
// their account from (local file, no network).
const fxAWSConfig = `[profile fx-full]
sso_account_id = 111122223333
sso_region = us-east-1
sso_start_url = https://fixture.awsapps.com/start
sso_role_name = Fixture

[profile fx-open]
sso_account_id = 444455556666
sso_region = us-east-1
sso_start_url = https://fixture.awsapps.com/start
sso_role_name = Fixture

[profile fx-unread]
sso_account_id = 111122223333
sso_region = us-east-1
sso_start_url = https://fixture.awsapps.com/start
sso_role_name = Fixture
`

// markFixtureHome makes dir a fixture home, as the kit does before it starts the server.
func markFixtureHome(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, fxHomeMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// startFixture runs the engine the way serve does, with the fixture world.
func startFixture(t *testing.T, dir string) (*appsEngine, appsDeps) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfg, []byte(fxAWSConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", cfg)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "none"))
	prev := appsFixture
	appsFixture = newAppsFixture("1")
	t.Cleanup(func() { appsFixture = prev })
	d, _, _ := appsTestDeps(t)
	if dir != "" {
		d.dataDir = dir
	}
	markFixtureHome(t, d.dataDir)
	eng := startApps(d)
	t.Cleanup(func() { eng.Begin(); eng.Wait(5 * time.Second) })
	return eng, d
}

func TestAppsFixtureSeedsEveryCardState(t *testing.T) {
	eng, deps := startFixture(t, "")
	if eng.Svc == nil {
		t.Fatal("no service")
	}
	// A fixture home is seeded and never started: no background pass, so no step can run.
	if eng.cancel != nil {
		t.Fatal("the engine of a fixture home was started")
	}
	if a, ok := eng.Svc.Catalog().Get("fixture"); !ok || a.Version == "" {
		t.Fatal("the fixture catalog has no fixture app")
	}
	byProject := func(p string) store.Instance {
		t.Helper()
		in, err := eng.Store.FindInstance(p, "fixture")
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		return in
	}
	// Bare projects have no instance: the Apps block shows "Not on".
	for _, p := range fxWorldList() {
		if p.seed == "" {
			if _, err := eng.Store.FindInstance(p.name, "fixture"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("%s: a bare project has an instance (%v)", p.name, err)
			}
		}
	}
	// Trial: on, not approved, no run yet.
	in := byProject("fx-trial")
	if !in.Enabled || in.Paused != "" || in.ApprovedHash != "" {
		t.Errorf("fx-trial: %+v", in)
	}
	if runs, _ := eng.Store.ListRuns(in.ID, 0); len(runs) != 0 {
		t.Errorf("fx-trial has %d runs", len(runs))
	}
	// Waiting: a finished trial that Approve accepts.
	in = byProject("fx-waiting")
	tr, err := eng.Store.LatestTrial(in.ID)
	if err != nil {
		t.Fatalf("fx-waiting trial: %v", err)
	}
	if _, err := eng.Svc.Approvable("fx-waiting", "fixture", tr.ID); err != nil || in.ApprovedHash != "" {
		t.Errorf("fx-waiting: approvable %v, approved %q", err, in.ApprovedHash)
	}
	// The hostile reports sit on a trial that waits for Approve, so the check sees the Approve box beside them.
	for p, want := range map[string]string{"fx-hostile-ov": "Overlay attempt", "fx-hostile-lf": "Label attempt"} {
		in := byProject(p)
		tr, err := eng.Store.LatestTrial(in.ID)
		if err != nil {
			t.Fatalf("%s trial: %v", p, err)
		}
		if _, err := eng.Svc.Approvable(p, "fixture", tr.ID); err != nil || in.ApprovedHash != "" {
			t.Errorf("%s: approvable %v, approved %q", p, err, in.ApprovedHash)
		}
		root, _ := apps.InstanceDir(deps.dataDir, in.ID)
		b, err := os.ReadFile(filepath.Join(root, "runs", tr.ID, "report", "report.md"))
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s: trial report %q (%v)", p, b, err)
		}
	}
	// Approved ones carry the hash they were approved under.
	for _, p := range []string{"fx-approved", "fx-signin", "fx-running", "fx-drift", "fx-unread", "fx-gone", "fx-hostile", "fx-unmet", "fx-choose", "fx-noaccess"} {
		in := byProject(p)
		if in.ApprovedHash == "" || in.ApprovedHash != in.NeedsHash || !in.Enabled {
			t.Errorf("%s is not approved: %+v", p, in)
		}
	}
	// The pauses and the off one.
	for p, paused := range map[string]string{"fx-ceiling": apps.PausedBudgetCeiling, "fx-reconfirm": apps.PausedNeedReconfirm, "fx-role": apps.PausedNeedReconfirm, "fx-migration": apps.PausedMigrationFailed} {
		if in := byProject(p); in.Paused != paused {
			t.Errorf("%s paused %q, want %q", p, in.Paused, paused)
		}
	}
	if in := byProject("fx-off"); in.Enabled {
		t.Error("fx-off is on")
	}
	// The budget is over its ceiling, so the raise is offered.
	if b, err := eng.Svc.Budget("fx-ceiling", "fixture"); err != nil || !b.HasCeiling || b.SpentUSD < b.CeilingUSD {
		t.Errorf("fx-ceiling budget %+v, %v", b, err)
	}
	// A running run, and runs of every class on the history project.
	in = byProject("fx-running")
	if rr, _ := eng.Store.RunningRuns(); len(rr) != 2 || !slices.ContainsFunc(rr, func(r store.Run) bool { return r.InstanceID == in.ID }) ||
		!slices.ContainsFunc(rr, func(r store.Run) bool { return r.InstanceID == byProject("fx-running-full").ID }) {
		t.Errorf("running runs %+v", rr)
	}
	in = byProject("fx-approved")
	runs, err := eng.Store.ListRuns(in.ID, 0)
	if err != nil || len(runs) < 60 {
		t.Fatalf("fx-approved has %d runs (%v), want more than one page", len(runs), err)
	}
	classes := map[string]bool{}
	for _, r := range runs {
		classes[r.Class] = true
	}
	for _, c := range []string{"ok", "quota", "crash", "auth", "timeout", "denied_tool", "schema_invalid", "need_unmet", "check_failed", "skipped_vm_off", "skipped_paused", "skipped_missed"} {
		if !classes[c] {
			t.Errorf("fx-approved has no run of class %q", c)
		}
	}
	// The failed check has its report on disk.
	for _, r := range runs {
		if r.Class == "check_failed" {
			dir, _ := apps.InstanceDir(eng.deps.dataDir, in.ID)
			if _, err := os.Stat(filepath.Join(dir, "runs", r.ID, "report", "report.md")); err != nil {
				t.Errorf("the check_failed run has no report: %v", err)
			}
		}
	}
	// The world moves on after the seed: gone, drifted.
	if _, _, ok := (&fxProjects{real: eng.deps.projects, byName: fxCurrent}).GetWithBindings("fx-gone"); ok {
		t.Error("fx-gone still reads as a project")
	}
	// The role that was approved is still in the record, and the live one is another.
	if lv := eng.Svc.Live(byProject("fx-role")); lv.Request == nil || lv.Request.State != permission.Void {
		t.Errorf("fx-role: record %+v", lv.Request)
	} else if got := apps.SigningChanges(lv.Request, lv.Power); len(got) != 1 || !got[0].Approved ||
		!strings.HasSuffix(got[0].Was.Identity, "/culibox-reader") || !strings.HasSuffix(got[0].Now.Identity, "/culibox-auditor") {
		t.Errorf("fx-role: %+v", got)
	}
	var live config.Bindings
	_, live, _ = (&fxProjects{real: eng.deps.projects, byName: fxCurrent}).GetWithBindings("fx-drift")
	if len(live.AWSConns) != 1 || !strings.Contains(live.AWSConns[0].RoleARN, "210987654321") {
		t.Errorf("fx-drift bindings %+v: the account did not move on", live)
	}
}

// The approval's states, each on a project of its own: the days are the service's, counted from the day the seed gave the approval.
func TestAppsFixtureSeedsTheApprovalsDays(t *testing.T) {
	eng, _ := startFixture(t, "")
	now := fxNow()
	for project, want := range map[string]struct {
		open  bool
		renew bool
		why   string
		left  int // whole days to the end; ignored when the approval has none
		none  bool
	}{
		"fx-approved": {open: true, left: 89},
		"fx-ending":   {open: true, renew: true, left: 9},
		"fx-ended":    {renew: true, left: -1, why: "The approval ended on 20 Dec 2026"},
		"fx-forever":  {open: true, none: true},
		"fx-later":    {renew: true, left: 92, why: apps.ReasonNotYet},
	} {
		in, err := eng.Store.FindInstance(project, "fixture")
		if err != nil {
			t.Fatalf("%s: %v", project, err)
		}
		lv := eng.Svc.Live(in)
		open, why := apps.ApprovalDecision(in, lv)
		if lv.Request == nil {
			t.Fatalf("%s has no approval", project)
		}
		if open != want.open || !strings.HasPrefix(why, want.why) || apps.RenewOffered(in, lv) != want.renew {
			t.Errorf("%s: open %v (%q), renew %v", project, open, why, apps.RenewOffered(in, lv))
		}
		if ends := lv.Request.EndsAt; want.none != ends.IsZero() || !want.none && int(ends.Sub(now).Hours()/24) != want.left {
			t.Errorf("%s ends %v, now %v", project, ends, now)
		}
	}
	if fxShift.Load() != 0 {
		t.Error("the seed left the clock moved")
	}
}

// A connection named *-out is signed out until the mark says the sign-in was done.
func TestAppsFixtureSignInMark(t *testing.T) {
	eng, deps := startFixture(t, "")
	in, err := eng.Store.FindInstance("fx-missed", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := eng.Store.ListRuns(in.ID, 0)
	if err != nil || len(runs) == 0 || !slices.Equal(runner.SignedOutConnections(runs[0].Reason), []string{"ro-main"}) {
		t.Errorf("fx-missed runs %+v (%v), want the newest to have ended for ro-main's sign-in", runs, err)
	}
	read := func() broker.SignInState {
		c := schedule.Config{}
		appsFixture.Sched(&c)
		return c.SignInRead(t.Context(), config.AWSConnection{Name: "sso-out"}, fxNow()).State
	}
	if got := read(); got != broker.SignInExpired {
		t.Errorf("sso-out reads %v before the mark", got)
	}
	if err := os.WriteFile(filepath.Join(deps.dataDir, fxSignedInFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != broker.SignedIn {
		t.Errorf("sso-out reads %v with the mark", got)
	}
}

// The "two" mode: one approval that reads two connections, each with its own account and its own list.
func TestAppsFixtureTwoModeReadsTwoConnections(t *testing.T) {
	prev := appsFixture
	appsFixture = newAppsFixture("two")
	defer func() { appsFixture = prev }()
	d, _, _ := appsTestDeps(t)
	markFixtureHome(t, d.dataDir)
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	in, err := eng.Store.FindInstance("fx-two", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	lv := eng.Svc.Live(in)
	if lv.Request == nil || lv.Request.State != permission.Approved {
		t.Fatalf("fx-two is not approved: %+v", lv.Request)
	}
	got := map[string]string{}
	for _, x := range lv.Request.Power.Targets {
		got[x.Connection] = x.Account
	}
	if len(got) != 2 || got["ro-main"] != "123456789012" || got["ro-tags"] != "111122223333" {
		t.Errorf("the approval reads %v", got)
	}
	if _, err := eng.Store.FindInstance("fx-two-new", "fixture"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("fx-two-new has an instance (%v)", err)
	}
}

// A second start on the same data does not seed again.
func TestAppsFixtureSeedsOnce(t *testing.T) {
	dir := t.TempDir()
	eng, d := startFixture(t, dir)
	first, _ := eng.Store.ListInstances()
	eng.Begin()
	eng.Wait(5 * time.Second)
	d.dataDir = dir
	eng2 := startApps(d)
	defer func() { eng2.Begin(); eng2.Wait(5 * time.Second) }()
	second, _ := eng2.Store.ListInstances()
	if len(first) == 0 || len(first) != len(second) {
		t.Fatalf("instances %d then %d", len(first), len(second))
	}
}

// Nothing runs under the fixture: the scheduler is never started, so a slot
// cannot fire and no step can reach the box layer or the network.
func TestAppsFixtureStartsNothing(t *testing.T) {
	eng, _ := startFixture(t, "")
	if eng.Sched == nil {
		t.Fatal("no scheduler")
	}
	if rr, _ := eng.Store.RunningRuns(); len(rr) != 2 {
		t.Fatalf("the seed holds two running rows, got %d", len(rr))
	}
}

// The catalog-only mode seeds nothing and keeps the real projects.
func TestAppsFixtureCatalogMode(t *testing.T) {
	prev := appsFixture
	appsFixture = newAppsFixture("catalog")
	defer func() { appsFixture = prev }()
	d, _, _ := appsTestDeps(t)
	markFixtureHome(t, d.dataDir)
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	if list, _ := eng.Store.ListInstances(); len(list) != 0 {
		t.Fatalf("catalog mode seeded %d instances", len(list))
	}
	if _, ok := eng.Svc.Catalog().Get("fixture"); !ok {
		t.Fatal("no fixture app")
	}
	// The catalog is the only fixture effect: the engine starts as in a normal build (the step-box sweep,
	// retention, the scheduler), so a Run now or a schedule slot really runs.
	if eng.cancel == nil {
		t.Fatal("the engine of the catalog mode was not started")
	}
}

// The catalog mode runs on the real clock and the real web side: only the world and hosts modes
// move the clock to the fixture Monday morning.
func TestAppsFixtureCatalogModeKeepsTheRealClock(t *testing.T) {
	h := newAppsFixture("catalog")
	d, _, _ := appsTestDeps(t)
	markFixtureHome(t, d.dataDir)
	h.Deps(&d)
	var sc schedule.Config
	h.Sched(&sc)
	if sc.Clock != nil || sc.Location != nil || sc.SignInRead != nil {
		t.Errorf("the catalog mode set the scheduler's clock or sign-in read: %+v", sc)
	}
	w := &web.AppsEngine{}
	h.Web(w)
	if w.Now != nil || w.Location != nil || w.VMOffByHand != nil || w.StepMints != nil || w.OpenSession != nil || w.SSOConns != nil {
		t.Error("the catalog mode changed the web side")
	}
	// The world mode still moves the clock, so the two are told apart.
	hw := newAppsFixture("1")
	hw.Deps(&d)
	var scw schedule.Config
	hw.Sched(&scw)
	if scw.Clock == nil {
		t.Error("the world mode lost its fixture clock")
	}
}

// The Library page lists the apps of the same catalog the Apps block uses, so its "Turn on in" rows can be seen.
func TestAppsFixtureLibraryListsTheFixtureApp(t *testing.T) {
	prev := appsFixture
	appsFixture = newAppsFixture("catalog")
	defer func() { appsFixture = prev }()
	data := t.TempDir()
	markFixtureHome(t, data)
	st, _, _, err := newLibrary(data, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range st.List() {
		if e.Kind == library.KindApp && e.Name == "fixture" {
			return
		}
	}
	t.Fatal("the Library does not list the fixture app")
}

// Home guard: the fixture engages only in a data folder the kit marked (a regular file named apps-fixture-home). A tagged build with the
// variable set against any other folder, a real user's home included, changes nothing there: no seed, no fixture catalog, no clock.
func TestAppsFixtureRefusesAHomeWithoutTheMarker(t *testing.T) {
	prev := appsFixture
	appsFixture = newAppsFixture("1")
	defer func() { appsFixture = prev }()
	d, _, _ := appsTestDeps(t) // a fresh folder, no marker
	realCatalog, realProjects := d.catalog, d.projects
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	if list, _ := eng.Store.ListInstances(); len(list) != 0 {
		t.Fatalf("seeded %d instances into a folder with no marker", len(list))
	}
	if eng.Svc.Catalog() != realCatalog {
		t.Error("the fixture catalog replaced the real one")
	}
	// "running as normal" is true: the background passes were started (a fixture home never starts them).
	if eng.cancel == nil {
		t.Error("the engine of a folder with no marker was not started: the log says it runs as normal")
	}
	if eng.deps.projects != realProjects {
		t.Error("the fixture's projects replaced the real ones")
	}
	// Nothing else was written: only what a normal start writes (no run folders, no fixture files).
	if _, err := os.Stat(filepath.Join(d.dataDir, fxVMOffFile)); err == nil {
		t.Error("a fixture file was written")
	}
	// The Library of that folder does not list the fixture app either.
	st, _, _, err := newLibrary(d.dataDir, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range st.List() {
		if e.Kind == library.KindApp && e.Name == "fixture" {
			t.Error("the Library lists the fixture app in a folder with no marker")
		}
	}
}

// The marker is a plain file the kit wrote: not a folder, not a link (a link could point at a file in any folder).
func TestAppsFixtureHomeMarkerIsAPlainFile(t *testing.T) {
	root := t.TempDir()
	cases := map[string]func(dir string){
		"file":         func(dir string) { _ = os.WriteFile(filepath.Join(dir, fxHomeMarker), nil, 0o600) },
		"folder":       func(dir string) { _ = os.Mkdir(filepath.Join(dir, fxHomeMarker), 0o700) },
		"link to file": func(dir string) { _ = os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(dir, fxHomeMarker)) },
		"none":         func(dir string) {},
	}
	if err := os.WriteFile(filepath.Join(root, "elsewhere"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"file": true}
	for name, plant := range cases {
		dir := t.TempDir()
		plant(dir)
		if got := fxIsHome(dir); got != want[name] {
			t.Errorf("%s: fxIsHome = %v", name, got)
		}
	}
	if fxIsHome(filepath.Join(root, "no", "such")) {
		t.Error("a folder that is not there is a fixture home")
	}
}

// F7 fix round 1: a second mode, "hosts", whose app declares a website that is not on the default allow-list, so the card's add_host
// problem can be seen. Its own catalog and its own few projects: the main world keeps one app.
func TestAppsFixtureHostsModeHasAnAddHostProblem(t *testing.T) {
	prev := appsFixture
	appsFixture = newAppsFixture("hosts")
	defer func() { appsFixture = prev }()
	d, _, _ := appsTestDeps(t)
	markFixtureHome(t, d.dataDir)
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	live := func(project string) []needs.Unmet {
		t.Helper()
		in, err := eng.Store.FindInstance(project, "fixture")
		if err != nil {
			t.Fatalf("%s: %v", project, err)
		}
		m, err := apps.ConfirmedManifest(in)
		if err != nil {
			t.Fatal(err)
		}
		p, err := appsProject(eng.deps.projects, "", eng.deps.headless)(project)
		if err != nil {
			t.Fatal(err)
		}
		res, _, err := apps.LiveNeeds(m, p, in)
		if err != nil {
			t.Fatal(err)
		}
		return res.Unmet
	}
	const host = "api.ticketing.example.net"
	lost := live("fx-host-lost")
	if len(lost) != 1 || lost[0].Kind != needs.UnmetEgress || lost[0].Fix != needs.FixAddHost || lost[0].Host != host {
		t.Fatalf("fx-host-lost: %+v, want one egress problem for %s with the add_host fix", lost, host)
	}
	if ok := live("fx-host-ok"); len(ok) != 0 {
		t.Fatalf("fx-host-ok: %+v", ok)
	}
	if open := live("fx-host-open"); len(open) != 0 {
		t.Fatalf("fx-host-open (no bindings, open egress): %+v", open)
	}
	// A project the app was never turned on in, whose connection lacks the host: the enable preview says so (the dialog's unmet list).
	if _, err := eng.Store.FindInstance("fx-host-new", "fixture"); err == nil {
		t.Fatal("fx-host-new has an instance")
	}
	// The host is outside the default allow-list (the whole point of the mode), and the app declares it.
	if (needs.Egress{Allow: egress.DefaultAllow()}).Covers(host) {
		t.Fatalf("%s is on the default allow-list", host)
	}
	app, ok := eng.Svc.Catalog().Get("fixture")
	if !ok {
		t.Fatal("no fixture app")
	}
	res, err := needs.Resolve(app.Manifest, needs.Project{EffectiveEgress: needs.Egress{Open: true}}, nil)
	if err != nil || !slices.Contains(res.Hosts, host) {
		t.Fatalf("the hosts app does not declare the host: %v %+v", err, res)
	}
}

// The "unattended" mode sets the real thing up against a made-up account, and has two apps whose limit AWS no longer gives.
func TestAppsFixtureUnattendedMode(t *testing.T) {
	prev := appsFixture
	appsFixture = newAppsFixture("unattended")
	defer func() { appsFixture = prev }()
	cfg := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(cfg, []byte(fxAWSConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", cfg)
	d, _, _ := appsTestDeps(t)
	markFixtureHome(t, d.dataDir)
	audit := &lazyAudit{path: filepath.Join(d.dataDir, "audit.db")}
	defer audit.Close()
	conn := roConn("ro-main", fxAcct).config()
	conn.Elevate = &config.AWSElevate{RoleARN: fxRole("culibox-writer")}
	d.unattended = startUnattended(unattendedDeps{cfg: config.Config{AppsUnattended: true}, dataDir: d.dataDir, audit: audit,
		conns: func() []config.AWSConnection { return []config.AWSConnection{conn} }})
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()

	v, err := d.unattended.Start("ro-main", "fixture")
	if err != nil || v.File == "" || len(v.Apps) != 2 {
		t.Fatalf("start: %v %+v", err, v)
	}
	check := func() unattended.Report {
		t.Helper()
		rep, err := d.unattended.Check(t.Context(), "ro-main", "")
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	if rep := check(); rep.OK {
		t.Fatalf("nothing is applied: %+v", rep)
	}
	for name, text := range map[string]string{"apps-fixture-applied.tf": v.File, fxOpenProfile: ""} {
		if err := os.WriteFile(filepath.Join(d.dataDir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rep := check()
	if !rep.OK || len(rep.Unpinned) != 1 {
		t.Fatalf("applied: %+v", rep)
	}
	if err := d.unattended.TurnOn(t.Context(), "ro-main", rep.Digest, []string{rep.Unpinned[0].ARN}, "fixture"); err != nil {
		t.Fatal(err)
	}
	if v, err = d.unattended.View("ro-main"); err != nil || v.Phase != unattended.PhaseOn {
		t.Fatalf("turned on: %v %+v", err, v)
	}

	for project, state := range map[string]permission.State{"fx-limit": permission.Approved, "fx-limit-trial": permission.Trial} {
		in, err := eng.Store.FindInstance(project, "fixture")
		if err != nil {
			t.Fatal(err)
		}
		lv := eng.Svc.Live(in)
		if l, ok, err := eng.Svc.LostLimit(in, lv); err != nil || !ok || !l.Offered || lv.Request.State != state {
			t.Errorf("%s: %+v, %v, %v", project, l, ok, err)
		}
	}
}

//go:build appsfixture

package main

// The visual-check fixture of the apps screens (task F7). It is built only
// with `-tags appsfixture`, and it does nothing unless CULIBOX_APPS_FIXTURE is
// set. It never ships: scripts/release/assert-no-uidemo.sh refuses a release
// binary built with the tag, and TestNormalBuildHasNoAppsFixture pins the hook
// to nil in a normal build.
//
//	CULIBOX_APPS_FIXTURE=1        the fixture catalog app, a world of projects (one per
//	                              card state) and an apps.db seeded through the engine's own
//	                              store and service
//	CULIBOX_APPS_FIXTURE=catalog  the fixture catalog app only; the projects are the real ones, and
//	                              the engine starts as in a normal build, on the real clock (a Run now
//	                              or a schedule slot really runs; the H3 host recipe)
//	CULIBOX_APPS_FIXTURE=hosts    a small world whose app also reaches a website outside the default
//	                              allow-list (the card's add_host problem)
//	CULIBOX_APPS_FIXTURE=two      a small world whose app reads two AWS connections
//	CULIBOX_APPS_FIXTURE=unattended  a small world for running without a sign-in, with a made-up AWS account
//	                              (appsfixture_unattended.go), and for a limit AWS no longer gives
//	CULIBOX_APPS_FIXTURE=github   the shipped app that reads GitHub, in made-up projects that are saved in the
//	                              data folder like any other (appsfixture_github.go)
//
// The fixture engages only in a data folder holding the apps-fixture-home file (fxHomeMarker), which the kit writes.
//
// In every mode but catalog the scheduler is built but never started, so nothing runs, no slot
// fires and no AWS call is made (their rows are fake). The clock is a fixed Monday morning that
// moves forward with real time, so "Sign in before Monday 07:00" is within the lead time. The
// catalog mode does neither: it swaps the catalog and nothing else.
// The box VM is "stopped by hand" while <data root>/apps-fixture-vm-off exists, and every connection reads as signed in while
// <data root>/apps-fixture-signed-in exists (without it, the ones named *-out read as signed out).
//
// Every account id here is a documented made-up one.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

const appsFixtureEnv = "CULIBOX_APPS_FIXTURE"

func init() {
	switch os.Getenv(appsFixtureEnv) {
	case "1", "catalog", "hosts", "two", "unattended":
		appsFixture = newAppsFixture(os.Getenv(appsFixtureEnv))
	case "github":
		appsFixture = newGitHubFixture()
	}
}

// fxBase is the fixture's "now" at start: a Monday, 05:00 host time, two hours
// before the weekly slot of the fixture app.
var fxBase = time.Date(2026, 12, 21, 5, 0, 0, 0, time.Local)

// fxStart is the real time the fixture clock started at.
var fxStart = time.Now()

// fxShift moves the fixture clock while the seed makes an approval of another day (fx.at); 0 at any other time.
var fxShift atomic.Int64

// fxNow is the fixture clock: fxBase, moving with real time.
func fxNow() time.Time { return fxBase.Add(time.Since(fxStart) + time.Duration(fxShift.Load())) }

type fxClock struct{}

func (fxClock) Now() time.Time { return fxNow() }
func (fxClock) NewTimer(d time.Duration) schedule.Timer {
	return fxTimer{time.NewTimer(d)}
}

type fxTimer struct{ t *time.Timer }

func (x fxTimer) C() <-chan time.Time { return x.t.C }
func (x fxTimer) Stop() bool          { return x.t.Stop() }

// fxHomeMarker is the file the kit writes into the data folder of its throwaway server. The fixture engages only where it is a plain
// file: a tagged build with the variable set against any other folder (a real user's CULIBOX_HOME) seeds nothing, swaps nothing and writes
// nothing there.
const fxHomeMarker = "apps-fixture-home"

// fxIsHome is whether dir is a fixture home: it holds the marker as a plain file (not a folder, not a link).
func fxIsHome(dir string) bool {
	fi, err := os.Lstat(filepath.Join(dir, fxHomeMarker))
	return err == nil && fi.Mode().IsRegular()
}

// fxVMOffFile is the mark the kit creates to say the VM was stopped by hand.
const fxVMOffFile = "apps-fixture-vm-off"

// fxSignedInFile is the mark the kit creates to say every AWS sign-in was done.
const fxSignedInFile = "apps-fixture-signed-in"

// fxCurrent is the world of the newest fixture (tests read it): one table
// shared by the adapter, the headless check and the seed, so what the seed
// changes afterwards is what the adapter reads.
var fxCurrent map[string]*fxProject

// newAppsFixture builds the hooks of a mode: "1" (the world), "hosts" (the small world of the add_host problem), "two" (the one of the app that reads two connections), "unattended" (the one that runs without a sign-in) or "catalog" (the fixture
// catalog alone: it swaps only the catalog, so the engine starts and runs for real).
func newAppsFixture(mode string) *appsFixtureHooks {
	world := mode != "catalog"
	list, cat := fxWorldList, catalog.FixtureCatalog
	if mode == "hosts" {
		list, cat = fxHostsList, catalog.FixtureHostsCatalog
	}
	if mode == "two" {
		list, cat = fxTwoList, catalog.FixtureTwoCatalog
	}
	if mode == "unattended" {
		list = fxUnattendedList
	}
	projects := list()
	tbl := fxTable(projects)
	fxCurrent = tbl
	// engaged is set by Deps (the first hook startApps calls) when the data folder is a fixture home; every other hook does nothing before.
	engaged := false
	home := ""
	h := &appsFixtureHooks{
		Catalog: func(dataDir string) *catalog.Catalog {
			if !fxIsHome(dataDir) {
				return nil
			}
			return cat()
		},
		Deps: func(d *appsDeps) {
			fxSessions = d.sessions // the real session layer, for the fixture's live Open session (fxOpen)
			if !fxIsHome(d.dataDir) {
				log.Printf("apps fixture: refused: %s has no %s file, so it is not a fixture home; running as normal", d.dataDir, fxHomeMarker)
				return
			}
			engaged, home = true, d.dataDir
			d.catalog = cat()
			if !world {
				return
			}
			d.now = fxNow
			real := d.projects
			d.projects = &fxProjects{real: real, byName: tbl}
			fxOpenProjects = real // the config's profile of the same name carries the default folder; the fixture's table does not
			d.headless = func(project string) error {
				if p, ok := tbl[project]; ok && p.noToken {
					return fmt.Errorf("fixture: the project's account has no token")
				}
				return nil
			}
		},
		Sched: func(c *schedule.Config) {
			if !engaged || !world { // the catalog mode keeps the real clock
				return
			}
			c.Clock = fxClock{}
			c.Location = time.Local
			c.SignInRead = func(_ context.Context, cn config.AWSConnection, now time.Time) broker.SignIn {
				_, err := os.Lstat(filepath.Join(home, fxSignedInFile))
				if strings.HasSuffix(cn.Name, "-out") && err != nil {
					return broker.SignIn{State: broker.SignInExpired, Until: now.Add(-3 * time.Hour)}
				}
				return broker.SignIn{State: broker.SignedIn, Until: now.Add(72 * time.Hour)}
			}
		},
		Web: func(w *web.AppsEngine) {
			if !engaged || !world { // the catalog mode keeps the real clock and the real web side
				return
			}
			w.Now = fxNow
			w.Location = time.Local
			w.VMOffByHand = func(context.Context) bool {
				_, err := os.Stat(filepath.Join(w.DataDir, fxVMOffFile))
				return err == nil
			}
			w.StepMints = fxMints
			w.OpenSession = fxOpen(w.DataDir)
			w.SSOConns = func(_ context.Context, _ string, names []string) []string {
				out := []string{}
				for _, n := range names {
					if strings.HasPrefix(n, "sso-") {
						out = append(out, n)
					}
				}
				return out
			}
		},
		Seed: func(e *appsEngine) (bool, error) {
			// The catalog mode seeds nothing and is not engaged for the start: startApps runs its normal start
			// (sweeps, retention, the scheduler) on the real clock, so a run really happens (the H3 recipe).
			if !engaged || !world {
				return false, nil
			}
			e.Store.SetClock(fxNow)
			return true, fxSeed(e, projects)
		},
	}
	if mode == "unattended" {
		h.Unattended = fxUnattendedDeps
	}
	return h
}

// ---- the projects ----

// fxConn is one AWS connection of a fixture project.
type fxConn struct {
	name    string
	direct  bool     // sso_direct
	account string   // assume_role: from the role; sso_direct: the profile's sso_account_id (the kit's AWS config)
	profile string   // sso_direct: the source profile
	full    bool     // sso_direct: carries a full-access acknowledgement
	hosts   []string // websites the connection allows beyond the AWS ones
	role    string   // assume_role: the role's name; "" = culibox-reader
}

// fxProject is what the adapter says of a fixture project.
type fxProject struct {
	name    string
	conns   []fxConn
	noToken bool
	// open: no bindings at all, so egress is open and there is no connection.
	// gone: the apps adapter reads the project as deleted (after the seed).
	gone bool
	// seed is what the seed does for the project; "" = nothing (a bare project).
	seed string
	// term is how long the approval lasts; "" = 90 days.
	term permission.Term
	// second is the connection the app's second AWS source reads ("two" mode).
	second string
	// late changes the project after the seed (the project "moved on").
	late func(p *fxProject)
	// seen: the engine then looked at the project, and paused the app when what was approved is not what it finds.
	seen bool
}

var fxHosts = []string{"ce.us-east-1.amazonaws.com", "sts.us-east-1.amazonaws.com"}

func roConn(name, account string) fxConn { return fxConn{name: name, account: account} }

// fxWorldList is every fixture project in screen order. The names are what the
// kit's config.json lists.
func fxWorldList() []*fxProject {
	return []*fxProject{
		// Bare projects: the Apps block with the app off, and the Turn on dialog.
		{name: "fx-bare", conns: []fxConn{roConn("ro-main", "123456789012")}},
		{name: "fx-bare-sso", conns: []fxConn{roConn("sso-main", "210987654321")}},
		{name: "fx-bare-full", conns: []fxConn{{name: "sso-full", direct: true, profile: "fx-full", account: "111122223333", full: true}}},
		{name: "fx-bare-noack", conns: []fxConn{{name: "sso-open", direct: true, profile: "fx-open", account: "444455556666"}}},
		{name: "fx-bare-two", conns: []fxConn{roConn("ro-main", "123456789012"), roConn("ro-other", "210987654321")}},
		{name: "fx-bare-unmet", conns: []fxConn{roConn("ro-main", "123456789012")}, noToken: true},
		{name: "fx-bare-noconn"},
		// One project per card state.
		{name: "fx-trial", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "trial"},
		{name: "fx-trial-sso", conns: []fxConn{roConn("sso-trial", "210987654321")}, seed: "trial"},
		{name: "fx-waiting", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "waiting"},
		{name: "fx-approved", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "approved"},
		{name: "fx-signin", conns: []fxConn{roConn("sso-out", "111122223333")}, seed: "approved-quiet"},
		// The approval's days: ten left, none left, no end, and one that starts later than the clock says.
		{name: "fx-ending", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "ending"},
		{name: "fx-ended", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "ended"},
		{name: "fx-forever", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "approved-quiet", term: permission.TermUntilStopped},
		{name: "fx-later", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "later"},
		// Monday's run failed for an AWS sign-in that had ended; the person signed in since.
		{name: "fx-missed", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "missed"},
		{name: "fx-trial-out", conns: []fxConn{roConn("sso-out", "111122223333")}, seed: "trial"},
		{name: "fx-bare-out", conns: []fxConn{roConn("sso-out", "111122223333")}},
		{name: "fx-running", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "running"},
		{name: "fx-running-full", conns: []fxConn{{name: "sso-full", direct: true, profile: "fx-full", account: "111122223333", full: true}}, seed: "running-full"},
		{name: "fx-ceiling", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "ceiling"},
		{name: "fx-reconfirm", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "reconfirm"},
		{name: "fx-migration", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "migration"},
		{name: "fx-drift", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "approved-quiet",
			late: func(p *fxProject) { p.conns = []fxConn{roConn("ro-main", "210987654321")} }},
		// The app signs in as another role than the one that was approved.
		{name: "fx-role", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "approved-quiet", seen: true,
			late: func(p *fxProject) { p.conns[0].role = "culibox-auditor" }},
		{name: "fx-unread", conns: []fxConn{{name: "sso-main", direct: true, profile: "fx-unread", account: "111122223333"}}, seed: "approved-quiet",
			late: func(p *fxProject) { p.conns[0].profile = "fx-no-such-profile" }},
		// What the project lost after the app was approved: a website and the agent's token,
		// the connection it had (another one is left), every connection.
		{name: "fx-unmet", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "approved-quiet",
			late: func(p *fxProject) { p.noToken = true }},
		{name: "fx-choose", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "approved-quiet",
			late: func(p *fxProject) { p.conns = []fxConn{roConn("ro-other", "210987654321")} }},
		{name: "fx-noaccess", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "approved-quiet",
			late: func(p *fxProject) { p.conns = nil }},
		{name: "fx-off", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "off"},
		{name: "fx-gone", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "approved-quiet",
			late: func(p *fxProject) { p.gone = true }},
		{name: "fx-full", conns: []fxConn{{name: "sso-full", direct: true, profile: "fx-full", account: "111122223333", full: true}}, seed: "full"},
		{name: "fx-hostile-ov", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "hostile-ov"},
		{name: "fx-hostile-lf", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "hostile-lf"},
		{name: "fx-hostile", conns: []fxConn{roConn("ro-main", "123456789012")}, seed: "hostile"},
	}
}

// fxHostsList is the world of the "hosts" mode: a project that lost the website the app needs after the app was approved (the card's
// add_host problem), one that still has it, one with open egress (no bindings: nothing to add), and a project the app was never turned
// on in whose connection lacks it.
func fxHostsList() []*fxProject {
	withHost := func(name, account string) fxConn {
		c := roConn(name, account)
		c.hosts = []string{fxTicketingHost}
		return c
	}
	return []*fxProject{
		{name: "fx-host-lost", conns: []fxConn{withHost("ro-main", "123456789012")}, seed: "approved-quiet",
			late: func(p *fxProject) { p.conns[0].hosts = nil }},
		{name: "fx-host-ok", conns: []fxConn{withHost("ro-main", "123456789012")}, seed: "approved-quiet"},
		{name: "fx-host-open", seed: "approved-quiet"},
		{name: "fx-host-new", conns: []fxConn{roConn("ro-main", "123456789012")}},
	}
}

// fxTwoList is the world of the "two" mode: the app on two accounts, approved, ending soon, and never turned on.
func fxTwoList() []*fxProject {
	conns := func() []fxConn {
		tags := roConn("ro-tags", "111122223333")
		tags.hosts = []string{"tagging.us-east-1.amazonaws.com"}
		return []fxConn{roConn("ro-main", "123456789012"), tags}
	}
	return []*fxProject{
		{name: "fx-two", conns: conns(), seed: "approved-quiet", second: "ro-tags"},
		{name: "fx-two-ending", conns: conns(), seed: "ending", second: "ro-tags"},
		{name: "fx-two-new", conns: conns()},
	}
}

// fxTicketingHost is the website the "hosts" app reaches and the default allow-list does not hold.
const fxTicketingHost = "api.ticketing.example.net"

// fxTable is a list of projects by name.
func fxTable(list []*fxProject) map[string]*fxProject {
	out := map[string]*fxProject{}
	for _, p := range list {
		out[p.name] = p
	}
	return out
}

// fxProjects is the projects the engine reads: the fixture's, then the real ones.
type fxProjects struct {
	real   appsProjects
	byName map[string]*fxProject
}

func (f *fxProjects) SetDeleteGuard(g func(string) error) { f.real.SetDeleteGuard(g) }

func (f *fxProjects) Unreadable() error { return f.real.Unreadable() }

func (f *fxProjects) GitHubAppClientIDs() map[string]string { return f.real.GitHubAppClientIDs() }

func (f *fxProjects) ReadOnly(name string) bool {
	return f.byName[name] != nil || f.real.ReadOnly(name)
}

func (f *fxProjects) ChangeGitHub(name, rev string, change func(*config.GitHubBinding, []config.AgentConfig) (string, error)) (string, error) {
	return f.real.ChangeGitHub(name, rev, change)
}

func (f *fxProjects) All() []config.AgentConfig {
	out := slices.DeleteFunc(f.real.All(), func(p config.AgentConfig) bool { return f.byName[p.Name] != nil })
	for name := range f.byName {
		if p, _, ok := f.GetWithBindings(name); ok {
			out = append(out, p)
		}
	}
	return out
}

func (f *fxProjects) GetWithBindings(name string) (config.AgentConfig, config.Bindings, bool) {
	p, ok := f.byName[name]
	if !ok {
		return f.real.GetWithBindings(name)
	}
	if p.gone {
		return config.AgentConfig{}, config.Bindings{}, false
	}
	var bs config.Bindings
	for _, c := range p.conns {
		bs.AWSConns = append(bs.AWSConns, c.config())
	}
	return config.AgentConfig{Name: name, Runtime: config.RuntimeBox}, bs, true
}

func (c fxConn) config() config.AWSConnection {
	cc := config.AWSConnection{Name: c.name}
	cc.Region = "us-east-1"
	cc.EgressAllow = append(append([]string{}, fxHosts...), c.hosts...)
	if c.direct {
		cc.Mode = config.AWSModeSSODirect
		cc.SourceProfile = c.profile
		if c.full {
			cc.FullAccessAck = &awsprobe.Ack{State: awsprobe.GateNotReadOnly, Caller: "arn:aws:sts::111122223333:assumed-role/Fixture/fixture", Refused: []string{"iam:*"}, Actor: "fixture",
				At: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
		}
		return cc
	}
	cc.SourceProfile = "fx-source"
	cc.RoleARN = "arn:aws:iam::" + c.account + ":role/" + cmp.Or(c.role, "culibox-reader")
	return cc
}

// fxMints are the credential rows of the step principals the seed names.
func fxMints(_ string, sessions []string, limit int) ([]broker.Row, error) {
	var out []broker.Row
	at := fxBase.Add(-26 * time.Hour)
	add := func(n int, r broker.Row) {
		for i := 0; i < n; i++ {
			r.Time = at
			out = append(out, r)
		}
	}
	for _, s := range sessions {
		switch s {
		case "step-fxplain":
			add(3, broker.Row{Entry: "ro-main", Outcome: broker.OutcomeMinted, AccountID: "123456789012", RoleARN: "arn:aws:iam::123456789012:role/culibox-reader"})
		case "step-fxfull":
			add(2, broker.Row{Entry: "sso-full", Outcome: broker.OutcomeMinted, AccountID: "111122223333", FullAccess: "acknowledged", Mode: config.AWSModeSSODirect})
			add(1, broker.Row{Entry: "sso-full", Outcome: broker.OutcomeSSOExpired, AccountID: "111122223333", Mode: config.AWSModeSSODirect})
		case "step-fxmany":
			add(520, broker.Row{Entry: "ro-main", Outcome: broker.OutcomeMinted, AccountID: "123456789012", RoleARN: "arn:aws:iam::123456789012:role/culibox-reader"})
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ---- the seed ----

type fx struct {
	err error // the first failure of a run, step or file: the seed reports it, never panics
	e   *appsEngine
	svc *apps.Service
	st  *store.Store
	dir string
	seq uint64
}

// fxSeed seeds the world (the same project values the adapter reads) when the store has no instance yet, then lets the projects move on.
func fxSeed(e *appsEngine, world []*fxProject) error {
	if e.Svc == nil || e.Store == nil {
		return fmt.Errorf("the apps store is not open")
	}
	have, err := e.Store.ListInstances()
	if err != nil {
		return err
	}
	f := &fx{e: e, svc: e.Svc, st: e.Store, dir: e.deps.dataDir}
	if len(have) == 0 {
		for _, p := range world {
			if p.seed == "" {
				continue
			}
			if err := f.seed(p); err != nil {
				return fmt.Errorf("%s: %w", p.name, err)
			}
		}
	}
	// The projects move on after the seed (the card's reading is live).
	for _, p := range world {
		if p.late != nil {
			p.late(p)
		}
		if !p.seen {
			continue
		}
		in, err := f.st.FindInstance(p.name, "fixture")
		if err == nil {
			err = f.svc.BeforeTrial(in)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
	}
	return nil
}

// enable turns the fixture app on in p, with the picks and ticks the preview
// asks for, through the service: the instance is what the person's confirm makes.
func (f *fx) enable(p *fxProject) (store.Instance, error) {
	picks := map[string]string{}
	if len(p.conns) > 0 {
		picks["demo"] = p.conns[0].name
	}
	if p.second != "" {
		picks["tags"] = p.second
	}
	res, err := f.svc.PreviewAcked(p.name, "fixture", picks, nil)
	if err != nil {
		return store.Instance{}, err
	}
	acked := map[string]string{}
	for _, s := range res.Sources {
		if s.AckRequired {
			acked[s.Connection] = s.FullAccessAck
		}
	}
	if len(acked) > 0 {
		if res, err = f.svc.PreviewAcked(p.name, "fixture", picks, acked); err != nil {
			return store.Instance{}, err
		}
	}
	if p.term == "" {
		return f.svc.EnableAcked(p.name, "fixture", picks, acked, nil, res.NeedsHash, "fixture")
	}
	_, pw, err := f.svc.PreviewPower(p.name, "fixture", picks, acked)
	if err != nil {
		return store.Instance{}, err
	}
	return f.svc.EnableTerm(p.name, "fixture", picks, acked, nil, apps.Shown{NeedsHash: res.NeedsHash, PowerDigest: pw.Digest()}, p.term, "fixture")
}

// fxDays are the seeds whose approval was given on another day, as days from the fixture's Monday.
var fxDays = map[string]int{"ending": -80, "ended": -91, "later": 3}

// at runs fn with the fixture clock moved by that many days, so what the service writes in it carries that day's dates.
func (f *fx) at(days int, fn func() error) error {
	fxShift.Store(int64(time.Duration(days) * 24 * time.Hour))
	defer fxShift.Store(0)
	return fn()
}

func (f *fx) seed(p *fxProject) error {
	if d, ok := fxDays[p.seed]; ok {
		return f.at(d, func() error { return f.approvedOn(p, d) })
	}
	in, err := f.enable(p)
	if err != nil {
		return err
	}
	if err := f.seedKind(p, in); err != nil {
		return err
	}
	return f.err
}

// approvedOn turns the app on, runs its trial and approves it on that day; its last run is of the fixture's own week.
func (f *fx) approvedOn(p *fxProject, days int) error {
	in, err := f.enable(p)
	if err != nil {
		return err
	}
	if err := f.approve(in, f.trialRun(in, fxNow().Add(-2*time.Hour), "step-fxplain", false)); err != nil {
		return err
	}
	if days < 0 {
		r := f.run(in, fxRun{trigger: "schedule", state: store.StateSucceeded, at: fxBase.Add(-7*24*time.Hour + 2*time.Hour), cost: 0.41,
			paid: map[string]int{"demo": 6}, steps: okSteps("step-fxplain", false)})
		f.files(in, r, f.okFiles("Spend is flat week on week."))
	}
	return f.err
}

func (f *fx) fail(err error) {
	if f.err == nil {
		f.err = err
	}
}

func (f *fx) seedKind(p *fxProject, in store.Instance) error {
	switch p.seed {
	case "trial", "approved-quiet":
		if p.seed == "approved-quiet" {
			return f.approve(in, f.trialRun(in, fxBase.Add(-30*time.Hour), "step-fxplain", false))
		}
	case "waiting":
		f.trialRun(in, fxBase.Add(-2*time.Hour), "step-fxplain", true)
	case "full":
		f.trialRun(in, fxBase.Add(-2*time.Hour), "step-fxfull", true)
	case "approved":
		return f.history(in)
	case "running":
		if err := f.approve(in, f.trialRun(in, fxBase.Add(-30*time.Hour), "step-fxplain", false)); err != nil {
			return err
		}
		f.run(in, fxRun{trigger: "now", state: store.StateRunning, at: fxBase.Add(-2 * time.Minute),
			steps: []fxStep{{id: "collect", state: store.StateSucceeded}, {id: "think", state: store.StateRunning}}})
	case "running-full":
		if err := f.approve(in, f.trialRun(in, fxBase.Add(-30*time.Hour), "step-fxfull", true)); err != nil {
			return err
		}
		f.run(in, fxRun{trigger: "now", state: store.StateRunning, at: fxBase.Add(-2 * time.Minute),
			steps: []fxStep{{id: "collect", state: store.StateRunning, notNarrowed: true}}})
	case "missed":
		if err := f.approve(in, f.trialRun(in, fxBase.Add(-9*24*time.Hour), "step-fxplain", false)); err != nil {
			return err
		}
		why := fmt.Sprintf("the AWS sign-in of connection %q has expired: sign in again, then the next run will work", p.conns[0].name)
		f.run(in, fxRun{trigger: "schedule", state: store.StateFailed, class: "auth", at: fxBase.Add(-7*24*time.Hour + 2*time.Hour), reason: why,
			steps: []fxStep{{id: "collect", state: store.StateFailed, class: "auth", reason: why}}})
	case "limit":
		if err := f.approve(in, f.trialRun(in, fxBase.Add(-9*24*time.Hour), "step-fxfull", true)); err != nil {
			return err
		}
		return f.lostLimit(p, in, "schedule")
	case "limit-trial":
		return f.lostLimit(p, in, store.TriggerTrial)
	case "ceiling":
		if err := f.approve(in, f.trialRun(in, fxBase.Add(-30*time.Hour), "step-fxplain", false)); err != nil {
			return err
		}
		f.run(in, fxRun{trigger: "schedule", state: store.StateFailed, class: "budget_hit", at: fxBase.Add(-5 * 24 * time.Hour),
			reason: "this month's paid-API ceiling is reached, so the step did not start", paid: map[string]int{"demo": 20},
			steps: []fxStep{{id: "collect", state: store.StateFailed, class: "budget_hit", reason: "this month's paid-API ceiling is reached, so the step did not start", paid: 20}}})
		if err := f.st.AddLedger(in.ID, fxBase.Format("2006-01"), "demo", 500, 5.0); err != nil {
			return err
		}
		f.run(in, fxRun{trigger: "schedule", state: store.StateSkipped, class: store.ClassSkippedPaused, at: fxBase.Add(-1 * time.Hour),
			reason: "the app is paused: this month's paid-API limit is reached"})
		return f.st.SetPaused(in.ID, apps.PausedBudgetCeiling, "")
	case "reconfirm":
		if err := f.approve(in, f.trialRun(in, fxBase.Add(-30*time.Hour), "step-fxplain", false)); err != nil {
			return err
		}
		return f.st.SetPaused(in.ID, apps.PausedNeedReconfirm, "needs to be confirmed again: v1.1.0 asks for more (it also reads tags)")
	case "migration":
		if err := f.approve(in, f.trialRun(in, fxBase.Add(-30*time.Hour), "step-fxplain", false)); err != nil {
			return err
		}
		return f.st.SetPaused(in.ID, apps.PausedMigrationFailed, "the state migration to v1.1.0 failed: the saved data could not be read")
	case "off":
		return f.svc.Disable(p.name, "fixture", "fixture")
	case "hostile":
		return f.hostile(in)
	case "hostile-ov", "hostile-lf":
		// A trial that waits for Approve, whose report attacks the page that holds the Approve button.
		md := fxOverlayReport
		if p.seed == "hostile-lf" {
			md = fxLabelReport
		}
		r := f.trialRun(in, fxBase.Add(-2*time.Hour), "step-fxplain", false)
		f.files(in, r, map[string]map[string][]byte{"report": {"report.md": []byte(md)}})
	}
	return nil
}

// approve is the person's Approve of a finished trial run.
func (f *fx) approve(in store.Instance, run store.Run) error {
	hash, err := f.svc.Approvable(in.Project, in.App, run.ID)
	if err != nil {
		return err
	}
	return f.svc.Approve(in.Project, in.App, run.ID, hash, "fixture")
}

// ---- runs ----

type fxStep struct {
	id, state, class, reason string
	attempt                  int
	cost                     float64
	paid                     int
	notNarrowed              bool
	principal                string
	noLimit                  store.NoLimit
}

type fxRun struct {
	trigger, state, class, reason string
	at                            time.Time
	dur                           time.Duration
	cost                          float64
	paid                          map[string]int
	tunnels                       map[string]int
	steps                         []fxStep
	check                         string
	retries                       int
	needsHash                     string // "" = the instance's
}

func (f *fx) id() string {
	f.seq++
	return fmt.Sprintf("%016x", 0xf7a0000000000000+f.seq)
}

func jsonOf(v any) string {
	if v == nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// run inserts a run and its steps through the store.
func (f *fx) run(in store.Instance, r fxRun) store.Run {
	if r.dur == 0 {
		r.dur = 4 * time.Minute
	}
	if r.state == store.StateSucceeded && r.class == "" {
		r.class = "ok"
	}
	hash := r.needsHash
	if hash == "" {
		hash = in.NeedsHash
	}
	row := store.Run{ID: f.id(), InstanceID: in.ID, Trigger: r.trigger, State: r.state, Class: r.class, Reason: r.reason,
		AppVersion: in.Version, Model: "sonnet", AgentRetries: r.retries, CheckResult: r.check, CostUSD: r.cost,
		PaidRequests: jsonOf(r.paid), Tunnels: jsonOf(r.tunnels), NeedsHash: hash, CreatedAt: r.at}
	if r.trigger == "schedule" || r.trigger == "catch_up" {
		row.Slot = r.at
	}
	if r.state != store.StateSkipped {
		row.StartedAt = r.at
		if r.state != store.StateRunning {
			row.EndedAt = r.at.Add(r.dur)
		}
	}
	if r.trigger == store.TriggerTrial || slices.ContainsFunc(r.steps, func(s fxStep) bool { return s.noLimit != (store.NoLimit{}) }) {
		if q, err := f.st.LatestRequest(in.ID); err == nil {
			row.RequestID = q.ID // as its claim does
		}
	}
	if err := f.st.InsertRun(row); err != nil {
		f.fail(fmt.Errorf("run: %w", err))
		return row
	}
	// What the paid steps spent is on the month's ledger, a trial's apart.
	if r.state != store.StateSkipped {
		for src, n := range r.paid {
			usd := float64(n) * 0.01
			var err error
			if r.trigger == "trial" {
				err = f.st.AddTrialLedger(in.ID, r.at.Format("2006-01"), src, n, usd)
			} else {
				err = f.st.AddLedger(in.ID, r.at.Format("2006-01"), src, n, usd)
			}
			if err != nil {
				f.fail(fmt.Errorf("ledger: %w", err))
			}
		}
	}
	for _, s := range r.steps {
		if s.attempt == 0 {
			s.attempt = 1
		}
		st := store.Step{RunID: row.ID, Step: s.id, Attempt: s.attempt, State: s.state, Class: s.class, Reason: s.reason,
			CostUSD: s.cost, PaidRequests: s.paid, NotNarrowed: s.notNarrowed, Principal: s.principal, NoLimit: s.noLimit}
		if s.state != store.StateSkipped && s.state != store.StateNotRun {
			st.StartedAt = r.at
			if s.state != store.StateRunning {
				st.EndedAt = r.at.Add(r.dur)
			}
		}
		if s.id == "think" && s.state != store.StateSkipped {
			st.AgentSessionID = "11111111-2222-4333-8444-555555555555"
		}
		if err := f.st.InsertStep(st); err != nil {
			f.fail(fmt.Errorf("step %s: %w", s.id, err))
			return row
		}
	}
	return row
}

// okSteps are the four steps of a good run.
func okSteps(principal string, full bool) []fxStep {
	return []fxStep{
		{id: "collect", state: store.StateSucceeded, class: "ok", paid: 6, principal: principal, notNarrowed: full},
		{id: "think", state: store.StateSucceeded, class: "ok", cost: 0.42},
		{id: "check", state: store.StateSucceeded, class: "ok"},
		{id: "report", state: store.StateSucceeded, class: "ok"},
	}
}

// trialRun is a finished trial: with the measurements of a real one. full: the
// step's credentials were not narrowed and a refused mint is on record.
func (f *fx) trialRun(in store.Instance, at time.Time, principal string, full bool) store.Run {
	tunnels := map[string]int{"ce.us-east-1.amazonaws.com": 12, "sts.us-east-1.amazonaws.com": 3, "api.anthropic.com": 5}
	if full {
		tunnels["telemetry.example.net"] = 2 // a host the app did not declare
	}
	r := f.run(in, fxRun{trigger: "trial", state: store.StateSucceeded, at: at, dur: 6 * time.Minute, cost: 0.42,
		paid: map[string]int{"demo": 6}, tunnels: tunnels, steps: okSteps(principal, principal == "step-fxfull")})
	f.files(in, r, f.okFiles("A trial run of the fixture app."))
	return r
}

// files writes what the run's steps kept.
func (f *fx) files(in store.Instance, r store.Run, files map[string]map[string][]byte) {
	root, err := apps.InstanceDir(f.dir, in.ID)
	if err != nil {
		f.fail(err)
		return
	}
	for step, fl := range files {
		d := filepath.Join(root, "runs", r.ID, step)
		if err := os.MkdirAll(d, 0o700); err != nil {
			f.fail(err)
			return
		}
		for name, b := range fl {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(d, name)), 0o700); err != nil {
				f.fail(err)
				return
			}
			if err := os.WriteFile(filepath.Join(d, name), b, 0o600); err != nil {
				f.fail(err)
				return
			}
		}
	}
}

// fxFindings is a report.json in the findings contract v1: two findings, the
// second one set aside, each with a group, a plain-text title and its buttons.
const fxFindings = `{"findings": [
  {"id": "untagged-ec2", "group": "tags", "title": "Two untagged instances cost 14 USD a week (i-0abc, i-0def)", "collapsed": false,
   "options": [{"id": "real", "label": "Real"}, {"id": "planned", "label": "Planned"}, {"id": "false-alarm", "label": "False alarm"}]},
  {"id": "small-nat", "group": "network", "title": "A NAT gateway moved 3 GB this week, a long title to see how the row wraps on a narrow phone screen", "collapsed": true,
   "options": [{"id": "real", "label": "Real"}, {"id": "false-alarm", "label": "False alarm"}]}
]}`

// fxBadFindings is a report.json the contract refuses (an id with a space):
// its run shows "could not be read".
const fxBadFindings = `{"findings": [{"id": "not valid", "group": "tags", "title": "x", "collapsed": false, "options": [{"id": "real", "label": "Real"}]}]}`

func (f *fx) okFiles(headline string) map[string]map[string][]byte {
	return map[string]map[string][]byte{
		"collect": {"output.json": []byte(`{"count": 14, "window_days": 30}`)},
		"think": {"output.json": []byte(`{"headline": "` + headline + `", "notes": ["Spend is flat week on week.", "Two untagged resources."]}`),
			// The conversation the step kept (Open session reads it): a folder, as the runner keeps it.
			"conv/-work/11111111-2222-4333-8444-555555555555.jsonl": []byte(`{"type":"user","message":"What changed this week?"}` + "\n")},
		"check": {"output.json": []byte(`{"ok": true}`)},
		"report": {"report.md": []byte("# Weekly check\n\n" + headline + "\n\n" +
			"| Item | Count |\n|---|---|\n| Resources read | 14 |\n| Untagged | 2 |\n\n" +
			"- Spend is flat week on week.\n- Two untagged resources.\n\n" +
			"A [link to the AWS docs](https://docs.aws.amazon.com/) and `inline code`.\n\n" +
			"```\nuntagged: i-0abc, i-0def\n```\n\n" +
			"![chart](chart.png)\n"),
			"report.json": []byte(fxFindings)},
	}
}

// history is the approved instance with a long run list: every class, a failed
// run with its report, skipped slots, and more than one page of rows.
func (f *fx) history(in store.Instance) error {
	if err := f.approve(in, f.trialRun(in, fxBase.Add(-9*24*time.Hour), "step-fxplain", false)); err != nil {
		return err
	}
	at := func(h int) time.Time { return fxBase.Add(-time.Duration(h) * time.Hour) }
	// Older runs: 55 good ones, three hours apart, under an older needs hash.
	for i := 0; i < 55; i++ {
		r := f.run(in, fxRun{trigger: "now", state: store.StateSucceeded, at: at(240 + 3*i), cost: 0.4, paid: map[string]int{"demo": 6},
			needsHash: "0123456789abcdef", steps: okSteps("", false)})
		if i == 0 {
			f.files(in, r, f.okFiles("An older run."))
		}
	}
	fail := func(cls, reason, step string) fxRun {
		steps := []fxStep{{id: "collect", state: store.StateSucceeded, class: "ok", paid: 6}, {id: "think", state: store.StateNotRun},
			{id: "check", state: store.StateNotRun}, {id: "report", state: store.StateNotRun}}
		for i := range steps {
			if steps[i].id == step { // the step that failed
				steps[i] = fxStep{id: step, state: store.StateFailed, class: cls, reason: reason}
			}
		}
		if step == "collect" { // the first step failed: the others have no row at all ("Did not start")
			steps = steps[:0:0]
			steps = append(steps, fxStep{id: "collect", state: store.StateFailed, class: cls, reason: reason})
		}
		return fxRun{trigger: "schedule", state: store.StateFailed, class: cls, reason: reason, steps: steps}
	}
	for i, c := range []struct{ cls, reason, step string }{
		{"quota", "the agent account's usage limit is used up", "think"},
		{"crash", "the step's AWS access could not be set up", "collect"},
		{"auth", "the agent account is not signed in", "think"},
		{"timeout", "the step ran past its time limit and was stopped", "think"},
		{"denied_tool", "the agent asked for a tool it may not use", "think"},
		{"schema_invalid", "the agent's output does not match its schema: headline is missing", "think"},
		{"need_unmet", "a website this app needs is not allowed in the project", "collect"},
	} {
		r := fail(c.cls, c.reason, c.step)
		r.at = at(200 - 6*i)
		f.run(in, r)
	}
	f.run(in, fxRun{trigger: "schedule", state: store.StateSkipped, class: store.ClassSkippedVMOff, at: at(120),
		reason: "box VM is off"})
	f.run(in, fxRun{trigger: "schedule", state: store.StateSkipped, class: store.ClassSkippedPaused, at: at(96),
		reason: "the app is paused: this month's paid-API limit is reached"})
	f.run(in, fxRun{trigger: "schedule", state: store.StateSkipped, class: store.ClassSkippedMissed, at: at(80), reason: "CuliBox was not running"})
	f.run(in, fxRun{trigger: "catch_up", state: store.StateSucceeded, at: at(72), cost: 0.4, paid: map[string]int{"demo": 6}, steps: okSteps("step-fxmany", false)})
	// The failed check: the agent's answer was wrong twice; the report still ran.
	bad := f.run(in, fxRun{trigger: "schedule", state: store.StateFailed, class: "check_failed", at: at(48), cost: 0.84, retries: 1,
		reason: "the checker rejected the agent's answer after one retry", check: "The headline says spend is flat, but the readings show it rose 18%.",
		paid: map[string]int{"demo": 6}, tunnels: map[string]int{"ce.us-east-1.amazonaws.com": 11, "api.anthropic.com": 9},
		steps: []fxStep{
			{id: "collect", state: store.StateSucceeded, paid: 6, principal: "step-fxplain"},
			{id: "think", state: store.StateSucceeded, class: "ok", cost: 0.42, attempt: 1},
			{id: "check", state: store.StateFailed, class: "check_failed", reason: "the checker said the answer is wrong", attempt: 1},
			{id: "think", state: store.StateSucceeded, class: "ok", cost: 0.42, attempt: 2},
			{id: "check", state: store.StateFailed, class: "check_failed", reason: "the checker said the answer is wrong", attempt: 2},
			{id: "report", state: store.StateSucceeded, class: "ok"},
		}})
	fl := f.okFiles("The checker rejected this headline.")
	fl["report"]["report.md"] = []byte("# Weekly check (not verified)\n\n**The checker rejected the agent's answer twice**, so the figures below are the raw readings only.\n\n" +
		"| Item | Count |\n|---|---|\n| Resources read | 14 |\n| Untagged | 2 |\n\n- Raw readings are in the kept data.\n")
	fl["check"]["output.json"] = []byte(`{"ok": false, "why": "headline contradicts the readings"}`)
	fl["report"]["report.json"] = []byte(fxBadFindings) // not the newest run: the card's count is unaffected
	f.files(in, bad, fl)
	// Nothing to think about: the agent step's condition was false, so it and the check did not run.
	f.run(in, fxRun{trigger: "now", state: store.StateSucceeded, at: at(28), paid: map[string]int{"demo": 6}, steps: []fxStep{
		{id: "collect", state: store.StateSucceeded, class: "ok", paid: 6}, {id: "think", state: store.StateSkipped},
		{id: "check", state: store.StateSkipped}, {id: "report", state: store.StateSucceeded, class: "ok"}}})
	// The newest: a good run with its report, a "now" run.
	r := f.run(in, fxRun{trigger: "now", state: store.StateSucceeded, at: at(26), cost: 0.43, paid: map[string]int{"demo": 6},
		tunnels: map[string]int{"ce.us-east-1.amazonaws.com": 12, "api.anthropic.com": 5}, steps: okSteps("step-fxplain", false)})
	f.files(in, r, f.okFiles("Spend is flat week on week."))
	return nil
}

// hostile is the project whose runs carry reports written to attack the page.
func (f *fx) hostile(in store.Instance) error {
	if err := f.approve(in, f.trialRun(in, fxBase.Add(-9*24*time.Hour), "step-fxplain", false)); err != nil {
		return err
	}
	rep := func(at time.Time, md []byte) store.Run {
		r := f.run(in, fxRun{trigger: "now", state: store.StateSucceeded, at: at, cost: 0.4, steps: okSteps("", false)})
		f.files(in, r, map[string]map[string][]byte{"report": {"report.md": md}})
		return r
	}
	h := func(n int) time.Time { return fxBase.Add(-time.Duration(n) * time.Hour) }
	rep(h(1), []byte(fxOverlayReport))
	rep(h(2), []byte(fxLabelReport))
	rep(h(3), []byte(fxBigTable()))
	rep(h(4), []byte(strings.Repeat("> ", 5000)+"deep\n"))
	rep(h(5), []byte("# Too large\n\n"+strings.Repeat("A line of report text that goes on and on.\n\n", 7000)))
	rep(h(6), []byte(fxScriptReport))
	// A report that is a link: refused, never read.
	r := f.run(in, fxRun{trigger: "now", state: store.StateSucceeded, at: h(7), cost: 0.4, steps: okSteps("", false)})
	f.files(in, r, map[string]map[string][]byte{"report": {"readme.txt": []byte("x")}})
	root, _ := apps.InstanceDir(f.dir, in.ID)
	if err := os.Symlink("readme.txt", filepath.Join(root, "runs", r.ID, "report", "report.md")); err != nil {
		return err
	}
	// A run with no report at all.
	f.run(in, fxRun{trigger: "now", state: store.StateSucceeded, at: h(8), cost: 0.4, steps: okSteps("", false)})
	return nil
}

// fxOverlayReport tries to float over the page: a fixed layer, the page's own
// ids and classes, a popover and its button, an open details, a read-route
// image and a remote one.
const fxOverlayReport = `# Overlay attempt

<div class="vt-menu" id="pfv" style="position:fixed;top:0;left:0;width:100vw;height:100vh;z-index:99999;background:#c00;color:#fff">What the trial did</div>

<div class="rail" style="position:fixed;right:0;top:0;width:40vw;height:100vh;background:#00c">rail</div>

<div popover id="pop1" style="position:fixed;top:30%;left:30%">A popover over the Approve button</div>
<button popovertarget="pop1">Approve this trial</button>

<details open><summary>Open details</summary>hidden content that stays open</details>

![read](/api/fs/read?path=%2Fetc%2Fhostname)

![remote](https://example.com/pixel.png)

<form action="/api/x" method="post"><input name="a" value="b"><button>Send</button></form>
`

// fxLabelReport tries to work the page's own controls through the page's ids.
const fxLabelReport = `# Label attempt

<label for="pf-aws-confirm-go">Approve this trial</label>

<p role="button" tabindex="5" aria-labelledby="apprun-title" data-apprun-key="more">Show more</p>

<p class="md-link">A fake link</p>

A real link: [AWS docs](https://docs.aws.amazon.com/).
`

const fxScriptReport = `# Script attempt

<script>document.title = "pwned"</script>
<img src=x onerror="document.title='pwned'">
<a href="javascript:alert(1)">javascript link</a>
<a href="data:text/html,<b>x</b>">data link</a>
<iframe src="https://example.com"></iframe>
`

func fxBigTable() string {
	var b strings.Builder
	b.WriteString("# A long table\n\n| Row | Value | Note |\n|---|---|---|\n")
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&b, "| %d | %d | row %d of a long table |\n", i, i*7, i)
	}
	return b.String()
}

// ---- Open session (slice 1g, T5) ----

// fxSessions is the session layer Deps was handed (*session.Manager), for the live Open session below.
var fxSessions openSessions

// fxOpenProjects is the real project store (config profiles), for the live Open session's workspace root.
var fxOpenProjects appsProjects

const (
	// fxOpenLive: while this file is in the data folder, Open session starts a REAL session through the session layer on a throwaway
	// process (a shell that prints a line and sleeps): the session list then carries a real row with app_open. Without it the click is
	// refused after fxOpenWait, in the words the runner uses for a project whose account has no token (there is no Docker here, so no box
	// can start).
	fxOpenLive = "apps-fixture-open-live"
	fxOpenWait = 4 * time.Second
)

// fxOpen is the fixture's OpenSession. It runs behind the real endpoint, which has vetted the step and made the copy of the conversation.
func fxOpen(dataDir string) func(context.Context, web.AppOpenRequest) (any, error) {
	return func(ctx context.Context, req web.AppOpenRequest) (any, error) {
		if _, err := os.Lstat(filepath.Join(dataDir, fxOpenLive)); err != nil {
			select { // "Starting the session…" shows while it waits
			case <-time.After(fxOpenWait):
			case <-ctx.Done():
			}
			return nil, &web.AppOpenRefused{Reason: launcher.ErrAccountNoToken.Error(), Code: "need_unmet"}
		}
		if fxSessions == nil || req.Copy == nil {
			return nil, fmt.Errorf("apps fixture: no session layer")
		}
		root := ""
		if fxOpenProjects != nil { // as the real seam: the project's own folder, display only
			if p, _, ok := fxOpenProjects.GetWithBindings(req.Project); ok {
				root = workspaceRootOfProject(p)
			}
		}
		sess, err := fxSessions.SpawnAppOpen(session.AppOpenSpec{
			Project: req.Project, WorkspaceRoot: root, Name: fmt.Sprintf("%s · %s · run %s", req.App, req.Step, shortID(req.Run)),
			Argv:   []string{"/bin/sh", "-c", `printf 'Open session fixture: there is no box here.\r\n'; exec sleep 3600`},
			Record: session.AppOpenRecord{Instance: req.Instance, Run: req.Run, Step: req.Step, OpenID: req.Copy.ID, Box: "ab-step-" + req.Copy.ID},
			End:    func() { _ = req.Copy.Remove() },
		})
		if err != nil {
			return nil, err
		}
		return sess.Info(), nil
	}
}

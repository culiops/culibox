package web

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
)

// approved enables the fixture in proj and approves a good trial of it.
func (g *appsRig) approved() store.Instance {
	g.t.Helper()
	in := g.enable("proj")
	g.approve(in)
	return in
}

// The card carries the scheduler's sign-in problem: an approved instance
// whose next slot is within the look-ahead and whose connection's sign-in
// has lapsed shows "Sign in before …" with the sign-in fix.
func TestAppsCardSignIn(t *testing.T) {
	g := newAppsRig(t)
	g.approved()
	if c := g.card("proj"); c.SignIn != nil {
		t.Fatalf("sign-in without a check: %+v", c.SignIn)
	}
	sch := schedule.New(schedule.Config{Store: g.st, Runner: &appsRunner{}, App: g.e.Svc.Catalog().Get, Audit: g.rec,
		Live: g.e.Svc.Live, Gate: apps.ApprovalDecision, Resume: g.e.Svc.ResumeIfNewMonth,
		SignInLead: 8 * 24 * time.Hour, // the fixture runs weekly: its next slot is always within it
		SignInConns: func(store.Instance) ([]config.AWSConnection, error) {
			return []config.AWSConnection{{Name: "prod", AWSBinding: config.AWSBinding{SourceProfile: "host-prod"}}}, nil
		},
		SignInRead: func(context.Context, config.AWSConnection, time.Time) broker.SignIn {
			return broker.SignIn{State: broker.SignInExpired, Until: time.Now().Add(-time.Hour)}
		}})
	t.Cleanup(sch.Stop)
	g.e.Sched = sch
	c := g.card("proj")
	if c.SignIn == nil || !strings.HasPrefix(c.SignIn.Text, "Sign in before ") || c.SignIn.Fix != schedule.FixSSOLogin ||
		c.SignIn.SourceProfile != "host-prod" || len(c.SignIn.Connections) != 1 || c.SignIn.Connections[0] != "prod" ||
		c.SignIn.Slot == "" {
		t.Fatalf("sign-in %+v", c.SignIn)
	}
	// Paused: no slot is coming, but what follows the pause needs the sign-in too.
	in, _ := g.st.FindInstance("proj", "fixture")
	if err := g.st.SetPaused(in.ID, apps.PausedNeedReconfirm, ""); err != nil {
		t.Fatal(err)
	}
	if c := g.card("proj"); c.SignIn == nil || c.SignIn.Slot != "" {
		t.Fatalf("sign-in while paused: %+v", c.SignIn)
	}
}

// An error the API has no words for answers 500 with the fixed "failed"
// words: never the error's own text (a path, a SQL message).
func TestAppsUnknownErrorSaysNothingInside(t *testing.T) {
	g := newAppsRig(t)
	g.enable("proj")
	if err := g.st.Close(); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"disable", "run"} {
		w := g.call("POST", "/api/projects/proj/apps/fixture/"+op, `{}`)
		code, msg := errCode(t, w)
		if w.Code != 500 || code != "failed" || msg != appsFailedMsg {
			t.Fatalf("%s on a closed store: %d %s", op, w.Code, w.Body)
		}
		if b := w.Body.String(); strings.Contains(b, "sql") || strings.Contains(b, "closed") || strings.Contains(b, g.data) {
			t.Fatalf("%s: the reply says what is inside: %s", op, b)
		}
	}
}

// ?limit: default 50, at most 200, and anything but a positive number is
// refused.
func TestAppsRunsLimit(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	t0 := g.now.Add(-300 * time.Hour)
	for i := 0; i < 205; i++ {
		at := t0.Add(time.Duration(i) * time.Hour)
		if err := g.st.InsertRun(store.Run{ID: newAppsID(t), InstanceID: in.ID, Trigger: "schedule",
			State: store.StateSucceeded, Class: "ok", CreatedAt: at, StartedAt: at, EndedAt: at.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(q string) int {
		t.Helper()
		var v struct {
			Runs []appRunView `json:"runs"`
		}
		g.decode(g.call("GET", "/api/projects/proj/apps/fixture/runs"+q, ""), &v)
		return len(v.Runs)
	}
	for q, want := range map[string]int{"": appsRunsDefault, "?limit=3": 3, "?limit=200": 200, "?limit=999": appsRunsMax} {
		if n := count(q); n != want {
			t.Errorf("runs%s: %d; want %d", q, n, want)
		}
	}
	for _, q := range []string{"?limit=0", "?limit=x", "?limit=-1"} {
		if w := g.call("GET", "/api/projects/proj/apps/fixture/runs"+q, ""); w.Code != 400 {
			t.Errorf("runs%s: %d %s", q, w.Code, w.Body)
		}
	}
}

// An instance whose app this CuliBox's catalog no longer has says so.
func TestAppsCardAppMissing(t *testing.T) {
	g := newAppsRig(t)
	g.enable("proj")
	if c := g.card("proj"); !c.InCatalog || hasProblem(c, "app_missing") {
		t.Fatalf("in the catalog: %+v", c)
	}
	g.e.Svc = apps.New(apps.Config{Store: g.st, Catalog: catalog.New(fstest.MapFS{}), DataDir: g.data, Audit: g.rec,
		Project: g.e.Project})
	c := g.card("proj")
	if c.InCatalog || !hasProblem(c, "app_missing") {
		t.Fatalf("app gone from the catalog: %+v", c)
	}
}

func hasProblem(c appCard, kind string) bool {
	for _, p := range c.Problems {
		if p.Kind == kind && p.Text != "" {
			return true
		}
	}
	return false
}

// F1 review m1: an older complete trial followed by a newer crashed one is
// not approvable: the card offers no approve, and a crafted approve of the
// older run is refused as outdated with words that say a newer trial ran.
func TestAppsApproveOnlyTheNewestTrial(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	old := g.trialRun(in, store.StateSucceeded, "ok", nil)
	g.now = g.now.Add(2 * time.Hour)
	g.trialRun(in, store.StateFailed, "crash", map[string]string{"collect": "failed/crash", "think": "not_run/",
		"check": "not_run/", "report": "not_run/"})
	if c := g.card("proj"); c.State != "trial" || c.ApproveRun != "" {
		t.Fatalf("card %+v", c)
	}
	w := g.call("POST", "/api/projects/proj/apps/fixture/approve", `{"run":"`+old.ID+`","power_digest":"`+g.card("proj").Approval.PowerDigest+`","needs_hash":"`+in.NeedsHash+`"}`)
	if code, msg := errCode(t, w); w.Code != 409 || code != "trial_outdated" || msg != apps.ErrTrialNotNewest.Error() {
		t.Fatalf("approve an older trial: %d %s", w.Code, w.Body)
	}
	if got, _ := g.st.GetInstance(in.ID); got.ApprovedHash != "" {
		t.Fatal("approved an older trial")
	}
}

// discardWriter is a ResponseWriter that keeps nothing of the body.
type discardWriter struct {
	h    http.Header
	code int
	n    int64
}

func (d *discardWriter) Header() http.Header { return d.h }
func (d *discardWriter) WriteHeader(c int)   { d.code = c }
func (d *discardWriter) Write(p []byte) (int, error) {
	if d.code == 0 {
		d.code = 200
	}
	d.n += int64(len(p))
	return len(p), nil
}

// F1 review m3: report.md is streamed, never read whole: serving a 16 MiB
// report allocates far less than the report.
func TestAppsReportStreamed(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	const size = 16 << 20
	g.keep(in, run.ID, "report", "report.md", strings.Repeat("x", size))
	rt, ok := parseAppsRoute("/api/projects/proj/apps/fixture/runs/" + run.ID + "/report.md")
	if !ok {
		t.Fatal("route")
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	d := &discardWriter{h: http.Header{}}
	g.e.report(d, rt)
	runtime.ReadMemStats(&after)
	if d.code != 200 || d.n != size || d.h.Get("Content-Security-Policy") != "sandbox" || d.h.Get("Cache-Control") != "no-store" ||
		d.h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("report: %d %d bytes %v", d.code, d.n, d.h)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 2<<20 {
		t.Fatalf("serving a %d-byte report allocated %d bytes", size, got)
	}
}

// F1 review m3: a finished run's report.json is parsed once; the count is
// kept by run (one entry per instance, the run it came from) and dropped when
// the file goes (retention) or the instance does.
func TestAppsFindingsCached(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	p := g.keep(in, run.ID, "report", "report.json", findingsDoc(3, 0))
	if c := g.card("proj"); c.OpenFindings == nil || *c.OpenFindings != 3 {
		t.Fatalf("findings %+v", c)
	}
	// Not parsed again: a finished run's file does not change, so a broken
	// one in its place is not even looked at.
	if err := os.WriteFile(p, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := g.card("proj"); c.OpenFindings == nil || *c.OpenFindings != 3 {
		t.Fatalf("parsed again: %v", c.OpenFindings)
	}
	if err := os.WriteFile(p, []byte(findingsDoc(3, 0)), 0o600); err != nil {
		t.Fatal(err)
	}
	// A newer run's report is the one counted.
	g.now = g.now.Add(time.Hour)
	newer := g.trialRun(in, store.StateSucceeded, "ok", nil)
	g.keep(in, newer.ID, "report", "report.json", findingsDoc(1, 0))
	if c := g.card("proj"); c.OpenFindings == nil || *c.OpenFindings != 1 || c.FindingsRun != newer.ID {
		t.Fatalf("newer run: %+v", c)
	}
	// Retention removed the newer run's folder: the older run's report
	// counts again.
	if err := os.RemoveAll(filepath.Join(g.data, "apps", in.ID, "runs", newer.ID)); err != nil {
		t.Fatal(err)
	}
	if c := g.card("proj"); c.OpenFindings == nil || *c.OpenFindings != 3 || c.FindingsRun != run.ID {
		t.Fatalf("after retention: %+v", c)
	}
	if err := os.RemoveAll(filepath.Join(g.data, "apps", in.ID, "runs", run.ID)); err != nil {
		t.Fatal(err)
	}
	if c := g.card("proj"); c.OpenFindings == nil || *c.OpenFindings != 0 {
		t.Fatalf("no report left: %+v", c)
	}
	// Bounded: one entry per instance on the page, none for one gone.
	g.e.findMu.Lock()
	n := len(g.e.findCache)
	g.e.findMu.Unlock()
	if n > 1 {
		t.Fatalf("cache entries %d", n)
	}
	if err := g.st.DeleteInstance(in.ID, "2026-12"); err != nil {
		t.Fatal(err)
	}
	g.call("GET", "/api/projects/proj/apps", "")
	g.e.findMu.Lock()
	n = len(g.e.findCache)
	g.e.findMu.Unlock()
	if n != 0 {
		t.Fatalf("cache kept a deleted instance: %d", n)
	}
}

// F1 review m5: the card and the preview ask SSOConns on the request's
// context (the request's credential kind rides on it), not a background one.
func TestAppsSSOConnsGetTheRequestContext(t *testing.T) {
	g := newAppsRig(t)
	var kinds []any
	g.e.SSOConns = func(ctx context.Context, project string, conns []string) []string {
		kinds = append(kinds, ctx.Value(credKindKey))
		return []string{"prod"}
	}
	v := g.preview("proj")
	g.enable("proj")
	c := g.card("proj")
	if len(kinds) < 2 || len(v.SSOConnections) != 1 || len(c.SSOConnections) != 1 {
		t.Fatalf("SSOConns calls %v, preview %v, card %v", kinds, v.SSOConnections, c.SSOConnections)
	}
	for _, k := range kinds {
		if k != credCookie {
			t.Fatalf("SSOConns asked on a context without the request's values: %v", kinds)
		}
	}
}

// F1 review m6: the declared hosts, actions and caps in a run's detail are
// today's (the run keeps no copy), so the detail says whether the run ran
// under today's confirmed needs: declared_is_current.
func TestAppsRunDetailSaysWhetherDeclaredIsCurrent(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	detail := func() map[string]any {
		t.Helper()
		var v map[string]any
		g.decode(g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID, ""), &v)
		return v
	}
	if v, ok := detail()["declared_is_current"]; !ok || v != true {
		t.Fatalf("a run under today's needs: %v", v)
	}
	old := run
	old.ID, old.NeedsHash, old.CreatedAt = newAppsID(t), "an-older-hash", run.CreatedAt.Add(-time.Hour)
	if err := g.st.InsertRun(old); err != nil {
		t.Fatal(err)
	}
	run = old
	if v, ok := detail()["declared_is_current"]; !ok || v != false {
		t.Fatalf("a run under older needs: %v", v)
	}
}

// Skipped slots are no runs: however many came since, the card keeps the last
// report, its findings and the last trial, and its last run is the newest slot.
func TestAppsCardKeepsTheReportPastSkippedSlots(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	g.keep(in, run.ID, "report", "report.md", "# Kept")
	g.keep(in, run.ID, "report", "report.json", findingsDoc(3, 0))
	for range appsRunsDefault + 1 {
		g.now = g.now.Add(time.Hour)
		if err := g.st.InsertRun(store.Run{ID: newAppsID(t), InstanceID: in.ID, Trigger: "schedule", Slot: g.now,
			State: store.StateSkipped, Class: store.ClassSkippedPaused, AppVersion: in.Version, CreatedAt: g.now}); err != nil {
			t.Fatal(err)
		}
	}
	c := g.card("proj")
	if c.ReportRun != run.ID {
		t.Errorf("report_run %q, want %s", c.ReportRun, run.ID)
	}
	if c.OpenFindings == nil || *c.OpenFindings != 3 || c.FindingsRun != run.ID {
		t.Errorf("open findings %v of %q, want 3 of %s", c.OpenFindings, c.FindingsRun, run.ID)
	}
	if c.LastTrial == nil || c.LastTrial.ID != run.ID || c.ApproveRun != run.ID {
		t.Errorf("last trial %+v, approve_run %q; want %s, which waits for its approval", c.LastTrial, c.ApproveRun, run.ID)
	}
	if c.LastRun == nil || c.LastRun.Class != store.ClassSkippedPaused {
		t.Errorf("last_run %+v, want the newest skipped slot", c.LastRun)
	}
}

// Spec 10.7 (controller ruling): the card says which run has the latest report, so its page can offer "Latest report". It is the newest
// ended run that kept a report.md as a plain file; none, no field.
func TestAppsCardNamesTheRunOfTheLatestReport(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	if c := g.card("proj"); c.ReportRun != "" {
		t.Fatalf("no run yet: report_run %q", c.ReportRun)
	}
	// A run's files are all kept before it ends (the card remembers an ended run
	// that kept no report), so each run gets its report, or none, before its
	// first read.
	bare := g.trialRun(in, store.StateSucceeded, "ok", nil)
	if c := g.card("proj"); c.ReportRun != "" {
		t.Fatalf("a run with no report.md: report_run %q", c.ReportRun)
	}
	g.now = g.now.Add(time.Hour)
	older := g.trialRun(in, store.StateSucceeded, "ok", nil)
	g.keep(in, older.ID, "report", "report.md", "# Older")
	if c := g.card("proj"); c.ReportRun != older.ID {
		t.Fatalf("report_run %q, want %s", c.ReportRun, older.ID)
	}
	// A newer run without a report does not hide the older run's.
	g.now = g.now.Add(time.Hour)
	g.trialRun(in, store.StateSucceeded, "ok", nil)
	if c := g.card("proj"); c.ReportRun != older.ID {
		t.Fatalf("newer run without a report: report_run %q", c.ReportRun)
	}
	// The newest that has one wins.
	g.now = g.now.Add(time.Hour)
	newer := g.trialRun(in, store.StateSucceeded, "ok", nil)
	g.keep(in, newer.ID, "report", "report.md", "# Newer")
	if c := g.card("proj"); c.ReportRun != newer.ID {
		t.Fatalf("report_run %q, want the newer %s", c.ReportRun, newer.ID)
	}
	// A report that is a link is no report.
	if err := os.Remove(filepath.Join(g.data, "apps", in.ID, "runs", newer.ID, "report", "report.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../"+older.ID+"/report/report.md", filepath.Join(g.data, "apps", in.ID, "runs", newer.ID, "report", "report.md")); err != nil {
		t.Fatal(err)
	}
	if c := g.card("proj"); c.ReportRun != older.ID {
		t.Fatalf("a linked report: report_run %q", c.ReportRun)
	}
	// Retention took both folders: no report left.
	for _, id := range []string{older.ID, newer.ID, bare.ID} {
		if err := os.RemoveAll(filepath.Join(g.data, "apps", in.ID, "runs", id)); err != nil {
			t.Fatal(err)
		}
	}
	if c := g.card("proj"); c.ReportRun != "" {
		t.Fatalf("nothing kept: report_run %q", c.ReportRun)
	}
}

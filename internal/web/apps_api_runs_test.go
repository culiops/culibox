package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
)

// Task F4: the run history pages through the store with a cursor (?before=
// the last run of the page before), and the reply names the next cursor only
// when there are more runs. Walking the pages gives every run once, in
// ListRuns' order, and never more than one page per request.
func TestAppsRunsPaging(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	t0 := g.now.Add(-300 * time.Hour)
	for i := 0; i < 120; i++ {
		// Pairs share a created_at: the cursor must break the tie as ListRuns does.
		at := t0.Add(time.Duration(i/2) * time.Hour)
		if err := g.st.InsertRun(store.Run{ID: newAppsID(t), InstanceID: in.ID, Trigger: "schedule",
			State: store.StateSucceeded, Class: "ok", CreatedAt: at, StartedAt: at, EndedAt: at.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	type page struct {
		Runs []appRunView `json:"runs"`
		Next string       `json:"next"`
	}
	get := func(q string) page {
		t.Helper()
		var v page
		g.decode(g.call("GET", "/api/projects/proj/apps/fixture/runs"+q, ""), &v)
		return v
	}
	all, _ := g.st.ListRuns(in.ID, 0)
	var got []string
	q := "?limit=50"
	pages := 0
	for {
		p := get(q)
		pages++
		if len(p.Runs) > 50 {
			t.Fatalf("page of %d", len(p.Runs))
		}
		for _, r := range p.Runs {
			got = append(got, r.ID)
		}
		if p.Next == "" {
			break
		}
		if p.Next != p.Runs[len(p.Runs)-1].ID {
			t.Fatalf("next %q is not the page's last run %q", p.Next, p.Runs[len(p.Runs)-1].ID)
		}
		if pages > 5 {
			t.Fatal("no end")
		}
		q = "?limit=50&before=" + p.Next
	}
	if pages != 3 || len(got) != len(all) {
		t.Fatalf("%d pages, %d runs; want 3 pages, %d runs", pages, len(got), len(all))
	}
	for i := range all {
		if got[i] != all[i].ID {
			t.Fatalf("run %d is %s; want %s", i, got[i], all[i].ID)
		}
	}
	// A page that ends exactly at the last run says there is nothing more.
	if p := get("?limit=60"); len(p.Runs) != 60 || p.Next == "" {
		t.Fatalf("first of two exact pages: %d runs, next %q", len(p.Runs), p.Next)
	} else if p2 := get("?limit=60&before=" + p.Next); len(p2.Runs) != 60 || p2.Next != "" {
		t.Fatalf("last exact page: %d runs, next %q", len(p2.Runs), p2.Next)
	}
	// The cursor must be one of this instance's runs.
	other := g.enable("other")
	foreign := g.trialRun(other, store.StateSucceeded, "ok", nil)
	if w := g.call("GET", "/api/projects/proj/apps/fixture/runs?before="+foreign.ID, ""); w.Code != 404 {
		t.Errorf("another project's run as the cursor: %d %s", w.Code, w.Body)
	} else if code, _ := errCode(t, w); code != "no_run" {
		t.Errorf("another project's run as the cursor: code %q", code)
	}
	for _, b := range []string{"x", "../x", "0123456789ABCDEF", "0123456789abcdef0"} {
		if w := g.call("GET", "/api/projects/proj/apps/fixture/runs?before="+b, ""); w.Code != 400 {
			t.Errorf("before=%s: %d %s", b, w.Code, w.Body)
		}
	}
}

// Task F4: a step's kept output.json is served as text a page cannot run, at
// most the runner's own cap, through the safe open (no link, one hard link),
// only for a run of the route's instance, and only to this page's session.
func TestAppsStepOutput(t *testing.T) {
	if appsOutputMax != runner.MaxOutputJSON {
		t.Fatalf("appsOutputMax %d; the runner keeps at most %d", appsOutputMax, runner.MaxOutputJSON)
	}
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	path := "/api/projects/proj/apps/fixture/runs/" + run.ID + "/output/collect"
	if w := g.call("GET", path, ""); w.Code != 404 {
		t.Fatalf("no output: %d %s", w.Code, w.Body)
	} else if code, _ := errCode(t, w); code != "no_output" {
		t.Fatalf("no output: code %q", code)
	}
	p := g.keep(in, run.ID, "collect", "output.json", `{"count":3,"note":"<img src=x onerror=alert(1)>"}`)
	w := g.call("GET", path, "")
	h := w.Header()
	if w.Code != 200 || w.Body.String() != `{"count":3,"note":"<img src=x onerror=alert(1)>"}` ||
		h.Get("Content-Security-Policy") != "sandbox" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Cache-Control") != "no-store" || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
		t.Fatalf("output: %d %v %q", w.Code, h, w.Body)
	}
	for _, kind := range []credKind{credBearer} {
		if w := g.callAs("GET", path, "", kind, ""); w.Code != 403 {
			t.Errorf("bearer: %d", w.Code)
		}
	}
	if w := g.callAs("GET", path, "", credCookie, "https://evil.example"); w.Code != 403 {
		t.Errorf("cross-origin: %d", w.Code)
	}
	// Another project's run through a crafted URL is no run of this app.
	other := g.enable("other")
	orun := g.trialRun(other, store.StateSucceeded, "ok", nil)
	g.keep(other, orun.ID, "collect", "output.json", `{"secret":1}`)
	if w := g.call("GET", "/api/projects/proj/apps/fixture/runs/"+orun.ID+"/output/collect", ""); w.Code != 404 || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("another project's run: %d %s", w.Code, w.Body)
	} else if code, _ := errCode(t, w); code != "no_run" {
		t.Errorf("another project's run: code %q; want no_run (the run is refused before any file is looked for)", code)
	}
	// A step name that is not one is not a route (refused by the route, before any file is looked for).
	for _, bad := range []string{"..", "Collect", "a%2Fb", ""} {
		w := g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID+"/output/"+bad, "")
		if code, msg := errCode(t, w); w.Code != 404 || code != "" || msg != "not found" {
			t.Errorf("step %q: %d %q %q", bad, w.Code, code, msg)
		}
	}
	if w := g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID+"/outputs/collect", ""); w.Code != 404 {
		t.Errorf("another word than output: %d", w.Code)
	}
	secret := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(secret, []byte("aws_secret_access_key = x"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(p)
	if err := os.Symlink(secret, p); err != nil {
		t.Fatal(err)
	}
	if w := g.call("GET", path, ""); w.Code != 422 || strings.Contains(w.Body.String(), "aws_secret") {
		t.Errorf("followed a link: %d %s", w.Code, w.Body)
	}
	os.Remove(p)
	if err := os.Link(secret, p); err != nil {
		t.Fatal(err)
	}
	if w := g.call("GET", path, ""); w.Code != 422 || strings.Contains(w.Body.String(), "aws_secret") {
		t.Errorf("read a hard link: %d %s", w.Code, w.Body)
	}
	os.Remove(p)
	g.keep(in, run.ID, "collect", "output.json", strings.Repeat("x", appsOutputMax+1))
	if w := g.call("GET", path, ""); w.Code != 422 {
		t.Errorf("over the cap: %d", w.Code)
	} else if code, _ := errCode(t, w); code != "output_unsafe" {
		t.Errorf("over the cap: code %q", code)
	}
	g.keep(in, run.ID, "collect", "output.json", strings.Repeat("x", appsOutputMax))
	if w := g.call("GET", path, ""); w.Code != 200 || w.Body.Len() != appsOutputMax {
		t.Errorf("at the cap: %d, %d bytes", w.Code, w.Body.Len())
	}
}

// m5 (slice F review): a report.md the runner is still copying is never served.
// While a run is running its report is not offered or sent (the detail says
// has_report false, the file route answers no_report, the same rule the card's
// Latest report follows); once the run has ended both give it.
func TestAppsReportWaitsForTheRunToEnd(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	live := g.trialRun(in, store.StateRunning, "", nil)
	g.keep(in, live.ID, "report", "report.md", "# half a repo")
	var d appRunDetail
	g.decode(g.call("GET", "/api/projects/proj/apps/fixture/runs/"+live.ID, ""), &d)
	if d.HasReport {
		t.Fatalf("a running run offers its report: %+v", d)
	}
	w := g.call("GET", "/api/projects/proj/apps/fixture/runs/"+live.ID+"/report.md", "")
	if code, _ := errCode(t, w); w.Code != 404 || code != "no_report" || strings.Contains(w.Body.String(), "half a repo") {
		t.Fatalf("running run's report: %d %s", w.Code, w.Body)
	}
	done := g.trialRun(in, store.StateSucceeded, "ok", nil)
	g.keep(in, done.ID, "report", "report.md", "# whole report")
	g.decode(g.call("GET", "/api/projects/proj/apps/fixture/runs/"+done.ID, ""), &d)
	w = g.call("GET", "/api/projects/proj/apps/fixture/runs/"+done.ID+"/report.md", "")
	if !d.HasReport || w.Code != 200 || w.Body.String() != "# whole report" {
		t.Fatalf("ended run's report: %v %d %s", d.HasReport, w.Code, w.Body)
	}
}

// m3 (slice F review): the card is read again every 4 s while a run is in
// progress, so an ended run known to keep no report is not looked at again:
// its files were all kept before it ended, and they only go away later.
func TestAppsCardRemembersEndedRunsWithoutAReport(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	var scans []string
	appsRunScanHook = func(run, name string) { scans = append(scans, name) }
	t.Cleanup(func() { appsRunScanHook = nil })
	add := func(state string, report bool) store.Run {
		run := g.trialRun(in, state, "ok", nil)
		if report {
			g.keep(in, run.ID, "report", "report.md", "# r")
			g.keep(in, run.ID, "report", "report.json", `{"findings":[{}]}`)
		}
		return run
	}
	for i := 0; i < 5; i++ {
		add(store.StateSucceeded, false)
	}
	if c := g.card("proj"); c.ReportRun != "" || c.OpenFindings == nil || *c.OpenFindings != 0 {
		t.Fatalf("no report: %+v", c)
	}
	first := len(scans)
	if first != 10 { // five runs, once for report.md and once for report.json
		t.Fatalf("first read scanned %d times: %v", first, scans)
	}
	g.card("proj")
	g.card("proj")
	if len(scans) != first {
		t.Fatalf("the runs without a report were scanned again: %d -> %d", first, len(scans))
	}
	// A run that is still running is never remembered (it has no files yet) and costs no scan.
	live := add(store.StateRunning, false)
	g.card("proj")
	if len(scans) != first {
		t.Fatalf("a running run was scanned: %v", scans[first:])
	}
	_ = live
	// A newer ended run is scanned once; one that kept a report is found, every time.
	withReport := add(store.StateSucceeded, true)
	for i := 0; i < 3; i++ {
		c := g.card("proj")
		if c.ReportRun != withReport.ID || c.FindingsRun != withReport.ID || c.OpenFindings == nil || *c.OpenFindings != 1 {
			t.Fatalf("read %d: report_run %q findings_run %q findings %v", i, c.ReportRun, c.FindingsRun, c.OpenFindings)
		}
	}
	for _, n := range scans[first:] {
		if n != "report.md" && n != "report.json" {
			t.Fatalf("scan of %q", n)
		}
	}
}

// m3: only a clean "not there" is remembered. A report.md that is a link (not
// read) is looked at again, so it is found once it is a plain file.
func TestAppsCardDoesNotRememberAnUnsafeReport(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	p := g.keep(in, run.ID, "report", "report.md", "x")
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("# r"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(p)
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	if c := g.card("proj"); c.ReportRun != "" {
		t.Fatalf("a linked report was offered: %q", c.ReportRun)
	}
	os.Remove(p)
	g.keep(in, run.ID, "report", "report.md", "# r")
	if c := g.card("proj"); c.ReportRun != run.ID {
		t.Fatalf("a plain report was not found after a link was: %q", c.ReportRun)
	}
}

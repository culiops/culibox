package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestServeWiresTheAppsEngine: serve hands the engine every service it has and
// stops it in shutdownSteps. Each of these handles fails closed when dropped
// (no broker: every AWS step refused; no egress or layer: every step refused;
// no projects: every project missing; no StopApps/WaitApps: runs are cut by
// the broker and egress stopping under them), so no behaviour test of serve
// notices a drop. The pins read main.go, as TestServeWiresStoppingIntoShutdown
// does.
func TestServeWiresTheAppsEngine(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "appsEng := startApps(appsDeps{")
	if i < 0 {
		t.Fatal("main.go does not start the apps engine (appsEng := startApps(appsDeps{...}))")
	}
	j := strings.Index(src[i:], "})")
	if j < 0 {
		t.Fatal("main.go's startApps call does not end")
	}
	call := src[i : i+j]
	for _, f := range []struct{ name, re string }{
		{"layer", `\blayer:\s*layer,`},
		{"egress", `\begress:\s*egressSvc,`},
		{"broker", `\bbroker:\s*brokerSvc,`},
		{"projects", `\bprojects:\s*pm,`},
		// A presence check (F3 fix round 1, M4): the cards and GET /api/apps read it per project; nothing is decrypted.
		{"headless", `\bheadless:\s*lnch\.HeadlessReady,`},
		{"auth", `\bauth:\s*lnch,`},
		{"audit", `\baudit:\s*storeAudit,`},
		{"catalog", `\bcatalog:\s*catalog\.Default\(\),`},
		{"dataDir", `\bdataDir:\s*dataDir,`},
		{"cfg", `\bcfg:\s*cfg,`},
		// Without them no past skill run can be read.
		{"home", `\bhome:\s*home,`},
		{"accounts", `\baccounts:\s*accountNames\(accts\.List\),`},
		// Without it every Library skill is told as a plugin's.
		{"libraryCopy", `\blibraryCopy:\s*appsLibraryCopy\(libStore\),`},
		// Without it every Library copy counts as one a box may have written.
		{"librarySource", `\blibrarySource:\s*appsLibrarySource\(libStore\),`},
		// Dropped, every app signs in as the person and Recover never runs.
		{"unattended", `\bunattended:\s*unattendedSvc,`},
	} {
		if !regexp.MustCompile(f.re).MatchString(call) {
			t.Errorf("main.go's startApps call lacks %s (%s)", f.name, f.re)
		}
	}
	for _, re := range []string{
		`(?m)^\s*StopApps:\s+appsEng\.Begin,$`,
		`(?m)^\s*WaitApps:\s+func\(\) \{ appsEng\.Wait\(appsStopWait\) \},$`,
	} {
		if !regexp.MustCompile(re).MatchString(src) {
			t.Errorf("main.go's shutdownSteps lacks %s", re)
		}
	}
	// The engine starts after the services it is handed: every assignment of
	// each comes before the call (a later one would hand it nil).
	for _, v := range []string{"layer", "egressSvc", "brokerSvc", "pm", "storeAudit", "lnch", "unattendedSvc"} {
		ks := regexp.MustCompile(`(?m)^\s*(?:`+v+`(?:, \w+)* :?= |var `+v+` )`).FindAllStringIndex(src, -1)
		if len(ks) == 0 {
			t.Errorf("%s is never set in main.go", v)
		}
		for _, k := range ks {
			if k[0] > i {
				t.Errorf("%s is set after startApps (main.go offset %d)", v, k[0])
			}
		}
	}
	// The apps API (slice F1) is handed the engine, after it started.
	if k := regexp.MustCompile(`(?m)^\s*srv\.Apps = appsWeb\(appsEng, storeAudit\.StepRows\)$`).FindStringIndex(src); k == nil || k[0] < i {
		t.Error("main.go does not hand the apps engine to the web API (srv.Apps = appsWeb(appsEng, storeAudit.StepRows)) after startApps")
	}
}

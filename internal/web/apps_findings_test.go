package web

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/store"
)

// findingsDoc is a valid report.json of n findings, the last `collapsed` of
// them set aside; ids are f1, f2, ...; every finding has the answers real,
// planned and false-alarm.
func findingsDoc(n, collapsed int) string {
	var parts []string
	for i := 1; i <= n; i++ {
		parts = append(parts, fmt.Sprintf(`{"id":"f%d","group":"g","title":"Finding %d","collapsed":%v,`+
			`"options":[{"id":"real","label":"Real"},{"id":"planned","label":"Planned"},{"id":"false-alarm","label":"False alarm"}]}`,
			i, i, i > n-collapsed))
	}
	return `{"findings":[` + strings.Join(parts, ",") + `]}`
}

func oneFinding(mut func(m map[string]any)) string {
	m := map[string]any{"id": "f1", "group": "g", "title": "t", "collapsed": false,
		"options": []any{map[string]any{"id": "real", "label": "Real"}}}
	mut(m)
	b, _ := json.Marshal(map[string]any{"findings": []any{m}})
	return string(b)
}

func TestParseReportFindingsContract(t *testing.T) {
	got, err := parseReportFindings([]byte(`{"extra":1,"findings":[
	  {"id":"a-1","group":"tags","title":"Two <b>untagged</b>","collapsed":true,"extra":2,
	   "options":[{"id":"real","label":"Real","x":1},{"id":"planned","label":"Planned"}]},
	  {"id":"b","group":"g","title":"é","options":[{"id":"o","label":"O"}]}]}`))
	if err != nil || len(got) != 2 || got[0].ID != "a-1" || !got[0].Collapsed || got[0].Title != "Two <b>untagged</b>" ||
		len(got[0].Options) != 2 || got[1].Collapsed || got[1].Group != "g" {
		t.Fatalf("valid document: %+v %v", got, err)
	}
	if got, err := parseReportFindings([]byte(`{"readings":3}`)); err != nil || len(got) != 0 {
		t.Fatalf("no findings key: %v %v", got, err)
	}
	opts := func(n int) []any {
		var o []any
		for i := 0; i < n; i++ {
			o = append(o, map[string]any{"id": fmt.Sprintf("o%d", i), "label": "L"})
		}
		return o
	}
	var many []string
	for i := 0; i < 501; i++ {
		many = append(many, fmt.Sprintf(`{"id":"f%d","group":"g","title":"t","options":[{"id":"a","label":"A"}]}`, i))
	}
	for name, doc := range map[string]string{
		"id with a space":     oneFinding(func(m map[string]any) { m["id"] = "a b" }),
		"uppercase id":        oneFinding(func(m map[string]any) { m["id"] = "A" }),
		"id of 65 characters": oneFinding(func(m map[string]any) { m["id"] = strings.Repeat("a", 65) }),
		"group of 33":         oneFinding(func(m map[string]any) { m["group"] = strings.Repeat("a", 33) }),
		"no group":            oneFinding(func(m map[string]any) { delete(m, "group") }),
		"0 options":           oneFinding(func(m map[string]any) { m["options"] = opts(0) }),
		"5 options":           oneFinding(func(m map[string]any) { m["options"] = opts(5) }),
		"null options":        oneFinding(func(m map[string]any) { m["options"] = nil }),
		"25-rune label": oneFinding(func(m map[string]any) {
			m["options"] = []any{map[string]any{"id": "a", "label": strings.Repeat("é", 25)}}
		}),
		"empty label":          oneFinding(func(m map[string]any) { m["options"] = []any{map[string]any{"id": "a", "label": ""}} }),
		"option id with a dot": oneFinding(func(m map[string]any) { m["options"] = []any{map[string]any{"id": "a.b", "label": "A"}} }),
		"same option id twice": oneFinding(func(m map[string]any) {
			m["options"] = []any{map[string]any{"id": "a", "label": "A"}, map[string]any{"id": "a", "label": "B"}}
		}),
		"201-rune title":        oneFinding(func(m map[string]any) { m["title"] = strings.Repeat("é", 201) }),
		"empty title":           oneFinding(func(m map[string]any) { m["title"] = "" }),
		"collapsed not a bool":  oneFinding(func(m map[string]any) { m["collapsed"] = "yes" }),
		"duplicate id":          `{"findings":[` + findingsDoc(1, 0)[13:len(findingsDoc(1, 0))-2] + `,` + findingsDoc(1, 0)[13:len(findingsDoc(1, 0))-2] + `]}`,
		"501 findings":          `{"findings":[` + strings.Join(many, ",") + `]}`,
		"findings an object":    `{"findings":{"id":"a"}}`,
		"findings a string":     `{"findings":"none"}`,
		"findings null":         `{"findings":null}`,
		"an entry that is null": `{"findings":[null]}`,
		"an entry that is 1":    `{"findings":[1]}`,
		"not json":              `not json`,
		"newline in title":      oneFinding(func(m map[string]any) { m["title"] = "a\nb" }),
		"NUL in title":          oneFinding(func(m map[string]any) { m["title"] = "a\u0000b" }),
		"tab in label":          oneFinding(func(m map[string]any) { m["options"] = []any{map[string]any{"id": "a", "label": "A\tB"}} }),
		"DEL in title":          oneFinding(func(m map[string]any) { m["title"] = "a\u007fb" }),
		"C1 in title":           oneFinding(func(m map[string]any) { m["title"] = "a\u0085b" }),
		"C1 end in label":       oneFinding(func(m map[string]any) { m["options"] = []any{map[string]any{"id": "a", "label": "A\u009fB"}} }),
		"LRM in title":          oneFinding(func(m map[string]any) { m["title"] = "a\u200eb" }),
		"RLM in title":          oneFinding(func(m map[string]any) { m["title"] = "a\u200fb" }),
		"RLO in title":          oneFinding(func(m map[string]any) { m["title"] = "a\u202eb" }),
		"LRE in label":          oneFinding(func(m map[string]any) { m["options"] = []any{map[string]any{"id": "a", "label": "A\u202aB"}} }),
		"isolate in title":      oneFinding(func(m map[string]any) { m["title"] = "a\u2066b" }),
		"pop isolate in title":  oneFinding(func(m map[string]any) { m["title"] = "a\u2069b" }),
		"one bad among good":    `{"findings":[` + findingsDoc(1, 0)[13:len(findingsDoc(1, 0))-2] + `,{"id":"x y"}]}`,
	} {
		if got, err := parseReportFindings([]byte(doc)); err == nil {
			t.Errorf("%s: parsed %+v", name, got)
		}
	}
	// The edges that are allowed.
	for name, doc := range map[string]string{
		"500 findings": `{"findings":[` + strings.Join(many[:500], ",") + `]}`,
		"24-rune label": oneFinding(func(m map[string]any) {
			m["options"] = []any{map[string]any{"id": "a", "label": strings.Repeat("é", 24)}}
		}),
		"200-rune title":     oneFinding(func(m map[string]any) { m["title"] = strings.Repeat("é", 200) }),
		"4 options":          oneFinding(func(m map[string]any) { m["options"] = opts(4) }),
		"64-character id":    oneFinding(func(m map[string]any) { m["id"] = strings.Repeat("a", 64) }),
		"32-character group": oneFinding(func(m map[string]any) { m["group"] = strings.Repeat("a", 32) }),
	} {
		if _, err := parseReportFindings([]byte(doc)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The documents the visual-check world seeds (cmd/culibox/appsfixture.go, built with a tag) are read from its source: a typo there fails
// here, not as "could not be read" on screen.
func TestAppsFixtureWorldFindingsFollowTheContract(t *testing.T) {
	src, err := os.ReadFile("../../cmd/culibox/appsfixture.go")
	if err != nil {
		t.Fatal(err)
	}
	doc := func(name string) string {
		m := regexp.MustCompile("(?s)const " + name + " = `(.*?)`").FindSubmatch(src)
		if m == nil {
			t.Fatalf("%s not found in appsfixture.go", name)
		}
		return string(m[1])
	}
	got, err := parseReportFindings([]byte(doc("fxFindings")))
	if err != nil || len(got) != 2 || got[0].Collapsed || !got[1].Collapsed {
		t.Fatalf("fxFindings: %+v %v", got, err)
	}
	if got, err := parseReportFindings([]byte(doc("fxBadFindings"))); err == nil {
		t.Fatalf("fxBadFindings parsed: %+v", got)
	}
}

const fbBase = "/api/projects/proj/apps/fixture/runs/"

// endedWithFindings is an ended run whose report step kept doc.
func endedWithFindings(g *appsRig, in store.Instance, doc string) store.Run {
	g.t.Helper()
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	g.keep(in, run.ID, "report", "report.json", doc)
	return run
}

func TestFeedbackPostRefusesUnknownFindingAndOption(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := endedWithFindings(g, in, findingsDoc(2, 0))
	for name, body := range map[string]string{
		"id not in the report": `{"finding_id":"nope","answer":"real"}`,
		"option maybe":         `{"finding_id":"f1","answer":"maybe"}`,
		"no answer":            `{"finding_id":"f1","answer":""}`,
		"id of another shape":  `{"finding_id":"../f1","answer":"real"}`,
	} {
		w := g.call("POST", fbBase+run.ID+"/feedback", body)
		if w.Code != 422 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if fb, _ := g.st.FeedbackFor(in.ID, 10); len(fb) != 0 {
		t.Fatalf("stored %+v", fb)
	}
	if w := g.call("POST", fbBase+run.ID+"/feedback", `{"finding_id":"f1","answer":"real","extra":1}`); w.Code != 400 {
		t.Errorf("unknown field: %d", w.Code)
	}
	// A report the contract refuses takes no answer, and says why.
	bad := endedWithFindings(g, in, oneFinding(func(m map[string]any) { m["id"] = "a b" }))
	w := g.call("POST", fbBase+bad.ID+"/feedback", `{"finding_id":"a b","answer":"real"}`)
	if code, _ := errCode(t, w); w.Code != 422 || code != "findings_unreadable" {
		t.Errorf("unreadable report: %d %s", w.Code, w.Body)
	}
	// A run with no report.json.
	none := g.trialRun(in, store.StateSucceeded, "ok", nil)
	if w := g.call("POST", fbBase+none.ID+"/feedback", `{"finding_id":"f1","answer":"real"}`); w.Code != 422 {
		t.Errorf("no report: %d", w.Code)
	}
	if got := g.auditActions(); len(got) != 1 { // the enable row only
		t.Errorf("audit rows: %v", got)
	}
}

func TestFeedbackPostRefusesRunningRun(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateRunning, "", nil)
	g.keep(in, run.ID, "report", "report.json", findingsDoc(1, 0))
	w := g.call("POST", fbBase+run.ID+"/feedback", `{"finding_id":"f1","answer":"real"}`)
	if w.Code != 422 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got, _ := g.st.GetRun(run.ID); got.Kept {
		t.Fatal("a running run was kept")
	}
	if w := g.call("GET", fbBase+run.ID+"/findings", ""); w.Code != 404 {
		t.Errorf("findings of a running run: %d", w.Code)
	}
}

func TestFeedbackPostWritesAnswerAuditAndKeepsRun(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := endedWithFindings(g, in, findingsDoc(2, 1))
	before := len(g.rec.events)
	w := g.call("POST", fbBase+run.ID+"/feedback", `{"finding_id":"f1","answer":"planned"}`)
	var got struct {
		FindingID string `json:"finding_id"`
		Answer    string `json:"answer"`
		At        string `json:"at"`
	}
	g.decode(w, &got)
	if got.FindingID != "f1" || got.Answer != "planned" || got.At == "" {
		t.Fatalf("reply %+v", got)
	}
	fb, err := g.st.FeedbackFor(in.ID, 10)
	if err != nil || len(fb) != 1 || fb[0].FindingID != "f1" || fb[0].Answer != "planned" || fb[0].Group != "g" ||
		fb[0].RunID != run.ID || fb[0].Actor != appsActor || fb[0].InstanceID != in.ID {
		t.Fatalf("stored %+v %v", fb, err)
	}
	rows := g.rec.events[before:]
	if len(rows) != 1 || rows[0].Action != appsFeedbackAction || rows[0].Name != "proj/fixture" || rows[0].Actor != appsActor ||
		!strings.Contains(rows[0].Detail, "f1") || !strings.Contains(rows[0].Detail, "planned") {
		t.Fatalf("audit rows %+v", rows)
	}
	if r, _ := g.st.GetRun(run.ID); !r.Kept {
		t.Fatal("the run is not kept")
	}
	// A second answer replaces the first (one answer per finding).
	g.decode(g.call("POST", fbBase+run.ID+"/feedback", `{"finding_id":"f1","answer":"real"}`), &got)
	if fb, _ := g.st.FeedbackFor(in.ID, 10); len(fb) != 1 || fb[0].Answer != "real" {
		t.Fatalf("after the second answer: %+v", fb)
	}
	// A row that cannot be written refuses the answer.
	g.rec.err = fmt.Errorf("disk full")
	if w := g.call("POST", fbBase+run.ID+"/feedback", `{"finding_id":"f2","answer":"real"}`); w.Code != 500 {
		t.Fatalf("audit failure: %d", w.Code)
	}
	g.rec.err = nil
	if fb, _ := g.st.FeedbackFor(in.ID, 10); len(fb) != 1 {
		t.Fatalf("answer stored without its row: %+v", fb)
	}
	// An answer on a set-aside finding is allowed.
	if w := g.call("POST", fbBase+run.ID+"/feedback", `{"finding_id":"f2","answer":"false-alarm"}`); w.Code != 200 {
		t.Fatalf("set-aside finding: %d %s", w.Code, w.Body)
	}
}

func TestFeedbackPostNeedsBrowserGuards(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := endedWithFindings(g, in, findingsDoc(1, 0))
	body := `{"finding_id":"f1","answer":"real"}`
	before := len(g.rec.events)
	for name, w := range map[string]int{
		"bearer":       g.callAs("POST", fbBase+run.ID+"/feedback", body, credBearer, "http://"+host).Code,
		"other origin": g.callAs("POST", fbBase+run.ID+"/feedback", body, credCookie, "https://evil.example").Code,
		"no origin":    g.callAs("POST", fbBase+run.ID+"/feedback", body, credCookie, "").Code,
	} {
		if w != 403 {
			t.Errorf("%s: %d", name, w)
		}
	}
	if fb, _ := g.st.FeedbackFor(in.ID, 10); len(fb) != 0 {
		t.Fatalf("stored %+v", fb)
	}
	if r, _ := g.st.GetRun(run.ID); r.Kept {
		t.Fatal("kept by a refused request")
	}
	if len(g.rec.events) == before {
		t.Error("the refusal was not audited")
	}
	// Not other methods or shapes.
	if w := g.call("GET", fbBase+run.ID+"/feedback", ""); w.Code != 404 {
		t.Errorf("GET feedback: %d", w.Code)
	}
	if w := g.call("POST", fbBase+run.ID+"/findings", `{}`); w.Code != 404 {
		t.Errorf("POST findings: %d", w.Code)
	}
	// Another project's run is no run of this app.
	other := g.enable("other")
	orun := endedWithFindings(g, other, findingsDoc(1, 0))
	if w := g.call("POST", fbBase+orun.ID+"/feedback", body); w.Code != 404 {
		t.Errorf("another project's run: %d", w.Code)
	}
}

func TestFindingsGetCarriesCurrentAnswer(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := endedWithFindings(g, in, findingsDoc(2, 1))
	type view struct {
		Findings []struct {
			ID        string `json:"id"`
			Group     string `json:"group"`
			Title     string `json:"title"`
			Collapsed bool   `json:"collapsed"`
			Options   []struct{ ID, Label string }
			Answer    *struct{ Answer, At string }
		} `json:"findings"`
		Error string `json:"error"`
	}
	var v view
	g.decode(g.call("GET", fbBase+run.ID+"/findings", ""), &v)
	if len(v.Findings) != 2 || v.Findings[0].Answer != nil || v.Findings[1].Answer != nil || !v.Findings[1].Collapsed ||
		v.Findings[0].Title != "Finding 1" || len(v.Findings[0].Options) != 3 {
		t.Fatalf("before an answer: %+v", v)
	}
	if w := g.call("POST", fbBase+run.ID+"/feedback", `{"finding_id":"f1","answer":"planned"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// The answer is the instance's: a newer run with the same finding id shows it.
	g.now = g.now.Add(time.Hour)
	newer := endedWithFindings(g, in, findingsDoc(1, 0))
	for _, id := range []string{run.ID, newer.ID} {
		v = view{}
		g.decode(g.call("GET", fbBase+id+"/findings", ""), &v)
		if v.Findings[0].Answer == nil || v.Findings[0].Answer.Answer != "planned" || v.Findings[0].Answer.At == "" {
			t.Fatalf("run %s: %+v", id, v.Findings[0])
		}
	}
	if len(v.Findings) != 1 {
		t.Fatalf("newer run: %+v", v)
	}
	// An unreadable list: 200, one line, no findings.
	bad := endedWithFindings(g, in, `{"findings":[{"id":"a b"}]}`)
	v = view{}
	g.decode(g.call("GET", fbBase+bad.ID+"/findings", ""), &v)
	if v.Error != "The findings in this report could not be read." || len(v.Findings) != 0 {
		t.Fatalf("unreadable: %+v", v)
	}
	// No report.json: 404.
	none := g.trialRun(in, store.StateSucceeded, "ok", nil)
	if w := g.call("GET", fbBase+none.ID+"/findings", ""); w.Code != 404 {
		t.Fatalf("no report: %d", w.Code)
	}
	if w := g.callAs("GET", fbBase+run.ID+"/findings", "", credBearer, "http://"+host); w.Code != 403 {
		t.Fatalf("bearer read: %d", w.Code)
	}
}

func TestOpenFindingsCountsOnlyNotCollapsed(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := endedWithFindings(g, in, findingsDoc(3, 1))
	if c := g.card("proj"); c.OpenFindings == nil || *c.OpenFindings != 2 || c.FindingsRun != run.ID {
		t.Fatalf("card %+v", c)
	}
	// A list the contract refuses has no count, never its raw length.
	g.now = g.now.Add(time.Hour)
	endedWithFindings(g, in, `{"findings":[1,2,3]}`)
	if c := g.card("proj"); c.OpenFindings != nil {
		t.Fatalf("unreadable list counted: %d", *c.OpenFindings)
	}
}

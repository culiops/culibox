package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"
	"runtime"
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
		"Arabic letter mark":    oneFinding(func(m map[string]any) { m["title"] = "a\u061cb" }),
		"zero-width space":      oneFinding(func(m map[string]any) { m["title"] = "a\u200bb" }),
		"byte order mark":       oneFinding(func(m map[string]any) { m["options"] = []any{map[string]any{"id": "a", "label": "A\ufeffB"}} }),
		"tag character":         oneFinding(func(m map[string]any) { m["title"] = "a\U000e0041b" }),
		"line separator":        oneFinding(func(m map[string]any) { m["title"] = "a\u2028b" }),
		"paragraph separator":   oneFinding(func(m map[string]any) { m["title"] = "a\u2029b" }),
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

// A hostile report.json is refused without decoding it whole: 4 MiB of one-byte entries once cost 259 MB and 1.6 s a parse.
func TestParseReportFindingsHostileDocumentIsBounded(t *testing.T) {
	hostile := []byte(`{"findings":[` + strings.Repeat("0,", 2<<20) + `0]}`)
	// 600 valid, tiny entries: over the count, so refused; and a document of 20000 more of them is refused after the 501st.
	var valid strings.Builder
	valid.WriteString(`{"findings":[`)
	for i := 0; i < 20000; i++ {
		if i > 0 {
			valid.WriteString(",")
		}
		fmt.Fprintf(&valid, `{"id":"f%d","group":"g","title":"t","options":[{"id":"a","label":"A"}]}`, i)
	}
	valid.WriteString(`]}`)
	for name, doc := range map[string][]byte{"entries that are numbers": hostile, "20000 valid entries": []byte(valid.String())} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, err := parseReportFindings(doc)
		runtime.ReadMemStats(&after)
		if err == nil {
			t.Errorf("%s: parsed", name)
		}
		if got := after.TotalAlloc - before.TotalAlloc; got > 8<<20 {
			t.Errorf("%s: a %d-byte document allocated %d bytes", name, len(doc), got)
		}
	}
	// Exactly 600 tiny entries are over the count too.
	var six []string
	for i := 0; i < 600; i++ {
		six = append(six, fmt.Sprintf(`{"id":"f%d","group":"g","title":"t","options":[{"id":"a","label":"A"}]}`, i))
	}
	if _, err := parseReportFindings([]byte(`{"findings":[` + strings.Join(six, ",") + `]}`)); err == nil {
		t.Error("600 entries parsed")
	}
	// An entry with a long options list is cut at five, not decoded whole.
	opts := `{"id":"a","label":"A"},`
	long := `{"findings":[{"id":"f","group":"g","title":"t","options":[` + strings.Repeat(opts, 1<<17) + `{"id":"b","label":"B"}]}]}`
	longB := []byte(long)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	if _, err := parseReportFindings(longB); err == nil {
		t.Error("an entry with 131073 options parsed")
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 12<<20 { // the unbounded decode took 30 MB+; the entry's own bytes are ~3 MB
		t.Errorf("long options list allocated %d bytes", got)
	}
}

// The parser reads a document as a stream and stops at the 501st entry: a counting reader shows how far it got.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func TestParseFindingsStreamStopsAtThe501stEntry(t *testing.T) {
	var doc strings.Builder
	doc.WriteString(`{"findings":[`)
	for i := 0; i < 20000; i++ {
		if i > 0 {
			doc.WriteString(",")
		}
		fmt.Fprintf(&doc, `{"id":"f%d","group":"g","title":"t","options":[{"id":"a","label":"A"}]}`, i)
	}
	doc.WriteString(`]}`)
	cr := &countingReader{r: strings.NewReader(doc.String())}
	if _, err := parseFindingsStream(cr); err == nil {
		t.Fatal("parsed")
	}
	if cr.n > 256<<10 {
		t.Fatalf("read %d of %d bytes before refusing", cr.n, doc.Len())
	}
}

// A repeated "options" key replaces the list (the last one wins, as json.Unmarshal's does); it never adds to it.
func TestParseReportFindingsRepeatedOptionsKeyReplaces(t *testing.T) {
	o := func(id string) string { return `{"id":"` + id + `","label":"L"}` }
	doc := func(opts string) []byte {
		return []byte(`{"findings":[{"id":"f","group":"g","title":"t",` + opts + `}]}`)
	}
	if got, err := parseReportFindings(doc(`"options":[` + o("a") + `],"options":[]`)); err == nil {
		t.Errorf("a list emptied by a later key parsed: %+v", got)
	}
	got, err := parseReportFindings(doc(`"options":[` + o("a") + `,` + o("b") + `,` + o("c") + `],"options":[` + o("d") + `,` + o("e") + `]`))
	if err != nil || len(got) != 1 || len(got[0].Options) != 2 || got[0].Options[0].ID != "d" || got[0].Options[1].ID != "e" {
		t.Errorf("last key wins: %+v %v", got, err)
	}
}

func TestParseReportFindingsStreamKeepsTheOldRules(t *testing.T) {
	ok := `{"id":"a","group":"g","title":"t","options":[{"id":"o","label":"O"}]}`
	for name, doc := range map[string]string{
		"unknown keys before and after, any type": `{"a":{"x":[1,2,{"y":null}]},"findings":[` + ok + `],"z":"s","n":1.5}`,
		"key in other case":                       `{"Findings":[` + ok + `]}`,
	} {
		if got, err := parseReportFindings([]byte(doc)); err != nil || len(got) != 1 {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	for name, doc := range map[string]string{
		"trailing data":         `{"findings":[` + ok + `]} {}`,
		"trailing comma":        `{"findings":[` + ok + `,]}`,
		"top level array":       `[` + ok + `]`,
		"top level null":        `null`,
		"empty":                 ``,
		"broken after findings": `{"findings":[` + ok + `],"x":}`,
		"unterminated":          `{"findings":[` + ok,
	} {
		if got, err := parseReportFindings([]byte(doc)); err == nil {
			t.Errorf("%s: parsed %v", name, got)
		}
	}
	// A second "findings" key does not rescue a bad first one, nor the other way round.
	for name, doc := range map[string]string{
		"bad then good": `{"findings":"x","findings":[` + ok + `]}`,
		"good then bad": `{"findings":[` + ok + `],"findings":"x"}`,
	} {
		if got, err := parseReportFindings([]byte(doc)); err == nil {
			t.Errorf("%s: %v", name, got)
		}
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
	if got := g.auditActions(); len(got) != 2 { // the turn on and its approval record only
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
		rows[0].Detail != "finding f1 on run "+run.ID+": planned" {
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

// A finding's edit reaches the run page as the app wrote it; a finding without one has no "edit" key at all.
func TestFindingsGetCarriesTheEdit(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	edit := `{"target":"review-notes","changes":[{"old":"a\n<b>","new":"c"}],"lines":["Seen in: 2 runs"],"warn":"Removes a line."}`
	run := endedWithFindings(g, in, `{"findings":[`+
		`{"id":"f1","group":"g","title":"t","options":[{"id":"ok","label":"OK"}],"edit":`+edit+`},`+
		`{"id":"f2","group":"g","title":"t","options":[{"id":"ok","label":"OK"}]}]}`)
	var v struct {
		Findings []map[string]any `json:"findings"`
	}
	g.decode(g.call("GET", fbBase+run.ID+"/findings", ""), &v)
	var want any
	if err := json.Unmarshal([]byte(edit), &want); err != nil {
		t.Fatal(err)
	}
	if len(v.Findings) != 2 || !reflect.DeepEqual(v.Findings[0]["edit"], want) {
		t.Fatalf("with an edit: %+v", v.Findings)
	}
	if _, has := v.Findings[1]["edit"]; has {
		t.Fatalf("without an edit: %+v", v.Findings[1])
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

// A list the contract refuses is parsed once: the card remembers the verdict per run, as it remembers a good count.
func TestAppsCardRemembersAnUnreadableFindingsList(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := endedWithFindings(g, in, `{"findings":[{"id":"a b"}]}`)
	var reads int
	appsRunScanHook = func(_, name string) {
		if name == "report.json" {
			reads++
		}
	}
	t.Cleanup(func() { appsRunScanHook = nil })
	for i := 0; i < 3; i++ {
		if c := g.card("proj"); c.OpenFindings != nil || c.FindingsRun != run.ID {
			t.Fatalf("card %d: %+v", i, c)
		}
	}
	if reads != 1 {
		t.Fatalf("report.json read %d times for 3 card reads; want 1", reads)
	}
	// A newer good run is counted again.
	g.now = g.now.Add(time.Hour)
	endedWithFindings(g, in, findingsDoc(2, 0))
	if c := g.card("proj"); c.OpenFindings == nil || *c.OpenFindings != 2 {
		t.Fatalf("newer run: %+v", c)
	}
}

// An app that reads no past runs, and a finding with no edit, are answered byte for byte as before, with no search.
func TestFindingsGetWithoutPastRunsHasNoButton(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	doc := `{"findings":[{"id":"f1","group":"g","title":"t","options":[{"id":"later","label":"Later"}],"edit":{"target":"s",` +
		`"changes":[{"old":"a","new":"b"}],"apply":{"skill":"s","whose":"project","base":"` + strings.Repeat("a", 64) + `"}}}]}`
	run := endedWithFindings(g, in, doc)
	before := g.call("GET", fbBase+run.ID+"/findings", "").Body.String()
	g.e.FindSkill = func(context.Context, string, string, string, []string) (SkillFile, error) {
		t.Error("a skill was looked for")
		return nil, ErrSkillChanged
	}
	after := g.call("GET", fbBase+run.ID+"/findings", "").Body.String()
	if after != before || strings.Contains(after, `"use"`) || !strings.Contains(after, `"apply"`) {
		t.Errorf("before %s\nafter %s", before, after)
	}
}

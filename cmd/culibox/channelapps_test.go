package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	chat "github.com/culiops/culibox/internal/channel"
	"github.com/culiops/culibox/internal/permission"
)

// channelAppsRig is an apps store with the app "cost" on in the project "proj",
// approved, whose step "report" writes a report.md.
type channelAppsRig struct {
	t       *testing.T
	eng     *appsEngine
	in      store.Instance
	now     time.Time
	dataDir string
}

func newChannelAppsRig(t *testing.T) (*channelAppsRig, *channelApps) {
	t.Helper()
	g := &channelAppsRig{t: t, now: time.Unix(1_800_000_000, 0), dataDir: t.TempDir()}
	st, err := store.Open(filepath.Join(g.dataDir, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	needs, err := json.Marshal(manifest.Manifest{App: "cost", Steps: []manifest.Step{
		{ID: "fetch"}, {ID: "report", Files: []string{"report.md", "report.json"}}}})
	if err != nil {
		t.Fatal(err)
	}
	g.in = store.Instance{ID: "0123456789abcdef", Project: "proj", App: "cost", Version: "1.0.0", Enabled: true,
		ConfirmedNeeds: string(needs), NeedsHash: "h", ScheduleHHMM: "07:00"}
	if err := st.InsertInstanceRequest(g.in, permission.Request{ID: "req-1", Project: "proj", App: "cost", InstanceID: g.in.ID,
		Mode: permission.Reusable, State: permission.Trial, Term: permission.Term90Days, NeedsHash: "h",
		Power: permission.Power{Format: permission.ReadFormat}}); err != nil {
		t.Fatal(err)
	}
	g.eng = &appsEngine{Store: st, logf: t.Logf, deps: appsDeps{dataDir: g.dataDir}}
	src := newChannelApps(g.eng).(*channelApps)
	src.now = func() time.Time { return g.now }
	return g, src
}

// run adds a run that ended an hour ago, with one step "report" in the same
// state; report is its report.json, "" for none.
func (g *channelAppsRig) run(id, trigger, state, class, reason, report string) {
	g.t.Helper()
	at := g.now.Add(-time.Hour)
	if err := g.eng.Store.InsertRun(store.Run{ID: id, InstanceID: g.in.ID, Trigger: trigger, State: state, Class: class, Reason: reason,
		AppVersion: "1.0.0", CreatedAt: at, StartedAt: at, EndedAt: at}); err != nil {
		g.t.Fatal(err)
	}
	if err := g.eng.Store.InsertStep(store.Step{RunID: id, Step: "report", Attempt: 1, State: state, StartedAt: at, EndedAt: at}); err != nil {
		g.t.Fatal(err)
	}
	if report != "" {
		dir := filepath.Join(g.dataDir, "apps", g.in.ID, "runs", id, "report")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			g.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "report.json"), []byte(report), 0o600); err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *channelAppsRig) entry(list []chat.Entry, title string) chat.Entry {
	g.t.Helper()
	for _, e := range list {
		if e.Title == title {
			if e.Kind != chat.KindNotice || e.Ref != g.in.ID || e.Project != "proj" || e.Switch != "cost" || e.Path != "/" ||
				e.Since.IsZero() || e.Prompt == "" || e.Note != "" || e.Can != (chat.Can{}) || e.Host {
				g.t.Errorf("entry %+v", e)
			}
			return e
		}
	}
	g.t.Fatalf("no entry %q in %+v", title, list)
	return chat.Entry{}
}

func (g *channelAppsRig) read(src *channelApps, e chat.Entry, want string) chat.Content {
	g.t.Helper()
	got, err := src.Read(e.Ref, e.Prompt)
	if err != nil || got.Text != want || len(got.Questions) != 0 || got.Command != "" {
		g.t.Errorf("Read(%s) = %+v, %v; want %q", e.Title, got, err, want)
	}
	return got
}

const (
	chanRun1 = "00000000000000a1"
	chanRun2 = "00000000000000a2"
	chanRun3 = "00000000000000a3"
	chanRun4 = "00000000000000a4"
)

func TestChannelAppsRunsAndReports(t *testing.T) {
	g, src := newChannelAppsRig(t)
	g.run(chanRun1, "schedule", store.StateFailed, "crash", "step report: SECRETWORD", "")
	g.run(chanRun2, "now", store.StateSucceeded, "ok", "", `{"findings": [
		{"id": "a", "group": "g", "title": "SECRETWORD", "collapsed": false, "options": [{"id": "real", "label": "Real"}]},
		{"id": "b", "group": "g", "title": "SECRETWORD", "collapsed": true, "options": [{"id": "real", "label": "Real"}]}]}`)
	g.run(chanRun3, store.TriggerTrial, store.StateFailed, "crash", "SECRETWORD", "")
	g.run(chanRun4, "schedule", store.StateSkipped, "skipped_missed", "SECRETWORD", "")

	list := src.Entries()
	if len(list) != 2 {
		t.Fatalf("entries %+v, want the failed run and the report", list)
	}
	if b, _ := json.Marshal(list); strings.Contains(string(b), "SECRETWORD") {
		t.Errorf("an entry holds a word of the app: %s", b)
	}
	failed, ready := g.entry(list, "cost · run failed"), g.entry(list, "cost · report ready")
	g.read(src, failed, "Failed, a step stopped with an error. Step: report.\nOpen CuliBox to read the whole reason.")
	g.read(src, ready, "1 open finding. Open CuliBox to read the report.")

	// The report is a link to something else, or gone (retention).
	path := filepath.Join(g.dataDir, "apps", g.in.ID, "runs", chanRun2, "report", "report.json")
	if err := os.Rename(path, filepath.Join(g.dataDir, "other")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(g.dataDir, "other"), path); err != nil {
		t.Fatal(err)
	}
	g.read(src, ready, "Open CuliBox to read the report.")
	if len(src.Entries()) != 2 {
		t.Error("the entries read the run folder")
	}

	// Only what is still news can be read, and nothing can be answered.
	for _, c := range [][2]string{{ready.Ref, "x"}, {"x", ready.Prompt}, {g.in.ID, chanRun3 + ":failed"}} {
		if _, err := src.Read(c[0], c[1]); !errors.Is(err, chat.ErrGone) {
			t.Errorf("Read(%q, %q) = %v, want ErrGone", c[0], c[1], err)
		}
	}
	var no *chat.Refusal
	if _, err := src.Answer(context.Background(), ready.Ref, ready.Prompt, chat.Answer{Text: "yes"}); !errors.As(err, &no) || no.Touched {
		t.Errorf("Answer = %v, want a refusal", err)
	}

	g.now = g.now.Add(25 * time.Hour)
	if list := src.Entries(); len(list) != 0 {
		t.Errorf("a day later: %+v", list)
	}
}

// The runner cuts a program's error output before it stores it, so a reason can
// hold half a secret, which no mask knows. None of the reason is told, whatever
// the class.
func TestChannelAppsReasonStaysInCuliBox(t *testing.T) {
	half := strings.Repeat("Q", 9) + "abcdefghij" // the end of a token whose start was cut off
	for class, want := range map[string]string{
		"crash":          "Failed, a step stopped with an error. Step: report.",
		"auth":           "Stopped, the agent account is not signed in. Step: report.",
		"schema_invalid": "Failed, the agent's answer had the wrong shape. Step: report.",
		"made_up":        "Failed. Step: report.",
	} {
		g, src := newChannelAppsRig(t)
		g.run(chanRun1, "schedule", store.StateFailed, class,
			"step report: no result line: the agent ended without a final result; its last error output: "+half+" refused", "")
		got := g.read(src, g.entry(src.Entries(), "cost · run failed"), want+"\nOpen CuliBox to read the whole reason.")
		if b, _ := json.Marshal(got); strings.Contains(string(b), half) || strings.Contains(string(b), "refused") {
			t.Errorf("%s: the reason is told: %s", class, b)
		}
	}

	// The words are the card's, and each class of the runner has some.
	card, err := os.ReadFile("../../internal/web/static/appsmodel.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range runner.AllClasses() {
		if w := channelRunWords[c]; c != runner.ClassOK && (w == "" || !strings.Contains(string(card), string(c)+`: "`+w+`"`)) {
			t.Errorf("class %s: %q is not what the card says", c, w)
		}
	}
}

// A run that a stop of CuliBox cut off says so.
func TestChannelAppsRunCutOff(t *testing.T) {
	g, src := newChannelAppsRig(t)
	if ok, err := g.eng.Store.ApproveTrial(g.in.ID, "1.0.0", "h", chanRun3, "you", "culibox", time.Now().Add(-time.Hour)); !ok || err != nil {
		t.Fatalf("ApproveTrial = %v %v", ok, err)
	}
	if err := g.eng.Store.InsertRun(store.Run{ID: chanRun1, InstanceID: g.in.ID, Trigger: "schedule", State: store.StateRunning,
		NeedsHash: "h", AppVersion: "1.0.0", CreatedAt: g.now.Add(-3 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.eng.Store.MarkOrphansCrashed(g.now); err != nil {
		t.Fatal(err)
	}
	g.read(src, g.entry(src.Entries(), "cost · run failed"),
		"Failed, CuliBox stopped during the run.\nOpen CuliBox to read the whole reason.")
}

func TestChannelAppsApprovalEnded(t *testing.T) {
	g, src := newChannelAppsRig(t)
	at := g.now.AddDate(0, 0, -90).Add(-time.Hour)
	if ok, err := g.eng.Store.ApproveTrial(g.in.ID, "1.0.0", "h", chanRun1, "you", "culibox", at); !ok || err != nil {
		t.Fatalf("ApproveTrial = %v %v", ok, err)
	}
	e := g.entry(src.Entries(), "cost · approval ended")
	got, err := src.Read(e.Ref, e.Prompt)
	if err != nil || !strings.HasPrefix(got.Text, "The approval ended on ") || !strings.HasSuffix(got.Text, "renew it to let the app run again.") {
		t.Errorf("Read = %q, %v", got.Text, err)
	}

	if got := channelAppsOf(g.eng, "proj"); len(got) != 1 || got[0] != (chat.App{Name: "cost", Title: "cost"}) {
		t.Errorf("channelAppsOf = %+v", got)
	}
	if err := g.eng.Store.SetEnabled(g.in.ID, false); err != nil {
		t.Fatal(err)
	}
	if list, on := src.Entries(), channelAppsOf(g.eng, "proj"); len(list) != 0 || len(on) != 0 {
		t.Errorf("an app that is off: %+v, %+v", list, on)
	}
}

// A run that finished without a report tells nothing, and a store that cannot be
// asked keeps the entries of the last time.
func TestChannelAppsQuiet(t *testing.T) {
	for _, eng := range []*appsEngine{nil, {logf: t.Logf}} {
		if list, on := newChannelApps(eng).Entries(), channelAppsOf(eng, "proj"); len(list) != 0 || len(on) != 0 {
			t.Errorf("without a store: %+v, %+v", list, on)
		}
		if _, err := newChannelApps(eng).Read("a", "b"); !errors.Is(err, chat.ErrGone) {
			t.Errorf("Read without a store = %v", err)
		}
	}

	g, src := newChannelAppsRig(t)
	at := g.now.Add(-time.Minute)
	if err := g.eng.Store.InsertRun(store.Run{ID: chanRun1, InstanceID: g.in.ID, Trigger: "schedule", State: store.StateSucceeded,
		AppVersion: "1.0.0", CreatedAt: at, EndedAt: at}); err != nil {
		t.Fatal(err)
	}
	if list := src.Entries(); len(list) != 0 {
		t.Errorf("a run without a report: %+v", list)
	}
	g.run(chanRun2, "schedule", store.StateFailed, "crash", "why", "")
	want := src.Entries()
	g.eng.Store.Close()
	if got := src.Entries(); len(want) != 1 || len(got) != 1 || got[0] != want[0] {
		t.Errorf("after an error: %+v, want %+v", got, want)
	}
}

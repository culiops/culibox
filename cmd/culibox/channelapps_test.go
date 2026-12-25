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
// state; report is its report.md, "" for none.
func (g *channelAppsRig) run(id, trigger, state, reason, report string) {
	g.t.Helper()
	at := g.now.Add(-time.Hour)
	if err := g.eng.Store.InsertRun(store.Run{ID: id, InstanceID: g.in.ID, Trigger: trigger, State: state, Reason: reason,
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
		if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(report), 0o600); err != nil {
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

const (
	chanRun1 = "00000000000000a1"
	chanRun2 = "00000000000000a2"
	chanRun3 = "00000000000000a3"
	chanRun4 = "00000000000000a4"
)

func TestChannelAppsEntriesHoldNoWordOfAnApp(t *testing.T) {
	g, src := newChannelAppsRig(t)
	key := "AKIA" + strings.Repeat("Q", 16)
	g.run(chanRun1, "schedule", store.StateFailed, "step fetch: the step stopped; SECRETWORD "+key, "")
	g.run(chanRun2, "now", store.StateSucceeded, "", "# Weekly report\n\n3 to look at, SECRETWORD "+key+".\nOne more line.\n\n## Findings\n\ntext\n")
	g.run(chanRun3, store.TriggerTrial, store.StateFailed, "SECRETWORD", "")
	g.run(chanRun4, "schedule", store.StateSkipped, "SECRETWORD", "")

	list := src.Entries()
	if len(list) != 2 {
		t.Fatalf("entries %+v, want the failed run and the report", list)
	}
	if b, _ := json.Marshal(list); strings.Contains(string(b), "SECRETWORD") {
		t.Errorf("an entry holds a word of the app: %s", b)
	}

	failed := g.entry(list, "cost · run failed")
	got, err := src.Read(failed.Ref, failed.Prompt)
	if err != nil || !strings.HasPrefix(got.Text, "step fetch: the step stopped; SECRETWORD") || strings.Contains(got.Text, key) {
		t.Errorf("failed run: %q, %v", got.Text, err)
	}
	ready := g.entry(list, "cost · report ready")
	got, err = src.Read(ready.Ref, ready.Prompt)
	if want := "3 to look at, SECRETWORD [masked:aws-key-id].\nOne more line."; err != nil || got.Text != want {
		t.Errorf("report: %q, %v; want %q", got.Text, err, want)
	}

	// The files of the run are gone (retention), or are a link to something else.
	path := filepath.Join(g.dataDir, "apps", g.in.ID, "runs", chanRun2, "report", "report.md")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.dataDir, "other"), []byte("HOSTFILE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(g.dataDir, "other"), path); err != nil {
		t.Fatal(err)
	}
	if got, err := src.Read(ready.Ref, ready.Prompt); err != nil || got.Text != "Open CuliBox to read it." {
		t.Errorf("a report that is a link: %q, %v", got.Text, err)
	}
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
	g.run(chanRun2, "schedule", store.StateFailed, "why", "")
	want := src.Entries()
	g.eng.Store.Close()
	if got := src.Entries(); len(want) != 1 || len(got) != 1 || got[0] != want[0] {
		t.Errorf("after an error: %+v, want %+v", got, want)
	}
}

func TestChannelAppsFirstParagraph(t *testing.T) {
	long := strings.Repeat("a", 700)
	for in, want := range map[string]string{
		"":              "",
		"# Only a head": "Only a head",
		"# T\n\n| a |\n|---|\n\n```\ncode\n```\n\n![x](y)\n\n---\nFirst.\nSecond.\n\nThird.": "First.\nSecond.",
		"First.\n## Next\nmore": "First.",
		"```\nnever closed":     "",
		long:                    strings.Repeat("a", 600) + "…",
	} {
		if got := firstParagraph(in, channelReportWords); got != want {
			t.Errorf("firstParagraph(%.40q) = %q, want %q", in, got, want)
		}
	}
}

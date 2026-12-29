package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/skillruns"
)

// said is in every text of the collected records, so that a copy of any of them
// is found wherever it went.
const said = "quietly-marked-words"

const skillFolder = "/home/u/shop"

var someSHA = strings.Repeat("ab", 32)

// someFileSHA is of a file's bytes, header and all: not the sha of the body.
var someFileSHA = strings.Repeat("cd", 32)

func someRuns() skillruns.Input {
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	return skillruns.Input{
		Runs: []skillruns.Run{{Skill: "release-notes", Agent: "some-agent", Session: "s1", ID: "r1", TextSHA: someSHA,
			Tier: skillruns.TierHost, Start: at, End: at.Add(time.Minute), Ended: skillruns.EndedSessionEnd,
			Messages: []skillruns.Message{{At: at, How: skillruns.HowTyped, Before: "Done <ok>?", Text: said + " in a message", UUID: "u1"}},
			BaseDir:  skillFolder + "/.claude/skills/release-notes", UUID: "u0"}},
		Texts: map[string]string{someSHA: said + " loaded text\n"},
		Notes: []skillruns.Note{{Name: "n.md", Session: "s1", Text: said + " note", Tier: skillruns.TierBox}},
		Skills: []skillruns.Skill{
			{Name: "release-notes", Text: said + " skill text\n", SHA: someSHA, FileSHA: someFileSHA, Whose: skillruns.WhoseLinked, Place: "~/dotfiles/release-notes"},
			{Name: "gone-skill", Whose: skillruns.WhoseMissing},
		},
		Rules:   []skillruns.Rule{{Name: "AGENTS.md", Text: said + " rules\n"}},
		NotRead: []string{"1 conversation file could not be read"},
		Late:    map[skillruns.Tier]int{skillruns.TierHost: 140},
	}
}

type skillAsk struct {
	project string
	skills  []string
}

// readsSkillRuns gives the fixture app a source of past skill runs, on and
// confirmed, which its collect step takes in place of the cloud one, and a
// collector that hands in back.
func (r *runRig) readsSkillRuns(in skillruns.Input, err error) (asked *[]skillAsk) {
	r.t.Helper()
	r.app.Manifest.Params["skills"] = manifest.Param{Type: manifest.ParamSkills, Optional: true}
	r.app.Manifest.Sources["past"] = manifest.Source{Label: "Past runs", SkillRuns: &manifest.SkillRunsNeed{Param: "skills"}}
	r.withSteps(func(st *manifest.Step) {
		switch st.ID {
		case "collect":
			st.Sources = "past"
		case "check":
			st.Sources = "demo"
		}
	})
	r.setProject(func(p *needs.Project) { p.Home, p.SkillFolder, p.SkillBoxes = "/home/u", skillFolder, true })
	row := r.instance()
	row.SourcesOn = `["past","demo"]`
	row.Params = `{"window_days":30,"skills":["release-notes","gone-skill"]}`
	if err := r.st.UpdateInstance(row); err != nil {
		r.t.Fatal(err)
	}
	r.confirm()
	r.play["collect"] = r.collectWith(`{"count":3}`)
	asked = &[]skillAsk{}
	r.runner.code.skillRuns = func(_ context.Context, project string, skills []string) (skillruns.Input, string, error) {
		*asked = append(*asked, skillAsk{project, slices.Clone(skills)})
		return in, skillFolder, err
	}
	return asked
}

// seeSkillRuns notes every file a step finds under in/_skill_runs/.
func (r *runRig) seeSkillRuns() map[string]map[string]string {
	saw := map[string]map[string]string{}
	for id, p := range r.play {
		r.play[id] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			dir := filepath.Join(f.Dir(), "in", "_skill_runs")
			err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				b, err := os.ReadFile(path)
				r.mu.Lock()
				if saw[id] == nil {
					saw[id] = map[string]string{}
				}
				saw[id][strings.TrimPrefix(path, dir+"/")] = string(b)
				r.mu.Unlock()
				return err
			})
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return stepbox.Result{}, err
			}
			return p(f, s)
		}
	}
	return saw
}

// captureLog is the log lines written while the test runs.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	b := &bytes.Buffer{}
	old := log.Writer()
	log.SetOutput(b)
	t.Cleanup(func() { log.SetOutput(old) })
	return b
}

// nothingKept fails when a file under the data folder holds a word of the
// records: the input is not kept with the run, nor anywhere after its step.
func (r *runRig) nothingKept() {
	r.t.Helper()
	if err := filepath.WalkDir(r.data, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if strings.Contains(string(b), said) {
			r.t.Errorf("%s holds words of the records", strings.TrimPrefix(p, r.data))
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

const someIndex = `{"version":1,"picked":["release-notes","gone-skill"],` +
	`"runs":[{"skill":"release-notes","agent":"some-agent","session":"s1","id":"r1","text_sha":"%SHA%","tier":"host",` +
	`"start":"2026-12-16T10:00:00Z","end":"2026-12-16T10:01:00Z","ended":"session_end",` +
	`"messages":[{"at":"2026-12-16T10:00:00Z","how":"typed","before":"Done <ok>?","text":"quietly-marked-words in a message"}],` +
	`"interrupts":0,"refused":0,"left_out":0,"unread":0}],` +
	`"texts":["%SHA%"],` +
	`"notes":[{"name":"n.md","session":"s1","text":"quietly-marked-words note","tier":"box"}],` +
	`"skills":[{"n":1,"name":"release-notes","sha":"%SHA%","file_sha":"%FILE%","whose":"linked"},` +
	`{"n":2,"name":"gone-skill","sha":"","file_sha":"","whose":"missing"}],` +
	`"rules":[{"n":1,"name":"AGENTS.md"}],` +
	`"not_read":["1 conversation file could not be read"],"late":{"host":140}}`

func TestSkillRunsInputOnlyForItsStep(t *testing.T) {
	r := newRunRig(t)
	asked := r.readsSkillRuns(someRuns(), nil)
	if err := r.st.SetStateVersion(testInst, "0.9.0"); err != nil { // the migration runs too
		t.Fatal(err)
	}
	saw := r.seeSkillRuns()
	logged := captureLog(t)
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)

	want := map[string]string{
		"index.json":               strings.NewReplacer("%SHA%", someSHA, "%FILE%", someFileSHA).Replace(someIndex),
		"texts/" + someSHA + ".md": said + " loaded text\n",
		"skills/1.md":              said + " skill text\n",
		"rules/1.md":               said + " rules\n",
	}
	got := saw["collect"]
	for name, text := range want {
		if got[name] != text {
			t.Errorf("%s:\n%s\nwant:\n%s", name, got[name], text)
		}
	}
	if len(got) != len(want) {
		t.Errorf("collect found %d files, want %d: the skill that was not read has none", len(got), len(want))
	}
	// think is an agent step with collect as its input, report takes it too.
	for _, id := range []string{"migrate", "think", "check", "report"} {
		if len(r.sawIn[id]) != 1 || strings.Contains(r.sawIn[id][0], "_skill_runs") {
			t.Errorf("%s has in/ %q; want one run without _skill_runs", id, r.sawIn[id])
		}
	}
	if len(*asked) != 1 || (*asked)[0].project != "demo" || strings.Join((*asked)[0].skills, " ") != "release-notes gone-skill" {
		t.Errorf("the collector was asked %+v; want once, for this project and the picked skills", *asked)
	}
	r.nothingKept()
	for _, w := range []string{said, "release-notes", skillFolder} {
		if strings.Contains(logged.String(), w) {
			t.Errorf("the log holds %q:\n%s", w, logged)
		}
	}
}

// With nothing read the lists are still lists: the step's code does not meet a null.
func TestSkillRunsInputEmptyLists(t *testing.T) {
	r := newRunRig(t)
	r.readsSkillRuns(skillruns.Input{}, nil)
	in := r.instance()
	in.Params = `{"window_days":30}`
	if err := r.st.UpdateInstance(in); err != nil {
		t.Fatal(err)
	}
	saw := r.seeSkillRuns()
	wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
	const want = `{"version":1,"picked":[],"runs":[],"texts":[],"notes":[],"skills":[],"rules":[],"not_read":[],"late":{}}`
	if got := saw["collect"]["index.json"]; got != want {
		t.Errorf("index.json = %s\nwant %s", got, want)
	}
}

func TestSkillRunsNotRead(t *testing.T) {
	const sentence = "your past conversations could not be read"
	secret := errors.New("open /home/u/shop/release-notes: " + said)
	big := someRuns()
	big.Skills[0].Text = strings.Repeat("x", maxSkillRunsBytes)
	for name, c := range map[string]struct {
		input skillruns.Input
		err   error
		none  bool // there is nothing to collect with
		class string
	}{
		"the collector fails": {err: secret, class: "*errors.errorString"},
		"nothing to ask":      {none: true, class: "no collector"},
		"over the size":       {input: big, class: "too much to hand over"},
		"the project is gone": {err: apps.ErrNoProject, class: "the project is gone"},
		"no permission":       {err: &fs.PathError{Op: "open", Path: "/home/u/shop", Err: fs.ErrPermission}, class: "permission denied"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			r.readsSkillRuns(c.input, c.err)
			if c.none {
				r.runner.code.skillRuns = nil
			}
			logged := captureLog(t)
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassCrash)
			if row.Reason != "step collect: "+sentence {
				t.Errorf("reason %q", row.Reason)
			}
			wantStep(t, r.steps(row.ID)["collect"], store.StateFailed, ClassCrash, sentence)
			if got := r.steps(row.ID)["collect"][0].Reason; got != sentence {
				t.Errorf("step reason %q", got)
			}
			if len(r.calls) != 0 {
				t.Errorf("boxes ran: %v", r.calls)
			}
			if !strings.Contains(logged.String(), sentence+": "+c.class+"\n") {
				t.Errorf("the log lacks the class %q:\n%s", c.class, logged)
			}
			for _, w := range []string{said, "release-notes", skillFolder} {
				if strings.Contains(logged.String(), w) {
					t.Errorf("the log holds %q:\n%s", w, logged)
				}
			}
			r.nothingKept()
		})
	}
}

// The stored list is data: it goes through the rule again before it is used.
func TestSkillRunsStoredNamesAreChecked(t *testing.T) {
	for name, stored := range map[string]string{
		"a path":     `["../../etc"]`,
		"not a list": `"release-notes"`,
		"twice":      `["a","a"]`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			asked := r.readsSkillRuns(someRuns(), nil)
			in := r.instance()
			in.Params = `{"window_days":30,"skills":` + stored + `}`
			if err := r.st.UpdateInstance(in); err != nil {
				t.Fatal(err)
			}
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassCrash)
			if len(*asked) != 0 || len(r.calls) != 0 {
				t.Errorf("asked %+v, boxes %v", *asked, r.calls)
			}
			if row.Reason != "step collect: the app's settings could not be read" {
				t.Errorf("reason %q", row.Reason)
			}
		})
	}
}

// The folder the person confirmed is the one read: a changed one pauses the app
// before the step, and the records of the new one are not asked for.
func TestSkillRunsChangedFolderPauses(t *testing.T) {
	r := newRunRig(t)
	asked := r.readsSkillRuns(someRuns(), nil)
	r.setProject(func(p *needs.Project) { p.SkillFolder = "/home/u/other" })
	row := r.runNow()
	if row.State != store.StateFailed || len(*asked) != 0 || len(r.calls) != 0 {
		t.Fatalf("run %s (%s), asked %+v, boxes %v", row.State, row.Reason, *asked, r.calls)
	}
	if in := r.instance(); in.Paused != apps.PausedNeedReconfirm {
		t.Fatalf("paused %q", in.Paused)
	}
}

// A project with no folder has nothing to read: the step is refused in the words
// of the unmet need, also for an app confirmed that way.
func TestSkillRunsNoFolderRefusesTheStep(t *testing.T) {
	r := newRunRig(t)
	asked := r.readsSkillRuns(someRuns(), nil)
	r.setProject(func(p *needs.Project) { p.SkillFolder, p.SkillBoxes = "", false })
	r.confirm()
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassNeedUnmet)
	if row.Reason != "step collect: "+needs.NoFolderText || len(*asked) != 0 || len(r.calls) != 0 {
		t.Errorf("reason %q, asked %+v, boxes %v", row.Reason, *asked, r.calls)
	}
}

// The config can change between the check before the step and the read. The
// collector says which folder it read, and another than the confirmed one
// reaches no app.
func TestSkillRunsReadFromAnotherFolder(t *testing.T) {
	r := newRunRig(t)
	r.readsSkillRuns(someRuns(), nil)
	r.runner.code.skillRuns = func(context.Context, string, []string) (skillruns.Input, string, error) {
		return someRuns(), "/home/u/other", nil
	}
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassNeedUnmet)
	if row.Reason != "step collect: "+apps.ReasonProjectChanged || len(r.calls) != 0 {
		t.Errorf("reason %q, boxes %v", row.Reason, r.calls)
	}
	r.nothingKept()
}

// CuliBox stopping while the records are collected: the step says so, whatever
// the collector returned, and nothing is written.
func TestSkillRunsStoppedWhileCollecting(t *testing.T) {
	for name, err := range map[string]error{"with records": nil, "with an error": context.Canceled} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			r.readsSkillRuns(someRuns(), nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.runner.code.skillRuns = func(context.Context, string, []string) (skillruns.Input, string, error) {
				cancel()
				return someRuns(), skillFolder, err
			}
			logged := captureLog(t)
			row, rerr := r.runner.Run(ctx, Request{InstanceID: testInst, Trigger: "now"})
			if rerr != nil {
				t.Fatal(rerr)
			}
			wantRun(t, row, store.StateFailed, ClassCrash)
			wantStep(t, r.steps(row.ID)["collect"], store.StateFailed, ClassCrash, "CuliBox stopped")
			if len(r.calls) != 0 || strings.Contains(logged.String(), reasonRunsUnread) {
				t.Errorf("boxes %v, log:\n%s", r.calls, logged)
			}
			if left, err := os.ReadDir(filepath.Join(r.data, "boxstate", ".appsteps", row.ID)); err == nil && len(left) != 0 {
				t.Errorf("a step folder was made: %v", left)
			}
			r.nothingKept()
		})
	}
}

// Config wires the collector to the runner.
func TestNewTakesTheCollector(t *testing.T) {
	r := New(Config{SkillRuns: func(context.Context, string, []string) (skillruns.Input, string, error) {
		return skillruns.Input{}, "", nil
	}})
	if r.code.skillRuns == nil {
		t.Fatal("the code executor has no collector")
	}
}

// From the files to the step: the mark of a text a box can write is in the
// index.json the step gets, and is left out of the others; and a link a box can
// write that leads out brings no word of the file it names into the input.
func TestSkillRunsInputMarksWhatABoxCanWrite(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, data := filepath.Join(root, "home"), filepath.Join(root, "data")
	repo := filepath.Join(home, "repo") // a box's work came home into it
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, path string) {
		t.Helper()
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(data, "keep"), "")
	write(filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	write(filepath.Join(repo, ".git", "refs", "heads", "box", "fix"), strings.Repeat("a", 40)+"\n")
	write(filepath.Join(home, ".claude", "skills", "release-notes", "SKILL.md"), "Write the notes.\n")
	write(filepath.Join(repo, "skills", "gone-skill", "SKILL.md"), "Do the other thing.\n")
	link(filepath.Join(repo, "skills", "gone-skill"), filepath.Join(home, ".claude", "skills", "gone-skill"))
	write(filepath.Join(repo, "AGENTS.md"), "Ask first.\n")
	write(filepath.Join(repo, "docs", "rules.md"), "Be short.\n")
	link("docs/rules.md", filepath.Join(repo, "CLAUDE.md"))
	// Nobody links to this file but what a box wrote, through two links.
	const private = "made-up-private-words"
	write(filepath.Join(home, "private", "SKILL.md"), private+"\n")
	write(filepath.Join(repo, ".claude", "skills", "keep"), "")
	write(filepath.Join(repo, ".agents", "keep"), "")
	link(filepath.Join(home, "private", "SKILL.md"), filepath.Join(repo, "hop"))
	link("../hop", filepath.Join(repo, ".agents", "SKILL.md"))
	link("../../.agents", filepath.Join(repo, ".claude", "skills", "leak"))

	r := newRunRig(t)
	r.readsSkillRuns(skillruns.Input{}, nil)
	in := r.instance()
	in.Params = `{"window_days":30,"skills":["release-notes","gone-skill","leak"]}`
	if err := r.st.UpdateInstance(in); err != nil {
		t.Fatal(err)
	}
	r.setProject(func(p *needs.Project) { p.SkillFolder = repo })
	r.confirm()
	r.runner.code.skillRuns = func(ctx context.Context, project string, skills []string) (skillruns.Input, string, error) {
		in, err := skillruns.Collector{Home: home, DataDir: data}.Collect(ctx, skillruns.Project{Name: project, Folder: repo}, skills)
		return in, repo, err
	}
	saw := r.seeSkillRuns()
	wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)

	var index struct {
		Skills []map[string]any `json:"skills"`
		Rules  []map[string]any `json:"rules"`
	}
	if err := json.Unmarshal([]byte(saw["collect"]["index.json"]), &index); err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for _, e := range append(index.Skills, index.Rules...) {
		mark, there := e["box_may_write"]
		if !there {
			mark = "left out"
		}
		got[e["name"].(string)] = mark
	}
	want := map[string]any{"release-notes": "left out", "gone-skill": true, "leak": "left out", "AGENTS.md": true, "CLAUDE.md": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("box_may_write %v, want %v\n%s", got, want, saw["collect"]["index.json"])
	}
	for name, content := range saw["collect"] {
		if strings.Contains(content, private) {
			t.Errorf("%s holds the private file's words:\n%s", name, content)
		}
	}
	if len(saw["collect"]) != 5 || !strings.Contains(saw["collect"]["index.json"], "Skill leak: its SKILL.md is a link to a place that is not read") {
		t.Errorf("%d files; %s", len(saw["collect"]), saw["collect"]["index.json"])
	}
}

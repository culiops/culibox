package web

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/apps/findings"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/skillruns"
)

const (
	useSkill = "release-notes"
	useText  = "---\nname: release-notes\n---\n# Notes\n\n- Read the log.\n- Write it short.\n- Send it.\n"
)

// useRig is the web rig with a picked skill in a real project folder, found and written by the real collector.
type useRig struct {
	*appsRig
	in           store.Instance
	run          store.Run
	home, folder string
	// afterFind runs when a file was found; replace, when set, is Replace's answer and nothing is written.
	afterFind func()
	replace   error
	// stop, when set, ends the next Replace as a killed server would: "before the write" or "after the write".
	stop string
}

// killed is the panic that stands for a server that was killed between two steps.
type killed struct{}

// stopped runs a press that a kill is armed for, and reports that the kill came.
func (u *useRig) stopped(at string, press func() error) {
	u.t.Helper()
	u.stop = at
	defer func() {
		u.stop = ""
		if r := recover(); r != (killed{}) {
			u.t.Fatalf("the press was not stopped %s: %v", at, r)
		}
	}()
	err := press()
	u.t.Fatalf("the press was not stopped %s: it answered %v", at, err)
}

func newUseRig(t *testing.T) *useRig {
	t.Helper()
	g := pastRunsRig(t)
	u := &useRig{appsRig: g, home: t.TempDir(), folder: t.TempDir()}
	g.pastFolder("proj", u.folder, false)
	v := g.preview("proj")
	body := `{"power_digest":"` + v.PowerDigest + `","needs_hash":"` + v.NeedsHash + `","params":{"skills":["release-notes","other"]}}`
	if w := g.call("POST", "/api/projects/proj/apps/fixture/enable", body); w.Code != 200 {
		t.Fatalf("enable: %d %s", w.Code, w.Body)
	}
	in, err := g.st.FindInstance("proj", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	u.in, u.run = in, g.trialRun(in, store.StateSucceeded, "ok", nil)
	u.put(u.projectFile(), useText)
	c := skillruns.Collector{Home: u.home, DataDir: g.data}
	g.e.FindSkill = func(ctx context.Context, project, skill, whose string, accept []string) (SkillFile, error) {
		p, err := g.e.Project(project)
		if err != nil {
			return nil, err
		}
		f, err := c.FindSkill(ctx, skillruns.Project{Name: project, Folder: p.SkillFolder}, skill, whose, accept)
		if err != nil {
			return nil, useErr(err)
		}
		if u.afterFind != nil {
			u.afterFind()
		}
		return useFile{f, u}, nil
	}
	return u
}

// useErr is the errors as the adapter of cmd/culibox maps them.
func useErr(err error) error {
	switch {
	case errors.Is(err, skillruns.ErrSkillChanged):
		return ErrSkillChanged
	case errors.Is(err, skillruns.ErrSkillTwice):
		return ErrSkillTwice
	case errors.Is(err, skillruns.ErrSkillNotWritable):
		return ErrSkillCopyOnly
	}
	return err
}

type useFile struct {
	f *skillruns.SkillFile
	u *useRig
}

func (f useFile) Text() string  { return f.f.Text }
func (f useFile) SHA() string   { return f.f.SHA }
func (f useFile) Place() string { return f.f.Place }
func (f useFile) Close() error  { return f.f.Close() }
func (f useFile) Replace(text string) (string, error) {
	if f.u.replace != nil {
		return "", f.u.replace
	}
	if f.u.stop == "before the write" {
		panic(killed{})
	}
	sha, err := f.f.Replace(text)
	if f.u.stop == "after the write" {
		panic(killed{})
	}
	return sha, useErr(err)
}

func (u *useRig) projectFile() string {
	return filepath.Join(u.folder, ".claude", "skills", useSkill, "SKILL.md")
}

func (u *useRig) homeFile() string {
	return filepath.Join(u.home, ".claude", "skills", useSkill, "SKILL.md")
}

func (u *useRig) put(path, text string) {
	u.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		u.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		u.t.Fatal(err)
	}
}

func (u *useRig) read() string {
	u.t.Helper()
	b, err := os.ReadFile(u.projectFile())
	if err != nil {
		u.t.Fatal(err)
	}
	return string(b)
}

func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// finding is a suggestion of the report: old words to new ones, made from the file base.
func finding(id, base, old, words string) ReportFinding {
	return ReportFinding{ID: id, Group: "skill", Title: "A suggestion",
		Options: []ReportOption{{ID: "used", Label: "Used it"}, {ID: "later", Label: "Later"}},
		Edit: &findings.Edit{Target: useSkill, Changes: []findings.Change{{Old: old, New: words}},
			Apply: &findings.Apply{Skill: useSkill, Whose: "project", Base: digestOf(base)}}}
}

// shorter and longer are two suggestions made from useText, of different lines.
func shorter() ReportFinding {
	return finding("f1", useText, "- Write it short.", "- Write five lines at most.")
}
func longer() ReportFinding {
	return finding("f2", useText, "- Read the log.", "- Read the whole log.")
}

func (u *useRig) use(f ReportFinding) error {
	return u.e.useEdit(context.Background(), u.in, u.run, f)
}

func (u *useRig) mustUse(f ReportFinding) {
	u.t.Helper()
	if err := u.use(f); err != nil {
		u.t.Fatalf("useEdit %s: %v", f.ID, err)
	}
}

func (u *useRig) undo(id string) error {
	return u.e.undoEdit(context.Background(), u.in, id)
}

// changes are the stored changes, newest first.
func (u *useRig) changes() []store.SkillChange {
	u.t.Helper()
	list, err := u.st.SkillChanges(u.in.ID)
	if err != nil {
		u.t.Fatal(err)
	}
	return list
}

// answer is the stored answer of a finding, "" for none.
func (u *useRig) answer(id string) store.Feedback {
	u.t.Helper()
	list, err := u.st.FeedbackFor(u.in.ID, 100)
	if err != nil {
		u.t.Fatal(err)
	}
	for _, f := range list {
		if f.FindingID == id {
			return f
		}
	}
	return store.Feedback{}
}

// skillRows are the audit rows of writes to skills.
func (u *useRig) skillRows() (out []broker.CredEvent) {
	u.rec.mu.Lock()
	defer u.rec.mu.Unlock()
	for _, e := range u.rec.events {
		if strings.HasPrefix(e.Action, "app_skill") {
			out = append(out, e)
		}
	}
	return out
}

func (u *useRig) skillActions() (out []string) {
	for _, e := range u.skillRows() {
		out = append(out, e.Action)
	}
	return out
}

// failStore makes the store refuse one kind of write, as a full disk would, until the returned call.
func (u *useRig) failStore(on string) (heal func()) {
	u.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(u.data, "apps", "apps.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		u.t.Fatal(err)
	}
	u.t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TRIGGER fail_test BEFORE ` + on + ` BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
		u.t.Fatal(err)
	}
	return func() {
		if _, err := db.Exec(`DROP TRIGGER fail_test`); err != nil {
			u.t.Fatal(err)
		}
	}
}

// untold reports an error that is none of the kinds the page words for itself.
func untold(err error) bool {
	for _, kind := range []error{ErrSkillChanged, ErrSkillTwice, ErrSkillCopyOnly, ErrSkillNewerChange, ErrSkillNotNoted} {
		if errors.Is(err, kind) {
			return false
		}
	}
	return err != nil
}

func (u *useRig) readOnlyFolder() (heal func()) {
	u.t.Helper()
	if os.Getuid() == 0 {
		u.t.Skip("root writes in a folder of mode 0500")
	}
	dir := filepath.Dir(u.projectFile())
	if err := os.Chmod(dir, 0o500); err != nil {
		u.t.Fatal(err)
	}
	u.t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return func() { _ = os.Chmod(dir, 0o700) }
}

var (
	wantShort = strings.Replace(useText, "- Write it short.", "- Write five lines at most.", 1)
	wantBoth  = strings.Replace(wantShort, "- Read the log.", "- Read the whole log.", 1)
)

func TestUseEditWrites(t *testing.T) {
	u := newUseRig(t)
	u.mustUse(shorter())
	if got := u.read(); got != wantShort {
		t.Fatalf("file %q", got)
	}
	rows := u.changes()
	if len(rows) != 1 {
		t.Fatalf("changes %+v", rows)
	}
	c, err := u.st.SkillChange(u.in.ID, rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Before != useText || c.BeforeSHA != digestOf(useText) || c.AfterSHA != digestOf(wantShort) || c.RunID != u.run.ID ||
		c.FindingID != "f1" || c.Group != "skill" || c.Skill != useSkill || c.Whose != "project" || c.Actor != "web" ||
		c.Place == "" || strings.HasPrefix(c.Place, "/") || c.At.Unix() != u.now.Unix() || !appRunRe.MatchString(c.ID) {
		t.Fatalf("change %+v", c)
	}
	if a := u.answer("f1"); a.Answer != "used" || a.RunID != u.run.ID || a.Group != "skill" || a.Actor != "web" || a.At.Unix() != u.now.Unix() {
		t.Fatalf("answer %+v", a)
	}
	want := broker.CredEvent{Action: "app_skill_write", Kind: "app", Name: "proj/fixture", Actor: "web",
		Detail: "finding f1: skill release-notes, " + digestOf(useText)[:7] + " to " + digestOf(wantShort)[:7]}
	if got := u.skillRows(); len(got) != 1 || got[0] != want {
		t.Fatalf("audit rows %+v, want %+v", got, want)
	}
	if r, err := u.st.GetRun(u.run.ID); err != nil || !r.Kept {
		t.Fatalf("run kept %v, %v", r.Kept, err)
	}
}

func TestUseEditTwice(t *testing.T) {
	u := newUseRig(t)
	// Long enough for a second press to find the old file too, were nothing to hold it back.
	u.afterFind = func() { time.Sleep(100 * time.Millisecond) }
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() { errs[i] = u.use(shorter()) })
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("errors %v", errs)
	}
	first := u.answer("f1")
	// A press from a tab that was left open: done already, and the answer keeps its time.
	u.now = u.now.Add(48 * time.Hour)
	u.mustUse(shorter())
	if got := u.read(); got != wantShort {
		t.Fatalf("file %q", got)
	}
	if rows, audit := u.changes(), u.skillActions(); len(rows) != 1 || !slices.Equal(audit, []string{"app_skill_write"}) {
		t.Fatalf("changes %d, audit %v", len(rows), audit)
	}
	if a := u.answer("f1"); a.Answer != "used" || !a.At.Equal(first.At) {
		t.Fatalf("answer %+v, first %+v", a, first)
	}
}

func TestUseEditAfterAnother(t *testing.T) {
	u := newUseRig(t)
	u.mustUse(shorter())
	u.mustUse(longer())
	if got := u.read(); got != wantBoth {
		t.Fatalf("file %q", got)
	}
	rows := u.changes()
	if len(rows) != 2 || rows[0].BeforeSHA != digestOf(wantShort) || rows[0].AfterSHA != digestOf(wantBoth) {
		t.Fatalf("changes %+v", rows)
	}
	// The first is in the skill still, under the second.
	u.mustUse(shorter())
	if got, n := u.read(), len(u.skillRows()); got != wantBoth || n != 2 {
		t.Fatalf("a press of the first: %q, %d audit rows", got, n)
	}
	// Words that an earlier write took away: the skill changed, it is not a skill that is never written.
	over := finding("f3", useText, "- Write it short.", "- Write one line.")
	if err := u.use(over); !errors.Is(err, ErrSkillChanged) {
		t.Fatalf("over an earlier write: %v", err)
	}
	u.put(u.projectFile(), wantBoth+"- By hand.\n")
	f := finding("f4", useText, "- Send it.", "- Send it on Friday.")
	if err := u.use(f); !errors.Is(err, ErrSkillChanged) {
		t.Fatalf("after a change by hand: %v", err)
	}
	if got := u.read(); got != wantBoth+"- By hand.\n" || len(u.changes()) != 2 {
		t.Fatalf("file %q, %d changes", got, len(u.changes()))
	}
}

func TestUseEditRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(u *useRig, f *ReportFinding)
		want    error // nil: any error that is none of the page's kinds
	}{
		"a skill that is not picked": {func(u *useRig, f *ReportFinding) {
			u.put(filepath.Join(u.folder, ".claude", "skills", "deploy", "SKILL.md"), useText)
			f.Edit.Apply.Skill, f.Edit.Target = "deploy", "deploy"
		}, ErrSkillCopyOnly},
		"no edit":  {func(_ *useRig, f *ReportFinding) { f.Edit = nil }, ErrSkillCopyOnly},
		"no apply": {func(_ *useRig, f *ReportFinding) { f.Edit.Apply = nil }, ErrSkillCopyOnly},
		"the file changed": {func(u *useRig, _ *ReportFinding) {
			u.put(u.projectFile(), useText+"- More.\n")
		}, ErrSkillChanged},
		"words that are not in the file": {func(_ *useRig, f *ReportFinding) {
			f.Edit.Changes[0].Old = "- Nothing of this."
		}, ErrSkillCopyOnly},
		"the same file in two places": {func(u *useRig, _ *ReportFinding) { u.put(u.homeFile(), useText) }, ErrSkillTwice},
		"a linked skill": {func(u *useRig, _ *ReportFinding) {
			dir := filepath.Dir(u.projectFile())
			other := filepath.Join(u.t.TempDir(), "s")
			if err := os.Rename(dir, other); err != nil {
				u.t.Fatal(err)
			}
			if err := os.Symlink(other, dir); err != nil {
				u.t.Fatal(err)
			}
		}, ErrSkillCopyOnly},
		"the project's folder is another one": {func(u *useRig, _ *ReportFinding) {
			other := u.t.TempDir()
			u.put(filepath.Join(other, ".claude", "skills", useSkill, "SKILL.md"), useText)
			u.pastFolder("proj", other, false)
		}, ErrSkillCopyOnly},
		// "changed" would not be true there: nothing of that folder was read.
		"another folder, with no such skill": {func(u *useRig, _ *ReportFinding) {
			u.pastFolder("proj", u.t.TempDir(), false)
		}, ErrSkillCopyOnly},
		"the folder changes while the file is looked for": {func(u *useRig, _ *ReportFinding) {
			u.afterFind = func() { u.pastFolder("proj", u.t.TempDir(), false) }
		}, ErrSkillCopyOnly},
		"nothing to find files with": {func(u *useRig, _ *ReportFinding) { u.e.FindSkill = nil }, ErrSkillCopyOnly},
		"the audit row fails":        {func(u *useRig, _ *ReportFinding) { u.rec.err = errors.New("disk full") }, nil},
		"nowhere to record it":       {func(u *useRig, _ *ReportFinding) { u.e.Audit = nil }, nil},
		"a run that still goes":      {func(u *useRig, _ *ReportFinding) { u.run.State = store.StateRunning }, nil},
		"another app's run":          {func(u *useRig, _ *ReportFinding) { u.run.InstanceID = "0123456789abcdef" }, nil},
		"the app was deleted": {func(u *useRig, _ *ReportFinding) {
			if err := u.st.DeleteInstance(u.in.ID, ""); err != nil {
				u.t.Fatal(err)
			}
		}, store.ErrNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUseRig(t)
			f := shorter()
			c.prepare(u, &f)
			before := u.read()
			err := u.use(f)
			if c.want == nil && !untold(err) || c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("error %v, want %v", err, c.want)
			}
			if strings.Contains(err.Error(), "Read the log") || strings.Contains(err.Error(), u.folder) {
				t.Errorf("the error says %q", err)
			}
			if got := u.read(); got != before {
				t.Errorf("the file was written: %q", got)
			}
			if rows, a, audit := u.changes(), u.answer("f1"), u.skillRows(); len(rows) != 0 || a.Answer != "" || len(audit) != 0 {
				t.Errorf("changes %v, answer %+v, audit %v", rows, a, audit)
			}
		})
	}
}

// The person's own skill is where it is, whatever the project's folder is today.
func TestUseEditPersonsSkillAfterTheFolderChanged(t *testing.T) {
	u := newUseRig(t)
	u.put(u.homeFile(), useText+"- Mine.\n")
	u.pastFolder("proj", u.t.TempDir(), false)
	f := finding("f1", useText+"- Mine.\n", "- Write it short.", "- Write five lines at most.")
	f.Edit.Apply.Whose = "person"
	u.mustUse(f)
	if b, _ := os.ReadFile(u.homeFile()); string(b) != wantShort+"- Mine.\n" {
		t.Fatalf("file %q", b)
	}
	if c := u.changes(); len(c) != 1 || c[0].Whose != "person" || c[0].Place != "~/.claude/skills/release-notes" {
		t.Fatalf("changes %+v", c)
	}
	if err := u.undo(u.changes()[0].ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(u.homeFile()); string(b) != useText+"- Mine.\n" {
		t.Fatalf("undone %q", b)
	}
}

func TestUseEditFailedWrite(t *testing.T) {
	failedRows := []string{"app_skill_write", "app_skill_failed"}
	check := func(t *testing.T, u *useRig, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("no error")
		}
		if got := u.read(); got != useText {
			t.Errorf("file %q", got)
		}
		if rows, a := u.changes(), u.answer("f1"); len(rows) != 0 || a.Answer != "" {
			t.Errorf("changes %v, answer %+v", rows, a)
		}
		rows := u.skillRows()
		if got := u.skillActions(); !slices.Equal(got, failedRows) {
			t.Fatalf("audit %v", got)
		}
		if rows[1].Detail != rows[0].Detail+": not written" {
			t.Errorf("details %q, %q", rows[0].Detail, rows[1].Detail)
		}
	}
	t.Run("a folder that is read-only", func(t *testing.T) {
		u := newUseRig(t)
		heal := u.readOnlyFolder()
		err := u.use(shorter())
		if !untold(err) {
			t.Fatalf("error %v", err)
		}
		check(t, u, err)
		heal()
		u.mustUse(shorter())
		if got := u.read(); got != wantShort || len(u.changes()) != 1 {
			t.Fatalf("the next press: %q", got)
		}
	})
	t.Run("saved in between", func(t *testing.T) {
		u := newUseRig(t)
		u.replace = ErrSkillChanged
		err := u.use(shorter())
		if !errors.Is(err, ErrSkillChanged) {
			t.Fatalf("error %v", err)
		}
		check(t, u, err)
	})
	// The row cannot be taken back either: it stands for no write, and the next press puts it right.
	t.Run("the row stays", func(t *testing.T) {
		u := newUseRig(t)
		u.replace = errors.New("disk full")
		heal := u.failStore("DELETE ON skill_changes")
		if err := u.use(shorter()); !untold(err) {
			t.Fatalf("error %v", err)
		}
		if got := u.read(); got != useText || len(u.changes()) != 1 || u.answer("f1").Answer != "" {
			t.Fatalf("file %q, changes %v", got, u.changes())
		}
		left := u.changes()[0].ID
		heal()
		u.replace = nil
		u.mustUse(shorter())
		if rows := u.changes(); u.read() != wantShort || len(rows) != 1 || rows[0].ID == left {
			t.Fatalf("after the next press: %q, %+v", u.read(), rows)
		}
	})
	t.Run("the change cannot be stored", func(t *testing.T) {
		u := newUseRig(t)
		heal := u.failStore("INSERT ON skill_changes")
		err := u.use(shorter())
		if !untold(err) {
			t.Fatalf("error %v", err)
		}
		check(t, u, err)
		heal()
		u.mustUse(shorter())
		if got := u.read(); got != wantShort {
			t.Fatalf("the next press: %q", got)
		}
	})
}

// cutOff stores the row of a write of shorter that was never made, as a stop between the two leaves it.
func (u *useRig) cutOff(id string) {
	u.t.Helper()
	err := u.st.AddSkillChange(store.SkillChange{ID: id, InstanceID: u.in.ID, RunID: u.run.ID, FindingID: "f1", Group: "skill",
		Skill: useSkill, Whose: "project", Place: "x", BeforeSHA: digestOf(useText), AfterSHA: digestOf(wantShort),
		Actor: "web", Before: useText, At: u.now})
	if err != nil {
		u.t.Fatal(err)
	}
}

func TestUseEditCutOff(t *testing.T) {
	t.Run("written, not answered", func(t *testing.T) {
		u := newUseRig(t)
		heal := u.failStore("INSERT ON feedback")
		if err := u.use(shorter()); !errors.Is(err, ErrSkillNotNoted) {
			t.Fatalf("error %v", err)
		}
		if u.read() != wantShort || len(u.changes()) != 1 || u.answer("f1").Answer != "" {
			t.Fatalf("file %q, changes %v", u.read(), u.changes())
		}
		// Still failing: the press does not say it is done.
		if err := u.use(shorter()); !errors.Is(err, ErrSkillNotNoted) {
			t.Fatalf("error %v", err)
		}
		heal()
		id := u.changes()[0].ID
		u.mustUse(shorter())
		if a := u.answer("f1"); a.Answer != "used" || a.RunID != u.run.ID {
			t.Fatalf("answer %+v", a)
		}
		if rows := u.changes(); u.read() != wantShort || len(rows) != 1 || rows[0].ID != id || len(u.skillRows()) != 1 {
			t.Fatalf("the press wrote again: %+v, %v", rows, u.skillActions())
		}
	})
	t.Run("answered, the run not kept", func(t *testing.T) {
		u := newUseRig(t)
		heal := u.failStore("UPDATE ON runs")
		if err := u.use(shorter()); !errors.Is(err, ErrSkillNotNoted) {
			t.Fatalf("error %v", err)
		}
		heal()
		u.mustUse(shorter())
		if r, err := u.st.GetRun(u.run.ID); err != nil || !r.Kept || len(u.skillRows()) != 1 {
			t.Fatalf("run kept %v %v, audit %v", r.Kept, err, u.skillActions())
		}
	})
	t.Run("a row and the old file", func(t *testing.T) {
		u := newUseRig(t)
		u.cutOff("aaaaaaaaaaaaaaaa")
		u.mustUse(shorter())
		rows := u.changes()
		if u.read() != wantShort || len(rows) != 1 || rows[0].ID == "aaaaaaaaaaaaaaaa" || u.answer("f1").Answer != "used" {
			t.Fatalf("file %q, changes %+v", u.read(), rows)
		}
		if got := u.skillActions(); !slices.Equal(got, []string{"app_skill_write"}) {
			t.Fatalf("audit %v", got)
		}
	})
	// Another change's row stays: the old file can be back for a while, and then its copy is the only one.
	t.Run("a row of another finding and the old file", func(t *testing.T) {
		u := newUseRig(t)
		u.cutOff("aaaaaaaaaaaaaaaa")
		u.mustUse(longer())
		if rows := u.changes(); len(rows) != 2 || rows[0].FindingID != "f2" || rows[1].ID != "aaaaaaaaaaaaaaaa" {
			t.Fatalf("changes %+v", rows)
		}
	})
	// The row of the stopped press could not be removed after the write: the next press does it.
	t.Run("two rows of one write", func(t *testing.T) {
		u := newUseRig(t)
		u.cutOff("aaaaaaaaaaaaaaaa")
		heal := u.failStore("DELETE ON skill_changes")
		u.mustUse(shorter())
		if rows := u.changes(); u.read() != wantShort || len(rows) != 2 {
			t.Fatalf("file %q, changes %+v", u.read(), rows)
		}
		heal()
		u.mustUse(shorter())
		if rows := u.changes(); len(rows) != 1 || rows[0].ID == "aaaaaaaaaaaaaaaa" || len(u.skillRows()) != 1 {
			t.Fatalf("changes %+v, audit %v", rows, u.skillActions())
		}
	})
}

// A git switch or an editor's undo puts the old file there for a while. What is used then, and whether that write
// works, takes nothing from the change that was made before.
func TestUseEditKeepsTheRowOfAnotherChange(t *testing.T) {
	for name, fails := range map[string]bool{"the other write fails": true, "the other write is made": false} {
		t.Run(name, func(t *testing.T) {
			u := newUseRig(t)
			u.mustUse(shorter())
			id := u.changes()[0].ID
			u.put(u.projectFile(), useText)
			if fails {
				u.replace = errors.New("disk full")
				if err := u.use(longer()); !untold(err) {
					t.Fatalf("error %v", err)
				}
				u.replace = nil
			} else {
				u.mustUse(longer())
			}
			u.put(u.projectFile(), wantShort) // and the first one's file is back
			u.mustUse(shorter())
			if u.read() != wantShort || u.answer("f1").Answer != "used" {
				t.Fatalf("file %q, answer %+v", u.read(), u.answer("f1"))
			}
			if err := u.undo(id); err != nil {
				t.Fatalf("Undo of the first: %v", err)
			}
			if u.read() != useText || u.answer("f1").Answer != "later" {
				t.Fatalf("file %q, answer %+v", u.read(), u.answer("f1"))
			}
		})
	}
	// The row of the very same words goes only once their write is made.
	t.Run("the same words fail", func(t *testing.T) {
		u := newUseRig(t)
		u.mustUse(shorter())
		id := u.changes()[0].ID
		u.put(u.projectFile(), useText)
		u.replace = errors.New("disk full")
		if err := u.use(shorter()); !untold(err) {
			t.Fatalf("error %v", err)
		}
		u.replace = nil
		if rows := u.changes(); len(rows) != 1 || rows[0].ID != id {
			t.Fatalf("changes %+v", rows)
		}
		u.put(u.projectFile(), wantShort)
		u.mustUndo(id, useText)
	})
}

// Words that were never in the report's own file are "copy only", also after another suggestion was used.
func TestUseEditNeverFits(t *testing.T) {
	u := newUseRig(t)
	never := finding("f3", useText, "- Nothing of this.", "- Something.")
	if err := u.use(never); !errors.Is(err, ErrSkillCopyOnly) {
		t.Fatalf("on the report's file: %v", err)
	}
	u.mustUse(longer())
	if err := u.use(never); !errors.Is(err, ErrSkillCopyOnly) {
		t.Fatalf("after another one was used: %v", err)
	}
}

// The words of a change that the person, or a later suggestion, took back are written again: they are not there.
func TestUseEditTakenBack(t *testing.T) {
	t.Run("by hand", func(t *testing.T) {
		u := newUseRig(t)
		u.mustUse(shorter())
		u.put(u.projectFile(), useText)
		u.mustUse(shorter())
		if rows := u.changes(); u.read() != wantShort || len(rows) != 1 || len(u.skillRows()) != 2 {
			t.Fatalf("file %q, changes %+v", u.read(), rows)
		}
	})
	t.Run("by a later suggestion", func(t *testing.T) {
		u := newUseRig(t)
		u.mustUse(shorter())
		u.mustUse(finding("f2", wantShort, "- Write five lines at most.", "- Write it short."))
		u.mustUse(shorter())
		if got := u.read(); got != wantShort || len(u.changes()) != 3 {
			t.Fatalf("file %q, %d changes", got, len(u.changes()))
		}
	})
}

// An app can use a finding's id again with other words: those are not "used already".
func TestUseEditSameIDOtherWords(t *testing.T) {
	u := newUseRig(t)
	u.mustUse(shorter())
	if err := u.use(finding("f1", useText, "- Write it short.", "- Write one line.")); !errors.Is(err, ErrSkillChanged) {
		t.Fatalf("other words over the same ones: %v", err)
	}
	u.mustUse(finding("f1", useText, "- Send it.", "- Send it on Friday."))
	if got := u.read(); got != strings.Replace(wantShort, "- Send it.", "- Send it on Friday.", 1) || len(u.changes()) != 2 {
		t.Fatalf("file %q", got)
	}
}

func TestUseEditKeepsFiftyCopies(t *testing.T) {
	u := newUseRig(t)
	// Of another skill than the one pressed below, so that the press leaves them.
	for range store.MaxKeptChanges {
		u.cutOff(newAppsID(t))
	}
	u.put(filepath.Join(u.folder, ".claude", "skills", "other", "SKILL.md"), useText)
	f := shorter()
	f.Edit.Apply.Skill, f.Edit.Target = "other", "other"
	u.replace = errors.New("disk full")
	if err := u.use(f); err == nil || len(u.changes()) != store.MaxKeptChanges {
		t.Fatalf("a failed write took an old copy: %v, %d", err, len(u.changes()))
	}
	u.replace = nil
	u.mustUse(f)
	if rows := u.changes(); len(rows) != store.MaxKeptChanges || rows[0].Skill != "other" {
		t.Fatalf("%d changes", len(rows))
	}
}

// A press that waits for another one gives up with its request.
func TestUseEditWaitsNoLongerThanTheRequest(t *testing.T) {
	u := newUseRig(t)
	found, goOn := make(chan struct{}), make(chan struct{})
	u.afterFind = func() { close(found); u.afterFind = nil; <-goOn }
	done := make(chan error)
	go func() { done <- u.use(shorter()) }()
	<-found
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	waited := make(chan error, 2)
	go func() { waited <- u.e.useEdit(ctx, u.in, u.run, longer()) }()
	go func() { waited <- u.e.undoEdit(ctx, u.in, "aaaaaaaaaaaaaaaa") }()
	for range 2 {
		select {
		case err := <-waited:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("error %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the press still waits")
		}
	}
	close(goOn)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// The lock is free again.
	u.mustUse(longer())
}

// Picked is: named in a setting that a source the person turned on reads past runs by.
func TestPickedSkill(t *testing.T) {
	u := newUseRig(t)
	in := u.in
	if ok, err := pickedSkill(in, useSkill); !ok || err != nil {
		t.Fatalf("picked: %v, %v", ok, err)
	}
	if ok, err := pickedSkill(in, "deploy"); ok || err != nil {
		t.Fatalf("not picked: %v, %v", ok, err)
	}
	in.SourcesOn = `[]`
	if ok, err := pickedSkill(in, useSkill); ok || err != nil {
		t.Fatalf("the source is off: %v, %v", ok, err)
	}
	in = u.in
	in.Params = `{"skills":["release-notes","release-notes"]}`
	if ok, err := pickedSkill(in, useSkill); ok || err == nil {
		t.Fatalf("a stored list that is none: %v, %v", ok, err)
	}
}

func TestSkillDetail(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, name := range []string{useSkill, strings.Repeat("é", 80), strings.Repeat("𝕏", 80), "a" + strings.Repeat("𝕏", 79)} {
		id := "f" + strings.Repeat("9", 63)
		got := skillDetail(id, name, a, b, ": not written")
		if len(got) > 200 || !utf8.ValidString(got) || !strings.HasPrefix(got, "finding "+id+": skill ") ||
			!strings.HasSuffix(got, ", aaaaaaa to bbbbbbb: not written") {
			t.Errorf("%d bytes: %q", len(got), got)
		}
		if len(name) < 80 && !strings.Contains(got, name) {
			t.Errorf("a short name was cut: %q", got)
		}
	}
}

func TestUndoEdit(t *testing.T) {
	u := newUseRig(t)
	if err := os.Chmod(u.projectFile(), 0o640); err != nil {
		t.Fatal(err)
	}
	u.mustUse(shorter())
	id := u.changes()[0].ID
	u.now = u.now.Add(7 * 24 * time.Hour)
	// The click is on the change: the skill need not be picked any more.
	picked := u.in.Params
	u.in.Params = `{}`
	if err := u.st.UpdateInstance(u.in); err != nil {
		t.Fatal(err)
	}
	if err := u.undo(id); err != nil {
		t.Fatal(err)
	}
	if got := u.read(); got != useText {
		t.Fatalf("file %q", got)
	}
	if fi, err := os.Stat(u.projectFile()); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v %v", fi.Mode(), err)
	}
	c, err := u.st.SkillChange(u.in.ID, id)
	if err != nil || c.UndoneAt.Unix() != u.now.Unix() || c.Before != "" {
		t.Fatalf("change %+v, %v", c, err)
	}
	if a := u.answer("f1"); a.Answer != "later" || a.RunID != u.run.ID || a.Group != "skill" || a.At.Unix() != u.now.Unix() {
		t.Fatalf("answer %+v", a)
	}
	want := broker.CredEvent{Action: "app_skill_undo", Kind: "app", Name: "proj/fixture", Actor: "web",
		Detail: "finding f1: skill release-notes, " + digestOf(wantShort)[:7] + " to " + digestOf(useText)[:7]}
	if got := u.skillRows(); len(got) != 2 || got[1] != want {
		t.Fatalf("audit rows %+v, want %+v", got, want)
	}
	at := u.answer("f1").At
	u.now = u.now.Add(time.Hour)
	if err := u.undo(id); err != nil || len(u.skillRows()) != 2 || u.read() != useText {
		t.Fatalf("a second Undo: %v, %v", err, u.skillActions())
	}
	if again, err := u.st.SkillChange(u.in.ID, id); err != nil || !again.UndoneAt.Equal(c.UndoneAt) || !u.answer("f1").At.Equal(at) {
		t.Fatalf("a second Undo noted it again: %+v, %v", again, err)
	}
	// The same words written again are a new change. The old one has no old copy left, so its button must write
	// nothing, though the file is as that change once made it.
	u.in.Params = picked
	if err := u.st.UpdateInstance(u.in); err != nil {
		t.Fatal(err)
	}
	u.mustUse(shorter())
	if err := u.undo(id); err != nil || u.read() != wantShort || u.answer("f1").Answer != "used" || len(u.skillRows()) != 3 {
		t.Fatalf("an Undo of a change that is undone: %v, file %q, %v", err, u.read(), u.skillActions())
	}
}

func TestUndoEditRefuses(t *testing.T) {
	// refused: the file, the change and the answer are as they were, and no row says a write was made.
	refused := func(t *testing.T, u *useRig, id string, want error) {
		t.Helper()
		file, rows := u.read(), len(u.skillRows())
		err := u.undo(id)
		if want == nil && !untold(err) || want != nil && !errors.Is(err, want) {
			t.Fatalf("error %v, want %v", err, want)
		}
		if got := u.read(); got != file {
			t.Errorf("the file was written: %q", got)
		}
		if a := u.answer("f1"); a.Answer != "used" {
			t.Errorf("answer %+v", a)
		}
		if c, err := u.st.SkillChange(u.in.ID, id); want != store.ErrNotFound && (err != nil || !c.UndoneAt.IsZero() || c.Before == "") {
			t.Errorf("change %+v, %v", c, err)
		}
		if got := len(u.skillRows()); got != rows {
			t.Errorf("audit %v", u.skillActions())
		}
	}
	used := func(t *testing.T) (*useRig, string) {
		t.Helper()
		u := newUseRig(t)
		u.mustUse(shorter())
		return u, u.changes()[0].ID
	}
	t.Run("changed by hand", func(t *testing.T) {
		u, id := used(t)
		u.put(u.projectFile(), wantShort+"- By hand.\n")
		refused(t, u, id, ErrSkillChanged)
		if !strings.Contains(ErrSkillChanged.Error(), "the skill changed since") {
			t.Error(ErrSkillChanged)
		}
	})
	t.Run("a newer write", func(t *testing.T) {
		u, id := used(t)
		u.mustUse(longer())
		newer := u.changes()[0].ID
		refused(t, u, id, ErrSkillNewerChange)
		if !strings.Contains(ErrSkillNewerChange.Error(), "undo the newer change first") {
			t.Error(ErrSkillNewerChange)
		}
		for _, c := range []string{newer, id} {
			if err := u.undo(c); err != nil {
				t.Fatal(err)
			}
		}
		if got := u.read(); got != useText {
			t.Fatalf("file %q", got)
		}
	})
	t.Run("a newer write, then a change by hand", func(t *testing.T) {
		u, id := used(t)
		u.mustUse(longer())
		u.put(u.projectFile(), wantBoth+"- By hand.\n")
		refused(t, u, id, ErrSkillChanged)
	})
	t.Run("another change's id", func(t *testing.T) {
		u, id := used(t)
		refused(t, u, "aaaaaaaaaaaaaaaa", store.ErrNotFound)
		u.in.ID = "0123456789abcdef"
		if err := u.undo(id); err == nil || u.read() != wantShort {
			t.Fatalf("another app's press: %v", err)
		}
	})
	t.Run("the project's folder is another one", func(t *testing.T) {
		u, id := used(t)
		other := t.TempDir()
		u.put(filepath.Join(other, ".claude", "skills", useSkill, "SKILL.md"), wantShort)
		u.pastFolder("proj", other, false)
		refused(t, u, id, ErrSkillCopyOnly)
		u.pastFolder("proj", t.TempDir(), false)
		refused(t, u, id, ErrSkillCopyOnly)
	})
	t.Run("the audit row fails", func(t *testing.T) {
		u, id := used(t)
		u.rec.err = errors.New("disk full")
		refused(t, u, id, nil)
	})
	t.Run("a folder that is read-only", func(t *testing.T) {
		u, id := used(t)
		heal := u.readOnlyFolder()
		if err := u.undo(id); !untold(err) {
			t.Fatalf("error %v", err)
		}
		if c, err := u.st.SkillChange(u.in.ID, id); err != nil || c.Before != useText || !c.UndoneAt.IsZero() {
			t.Fatalf("change %+v, %v", c, err)
		}
		if u.read() != wantShort || u.answer("f1").Answer != "used" ||
			!slices.Equal(u.skillActions(), []string{"app_skill_write", "app_skill_undo", "app_skill_failed"}) {
			t.Fatalf("file %q, audit %v", u.read(), u.skillActions())
		}
		heal()
		if err := u.undo(id); err != nil || u.read() != useText {
			t.Fatalf("the next press: %v", err)
		}
	})
	// Undo writes the file it wrote and no other with the same bytes.
	t.Run("the file is in another place now", func(t *testing.T) {
		u := newUseRig(t)
		u.put(u.homeFile(), useText)
		if err := os.Remove(u.projectFile()); err != nil {
			t.Fatal(err)
		}
		f := shorter()
		f.Edit.Apply.Whose = "person"
		u.mustUse(f)
		account := filepath.Join(u.data, "accounts", "work", "claude", "skills", useSkill, "SKILL.md")
		for _, text := range []string{wantShort, useText} {
			u.put(u.homeFile(), useText+"- By hand.\n")
			u.put(account, text)
			if err := u.undo(u.changes()[0].ID); !errors.Is(err, ErrSkillChanged) {
				t.Fatalf("error %v", err)
			}
			b, _ := os.ReadFile(account)
			if c := u.changes(); string(b) != text || !c[0].UndoneAt.IsZero() || u.answer("f1").Answer != "used" {
				t.Fatalf("account file %q, changes %+v", b, c)
			}
		}
	})
}

// back takes shorter's words out again: the reverse suggestion, made from shorter's file.
func back() ReportFinding {
	return finding("f3", wantShort, "- Write five lines at most.", "- Write it short.")
}

// idOf is the newest change of a finding.
func (u *useRig) idOf(findingID string) string {
	u.t.Helper()
	for _, c := range u.changes() {
		if c.FindingID == findingID {
			return c.ID
		}
	}
	u.t.Fatalf("no change of %s", findingID)
	return ""
}

// refusedForNewer: the Undo is refused, and the change, its old copy, the file and the answer are as they were.
func (u *useRig) refusedForNewer(id, findingID string) {
	u.t.Helper()
	file, rows, a := u.read(), len(u.skillRows()), u.answer(findingID)
	if err := u.undo(id); !errors.Is(err, ErrSkillNewerChange) {
		u.t.Fatalf("Undo: %v, want the newer change first", err)
	}
	c, err := u.st.SkillChange(u.in.ID, id)
	if err != nil || !c.UndoneAt.IsZero() || c.Before == "" || u.read() != file || len(u.skillRows()) != rows || u.answer(findingID) != a {
		u.t.Fatalf("a refused Undo left %+v %v, file %q, answer %+v", c, err, u.read(), u.answer(findingID))
	}
}

func (u *useRig) mustUndo(id, want string) {
	u.t.Helper()
	if err := u.undo(id); err != nil {
		u.t.Fatalf("Undo: %v", err)
	}
	if got := u.read(); got != want {
		u.t.Fatalf("file %q, want %q", got, want)
	}
}

// An older change is not undone, nor marked, while a newer one stands on top of the file.
func TestUndoEditUnderANewerChange(t *testing.T) {
	// The newer one gives the file the older one's old words.
	t.Run("a reverse suggestion", func(t *testing.T) {
		u := newUseRig(t)
		u.mustUse(shorter())
		u.mustUse(back())
		first, second := u.idOf("f1"), u.idOf("f3")
		u.refusedForNewer(first, "f1")
		u.mustUndo(second, wantShort)
		u.mustUndo(first, useText)
	})
	// The same file made twice, over different changes.
	t.Run("the same words in another order", func(t *testing.T) {
		u := newUseRig(t)
		longOnly := strings.Replace(useText, "- Read the log.", "- Read the whole log.", 1)
		u.mustUse(shorter())
		u.mustUse(longer())
		oldShort, oldLong := u.idOf("f1"), u.idOf("f2")
		u.put(u.projectFile(), useText)
		u.mustUse(longer())
		u.mustUse(shorter())
		newShort, newLong := u.idOf("f1"), u.idOf("f2")
		if u.read() != wantBoth || len(u.changes()) != 4 {
			t.Fatalf("file %q, %d changes", u.read(), len(u.changes()))
		}
		u.refusedForNewer(oldLong, "f2")
		u.mustUndo(newShort, longOnly)
		u.mustUndo(newLong, useText)
		u.mustUndo(oldShort, useText) // its old words are there
		if err := u.undo(oldLong); !errors.Is(err, ErrSkillChanged) {
			t.Fatalf("the file is neither: %v", err)
		}
	})
	// Another folder's file with the same bytes puts nothing on top of this one.
	t.Run("a newer one at another place", func(t *testing.T) {
		u := newUseRig(t)
		u.mustUse(shorter())
		c := u.changes()[0]
		other := c
		other.ID, other.Place, other.BeforeSHA = "bbbbbbbbbbbbbbbb", "~/code/other/.claude/skills/release-notes", skillSHA("elsewhere")
		if err := u.st.AddSkillChange(other); err != nil {
			t.Fatal(err)
		}
		u.mustUndo(c.ID, useText)
	})
}

// An Undo that was stopped after its write completes, though a newer change once left the file with the same words.
func TestUndoEditStoppedWithANewerChangeBelow(t *testing.T) {
	// shorter, then its reverse, then shorter's file is back: the Undo of the first is in order.
	setup := func(t *testing.T) (*useRig, string) {
		t.Helper()
		u := newUseRig(t)
		u.mustUse(shorter())
		u.mustUse(back())
		u.put(u.projectFile(), wantShort)
		return u, u.idOf("f1")
	}
	done := func(t *testing.T, u *useRig, id string) {
		t.Helper()
		u.mustUndo(id, useText)
		c, err := u.st.SkillChange(u.in.ID, id)
		if err != nil || c.UndoneAt.IsZero() || u.answer("f1").Answer != "later" {
			t.Fatalf("change %+v %v, answer %+v", c, err, u.answer("f1"))
		}
	}
	for name, on := range map[string]string{"not answered": "INSERT ON feedback", "not marked": "UPDATE OF undone_at ON skill_changes"} {
		t.Run(name, func(t *testing.T) {
			u, id := setup(t)
			heal := u.failStore(on)
			if err := u.undo(id); !errors.Is(err, ErrSkillNotNoted) || u.read() != useText {
				t.Fatalf("error %v, file %q", err, u.read())
			}
			heal()
			done(t, u, id)
		})
	}
	t.Run("killed after the write", func(t *testing.T) {
		u, id := setup(t)
		u.stopped("after the write", func() error { return u.undo(id) })
		done(t, u, id)
	})
	// Nothing was written by these two, so the old words are not the Undo's own when they come back.
	t.Run("the write failed", func(t *testing.T) {
		u, id := setup(t)
		u.replace = errors.New("disk full")
		if err := u.undo(id); !untold(err) {
			t.Fatalf("error %v", err)
		}
		u.replace = nil
		u.put(u.projectFile(), useText)
		u.refusedForNewer(id, "f1")
	})
	t.Run("killed before the write, then another write", func(t *testing.T) {
		u, id := setup(t)
		u.stopped("before the write", func() error { return u.undo(id) })
		u.mustUse(back())
		u.refusedForNewer(id, "f1")
	})
	// The stopped Undo's mark speaks for its own old words only.
	t.Run("killed before the write, then a newer change's file comes back", func(t *testing.T) {
		u := newUseRig(t)
		u.mustUse(shorter())
		u.mustUse(longer())
		id := u.idOf("f1")
		u.put(u.projectFile(), wantShort)
		u.stopped("before the write", func() error { return u.undo(id) })
		u.put(u.projectFile(), wantBoth)
		u.refusedForNewer(id, "f1")
	})
}

// An old copy that is not the one the change was made from is not written.
func TestUndoEditDamagedCopy(t *testing.T) {
	u := newUseRig(t)
	u.mustUse(shorter())
	id := u.idOf("f1")
	db, err := sql.Open("sqlite", "file:"+filepath.Join(u.data, "apps", "apps.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE skill_changes SET before_text = CAST('cut short' AS BLOB)`); err != nil {
		t.Fatal(err)
	}
	if err := u.undo(id); !untold(err) {
		t.Fatalf("error %v", err)
	}
	if c, err := u.st.SkillChange(u.in.ID, id); err != nil || !c.UndoneAt.IsZero() || u.read() != wantShort || len(u.skillRows()) != 1 {
		t.Fatalf("change %+v %v, file %q, audit %v", c, err, u.read(), u.skillActions())
	}
}

func TestUndoEditCutOff(t *testing.T) {
	used := func(t *testing.T) (*useRig, string) {
		t.Helper()
		u := newUseRig(t)
		u.mustUse(shorter())
		return u, u.changes()[0].ID
	}
	done := func(t *testing.T, u *useRig, id string) {
		t.Helper()
		c, err := u.st.SkillChange(u.in.ID, id)
		if err != nil || c.UndoneAt.IsZero() || u.answer("f1").Answer != "later" || u.read() != useText {
			t.Fatalf("change %+v %v, answer %+v, file %q", c, err, u.answer("f1"), u.read())
		}
	}
	t.Run("the old words are there already", func(t *testing.T) {
		u, id := used(t)
		u.put(u.projectFile(), useText)
		if err := u.undo(id); err != nil {
			t.Fatal(err)
		}
		done(t, u, id)
		if got := u.skillActions(); !slices.Equal(got, []string{"app_skill_write"}) {
			t.Fatalf("audit %v", got)
		}
	})
	for name, on := range map[string]string{"written, not answered": "INSERT ON feedback", "answered, not marked": "UPDATE OF undone_at ON skill_changes"} {
		t.Run(name, func(t *testing.T) {
			u, id := used(t)
			heal := u.failStore(on)
			if err := u.undo(id); !errors.Is(err, ErrSkillNotNoted) {
				t.Fatalf("error %v", err)
			}
			if c, err := u.st.SkillChange(u.in.ID, id); err != nil || c.Before != useText || u.read() != useText {
				t.Fatalf("change %+v %v", c, err)
			}
			heal()
			if err := u.undo(id); err != nil {
				t.Fatal(err)
			}
			done(t, u, id)
			if got := u.skillActions(); !slices.Equal(got, []string{"app_skill_write", "app_skill_undo"}) {
				t.Fatalf("audit %v", got)
			}
		})
	}
	// The row of a write that was never made blocks no undo, and is no newer change.
	t.Run("a cut-off row after it", func(t *testing.T) {
		u, id := used(t)
		err := u.st.AddSkillChange(store.SkillChange{ID: "aaaaaaaaaaaaaaaa", InstanceID: u.in.ID, RunID: u.run.ID, FindingID: "f2",
			Group: "skill", Skill: useSkill, Whose: "project", BeforeSHA: digestOf(wantShort), AfterSHA: digestOf(wantBoth),
			Actor: "web", Before: wantShort, At: u.now})
		if err != nil {
			t.Fatal(err)
		}
		if err := u.undo(id); err != nil {
			t.Fatal(err)
		}
		done(t, u, id)
	})
}

// inFile reports that every change's new words are in the skill.
func (u *useRig) inFile(f ReportFinding) bool {
	text := u.read()
	return !slices.ContainsFunc(f.Edit.Changes, func(c findings.Change) bool { return !strings.Contains(text, c.New) })
}

// A press is answered done only when the words are in the file. A suggestion that a later one took back, with others
// used on top since, is not: the file never is its old text again, and yet the digests lead down to its write.
func TestUseEditAgainAfterItWasTakenBack(t *testing.T) {
	// ship is a third suggestion, of a line that no other one touches.
	ship := finding("f4", useText, "- Send it.", "- Send it on Friday.")
	// shortLong undoes longer's words in words of its own report: made from the file that shorter and longer made.
	noLonger := finding("f5", wantBoth, "- Read the whole log.", "- Read the log.")
	for name, c := range map[string]struct {
		before []ReportFinding
		again  []ReportFinding
	}{
		"its reverse, then a third":  {[]ReportFinding{shorter(), back(), longer()}, []ReportFinding{shorter()}},
		"twice reversed":             {[]ReportFinding{shorter(), back(), shorter(), back(), longer()}, []ReportFinding{shorter()}},
		"two, each reversed":         {[]ReportFinding{shorter(), longer(), noLonger, back(), ship}, []ReportFinding{shorter(), longer()}},
		"reversed on top of another": {[]ReportFinding{shorter(), longer(), back()}, []ReportFinding{shorter()}},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUseRig(t)
			for _, f := range c.before {
				u.mustUse(f)
			}
			for _, f := range c.again {
				if u.inFile(f) {
					t.Fatalf("the words of %s are in the file before the press: %q", f.ID, u.read())
				}
				n := len(u.changes())
				u.mustUse(f)
				if !u.inFile(f) || len(u.changes()) != n+1 {
					t.Fatalf("%s answered done: %d changes (%d before), file %q", f.ID, len(u.changes()), n, u.read())
				}
				// And the press that follows it is a second press.
				u.mustUse(f)
				if len(u.changes()) != n+1 {
					t.Fatalf("a second press of %s wrote again", f.ID)
				}
			}
		})
	}
}

// Words that another change wrote over are not in the file either, though nothing took the file back.
func TestUseEditWordsWrittenOver(t *testing.T) {
	u := newUseRig(t)
	u.mustUse(shorter())
	u.mustUse(finding("f6", wantShort, "- Write five lines at most.", "- Write three lines."))
	file := u.read()
	if err := u.use(shorter()); !errors.Is(err, ErrSkillChanged) || u.read() != file || len(u.changes()) != 2 {
		t.Fatalf("error %v, file %q", err, u.read())
	}
}

// A suggestion that takes a line out has no new words to look for, so only the way of the digests says that it was
// taken back before that line was written over.
func TestUseEditRemovalTakenBack(t *testing.T) {
	u := newUseRig(t)
	gone := finding("f1", useText, "- Send it.\n", "")
	removed := strings.Replace(useText, "- Send it.\n", "", 1)
	u.mustUse(gone)
	u.mustUse(finding("f7", removed, "- Write it short.\n", "- Write it short.\n- Send it.\n"))
	u.mustUse(finding("f8", useText, "- Send it.", "- Send it on Friday."))
	file := u.read()
	if err := u.use(gone); !errors.Is(err, ErrSkillChanged) || u.read() != file || len(u.changes()) != 3 {
		t.Fatalf("error %v, file %q", err, u.read())
	}
}

// Two changes that swap words fit their own result again: a second press must still be a second press.
func TestUseEditSwapPressedTwice(t *testing.T) {
	u := newUseRig(t)
	swap := finding("f1", useText, "Read the log", "Send it")
	swap.Edit.Changes = append(swap.Edit.Changes, findings.Change{Old: "Send it", New: "Read the log"})
	u.mustUse(swap)
	file := u.read()
	u.mustUse(swap)
	if u.read() != file || len(u.changes()) != 1 {
		t.Fatalf("a second press wrote: %q", u.read())
	}
}

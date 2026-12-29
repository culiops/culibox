package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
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
	case errors.Is(err, skillruns.ErrSkillReadOnly):
		return ErrSkillReadOnly
	case errors.Is(err, skillruns.ErrSkillTooLong):
		return ErrSkillTooLong
	case errors.Is(err, skillruns.ErrSkillNotWritable):
		return ErrSkillCopyOnly
	}
	return err
}

type useFile struct {
	f *skillruns.SkillFile
	u *useRig
}

func (f useFile) Text() string    { return f.f.Text }
func (f useFile) SHA() string     { return f.f.SHA }
func (f useFile) Place() string   { return f.f.Place }
func (f useFile) PathSHA() string { return f.f.PathSHA }
func (f useFile) Close() error    { return f.f.Close() }
func (f useFile) Writes(text string) error {
	if err := f.f.Writes(text); err != nil {
		return useErr(err)
	}
	return nil
}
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
	t.Run("a folder that is read-only by the time of the write", func(t *testing.T) {
		u := newUseRig(t)
		var heal func()
		u.afterFind = func() { heal = u.readOnlyFolder() }
		err := u.use(shorter())
		u.afterFind = nil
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
// pathSHA is what a row keeps of the project's skill file.
func (u *useRig) pathSHA() string {
	u.t.Helper()
	real, err := filepath.EvalSymlinks(u.projectFile())
	if err != nil {
		u.t.Fatal(err)
	}
	return digestOf(real)
}

func (u *useRig) cutOff(id string) {
	u.t.Helper()
	err := u.st.AddSkillChange(store.SkillChange{ID: id, InstanceID: u.in.ID, RunID: u.run.ID, FindingID: "f1", Group: "skill",
		Skill: useSkill, Whose: "project", Place: "x", PathSHA: u.pathSHA(), BeforeSHA: digestOf(useText), AfterSHA: digestOf(wantShort),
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
	// The row of the stopped press could not be removed after the write: it stays, and a second press writes nothing.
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
		if rows := u.changes(); u.read() != wantShort || len(rows) != 2 || len(u.skillRows()) != 1 {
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
	t.Run("a folder that is read-only by the time of the write", func(t *testing.T) {
		u, id := used(t)
		var heal func()
		u.afterFind = func() { heal = u.readOnlyFolder() }
		if err := u.undo(id); !untold(err) {
			t.Fatalf("error %v", err)
		}
		u.afterFind = nil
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
		other.PathSHA = skillSHA("another file")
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
		"its reverse, then a third": {[]ReportFinding{shorter(), back(), longer()}, []ReportFinding{shorter()}},
		"twice reversed":            {[]ReportFinding{shorter(), back(), shorter(), back(), longer()}, []ReportFinding{shorter()}},
		"two, each reversed":        {[]ReportFinding{shorter(), longer(), noLonger, back(), ship}, []ReportFinding{shorter(), longer()}},
	} {
		// Ruled: a case that stood here (two used, then the reverse of the first) offered the first again. Its file was never
		// the old text again, so it now reads "changed" (TestUseReversedOnTopOfAnother): a button too few costs one look, a
		// second write damages the skill.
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

// The reverse of a change, made on top of another, is not the old file: the first is not offered again, and its words are
// gone.
func TestUseReversedOnTopOfAnother(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter())
	for _, f := range []ReportFinding{shorter(), longer(), back()} {
		u.mustUse(f)
	}
	u.notWrittenAgain("changed")
}

// notWrittenAgain checks that f1 reads as state and that a press of it writes nothing.
func (u *useRig) notWrittenAgain(state string) {
	u.t.Helper()
	file, rows := u.read(), len(u.changes())
	if b := u.button("f1"); b.State != state {
		u.t.Fatalf("button %+v, want %s", b, state)
	}
	if state == useUsed {
		answered(u.t, u.pressUse("f1"), 200, useUsed)
	} else {
		answered(u.t, u.pressUse("f1"), 409, "changed")
	}
	if u.read() != file || len(u.changes()) != rows {
		u.t.Fatalf("a press wrote: %q", u.read())
	}
}

// What CuliBox wrote on the file's way is never written again, also where a later write leaves the old words for it to fit:
// used where the added words can be shown, else changed.
func TestUseNeverWritesTheSameWordsAgain(t *testing.T) {
	one := func(old, words string) ReportFinding { return finding("f1", useText, old, words) }
	two := func(old, words string) ReportFinding { return finding("f2", useText, old, words) }
	const read, short = "- Read the log.", "- Write it short."
	for name, c := range map[string]struct {
		first, later ReportFinding
		state        string
	}{
		// The usual way of an addition: the anchor, and the new line below it.
		"lines added below a shared anchor": {one(read, read+"\n- Name the version."), two(read, read+"\n- Skip merge commits."),
			"used"},
		"lines added above a shared anchor": {one(read, "- Name the version.\n"+read), two(read, "- Skip merge commits.\n"+read),
			"used"},
		"a later write brings the old words back": {one("short", "in five lines"), two(read, "- Read the short log."), "used"},
		"a removal, then the line back with another": {one("- Send it.\n", ""), two(short+"\n", short+"\n- Send it.\n- Tag it.\n"),
			"changed"},
		"words cut, then back": {one("it short", "short"), two(read, "- Read it short."), "changed"},
		// A few letters stand in any file, so the new words are looked for whole.
		"letters put into a word that a later write takes": {one("short", "shorter"), two("Write it shorter.", "Say it, short or not."),
			"changed"},
		"sentences added after a shared anchor": {one(read, read+" Name the version."), two(read, read+" Skip merge commits."),
			"used"},
		// Two words stand in any file.
		"a sentence of two words after a shared anchor": {one(read, read+" Name it."), two(read, read+" Skip merge commits."),
			"changed"},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUseRig(t)
			u.report(c.first)
			u.mustUse(c.first)
			u.mustUse(c.later)
			u.notWrittenAgain(c.state)
		})
	}
}

// A removal puts no words in: it is in while its old words are not.
func TestUseRemovalUnderANewerChange(t *testing.T) {
	u := newUseRig(t)
	removal := finding("f1", useText, "- Send it.\n", "")
	later := finding("f2", useText, "- Write it short.", "- Write five lines at most.")
	u.report(removal, later)
	u.mustUse(removal)
	u.mustUse(later)
	b := u.button("f1")
	if b.State != "used" || b.CanUndo == nil || *b.CanUndo || b.Why != skillNewerWhy {
		t.Fatalf("%+v", b)
	}
	file := u.read()
	answered(t, u.pressUse("f1"), 200, "used")
	if u.read() != file || len(u.changes()) != 2 {
		t.Fatalf("a press wrote: %q", u.read())
	}
	answered(t, u.pressUndo(u.changes()[0].ID), 200, "can")
	if b := u.button("f1"); b.State != "used" || b.CanUndo == nil || !*b.CanUndo || b.Why != "" {
		t.Fatalf("after the newer one was taken back: %+v", b)
	}
}

// The words are known by the way of the file's texts, not by where the file is: the same text in another folder of the
// person's holds them.
func TestUseNeverWritesAgainInAnotherPlace(t *testing.T) {
	u := newUseRig(t)
	u.put(u.homeFile(), twoLines)
	if err := os.Remove(u.projectFile()); err != nil {
		t.Fatal(err)
	}
	f := swapped()
	f.Edit.Apply.Whose = "person"
	u.report(f)
	u.mustUse(f)
	after, err := os.ReadFile(u.homeFile())
	if err != nil {
		t.Fatal(err)
	}
	account := filepath.Join(u.data, "accounts", "work", "claude", "skills", useSkill, "SKILL.md")
	u.put(account, string(after))
	if err := os.Remove(u.homeFile()); err != nil {
		t.Fatal(err)
	}
	b := u.button("f1")
	if b.State != "used" || b.CanUndo == nil || *b.CanUndo || b.Why != skillSinceWhy {
		t.Fatalf("%+v", b)
	}
	answered(t, u.pressUse("f1"), 200, "used")
	if now, err := os.ReadFile(account); err != nil || string(now) != string(after) || len(u.changes()) != 1 {
		t.Fatalf("a press wrote: %q, %v", now, err)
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

// twoLines is useText with two lines more, for words that swap them.
const twoLines = useText + "- Tag it.\n- Ship it.\n"

// swapped swaps those two lines.
func swapped() ReportFinding {
	f := finding("f1", twoLines, "- Tag it.", "- Ship it.")
	f.Edit.Changes = append(f.Edit.Changes, findings.Change{Old: "- Ship it.", New: "- Tag it."})
	return f
}

// Words that swap fit their own result again, so under a later write nothing tells them apart from words taken out:
// they are never called used there, and never offered or written again.
func TestUseSwapUnderALaterWrite(t *testing.T) {
	u := newUseRig(t)
	u.put(u.projectFile(), twoLines)
	other := finding("f2", twoLines, "- Read the log.", "- Read the whole log.")
	u.report(swapped(), other)
	u.mustUse(swapped())
	if b := u.button("f1"); b.State != "used" {
		t.Fatalf("right after: %+v", b)
	}
	u.mustUse(other)
	file, rows := u.read(), len(u.changes())
	if b := u.button("f1"); b.State != "changed" {
		t.Fatalf("under a later write: %+v", b)
	}
	answered(t, u.pressUse("f1"), 409, "changed")
	if u.read() != file || len(u.changes()) != rows {
		t.Fatalf("a refused press wrote: %q", u.read())
	}
}

// The file as the swap left it, reached again by another write and an Undo: the swap is in, and a second press keeps
// its row.
func TestUseSwapReachedAnotherWay(t *testing.T) {
	u := newUseRig(t)
	u.put(u.projectFile(), twoLines)
	u.mustUse(swapped())
	after := u.read()
	line := finding("f2", after, "- Write it short.", "- Write five lines at most.")
	u.mustUse(line)
	longer := u.read()
	u.mustUse(finding("f3", longer, "- Read the log.", "- Read the whole log."))
	under := u.idOf("f3")
	u.mustUse(finding("f5", u.read(), "- Write five lines at most.", "- Write it short."))
	u.mustUse(finding("f6", u.read(), "- Read the whole log.", "- Read the log."))
	if u.read() != after {
		t.Fatalf("setup: %q and %s", u.read(), under)
	}
	u.report(swapped())
	if b := u.button("f1"); b.State != "used" {
		t.Fatalf("button %+v", b)
	}
	rows := len(u.changes())
	u.mustUse(swapped())
	if u.read() != after || len(u.changes()) != rows {
		t.Fatalf("a second press wrote %q, %d rows of %d", u.read(), len(u.changes()), rows)
	}
}

// New words that stand in the file twice: the other one does not stand for a line that was written over. When a later
// write makes their number what it was, the words are in the file, and read so.
func TestUseNewWordsThatStandTwice(t *testing.T) {
	u := newUseRig(t)
	first := finding("f1", useText, "- Write it short.", "- Send it.")
	afterFirst := strings.Replace(useText, "- Write it short.", "- Send it.", 1)
	over := finding("f2", afterFirst, "- Read the log.\n- Send it.", "- Read the log.\n- Check it.")
	afterOver := strings.Replace(afterFirst, "- Read the log.\n- Send it.", "- Read the log.\n- Check it.", 1)
	again := finding("f3", afterOver, "- Read the log.", "- Send it.")
	u.report(first, over, again)
	u.mustUse(first)
	// Under a later write of another line the words are still counted as they were.
	other := finding("f4", afterFirst, "# Notes", "# Release notes")
	u.mustUse(other)
	if b := u.button("f1"); b.State != "used" {
		t.Fatalf("under a write of another line: %+v", b)
	}
	u.mustUndo(u.idOf("f4"), afterFirst)
	u.mustUse(over)
	u.notWrittenAgain("changed")
	u.mustUse(again)
	u.notWrittenAgain("used")
}

// A page's read looks at a skill's text once for all its suggestions; its trials still say what ApplyEdit, which a
// press asks, says.
func TestSkillTrialsSayWhatApplyEditSays(t *testing.T) {
	change := func(old, words string) []findings.Change { return []findings.Change{{Old: old, New: words}} }
	const run = useText + "- Run `date` now.\n"
	looks := skillLooks{} // one for all: what it remembers of a text is that text's alone
	for name, c := range map[string]struct {
		text    string
		changes []findings.Change
		fits    bool
	}{
		"fits":                 {useText, change("- Send it.", "- Send it today."), true},
		"another of the text":  {useText, change("- Read the log.", "- Read it."), true},
		"not there":            {useText, change("- Nothing of this.", "- Send."), false},
		"loads a command":      {useText + "\n!`date`\n", change("- Send it.", "- Send it today."), false},
		"would load a command": {run, change("Run ", "Run !"), false},
		"the same, left alone": {run, change("- Send it.", "- Send it today."), true},
		"a BOM":                {"\ufeff" + useText, change("- Send it.", "- Send it today."), false},
		"CR":                   {useText + "\r\n", change("- Send it.", "- Send it today."), false},
	} {
		want, wantErr := findings.ApplyEdit(c.text, c.changes)
		if (wantErr == nil) != c.fits {
			t.Fatalf("%s: setup: ApplyEdit says %v", name, wantErr)
		}
		for range 2 {
			if got, err := looks.apply(c.text, c.changes); got != want || !errors.Is(err, wantErr) {
				t.Errorf("%s: %q, %v; want %q, %v", name, got, err, want, wantErr)
			}
		}
		if got, err := skillLooks(nil).apply(c.text, c.changes); got != want || !errors.Is(err, wantErr) {
			t.Errorf("%s, a press: %q, %v; want %q, %v", name, got, err, want, wantErr)
		}
	}
}

// lateFile is a file that a search gives after its press has given up.
type lateFile struct {
	SkillFile
	writes atomic.Int32
	closed chan struct{}
}

func (f *lateFile) Replace(text string) (string, error) {
	f.writes.Add(1)
	return f.SkillFile.Replace(text)
}

func (f *lateFile) Close() error {
	defer close(f.closed)
	return f.SkillFile.Close()
}

// hangsOnce makes the next search find its file and then not come back until release, whatever its context says, as a
// folder that stops answering does.
func (u *useRig) hangsOnce() (late *lateFile, release func()) {
	find := u.e.FindSkill
	late = &lateFile{closed: make(chan struct{})}
	held := make(chan struct{})
	release = sync.OnceFunc(func() { close(held) })
	u.t.Cleanup(release)
	var done atomic.Bool
	u.e.FindSkill = func(ctx context.Context, project, skill, whose string, accept []string) (SkillFile, error) {
		if done.Swap(true) {
			return find(ctx, project, skill, whose, accept)
		}
		file, err := find(ctx, project, skill, whose, accept)
		if err != nil {
			return nil, err
		}
		late.SkillFile = file
		<-held
		return late, nil
	}
	return late, release
}

// A press holds the lock of every press: a search that does not come back must not keep it.
func TestPressOfAFolderThatDoesNotAnswer(t *testing.T) {
	was := skillPressWait
	skillPressWait = 2 * time.Second
	t.Cleanup(func() { skillPressWait = was })
	within := func(t *testing.T, press func() error) error {
		t.Helper()
		got := make(chan error, 1)
		go func() { got <- press() }()
		select {
		case err := <-got:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("the press did not come back")
			return nil
		}
	}
	gone := func(t *testing.T, late *lateFile) {
		t.Helper()
		select {
		case <-late.closed:
		case <-time.After(10 * time.Second):
			t.Fatal("the file that was found late was not closed")
		}
		if n := late.writes.Load(); n != 0 {
			t.Fatalf("it was written %d times", n)
		}
	}
	t.Run("use", func(t *testing.T) {
		u := newUseRig(t)
		late, release := u.hangsOnce()
		if err := within(t, func() error { return u.use(shorter()) }); !untold(err) {
			t.Fatalf("error %v", err)
		}
		if u.read() != useText || len(u.changes()) != 0 || len(u.skillRows()) != 0 {
			t.Fatalf("file %q, rows %v", u.read(), u.skillRows())
		}
		if err := within(t, func() error { return u.use(longer()) }); err != nil {
			t.Fatalf("the next press: %v", err)
		}
		release()
		gone(t, late)
		if len(u.changes()) != 1 || u.answer("f1").Answer != "" {
			t.Fatalf("changes %v", u.changes())
		}
	})
	t.Run("undo", func(t *testing.T) {
		u := newUseRig(t)
		u.mustUse(shorter())
		id := u.changes()[0].ID
		late, release := u.hangsOnce()
		if err := within(t, func() error { return u.undo(id) }); !untold(err) {
			t.Fatalf("error %v", err)
		}
		if u.read() != wantShort || len(u.skillRows()) != 1 {
			t.Fatalf("file %q, rows %v", u.read(), u.skillRows())
		}
		if err := within(t, func() error { return u.undo(id) }); err != nil || u.read() != useText {
			t.Fatalf("the next press: %v, file %q", err, u.read())
		}
		release()
		gone(t, late)
	})
}

// shownAlike is a found file that is shown by the same words as every other one.
type shownAlike struct{ SkillFile }

func (shownAlike) Place() string { return "skills/release-notes" }

// Two accounts keep a skill of one name. Which file CuliBox wrote is told by its path, never by the words it is shown by.
func TestSkillChangeOfAnotherAccount(t *testing.T) {
	// rig has used shorter() on account a's skill; b has none.
	rig := func(t *testing.T) (u *useRig, a, b string) {
		u = newUseRig(t)
		find := u.e.FindSkill
		u.e.FindSkill = func(ctx context.Context, project, skill, whose string, accept []string) (SkillFile, error) {
			file, err := find(ctx, project, skill, whose, accept)
			if err != nil {
				return nil, err
			}
			return shownAlike{file}, nil
		}
		if err := os.Remove(u.projectFile()); err != nil {
			t.Fatal(err)
		}
		of := func(account string) string {
			return filepath.Join(u.data, "accounts", account, "claude", "skills", useSkill, "SKILL.md")
		}
		a, b = of("a"), of("b")
		u.put(a, useText)
		first, second := shorter(), longer()
		first.Edit.Apply.Whose, second.Edit.Apply.Whose = "person", "person"
		u.report(first, second)
		u.mustUse(first)
		return u, a, b
	}
	holds := func(t *testing.T, path, want string) {
		t.Helper()
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Errorf("%s holds %q, %v", path, b, err)
		}
	}
	t.Run("Undo, and the list", func(t *testing.T) {
		u, a, b := rig(t)
		byHand := wantShort + "- By hand.\n"
		u.put(a, byHand)
		u.put(b, wantShort)
		if got := u.listed(); len(got) != 1 || got[0].CanUndo || got[0].Why != skillSinceWhy {
			t.Errorf("listed %+v", got)
		}
		if got := u.button("f1"); got.State != "used" || got.CanUndo == nil || *got.CanUndo {
			t.Errorf("button %+v", got)
		}
		answered(t, u.pressUndo(u.changes()[0].ID), 409, "changed")
		holds(t, a, byHand)
		holds(t, b, wantShort)
		if rows := u.changes(); len(rows) != 1 || !rows[0].UndoneAt.IsZero() {
			t.Errorf("changes %+v", rows)
		}
	})
	t.Run("the narrowed search", func(t *testing.T) {
		u, a, b := rig(t)
		u.put(a, useText) // put back by hand
		u.put(b, wantShort)
		if got := u.button("f2"); got.State != "copy" || got.Why != skillTwiceWhy {
			t.Errorf("button %+v", got)
		}
		if got := u.listed(); len(got) != 1 || got[0].CanUndo || got[0].Why != skillTwiceWhy {
			t.Errorf("listed %+v", got)
		}
		answered(t, u.pressUse("f2"), 409, "twice")
		holds(t, a, useText)
		holds(t, b, wantShort)
	})
}

// --- the routes ---------------------------------------------------------------------------------------------------------

const useBase = "/api/projects/proj/apps/fixture"

// report makes list the findings of the run's report.
func (u *useRig) report(list ...ReportFinding) {
	u.t.Helper()
	b, err := json.Marshal(map[string]any{"findings": list})
	if err != nil {
		u.t.Fatal(err)
	}
	u.keep(u.in, u.run.ID, "report", "report.json", string(b))
}

type useButton struct {
	State    string `json:"state"`
	Place    string `json:"place"`
	ChangeID string `json:"change_id"`
	Why      string `json:"why"`
	CanUndo  *bool  `json:"can_undo"`
}

// buttons are the "use" of every finding the page reads, by finding id; nil for none.
func (u *useRig) buttons() map[string]*useButton {
	u.t.Helper()
	var got struct {
		Findings []struct {
			ID  string     `json:"id"`
			Use *useButton `json:"use"`
		} `json:"findings"`
	}
	u.decode(u.call("GET", useBase+"/runs/"+u.run.ID+"/findings", ""), &got)
	out := map[string]*useButton{}
	for _, f := range got.Findings {
		out[f.ID] = f.Use
	}
	return out
}

func (u *useRig) button(id string) useButton {
	u.t.Helper()
	b := u.buttons()[id]
	if b == nil {
		u.t.Fatalf("finding %s has no button", id)
	}
	return *b
}

func (u *useRig) pressUse(finding string) *httptest.ResponseRecorder {
	return u.call("POST", useBase+"/runs/"+u.run.ID+"/use", `{"finding_id":"`+finding+`"}`)
}

func (u *useRig) pressUndo(change string) *httptest.ResponseRecorder {
	return u.call("POST", useBase+"/undo", `{"change_id":"`+change+`"}`)
}

type changeRow struct {
	ID        string `json:"id"`
	FindingID string `json:"finding_id"`
	Skill     string `json:"skill"`
	Place     string `json:"place"`
	At        string `json:"at"`
	CanUndo   bool   `json:"can_undo"`
	Why       string `json:"why"`
}

// listed is "Changed by you" as the page reads it.
func (u *useRig) listed() []changeRow {
	u.t.Helper()
	var got struct {
		Changes []changeRow `json:"changes"`
	}
	u.decode(u.call("GET", useBase+"/skill-changes", ""), &got)
	return got.Changes
}

// answered checks the reply of a press: the state on 200, else the code.
func answered(t *testing.T, w *httptest.ResponseRecorder, status int, want string) (words string) {
	t.Helper()
	var got struct{ State, Code, Error string }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	if w.Code != status || status == 200 && got.State != want || status != 200 && (got.Code != want || got.Error == "") {
		t.Fatalf("got %d %s, want %d %q", w.Code, w.Body, status, want)
	}
	return got.Error
}

func TestUseRoute(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter(), longer())
	place := u.button("f1").Place
	if got := u.button("f1"); got.State != "can" || place == "" || strings.HasPrefix(place, "/") || got.CanUndo != nil {
		t.Fatalf("before: %+v", got)
	}
	w := u.pressUse("f1")
	answered(t, w, 200, "used")
	if got := strings.TrimSpace(w.Body.String()); got != `{"finding_id":"f1","state":"used"}` || u.read() != wantShort {
		t.Fatalf("%s, file %q", got, u.read())
	}
	id := u.changes()[0].ID
	if got := u.button("f1"); got.State != "used" || got.ChangeID != id || got.CanUndo == nil || !*got.CanUndo || got.Why != "" ||
		got.Place != place {
		t.Fatalf("used: %+v", got)
	}
	if got := u.button("f2"); got.State != "can" {
		t.Fatalf("the other: %+v", got)
	}
	answered(t, u.pressUse("f2"), 200, "used")
	if got := u.button("f1"); got.State != "used" || got.CanUndo == nil || *got.CanUndo ||
		got.Why != "Undo the newer change of this skill first." {
		t.Fatalf("under a newer one: %+v", got)
	}
	answered(t, u.pressUndo(id), 409, "newer_change")
	w = u.pressUndo(u.changes()[0].ID)
	answered(t, w, 200, "can")
	if got := strings.TrimSpace(w.Body.String()); got != `{"finding_id":"f2","state":"can"}` {
		t.Fatal(got)
	}
	if got, a := u.button("f2"), u.answer("f2").Answer; got.State != "can" || a != "later" {
		t.Fatalf("undone: %+v, answer %q", got, a)
	}
	answered(t, u.pressUndo(id), 200, "can")
	// A second Undo of the same change is answered as done.
	answered(t, u.pressUndo(id), 200, "can")
	if u.read() != useText {
		t.Fatalf("file %q", u.read())
	}
	u.put(u.projectFile(), useText+"- By hand.\n")
	if got := u.button("f1"); got != (useButton{State: "changed"}) {
		t.Fatalf("after a change by hand: %+v", got)
	}
	answered(t, u.pressUse("f1"), 409, "changed")
}

func TestUseRouteRefusals(t *testing.T) {
	u := newUseRig(t)
	noApply := shorter()
	noApply.ID, noApply.Edit.Apply = "f9", nil
	u.report(shorter(), noApply)
	answered(t, u.pressUse("nope"), 422, "no_finding")
	answered(t, u.pressUse("f9"), 422, "copy_only")
	if words := answered(t, u.pressUndo("aaaaaaaaaaaaaaaa"), 404, "no_finding"); strings.Contains(words, "report") {
		t.Errorf("an unknown change: %q", words)
	}
	for name, w := range map[string]*httptest.ResponseRecorder{
		"words from the browser": u.call("POST", useBase+"/runs/"+u.run.ID+"/use", `{"finding_id":"f1","changes":[]}`),
		"a field on an undo":     u.call("POST", useBase+"/undo", `{"change_id":"a","run":"b"}`),
		"not JSON":               u.call("POST", useBase+"/undo", `x`),
	} {
		if w.Code != 400 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	answered(t, u.call("POST", useBase+"/runs/aaaaaaaaaaaaaaaa/use", `{"finding_id":"f1"}`), 404, "no_run")
	running := u.trialRun(u.in, store.StateRunning, "", nil)
	answered(t, u.call("POST", useBase+"/runs/"+running.ID+"/use", `{"finding_id":"f1"}`), 422, "running")
	none := u.trialRun(u.in, store.StateSucceeded, "ok", nil)
	answered(t, u.call("POST", useBase+"/runs/"+none.ID+"/use", `{"finding_id":"f1"}`), 422, "no_finding")
	u.keep(u.in, none.ID, "report", "report.json", `{"findings":7}`)
	answered(t, u.call("POST", useBase+"/runs/"+none.ID+"/use", `{"finding_id":"f1"}`), 422, "findings_unreadable")
	if u.read() != useText || len(u.changes()) != 0 {
		t.Fatalf("written: %q", u.read())
	}
}

// Each way a press can fail has its code and true words, and none that leaves the file written is "failed".
// cannot is a write's error as the system gives it, with a path that no answer may hold.
func (u *useRig) cannot(errno syscall.Errno) error {
	return fmt.Errorf("skillruns: the skill's file could not be written: %w",
		&fs.PathError{Op: "openat", Path: u.projectFile(), Err: errno})
}

func TestUseRouteFailures(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(u *useRig)
		status  int
		code    string
		written bool
	}{
		"two places":   {func(u *useRig) { u.put(u.homeFile(), useText) }, 409, "twice", false},
		"read-only":    {func(u *useRig) { u.readOnlyFolder() }, 422, "copy_only", false},
		"no audit row": {func(u *useRig) { u.rec.err = errors.New("disk full") }, 500, "failed", false},
		"not picked": {func(u *useRig) {
			u.in.Params = `{}`
			if err := u.st.UpdateInstance(u.in); err != nil {
				u.t.Fatal(err)
			}
		}, 422, "copy_only", false},
		"not noted":   {func(u *useRig) { u.failStore("INSERT ON feedback") }, 500, "not_noted", true},
		"no right":    {func(u *useRig) { u.replace = u.cannot(syscall.EACCES) }, 500, "failed", false},
		"disk full":   {func(u *useRig) { u.replace = u.cannot(syscall.ENOSPC) }, 500, "failed", false},
		"disk locked": {func(u *useRig) { u.replace = u.cannot(syscall.EROFS) }, 500, "failed", false},
		"store fails": {func(u *useRig) { u.failStore("INSERT ON skill_changes") }, 500, "failed", false},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUseRig(t)
			u.report(shorter())
			c.prepare(u)
			words := answered(t, u.pressUse("f1"), c.status, c.code)
			if strings.Contains(words, u.folder) || strings.Contains(words, "Write ") {
				t.Errorf("the words: %q", words)
			}
			said := map[string]string{
				"not noted": "The skill was changed, but CuliBox could not note it.",
				"no right":  "the system does not let CuliBox use the skill's file or its folder, so nothing was changed",
				"disk full": "the disk is full, so nothing was changed", "disk locked": "the disk is read-only, so nothing was changed",
			}
			if want := said[name]; want != "" && words != want {
				t.Errorf("the words: %q", words)
			}
			if got := u.read() == wantShort; got != c.written {
				t.Errorf("written %v: %q", got, u.read())
			}
		})
	}
}

func TestUndoRouteCopyOnly(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter())
	answered(t, u.pressUse("f1"), 200, "used")
	id := u.changes()[0].ID
	u.pastFolder("proj", u.t.TempDir(), false)
	words := answered(t, u.pressUndo(id), 422, "copy_only")
	const want = "CuliBox cannot write this skill now, so the change was not undone."
	if words != want || u.read() != wantShort {
		t.Fatalf("%q, file %q", words, u.read())
	}
}

// The click is the person's: an app that is off or paused takes it too.
func TestUseRouteAppOff(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter())
	if w := u.call("POST", useBase+"/disable", `{}`); w.Code != 200 {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if got := u.button("f1"); got.State != "can" {
		t.Fatalf("%+v", got)
	}
	answered(t, u.pressUse("f1"), 200, "used")
	answered(t, u.pressUndo(u.changes()[0].ID), 200, "can")
}

func TestUseRouteBrowserOnly(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter(), longer())
	answered(t, u.pressUse("f1"), 200, "used")
	id := u.changes()[0].ID
	for path, c := range map[string]struct{ body, what string }{
		"/runs/" + u.run.ID + "/use": {`{"finding_id":"f2"}`, "use a suggestion"},
		"/undo":                      {`{"change_id":"` + id + `"}`, "undo a change of a skill"},
	} {
		for name, from := range map[string]struct {
			kind   credKind
			origin string
		}{
			"a bearer token":   {credBearer, "http://" + host},
			"a foreign Origin": {credCookie, "https://evil.example"},
			"no Origin":        {credCookie, ""},
			"no cookie":        {credNone, "http://" + host},
		} {
			u.now = u.now.Add(2 * appsRefuseEvery)
			before := len(u.rec.events)
			w := u.callAs("POST", useBase+path, c.body, from.kind, from.origin)
			if w.Code != 403 {
				t.Errorf("%s %s: %d %s", path, name, w.Code, w.Body)
			}
			if got := u.rec.events[before:]; len(got) != 1 || got[0].Action != "app_refused" || got[0].Name != "proj/fixture" ||
				!strings.HasPrefix(got[0].Detail, c.what+":") {
				t.Errorf("%s %s: rows %+v", path, name, got)
			}
		}
		if w := u.call("GET", useBase+path, ""); w.Code != 404 {
			t.Errorf("GET %s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := u.callAs("GET", useBase+"/skill-changes", "", credBearer, ""); w.Code != 403 {
		t.Errorf("bearer GET skill-changes: %d", w.Code)
	}
	if w := u.call("POST", useBase+"/skill-changes", `{}`); w.Code != 404 {
		t.Errorf("POST skill-changes: %d", w.Code)
	}
	if u.read() != wantShort || len(u.changes()) != 1 || !u.changes()[0].UndoneAt.IsZero() || u.answer("f2").Answer != "" {
		t.Fatalf("a refused press did something: %q, %+v", u.read(), u.changes())
	}
}

// One case for each line of the table of buttons.
func TestFindingsSayTheButton(t *testing.T) {
	const (
		form     = "CuliBox does not write this file: it is a link, or not in a form it can write back unchanged."
		twice    = "This skill is in two places with the same text."
		loads    = "CuliBox does not write a skill that runs a command while it loads."
		confirm  = "Confirm this app again first: something it was confirmed with has changed."
		unpicked = "This skill is not picked in the app's settings."
		unknown  = "CuliBox could not look at the skill just now."
		unfit    = "CuliBox cannot write these words into the skill as it is."
		readOnly = "CuliBox does not write this file: it, or its folder, is read-only."
		tooLong  = "CuliBox does not write these words: the file would be over 256 KiB."
	)
	// ofSize is useText with lines up to size bytes.
	ofSize := func(size int) string {
		return useText + strings.Repeat("y", size-len(useText)-1) + "\n"
	}
	grows := len(shorter().Edit.Changes[0].New) - len(shorter().Edit.Changes[0].Old)
	// The words that are shown are in question, not the time: the longest skills take seconds under -race.
	wait := skillLookWait
	skillLookWait = time.Minute
	t.Cleanup(func() { skillLookWait = wait })
	copyFor := func(why string) useButton { return useButton{State: "copy", Why: why} }
	// is makes the project's skill text, with f made from it.
	is := func(u *useRig, f *ReportFinding, text string) {
		u.put(u.projectFile(), text)
		f.Edit.Apply.Base = digestOf(text)
	}
	must := func(u *useRig, err error) {
		if err != nil {
			u.t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		prepare func(u *useRig, f *ReportFinding)
		want    useButton
	}{
		"a link": {func(u *useRig, _ *ReportFinding) {
			other := filepath.Join(u.t.TempDir(), "SKILL.md")
			must(u, os.Rename(u.projectFile(), other))
			must(u, os.Symlink(other, u.projectFile()))
		}, copyFor(form)},
		"a second name": {func(u *useRig, _ *ReportFinding) {
			must(u, os.Link(u.projectFile(), filepath.Join(u.folder, "other")))
		}, copyFor(form)},
		"a BOM": {func(u *useRig, f *ReportFinding) { is(u, f, "\ufeff"+useText) }, copyFor(form)},
		"CRLF": {func(u *useRig, f *ReportFinding) {
			is(u, f, strings.ReplaceAll(useText, "\n", "\r\n"))
		}, copyFor(form)},
		"too long": {func(u *useRig, f *ReportFinding) {
			is(u, f, useText+strings.Repeat("- More.\n", 40000))
		}, copyFor(form)},
		"read-only":                   {func(u *useRig, _ *ReportFinding) { must(u, os.Chmod(u.projectFile(), 0o400)) }, copyFor(readOnly)},
		"a read-only folder":          {func(u *useRig, _ *ReportFinding) { u.readOnlyFolder() }, copyFor(readOnly)},
		"over 256 KiB with the words": {func(u *useRig, f *ReportFinding) { is(u, f, ofSize(256<<10-grows+1)) }, copyFor(tooLong)},
		"256 KiB with the words":      {func(u *useRig, f *ReportFinding) { is(u, f, ofSize(256<<10-grows)) }, useButton{State: "can"}},
		"two places":                  {func(u *useRig, _ *ReportFinding) { u.put(u.homeFile(), useText) }, copyFor(twice)},
		"no apply":                    {func(_ *useRig, f *ReportFinding) { f.Edit.Apply = nil }, copyFor("")},
		"loads a command":             {func(u *useRig, f *ReportFinding) { is(u, f, useText+"\n!`date`\n") }, copyFor(loads)},
		"not picked": {func(u *useRig, _ *ReportFinding) {
			u.in.Params = `{}`
			must(u, u.st.UpdateInstance(u.in))
		}, copyFor(unpicked)},
		"not as confirmed": {func(u *useRig, _ *ReportFinding) { u.pastFolder("proj", u.t.TempDir(), false) }, copyFor(confirm)},
		"could not tell": {func(u *useRig, _ *ReportFinding) {
			u.e.FindSkill = func(context.Context, string, string, string, []string) (SkillFile, error) {
				return nil, errors.New("read " + u.folder + ": input/output error")
			}
		}, copyFor(unknown)},
		"words that do not fit": {func(_ *useRig, f *ReportFinding) { f.Edit.Changes[0].Old = "- Nothing of this." }, copyFor(unfit)},
		"changed":               {func(u *useRig, _ *ReportFinding) { u.put(u.projectFile(), useText+"- More.\n") }, useButton{State: "changed"}},
		"no skill file":         {func(u *useRig, _ *ReportFinding) { must(u, os.Remove(u.projectFile())) }, useButton{State: "changed"}},
		"can":                   {func(*useRig, *ReportFinding) {}, useButton{State: "can"}},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUseRig(t)
			f := shorter()
			c.prepare(u, &f)
			u.report(f)
			before, _ := os.ReadFile(u.projectFile())
			w := u.call("GET", useBase+"/runs/"+u.run.ID+"/findings", "")
			got := u.button("f1")
			if c.want.State == "can" {
				if got.Place == "" || strings.HasPrefix(got.Place, "/") {
					t.Errorf("place %q", got.Place)
				}
				got.Place = ""
			}
			if got != c.want {
				t.Errorf("button %+v, want %+v", got, c.want)
			}
			// The words of the skill that no edit holds, and where it is.
			for _, no := range []string{"Send it", u.folder, u.home, u.data} {
				if strings.Contains(w.Body.String(), no) {
					t.Errorf("the answer holds %q: %s", no, w.Body)
				}
			}
			after, _ := os.ReadFile(u.projectFile())
			if !bytes.Equal(before, after) || len(u.changes()) != 0 || u.answer("f1").Answer != "" || len(u.skillRows()) != 0 {
				t.Errorf("a GET wrote")
			}
		})
	}
	// The words were written by a press, and now the file cannot be told: "Used it" beside a plain copy would have the
	// person paste them a second time.
	const wrote = "CuliBox may have written these words before, and cannot tell now whether they are still there. " +
		"Look before you paste them."
	unpick := func(u *useRig) {
		u.in.Params = `{}`
		must(u, u.st.UpdateInstance(u.in))
	}
	lock := func(u *useRig) { u.readOnlyFolder() }
	for name, c := range map[string]struct {
		after  func(u *useRig, f *ReportFinding)
		why    string
		undone bool
	}{
		"then a read-only file":   {after: func(u *useRig, _ *ReportFinding) { must(u, os.Chmod(u.projectFile(), 0o400)) }, why: wrote},
		"then a read-only folder": {after: func(u *useRig, _ *ReportFinding) { lock(u) }, why: wrote},
		"then a link": {after: func(u *useRig, _ *ReportFinding) {
			other := filepath.Join(u.t.TempDir(), "SKILL.md")
			must(u, os.Rename(u.projectFile(), other))
			must(u, os.Symlink(other, u.projectFile()))
		}, why: wrote},
		"then a folder that could not be told": {after: func(u *useRig, _ *ReportFinding) {
			u.e.FindSkill = func(context.Context, string, string, string, []string) (SkillFile, error) {
				return nil, errors.New("input/output error")
			}
		}, why: wrote},
		"then not picked": {after: func(u *useRig, _ *ReportFinding) { unpick(u) }, why: wrote},
		// The id is used again for other words, which CuliBox did not write.
		"then other words under the id": {after: func(u *useRig, f *ReportFinding) {
			f.Edit.Changes[0].New = "- Write it very short."
			lock(u)
		}, why: readOnly},
		// Its warning line says it.
		"then no apply": {after: func(u *useRig, f *ReportFinding) {
			f.Edit.Apply = nil
			lock(u)
		}},
		"undone, then a read-only folder": {after: func(u *useRig, _ *ReportFinding) { lock(u) }, why: readOnly, undone: true},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUseRig(t)
			f := shorter()
			u.mustUse(f)
			if c.undone {
				u.mustUndo(u.idOf(f.ID), useText)
			}
			c.after(u, &f)
			u.report(f)
			if got := u.button("f1"); got != copyFor(c.why) {
				t.Errorf("button %+v, want %+v", got, copyFor(c.why))
			}
		})
	}
}

// A GET writes nothing, also where a press was stopped before it stored the answer.
func TestFindingsSayUsedWithoutAnAnswer(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter())
	u.stopped("after the write", func() error { return u.use(shorter()) })
	if got := u.button("f1"); got.State != "used" || got.ChangeID != u.changes()[0].ID {
		t.Fatalf("%+v", got)
	}
	if a := u.answer("f1").Answer; a != "" {
		t.Fatalf("the GET stored %q", a)
	}
}

// The page asks what a press would find: taken back with others on top is not used, written over is not used.
func TestFindingsAfterTakenBack(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter(), longer(), back())
	for _, id := range []string{"f1", "f3", "f2"} {
		answered(t, u.pressUse(id), 200, "used")
	}
	got := u.buttons()
	if got["f1"].State != "can" || got["f2"].State != "used" {
		t.Fatalf("f1 %+v, f2 %+v", got["f1"], got["f2"])
	}
	answered(t, u.pressUse("f1"), 200, "used")
	if got := u.button("f1"); got.State != "used" || u.read() != wantBoth {
		t.Fatalf("%+v, file %q", got, u.read())
	}
}

func TestFindingsLookForEachSkillOnce(t *testing.T) {
	u := newUseRig(t)
	other := finding("f8", useText, "- Send it.", "- Send it now.")
	other.Edit.Target, other.Edit.Apply.Skill = "other", "other"
	bare := ReportFinding{ID: "f9", Group: "g", Title: "No edit", Options: []ReportOption{{ID: "later", Label: "Later"}}}
	u.put(filepath.Join(u.folder, ".claude", "skills", "other", "SKILL.md"), useText+"- Other.\n")
	other.Edit.Apply.Base = digestOf(useText + "- Other.\n")
	u.report(shorter(), longer(), other, bare, back())
	find, asked := u.e.FindSkill, map[string]int{}
	u.e.FindSkill = func(ctx context.Context, project, skill, whose string, accept []string) (SkillFile, error) {
		asked[skill+" "+whose]++
		return find(ctx, project, skill, whose, accept)
	}
	got := u.buttons()
	if len(asked) != 2 || asked[useSkill+" project"] != 1 || asked["other project"] != 1 {
		t.Fatalf("looks %v", asked)
	}
	if got["f1"].State != "can" || got["f2"].State != "can" || got["f8"].State != "can" || got["f9"] != nil || got["f3"].State != "changed" {
		t.Fatalf("%+v %+v %+v %+v", got["f1"], got["f2"], got["f8"], got["f3"])
	}
}

func TestSkillChangesRoute(t *testing.T) {
	const (
		newer   = "Undo the newer change of this skill first."
		changed = "The skill changed since."
		unknown = "CuliBox could not look at the skill just now."
		confirm = "Confirm this app again first: something it was confirmed with has changed."
	)
	u := newUseRig(t)
	u.report(shorter(), longer())
	if w := u.call("GET", useBase+"/skill-changes", ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"changes":[]}` {
		t.Fatalf("none: %d %s", w.Code, w.Body)
	}
	answered(t, u.pressUse("f1"), 200, "used")
	u.now = u.now.Add(time.Hour)
	answered(t, u.pressUse("f2"), 200, "used")
	rows := u.changes()
	at := func(r store.SkillChange) string { return r.At.UTC().Format(time.RFC3339) }
	want := []changeRow{
		{ID: rows[0].ID, FindingID: "f2", Skill: useSkill, Place: rows[0].Place, At: at(rows[0]), CanUndo: true},
		{ID: rows[1].ID, FindingID: "f1", Skill: useSkill, Place: rows[1].Place, At: at(rows[1]), Why: newer},
	}
	if got := u.listed(); !slices.Equal(got, want) {
		t.Fatalf("%+v, want %+v", got, want)
	}
	body := u.call("GET", useBase+"/skill-changes", "").Body.String()
	for _, no := range []string{"Send it", "Read the", u.folder, u.home, u.data} {
		if strings.Contains(body, no) {
			t.Errorf("the list holds %q: %s", no, body)
		}
	}
	whys := func() (out []string) {
		for _, r := range u.listed() {
			if r.CanUndo != (r.Why == "") {
				t.Errorf("%+v", r)
			}
			out = append(out, r.FindingID+" "+r.Why)
		}
		return out
	}
	u.put(u.projectFile(), wantBoth+"- By hand.\n")
	if got := whys(); !slices.Equal(got, []string{"f2 " + changed, "f1 " + changed}) {
		t.Errorf("by hand: %q", got)
	}
	u.put(u.projectFile(), wantBoth)
	find := u.e.FindSkill
	u.e.FindSkill = func(context.Context, string, string, string, []string) (SkillFile, error) {
		return nil, errors.New("input/output error")
	}
	if got := whys(); !slices.Equal(got, []string{"f2 " + unknown, "f1 " + unknown}) {
		t.Errorf("unreadable: %q", got)
	}
	u.e.FindSkill = find
	u.pastFolder("proj", u.t.TempDir(), false)
	if got := whys(); !slices.Equal(got, []string{"f2 " + confirm, "f1 " + confirm}) {
		t.Errorf("not as confirmed: %q", got)
	}
}

// A row whose write never happened is left out, unless the answer is still "used": then one press completes it.
func TestSkillChangesStopped(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter(), longer())
	u.stopped("before the write", func() error { return u.use(shorter()) })
	if got := u.listed(); len(got) != 0 {
		t.Fatalf("never written: %+v", got)
	}
	answered(t, u.pressUse("f1"), 200, "used")
	id := u.changes()[0].ID
	// An Undo that wrote the old words and could not store the answer.
	heal := u.failStore("INSERT ON feedback")
	answered(t, u.pressUndo(id), 500, "not_noted")
	heal()
	got := u.listed()
	if len(got) != 1 || got[0].ID != id || !got[0].CanUndo || got[0].Why != "" || u.read() != useText {
		t.Fatalf("stopped Undo: %+v", got)
	}
	answered(t, u.pressUndo(id), 200, "can")
	if got := u.listed(); len(got) != 0 || u.read() != useText || u.answer("f1").Answer != "later" {
		t.Fatalf("completed: %+v", got)
	}
}

// An app that reads no past runs of skills has no list: 404, which the page takes for no list and no error.
func TestSkillChangesOfAnAppWithoutSkillRuns(t *testing.T) {
	g := newAppsRig(t)
	g.enable("proj")
	if w := g.call("GET", useBase+"/skill-changes", ""); w.Code != 404 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// The same old text in the person's own folder does not take the Undo of the project's skill away: it takes none.
func TestSkillChangesSecondCopy(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter())
	answered(t, u.pressUse("f1"), 200, "used")
	u.put(u.homeFile(), useText)
	got := u.listed()
	if len(got) != 1 || !got[0].CanUndo {
		t.Fatalf("%+v", got)
	}
	answered(t, u.pressUndo(got[0].ID), 200, "can")
	if u.read() != useText {
		t.Fatalf("file %q", u.read())
	}
}

// As many are listed as are kept: each has its Undo button.
func TestSkillChangesListsAllThatAreKept(t *testing.T) {
	u := newUseRig(t)
	u.put(u.projectFile(), wantShort)
	for i := range store.MaxKeptChanges + 5 {
		c := store.SkillChange{ID: fmt.Sprintf("%016d", i), InstanceID: u.in.ID, FindingID: fmt.Sprintf("f%d", i), Skill: useSkill,
			Whose: "project", Place: "skills/release-notes", BeforeSHA: digestOf(useText), AfterSHA: digestOf(wantShort), Before: useText, At: u.now}
		if err := u.st.AddSkillChange(c); err != nil {
			t.Fatal(err)
		}
	}
	got := u.listed()
	if len(got) != store.MaxKeptChanges || got[0].FindingID != "f54" || got[49].FindingID != "f5" {
		t.Fatalf("%d rows: %+v", len(got), got)
	}
}

// Two copies of the old text again, after a change: neither has what CuliBox made of it, so they stay two files.
func TestUseWithTwoFilesOfTheOldTextAgain(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter())
	u.mustUse(shorter())
	u.put(u.projectFile(), useText)
	u.put(u.homeFile(), useText)
	answered(t, u.pressUse("f1"), 409, "twice")
	if got := u.listed(); len(got) != 1 || got[0].CanUndo || got[0].Why != skillTwiceWhy {
		t.Fatalf("%+v", got)
	}
	if u.read() != useText || len(u.changes()) != 1 {
		t.Fatalf("file %q", u.read())
	}
}

// pressedInside runs one of presses inside each of the next searches for a skill, in their order: before its file is
// read, or right after. A press's own search is none of these.
func (u *useRig) pressedInside(after bool, presses ...func() error) {
	find := u.e.FindSkill
	var (
		pressing atomic.Bool
		next     atomic.Int32
	)
	run := func(press func() error) {
		pressing.Store(true)
		defer pressing.Store(false)
		if err := press(); err != nil {
			u.t.Errorf("the press inside the search: %v", err)
		}
	}
	u.e.FindSkill = func(ctx context.Context, project, skill, whose string, accept []string) (SkillFile, error) {
		var press func() error
		if !pressing.Load() {
			if i := int(next.Add(1)) - 1; i < len(presses) {
				press = presses[i]
			}
		}
		if press != nil && !after {
			run(press)
		}
		file, err := find(ctx, project, skill, whose, accept)
		if press != nil && after {
			run(press)
		}
		return file, err
	}
}

// Each press inside a look makes it look again.
func TestSkillLooksWithTwoPressesInBetween(t *testing.T) {
	ship := finding("f4", useText, "- Send it.", "- Send it on Friday.")
	for name, after := range map[string]bool{"before the file is read": false, "after the file is read": true} {
		t.Run("findings, "+name, func(t *testing.T) {
			u := newUseRig(t)
			u.report(shorter(), longer())
			u.pressedInside(after, func() error { return u.use(shorter()) }, func() error { return u.use(longer()) })
			got := u.buttons()
			if got["f1"].State != "used" || got["f2"].State != "used" {
				t.Fatalf("f1 %+v, f2 %+v", got["f1"], got["f2"])
			}
		})
		t.Run("skill-changes, "+name, func(t *testing.T) {
			u := newUseRig(t)
			u.mustUse(shorter())
			u.pressedInside(after, func() error { return u.use(longer()) }, func() error { return u.use(ship) })
			got := u.listed()
			if len(got) != 3 || got[0].FindingID != "f4" || !got[0].CanUndo || got[1].Why != skillNewerWhy || got[2].Why != skillNewerWhy {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// A press that comes while the page's read looks at the skill: its write is CuliBox's own, not a change by someone else.
func TestSkillLooksWithAPressInBetween(t *testing.T) {
	for name, after := range map[string]bool{"before the file is read": false, "after the file is read": true} {
		t.Run("findings, "+name, func(t *testing.T) {
			u := newUseRig(t)
			u.report(shorter(), longer())
			u.pressedInside(after, func() error { return u.use(shorter()) })
			got := u.buttons()
			if got["f1"].State != "used" || got["f2"].State != "can" {
				t.Fatalf("f1 %+v, f2 %+v", got["f1"], got["f2"])
			}
		})
		t.Run("skill-changes, "+name, func(t *testing.T) {
			u := newUseRig(t)
			u.mustUse(shorter())
			u.pressedInside(after, func() error { return u.use(longer()) })
			got := u.listed()
			if len(got) != 2 || got[0].FindingID != "f2" || !got[0].CanUndo || got[1].CanUndo || got[1].Why != skillNewerWhy {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// A copy of the old text elsewhere makes the report's own file one of two. The one that CuliBox changed is told apart
// by then, and it is the one a press writes.
func TestUseWithACopyOfTheOldText(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter(), longer())
	u.mustUse(shorter())
	u.put(u.homeFile(), useText)
	got := u.buttons()
	if got["f1"].State != "used" || got["f2"].State != "can" {
		t.Fatalf("f1 %+v, f2 %+v", got["f1"], got["f2"])
	}
	answered(t, u.pressUse("f2"), 200, "used")
	if u.read() != wantBoth {
		t.Fatalf("file %q", u.read())
	}
	if b, err := os.ReadFile(u.homeFile()); err != nil || string(b) != useText {
		t.Fatalf("the copy: %q, %v", b, err)
	}
}

// A copy of the changed text where CuliBox changed nothing does not decide which of two files is meant.
func TestUseWithACopyOfTheChangedText(t *testing.T) {
	u := newUseRig(t)
	u.put(u.homeFile(), useText)
	if err := os.Remove(u.projectFile()); err != nil {
		t.Fatal(err)
	}
	first, second := shorter(), longer()
	first.Edit.Apply.Whose, second.Edit.Apply.Whose = "person", "person"
	u.report(first, second)
	u.mustUse(first)
	u.put(u.homeFile(), useText) // put back by hand
	account := filepath.Join(u.data, "accounts", "work", "claude", "skills", useSkill, "SKILL.md")
	u.put(account, wantShort)
	if b := u.button("f2"); b.State != "copy" || b.Why != skillTwiceWhy {
		t.Fatalf("%+v", b)
	}
	answered(t, u.pressUse("f2"), 409, "twice")
	if now, err := os.ReadFile(account); err != nil || string(now) != wantShort || len(u.changes()) != 1 {
		t.Fatalf("a press wrote: %q, %v", now, err)
	}
}

// The same two files before anything was changed stay two files.
func TestUseWithTwoFilesOfTheSameText(t *testing.T) {
	u := newUseRig(t)
	u.put(u.homeFile(), useText)
	u.report(shorter())
	if b := u.button("f1"); b.State != "copy" || b.Why != skillTwiceWhy {
		t.Fatalf("%+v", b)
	}
	answered(t, u.pressUse("f1"), 409, "twice")
	if u.read() != useText || len(u.changes()) != 0 {
		t.Fatalf("file %q", u.read())
	}
}

// hang makes the searches for a skill that hold reports as true wait, as a folder that stopped answering does, until the
// test ends. calls counts every search.
func (u *useRig) hang(hold func(call int) bool) (calls *atomic.Int32) {
	calls = &atomic.Int32{}
	release := make(chan struct{})
	find := u.e.FindSkill
	u.e.FindSkill = func(ctx context.Context, project, skill, whose string, accept []string) (SkillFile, error) {
		if hold(int(calls.Add(1))) {
			<-release
			return nil, errors.New("input/output error")
		}
		return find(ctx, project, skill, whose, accept)
	}
	u.t.Cleanup(func() {
		close(release)
		u.looksEnded()
	})
	return calls
}

// looksEnded waits for the looks that were left to themselves: their turns are free.
func (u *useRig) looksEnded() {
	u.e.looks.Range(func(_, turn any) bool {
		turn.(chan struct{}) <- struct{}{}
		<-turn.(chan struct{})
		return true
	})
}

// within runs a GET that must be answered in time, whatever the folder does.
func (u *useRig) within(limit time.Duration, path string) *httptest.ResponseRecorder {
	u.t.Helper()
	got := make(chan *httptest.ResponseRecorder, 1)
	start := time.Now()
	go func() { got <- u.call("GET", path, "") }()
	select {
	case w := <-got:
		u.t.Logf("%s answered after %v", path, time.Since(start).Round(10*time.Millisecond))
		return w
	case <-time.After(limit):
		u.t.Fatalf("%s was not answered within %v", path, limit)
		return nil
	}
}

func TestFindingsSayTheButtonOfAFolderThatDoesNotAnswer(t *testing.T) {
	u := newUseRig(t)
	bare := ReportFinding{ID: "f9", Group: "g", Title: "No edit", Options: []ReportOption{{ID: "later", Label: "Later"}}}
	u.report(shorter(), bare, longer())
	u.hang(func(int) bool { return true })
	w := u.within(5*time.Second, useBase+"/runs/"+u.run.ID+"/findings")
	var got struct {
		Findings []struct {
			ID  string     `json:"id"`
			Use *useButton `json:"use"`
		} `json:"findings"`
	}
	u.decode(w, &got)
	want := useButton{State: "copy", Why: "CuliBox could not look at the skill just now."}
	if len(got.Findings) != 3 || *got.Findings[0].Use != want || got.Findings[1].Use != nil || *got.Findings[2].Use != want {
		t.Fatalf("%s", w.Body)
	}
}

func TestSkillLooksDoNotPileUp(t *testing.T) {
	wait := skillLookWait
	skillLookWait = 300 * time.Millisecond
	t.Cleanup(func() { skillLookWait = wait })
	u := newUseRig(t)
	u.report(shorter())
	answered(t, u.pressUse("f1"), 200, "used")
	id := u.changes()[0].ID
	calls := u.hang(func(call int) bool { return call <= 2 })
	findings := useBase + "/runs/" + u.run.ID + "/findings"
	for range 3 {
		u.within(3*time.Second, findings)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d searches while one hangs", n)
	}
	// The list has a turn of its own.
	w := u.within(3*time.Second, useBase+"/skill-changes")
	if !strings.Contains(w.Body.String(), `"can_undo":false,"why":"CuliBox could not look at the skill just now."`) || calls.Load() != 2 {
		t.Fatalf("%d searches, %s", calls.Load(), w.Body)
	}
	// A look that hangs holds nothing that a press needs.
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- u.pressUndo(id) }()
	select {
	case w := <-done:
		answered(t, w, 200, "can")
	case <-time.After(5 * time.Second):
		t.Fatal("the press waited for the GET")
	}
}

// The trials of the edits count into the wait too: what is not told by then is not looked at.
func TestSkillLooksStopAtTheWait(t *testing.T) {
	wait := skillLookWait
	skillLookWait = 300 * time.Millisecond
	t.Cleanup(func() { skillLookWait = wait })
	u := newUseRig(t)
	other := finding("f8", useText, "- Send it.", "- Send it now.")
	other.Edit.Target, other.Edit.Apply.Skill = "other", "other"
	u.put(filepath.Join(u.folder, ".claude", "skills", "other", "SKILL.md"), useText)
	u.report(shorter(), other)
	find, calls := u.e.FindSkill, atomic.Int32{}
	u.e.FindSkill = func(ctx context.Context, project, skill, whose string, accept []string) (SkillFile, error) {
		calls.Add(1)
		f, err := find(context.WithoutCancel(ctx), project, skill, whose, accept)
		time.Sleep(600 * time.Millisecond)
		return f, err
	}
	got := u.buttons()
	if got["f1"].State != "copy" || got["f8"].State != "copy" {
		t.Fatalf("%+v %+v", got["f1"], got["f8"])
	}
	u.looksEnded()
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d searches after the answer went", n)
	}
}

// Neither an answer's words nor a log line hold a path or a word of the skill, whatever failed below.
func TestSkillRoutesNameNoPath(t *testing.T) {
	u := newUseRig(t)
	u.report(shorter())
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	find := u.e.FindSkill
	u.e.FindSkill = func(context.Context, string, string, string, []string) (SkillFile, error) {
		return nil, &fs.PathError{Op: "open", Path: u.projectFile(), Err: syscall.EIO}
	}
	said := answered(t, u.pressUse("f1"), 500, "failed")
	u.e.FindSkill = func(context.Context, string, string, string, []string) (SkillFile, error) {
		return nil, errors.New("the config " + u.folder + `/agents.json: "` + u.home + `" cannot be read`)
	}
	said += answered(t, u.pressUse("f1"), 500, "failed")
	said += u.call("GET", useBase+"/runs/"+u.run.ID+"/findings", "").Body.String()
	u.e.FindSkill = find
	heal := u.failStore("INSERT ON feedback")
	said += answered(t, u.pressUse("f1"), 500, "not_noted")
	heal()
	u.afterFind = func() { u.readOnlyFolder() }
	said += answered(t, u.pressUndo(u.changes()[0].ID), 500, "failed")
	if n := strings.Count(logged.String(), "\n"); n < 4 {
		t.Fatalf("%d lines logged: %s", n, &logged)
	}
	for _, no := range []string{u.folder, u.home, u.data, "Send it", "Read the log"} {
		if strings.Contains(logged.String(), no) || strings.Contains(said, no) {
			t.Errorf("%q is named:\n%s\n%s", no, &logged, said)
		}
	}
}

// One search serves every finding of a skill, so a file can be found by another finding's digest. A finding that was
// made from another file is "changed" all the same, as a press of it says.
func TestFindingsOfAnotherBase(t *testing.T) {
	u := newUseRig(t)
	stale := finding("f2", useText+"- An older line.\n", "- Read the log.", "- Read the whole log.")
	u.report(shorter(), stale)
	got := u.buttons()
	if got["f1"].State != "can" || got["f2"].State != "changed" {
		t.Fatalf("f1 %+v, f2 %+v", got["f1"], got["f2"])
	}
	answered(t, u.pressUse("f2"), 409, "changed")
}

// An undone change is not listed, also when the same words were written again. A change is undone where it was made: the
// same bytes at another place are not its file.
func TestSkillChangesUndoneAndMoved(t *testing.T) {
	u := newUseRig(t)
	u.put(u.homeFile(), useText)
	if err := os.Remove(u.projectFile()); err != nil {
		t.Fatal(err)
	}
	f := shorter()
	f.Edit.Apply.Whose = "person"
	u.report(f)
	answered(t, u.pressUse("f1"), 200, "used")
	answered(t, u.pressUndo(u.changes()[0].ID), 200, "can")
	answered(t, u.pressUse("f1"), 200, "used")
	if got := u.listed(); len(got) != 1 || !got[0].CanUndo {
		t.Fatalf("after use, undo, use: %+v", got)
	}
	u.put(u.homeFile(), useText+"- By hand.\n")
	u.put(filepath.Join(u.data, "accounts", "work", "claude", "skills", useSkill, "SKILL.md"), wantShort)
	got := u.listed()
	if len(got) != 1 || got[0].CanUndo || got[0].Why != "The skill changed since." {
		t.Fatalf("at another place: %+v", got)
	}
	answered(t, u.pressUndo(got[0].ID), 409, "changed")
}

// An answer with nothing to look for waits for no one, also while a look hangs.
func TestSkillLooksWithNothingToLookFor(t *testing.T) {
	wait := skillLookWait
	skillLookWait = 2 * time.Second
	t.Cleanup(func() { skillLookWait = wait })
	u := newUseRig(t)
	u.report(shorter())
	u.hang(func(int) bool { return true })
	findings := useBase + "/runs/" + u.run.ID + "/findings"
	u.within(5*time.Second, findings) // and a look is left behind
	noApply := shorter()
	noApply.Edit.Apply = nil
	u.report(noApply)
	u.within(time.Second, findings)
}

// An error of the system names its paths in fields of its own: a log line takes the operation and what went wrong, as a
// pattern cannot tell where a path with a space ends.
func TestNoPathsOfSystemErrors(t *testing.T) {
	const from, to = "/home/u/My Work/one two/SKILL.md", "/home/u/My Work/three four"
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"a path":    {&fs.PathError{Op: "openat", Path: from, Err: syscall.EIO}, "openat: input/output error"},
		"two paths": {&os.LinkError{Op: "renameat", Old: from, New: to, Err: syscall.ENOSPC}, "renameat: no space left on device"},
		"a call":    {os.NewSyscallError("fstatfs", syscall.EACCES), "fstatfs: permission denied"},
		"wrapped": {fmt.Errorf("read %s: %w", from, &fs.PathError{Op: "open", Path: from, Err: syscall.EIO}),
			"open: input/output error"},
		"one in one": {&fs.PathError{Op: "read", Path: from, Err: &fs.PathError{Op: "open", Path: to, Err: syscall.EIO}},
			"read: open: input/output error"},
		"other words": {errors.New(`the config "/etc/culibox/a.json" cannot be read`), `the config "<path>" cannot be read`},
	} {
		if got := noPaths(c.err); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/findings"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
)

// The model: random presses, stops, failures and changes of the file by others, over the suggestions of one skill
// (modelSuggestions), on the real store and a fake file. After every step it checks
// what must hold whatever came before. A fixed seed, so a failure repeats.
const (
	modelSequences = 60
	modelSteps     = 25
)

var errProbe = errors.New("probe: the write was reached")

const modelText = twoLines

// modelSuggestions are made from modelText: f1 rewrites a line and f3 takes its words out again; f2 rewrites another and
// brings f1's old word back; f4 swaps two lines; f5 makes words that then stand twice; f6 writes over one of them; a1
// and a2 share an anchor and add below it; in changes a word inside a line; del takes a line out, and back brings it.
func modelSuggestions() []ReportFinding {
	one := func(id, old, words string) ReportFinding { return finding(id, modelText, old, words) }
	const read, short = "- Read the log.", "- Write it short."
	list := []ReportFinding{shorter(), one("f2", read, "- Read the short log."), back(), swapped(),
		one("f5", short, "- Send it."), one("f6", read+"\n- Send it.", read+"\n- Check it."),
		one("a1", read, read+"\n- Name the version."), one("a2", read, read+"\n- Skip merge commits."),
		one("in", "short", "in five lines"), one("del", "- Ship it.\n", ""),
		one("back", "- Tag it.\n", "- Tag it.\n- Ship it.\n")}
	list[2].ID = "f3"
	list[3].ID = "f4"
	for _, f := range list {
		f.Edit.Apply.Base = digestOf(modelText)
	}
	return list
}

// modelAdded are, by suggestion, the words it puts in and how often they then stand: the model's own truth of what a
// suggestion called used must show.
var modelAdded = map[string]struct {
	words string
	times int
}{
	"f1": {"- Write five lines at most.", 1}, "f2": {"- Read the short log.", 1}, "f3": {"- Write it short.", 1},
	"f4": {"- Ship it.", 1}, "f5": {"- Send it.", 2}, "f6": {"- Check it.", 1}, "a1": {"- Name the version.", 1},
	"a2": {"- Skip merge commits.", 1}, "in": {"in five lines", 1}, "back": {"- Ship it.", 1},
}

// model is the fake file, the faults that are armed and what was written.
type model struct {
	*useRig
	rnd  *rand.Rand
	file string
	// texts are the file's texts so far, by digest: any of them can come back.
	texts map[string]string
	seen  []string
	// fault is what the next Replace does: "fail", "stop before", "stop after", "probe" or "".
	fault string
	// pressed is the suggestion of the use under way, "" for an Undo.
	pressed string
	// check is asked of every text that is about to be written.
	check func(old, text string)
	// has are, by a text's digest, the suggestions that presses put on the way to it. The first way to a text stays: a
	// text that comes back is what it was, and one that no press made (by hand) has none.
	has map[string]map[string]bool
	// written are the writes of uses, as [before, after] digests: each has a row.
	written map[[2]string]bool
	log     []string
	counts  map[string]int
}

type modelFile struct {
	m    *model
	text string
}

func (f modelFile) Text() string        { return f.text }
func (f modelFile) SHA() string         { return skillSHA(f.text) }
func (f modelFile) Place() string       { return "~/code/shop/.claude/skills/release-notes" }
func (f modelFile) Close() error        { return nil }
func (f modelFile) Writes(string) error { return nil }
func (f modelFile) PathSHA() string     { return skillSHA(f.Place()) }
func (f modelFile) Replace(text string) (string, error) {
	m := f.m
	switch m.fault {
	case "probe":
		return "", errProbe
	case "fail":
		return "", errors.New("disk full")
	case "stop before":
		panic(killed{})
	}
	if m.file != f.text {
		return "", ErrSkillChanged
	}
	m.check(f.text, text)
	if m.pressed != "" && m.has[skillSHA(text)] == nil {
		on := map[string]bool{m.pressed: true}
		maps.Copy(on, m.has[skillSHA(f.text)])
		m.has[skillSHA(text)] = on
	}
	m.set(text)
	m.counts["writes"]++
	if m.fault == "stop after" {
		panic(killed{})
	}
	return skillSHA(text), nil
}

func (m *model) set(text string) {
	m.file = text
	if m.has[skillSHA(text)] == nil {
		m.has[skillSHA(text)] = map[string]bool{}
	}
	if _, ok := m.texts[skillSHA(text)]; !ok {
		m.texts[skillSHA(text)] = text
		m.seen = append(m.seen, text)
	}
}

// killingAudit stops the server right after the row of a write is in the audit log.
type killingAudit struct {
	*fakeCredRec
	armed bool
}

func (a *killingAudit) RecordCred(e broker.CredEvent) error {
	err := a.fakeCredRec.RecordCred(e)
	if a.armed && e.Action != skillFailedAction {
		panic(killed{})
	}
	return err
}

// press runs f and says whether a kill came.
func press(f func() error) (err error, stopped bool) {
	defer func() {
		if r := recover(); r != nil {
			if r != (killed{}) {
				panic(r)
			}
			stopped = true
		}
	}()
	return f(), false
}

func TestSkillUseModel(t *testing.T) {
	u := newUseRig(t)
	audit := &killingAudit{fakeCredRec: u.rec}
	u.e.Audit = audit
	db, err := sql.Open("sqlite", "file:"+filepath.Join(u.data, "apps", "apps.db")+"?_pragma=busy_timeout(5000)&_pragma=synchronous(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string) {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	m := &model{useRig: u, rnd: rand.New(rand.NewPCG(1, 2)), counts: map[string]int{}}
	u.e.FindSkill = func(_ context.Context, _, _, _ string, accept []string) (SkillFile, error) {
		if !slices.Contains(accept, skillSHA(m.file)) {
			return nil, ErrSkillChanged
		}
		return modelFile{m, m.file}, nil
	}
	// The store's writes that a full disk can refuse, one at a time.
	broken := []string{"INSERT ON skill_changes", "DELETE ON skill_changes", "UPDATE OF undone_at ON skill_changes",
		"INSERT ON feedback", "UPDATE OF kept ON runs"}

	for seq := range modelSequences {
		exec(`DELETE FROM skill_changes`)
		exec(`DELETE FROM feedback`)
		m.texts, m.seen, m.written, m.log = map[string]string{}, nil, map[[2]string]bool{}, nil
		m.has = map[string]map[string]bool{}
		m.set(modelText)
		suggestions := modelSuggestions()
		for step := range modelSteps {
			m.fault, audit.armed = "", false
			trigger := ""
			// fault arms what can go wrong with the next press.
			fault := func() {
				switch n := m.rnd.IntN(20); {
				case n < 2:
					m.fault = "fail"
				case n < 3:
					m.fault = "stop before"
				case n < 4:
					m.fault = "stop after"
				case n < 5:
					audit.armed = true
				case n < 8:
					trigger = broken[m.rnd.IntN(len(broken))]
					exec(`CREATE TRIGGER model BEFORE ` + trigger + ` BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`)
				}
			}
			m.pressed = ""
			before, rows := m.file, m.rows()
			// again is a change whose Undo wrote and was not noted, to be pressed once more.
			again := ""
			fail := func(format string, args ...any) {
				t.Helper()
				t.Fatalf("sequence %d step %d: %s\nsteps:\n  %s\nrows (newest first):\n%s", seq, step, fmt.Sprintf(format, args...),
					strings.Join(m.log, "\n  "), m.table())
			}
			say := func(what string) {
				m.log = append(m.log, fmt.Sprintf("%d %s fault=%q audit=%v store=%q file %s",
					step, what, m.fault, audit.armed, trigger, digest6(m.file)))
			}
			switch n := m.rnd.IntN(20); {
			case n < 8:
				i := m.rnd.IntN(len(suggestions))
				f := suggestions[i]
				fault()
				say("use " + f.ID)
				m.pressed = f.ID
				m.check = func(old, text string) {
					if m.has[skillSHA(old)][f.ID] {
						fail("a use of %s writes its words a second time", f.ID)
					}
					if want, err := findings.ApplyEdit(old, f.Edit.Changes); err != nil || text != want {
						fail("a use wrote another text than the clicked words make")
					}
					m.written[[2]string{skillSHA(old), skillSHA(text)}] = true
				}
				err, stopped := press(func() error { return u.use(f) })
				m.pressed = ""
				m.outcome("use", err, stopped)
				if !stopped && err == nil && !m.holds(f) {
					fail("a use of %s answered done and its words are not in the file", f.ID)
				}
				switch {
				case stopped, errors.Is(err, ErrSkillNotNoted):
				case err != nil:
					if m.file != before || !slices.Equal(m.rows(), rows) {
						fail("a use that answered %v changed the file or the rows", err)
					}
				default:
					if u.answer(f.ID).Answer != "used" {
						fail("a use answered done and the answer is %q", u.answer(f.ID).Answer)
					}
				}
			case n < 14:
				all := u.changes()
				if len(all) == 0 {
					continue
				}
				c, err := u.st.SkillChange(u.in.ID, all[m.rnd.IntN(len(all))].ID)
				if err != nil {
					fail("read: %v", err)
				}
				fault()
				say("undo " + m.name(c))
				m.check = func(old, text string) {
					if skillSHA(old) != c.AfterSHA || skillSHA(text) != c.BeforeSHA || !c.UndoneAt.IsZero() {
						fail("an Undo wrote over %s the text %s", digest6(old), digest6(text))
					}
				}
				err, stopped := press(func() error { return u.undo(c.ID) })
				m.outcome("undo", err, stopped)
				// No Undo is done under a newer change: one that left the file as it was when the button was pressed. An Undo
				// that was stopped after its write is the exception, as the old words are then its own.
				if !stopped && err == nil && c.UndoneAt.IsZero() && !(c.Undoing && skillSHA(before) == c.BeforeSHA) {
					for _, r := range all[:slices.IndexFunc(all, func(r store.SkillChange) bool { return r.ID == c.ID })] {
						if r.UndoneAt.IsZero() && r.AfterSHA == skillSHA(before) {
							fail("an Undo of %s was done under the newer change %s", m.name(c), m.name(r))
						}
					}
				}
				if (stopped || errors.Is(err, ErrSkillNotNoted)) && m.file != before && m.rnd.IntN(2) == 0 {
					again = c.ID
				}
				switch {
				case stopped:
				case errors.Is(err, ErrSkillNotNoted):
					if skillSHA(m.file) != c.BeforeSHA {
						fail("not noted, and the file does not hold the old words")
					}
				case err != nil:
					if m.file != before || !slices.Equal(m.rows(), rows) {
						fail("an Undo that answered %v changed the file or the rows", err)
					}
				case !c.UndoneAt.IsZero():
					if m.file != before || !slices.Equal(m.rows(), rows) {
						fail("an Undo of an undone change did something")
					}
				default:
					now, err := u.st.SkillChange(u.in.ID, c.ID)
					if err != nil || now.UndoneAt.IsZero() || skillSHA(m.file) != c.BeforeSHA || u.answer(c.FindingID).Answer != "later" {
						fail("an Undo answered done: file %s, change %v %v, answer %q", digest6(m.file), now.UndoneAt, err, u.answer(c.FindingID).Answer)
					}
				}
			case n < 16:
				m.set(m.file + fmt.Sprintf("- By hand %d.%d.\n", seq, step))
				say("edit by hand")
			case n < 19:
				m.set(m.seen[m.rnd.IntN(len(m.seen))])
				say("an older file comes back")
			default:
				i := m.rnd.IntN(len(suggestions))
				// Not the swap: made anew from a swapped file, it asks for the two lines to be swapped back.
				if suggestions[i].ID == "f4" {
					continue
				}
				suggestions[i].Edit.Apply.Base = skillSHA(m.file)
				say("a new report has " + suggestions[i].ID)
			}
			if trigger != "" {
				exec(`DROP TRIGGER model`)
			}
			m.fault, audit.armed = "", false
			if again != "" {
				m.check = func(string, string) { fail("an Undo pressed again wrote the file") }
				if err := u.undo(again); err != nil {
					fail("an Undo that was stopped after its write answers %v", err)
				}
				m.counts["pressed again"]++
			}
			m.invariants(suggestions, fail)
		}
	}
	t.Logf("%v", m.counts)
	for what, least := range map[string]int{"writes": 100, "undo done": 40, "undo newer": 3, "use done": 100, "probed": 200,
		"pressed again": 3} {
		if m.counts[what] < least {
			t.Errorf("the model reached %q %d times, want %d", what, m.counts[what], least)
		}
	}
}

// holds reports that f's words are in the file. A removal has none: its line is gone. A swap's lines are there either
// way, so their order says.
func (m *model) holds(f ReportFinding) bool {
	switch f.ID {
	case "del":
		return !strings.Contains(m.file, "- Ship it.")
	case "f4":
		ship, tag := strings.Index(m.file, "- Ship it."), strings.Index(m.file, "- Tag it.")
		return ship >= 0 && ship < tag
	}
	want := modelAdded[f.ID]
	return strings.Count(m.file, want.words) >= want.times
}

// invariants hold after every step.
func (m *model) invariants(suggestions []ReportFinding, fail func(string, ...any)) {
	all := m.changes()
	// What the page calls used is in the file, and it offers to write nothing that a press put on the way to the file. A
	// press and the page ask the same (tryEdit), of a file that is accepted for them.
	for _, f := range suggestions {
		rows, err := m.e.skillChanges(m.in.ID, useSkill, "project")
		if err != nil {
			fail("read: %v", err)
		}
		if !slices.Contains(acceptedSkill(rows, f.Edit.Apply.Base), skillSHA(m.file)) {
			continue
		}
		by, _, err := m.e.tryEdit(rows, modelFile{m, m.file}, f, skillLooks{})
		if by != nil && (err != nil || !m.holds(f)) {
			fail("%s is called used and its words are not in the file (%v)", f.ID, err)
		}
		if by == nil && err == nil {
			m.counts["can"]++
			if m.has[skillSHA(m.file)][f.ID] {
				fail("%s is offered and it is in the file's way already", f.ID)
			}
		}
	}
	// No write loses its row: an old copy goes only with an Undo.
	for w := range m.written {
		if !slices.ContainsFunc(all, func(c store.SkillChange) bool { return c.BeforeSHA == w[0] && c.AfterSHA == w[1] }) {
			fail("the write %s to %s has no row left", w[0][:6], w[1][:6])
		}
	}
	for _, c := range all {
		if !c.UndoneAt.IsZero() {
			continue
		}
		full, err := m.st.SkillChange(m.in.ID, c.ID)
		if err != nil || skillSHA(full.Before) != c.BeforeSHA {
			fail("the old copy of %s is not its text: %v", m.name(c), err)
		}
	}
	// The newest standing change that made the file as it is can be undone.
	i := slices.IndexFunc(all, func(c store.SkillChange) bool { return c.UndoneAt.IsZero() && c.AfterSHA == skillSHA(m.file) })
	if i < 0 {
		return
	}
	// The probe's write fails, which takes the mark of a stopped Undo away: put it back.
	marked := ""
	if j := slices.IndexFunc(all, func(c store.SkillChange) bool { return c.Undoing }); j >= 0 {
		marked = all[j].ID
	}
	m.fault = "probe"
	err := m.undo(all[i].ID)
	m.fault = ""
	if err := m.st.SetUndoing(m.in.ID, marked); err != nil {
		fail("mark: %v", err)
	}
	m.counts["probed"]++
	if !errors.Is(err, errProbe) {
		fail("%s made the file as it is, with nothing newer on it, and its Undo answers %v", m.name(all[i]), err)
	}
}

func (m *model) outcome(what string, err error, stopped bool) {
	switch {
	case stopped:
		m.counts[what+" stopped"]++
	case err == nil:
		m.counts[what+" done"]++
	case errors.Is(err, ErrSkillNewerChange):
		m.counts[what+" newer"]++
	case errors.Is(err, ErrSkillNotNoted):
		m.counts[what+" not noted"]++
	default:
		m.counts[what+" refused"]++
	}
}

// rows are the changes and which of them are undone, to tell a refused press by.
func (m *model) rows() (out []string) {
	for _, c := range m.changes() {
		out = append(out, fmt.Sprint(c.ID, " ", c.UndoneAt.IsZero()))
	}
	return out
}

func digest6(text string) string { return skillSHA(text)[:6] }

func (m *model) name(c store.SkillChange) string {
	return fmt.Sprintf("%s %s>%s", c.FindingID, c.BeforeSHA[:6], c.AfterSHA[:6])
}

func (m *model) table() (out string) {
	for _, c := range m.changes() {
		out += fmt.Sprintf("  %s undone=%v\n", m.name(c), !c.UndoneAt.IsZero())
	}
	return out
}

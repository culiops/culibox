package web

// The one write CuliBox makes to a skill: the words of a suggestion, on the
// person's click, and their taking back. Agents on this machine obey that file,
// so: no write without a click, none without an audit row before it, the old
// file is stored before it is replaced, and nothing is called done that is not.
//
// A stop, a full disk or a failing store can come between any two of the steps.
// So a stored change says only that a write was about to be made. Whether it is
// in the skill is told from the digest of the file, never from the row.
//
// No word of a skill is in an error, a log line or an audit row.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/findings"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
)

// SkillFile is a skill's file as FindSkill found it, held open for one Replace.
type SkillFile interface {
	Text() string  // its bytes
	SHA() string   // their SHA-256, in hex
	Place() string // where it is, as a person is shown it
	// Replace puts text in the file's place, whole or not at all, and returns its digest. Errors as FindSkill's.
	Replace(text string) (sha string, err error)
	Close() error
}

// What a press can be refused with. Every other error says nothing of the skill: it could not be told, or not be
// written, and is neither a change of the file nor a success.
var (
	ErrSkillChanged     = errors.New("the skill changed since")
	ErrSkillTwice       = errors.New("the skill is in two places with the same text")
	ErrSkillCopyOnly    = errors.New("CuliBox does not write this skill")
	ErrSkillNewerChange = errors.New("undo the newer change first")
	// ErrSkillNotNoted: the file holds what the press asked for, and the store did not take the whole record of it.
	// The same press again completes it.
	ErrSkillNotNoted = errors.New("the skill is written, but CuliBox could not note it")
)

var (
	errSkillRun   = errors.New("this run's findings cannot be used")
	errSkillAudit = errors.New("the audit log could not be written, so the skill was left as it was")
	errSkillCopy  = errors.New("the stored old copy of the skill is not the one that was taken, so it was not written")
)

const (
	skillWriteAction  = "app_skill_write"
	skillUndoAction   = "app_skill_undo"
	skillFailedAction = "app_skill_failed"

	// skillOfProject is findings.Apply.Whose of a skill in the project's folder.
	skillOfProject = "project"

	answerUsed  = "used"
	answerLater = "later"

	// maxSkillDetail is what an audit detail holds (broker.RecordCred).
	maxSkillDetail = 200
)

// useEdit writes the finding's words into the skill it names. f is a finding of run's own report, read by CuliBox,
// never one a browser sent. nil: the words are in the skill and the answer is stored, whether by this press or by an
// earlier one.
//
// The order is the point: picked, found, the text made, the audit row, the change with the old copy, the write, the
// answer.
func (e *AppsEngine) useEdit(ctx context.Context, in store.Instance, run store.Run, f ReportFinding) error {
	if f.Edit == nil || f.Edit.Apply == nil {
		return ErrSkillCopyOnly
	}
	to := *f.Edit.Apply
	if run.InstanceID != in.ID || run.State == store.StateRunning {
		return errSkillRun
	}
	unlock, err := e.lockSkillWrites(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	// As stored now: the app can have been deleted, or other skills picked, while this press waited.
	if in, err = e.Store.GetInstance(in.ID); err != nil {
		return err
	}
	if picked, err := pickedSkill(in, to.Skill); err != nil {
		return err
	} else if !picked {
		return ErrSkillCopyOnly
	}
	rows, err := e.skillChanges(in.ID, to.Skill, to.Whose)
	if err != nil {
		return err
	}
	file, err := e.findToWrite(ctx, in, to.Skill, to.Whose, acceptedSkill(rows, to.Base))
	if err != nil {
		return err
	}
	defer file.Close()
	sha := file.SHA()
	written := changesIn(rows, sha)
	by, text, err := e.tryEdit(rows, file, f)
	if err != nil {
		return err
	}
	// A second press: these very words are in the file by an earlier one.
	if by != nil {
		e.dropRepeats(rows, written, *by)
		return noted(e.answerSkill(in.ID, run.ID, f.ID, f.Group, answerUsed, true))
	}
	c := store.SkillChange{ID: newSkillChangeID(), InstanceID: in.ID, RunID: run.ID, FindingID: f.ID, Group: f.Group,
		Skill: to.Skill, Whose: to.Whose, Place: file.Place(), BeforeSHA: sha, AfterSHA: skillSHA(text), Actor: appsActor,
		Before: file.Text(), At: e.now()}
	if err := e.skillRow(in, skillWriteAction, c, c.BeforeSHA, c.AfterSHA, ""); err != nil {
		return err
	}
	if err := e.Store.AddSkillChange(c); err != nil {
		e.skillWriteFailed(in, c, c.BeforeSHA, c.AfterSHA)
		return err
	}
	if _, err := file.Replace(text); err != nil {
		e.dropSkillChange(in.ID, c.ID)
		e.skillWriteFailed(in, c, c.BeforeSHA, c.AfterSHA)
		return err
	}
	e.dropRepeats(rows, written, c)
	if err := e.Store.TrimSkillChanges(in.ID); err != nil {
		log.Printf("apps: old changes of skills were not trimmed: %v", err)
	}
	return noted(e.answerSkill(in.ID, run.ID, f.ID, f.Group, answerUsed, false))
}

// undoEdit puts back the file as it was before the change. It writes only the file that the change made, at its place;
// when that holds the old words already, the change is marked undone with no write. While a newer change left the file
// as it is, that one is undone first. A change that is undone already is left as it is. store.ErrNotFound: the app has
// no such change.
func (e *AppsEngine) undoEdit(ctx context.Context, in store.Instance, changeID string) error {
	unlock, err := e.lockSkillWrites(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if in, err = e.Store.GetInstance(in.ID); err != nil {
		return err
	}
	c, err := e.Store.SkillChange(in.ID, changeID)
	if err != nil || !c.UndoneAt.IsZero() {
		return err
	}
	rows, err := e.skillChanges(in.ID, c.Skill, c.Whose)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(rows, func(r store.SkillChange) bool { return r.ID == c.ID })
	if at < 0 {
		return store.ErrNotFound // the app was deleted meanwhile
	}
	newer := rows[:at]
	// The file the change made, or one a newer change made of it, which is told apart below.
	accept := []string{c.AfterSHA}
	for _, r := range newer {
		accept = append(accept, r.AfterSHA)
	}
	file, err := e.findChanged(ctx, in, c, accept)
	if errors.Is(err, ErrSkillChanged) {
		// The old words may be there already: an Undo that was stopped after its write, or the person's own hand.
		file, err = e.findChanged(ctx, in, c, []string{c.BeforeSHA})
	}
	if err != nil {
		return err
	}
	defer file.Close()
	switch sha := file.SHA(); {
	case underNewer(newer, c, sha):
		return ErrSkillNewerChange
	case sha == c.AfterSHA:
		return e.restoreSkill(in, c, file)
	case sha == c.BeforeSHA:
		return e.noteUndone(in, c)
	}
	return ErrSkillChanged
}

// findChanged is findToWrite for the file that c was made to: one at another place is ErrSkillChanged.
func (e *AppsEngine) findChanged(ctx context.Context, in store.Instance, c store.SkillChange, accept []string) (SkillFile, error) {
	file, err := e.findToWrite(ctx, in, c.Skill, c.Whose, accept)
	if err == nil && file.Place() != c.Place {
		file.Close()
		return nil, ErrSkillChanged
	}
	return file, err
}

// underNewer reports that one of newer, the changes of c's skill made after it, left a file with the digest sha where
// c's is: that one is undone first, else c would be marked, or written over, under it. Not when sha is what c's own
// Undo wrote and could not note.
func underNewer(newer []store.SkillChange, c store.SkillChange, sha string) bool {
	if c.Undoing && sha == c.BeforeSHA {
		return false
	}
	return slices.ContainsFunc(newer, func(r store.SkillChange) bool { return r.AfterSHA == sha && r.Place == c.Place })
}

// restoreSkill writes c's old copy over file, which is as the change made it.
func (e *AppsEngine) restoreSkill(in store.Instance, c store.SkillChange, file SkillFile) error {
	if skillSHA(c.Before) != c.BeforeSHA {
		return errSkillCopy
	}
	if err := e.skillRow(in, skillUndoAction, c, c.AfterSHA, c.BeforeSHA, ""); err != nil {
		return err
	}
	// Marked until the change is undone: the old words are then this Undo's own, whatever newer change made them once.
	if err := e.Store.SetUndoing(in.ID, c.ID); err != nil {
		e.skillWriteFailed(in, c, c.AfterSHA, c.BeforeSHA)
		return err
	}
	if _, err := file.Replace(c.Before); err != nil {
		if uerr := e.Store.SetUndoing(in.ID, ""); uerr != nil {
			log.Printf("apps: the mark of an Undo that did not write could not be removed: %v", uerr)
		}
		e.skillWriteFailed(in, c, c.AfterSHA, c.BeforeSHA)
		return err
	}
	return e.noteUndone(in, c)
}

// noteUndone records that c's words are out of the skill. The answer first: a change that is marked undone is not
// looked at again, and would keep its old copy no longer.
func (e *AppsEngine) noteUndone(in store.Instance, c store.SkillChange) error {
	if err := e.answerSkill(in.ID, c.RunID, c.FindingID, c.Group, answerLater, false); err != nil {
		return noted(err)
	}
	return noted(e.Store.MarkUndone(in.ID, c.ID, e.now()))
}

// noted is err of the store after the file is as the press asked: it must not read as "nothing was changed".
func noted(err error) error {
	if err == nil {
		return nil
	}
	log.Printf("apps: a change of a skill could not be noted: %v", err)
	return ErrSkillNotNoted
}

// answerSkill stores the person's answer about a finding as the feedback route does, and keeps its run. unlessSame:
// an answer that is the same already stands, with its time.
func (e *AppsEngine) answerSkill(instanceID, runID, findingID, group, answer string, unlessSame bool) error {
	same := false
	if unlessSame {
		list, err := e.Store.FeedbackFor(instanceID, feedbackLimit)
		if err != nil {
			return err
		}
		same = slices.ContainsFunc(list, func(f store.Feedback) bool { return f.FindingID == findingID && f.Answer == answer })
	}
	if !same {
		err := e.Store.SetFeedback(store.Feedback{InstanceID: instanceID, RunID: runID, FindingID: findingID, Group: group,
			Answer: answer, Actor: appsActor, At: e.now().UTC().Truncate(time.Second)})
		if err != nil {
			return err
		}
	}
	// A run that is gone by now has no report to keep.
	if err := e.Store.KeepRun(instanceID, runID, store.MaxKeptRuns); !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

// lockSkillWrites lets one press at a time through, from its first look at the file to its stored answer: each write
// makes new digests that the next press accepts, so a lock around the write alone would not do. The wait ends with
// ctx.
func (e *AppsEngine) lockSkillWrites(ctx context.Context) (unlock func(), err error) {
	e.skillWriteOnce.Do(func() { e.skillWrite = make(chan struct{}, 1) })
	select {
	case e.skillWrite <- struct{}{}:
		return func() { <-e.skillWrite }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// pickedSkill reports whether the person picked skill for in's app to watch: in a setting that a source the person
// turned on reads past runs by, as the confirmed manifest has it.
func pickedSkill(in store.Instance, skill string) (bool, error) {
	m, err := apps.ConfirmedManifest(in)
	if err != nil {
		return false, err
	}
	var on []string
	if err := json.Unmarshal([]byte(in.SourcesOn), &on); err != nil {
		return false, err
	}
	for _, source := range on {
		need := m.Sources[source].SkillRuns
		if need == nil {
			continue
		}
		names, err := runner.StoredSkills(in.Params, need.Param)
		if err != nil {
			return false, err
		}
		if slices.Contains(names, skill) {
			return true, nil
		}
	}
	return false, nil
}

// findToWrite is FindSkill for a file that is to be written. A project's skill is written only while the project is as
// the person confirmed it, its folder with it: asked before and after the search, as the config can change between.
func (e *AppsEngine) findToWrite(ctx context.Context, in store.Instance, skill, whose string, accept []string) (SkillFile, error) {
	held := func() error {
		if whose != skillOfProject {
			return nil
		}
		m, err := apps.ConfirmedManifest(in)
		if err != nil {
			return err
		}
		p, err := e.project(in.Project)
		if err != nil {
			return err
		}
		// The folder is stored in the needs hash alone, so "the same needs" is what can be asked.
		if _, same, err := apps.LiveNeeds(m, p, in); err != nil {
			return err
		} else if !same {
			return ErrSkillCopyOnly
		}
		return nil
	}
	if e.FindSkill == nil {
		return nil, ErrSkillCopyOnly
	}
	if err := held(); err != nil {
		return nil, err
	}
	file, err := e.FindSkill(ctx, in.Project, skill, whose, accept)
	if err != nil {
		return nil, err
	}
	if err := held(); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// skillChanges are the changes of one skill of one owner that were not undone, newest first.
func (e *AppsEngine) skillChanges(instanceID, skill, whose string) ([]store.SkillChange, error) {
	all, err := e.Store.SkillChanges(instanceID)
	return slices.DeleteFunc(all, func(c store.SkillChange) bool {
		return c.Skill != skill || c.Whose != whose || !c.UndoneAt.IsZero()
	}), err
}

// acceptedSkill is the digests that a skill's file may have for words made from base: base, and what the changes in
// rows (skillChanges) made of it.
func acceptedSkill(rows []store.SkillChange, base string) []string {
	accept := []string{base}
	for _, r := range slices.Backward(rows) {
		if slices.Contains(accept, r.BeforeSHA) {
			accept = append(accept, r.AfterSHA)
		}
	}
	return accept
}

// tryEdit is what a press of f comes to on file, a skill with the changes rows (skillChanges): by is the change by
// which f's words are in the file already; else text is the file with them written in; else err says why they cannot be.
func (e *AppsEngine) tryEdit(rows []store.SkillChange, file SkillFile, f ReportFinding) (by *store.SkillChange, text string, err error) {
	sha := file.SHA()
	text, unfit := findings.ApplyEdit(file.Text(), f.Edit.Changes)
	// The file as a write of these words left it holds them, though changes that swap words would fit it again. Under
	// later writes they are in it only when each new words are there and the edit does not fit.
	held := unfit != nil && holdsNew(file.Text(), f.Edit.Changes)
	in := wordsIn(rows, sha)
	for i, r := range rows {
		if r.FindingID != f.ID || !in[r.ID] || r.Place != file.Place() || r.AfterSHA != sha && !held {
			continue
		}
		if same, err := e.wroteWords(r, f.Edit.Changes); err != nil {
			return nil, "", err
		} else if same {
			return &rows[i], "", nil
		}
	}
	if unfit != nil {
		return nil, "", e.wordsDoNotFit(rows, sha, f.Edit.Apply.Base, f.Edit.Changes)
	}
	return nil, text, nil
}

// holdsNew reports that the new words of every change are in text: a later write can have written over them.
func holdsNew(text string, changes []findings.Change) bool {
	return !slices.ContainsFunc(changes, func(c findings.Change) bool { return !strings.Contains(text, c.New) })
}

// wordsIn is changesIn without the changes that were taken back since: on the way from the file down to such a change,
// the file it was made from is passed again.
func wordsIn(rows []store.SkillChange, sha string) map[string]bool {
	in, passed := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		if r.AfterSHA == sha {
			passed[sha] = true
			if !passed[r.BeforeSHA] {
				in[r.ID] = true
			}
			sha = r.BeforeSHA
		}
	}
	return in
}

// changesIn is the ids of the changes in rows (skillChanges) that led to a file with the digest sha, those that were
// taken back since among them (wordsIn leaves them out).
func changesIn(rows []store.SkillChange, sha string) map[string]bool {
	in := map[string]bool{}
	for _, r := range rows {
		if r.AfterSHA == sha {
			in[r.ID], sha = true, r.BeforeSHA
		}
	}
	return in
}

// wordsDoNotFit says why changes cannot be made in the file with the digest sha, one that is base or was made from it
// by the changes in rows: CuliBox never writes them (copy only), or an earlier write took their old words away.
func (e *AppsEngine) wordsDoNotFit(rows []store.SkillChange, sha, base string, changes []findings.Change) error {
	if sha == base {
		return ErrSkillCopyOnly
	}
	// The report's own file is the old copy of the first write made from it.
	if i := slices.IndexFunc(rows, func(r store.SkillChange) bool { return r.BeforeSHA == base }); i >= 0 {
		first, err := e.Store.SkillChange(rows[i].InstanceID, rows[i].ID)
		if err != nil {
			return err
		}
		if _, err := findings.ApplyEdit(first.Before, changes); err != nil {
			return ErrSkillCopyOnly
		}
	}
	return ErrSkillChanged
}

// dropRepeats removes the rows of a write that was stopped and then pressed again: not in the file, and from and to the
// very bytes that c was, whose row holds the same old copy. No other row goes: an old file can be back for a while, and
// a change that is not in the file now may still be written.
func (e *AppsEngine) dropRepeats(rows []store.SkillChange, written map[string]bool, c store.SkillChange) {
	for _, r := range rows {
		if !written[r.ID] && r.BeforeSHA == c.BeforeSHA && r.AfterSHA == c.AfterSHA {
			e.dropSkillChange(c.InstanceID, r.ID)
		}
	}
}

// wroteWords reports that change r wrote exactly changes: an app may use a finding's id again with other words.
func (e *AppsEngine) wroteWords(r store.SkillChange, changes []findings.Change) (bool, error) {
	full, err := e.Store.SkillChange(r.InstanceID, r.ID)
	if err != nil {
		return false, err
	}
	text, err := findings.ApplyEdit(full.Before, changes)
	return err == nil && skillSHA(text) == r.AfterSHA, nil
}

// skillRow writes the audit row of a change of a skill: who, which suggestion and both digests.
func (e *AppsEngine) skillRow(in store.Instance, action string, c store.SkillChange, from, to, tail string) error {
	if e.Audit == nil {
		return errSkillAudit
	}
	err := e.Audit.RecordCred(broker.CredEvent{Action: action, Kind: appsRefusedKind, Name: in.Project + "/" + in.App,
		Actor: appsActor, Detail: skillDetail(c.FindingID, c.Skill, from, to, tail)})
	if err != nil {
		log.Printf("apps: the row of a change of a skill could not be written: %v", err)
		return errSkillAudit
	}
	return nil
}

// skillWriteFailed says in a second row that the write of the first was not made. Nothing is left to refuse if it
// cannot be written.
func (e *AppsEngine) skillWriteFailed(in store.Instance, c store.SkillChange, from, to string) {
	_ = e.skillRow(in, skillFailedAction, c, from, to, ": not written")
}

func (e *AppsEngine) dropSkillChange(instanceID, id string) {
	if err := e.Store.DropSkillChange(instanceID, id); err != nil {
		log.Printf("apps: the row of a write that was not made could not be removed: %v", err)
	}
}

// skillDetail fits an audit detail: a long name is cut, the digests never.
func skillDetail(findingID, skill, from, to, tail string) string {
	head := "finding " + findingID + ": skill "
	end := ", " + from[:7] + " to " + to[:7] + tail
	if room := maxSkillDetail - len(head) - len(end); len(skill) > room {
		room -= len("…")
		for room > 0 && !utf8.RuneStart(skill[room]) {
			room--
		}
		skill = skill[:room] + "…"
	}
	return head + skill + end
}

// skillSHA is the digest of a skill's file, as FindSkill's.
func skillSHA(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func newSkillChangeID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return hex.EncodeToString(b[:])
}

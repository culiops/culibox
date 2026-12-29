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
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/findings"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/datacompat"
)

// SkillFile is a skill's file as FindSkill found it, held open for one Replace.
type SkillFile interface {
	Text() string  // its bytes
	SHA() string   // their SHA-256, in hex
	Place() string // where it is, as a person is shown it
	// PathSHA is the digest of its path, links resolved, which tells it from another file shown by the same words.
	PathSHA() string
	// Replace puts text in the file's place, whole or not at all, and returns its digest. Errors as FindSkill's.
	Replace(text string) (sha string, err error)
	// Writes reports whether Replace would take text: nil, ErrSkillTooLong or ErrSkillCopyOnly. It writes nothing.
	Writes(text string) error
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

// The ErrSkillCopyOnly that the finder and a trial of the words can tell apart.
var (
	ErrSkillReadOnly error = copyOnly("CuliBox does not write this file: it, or its folder, is read-only.")
	ErrSkillTooLong  error = copyOnly("CuliBox does not write these words: the file would be over 256 KiB.")
)

// copyOnly is ErrSkillCopyOnly with a reason of its own, in the words the page shows. The plain one is the finder's:
// the file is in a form that is not written.
type copyOnly string

func (c copyOnly) Error() string        { return string(c) }
func (c copyOnly) Is(target error) bool { return target == ErrSkillCopyOnly }

const (
	errSkillNoApply     copyOnly = "CuliBox does not write these words. Copy them instead."
	errSkillNotPicked   copyOnly = "This skill is not picked in the app's settings."
	errSkillUnconfirmed copyOnly = "Confirm this app again first: something it was confirmed with has changed."
	errSkillLoads       copyOnly = "CuliBox does not write a skill that runs a command while it loads."
	errSkillWords       copyOnly = "CuliBox cannot write these words into the skill as it is."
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
		return errSkillNoApply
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
		return errSkillNotPicked
	}
	rows, err := e.skillChanges(in.ID, to.Skill, to.Whose)
	if err != nil {
		return err
	}
	accept := acceptedSkill(rows, to.Base)
	searching, done := context.WithTimeout(ctx, skillPressWait)
	defer done()
	file, err := offPress(searching, func() (SkillFile, error) {
		return e.findNarrowed(searching, in, to.Skill, to.Whose, accept, rows)
	})
	if err != nil {
		return err
	}
	defer file.Close()
	sha := file.SHA()
	by, text, err := e.tryEdit(rows, file, f, nil)
	if err != nil {
		return err
	}
	// A second press: these very words are in the file by an earlier one.
	if by != nil {
		return noted(e.answerSkill(in.ID, run.ID, f.ID, f.Group, answerUsed, true))
	}
	c := store.SkillChange{ID: newSkillChangeID(), InstanceID: in.ID, RunID: run.ID, FindingID: f.ID, Group: f.Group,
		Skill: to.Skill, Whose: to.Whose, Place: file.Place(), PathSHA: file.PathSHA(),
		BeforeSHA: sha, AfterSHA: skillSHA(text), Actor: appsActor,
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
	e.dropRepeats(rows, changesIn(rows, sha), c)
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
	searching, done := context.WithTimeout(ctx, skillPressWait)
	defer done()
	file, err := offPress(searching, func() (SkillFile, error) {
		file, err := e.findChanged(searching, in, c, accept)
		if errors.Is(err, ErrSkillChanged) {
			// The old words may be there already: an Undo that was stopped after its write, or the person's own hand.
			file, err = e.findChanged(searching, in, c, []string{c.BeforeSHA})
		}
		return file, err
	})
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

// skillPressWait is how long a press looks for its skill's file while it holds the lock of every press. A test shortens
// it.
var skillPressWait = 60 * time.Second

// offPress runs search apart from the press, which gives up when ctx ends: a folder that stops answering does not come
// back, and would keep the lock. A file that is found too late for its press is closed, and no one writes it.
func offPress(ctx context.Context, search func() (SkillFile, error)) (SkillFile, error) {
	type found struct {
		file SkillFile
		err  error
	}
	got := make(chan found) // unbuffered: what the press does not take is closed here
	go func() {
		f := found{err: errors.New("apps: a skill could not be looked at")}
		func() {
			// Off the request's goroutine, where net/http no longer catches it. What it panicked with can name a file.
			defer func() {
				if recover() != nil {
					log.Print("apps: a skill could not be looked at for a press")
				}
			}()
			f.file, f.err = search()
		}()
		select {
		case got <- f:
		case <-ctx.Done():
			if f.file != nil {
				f.file.Close()
			}
		}
	}()
	select {
	case f := <-got:
		return f.file, f.err
	case <-ctx.Done():
		return nil, fmt.Errorf("apps: a skill could not be looked at in time: %w", ctx.Err())
	}
}

// findChanged is findToWrite for the file that c was made to: another one is ErrSkillChanged.
func (e *AppsEngine) findChanged(ctx context.Context, in store.Instance, c store.SkillChange, accept []string) (SkillFile, error) {
	file, err := e.findToWrite(ctx, in, c.Skill, c.Whose, accept)
	if err == nil && file.PathSHA() != c.PathSHA {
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
	return slices.ContainsFunc(newer, func(r store.SkillChange) bool { return r.AfterSHA == sha && r.PathSHA == c.PathSHA })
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
			return errSkillUnconfirmed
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

// findNarrowed is findToWrite with accept. When two files have one of those, what a change of rows left tells CuliBox's
// own from a copy of the old text: that one is taken, when it is a file that a change was made to.
func (e *AppsEngine) findNarrowed(ctx context.Context, in store.Instance, skill, whose string, accept []string,
	rows []store.SkillChange) (SkillFile, error) {
	file, err := e.findToWrite(ctx, in, skill, whose, accept)
	if !errors.Is(err, ErrSkillTwice) {
		return file, err
	}
	var left []string
	for _, r := range rows {
		if slices.Contains(accept, r.AfterSHA) {
			left = append(left, r.AfterSHA)
		}
	}
	if len(left) == 0 {
		return nil, err
	}
	one, oneErr := e.findToWrite(ctx, in, skill, whose, left)
	if oneErr != nil {
		return nil, err
	}
	if !slices.ContainsFunc(rows, func(r store.SkillChange) bool { return r.PathSHA == one.PathSHA() }) {
		one.Close()
		return nil, err
	}
	return one, nil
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

// skillLooks remembers findings.Writable of the texts that a page's read tries suggestions on: several share a skill, and
// that look is the long part on a long one. A press has none (nil) and asks findings.ApplyEdit anew.
type skillLooks map[string]bool

func (l skillLooks) writable(text string) bool {
	ok, seen := l[text]
	if !seen {
		ok = findings.Writable(text)
		if l != nil {
			l[text] = ok
		}
	}
	return ok
}

// apply is findings.ApplyEdit, with what was looked at before not looked at again.
func (l skillLooks) apply(text string, changes []findings.Change) (string, error) {
	if l == nil {
		return findings.ApplyEdit(text, changes)
	}
	after, err := findings.Splice(text, changes)
	if err != nil || !l.writable(text) || !l.writable(after) {
		return "", findings.ErrDoesNotFit
	}
	return after, nil
}

// tryEdit is what a press of f comes to on file, a skill with the changes rows (skillChanges): by is the change by
// which f's words are in the file already; else text is the file with them written in; else err says why they cannot be.
func (e *AppsEngine) tryEdit(rows []store.SkillChange, file SkillFile, f ReportFinding,
	looks skillLooks) (by *store.SkillChange, text string, err error) {
	sha := file.SHA()
	in := wordsIn(rows, sha)
	// What CuliBox put on the file's way and was not taken back is never written again, wherever the old words stand now.
	written := false
	for i, r := range rows {
		if r.FindingID != f.ID || !in[r.ID] {
			continue
		}
		own, same, err := e.wroteWords(r, f.Edit.Changes)
		switch {
		case err != nil:
			return nil, "", err
		case !same:
			continue
		case r.AfterSHA == sha || shownIn(own, file.Text(), f.Edit.Changes):
			return &rows[i], "", nil
		}
		written = true
	}
	if written {
		return nil, "", ErrSkillChanged
	}
	text, unfit := looks.apply(file.Text(), f.Edit.Changes)
	if unfit != nil {
		// The finder gives no file with a BOM or a CR, so what cannot be written here runs a command.
		if !looks.writable(file.Text()) {
			return nil, "", errSkillLoads
		}
		return nil, "", e.wordsDoNotFit(rows, sha, f.Edit.Apply.Base, f.Edit.Changes)
	}
	switch err := file.Writes(text); {
	case errors.Is(err, ErrSkillTooLong):
		return nil, "", err
	case err != nil:
		return nil, "", errSkillWords // they would not be read back as shown
	}
	return nil, text, nil
}

// shownIn reports that the words of changes, whose write left own, can be shown to stand in now, a later text.
func shownIn(own, now string, changes []findings.Change) bool {
	// Words that fit their own result again, as two that swap do, stand there whether or not they were swapped back.
	if _, err := findings.Splice(own, changes); err == nil {
		return false
	}
	return !slices.ContainsFunc(changes, func(c findings.Change) bool {
		words := wordsPut(c)
		return words == "" || strings.Count(now, words) < strings.Count(own, words)
	})
}

// wordsPut is what to look for of c: the lines it puts in beside its old words, which a later write can part from them,
// else its new words whole, as a few letters stand in any text. "" when c only takes out, which no search shows.
func wordsPut(c findings.Change) string {
	head := 0
	for head < min(len(c.Old), len(c.New)) && c.Old[head] == c.New[head] {
		head++
	}
	tail := 0
	for tail < min(len(c.Old), len(c.New))-head && c.Old[len(c.Old)-1-tail] == c.New[len(c.New)-1-tail] {
		tail++
	}
	switch added := c.New[head : len(c.New)-tail]; {
	case added == "":
		return ""
	case head+tail == len(c.Old) && strings.Contains(added, "\n"):
		return added
	}
	return c.New
}

// wordsIn is the changes in rows (skillChanges) whose words are on the way to a file with the digest sha and were not
// taken back: the way went through what the change left, and no later text of it, the file among them, is byte for byte
// the one the change was made from.
func wordsIn(rows []store.SkillChange, sha string) map[string]bool {
	way := []string{sha} // the file's texts, the newest first
	for _, r := range rows {
		if r.AfterSHA == way[len(way)-1] {
			way = append(way, r.BeforeSHA)
		}
	}
	in := map[string]bool{}
	for _, r := range rows {
		left, from := slices.Index(way, r.AfterSHA), slices.Index(way, r.BeforeSHA)
		if left >= 0 && (from < 0 || from > left) {
			in[r.ID] = true
		}
	}
	return in
}

// changesIn is the ids of the changes in rows (skillChanges) that led to a file with the digest sha, those that were
// taken back since among them.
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
		return errSkillWords
	}
	// The report's own file is the old copy of the first write made from it.
	if i := slices.IndexFunc(rows, func(r store.SkillChange) bool { return r.BeforeSHA == base }); i >= 0 {
		first, err := e.Store.SkillChange(rows[i].InstanceID, rows[i].ID)
		if err != nil {
			return err
		}
		if _, err := findings.ApplyEdit(first.Before, changes); err != nil {
			return errSkillWords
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

// wroteWords reports that change r wrote exactly changes, and what it left: an app may use a finding's id again with
// other words.
func (e *AppsEngine) wroteWords(r store.SkillChange, changes []findings.Change) (after string, same bool, err error) {
	full, err := e.Store.SkillChange(r.InstanceID, r.ID)
	if err != nil {
		return "", false, err
	}
	// Splice: a write's own text and result were looked at before it, and the digest says this is that result.
	after, err = findings.Splice(full.Before, changes)
	return after, err == nil && skillSHA(after) == r.AfterSHA, nil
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

// --- the routes ---------------------------------------------------------------------------------------------------------

const (
	appsUseSub    = "use"
	appsUndoOp    = "undo"
	appsChangesOp = "skill-changes"
	appsUseWhat   = "use a suggestion"

	appsUseRunning    = "this run is still running: its suggestions can be used once it has ended"
	appsNoChange      = "this app has no such change"
	appsSkillFailed   = "the skill could not be written, so nothing was changed; the CuliBox log has the reason"
	appsSkillNotNoted = "The skill was changed, but CuliBox could not note it."
	appsUseChanged    = "The skill changed since this report."
	appsUndoChanged   = "The skill changed since, so the change was not undone."
	appsUndoCopyOnly  = "CuliBox cannot write this skill now, so the change was not undone."

	skillFormWhy    = "CuliBox does not write this file: it is a link, or not in a form it can write back unchanged."
	skillTwiceWhy   = "This skill is in two places with the same text."
	skillNewerWhy   = "Undo the newer change of this skill first."
	skillSinceWhy   = "The skill changed since."
	skillUnknownWhy = "CuliBox could not look at the skill just now."
	skillWroteWhy   = "CuliBox may have written these words before, and cannot tell now whether they are still there. " +
		"Look before you paste them."

	useCan     = "can"
	useUsed    = "used"
	useChanged = "changed"
	useCopy    = "copy"

	// maxListedChanges is how many changes "Changed by you" shows.
	maxListedChanges = 20
)

// skillWhy is why a skill is only copied, or could not be looked at, in the words the page shows.
func skillWhy(err error) string {
	var only copyOnly
	switch {
	case errors.As(err, &only):
		return string(only)
	case errors.Is(err, ErrSkillCopyOnly):
		return skillFormWhy
	case errors.Is(err, ErrSkillTwice):
		return skillTwiceWhy
	}
	return skillUnknownWhy
}

// use serves POST …/runs/{run}/use {"finding_id"}: the person's click on the shown words. The words come from the run's
// own report; the body is trusted for the id alone. An app that is off or paused takes it too: the click is the
// person's, not the app's.
func (e *AppsEngine) use(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	var req struct {
		FindingID string `json:"finding_id"`
	}
	if !decodeAppsBody(w, r, &req) {
		return
	}
	in, run, ok := e.ownRun(w, rt)
	if !ok {
		return
	}
	if run.State == store.StateRunning {
		writeErrCode(w, http.StatusUnprocessableEntity, appsUseRunning, "running")
		return
	}
	f, ok := e.namedFinding(w, in, run, req.FindingID)
	if !ok {
		return
	}
	if err := e.useEdit(r.Context(), in, run, f); err != nil {
		writeSkillErr(w, err, false)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"finding_id": f.ID, "state": useUsed})
}

// undo serves POST …/undo {"change_id"}: a change of this app's taken back. A change that is undone already is answered
// as done.
func (e *AppsEngine) undo(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	var req struct {
		ChangeID string `json:"change_id"`
	}
	if !decodeAppsBody(w, r, &req) {
		return
	}
	in, err := e.instance(rt)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	c, err := e.Store.SkillChange(in.ID, req.ChangeID)
	if errors.Is(err, store.ErrNotFound) {
		writeErrCode(w, http.StatusNotFound, appsNoChange, "no_finding")
		return
	}
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	if err := e.undoEdit(r.Context(), in, c.ID); err != nil {
		writeSkillErr(w, err, true)
		return
	}
	// What the finding's button is now, for a page that cannot read it again.
	state := useCan
	if picked, err := pickedSkill(in, c.Skill); err != nil || !picked {
		state = useCopy
	}
	writeJSON(w, http.StatusOK, map[string]any{"finding_id": c.FindingID, "state": state})
}

// writeSkillErr answers a press that was not done. "failed" says nothing was changed, so a skill that was written is
// never answered with it.
func writeSkillErr(w http.ResponseWriter, err error, undo bool) {
	status, code, words := http.StatusInternalServerError, "failed", appsSkillFailed
	switch {
	case errors.Is(err, ErrSkillNotNoted):
		code, words = "not_noted", appsSkillNotNoted
	case errors.Is(err, ErrSkillChanged):
		status, code, words = http.StatusConflict, "changed", appsUseChanged
		if undo {
			words = appsUndoChanged
		}
	case errors.Is(err, ErrSkillTwice):
		status, code, words = http.StatusConflict, "twice", skillTwiceWhy
	case errors.Is(err, ErrSkillNewerChange):
		status, code, words = http.StatusConflict, "newer_change", skillNewerWhy
	case errors.Is(err, ErrSkillCopyOnly):
		status, code, words = http.StatusUnprocessableEntity, "copy_only", skillWhy(err)
		if undo {
			words = appsUndoCopyOnly
		}
	case errors.Is(err, errSkillAudit), errors.Is(err, errSkillCopy):
		words = err.Error()
	case errors.Is(err, store.ErrNotFound), errors.Is(err, datacompat.ErrNewer):
		writeAppsErr(w, err) // the app was deleted meanwhile, or its store is read only
		return
	default:
		log.Printf("apps: a skill was not written: %s", noPaths(err))
		// Said of what the system tells alone, and true of a read as of a write.
		switch {
		case errors.Is(err, fs.ErrPermission):
			words = "Nothing was changed: the system does not let CuliBox use the skill's file or its folder."
		case errors.Is(err, syscall.ENOSPC):
			words = "Nothing was changed: the disk is full."
		case errors.Is(err, syscall.EROFS):
			words = "Nothing was changed: the disk is read-only."
		}
	}
	writeErrCode(w, status, words, code)
}

var pathInLogRe = regexp.MustCompile(`(^|[\s"'(=])/[^\s"':)]+`)

// noPaths is err for a log line, without the paths it may name: it can come from the config's reader or the disk's. An
// error of the system has its paths apart, so only what was done and what went wrong are taken of it, whatever is
// wrapped around it: a path with a space has no end that a pattern could find.
func noPaths(err error) string {
	var (
		path *fs.PathError
		link *os.LinkError
		call *os.SyscallError
	)
	switch {
	case errors.As(err, &path):
		return path.Op + ": " + noPaths(path.Err)
	case errors.As(err, &link):
		return link.Op + ": " + noPaths(link.Err)
	case errors.As(err, &call):
		return call.Syscall + ": " + noPaths(call.Err)
	}
	return pathInLogRe.ReplaceAllString(err.Error(), "${1}<path>")
}

// --- what the page shows: no lock is taken and nothing is written -------------------------------------------------------

// findingUse is the button of a finding with an edit.
type findingUse struct {
	State string `json:"state"` // useCan, useUsed, useChanged or useCopy
	// Place is the file that is written, as a person is shown it.
	Place    string `json:"place"`
	ChangeID string `json:"change_id"`
	// Why stands for a copy, and for a used one that cannot be undone now.
	Why     string `json:"why"`
	CanUndo *bool  `json:"can_undo,omitempty"`
}

// skillAsk is one thing to be told of a skill's file.
type skillAsk struct {
	skill, whose string
	// digests are those the file may have for this ask, given the skill's changes (skillChanges).
	digests func(rows []store.SkillChange) []string
}

// skillLookWait is how long one answer looks at skills, its trials of the edits with it: a folder can stop answering,
// and the rest of the answer does not wait for it. A test shortens it.
var skillLookWait = 4500 * time.Millisecond

// lookAtSkills looks for each skill of asks once, with every digest asked for it, and returns what tell says of each
// ask, by its index, with the skill's changes as they were at the look. It does so off the request's goroutine: an ask
// that is not told within skillLookWait is left out, and no more is looked at. A folder that does not answer keeps that
// goroutine, so there is one look at a time for an app's kind of answer, and the next one gives up rather than leave
// another behind.
func lookAtSkills[T any](ctx context.Context, e *AppsEngine, in store.Instance, kind string, asks []skillAsk,
	tell func(i int, rows []store.SkillChange, file SkillFile, err error) T) map[int]T {
	type key struct{ skill, whose string }
	type found struct {
		rows []store.SkillChange
		file SkillFile
		err  error
	}
	type answer struct {
		i int
		v T
	}
	if len(asks) == 0 {
		return nil // and no turn is waited for
	}
	ctx, cancel := context.WithTimeout(ctx, skillLookWait)
	defer cancel()
	find := func(k key, rows []store.SkillChange) (SkillFile, error) {
		var accept []string
		for _, a := range asks {
			if (key{a.skill, a.whose}) == k {
				accept = append(accept, a.digests(rows)...)
			}
		}
		return e.findNarrowed(ctx, in, k.skill, k.whose, accept, rows)
	}
	// look reads the changes and the file together. The changes are read here, with the turn taken, and again after the
	// file, until they stand still: a press can come between, and its write must not be told as someone else's.
	look := func(k key) found {
		rows, err := e.skillChanges(in.ID, k.skill, k.whose)
		for err == nil {
			f := found{rows: rows}
			f.file, f.err = find(k, rows)
			if rows, err = e.skillChanges(in.ID, k.skill, k.whose); err == nil && slices.Equal(rows, f.rows) {
				return f
			}
			if f.file != nil {
				f.file.Close()
			}
			if ctx.Err() != nil {
				err = ctx.Err()
			}
		}
		return found{err: err}
	}
	v, _ := e.looks.LoadOrStore(in.ID+"/"+kind, make(chan struct{}, 1))
	turn := v.(chan struct{})
	answers := make(chan answer, len(asks)) // never full, so the look is not held by a reply that is gone
	go func() {
		defer close(answers)
		select {
		case turn <- struct{}{}:
		case <-ctx.Done():
			return
		}
		seen := map[key]found{}
		defer func() {
			// Off the request's goroutine, where net/http no longer catches it. What it panicked with can name a file.
			if recover() != nil {
				log.Printf("apps: %s/%s: a skill could not be looked at", in.Project, in.App)
			}
			for _, f := range seen {
				if f.file != nil {
					f.file.Close()
				}
			}
			<-turn
		}()
		for i, a := range asks {
			if ctx.Err() != nil {
				return
			}
			k := key{a.skill, a.whose}
			f, ok := seen[k]
			if !ok {
				f = look(k)
				if f.err != nil && !errors.Is(f.err, ErrSkillChanged) && skillWhy(f.err) == skillUnknownWhy {
					log.Printf("apps: %s/%s: a skill could not be looked at: %s", in.Project, in.App, noPaths(f.err))
				}
				seen[k] = f
			}
			answers <- answer{i, tell(i, f.rows, f.file, f.err)}
		}
	}()
	out := map[int]T{}
	take := func(a answer, more bool) bool {
		if more {
			out[a.i] = a.v
		}
		return more
	}
	for {
		select {
		case a, more := <-answers:
			if !take(a, more) {
				return out
			}
		case <-ctx.Done():
			// What was told in time is in the channel.
			for {
				select {
				case a, more := <-answers:
					if !take(a, more) {
						return out
					}
				default:
					return out
				}
			}
		}
	}
}

// readsSkillRuns reports that the confirmed manifest of in has a source of past runs of skills.
func readsSkillRuns(in store.Instance) bool {
	m, err := apps.ConfirmedManifest(in)
	if err != nil {
		return false
	}
	for _, s := range m.Sources {
		if s.SkillRuns != nil {
			return true
		}
	}
	return false
}

// findingUses is the button of each finding of list that has an edit, by its id; none for an app that reads no past
// runs of skills.
func (e *AppsEngine) findingUses(ctx context.Context, in store.Instance, list []ReportFinding) map[string]*findingUse {
	if e.FindSkill == nil || !readsSkillRuns(in) {
		return nil
	}
	out := map[string]*findingUse{}
	var (
		asks []skillAsk
		of   []ReportFinding // of each ask
	)
	for _, f := range list {
		if f.Edit == nil {
			continue
		}
		use := &findingUse{State: useCopy}
		out[f.ID] = use
		to := f.Edit.Apply
		if to == nil {
			continue
		}
		picked, err := pickedSkill(in, to.Skill)
		if err == nil && !picked {
			use.Why = errSkillNotPicked.Error()
			continue
		}
		// Until it is told.
		use.Why = skillUnknownWhy
		if err != nil {
			log.Printf("apps: %s/%s: the button of a finding could not be told: %s", in.Project, in.App, noPaths(err))
			continue
		}
		asks = append(asks, skillAsk{skill: to.Skill, whose: to.Whose, digests: func(rows []store.SkillChange) []string {
			return acceptedSkill(rows, to.Base)
		}})
		of = append(of, f)
	}
	looks := skillLooks{} // the look's alone: its goroutine is the one that tries
	told := lookAtSkills(ctx, e, in, "findings", asks, func(i int, rows []store.SkillChange, file SkillFile,
		err error) findingUse {
		return e.useOf(rows, file, err, of[i], looks)
	})
	for i, use := range told {
		*out[of[i].ID] = use
	}
	// A copy beside "Used it" would have the person paste the words, also where CuliBox put them there itself. Not with
	// no apply, whose warning says why it is a copy.
	for _, f := range list {
		if use := out[f.ID]; use != nil && use.State == useCopy && f.Edit != nil && f.Edit.Apply != nil && e.wroteBefore(in, f) {
			use.Why = skillWroteWhy
		}
	}
	return out
}

// wroteBefore reports that a change of f that was not undone is stored: CuliBox wrote these words, or was about to. It
// says nothing of the file.
func (e *AppsEngine) wroteBefore(in store.Instance, f ReportFinding) bool {
	rows, err := e.skillChanges(in.ID, f.Edit.Apply.Skill, f.Edit.Apply.Whose)
	if err != nil {
		log.Printf("apps: %s/%s: the changes of a skill could not be read: %s", in.Project, in.App, noPaths(err))
		return false
	}
	return slices.ContainsFunc(rows, func(r store.SkillChange) bool {
		if r.FindingID != f.ID {
			return false
		}
		_, same, err := e.wroteWords(r, f.Edit.Changes)
		return err == nil && same
	})
}

// useOf is f's button, on the file that was found for its skill, or the error of the search: what a press would come
// to, told by the digest and a trial of the edit, never by the stored answer. rows are the skill's changes.
func (e *AppsEngine) useOf(rows []store.SkillChange, file SkillFile, err error, f ReportFinding, looks skillLooks) findingUse {
	var by *store.SkillChange
	// The file may have been found by another finding's digest: a press of this one would not take it.
	if err == nil && !slices.Contains(acceptedSkill(rows, f.Edit.Apply.Base), file.SHA()) {
		err = ErrSkillChanged
	}
	if err == nil {
		by, _, err = e.tryEdit(rows, file, f, looks)
	}
	switch {
	case errors.Is(err, ErrSkillChanged):
		return findingUse{State: useChanged}
	case err != nil:
		return findingUse{State: useCopy, Why: skillWhy(err)}
	case by == nil:
		return findingUse{State: useCan, Place: file.Place()}
	}
	at := slices.IndexFunc(rows, func(r store.SkillChange) bool { return r.ID == by.ID })
	// An Undo writes the file it wrote and no other with the same text.
	here := by.PathSHA == file.PathSHA()
	can := here && by.AfterSHA == file.SHA() && !underNewer(rows[:at], *by, file.SHA())
	use := findingUse{State: useUsed, Place: file.Place(), ChangeID: by.ID, CanUndo: &can}
	switch {
	case !here:
		use.Why = skillSinceWhy
	case !can:
		use.Why = skillNewerWhy
	}
	return use
}

// listedChange is one line of "Changed by you".
type listedChange struct {
	ID        string    `json:"id"`
	FindingID string    `json:"finding_id"`
	Skill     string    `json:"skill"`
	Place     string    `json:"place"`
	At        time.Time `json:"at"`
	CanUndo   bool      `json:"can_undo"`
	Why       string    `json:"why"`
}

// listedSays is what a look says of one change: why it cannot be undone, "" when it can, or that the file holds the old
// words (old), which the stored answer then decides.
type listedSays struct {
	why string
	old bool
}

// listedOf is listedSays of c, on the file that was found for its skill, or the error of the search. newer are the
// skill's changes made after c.
func listedOf(newer []store.SkillChange, c store.SkillChange, file SkillFile, err error) listedSays {
	switch {
	case errors.Is(err, ErrSkillChanged):
		return listedSays{why: skillSinceWhy}
	case err != nil:
		return listedSays{why: skillWhy(err)}
	case file.PathSHA() != c.PathSHA:
		return listedSays{why: skillSinceWhy}
	case underNewer(newer, c, file.SHA()):
		return listedSays{why: skillNewerWhy}
	case file.SHA() == c.AfterSHA:
		return listedSays{}
	case file.SHA() == c.BeforeSHA:
		return listedSays{old: true}
	}
	return listedSays{why: skillSinceWhy}
}

// skillChangesGet serves GET …/skill-changes: the newest changes of the app that were not undone, each with whether an
// Undo press would be taken.
func (e *AppsEngine) skillChangesGet(ctx context.Context, w http.ResponseWriter, rt appsRoute) {
	in, err := e.instance(rt)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	standing := func() ([]store.SkillChange, error) {
		all, err := e.Store.SkillChanges(in.ID)
		return slices.DeleteFunc(all, func(c store.SkillChange) bool { return !c.UndoneAt.IsZero() }), err
	}
	all, err := standing()
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	var asks []skillAsk // one of each skill with a change
	for _, c := range all {
		if slices.ContainsFunc(asks, func(a skillAsk) bool { return a.skill == c.Skill && a.whose == c.Whose }) {
			continue
		}
		asks = append(asks, skillAsk{skill: c.Skill, whose: c.Whose, digests: func(rows []store.SkillChange) (accept []string) {
			for _, r := range rows {
				accept = append(accept, r.AfterSHA, r.BeforeSHA)
			}
			return accept
		}})
	}
	told := lookAtSkills(ctx, e, in, "changes", asks, func(_ int, rows []store.SkillChange, file SkillFile,
		err error) map[string]listedSays {
		says := map[string]listedSays{}
		for i, c := range rows {
			says[c.ID] = listedOf(rows[:i], c, file, err)
		}
		return says
	})
	says := map[string]listedSays{}
	for _, of := range told {
		maps.Copy(says, of)
	}
	// Read again: a press can have come since the list above, and a change it made or took back is told as it is now.
	all, err = standing()
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	answers, err := e.Store.FeedbackFor(in.ID, feedbackLimit)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	stillUsed := map[string]bool{} // by finding, from its newest answer
	for _, a := range answers {
		if _, ok := stillUsed[a.FindingID]; !ok {
			stillUsed[a.FindingID] = a.Answer == answerUsed
		}
	}
	out := []listedChange{}
	for _, c := range all {
		row := listedChange{ID: c.ID, FindingID: c.FindingID, Skill: c.Skill, Place: c.Place, At: c.At.UTC()}
		switch said, ok := says[c.ID]; {
		case !ok:
			row.Why = skillUnknownWhy
		case !said.old:
			row.CanUndo, row.Why = said.why == "", said.why
		case stillUsed[c.FindingID]:
			row.CanUndo = true // one press completes it
		default:
			continue // the write never happened
		}
		if len(out) < maxListedChanges {
			out = append(out, row)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"changes": out})
}

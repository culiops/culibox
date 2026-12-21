package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
)

// The findings contract v1: an app writes findings into its report.json and
// CuliBox reads only this. Anything the contract refuses makes the whole
// list unreadable: there are never partial buttons.
const (
	maxReportFindings = 500
	maxFindingOptions = 4
	maxFindingTitle   = 200 // runes
	maxOptionLabel    = 24  // runes

	appsFindingsSub = "findings"
	appsFeedbackSub = "feedback"

	appsFeedbackAction = "app_feedback"
	appsFeedbackWhat   = "mark a finding"

	appsFindingsUnreadable = "The findings in this report could not be read."
	appsFeedbackRunning    = "this run is still running: its findings can be marked once it has ended"
	appsFeedbackNoFinding  = "this run's report has no such finding"
	appsFeedbackNoAnswer   = "that is not one of this finding's answers"
	appsFeedbackFailed     = "the answer could not be saved; the CuliBox log has the reason"
)

var (
	findingIDRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	findingGroupRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	findingOptRe   = findingGroupRe
)

// ReportOption is one button of a finding.
type ReportOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// ReportFinding is one finding of a report.json.
type ReportFinding struct {
	ID        string         `json:"id"`
	Group     string         `json:"group"`
	Title     string         `json:"title"`
	Collapsed bool           `json:"collapsed"`
	Options   []ReportOption `json:"options"`
}

var errBadFindings = errors.New("the findings do not follow the contract")

// parseReportFindings reads the findings of a report.json. No "findings" key
// is an empty list; a list that is not an array, or any entry the contract
// refuses, is errBadFindings. Unknown keys are ignored.
func parseReportFindings(b []byte) ([]ReportFinding, error) {
	return parseFindingsStream(bytes.NewReader(b))
}

// optionList is a finding's options as decoded: more than maxFindingOptions
// is refused while reading, so a hostile list is never held whole.
type optionList []ReportOption

func (o *optionList) UnmarshalJSON(b []byte) error {
	*o = (*o)[:0] // a repeated key replaces the list, as json.Unmarshal's last key does
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return errBadFindings
	}
	for dec.More() {
		if len(*o) == maxFindingOptions {
			return errBadFindings
		}
		var x ReportOption
		if err := dec.Decode(&x); err != nil {
			return errBadFindings
		}
		*o = append(*o, x)
	}
	return nil
}

// streamFinding is ReportFinding as decoded (options bounded as they are read).
type streamFinding struct {
	ID        string     `json:"id"`
	Group     string     `json:"group"`
	Title     string     `json:"title"`
	Collapsed bool       `json:"collapsed"`
	Options   optionList `json:"options"`
}

// parseFindingsStream is parseReportFindings over a reader: the document is
// read as a stream, the "findings" array is checked entry by entry, and the
// 501st entry is refused before it is decoded, so a hostile document costs
// what its first 500 entries do. Every "findings" key must hold a valid list
// (a second one does not rescue a bad first); anything after the closing
// brace is an error.
func parseFindingsStream(r io.Reader) ([]ReportFinding, error) {
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errBadFindings
	}
	out := []ReportFinding{}
	for dec.More() {
		kt, err := dec.Token()
		key, ok := kt.(string)
		if err != nil || !ok {
			return nil, errBadFindings
		}
		if !strings.EqualFold(key, "findings") {
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return nil, errBadFindings
			}
			continue
		}
		list, err := decodeFindingsArray(dec)
		if err != nil {
			return nil, err
		}
		out = list
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, errBadFindings
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errBadFindings
	}
	return out, nil
}

// decodeFindingsArray reads the value of a "findings" key: an array of at most
// maxReportFindings valid, distinct findings.
func decodeFindingsArray(dec *json.Decoder) ([]ReportFinding, error) {
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return nil, errBadFindings
	}
	out := []ReportFinding{}
	seen := map[string]bool{}
	for dec.More() {
		if len(out) == maxReportFindings {
			return nil, errBadFindings // the 501st, not decoded
		}
		var sf streamFinding
		if dec.Decode(&sf) != nil {
			return nil, errBadFindings
		}
		f := ReportFinding{ID: sf.ID, Group: sf.Group, Title: sf.Title, Collapsed: sf.Collapsed, Options: sf.Options}
		if !validFinding(f) || seen[f.ID] {
			return nil, errBadFindings
		}
		seen[f.ID] = true
		out = append(out, f)
	}
	if t, err := dec.Token(); err != nil || t != json.Delim(']') {
		return nil, errBadFindings
	}
	return out, nil
}

func validFinding(f ReportFinding) bool {
	if !findingIDRe.MatchString(f.ID) || !findingGroupRe.MatchString(f.Group) || !plainText(f.Title, maxFindingTitle) ||
		len(f.Options) < 1 || len(f.Options) > maxFindingOptions {
		return false
	}
	ids := map[string]bool{}
	for _, o := range f.Options {
		if !findingOptRe.MatchString(o.ID) || ids[o.ID] || !plainText(o.Label, maxOptionLabel) {
			return false
		}
		ids[o.ID] = true
	}
	return true
}

// plainText: valid UTF-8, 1..max runes, with no control (Cc), format (Cf: zero-width, bidi, tag characters, the byte order mark) or
// line and paragraph separator (Zl, Zp) character, which could hide, reorder or break up what a title or a button says.
func plainText(s string, max int) bool {
	n := utf8.RuneCountInString(s)
	if !utf8.ValidString(s) || n < 1 || n > max {
		return false
	}
	for _, r := range s {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}

// openFindingCount is the findings that are not set aside.
func openFindingCount(list []ReportFinding) int {
	n := 0
	for _, f := range list {
		if !f.Collapsed {
			n++
		}
	}
	return n
}

// runFindings reads and parses the run's kept report.json (the newest step
// that has one) through the bounded safe open. fs.ErrNotExist: the run kept
// none; errBadFindings: it is unreadable (not safe, too large, off contract).
func (e *AppsEngine) runFindings(in store.Instance, run store.Run) ([]ReportFinding, error) {
	root, err := e.openInstanceRoot(in)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	steps, err := e.Store.ListSteps(run.ID)
	if err != nil {
		return nil, err
	}
	for _, st := range stepIDs(steps) {
		b, err := readRunFile(root, run.ID, st, "report.json", appsFindingsMax)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			log.Printf("apps: findings of run %s: %v", run.ID, err)
			return nil, errBadFindings
		}
		return parseReportFindings(b)
	}
	return nil, fs.ErrNotExist
}

// findingAnswerView is the current answer of a finding.
type findingAnswerView struct {
	Answer string    `json:"answer"`
	At     time.Time `json:"at"`
}

type findingView struct {
	ReportFinding
	Answer *findingAnswerView `json:"answer"`
}

// feedbackLimit bounds the answers read for one list of findings: the
// contract allows 500 findings, and the store keeps one answer per finding.
const feedbackLimit = 5000

// runFindingsGet serves GET …/runs/{run}/findings: the findings of an ended run's
// report.json, each with the person's current answer for it. A run with no
// report.json is 404 no_report; an unreadable one is 200 with an "error" line
// and no findings.
func (e *AppsEngine) runFindingsGet(w http.ResponseWriter, rt appsRoute) {
	in, run, ok := e.ownRun(w, rt)
	if !ok {
		return
	}
	if run.State == store.StateRunning {
		writeErrCode(w, http.StatusNotFound, appsReportPending, "no_report")
		return
	}
	list, err := e.runFindings(in, run)
	if errors.Is(err, fs.ErrNotExist) {
		writeErrCode(w, http.StatusNotFound, "this run has no findings", "no_report")
		return
	}
	if errors.Is(err, errBadFindings) {
		writeJSON(w, http.StatusOK, map[string]any{"findings": []findingView{}, "error": appsFindingsUnreadable})
		return
	}
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	answers, err := e.Store.FeedbackFor(in.ID, feedbackLimit)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	// Newest first, so the first answer of an id is its current one. Answers older than the newest feedbackLimit of the instance are not shown.
	byID := make(map[string]store.Feedback, len(answers))
	for _, a := range answers {
		if _, ok := byID[a.FindingID]; !ok {
			byID[a.FindingID] = a
		}
	}
	out := make([]findingView, 0, len(list))
	for _, f := range list {
		v := findingView{ReportFinding: f}
		if a, ok := byID[f.ID]; ok {
			v.Answer = &findingAnswerView{Answer: a.Answer, At: a.At}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"findings": out})
}

// feedback serves POST …/runs/{run}/feedback {"finding_id","answer"}. The
// finding, its group and its answers come from the run's own report.json,
// read and parsed again here: the body is trusted for nothing but the two
// words. Only an ended run takes an answer (a running run is still being
// rewritten, and KeepRun must not meet the runner's own write of the row).
func (e *AppsEngine) feedback(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	var req struct {
		FindingID string `json:"finding_id"`
		Answer    string `json:"answer"`
	}
	if !decodeAppsBody(w, r, &req) {
		return
	}
	in, run, ok := e.ownRun(w, rt)
	if !ok {
		return
	}
	if run.State == store.StateRunning {
		writeErrCode(w, http.StatusUnprocessableEntity, appsFeedbackRunning, "running")
		return
	}
	list, err := e.runFindings(in, run)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		writeErrCode(w, http.StatusUnprocessableEntity, appsFeedbackNoFinding, "no_finding")
		return
	case errors.Is(err, errBadFindings):
		writeErrCode(w, http.StatusUnprocessableEntity, appsFindingsUnreadable, "findings_unreadable")
		return
	case err != nil:
		writeAppsErr(w, err)
		return
	}
	i := slices.IndexFunc(list, func(f ReportFinding) bool { return f.ID == req.FindingID })
	if i < 0 {
		writeErrCode(w, http.StatusUnprocessableEntity, appsFeedbackNoFinding, "no_finding")
		return
	}
	f := list[i]
	if !slices.ContainsFunc(f.Options, func(o ReportOption) bool { return o.ID == req.Answer }) {
		writeErrCode(w, http.StatusUnprocessableEntity, appsFeedbackNoAnswer, "no_answer")
		return
	}
	// The audit row comes first: a row that cannot be written refuses the
	// answer, as every other change of an app does.
	if e.Audit != nil {
		err := e.Audit.RecordCred(broker.CredEvent{Action: appsFeedbackAction, Kind: appsRefusedKind,
			Name: rt.project + "/" + rt.app, Actor: appsActor,
			Detail: "finding " + f.ID + " on run " + run.ID + ": " + req.Answer})
		if err != nil {
			log.Printf("apps: the feedback row could not be written: %v", err)
			writeErrCode(w, http.StatusInternalServerError, appsFeedbackFailed, "failed")
			return
		}
	}
	at := e.now().UTC().Truncate(time.Second)
	fb := store.Feedback{InstanceID: in.ID, RunID: run.ID, FindingID: f.ID, Group: f.Group, Answer: req.Answer, Actor: appsActor, At: at}
	if err := e.Store.SetFeedback(fb); err != nil {
		log.Printf("apps: saving feedback: %v", err)
		writeErrCode(w, http.StatusInternalServerError, appsFeedbackFailed, "failed")
		return
	}
	if err := e.Store.KeepRun(in.ID, run.ID, store.MaxKeptRuns); err != nil {
		log.Printf("apps: keeping run %s: %v", run.ID, err)
		writeErrCode(w, http.StatusInternalServerError, appsFeedbackFailed, "failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"finding_id": f.ID, "answer": req.Answer, "at": at})
}

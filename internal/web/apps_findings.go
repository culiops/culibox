package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/apps/findings"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
)

// The findings contract itself is internal/apps/findings; these are the names
// the web side knows it by.
const (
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

// ReportOption is one button of a finding.
type ReportOption = findings.Option

// ReportFinding is one finding of a report.json.
type ReportFinding = findings.Finding

var errBadFindings = findings.ErrBad

// parseReportFindings reads the findings of a report.json (findings.Parse).
func parseReportFindings(b []byte) ([]ReportFinding, error) {
	return parseFindingsStream(bytes.NewReader(b))
}

func parseFindingsStream(r io.Reader) ([]ReportFinding, error) { return findings.Parse(r) }

// openFindingCount is the findings that are not set aside.
func openFindingCount(list []ReportFinding) int { return findings.OpenCount(list) }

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
	// Use is the button of a finding with an edit, in an app that reads past runs of skills; nil for every other one.
	Use *findingUse `json:"use,omitempty"`
}

// feedbackLimit bounds the answers read for one list of findings: the
// contract allows 500 findings, and the store keeps one answer per finding.
const feedbackLimit = 5000

// runFindingsGet serves GET …/runs/{run}/findings: the findings of an ended run's
// report.json, each with the person's current answer for it and, with an edit, its button (findingUses). A run with no
// report.json is 404 no_report; an unreadable one is 200 with an "error" line
// and no findings.
func (e *AppsEngine) runFindingsGet(ctx context.Context, w http.ResponseWriter, rt appsRoute) {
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
	uses := e.findingUses(ctx, in, list)
	out := make([]findingView, 0, len(list))
	for _, f := range list {
		v := findingView{ReportFinding: f, Use: uses[f.ID]}
		if a, ok := byID[f.ID]; ok {
			v.Answer = &findingAnswerView{Answer: a.Answer, At: a.At}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"findings": out})
}

// namedFinding is the finding id of the run's own report, read and parsed again for a press; else it has answered.
func (e *AppsEngine) namedFinding(w http.ResponseWriter, in store.Instance, run store.Run, id string) (ReportFinding, bool) {
	list, err := e.runFindings(in, run)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case errors.Is(err, errBadFindings):
		writeErrCode(w, http.StatusUnprocessableEntity, appsFindingsUnreadable, "findings_unreadable")
		return ReportFinding{}, false
	case err != nil:
		writeAppsErr(w, err)
		return ReportFinding{}, false
	}
	if i := slices.IndexFunc(list, func(f ReportFinding) bool { return f.ID == id }); i >= 0 {
		return list[i], true
	}
	writeErrCode(w, http.StatusUnprocessableEntity, appsFeedbackNoFinding, "no_finding")
	return ReportFinding{}, false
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
	f, ok := e.namedFinding(w, in, run, req.FindingID)
	if !ok {
		return
	}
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

package web

// Open session (task F6): POST …/runs/{run}/steps/{step}/open starts an
// interactive session over the conversation an agent step kept, so a person
// can look at what the agent saw and ask it more.
//
// This file decides what may be opened and hands the session layer a fresh,
// vetted copy of the kept conversation; the session itself is started by
// AppsEngine.OpenSession (cmd/culibox). The copy, never the folder the run
// kept, is what a session mounts, so what the session writes can never reach
// the run's record, and the folder is never the project's own conversations
// folder, so it does not show up in /resume.

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/launcher"
)

const (
	// appsOpenOp is the last word of the route and its op.
	appsOpenOp = "open"
	// appsOpenWhat is the words of the refusal row of a request that did not
	// come from this page's signed-in browser.
	appsOpenWhat = "open a session"

	appsOpenFailedMsg = "the session could not be started; the CuliBox log has the reason"
)

// AppOpenRequest is what Open session asks the session layer for: an
// interactive session over a copy of an agent step's conversation.
type AppOpenRequest struct {
	// Project, App, Instance (the app instance's id), Run and Step name what is
	// opened. The session belongs to Project.
	Project, App, Instance, Run, Step string
	// SessionID is the conversation's id (checked: launcher.ValidResumeID),
	// for `--resume`.
	SessionID string
	// ConvDir is the fresh copy of the kept conversation, under the step root
	// (stepbox.NewOpenFolder): mounted as Claude Code's projects folder, never
	// the project's ConversationsKey folder. Its contents are plain files the
	// session may change.
	ConvDir string
	// Copy is the copy itself (ConvDir is its Dir): the session layer's box is
	// named by its id and prepared under its data root, and ends it with the box.
	Copy *runner.OpenCopy
	// Model is the step's model from the manifest, "" for the account's own
	// default: the session continues the conversation on the model it ran on.
	Model string
	// Tools is the step's tools from the manifest (manifest.Step.Tools): the
	// session is offered no more than the step was.
	Tools string
	// Cwd is the working folder the conversation was made in (stepbox.Workdir):
	// Claude Code names a conversation's folder after it, so a session opened
	// anywhere else cannot find it.
	Cwd string
	// Release removes ConvDir. The session layer calls it when the session
	// ends, or when it could not be started (the endpoint calls it on an
	// error the layer returns, so a layer that fails needs no call).
	Release func() error
}

// AppOpenRefused is a refusal of OpenSession whose words a person reads as
// they are (the reason names no path). Any other error is logged and the page
// is told one fixed line.
type AppOpenRefused struct {
	Reason string
	// Code is the page's key for the refusal (box_unavailable, …).
	Code string
}

func (e *AppOpenRefused) Error() string { return e.Reason }

// OpenSpawnRefusal words an error of starting the session's process as
// writeSpawnErr words a spawn's: a classified refusal keeps its fixed words and
// code, any other gets the scrubbed one-line reason (no token, no path of a
// secret). The caller logs the full error. nil for nil.
func OpenSpawnRefusal(err error) *AppOpenRefused {
	if err == nil {
		return nil
	}
	_, msg, code := classifySpawnErr(err)
	if code == spawnFailedCode {
		msg = spawnFailedPrefix + spawnReason(err)
	}
	return &AppOpenRefused{Reason: msg, Code: code}
}

// openText are the person-readable refusals of the endpoint.
const (
	openNoStepMsg    = "this run has no step with that name"
	openNotAgentMsg  = "only an agent step has a conversation to open"
	openNoSessionMsg = "this step did not start a conversation, so there is nothing to open"
	openNotRanMsg    = "this step did not run, so there is nothing to open"
	openRunningMsg   = "this step is still running; open its conversation when it has ended"
	openNoConvMsg    = "this step's conversation was not kept (it was over a size limit, or it could not be kept safely), so it cannot be opened"
	openUnsafeMsg    = "this step's conversation holds something that is not a plain file, so it is not opened"
	openUnavailMsg   = "opening a conversation as a session is not available in this CuliBox"
)

// openTooBigMsg names the caps a conversation is opened under (runner.ConvCaps).
func openTooBigMsg() string {
	e, f, tot := runner.ConvCaps()
	return fmt.Sprintf("this conversation is too large to open (more than %d files, or a file over %d MiB, or more than %d MiB together)",
		e, f>>20, tot>>20)
}

// canOpen is whether the page offers Open session on a step row: the session
// layer is there and the step is a finished agent step with a conversation id
// (the step rule the endpoint holds too).
//
// kept is whether conv/ of the step is a folder in the instance folder (convKept): a step whose conversation was not kept (over a size
// limit, or not kept safely) would only end in the endpoint's refusal.
func (e *AppsEngine) canOpen(st store.Step, kind string, kept bool) bool {
	if e == nil || e.OpenSession == nil || !kept {
		return false
	}
	_, _, refused := openStepRefusal(st, kind)
	return !refused
}

// convKept is whether runs/<run>/<step>/conv is a folder under root. A no-follow stat of the last component, not a copy: the endpoint
// itself checks every level when it copies. root nil (no instance folder) is no.
func convKept(root *os.Root, run, step string) bool {
	if root == nil {
		return false
	}
	fi, err := root.Lstat(filepath.Join("runs", run, step, "conv"))
	return err == nil && fi.IsDir()
}

// openStepRefusal is the step-level rule of Open session, shared by the
// button (canOpen) and the endpoint: the words and code of the refusal, if any.
// kind is the manifest's kind of the step ("" when the manifest is not known:
// the step is then judged by its conversation id alone, only an agent step
// ever having one).
func openStepRefusal(st store.Step, kind string) (msg, code string, refused bool) {
	if kind != "" && kind != "agent" {
		return openNotAgentMsg, "not_agent", true
	}
	switch st.State {
	case store.StateRunning:
		return openRunningMsg, "step_running", true
	case store.StateSkipped:
		return openNotRanMsg, "no_session", true
	}
	if !launcher.ValidResumeID(st.AgentSessionID) { // "" is not one
		return openNoSessionMsg, "no_session", true
	}
	return "", "", false
}

// unknownStepTools is what a step is opened with when the manifest of its run's
// version is gone, so its own tools cannot be read: none if the app, as
// confirmed or as shipped, narrows any agent step (this one may have been
// narrowed), else all, which such an app's steps had.
func (e *AppsEngine) unknownStepTools(in store.Instance) string {
	var known []*manifest.Manifest
	if m, err := apps.ConfirmedManifest(in); err == nil {
		known = append(known, m)
	}
	if cat := e.Svc.Catalog(); cat != nil {
		if a, ok := cat.Get(in.App); ok {
			known = append(known, a.Manifest)
		}
	}
	for _, m := range known {
		if slices.ContainsFunc(m.Steps, func(s manifest.Step) bool { return s.Tools != "" }) {
			return manifest.ToolsNone
		}
	}
	return ""
}

// lastAttempt is the step's last attempt row in rows (ListSteps' order).
func lastAttempt(rows []store.Step, step string) (store.Step, bool) {
	var out store.Step
	found := false
	for _, r := range rows {
		if r.Step == step && (!found || r.Attempt >= out.Attempt) {
			out, found = r, true
		}
	}
	return out, found
}

// openSession serves the POST. The order of its refusals is the order a person
// would fix them in; none of them has copied anything yet.
func (e *AppsEngine) openSession(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	if !decodeAppsBody(w, r, &struct{}{}) {
		return
	}
	in, run, ok := e.ownRun(w, rt)
	if !ok {
		return
	}
	rows, err := e.Store.ListSteps(run.ID)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	st, ok := lastAttempt(rows, rt.step)
	if !ok {
		writeErrCode(w, http.StatusNotFound, openNoStepMsg, "no_step")
		return
	}
	kind, model, tools := "", "", ""
	if m := e.runManifest(in, run); m != nil {
		for _, ms := range m.Steps {
			if ms.ID == rt.step {
				kind, model, tools = ms.Kind, ms.Model, ms.Tools
			}
		}
		if kind == "" {
			writeErrCode(w, http.StatusNotFound, openNoStepMsg, "no_step")
			return
		}
	} else {
		tools = e.unknownStepTools(in)
	}
	if msg, code, refused := openStepRefusal(st, kind); refused {
		writeErrCode(w, http.StatusConflict, msg, code)
		return
	}
	if _, perr := e.project(rt.project); perr != nil {
		writeAppsErr(w, perr)
		return
	}
	if e.OpenSession == nil {
		writeErrCode(w, http.StatusServiceUnavailable, openUnavailMsg, "open_unavailable")
		return
	}
	detail := fmt.Sprintf("step %s of run %s", rt.step, run.ID)
	instDir, err := apps.InstanceDir(e.DataDir, in.ID)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	cp, err := runner.CopyKeptConv(e.DataDir, instDir, run.ID, rt.step)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		writeErrCode(w, http.StatusNotFound, openNoConvMsg, "no_conversation")
		return
	case errors.Is(err, runner.ErrConvCap):
		writeErrCode(w, http.StatusUnprocessableEntity, openTooBigMsg(), "conv_too_big")
		return
	case errors.Is(err, state.ErrNotRegular):
		log.Printf("apps: opening step %s of run %s: %v", rt.step, run.ID, err)
		writeErrCode(w, http.StatusUnprocessableEntity, openUnsafeMsg, "conv_unsafe")
		return
	case err != nil:
		log.Printf("apps: copying the conversation of step %s of run %s: %v", rt.step, run.ID, err)
		writeErrCode(w, http.StatusInternalServerError, appsOpenFailedMsg, "failed")
		return
	}
	// The row is written before the session exists; one that cannot be
	// written refuses the open and takes the copy back.
	if !e.recordOpen(w, rt, detail) {
		if rerr := cp.Remove(); rerr != nil {
			log.Printf("apps: removing the copy of step %s of run %s: %v", rt.step, run.ID, rerr)
		}
		return
	}
	res, err := e.OpenSession(r.Context(), AppOpenRequest{
		Project: rt.project, App: rt.app, Instance: in.ID, Run: run.ID, Step: rt.step,
		SessionID: st.AgentSessionID, ConvDir: cp.Dir, Copy: cp, Model: model, Tools: tools, Cwd: stepbox.Workdir, Release: cp.Remove,
	})
	if err != nil {
		if rerr := cp.Remove(); rerr != nil {
			log.Printf("apps: removing the copy of step %s of run %s: %v", rt.step, run.ID, rerr)
		}
		var ref *AppOpenRefused
		if errors.As(err, &ref) {
			e.recordOpen(nil, rt, detail+": not started: "+ref.Reason)
			code := ref.Code
			if code == "" {
				code = "refused"
			}
			writeErrCode(w, http.StatusConflict, ref.Reason, code)
			return
		}
		log.Printf("apps: opening step %s of run %s as a session: %v", rt.step, run.ID, err)
		e.recordOpen(nil, rt, detail+": not started")
		writeErrCode(w, http.StatusInternalServerError, appsOpenFailedMsg, "failed")
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

// recordOpen writes the app_open_session row. With w set it is the row before
// the session: a row that cannot be written refuses the open (the reply is
// written), as every confirm of an app does. With w nil it is a note after a
// session that did not start, whose failure is only logged.
func (e *AppsEngine) recordOpen(w http.ResponseWriter, rt appsRoute, detail string) bool {
	if e.Audit == nil {
		return true
	}
	err := e.Audit.RecordCred(broker.CredEvent{Action: apps.ActionOpenSession, Kind: appsRefusedKind,
		Name: rt.project + "/" + rt.app, Actor: appsActor, Detail: detail})
	if err == nil {
		return true
	}
	log.Printf("apps: the open-session row could not be written: %v", err)
	if w != nil {
		writeErrCode(w, http.StatusInternalServerError, appsOpenFailedMsg, "failed")
	}
	return false
}

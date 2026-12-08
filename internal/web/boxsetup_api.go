package web

import (
	"errors"
	"net/http"
)

// BoxSetupJob is the last `culibox box setup` run from the page. State is
// "running", "done" or "failed". Lines are the last lines of its output,
// bounded and stripped of control characters and escapes by the job; the page
// renders them as text only.
type BoxSetupJob struct {
	ID        int      `json:"id"`
	State     string   `json:"state"`
	StartedMs int64    `json:"started_ms"`
	ElapsedMs int64    `json:"elapsed_ms"` // server's now - started while running, then frozen
	Lines     []string `json:"lines"`
	// Error is the failure line (the last output line starting FAIL or
	// "refusing: ", else the last output line, else "box setup stopped (<err>)").
	// Only on a failed job.
	Error string `json:"error,omitempty"`
	// Command is what to run in a terminal to see every step. Only on a failed job.
	Command string `json:"command,omitempty"`
}

// BoxSetupJobs runs `culibox box setup`, one job at a time.
type BoxSetupJobs interface {
	// Start begins a job and returns it (running); ErrSetupRunning while one
	// runs, ErrBinaryReplaced when the executable changed on disk since serve began.
	Start() (BoxSetupJob, error)
	// Status is the last job, if any.
	Status() (BoxSetupJob, bool)
}

// ErrSetupRunning: a box setup job is already running.
var ErrSetupRunning = errors.New("the box image is already being set up")

// ErrBinaryReplaced: the culibox file on disk is no longer the one serving, so a
// setup run from it would be a different version's. Nothing was started.
var ErrBinaryReplaced = errors.New("CuliBox was replaced on disk since it started. Restart it first, then set up the box.")

// boxSetupBrowserOnly: starting a process is a change only this page's own
// signed-in browser session may make, never a bearer token.
func boxSetupBrowserOnly(w http.ResponseWriter, r *http.Request) bool {
	return browserOnly(w, r, "setting up the box image needs this page's signed-in browser session")
}

// handleBoxSetup serves /api/box-image/setup: GET the last job, POST start one.
// The request carries no input: the command is fixed by the server.
func (s *Server) handleBoxSetup(w http.ResponseWriter, r *http.Request) {
	if s.BoxSetup == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		job, ok := s.BoxSetup.Status()
		if !ok {
			writeErr(w, http.StatusNotFound, "no setup has run")
			return
		}
		writeJSON(w, http.StatusOK, job)
	case http.MethodPost:
		if !boxSetupBrowserOnly(w, r) {
			return
		}
		// One lock for both job kinds: "is the other busy? then start" is atomic.
		s.jobMu.Lock()
		defer s.jobMu.Unlock()
		if s.Upgrade != nil {
			if job, ok := s.Upgrade.Status(); ok && job.Busy() {
				writeErrCode(w, http.StatusConflict, ErrUpgradeRunning.Error(), "upgrade_running")
				return
			}
		}
		job, err := s.BoxSetup.Start()
		if errors.Is(err, ErrSetupRunning) {
			writeErrCode(w, http.StatusConflict, err.Error(), "setup_running")
			return
		}
		if errors.Is(err, ErrBinaryReplaced) {
			writeErrCode(w, http.StatusConflict, err.Error(), "binary_replaced")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "Could not start the box setup. The full error is in the CuliBox log.")
			return
		}
		writeJSON(w, http.StatusAccepted, job)
	default:
		w.Header().Set("Allow", "GET, POST")
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

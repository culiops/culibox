package web

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/culiops/culibox/internal/selfupgrade"
)

// UpgradeJob is the last upgrade run from the page. State is "running", "done",
// "failed" or "restarting" (installed; CuliBox is about to restart itself). Error
// and the other texts are bounded plain text; the page renders them as text only.
type UpgradeJob struct {
	ID        int    `json:"id"`
	State     string `json:"state"`
	Step      string `json:"step,omitempty"`   // checking, downloading, verifying, installing
	Target    string `json:"target,omitempty"` // the tag the user confirmed
	StartedMs int64  `json:"started_ms"`
	ElapsedMs int64  `json:"elapsed_ms"` // server's now - started while running, then frozen
	// Error is why a failed job stopped. NothingChanged says the installed binary
	// was not replaced, so the page can say so. Only on a failed job.
	Error          string `json:"error,omitempty"`
	NothingChanged bool   `json:"nothing_changed,omitempty"`
	LogPath        string `json:"log_path,omitempty"`
	// Exe and Prev are the installed binary and the previous one kept for rollback.
	Exe  string `json:"exe,omitempty"`
	Prev string `json:"prev,omitempty"`
}

// busy is whether the job still owns the binary: it runs, or it installed and
// waits to restart.
func (j UpgradeJob) busy() bool { return j.State == "running" || j.State == "restarting" }

// DoctorLine is one failed check of the doctor that runs after an upgrade.
type DoctorLine struct {
	Check  string `json:"check"`
	Detail string `json:"detail"`
}

// UpgradeJobs runs the in-process upgrade, one job at a time.
type UpgradeJobs interface {
	// Report is the daily check's answer, with CanUpgrade false when the binary
	// on disk is no longer the one serving. It never touches the network.
	Report() selfupgrade.Report
	// Start begins a job for the confirmed tag and returns it (running).
	// ErrUpgradeRunning while one runs, ErrUpgradeBinaryReplaced when the
	// executable changed on disk, ErrNotUpgradable (see NewNotUpgradable) when
	// this install cannot upgrade itself.
	Start(want string) (UpgradeJob, error)
	// Status is the last job, if any.
	Status() (UpgradeJob, bool)
	// DoctorFailures are the failed checks of the last post-upgrade doctor, or none.
	DoctorFailures() []DoctorLine
}

// ErrUpgradeRunning: an upgrade job is already running (or restarting).
var ErrUpgradeRunning = errors.New("CuliBox is already being upgraded")

// ErrUpgradeBinaryReplaced: the culibox file on disk is no longer the one serving.
var ErrUpgradeBinaryReplaced = errors.New("CuliBox was replaced on disk since it started. Restart it first.")

// ErrNotUpgradable: this install cannot upgrade itself. The error NewNotUpgradable
// returns matches it and carries the reason as its text.
var ErrNotUpgradable = errors.New("this CuliBox cannot upgrade itself")

type notUpgradable struct{ reason string }

func (e *notUpgradable) Error() string { return e.reason }
func (e *notUpgradable) Unwrap() error { return ErrNotUpgradable }

// NewNotUpgradable is ErrNotUpgradable with the report's reason as its text.
func NewNotUpgradable(reason string) error {
	if reason == "" {
		return ErrNotUpgradable
	}
	return &notUpgradable{reason: reason}
}

// maxUpgradeBody caps the POST body, which is one short tag.
const maxUpgradeBody = 4 << 10

// upgradeBrowserOnly: replacing the binary is a change only this page's own
// signed-in browser session may make, never a bearer token.
func upgradeBrowserOnly(w http.ResponseWriter, r *http.Request) bool {
	return browserOnly(w, r, "upgrading CuliBox needs this page's signed-in browser session")
}

// handleUpgrade serves /api/upgrade: GET the check's report and the last job, POST
// {"tag":"vX.Y.Z"} to start one. GET never touches the network.
func (s *Server) handleUpgrade(w http.ResponseWriter, r *http.Request) {
	if s.Upgrade == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		out := struct {
			Report  selfupgrade.Report `json:"report"`
			Job     *UpgradeJob        `json:"job"`
			Boxed   int                `json:"boxed_sessions"`
			Doctors []DoctorLine       `json:"doctor_failures"`
		}{Report: s.Upgrade.Report(), Doctors: s.Upgrade.DoctorFailures()}
		if job, ok := s.Upgrade.Status(); ok {
			out.Job = &job
		}
		if s.BoxedSessions != nil {
			out.Boxed = s.BoxedSessions()
		}
		if out.Doctors == nil {
			out.Doctors = []DoctorLine{}
		}
		writeJSON(w, http.StatusOK, out)
	case http.MethodPost:
		if !upgradeBrowserOnly(w, r) {
			return
		}
		var body struct {
			Tag string `json:"tag"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxUpgradeBody)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !selfupgrade.ValidTag(body.Tag) {
			writeErrCode(w, http.StatusBadRequest, "The version to install must be a release tag such as v1.2.3.", "bad_tag")
			return
		}
		// One lock for both job kinds: "is the other busy? then start" is atomic.
		s.jobMu.Lock()
		defer s.jobMu.Unlock()
		if s.BoxSetup != nil {
			if job, ok := s.BoxSetup.Status(); ok && job.State == "running" {
				writeErrCode(w, http.StatusConflict, ErrSetupRunning.Error(), "setup_running")
				return
			}
		}
		job, err := s.Upgrade.Start(body.Tag)
		switch {
		case errors.Is(err, ErrUpgradeRunning):
			writeErrCode(w, http.StatusConflict, err.Error(), "upgrade_running")
		case errors.Is(err, ErrUpgradeBinaryReplaced):
			writeErrCode(w, http.StatusConflict, err.Error(), "binary_replaced")
		case errors.Is(err, ErrNotUpgradable):
			writeErrCode(w, http.StatusConflict, err.Error(), "not_upgradable")
		case err != nil:
			writeErr(w, http.StatusInternalServerError, "Could not start the upgrade. The full error is in the CuliBox log.")
		default:
			writeJSON(w, http.StatusAccepted, job)
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

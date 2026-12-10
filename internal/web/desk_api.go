package web

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/wsroots"
)

// DeskService is Desk, as the routes use it. *desk.Desk satisfies it.
type DeskService interface {
	State() desk.State
	// Inspect looks at any path under Desk's lock, without writing in the folder (see desk.Desk.Inspect).
	Inspect(path string) desk.State
	Create(path string) (desk.State, error)
	Repair() (desk.State, error)
	// OneClick is the stored one-click profile ("" = Desk's own); SetOneClick
	// writes it (the route checks that the profile exists).
	OneClick() string
	SetOneClick(profile string) error
	// ProfileName is the Desk profile's name, "" when there is none.
	ProfileName() string
	GuidesVersion() string
}

var _ DeskService = (*desk.Desk)(nil)

// DeskVM is Desk's part of the box VM (macOS); the server's DeskVM is nil
// elsewhere. The VM restart a share needs ends every running box, so a create
// that needs one is refused while any box runs.
type DeskVM interface {
	// NeedsShare: the VM cannot yet read and write path (not shared, shared
	// read-only, or listed and not applied).
	NeedsShare(path string) (bool, error)
	// LiveFolders names the workspace folders of the boxes a VM restart would
	// end (BoxInfo.Workspace), each once. An error means they cannot be ruled
	// out; the caller treats it as "busy".
	LiveFolders(ctx context.Context) ([]string, error)
	// ShareAndApply lists path as a read & write VM folder and starts the apply
	// that restarts the VM, both audited in actor's name (#427).
	ShareAndApply(path, actor string) (VMApply, error)
}

const (
	deskBrowserOnlyMsg = "changing Desk needs this page's signed-in browser session"
	deskBodyMax        = 16 << 10
	deskKind           = "desk"
	deskFailedMsg      = "Could not change Desk. The full error is in the CuliBox log."
	deskAuditFailedMsg = "Could not record this change in the audit log, so nothing was changed."
	deskVMUnknownMsg   = "CuliBox could not check whether boxed sessions are running, so it will not restart the VM. Try again in a moment."
)

// deskStatus is GET /api/desk, and the body of a successful create, repair or
// one-click change.
type deskStatus struct {
	Path   string `json:"path"`
	State  string `json:"state"`
	Reason string `json:"reason"`
	// Profile is the Desk profile's name; "" with Reason set when there is none.
	Profile string `json:"profile"`
	// OneClick is the profile the button starts: the stored one, else Desk's own
	// (so it can name a profile that no longer exists, which the page shows).
	OneClick       string `json:"one_click_profile"`
	GuidesVersion  string `json:"guides_version"`
	NeedsVMRestart bool   `json:"needs_vm_restart"`
	// VMApply is the VM apply a create just started (macOS), else absent.
	VMApply *VMApply `json:"vm_apply,omitempty"`
}

// oneClickProfile is the effective one-click profile: the stored name, else Desk's own.
func (s *Server) oneClickProfile() string {
	if p := s.Desk.OneClick(); p != "" {
		return p
	}
	return s.Desk.ProfileName()
}

func (s *Server) statusOf(st desk.State) deskStatus {
	v := deskStatus{Path: st.Path, State: string(st.Kind), Reason: st.Reason, Profile: s.Desk.ProfileName(),
		OneClick: s.oneClickProfile(), GuidesVersion: s.Desk.GuidesVersion()}
	if v.Profile == "" && v.Reason == "" {
		v.Reason = desk.NeedsClaudeReason
	}
	if s.DeskVM != nil {
		needs, err := s.DeskVM.NeedsShare(st.Path)
		if err != nil {
			log.Printf("desk: reading the VM folders: %v", err)
		}
		v.NeedsVMRestart = err == nil && needs
	}
	return v
}

// deskAudit records one Desk change before it is made; an error means it must
// not be made. No recorder (a bare test server) records nothing.
func (s *Server) deskAudit(action, name, detail string) error {
	if s.CredAudit == nil {
		return nil
	}
	return s.CredAudit.RecordCred(broker.CredEvent{Action: action, Kind: deskKind, Name: name, Actor: storeActor, Detail: detail})
}

// writeDeskErr maps a Desk error to its coded reply. The sentences of the
// desk package are full sentences for the user; anything else is fixed copy.
func writeDeskErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, desk.ErrForeign):
		writeErrCode(w, http.StatusConflict, err.Error(), "desk_foreign")
	case errors.Is(err, desk.ErrInvalid):
		writeErrCode(w, http.StatusConflict, err.Error(), "desk_invalid")
	case errors.Is(err, desk.ErrNotReady):
		writeErrCode(w, http.StatusConflict, err.Error(), "desk_not_ready")
	case errors.Is(err, desk.ErrGuides):
		writeErrCode(w, http.StatusInternalServerError, err.Error(), "desk_guides")
	default:
		log.Printf("desk: %v", err)
		writeErr(w, http.StatusInternalServerError, deskFailedMsg)
	}
}

// writeDeskState answers a state that is Foreign or Invalid before anything was
// attempted, with the same codes writeDeskErr gives.
func writeDeskState(w http.ResponseWriter, st desk.State) bool {
	switch st.Kind {
	case desk.Foreign:
		writeErrCode(w, http.StatusConflict, st.Reason, "desk_foreign")
		return true
	case desk.Invalid:
		writeErrCode(w, http.StatusConflict, st.Reason, "desk_invalid")
		return true
	}
	return false
}

// decodeDeskBody reads an optional JSON object: an empty body is {}.
func decodeDeskBody(w http.ResponseWriter, r *http.Request, v any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, deskBodyMax))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return false
	}
	if strings.TrimSpace(string(raw)) == "" {
		return true
	}
	rr := r.Clone(r.Context())
	rr.Body = io.NopCloser(strings.NewReader(string(raw)))
	return decodeVMBody(w, rr, v)
}

// handleDesk serves GET /api/desk.
func (s *Server) handleDesk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, s.statusOf(s.Desk.State()))
}

// reapplyProfiles hands the launcher the profiles again, so the Desk profile's
// folder follows a Desk that was just made or repaired. It runs after the
// desk's own lock is released: ProfileManager's mutex is taken first on the
// Desk-save path, and the opposite order would deadlock.
func (s *Server) reapplyProfiles() {
	if s.Profiles != nil {
		s.Profiles.Reapply()
	}
}

// handleDeskCreate serves POST /api/desk/create {path?}. Order: look at the
// folder and (macOS) the running boxes first and refuse before anything is
// made; then make Desk, add it to the workspace roots, and share it with the VM.
func (s *Server) handleDeskCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !browserOnly(w, r, deskBrowserOnlyMsg) {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if !decodeDeskBody(w, r, &req) {
		return
	}
	target := req.Path
	if target == "" {
		target = s.Desk.State().Path
	}
	// The first check, for the default and an explicit folder alike: refuse a
	// foreign or unusable one before the VM is asked or an audit row is written.
	st := s.Desk.Inspect(target)
	if writeDeskState(w, st) {
		return
	}
	needsShare := false
	if s.DeskVM != nil {
		var err error
		if needsShare, err = s.DeskVM.NeedsShare(target); err != nil {
			log.Printf("desk: reading the VM folders: %v", err)
			writeErr(w, http.StatusInternalServerError, deskFailedMsg)
			return
		}
		if needsShare && s.refuseWhileBoxesRun(w, r.Context()) {
			return
		}
	}
	if st.Kind != desk.Ours {
		if err := s.deskAudit("desk.create", target, ""); err != nil {
			log.Printf("desk: audit: %v", err)
			writeErr(w, http.StatusServiceUnavailable, deskAuditFailedMsg)
			return
		}
	}
	made, err := s.Desk.Create(req.Path)
	if err != nil {
		writeDeskErr(w, err)
		return
	}
	s.reapplyProfiles()
	if s.Roots != nil {
		if _, err := s.Roots.Add(made.Path, storeActor); err != nil && !errors.Is(err, wsroots.ErrCovered) {
			log.Printf("desk: adding %s to the workspace roots: %v", made.Path, err)
			writeErr(w, http.StatusInternalServerError, "Desk was made at "+made.Path+", but adding it to Files failed. The full error is in the CuliBox log. Press Create again to retry.")
			return
		}
	}
	v := s.statusOf(made)
	if s.DeskVM != nil && needsShare {
		job, err := s.DeskVM.ShareAndApply(made.Path, spawnActor(r))
		if err != nil {
			// Desk stays: the next click retries the share (NeedsShare is still true).
			log.Printf("desk: sharing %s with the box VM: %v", made.Path, err)
			writeErr(w, http.StatusInternalServerError, "Desk was made at "+made.Path+", but sharing it with the box VM failed: "+deskShareReason(err)+" Press Create again to retry.")
			return
		}
		v.VMApply = &job
	}
	writeJSON(w, http.StatusOK, v)
}

// deskShareReason is the sentence for a failed VM share: the box VM folder
// service's own text where it is safe to show, else fixed copy.
func deskShareReason(err error) string {
	switch {
	case errors.Is(err, ErrNotRecorded):
		return ErrNotRecorded.Error()
	case errors.Is(err, ErrApplyNotRecorded):
		return ErrApplyNotRecorded.Error()
	case errors.Is(err, ErrApplyRunning), errors.Is(err, ErrListCorrupt), errors.Is(err, ErrVMNotSetUp), errors.Is(err, ErrSharesChanged):
		return err.Error() + "."
	}
	return "the full error is in the CuliBox log."
}

// refuseWhileBoxesRun answers 409 desk_vm_busy and returns true when a VM
// restart would end running boxes, or when they cannot be ruled out.
func (s *Server) refuseWhileBoxesRun(w http.ResponseWriter, ctx context.Context) bool {
	folders, err := s.DeskVM.LiveFolders(ctx)
	switch {
	case err != nil:
		log.Printf("desk: listing the running boxes: %v", err)
		writeErrCode(w, http.StatusConflict, deskVMUnknownMsg, "desk_vm_busy")
		return true
	case len(folders) > 0:
		named := make([]string, len(folders))
		for i, f := range folders {
			named[i] = homeTilde(s.Home, f)
		}
		writeErrCode(w, http.StatusConflict, "End these boxed sessions first: "+strings.Join(named, ", ")+" (the VM restart would end them).", "desk_vm_busy")
		return true
	}
	return false
}

// deskBusyMsg is the 409 for a Repair while a boxed session runs in Desk (#400).
const deskBusyMsg = "End the Desk sessions first: Repair replaces Desk's marker, and a running Desk box would then hold it writable."

// refuseWhileDeskSessionsRun answers 409 desk_busy and returns true when a
// live boxed session works in Desk's folder or below it, or in a folder that
// contains Desk (that box mounts the marker read-only too, see desk.Holds).
// Repair removes the marker and writes a new file, so the box's read-only bind
// on the old one would detach and leave the marker writable in the box (#400).
// Ended and host sessions hold no bind.
func (s *Server) refuseWhileDeskSessionsRun(w http.ResponseWriter, deskPath string) bool {
	if s.API == nil || s.API.Sessions == nil || deskPath == "" {
		return false
	}
	roots := []string{filepath.Clean(deskPath)}
	if real, err := filepath.EvalSymlinks(deskPath); err == nil && real != roots[0] {
		roots = append(roots, real)
	}
	for _, in := range s.API.Sessions.List() {
		if in.Exited || in.Runtime != "box" {
			continue
		}
		for _, cwd := range []string{in.Cwd, in.CwdResolved} {
			if cwd != "" && (underAny(roots, cwd) || desk.Holds(deskPath, cwd, desk.FoldCase)) {
				writeErrCode(w, http.StatusConflict, deskBusyMsg, "desk_busy")
				return true
			}
		}
	}
	return false
}

// underAny reports whether p is one of roots or below one, by whole components.
func underAny(roots []string, p string) bool {
	p = filepath.Clean(p)
	for _, r := range roots {
		rel, err := filepath.Rel(r, p)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// homeTilde is p with home spelled ~ when it is inside home, else p as it is.
func homeTilde(home, p string) string {
	if home != "" && strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

// handleDeskRepair serves POST /api/desk/repair: a new marker for a Desk that
// desk.json records, changing nothing else.
func (s *Server) handleDeskRepair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !browserOnly(w, r, deskBrowserOnlyMsg) {
		return
	}
	st := s.Desk.State()
	if s.refuseWhileDeskSessionsRun(w, st.Path) {
		return
	}
	if st.Kind == desk.Invalid {
		if err := s.deskAudit("desk.repair", st.Path, ""); err != nil {
			log.Printf("desk: audit: %v", err)
			writeErr(w, http.StatusServiceUnavailable, deskAuditFailedMsg)
			return
		}
	}
	made, err := s.Desk.Repair()
	if err != nil {
		writeDeskErr(w, err)
		return
	}
	s.reapplyProfiles()
	writeJSON(w, http.StatusOK, s.statusOf(made))
}

// handleDeskOneClick serves PUT /api/desk/one-click {profile}: which profile
// the Desk button starts. "" is Desk's own profile.
func (s *Server) handleDeskOneClick(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !browserOnly(w, r, deskBrowserOnlyMsg) {
		return
	}
	var req struct {
		Profile string `json:"profile"`
	}
	if !decodeDeskBody(w, r, &req) {
		return
	}
	profile := req.Profile
	if profile != "" {
		if s.Profiles == nil {
			writeErr(w, http.StatusInternalServerError, deskFailedMsg)
			return
		}
		if _, ok := s.Profiles.Get(profile); !ok {
			writeErr(w, http.StatusBadRequest, "Profile "+shortName(profile)+" does not exist")
			return
		}
		if profile == s.Desk.ProfileName() {
			profile = "" // empty is Desk's own, whatever it is called later
		}
	}
	st := s.Desk.State()
	if err := s.deskAudit("desk.one_click", st.Path, profile); err != nil {
		log.Printf("desk: audit: %v", err)
		writeErr(w, http.StatusServiceUnavailable, deskAuditFailedMsg)
		return
	}
	if err := s.Desk.SetOneClick(profile); err != nil {
		writeDeskErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.statusOf(s.Desk.State()))
}

// shortName is a name for an error line: at most 80 characters.
func shortName(n string) string {
	if utf8.RuneCountInString(n) <= 80 {
		return n
	}
	return string([]rune(n)[:80]) + "..."
}

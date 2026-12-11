package web

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/culiops/culibox/internal/health"
)

// VMStateCached is the VM state word GET /api/vm-state serves ("running",
// "stopped", ""), through the same 15 s cache and single call in flight. The
// health service asks it instead of the raw hook so a sample and the page share
// one colima call. nil VMState (no VM) and an ended ctx answer "" (unknown).
func (a *API) VMStateCached(ctx context.Context) string {
	if a.VMState == nil {
		return ""
	}
	v, ok := a.vmCache.get(ctx, a.VMState)
	if !ok {
		return ""
	}
	return v
}

// handleHealthDisk serves GET /api/health/disk: the free-space report plus the
// banner disk (null when none). statfs only: no walk, no docker.
func (a *API) handleHealthDisk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if a.Health == nil {
		writeErr(w, http.StatusNotFound, "health not enabled")
		return
	}
	rep := a.Health.Disk()
	var banner *health.Disk
	if d, ok := a.Health.Banner(); ok {
		banner = &d
	}
	writeJSON(w, http.StatusOK, struct {
		health.DiskReport
		Banner *health.Disk `json:"banner"`
	}{rep, banner})
}

// handleHealth serves GET /api/health: the snapshot, and the folders the page
// may show, shortened for display. The folders stay outside the snapshot.
func (a *API) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if a.Health == nil {
		writeErr(w, http.StatusNotFound, "health not enabled")
		return
	}
	// Asking for the snapshot is the fast lease: the sampler runs while the
	// page keeps polling and stops by itself after it goes quiet.
	a.Health.Touch(health.LeaseFast)
	snap := a.Health.Health()
	paths := map[string]string{}
	for k, p := range a.Health.Paths() {
		paths[k] = displayPath(a.Home, p)
	}
	var lib *libraryHealthView
	if a.LibraryUpdates != nil {
		on, offers, look, entries := a.LibraryUpdates()
		lib = &libraryHealthView{On: on, Offers: offers, Look: look, Entries: entries}
	}
	writeJSON(w, http.StatusOK, struct {
		Snapshot health.Snapshot    `json:"snapshot"`
		Paths    map[string]string  `json:"paths"`
		Library  *libraryHealthView `json:"library,omitempty"`
	}{snap, paths, lib})
}

// handleResources serves GET /api/resources: the per-session numbers. Asking
// for it is the slow lease (every 30 s); it never waits for a sample.
func (a *API) handleResources(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if a.Health == nil {
		writeErr(w, http.StatusNotFound, "health not enabled")
		return
	}
	writeJSON(w, http.StatusOK, a.Health.Resources())
}

// handleSessionProcs serves GET /api/sessions/{id}/procs: the session's live
// process list. The id is checked against the route's own id format before the
// service sees it (the service keeps a watch per id it is asked about), and an
// id the service does not know is a 404. Asking renews the fast lease and the
// session's watch; it never waits for a sample.
func (a *API) handleSessionProcs(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if a.Health == nil {
		writeErr(w, http.StatusNotFound, "health not enabled")
		return
	}
	if !sessionIDPathRe.MatchString(id) || id == "." || id == ".." {
		writeErr(w, http.StatusNotFound, "unknown session")
		return
	}
	l, ok := a.Health.Procs(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown session")
		return
	}
	writeJSON(w, http.StatusOK, l)
}

// displayPath shows p as "~/…" when it is under home, else as it is.
func displayPath(home, p string) string {
	if home == "" || p == "" {
		return p
	}
	home = filepath.Clean(home)
	if home == "/" || home == "." {
		return p
	}
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

// libraryHealthView is the Library's part of GET /api/health (slice 1c).
// Offers and Look are counted independently, each from the row's state (an
// offer needs a reached check within library.OfferFresh, so today no row is
// in both); they are not meant to add up to a number of rows.
type libraryHealthView struct {
	On      bool `json:"on"`
	Offers  int  `json:"offers"`
	Look    int  `json:"look"`
	Entries int  `json:"entries"`
}

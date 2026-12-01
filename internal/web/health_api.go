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
	writeJSON(w, http.StatusOK, struct {
		Snapshot health.Snapshot   `json:"snapshot"`
		Paths    map[string]string `json:"paths"`
	}{snap, paths})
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

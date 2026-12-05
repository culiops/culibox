package web

import "net/http"

// ConfigState is what GET /api/config-state answers: which top-level keys of
// config.json differ from what this serve started with (they apply after a
// restart), or why the file cannot be used. It carries key names and the start
// check's error text with the quoted values hidden, except entry names, short
// undefined references and the validator's fixed words. Values a message writes
// without quotes still show; scrubMessage (cmd/culibox/configwatch.go) lists
// them.
type ConfigState struct {
	// Changed is the sorted key names added, removed or edited since start; at
	// most 50. Empty (never null) when nothing waits for a restart.
	Changed []string `json:"changed"`
	// Error is why the file would not load now (at most 300 characters).
	Error string `json:"error,omitempty"`
	// Restart is the command that restarts this serve ("" for a hand-run one).
	Restart string `json:"restart,omitempty"`
}

// handleConfigState serves GET /api/config-state from the ConfigState hook.
func (s *Server) handleConfigState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.ConfigState == nil {
		writeErr(w, http.StatusNotFound, "config state is unavailable")
		return
	}
	st := s.ConfigState()
	if st.Changed == nil {
		st.Changed = []string{}
	}
	writeJSON(w, http.StatusOK, st)
}

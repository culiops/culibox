package web

import (
	"net/http"
	"time"

	"github.com/culiops/culibox/internal/modelcatalog"
)

// modelsView is GET /api/models: the model list the daemon last read, how that
// read went (a class, "" when the list was never asked for) and when.
type modelsView struct {
	Models    []modelcatalog.Model `json:"models"`
	State     string               `json:"state"`
	CheckedAt time.Time            `json:"checkedAt"`
}

// handleModels serves GET /api/models. It only reads what the daemon holds: no
// request is made to the provider here, and no account token is touched.
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var m modelcatalog.Models
	if s.ModelList != nil {
		m = s.ModelList()
	}
	v := modelsView{Models: m.Models, State: m.State, CheckedAt: m.CheckedAt}
	if v.Models == nil {
		v.Models = []modelcatalog.Model{}
	}
	writeJSON(w, http.StatusOK, v)
}

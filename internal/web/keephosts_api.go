package web

import (
	"net/http"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
)

// KeepHostsSource is the egress audit as the keep-hosts route reads it
// (egress.Audit): the websites a profile's sessions reached since a time.
type KeepHostsSource interface {
	AllowedHostsFor(profile string, since time.Time) (uses []egress.HostUse, history bool, err error)
}

// keepHostsWindow is how far back the keep-hosts route reads; the configured
// audit retention (Server.AuditRetentionDays) can only shorten it.
const keepHostsWindow = 30 * 24 * time.Hour

// keepHostsRoute splits <profile>/keep-hosts. A profile name has no "/", so it
// cannot be mistaken for one.
func keepHostsRoute(p string) (profile string, ok bool) {
	profile, found := strings.CutSuffix(p, "/keep-hosts")
	return profile, found && profile != "" && !strings.Contains(profile, "/")
}

type keepHostView struct {
	Host  string `json:"host"`
	Count int    `json:"count"`
	Last  string `json:"last"` // RFC 3339
}

// handleKeepHosts is POST /api/profiles/{name}/keep-hosts {the draft profile}:
// the websites the project's box sessions reached in the last 30 days (capped by
// the audit retention) that its draft bindings would cut off. Answers
// {hosts: [{host, count, last}], history, truncated}: history says the project
// has any egress row in the window (so the panel can tell "no network use" from
// "nothing to keep"), truncated says the list was cut to the room left under
// config.MaxEgressAllow. The draft is only read, for the bindings it is about to
// save: nothing is validated for saving and nothing is written. Same auth and
// CSRF guard as every profile route (csrfGuard wraps the protected mux).
func (s *Server) handleKeepHosts(w http.ResponseWriter, r *http.Request, profile string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if _, ok := s.Profiles.Get(profile); !ok {
		writeErr(w, http.StatusNotFound, "no such profile")
		return
	}
	doc, err := decodeProfile(w, r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	hosts := []keepHostView{}
	reply := func(history, truncated bool) {
		writeJSON(w, http.StatusOK, map[string]any{"hosts": hosts, "history": history, "truncated": truncated})
	}
	if s.KeepHosts == nil {
		reply(false, false)
		return
	}
	window := keepHostsWindow
	if d := s.AuditRetentionDays; d > 0 && time.Duration(d)*24*time.Hour < window {
		window = time.Duration(d) * 24 * time.Hour
	}
	uses, history, err := s.KeepHosts.AllowedHostsFor(profile, time.Now().Add(-window))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the egress audit")
		return
	}
	draft := doc.AgentConfig
	keep, truncated := egress.KeepCandidates(uses, s.Profiles.DraftBindings(draft), config.MaxEgressAllow-len(draft.EgressAllow))
	for _, u := range keep {
		hosts = append(hosts, keepHostView{Host: u.Host, Count: u.Count, Last: u.Last.UTC().Format(time.RFC3339)})
	}
	reply(history, truncated)
}

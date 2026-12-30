package web

import (
	"log"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/leftover"
)

const leftoversBrowserOnlyMsg = "checking for leftover keys needs this page's signed-in browser session"

// LeftoverSource is what the leftovers route asks the daemon.
type LeftoverSource struct {
	// TokensFor is the launcher's: the entries a project binds.
	TokensFor func(project string) (tokens, pats []config.StaticToken, err error)
	// Getenv reads CuliBox's own environment.
	Getenv func(string) string
}

// leftoversRoute splits <profile>/leftovers. A profile name has no "/", so it
// cannot be mistaken for one.
func leftoversRoute(p string) (profile string, ok bool) {
	profile, found := strings.CutSuffix(p, "/leftovers")
	return profile, found && profile != "" && !strings.Contains(profile, "/")
}

// handleLeftovers is GET /api/profiles/{name}/leftovers: where the variables of
// a Host project's tokens are also given a value (leftover.Result; names, files
// and lines, never a value). Only a project saved as Host with tokens has
// anything looked at. For this page's signed-in browser only: the answer says
// which files of this machine hold keys.
func (s *Server) handleLeftovers(w http.ResponseWriter, r *http.Request, profile string) {
	w.Header().Set("Cache-Control", "no-store")
	// A same-origin GET carries no Origin, which browserOnly asks for.
	if credKindOf(r) != credCookie || !sameOrigin(r) {
		writeErr(w, http.StatusForbidden, leftoversBrowserOnlyMsg)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Leftovers == nil {
		http.NotFound(w, r)
		return
	}
	p, ok := s.Profiles.Get(profile)
	if !ok {
		writeErr(w, http.StatusNotFound, "no such profile")
		return
	}
	var names []string
	// The stored runtime, not the effective one: only a project saved as Host
	// is what `culibox env` and a Host session hand its tokens out for.
	if p.Runtime == config.RuntimeHost {
		tokens, _, err := s.Leftovers.TokensFor(profile)
		if err != nil {
			// An answer of "nothing found" would read as "looked and clean".
			log.Printf("leftover keys of %q: %v", profile, err)
			writeErr(w, http.StatusInternalServerError, "could not tell which variables this project's tokens set")
			return
		}
		for _, t := range tokens {
			for _, n := range t.Env {
				// A token that reads its value from the variable it sets has its
				// source there, not a copy to remove. Another token's stored
				// value for the same variable is still looked for.
				if t.Value.Type != "env" || t.Value.Var != n {
					names = append(names, n)
				}
			}
		}
	}
	// The project's folder as a start takes it (API.ProfileCwd, then Spawn).
	folder := strings.TrimSpace(p.DefaultCwd)
	if folder != "" {
		if abs, err := filepath.Abs(folder); err == nil {
			folder = abs
		}
	}
	// With no names, Find opens nothing.
	writeJSON(w, http.StatusOK, leftover.Find(names, leftover.Options{Home: s.Home, Project: folder, Getenv: s.Leftovers.Getenv}))
}

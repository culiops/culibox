package web

import (
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/culiops/culibox/internal/box"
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

// envSourced is every variable that a token defined in this CuliBox reads its
// value from, whichever project binds the token.
func (m *ProfileManager) envSourced() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]bool{}
	for _, t := range m.tokens {
		if t.Value.Type == "env" {
			out[t.Value.Var] = true
		}
	}
	return out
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
		// A variable some token reads its value from is a source, not a copy to
		// remove: the page's advice must never break a token.
		sources := s.Profiles.envSourced()
		for _, t := range tokens {
			for _, n := range t.Env {
				if !sources[n] {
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
	o := leftover.Options{Home: s.Home, Project: folder, Getenv: s.Leftovers.Getenv}
	// A folder on a network mount that stopped answering would hold this request,
	// and one more for each view of the page: it is looked at first, with a time
	// limit, and then left alone.
	if len(names) > 0 && folder != "" {
		_, err := box.ListFolder(box.ToolReads, folder, func() (os.FileInfo, error) { return os.Stat(folder) })
		if errors.Is(err, box.ErrFolderNoAnswer) {
			o.Project, o.NoAnswer = "", folder
		}
	}
	// With no names, Find opens nothing.
	writeJSON(w, http.StatusOK, leftover.Find(names, o))
}

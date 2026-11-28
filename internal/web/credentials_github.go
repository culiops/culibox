package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/ghapp"
	"github.com/culiops/culibox/internal/secretstore"
)

// GitHubAppService is the credentials screen's use of the host's GitHub App
// minter (*ghapp.Minter). It exists only while the broker runs. Its errors
// can carry GitHub's own text: the routes map them to fixed sentences.
type GitHubAppService interface {
	// Installation returns the id of app's installation on owner, or a
	// *ghapp.NotInstalledError.
	Installation(ctx context.Context, app, owner string) (int64, error)
	// Repos lists the repositories app's installation on owner reaches. Its
	// read-only metadata token is revoked before it returns.
	Repos(ctx context.Context, app, owner string) (ghapp.RepoList, error)
}

// ghReposTimeout bounds one repositories listing: the installation lookup,
// the token, every page of the list and the revoke.
const ghReposTimeout = 20 * time.Second

// ghLocalReason is the fixed sentence for a failure that happened on this
// machine before or instead of any GitHub answer (the store is locked, the
// Keychain or the store directory could not be read). ok is false for
// everything else. It never carries GitHub's text or a host path.
func ghLocalReason(err error) (reason string, ok bool) {
	var unavailable *secretstore.UnavailableError
	switch {
	case errors.Is(err, credref.ErrLocked):
		return "the credential store is locked", true
	case errors.As(err, &unavailable) && unavailable.Kind == secretstore.KindStoreUnreadable:
		return "the credential store could not be read", true
	case errors.As(err, &unavailable):
		return "the Keychain could not be read", true
	}
	return "", false
}

// ghReason is the fixed sentence for why a GitHub App call could not be made.
func ghReason(err error) string {
	if reason, ok := ghLocalReason(err); ok {
		return reason
	}
	return "GitHub could not be reached"
}

// credAppRepos is POST .../github-apps/{name}/repos: the repositories the
// App's installation on an owner reaches, for the profile page's "Choose from
// GitHub". The audit row is written before the GitHub call; the answer is
// repository names only.
func (s *Server) credAppRepos(w http.ResponseWriter, r *http.Request, name string) {
	if s.CredGitHub == nil {
		writeNoBroker(w)
		return
	}
	merged, _ := s.Creds.Merged()
	if !slices.ContainsFunc(merged.GitHubApps, func(a config.GitHubApp) bool { return a.Name == name }) {
		writeErr(w, http.StatusNotFound, "no such GitHub App")
		return
	}
	var req struct {
		Owner string `json:"owner"`
	}
	if !decodeCredJSON(w, r, &req) {
		return
	}
	if !config.ValidGitHubOwner(req.Owner) {
		writeErr(w, http.StatusBadRequest, "owner must be a GitHub login")
		return
	}
	if wait, ok := s.ghLimit.allow(); !ok {
		writeRateLimitedFor(w, wait, "GitHub")
		return
	}
	if !s.credAuditKind(w, credfile.KindGitHubApp, broker.CredGitHubReposListed, name+" "+req.Owner) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ghReposTimeout)
	defer cancel()
	list, err := s.CredGitHub.Repos(ctx, name, req.Owner)
	if err != nil {
		writeGitHubReposErr(w, name, req.Owner, err)
		return
	}
	names := list.Names
	if names == nil {
		names = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": names, "truncated": list.Truncated})
}

// writeGitHubReposErr maps a listing failure to a fixed answer. GitHub's own
// text goes to the log only.
func writeGitHubReposErr(w http.ResponseWriter, app, owner string, err error) {
	var ni *ghapp.NotInstalledError
	switch {
	case errors.As(err, &ni):
		body := map[string]string{
			"error": "the GitHub App \"" + app + "\" is not installed on " + owner,
			"code":  "not_installed",
		}
		if ghapp.ValidInstallURL(ni.InstallURL) {
			body["install_url"] = ni.InstallURL
		}
		writeJSON(w, http.StatusNotFound, body)
	case errors.Is(err, credref.ErrLocked):
		writeErrCode(w, http.StatusLocked, "the credential store is locked; unlock it and try again", "store_locked")
	default:
		log.Printf("credentials: github repos: %v", err)
		if reason, ok := ghLocalReason(err); ok {
			// Not GitHub's doing: say what failed here, not that GitHub did.
			writeErr(w, http.StatusBadGateway, "could not list the repositories ("+reason+"); fix that and try again")
			return
		}
		writeErr(w, http.StatusBadGateway, "could not list the repositories on GitHub; try again")
	}
}

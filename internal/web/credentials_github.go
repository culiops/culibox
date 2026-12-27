package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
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
	// AppAccess is what app still lacks of want on owner. Its result means
	// nothing beside an error. It mints no token.
	AppAccess(ctx context.Context, app, owner string, want map[string]string) (ghapp.AppAccess, error)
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

// GitHubNotInstalledError is a profile save refused because a GitHub App
// owner entry names an owner the App is definitely not installed on. Index is
// the entry's place in github.owners. InstallURL is kept only when it has the
// App install page's shape.
type GitHubNotInstalledError struct {
	Index                  int
	App, Owner, InstallURL string
}

func (e *GitHubNotInstalledError) Error() string {
	msg := "the GitHub App \"" + e.App + "\" is not installed on " + e.Owner + "; "
	if u := e.installURL(); u != "" {
		return msg + "install it at " + u + ", then save again"
	}
	return msg + "install it from the App's page on GitHub, then save again"
}

// installURL is InstallURL when it is the App install page's shape, else "".
func (e *GitHubNotInstalledError) installURL() string {
	if ghapp.ValidInstallURL(e.InstallURL) {
		return e.InstallURL
	}
	return ""
}

// ghUncheckedWarning is the save warning for an owner whose App installation
// could not be checked: the save stands.
func ghUncheckedWarning(app, owner, reason string) string {
	return "the GitHub App \"" + app + "\" was not checked for " + owner + " (" + reason + "); if it is not installed there, sessions get no GitHub token"
}

// githubInstallCheck asks GitHub whether each App owner entry p adds is
// installed. prev is the stored profile a PUT replaces (nil for a create): an
// (App, owner) pair it already holds is not checked again. Only a definite "not
// installed" is an error; a check that cannot run (GitHub unreachable, the
// store locked, the call budget spent) is a warning and the save stands. All
// the calls share one ghReposTimeout and the ghLimit budget. Nothing is checked
// when the host has no GitHub App service.
func (s *Server) githubInstallCheck(ctx context.Context, p config.AgentConfig, prev *config.AgentConfig) ([]string, error) {
	if s.CredGitHub == nil || p.GitHub == nil {
		return nil, nil
	}
	held := func(app, owner string) bool {
		if prev == nil || prev.GitHub == nil {
			return false
		}
		return slices.ContainsFunc(prev.GitHub.Owners, func(o config.GitHubOwner) bool {
			return o.App == app && strings.EqualFold(o.Owner, owner)
		})
	}
	ctx, cancel := context.WithTimeout(ctx, ghReposTimeout)
	defer cancel()
	var warnings []string
	var seen []string
	for i, o := range p.GitHub.Owners {
		if o.App == "" || !config.ValidGitHubOwner(o.Owner) || held(o.App, o.Owner) {
			continue
		}
		key := o.App + "\x00" + strings.ToLower(o.Owner)
		if slices.Contains(seen, key) {
			continue
		}
		seen = append(seen, key)
		if ctx.Err() != nil {
			// The 20 s are spent (or the caller left): no more budget for this save.
			log.Printf("profile %q: GitHub App %q on %s: could-not-check (time spent)", p.Name, o.App, o.Owner)
			warnings = append(warnings, ghUncheckedWarning(o.App, o.Owner, ghReason(ctx.Err())))
			continue
		}
		if _, ok := s.ghLimit.allow(); !ok {
			log.Printf("profile %q: GitHub App %q on %s: could-not-check (call budget spent)", p.Name, o.App, o.Owner)
			warnings = append(warnings, ghUncheckedWarning(o.App, o.Owner, "too many GitHub calls just now"))
			continue
		}
		_, err := s.CredGitHub.Installation(ctx, o.App, o.Owner)
		if err == nil {
			log.Printf("profile %q: GitHub App %q on %s: installed", p.Name, o.App, o.Owner)
			continue
		}
		if errors.Is(err, ghapp.ErrNotInstalled) {
			log.Printf("profile %q: GitHub App %q on %s: not-installed", p.Name, o.App, o.Owner)
			e := &GitHubNotInstalledError{Index: i, App: o.App, Owner: o.Owner}
			var ni *ghapp.NotInstalledError
			if errors.As(err, &ni) && ghapp.ValidInstallURL(ni.InstallURL) {
				e.InstallURL = ni.InstallURL
			}
			return nil, e
		}
		log.Printf("profile %q: GitHub App %q on %s: could-not-check: %v", p.Name, o.App, o.Owner, err)
		warnings = append(warnings, ghUncheckedWarning(o.App, o.Owner, ghReason(err)))
	}
	return warnings, nil
}

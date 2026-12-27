package ghapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/culiops/culibox/internal/config"
)

// ErrSuspended says the owner or GitHub has suspended the installation: what it
// holds gets no token, so it is not granted.
var ErrSuspended = errors.New("the GitHub App's installation for this owner is suspended on GitHub")

// AppAccess is what a GitHub App still lacks on one owner. All is granted when
// Missing is empty.
type AppAccess struct {
	// Missing lists, sorted, the wanted permissions the owner's installation
	// does not hold.
	Missing []string
	// AppAsks says the App asks for every one of Missing, so only the owner has
	// to accept. It is true when nothing is missing.
	AppAsks bool
	// The page of the next step, never both: SettingsURL to add the permission
	// to the App (AppAsks is false), AcceptURL to accept it for the owner. Both
	// are "" when nothing is missing or no safe address can be built.
	SettingsURL, AcceptURL string
}

// AppAccess compares want with what app asks for and what owner has accepted.
// It reads GitHub on every call and leaves the installation and slug caches
// alone. An App that is not installed on owner is a *NotInstalledError, a
// suspended installation is ErrSuspended; any other error means it could not be
// checked.
//
// Unproven against the live API: a permission the App asks for and the owner
// has not accepted yet is in GET /app and not in the installation.
func (m *Minter) AppAccess(ctx context.Context, app, owner string, want map[string]string) (AppAccess, error) {
	if len(want) == 0 {
		return AppAccess{}, errors.New("an access check needs at least one permission")
	}
	wanted := slices.Sorted(maps.Keys(want))
	for _, k := range wanted {
		if !config.GitHubAppPermissionAllowed(k, want[k]) {
			return AppAccess{}, fmt.Errorf("permission %q cannot be %q: an app may only \"read\"", k, want[k])
		}
	}
	_, jwt, err := m.appJWT(app, owner)
	if err != nil {
		return AppAccess{}, err
	}
	self, err := m.client.appInfo(ctx, jwt)
	if err != nil {
		return AppAccess{}, err
	}
	in, err := m.client.findInstallation(ctx, jwt, owner)
	if errors.Is(err, ErrNotInstalled) {
		return AppAccess{}, &NotInstalledError{Owner: owner, InstallURL: InstallURL(self.Slug)}
	}
	if err != nil {
		return AppAccess{}, err
	}
	if in.suspended() {
		return AppAccess{}, ErrSuspended
	}
	var held map[string]string
	if json.Unmarshal(in.Permissions, &held) != nil || held == nil {
		return AppAccess{}, &APIError{Status: http.StatusOK, Msg: "malformed installations response"}
	}

	res := AppAccess{AppAsks: true}
	for _, k := range wanted {
		if !reads(held[k]) {
			res.Missing = append(res.Missing, k)
			res.AppAsks = res.AppAsks && reads(self.Permissions[k])
		}
	}
	switch {
	case len(res.Missing) == 0:
	case res.AppAsks:
		res.AcceptURL = acceptURL(in.account(), in.ID)
	default:
		res.SettingsURL = settingsURL(self.Owner, self.Slug)
	}
	return res, nil
}

// reads reports whether a permission at level can read.
func reads(level string) bool { return level == "read" || level == "write" }

// The two pages below are built from checked parts only; GitHub's html_url is
// never used. Both paths, and the account types, are unproven against the live
// GitHub.

// settingsURL is the page where owner changes what the App slug asks for.
func settingsURL(owner ghAccount, slug string) string {
	base := settingsBase(owner)
	if base == "" || !slugRe.MatchString(slug) {
		return ""
	}
	return base + "apps/" + slug + "/permissions"
}

// acceptURL is the page of installation id, where account accepts.
func acceptURL(account ghAccount, id int64) string {
	base := settingsBase(account)
	if base == "" || id <= 0 {
		return ""
	}
	return base + "installations/" + strconv.FormatInt(id, 10)
}

// settingsBase is where the settings pages of an account start, "" for a login
// or a type that is not known.
func settingsBase(a ghAccount) string {
	if !config.ValidGitHubOwner(a.Login) {
		return ""
	}
	switch a.Type {
	case "Organization":
		return "https://github.com/organizations/" + a.Login + "/settings/"
	case "User":
		return "https://github.com/settings/"
	}
	return ""
}

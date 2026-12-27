package ghapp

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
)

// MintInput names what a token should cover. Repos are bare repository names
// under Owner.
type MintInput struct {
	App, Owner  string
	Repos       []string
	Permissions map[string]string
	// AppStep marks a token for one step of an app: it may hold a permission
	// that is for apps only, and can only read.
	AppStep bool
	// ClientID is the App's client id the step was approved with. It is read
	// only for an AppStep, which is refused when the App has another one now.
	ClientID string
}

// Minted is a fresh token plus the installation it came from.
type Minted struct {
	Token
	InstallationID int64
}

type installKey struct{ app, owner string }

// NotInstalledError says the App is not installed on Owner. InstallURL is the
// App's install page (a ValidInstallURL), or "" when it could not be read.
// It unwraps to ErrNotInstalled, so errors.Is(err, ErrNotInstalled) holds.
type NotInstalledError struct{ Owner, InstallURL string }

func (e *NotInstalledError) Error() string {
	return "the GitHub App is not installed on " + e.Owner
}

func (e *NotInstalledError) Unwrap() error { return ErrNotInstalled }

// RepoList is the repositories an installation reaches; Truncated says the
// list stopped at the read limit.
type RepoList struct {
	Names     []string
	Truncated bool
}

// revokeTimeout bounds the revoke of a repository-list token, which runs even
// after the caller's context is cancelled.
const revokeTimeout = 5 * time.Second

// Minter turns a MintInput into an installation token. It caches each App's
// loaded key and each (app, owner) installation id; the JWT is signed per call.
type Minter struct {
	apps   map[string]config.GitHubApp
	client Client
	now    func() time.Time

	// apps is guarded by mu with keys and insts: SetApps swaps it while mints run.

	store credref.StoreGetter // backs private_key refs of type "store"; may be nil

	mu    sync.Mutex
	keys  map[string]*rsa.PrivateKey
	insts map[installKey]int64
	slugs map[string]string // App name -> its slug, for the install link
}

func NewMinter(apps []config.GitHubApp, c Client) *Minter {
	m := &Minter{
		apps:   make(map[string]config.GitHubApp, len(apps)),
		client: c,
		now:    time.Now,
		keys:   map[string]*rsa.PrivateKey{},
		insts:  map[installKey]int64{},
		slugs:  map[string]string{},
	}
	for _, a := range apps {
		m.apps[a.Name] = a
	}
	return m
}

// SetApps replaces the App definitions, safe to call while mints are in
// flight (Check and Mint read them under the same lock, so each sees the old
// or the new set, never a mix). A cached key, slug or installation id of an App that
// was removed or redefined is dropped, so the next mint loads from the new
// definition; one still in flight finishes with the copy it already holds.
func (m *Minter) SetApps(apps []config.GitHubApp) {
	next := make(map[string]config.GitHubApp, len(apps))
	for _, a := range apps {
		next[a.Name] = a
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, old := range m.apps {
		if cur, ok := next[name]; !ok || cur != old {
			delete(m.keys, name)
			delete(m.slugs, name)
			for k := range m.insts {
				if k.app == name {
					delete(m.insts, k)
				}
			}
		}
	}
	m.apps = next
}

// Configured reports whether any App is defined. The broker answers "GitHub is
// not configured" while none is, as it did before a minter always existed.
func (m *Minter) Configured() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.apps) > 0
}

// SetStore gives the minter the encrypted store that "store" key references
// read from. Call it before the first mint.
func (m *Minter) SetStore(s credref.StoreGetter) {
	m.mu.Lock()
	m.store = s
	m.mu.Unlock()
}

// key returns the key for app. A file-backed key is loaded once and cached; a
// store-backed key is read on every call and never cached, so a lock or an
// unlock expiry takes effect on the next mint.
func (m *Minter) key(app string) (config.GitHubApp, *rsa.PrivateKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.apps[app]
	if !ok {
		return a, nil, fmt.Errorf("unknown GitHub App %q", app)
	}
	if a.PrivateKey.Type == "store" {
		raw, err := credref.GetStore(m.store, a.PrivateKey.ID)
		if err != nil {
			return a, nil, fmt.Errorf("GitHub App %q: %w", app, err)
		}
		// The PEM has newlines: raw bytes go straight to the parser, never
		// through credref.Value.
		k, err := parseKey(a.PrivateKey.String(), raw)
		if err != nil {
			return a, nil, fmt.Errorf("GitHub App %q: %w", app, err)
		}
		return a, k, nil
	}
	if k, ok := m.keys[app]; ok {
		return a, k, nil
	}
	k, err := LoadKey(a.PrivateKey)
	if err != nil {
		return a, nil, fmt.Errorf("GitHub App %q: %w", app, err)
	}
	m.keys[app] = k
	return a, k, nil
}

// Check reports whether app is configured and its key loads (and caches it).
func (m *Minter) Check(app string) error {
	_, _, err := m.key(app)
	return err
}

// Mint returns an installation token limited to in.Repos and in.Permissions.
func (m *Minter) Mint(ctx context.Context, in MintInput) (Minted, error) {
	if in.Owner == "" || len(in.Repos) == 0 {
		return Minted{}, errors.New("mint needs an owner and at least one repository")
	}
	// Fail closed: an absent permissions object makes the API grant everything
	// the installation has. The same rule as config validation applies: read,
	// or write on contents, pull_requests and issues only; an app step reads.
	if len(in.Permissions) == 0 {
		return Minted{}, errors.New("mint needs an explicit permission set")
	}
	for _, k := range slices.Sorted(maps.Keys(in.Permissions)) {
		v := in.Permissions[k]
		if in.AppStep {
			if !config.GitHubAppPermissionAllowed(k, v) {
				return Minted{}, fmt.Errorf("permission %q cannot be %q: an app step may only \"read\"", k, v)
			}
		} else if !config.GitHubPermissionAllowed(k, v) {
			return Minted{}, fmt.Errorf("permission %q cannot be %q: only %s may be \"write\", every other permission is \"read\"", k, v, strings.Join(config.GitHubWritablePermissions(), ", "))
		}
	}
	a, key, err := m.key(in.App)
	if err != nil {
		return Minted{}, err
	}
	if in.AppStep && (in.ClientID == "" || in.ClientID != a.ClientID) {
		return Minted{}, fmt.Errorf("GitHub App %q is not the one that was approved: approve the app again", in.App)
	}
	jwt, err := SignJWT(key, a.ClientID, m.now())
	if err != nil {
		return Minted{}, err
	}
	ik := installKey{in.App, strings.ToLower(in.Owner)}
	m.mu.Lock()
	id, cached := m.insts[ik]
	m.mu.Unlock()
	switch {
	case cached:
	case in.AppStep:
		// By owner, never through a repository: one that was deleted or renamed
		// must read as a refused token, not as "not installed".
		if id, _, err = m.installation(ctx, a, in.Owner, jwt); err != nil {
			return Minted{}, err
		}
	default:
		id, err = m.client.InstallationID(ctx, jwt, in.Owner, in.Repos[0])
		if errors.Is(err, ErrNotInstalled) {
			return Minted{}, &NotInstalledError{Owner: in.Owner, InstallURL: m.installURL(ctx, a, jwt)}
		}
		if err != nil {
			return Minted{}, err
		}
		// As in installURL: not for an App that SetApps redefined meanwhile.
		m.mu.Lock()
		if m.apps[a.Name] == a {
			m.insts[ik] = id
		}
		m.mu.Unlock()
	}
	tok, err := m.client.CreateToken(ctx, jwt, id, in.Repos, in.Permissions)
	if err != nil {
		// A stale cached id (App uninstalled, then reinstalled) must not stick.
		var ae *APIError
		if cached && errors.As(err, &ae) && ae.Status == 404 {
			m.mu.Lock()
			delete(m.insts, ik)
			m.mu.Unlock()
		}
		return Minted{}, err
	}
	return Minted{Token: tok, InstallationID: id}, nil
}

// installURL is the App's install page, "" on any failure: the link is a
// convenience and never changes the outcome. The slug is cached per App, and
// only while a is still the App's definition: a SetApps that redefined it while
// the lookup ran must not be left with the old App's link.
func (m *Minter) installURL(ctx context.Context, a config.GitHubApp, jwt string) string {
	m.mu.Lock()
	slug, ok := m.slugs[a.Name]
	m.mu.Unlock()
	if !ok {
		var err error
		if slug, err = m.client.AppSlug(ctx, jwt); err != nil {
			return ""
		}
		m.mu.Lock()
		if m.apps[a.Name] == a {
			m.slugs[a.Name] = slug
		}
		m.mu.Unlock()
	}
	return InstallURL(slug)
}

// appJWT signs a short App JWT for app and returns the definition it signed
// with. It refuses an owner that is not a legal GitHub owner first, before the
// key is loaded or any request is made.
func (m *Minter) appJWT(app, owner string) (config.GitHubApp, string, error) {
	if !config.ValidGitHubOwner(owner) {
		return config.GitHubApp{}, "", errors.New("not a valid GitHub owner name")
	}
	a, key, err := m.key(app)
	if err != nil {
		return a, "", err
	}
	jwt, err := SignJWT(key, a.ClientID, m.now())
	return a, jwt, err
}

// installation is Installation with the JWT already signed; cached reports
// that the id came from the Mint cache.
func (m *Minter) installation(ctx context.Context, a config.GitHubApp, owner, jwt string) (id int64, cached bool, err error) {
	ik := installKey{a.Name, strings.ToLower(owner)}
	m.mu.Lock()
	id, cached = m.insts[ik]
	m.mu.Unlock()
	if cached {
		return id, true, nil
	}
	id, err = m.client.FindInstallation(ctx, jwt, owner)
	if errors.Is(err, ErrNotInstalled) {
		return 0, false, &NotInstalledError{Owner: owner, InstallURL: m.installURL(ctx, a, jwt)}
	}
	return id, false, err
}

// Installation returns the id of app's installation on owner, or a
// *NotInstalledError. It reads the cache Mint fills but never writes it:
// Mint's own lookup also proves a repository is visible.
func (m *Minter) Installation(ctx context.Context, app, owner string) (int64, error) {
	a, jwt, err := m.appJWT(app, owner)
	if err != nil {
		return 0, err
	}
	id, _, err := m.installation(ctx, a, owner, jwt)
	return id, err
}

// Repos lists the repositories app's installation on owner reaches. It mints
// a read-only metadata token for the call and revokes it before returning,
// even when the listing failed or ctx was cancelled; the token never leaves
// this function.
func (m *Minter) Repos(ctx context.Context, app, owner string) (RepoList, error) {
	a, jwt, err := m.appJWT(app, owner)
	if err != nil {
		return RepoList{}, err
	}
	id, cached, err := m.installation(ctx, a, owner, jwt)
	if err != nil {
		return RepoList{}, err
	}
	tok, err := m.client.CreateMetadataToken(ctx, jwt, id)
	if err != nil {
		// A stale cached id (App uninstalled, then reinstalled) must not stick.
		var ae *APIError
		if cached && errors.As(err, &ae) && ae.Status == 404 {
			m.mu.Lock()
			delete(m.insts, installKey{app, strings.ToLower(owner)})
			m.mu.Unlock()
		}
		return RepoList{}, err
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
		defer cancel()
		if err := m.client.Revoke(rctx, tok.Value); err != nil {
			log.Printf("ghapp: revoking the repository-list token for %s failed: %v", app, err)
		}
	}()
	names, truncated, err := m.client.ListRepos(ctx, tok.Value)
	if err != nil {
		return RepoList{}, err
	}
	return RepoList{Names: names, Truncated: truncated}, nil
}

// Revoke invalidates an installation token.
func (m *Minter) Revoke(ctx context.Context, token string) error {
	return m.client.Revoke(ctx, token)
}

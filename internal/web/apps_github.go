package web

// An app that reads GitHub, in the apps API: what the preview says of it, the two
// presses that change its project (allow-github and add-repos), and what GitHub says
// is still missing (github-check). Both presses widen what a project may reach, so
// each is bound to what the person saw (a rev) and takes nothing from the body that
// CuliBox does not offer itself.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	appstore "github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/ghapp"
	"github.com/culiops/culibox/internal/store"
)

const (
	appsAllowGitHubOp = "allow-github"
	appsAddReposOp    = "add-repos"
	appsGitHubCheckOp = "github-check"

	// appsAddReposMax is the body of add-repos: some hundred repositories of
	// several owners.
	appsAddReposMax = 64 << 10

	appsProjectChangedMsg = "this project changed since you looked at it; nothing was saved, look at it again"
	appsNoProjectsMsg     = "projects cannot be changed from here"
	appsNoGitHubMsg       = "this app reads nothing on GitHub"

	whyOnToken      = "it is reached with a personal access token: apps need a GitHub App connection"
	whyNotElsewhere = "no other project of yours has it, or this one has it already"

	ghNotAsked    = "GitHub could not be asked now"
	ghNoApps      = "GitHub Apps are off on this machine, so GitHub was not asked"
	ghTooMany     = "too many GitHub calls just now"
	ghPagesPrefix = "https://github.com/"
)

// ghCheckTimeout bounds one github-check, all its owners together. A variable for
// the tests only.
var ghCheckTimeout = ghReposTimeout

// AppsProjects are the projects as the GitHub presses read and change them.
// *ProfileManager is the real one.
type AppsProjects interface {
	// All is every project, GitHubAppClientIDs the client id of each GitHub App
	// that is set up, by its name.
	All() []config.AgentConfig
	GitHubAppClientIDs() map[string]string
	// Unreadable is why the stored projects could not be read, nil when they were.
	Unreadable() error
	// ReadOnly says whether the pages do not change the project.
	ReadOnly(name string) bool
	ChangeGitHub(name, rev string, change func(b *config.GitHubBinding, all []config.AgentConfig) (detail string, err error)) (string, error)
}

// AppRepoElsewhere is a repository that a project does not reach with a GitHub App and
// another project has.
type AppRepoElsewhere struct {
	Repo     string   // owner/repository
	Projects []string // the other projects that have it
	// OnToken: only personal access tokens reach it, or this project's own does.
	OnToken bool
	Apps    []string // the GitHub Apps the other projects reach it with
}

// ---- the preview ----

// appPreviewGitHub is what an app reads on GitHub in a project: these permissions, in
// these repositories. Skipped are the owners on a personal access token, which it never
// reads. Elsewhere are the repositories of other projects that it does not cover, null
// when that is not known. Sessions is what the project's sessions get in a repository
// that is added (sessionsGet), "" when it is not known.
type appPreviewGitHub struct {
	Owners      []appGitHubOwner `json:"owners"`
	Permissions []appPermission  `json:"permissions"`
	Skipped     []string         `json:"skipped"`
	Elsewhere   []appElsewhere   `json:"elsewhere"`
	Sessions    string           `json:"sessions"`
}

type appGitHubOwner struct {
	Owner string   `json:"owner"`
	App   string   `json:"app"`
	Repos []string `json:"repos"`
}

type appPermission struct {
	Key   string `json:"key"`
	Words string `json:"words"`
}

// appElsewhere is a repository of other projects; Why says why add-repos would not take
// it, when CanAdd is false.
type appElsewhere struct {
	Repo     string   `json:"repo"`
	Projects []string `json:"projects"`
	CanAdd   bool     `json:"can_add"`
	Why      string   `json:"why,omitempty"`
}

// projectAt is one read of the projects: the one that was asked for, its revision, and
// all of them. Zero: it is not there, or CuliBox has no projects here.
type projectAt struct {
	rev string
	p   config.AgentConfig
	all []config.AgentConfig
}

func (e *AppsEngine) projectNow(name string) projectAt {
	if e.Projects == nil {
		return projectAt{}
	}
	all := e.Projects.All()
	i := slices.IndexFunc(all, func(p config.AgentConfig) bool { return p.Name == name })
	if i < 0 {
		return projectAt{}
	}
	return projectAt{rev: profileRev(all[i]), p: all[i], all: all}
}

// gitHubReads are the permissions the app declares, to level; empty for an app that
// reads nothing on GitHub.
func gitHubReads(m *manifest.Manifest) map[string]string {
	out := map[string]string{}
	for _, src := range m.Sources {
		if src.GitHub != nil {
			maps.Copy(out, src.GitHub.Permissions)
		}
	}
	return out
}

// permissionViews are these permissions in GitHub's words, by the words: the order in
// which a sentence names them.
func permissionViews(keys []string) []appPermission {
	out := []appPermission{}
	for _, k := range keys {
		out = append(out, appPermission{Key: k, Words: config.GitHubPermissionWords(k)})
	}
	slices.SortFunc(out, func(a, b appPermission) int { return cmp.Or(cmp.Compare(a.Words, b.Words), cmp.Compare(a.Key, b.Key)) })
	return out
}

func (e *AppsEngine) gitHubView(project string, res *needs.Resolution, want map[string]string, at projectAt) *appPreviewGitHub {
	v := &appPreviewGitHub{Owners: []appGitHubOwner{}, Permissions: permissionViews(slices.Sorted(maps.Keys(want))), Skipped: []string{}}
	// Every GitHub source of an app reads the same: the owners of the project.
	if i := slices.IndexFunc(res.Sources, func(st needs.SourceState) bool { return st.GitHub }); i >= 0 {
		for _, o := range res.Sources[i].Owners {
			v.Owners = append(v.Owners, appGitHubOwner{Owner: o.Owner, App: o.App, Repos: append([]string{}, o.Repos...)})
		}
	}
	if at.rev == "" {
		return v
	}
	b := at.p.GitHub
	v.Sessions = sessionsGet(b)
	if b != nil {
		for _, o := range b.Owners {
			if o.Token != "" {
				v.Skipped = append(v.Skipped, o.Owner)
			}
		}
	}
	// Projects that cannot be read are no short list of repositories.
	if e.ReposElsewhere != nil && e.Projects.Unreadable() == nil {
		v.Elsewhere = elsewhereViews(b, e.Projects.GitHubAppClientIDs(), e.ReposElsewhere(at.all, project))
		if e.Projects.ReadOnly(project) {
			for i := range v.Elsewhere {
				if x := &v.Elsewhere[i]; x.CanAdd {
					x.CanAdd, x.Why = false, errProfileReadOnly.Error()
				}
			}
		}
	}
	return v
}

// sessionsGet is what sessions of a project with the binding b may do in a repository
// that add-repos gives it: "write" is pushing code, "issues" writing issues or pull
// requests and no code, "read" neither. The sessions' permissions are one set for all
// owners on a GitHub App, and only those get repositories, so one word is right for each.
// What a personal access token may do besides is not counted.
func sessionsGet(b *config.GitHubBinding) string {
	if b == nil || !slices.ContainsFunc(b.Owners, func(o config.GitHubOwner) bool { return o.Token == "" }) {
		return "read"
	}
	switch may := b.EffectivePermissions(); {
	case may["contents"] == "write":
		return "write"
	case may["issues"] == "write", may["pull_requests"] == "write":
		return "issues"
	}
	return "read"
}

// elsewhereViews says of each repository of list whether the project with the binding b
// can take it as it is, and why not. Only an owner it reaches with the same GitHub App
// as the project that has the repository can, and only up to the most an owner may have:
// when they do not all fit, the first by name do.
func elsewhereViews(b *config.GitHubBinding, clientIDs map[string]string, list []AppRepoElsewhere) []appElsewhere {
	out := []appElsewhere{}
	added := map[string]int{}
	for _, x := range list {
		owner, _, _ := strings.Cut(x.Repo, "/")
		var o config.GitHubOwner
		has := false
		if b != nil {
			o, has = b.OwnerEntry(owner)
		}
		v := appElsewhere{Repo: x.Repo, Projects: append([]string{}, x.Projects...)}
		switch k := strings.ToLower(owner); {
		case x.OnToken:
			v.Why = whyOnToken
		case !has:
			v.Why = "this project has no GitHub connection for " + owner + ": add one in its settings first"
		case o.Token != "":
			v.Why = "this project reaches " + owner + " with a personal access token: apps need a GitHub App connection"
		case clientIDs[o.App] == "":
			v.Why = appGoneWords(o.App, o.Owner)
		case !slices.Contains(x.Apps, o.App):
			v.Why = "this project reaches " + owner + " with another GitHub App, " + o.App
		case len(o.Repos)+added[k] >= config.MaxGitHubRepos:
			v.Why = fmt.Sprintf("a project can have %d repositories of one owner, the most for %s", config.MaxGitHubRepos, owner)
		default:
			v.CanAdd = true
			added[k]++
		}
		out = append(out, v)
	}
	return out
}

func appGoneWords(app, owner string) string {
	return "the GitHub App " + app + ", used for " + owner + ", is no longer set up in CuliBox: add it again"
}

// ---- the presses ----

// errNoGitHub: the app declares no GitHub source.
var errNoGitHub = errors.New(appsNoGitHubMsg)

// repoRefused is a repository that add-repos did not take, and why.
type repoRefused struct {
	Repo string `json:"repo"`
	Why  string `json:"why"`
}

// reposRefused: some repositories cannot be added, so none was.
type reposRefused []repoRefused

func (e reposRefused) Error() string {
	if len(e) == 1 {
		return "nothing was added: " + e[0].Repo + ": " + e[0].Why
	}
	return fmt.Sprintf("nothing was added: %d of these repositories cannot be", len(e))
}

// catalogReads is gitHubReads of the catalog's app, or errNoGitHub.
func (e *AppsEngine) catalogReads(app string) (map[string]string, error) {
	cat := e.Svc.Catalog()
	if cat == nil {
		return nil, apps.ErrNoSuchApp
	}
	a, ok := cat.Get(app)
	if !ok {
		return nil, apps.ErrNoSuchApp
	}
	want := gitHubReads(a.Manifest)
	if len(want) == 0 {
		return nil, errNoGitHub
	}
	return want, nil
}

// writeProjectErr answers a press that did not change the project.
func writeProjectErr(w http.ResponseWriter, err error) {
	var refused reposRefused
	var gh *apps.GitHubNeeded
	switch {
	case errors.As(err, &refused):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "repo_refused", "refused": refused})
	case errors.Is(err, errNoGitHub):
		writeErrCode(w, http.StatusConflict, appsNoGitHubMsg, "no_github")
	case errors.Is(err, ErrProfileChanged):
		writeErrCode(w, http.StatusConflict, appsProjectChangedMsg, "project_changed")
	case errors.Is(err, errProfileReadOnly):
		writeErrCode(w, http.StatusConflict, err.Error(), "project_read_only")
	case errors.Is(err, ErrProfileGone):
		writeAppsErr(w, apps.ErrNoProject)
	case errors.Is(err, apps.ErrNoSuchApp), errors.Is(err, apps.ErrNoProject), errors.As(err, &gh):
		writeAppsErr(w, err)
	case isStoreFailure(err), errors.Is(err, store.ErrChangedOnDisk), errors.Is(err, store.ErrUnreadable):
		writeSaveErr(w, err)
	default:
		// A check of the whole project, in the words its own page has for it.
		writeErrCode(w, http.StatusUnprocessableEntity, "the project could not be saved: "+err.Error(), "project_not_saved")
	}
}

// allowRev is the rev of a problem that allow-github answers: the project at rev, and the
// permissions the problem names. The card asks for the version that was confirmed and the
// preview for the newest one, so the project alone does not say what was on the screen.
// "" without a rev.
func allowRev(rev string, permissions []string) string {
	if rev == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("allow-github\n" + rev + "\n" + strings.Join(slices.Sorted(slices.Values(permissions)), "\n")))
	return hex.EncodeToString(sum[:])
}

// unmetShown is what the project does not meet now, as the two screens with an
// allow-github button say it: the preview of the catalog's version, and the card of the
// confirmed one. errNoGitHub: neither version reads GitHub.
func (e *AppsEngine) unmetShown(project, app string) ([]needs.Unmet, error) {
	_, noGitHub := e.catalogReads(app)
	if noGitHub != nil && !errors.Is(noGitHub, errNoGitHub) {
		return nil, noGitHub
	}
	res, err := e.Svc.Preview(project, app, nil)
	if err != nil {
		return nil, err
	}
	in, err := e.Store.FindInstance(project, app)
	if errors.Is(err, appstore.ErrNotFound) {
		return res.Unmet, noGitHub
	}
	if err != nil {
		return nil, err
	}
	p, err := e.project(project)
	if err != nil {
		return nil, err
	}
	// Stored needs or choices that cannot be read: the card has no such button then.
	m, err := apps.ConfirmedManifest(in)
	if err != nil {
		return res.Unmet, noGitHub
	}
	live, _, err := apps.LiveNeeds(m, p, in)
	if err != nil {
		return res.Unmet, noGitHub
	}
	if len(gitHubReads(m)) > 0 {
		noGitHub = nil
	}
	return slices.Concat(res.Unmet, live.Unmet), noGitHub
}

// allowGitHub is POST …/allow-github {"rev"}: apps of the project may read what the
// problem with this rev names, all of it and nothing else. Its sessions get none of it.
func (e *AppsEngine) allowGitHub(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	var req struct {
		Rev string `json:"rev"`
	}
	if !decodeAppsBody(w, r, &req) {
		return
	}
	if e.Projects == nil {
		writeErrCode(w, http.StatusServiceUnavailable, appsNoProjectsMsg, "projects_unavailable")
		return
	}
	at := e.projectNow(rt.project) // before what is resolved from it, as the screens do
	unmet, err := e.unmetShown(rt.project, rt.app)
	switch {
	case errors.Is(err, errNoGitHub):
		writeProjectErr(w, err)
		return
	case err != nil:
		writeAppsErr(w, err)
		return
	}
	// Without a GitHub App for its owners the permission is of no use: say what is.
	for _, u := range unmet {
		if u.OnGitHub() && u.Kind != needs.UnmetGitHubPermission {
			writeProjectErr(w, &apps.GitHubNeeded{Text: u.Text})
			return
		}
	}
	shown := slices.IndexFunc(unmet, func(u needs.Unmet) bool {
		return u.Fix == needs.FixAllowGitHub && allowRev(at.rev, u.Permissions) == req.Rev
	})
	if shown < 0 {
		writeProjectErr(w, ErrProfileChanged)
		return
	}
	added := unmet[shown].Permissions
	rev, err := e.Projects.ChangeGitHub(rt.project, at.rev, func(b *config.GitHubBinding, _ []config.AgentConfig) (string, error) {
		// What was shown, or nothing: never a part of it.
		if b == nil || !slices.Equal(missingReads(b, added), added) {
			return "", ErrProfileChanged
		}
		if b.AppPermissions == nil {
			b.AppPermissions = map[string]string{}
		}
		var rows []string
		for _, k := range added {
			b.AppPermissions[k] = "read"
			rows = append(rows, k+":read")
		}
		lead := "app_permissions for the app " + rt.app + ": "
		return lead + boundedList(rows, maxProfileDetail-len(lead), "permissions"), nil
	})
	if err != nil {
		writeProjectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rev": rev, "added": permissionViews(added)})
}

// missingReads are those of keys that apps of a project with the binding b do not have
// and may be given. What an app may never have is left out, whatever it asks for.
func missingReads(b *config.GitHubBinding, keys []string) []string {
	have := needs.GitHubAccess{Ceiling: b.AppCeiling()}
	return slices.DeleteFunc(slices.Clone(keys), func(k string) bool {
		return have.Lets(k) || !config.GitHubAppPermissionAllowed(k, "read")
	})
}

// addRepos is POST …/add-repos {"rev","repos"}: the project gets these repositories of
// other projects, each under the owner and the GitHub App it has already. All of them or
// none. Sessions of the project reach them too, with the permissions they have.
func (e *AppsEngine) addRepos(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	var req struct {
		Rev   string   `json:"rev"`
		Repos []string `json:"repos"`
	}
	if !decodeAppsBodyOf(w, r, &req, appsAddReposMax) {
		return
	}
	if len(req.Repos) == 0 {
		writeErr(w, http.StatusBadRequest, "name the repositories to add")
		return
	}
	if e.Projects == nil || e.ReposElsewhere == nil {
		writeErrCode(w, http.StatusServiceUnavailable, appsNoProjectsMsg, "projects_unavailable")
		return
	}
	if _, err := e.catalogReads(rt.app); err != nil {
		writeProjectErr(w, err)
		return
	}
	clientIDs := e.Projects.GitHubAppClientIDs()
	var added []string
	rev, err := e.Projects.ChangeGitHub(rt.project, req.Rev, func(b *config.GitHubBinding, all []config.AgentConfig) (string, error) {
		added = nil
		offered := map[string]appElsewhere{}
		for _, v := range elsewhereViews(b, clientIDs, e.ReposElsewhere(all, rt.project)) {
			offered[strings.ToLower(v.Repo)] = v
		}
		var refused reposRefused
		taken := map[string]bool{}
		for _, name := range req.Repos {
			k := strings.ToLower(name)
			if taken[k] {
				continue
			}
			taken[k] = true
			switch v, ok := offered[k]; {
			case !ok:
				refused = append(refused, repoRefused{Repo: name, Why: whyNotElsewhere})
			case !v.CanAdd:
				refused = append(refused, repoRefused{Repo: v.Repo, Why: v.Why})
			default:
				added = append(added, v.Repo) // as the other project spells it, not the body
			}
		}
		if len(refused) > 0 {
			return "", refused
		}
		for _, full := range added {
			owner, repo, _ := strings.Cut(full, "/")
			for i := range b.Owners {
				if strings.EqualFold(b.Owners[i].Owner, owner) {
					b.Owners[i].Repos = append(b.Owners[i].Repos, repo)
				}
			}
		}
		noun := "repositories"
		if len(added) == 1 {
			noun = "repository"
		}
		lead := fmt.Sprintf("%d %s added for the app %s: ", len(added), noun, rt.app)
		return lead + boundedList(added, maxProfileDetail-len(lead), noun), nil
	})
	if err != nil {
		writeProjectErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rev": rev, "added": added})
}

// ---- what GitHub says ----

// appGitHubCheck is what GitHub says of one owner: State "ok", "app_lacks" (the App does
// not ask for Missing), "not_accepted" (it does, and the owner has not accepted),
// "not_installed", or "unknown", with the reason in Text. URL is the page of the next
// step, "" for none.
type appGitHubCheck struct {
	Owner   string   `json:"owner"`
	State   string   `json:"state"`
	Missing []string `json:"missing"`
	URL     string   `json:"url"`
	Text    string   `json:"text,omitempty"`
}

// appsGitHubCheck is POST …/github-check {}: whether the GitHub App of each owner has
// what the app reads there. It blocks nothing: a turn on is not refused for it. Owners on
// a personal access token are left out. All owners share one ghCheckTimeout, and each
// costs one call of the ghLimit budget. GitHub's own text goes to the log only.
func (s *Server) appsGitHubCheck(w http.ResponseWriter, r *http.Request, rt appsRoute) {
	if !decodeAppsBody(w, r, &struct{}{}) {
		return
	}
	want, err := s.Apps.catalogReads(rt.app)
	if err != nil && !errors.Is(err, errNoGitHub) {
		writeAppsErr(w, err)
		return
	}
	p, err := s.Apps.project(rt.project)
	if err != nil {
		writeAppsErr(w, err)
		return
	}
	out := []appGitHubCheck{}
	if len(want) > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), ghCheckTimeout)
		defer cancel()
		owners := slices.DeleteFunc(slices.Clone(p.GitHub.Owners), func(o needs.GitHubOwner) bool { return o.Token })
		slices.SortFunc(owners, func(a, b needs.GitHubOwner) int {
			return strings.Compare(strings.ToLower(a.Owner), strings.ToLower(b.Owner))
		})
		for _, o := range owners {
			out = append(out, s.checkGitHubOwner(ctx, o, want))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"owners": out})
}

func (s *Server) checkGitHubOwner(ctx context.Context, o needs.GitHubOwner, want map[string]string) appGitHubCheck {
	v := appGitHubCheck{Owner: o.Owner, State: "unknown", Missing: []string{}}
	switch {
	case o.ClientID == "":
		v.Text = appGoneWords(o.App, o.Owner)
		return v
	case s.CredGitHub == nil:
		v.Text = ghNoApps
		return v
	case ctx.Err() != nil: // the time is spent: no more budget for this answer
		v.Text = ghNotAsked
		return v
	}
	if _, ok := s.ghLimit.allow(); !ok {
		v.Text = ghTooMany
		return v
	}
	got, err := s.CredGitHub.AppAccess(ctx, o.App, o.Owner, want)
	// The error first: what comes with one has nothing missing, which reads as granted.
	var ni *ghapp.NotInstalledError
	switch {
	case errors.Is(err, ghapp.ErrNotInstalled):
		v.State = "not_installed"
		if errors.As(err, &ni) && ghapp.ValidInstallURL(ni.InstallURL) {
			v.URL = ni.InstallURL
		}
	case errors.Is(err, ghapp.ErrSuspended):
		v.Text = "the GitHub App " + o.App + " is suspended for " + o.Owner + ": unsuspend it on GitHub"
	case err != nil:
		log.Printf("apps: the GitHub App %q was not checked on %q: %q", o.App, o.Owner, err)
		v.Text = ghNotAsked
		if why, ok := ghLocalReason(err); ok {
			v.Text = why
		}
	case len(got.Missing) == 0:
		v.State = "ok"
	default:
		v.State, v.URL = "app_lacks", got.SettingsURL
		if got.AppAsks {
			v.State, v.URL = "not_accepted", got.AcceptURL
		}
		for _, p := range permissionViews(got.Missing) {
			v.Missing = append(v.Missing, p.Words)
		}
		if !strings.HasPrefix(v.URL, ghPagesPrefix) {
			v.URL = ""
		}
	}
	return v
}

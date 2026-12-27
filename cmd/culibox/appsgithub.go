package main

// The apps engine's side of GitHub: a project's connection as needs reads it,
// and which repositories an app covers. GitHub is asked nothing here: it is all
// in CuliBox's own settings and store.

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/web"
)

const (
	// handledWithin is how long ago another project's last good run may have
	// ended for a repository to be left to it.
	handledWithin = 24 * time.Hour
	// maxElsewhere bounds the repositories an app is told of beside its own.
	maxElsewhere = 2000
	// watcherRuns is how many of an app's newest runs are looked at for its last
	// normal one. Behind more trials than that it counts as none.
	watcherRuns = 20
)

// appsGitHubAccess is a project's GitHub connection as needs sees it. An owner
// on a personal token has no App, and one whose App is not set up any more has no
// client id: needs says what either means.
func appsGitHubAccess(b *config.GitHubBinding, clientIDs map[string]string) needs.GitHubAccess {
	if b == nil {
		return needs.GitHubAccess{}
	}
	out := needs.GitHubAccess{Ceiling: b.AppCeiling()}
	for _, o := range b.Owners {
		n := needs.GitHubOwner{Owner: o.Owner, Repos: slices.Clone(o.Repos)}
		if o.Token != "" {
			n.Token = true
		} else {
			n.App, n.ClientID = o.App, clientIDs[o.App]
		}
		out.Owners = append(out.Owners, n)
	}
	return out
}

// byRepo orders repositories by name. GitHub does not tell names apart by letter
// case; the case only decides which of two spellings comes first.
func byRepo(a, b string) int {
	return cmp.Or(strings.Compare(strings.ToLower(a), strings.ToLower(b)), strings.Compare(a, b))
}

// fullNames are an owner's repositories as "owner/name", in order, each once.
func fullNames(o config.GitHubOwner) []string {
	var out []string
	for _, r := range o.Repos {
		out = append(out, o.Owner+"/"+r)
	}
	slices.SortFunc(out, byRepo)
	return slices.CompactFunc(out, strings.EqualFold)
}

// repoElsewhere is a repository that is not covered in a project.
type repoElsewhere struct {
	repo    string   // as the first project by name spells it
	here    bool     // the project has it too, on a personal token
	others  []string // the other projects that have it
	onToken []string // the projects that reach it with a personal token, this one too
	apps    []string // the GitHub Apps the other projects reach it with
}

// appsReposElsewhere are the repositories of every project that the named one
// does not reach with a GitHub App, sorted.
func appsReposElsewhere(all []config.AgentConfig, project string) []repoElsewhere {
	all = slices.Clone(all)
	slices.SortFunc(all, func(a, b config.AgentConfig) int { return strings.Compare(a.Name, b.Name) })
	covered, found := map[string]bool{}, map[string]*repoElsewhere{}
	for _, p := range all {
		if p.GitHub == nil {
			continue
		}
		for _, o := range p.GitHub.Owners {
			for _, repo := range fullNames(o) {
				k := strings.ToLower(repo)
				if p.Name == project && o.Token == "" {
					covered[k] = true
					continue
				}
				e := found[k]
				if e == nil {
					e = &repoElsewhere{repo: repo}
					found[k] = e
				}
				if o.Token != "" {
					e.onToken = append(e.onToken, p.Name)
				}
				if p.Name == project {
					e.here = true
					continue
				}
				e.others = append(e.others, p.Name)
				if o.Token == "" {
					e.apps = append(e.apps, o.App)
				}
			}
		}
	}
	var out []repoElsewhere
	for _, k := range slices.Sorted(maps.Keys(found)) {
		if !covered[k] {
			out = append(out, *found[k])
		}
	}
	return out
}

// forApp is what an app is told of it. A repository that another project reaches
// with a GitHub App only has to be listed here to be watched; one on personal
// tokens alone, or on this project's own, needs an App first.
func (e repoElsewhere) forApp() runner.ElsewhereRepo {
	if !e.here && len(e.apps) > 0 {
		return runner.ElsewhereRepo{Repo: e.repo, Projects: e.others, Why: runner.RepoNotListed}
	}
	return runner.ElsewhereRepo{Repo: e.repo, Projects: e.onToken, Why: runner.RepoOnToken}
}

// webReposElsewhere is web.AppsEngine.ReposElsewhere: those of appsReposElsewhere that
// another project has. It is called under the projects' lock, so it reads nothing.
func webReposElsewhere(all []config.AgentConfig, project string) []web.AppRepoElsewhere {
	var out []web.AppRepoElsewhere
	for _, e := range appsReposElsewhere(all, project) {
		if len(e.others) > 0 {
			out = append(out, web.AppRepoElsewhere{Repo: e.repo, Projects: e.others, OnToken: e.forApp().Why == runner.RepoOnToken, Apps: e.apps})
		}
	}
	return out
}

// appsRuns is what appsGitHubRepos reads of the apps store; *store.Store is the
// real one.
type appsRuns interface {
	ListInstances() ([]store.Instance, error)
	ListStartedRuns(instanceID string, limit int) ([]store.Run, error)
}

// appsGitHubRepos is runner.Config.GitHubRepos. live is apps.Service.Live. The
// projects are read whole first, so no lock of theirs is held while the store or
// an approval is read. Projects that cannot be read are an error, never a shorter
// list.
func appsGitHubRepos(pj appsProjects, st appsRuns, live func(store.Instance) apps.Live, logf func(string, ...any)) func(project, app string) (runner.GitHubRepos, error) {
	return func(project, app string) (runner.GitHubRepos, error) {
		if err := appsProjectsReadable(pj); err != nil {
			return runner.GitHubRepos{}, err
		}
		all, clientIDs := pj.All(), pj.GitHubAppClientIDs()
		at := slices.IndexFunc(all, func(p config.AgentConfig) bool { return p.Name == project })
		if at < 0 {
			return runner.GitHubRepos{}, apps.ErrNoProject
		}
		var out runner.GitHubRepos
		if b := all[at].GitHub; b != nil {
			before := appsWatchersBefore(st, live, project, app, logf)
			for _, o := range b.Owners {
				if o.Token != "" {
					continue
				}
				for _, repo := range fullNames(o) {
					out.Covered = append(out.Covered, runner.CoveredRepo{Repo: repo, HandledBy: watchedBy(before, o, clientIDs[o.App], repo)})
				}
			}
			slices.SortFunc(out.Covered, func(a, b runner.CoveredRepo) int { return byRepo(a.Repo, b.Repo) })
		}
		elsewhere := appsReposElsewhere(all, project)
		if over := len(elsewhere) - maxElsewhere; over > 0 {
			logf("apps: %s in %s is not told of %d repositories it does not cover: the list ends at %d", app, project, over, maxElsewhere)
			elsewhere = elsewhere[:maxElsewhere]
		}
		for _, e := range elsewhere {
			out.Elsewhere = append(out.Elsewhere, e.forApp())
		}
		return out, nil
	}
}

// appsWatcher is another project's instance of an app that works, with what it may
// read now.
type appsWatcher struct {
	project string
	power   permission.Power
}

// appsWatchersBefore are the instances of app that this project can leave a
// repository to, the first made first: made before its own, on, at its version,
// approved for what they may do now, with nothing they need missing, and with a
// last normal run that went well within handledWithin. Whatever is not known of
// one leaves it out: two projects that read a repository are fine, a repository
// that nobody reads is not.
func appsWatchersBefore(st appsRuns, live func(store.Instance) apps.Live, project, app string, logf func(string, ...any)) []appsWatcher {
	list, err := st.ListInstances()
	if err != nil {
		logf("apps: %s in %s reads all its repositories itself: the apps of the other projects cannot be read: %v", app, project, err)
		return nil
	}
	list = slices.DeleteFunc(list, func(in store.Instance) bool { return in.App != app })
	slices.SortFunc(list, func(a, b store.Instance) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	own := slices.IndexFunc(list, func(in store.Instance) bool { return in.Project == project })
	var out []appsWatcher
	for _, in := range list[:max(own, 0)] {
		// The gate asks none of this. One left at another version is an upgrade
		// that failed: all its runs are refused, and no run of it says so.
		if !in.Enabled || in.Paused != "" || in.Version != list[own].Version {
			continue
		}
		runs, err := st.ListStartedRuns(in.ID, watcherRuns)
		if err != nil {
			logf("apps: %s in %s leaves no repository to %s: its runs cannot be read: %v", app, project, in.Project, err)
			continue
		}
		lv := live(in) // after the runs, so its clock is not before the end of one
		// The gate stays open when what the app needs cannot be worked out, and
		// when the project lacks some of it: the runner refuses that run. What any
		// step lacks counts: of a run that fails later on, nothing found is told.
		if open, _ := apps.ApprovalDecision(in, lv); !open || lv.Hash == "" || lv.Unmet || !lastRunWentWell(runs, lv.Now) {
			continue
		}
		out = append(out, appsWatcher{project: in.Project, power: lv.Power})
	}
	return out
}

// lastRunWentWell looks at the last normal run that ended: one that is going on
// says nothing yet, and a trial is not one. runs are the newest first.
func lastRunWentWell(runs []store.Run, now time.Time) bool {
	for _, r := range runs {
		if r.Trigger == store.TriggerTrial || r.State == store.StateRunning {
			continue
		}
		ago := now.Sub(r.EndedAt)
		return r.State == store.StateSucceeded && ago >= 0 && ago <= handledWithin
	}
	return false
}

// watchedBy is the project of the first watcher that may read repo with the App
// that o names, "" for none. Another App may not reach it any more.
func watchedBy(before []appsWatcher, o config.GitHubOwner, clientID, repo string) string {
	_, name, _ := strings.Cut(repo, "/")
	own := permission.GitHubTarget(o.Owner, o.App, clientID, []string{name}, nil)
	if own.Identity == "" {
		return ""
	}
	for _, w := range before {
		if slices.ContainsFunc(w.power.Targets, func(t permission.Target) bool {
			return t.Connection == own.Connection && t.Identity == own.Identity && slices.Contains(t.Repos, own.Repos[0])
		}) {
			return w.project
		}
	}
	return ""
}

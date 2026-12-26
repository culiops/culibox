package runner

// A code step whose source reads GitHub gets the owners of its project, from the
// same reading of the needs that gives it its hosts and its AWS connections
// (run.unmet). The step holds no GitHub token: it asks the broker for one with its
// own bearer when it needs it, and the broker checks each request against the
// approval and revokes what it gave when the step ends (internal/broker,
// stepgithub.go).

import (
	"fmt"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
)

// StepGitHub is one owner on GitHub whose repositories a code step may read,
// through the GitHub App of its project. ClientID is the one the run's needs name,
// which the person approved. Permissions are as the needs have them, such as
// "contents:read".
type StepGitHub struct {
	Owner, App, ClientID string
	Repos, Permissions   []string
}

// stepGitHub is what a code step's broker principal may read on GitHub: the owners
// of each source it uses that is on with GitHub, with what that source asks for. A
// step uses one such source at most (manifest), and the broker refuses an owner
// that comes twice.
func stepGitHub(res *needs.Resolution, used []string) []StepGitHub {
	var out []StepGitHub
	for _, ss := range res.Sources {
		if !ss.On || !ss.GitHub || !slices.Contains(used, ss.Name) {
			continue
		}
		for _, o := range ss.Owners {
			out = append(out, StepGitHub{Owner: o.Owner, App: o.App, ClientID: o.ClientID,
				Repos: slices.Clone(o.Repos), Permissions: slices.Clone(ss.Permissions)})
		}
	}
	return out
}

// brokerGitHub is list as the broker takes it. An entry that is not a read of
// something an app may read refuses all of it: with less than it asks for, a step
// would report that it found nothing.
func brokerGitHub(list []StepGitHub) ([]broker.StepGitHub, error) {
	var out []broker.StepGitHub
	for _, g := range list {
		perms := map[string]string{}
		for _, p := range g.Permissions {
			name, level, _ := strings.Cut(p, ":")
			if !config.GitHubAppPermissionAllowed(name, level) {
				return nil, fmt.Errorf("runner: %q for the GitHub owner %q is not something an app may read", p, g.Owner)
			}
			perms[name] = level
		}
		out = append(out, broker.StepGitHub{Owner: g.Owner, App: g.App, ClientID: g.ClientID, Repos: g.Repos, Permissions: perms})
	}
	return out, nil
}

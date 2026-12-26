package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"testing/fstest"
)

// reposFile is the list's name inside a step's in/_github/.
const reposFile = "repos.json"

// GitHubRepos is the app-facing contract of in/_github/repos.json: the
// repositories the app covers in its project, and those CuliBox knows of that it
// does not. It names repositories and projects, nothing else of them. GitHub does
// not tell names apart by letter case: each repository is here once.
type GitHubRepos struct {
	Version   int             `json:"version"` // set when the file is written
	Covered   []CoveredRepo   `json:"covered"`
	Elsewhere []ElsewhereRepo `json:"elsewhere"`
}

// CoveredRepo is a repository the project reaches with a GitHub App. HandledBy
// is the other project whose same app watches it, "" when this one has to.
type CoveredRepo struct {
	Repo      string `json:"repo"` // "owner/name"
	HandledBy string `json:"handled_by,omitempty"`
}

// ElsewhereRepo is a repository that is not covered: Why is RepoNotListed or
// RepoOnToken, and Projects are the ones that have it, or that reach it so.
type ElsewhereRepo struct {
	Repo     string   `json:"repo"`
	Projects []string `json:"projects"`
	Why      string   `json:"why"`
}

const (
	RepoNotListed = "not_listed" // other projects have it, this one does not
	RepoOnToken   = "token"      // reached with a personal token, which apps do not get
)

// reasonReposUnread is why a step did not start: without the list, "no other
// repository" and "nothing to watch" would be said without having looked.
const reasonReposUnread = "the list of repositories could not be read: run the app again"

// reposInput is the list as a step input, a folder holding the one file
// repos.json. ok is false for a step that uses no GitHub source: the names of the
// repositories of other projects are not its business. The list is not kept with
// the run for the same reason.
func (e *CodeExecutor) reposInput(cs CodeStep) (in fs.FS, ok bool, err error) {
	var on []string
	if err := json.Unmarshal([]byte(cs.Instance.SourcesOn), &on); err != nil {
		return nil, false, fmt.Errorf("%w: sources on: %v", errChoices, err)
	}
	if !slices.ContainsFunc(stepSources(cs.Step, on), func(s string) bool { return cs.App.Manifest.Sources[s].GitHub != nil }) {
		return nil, false, nil
	}
	if e.repos == nil {
		return nil, false, errors.New("there is nothing to read the repositories with")
	}
	list, err := e.repos(cs.Instance.Project, cs.Instance.App)
	if err != nil {
		return nil, false, err
	}
	if len(list.Covered) == 0 {
		return nil, false, errors.New("the project has no repository on a GitHub App")
	}
	list.Version = 1
	if list.Elsewhere == nil {
		list.Elsewhere = []ElsewhereRepo{} // a list, never null
	}
	b, err := json.Marshal(list)
	if err != nil {
		return nil, false, err
	}
	return fstest.MapFS{reposFile: {Data: b, Mode: 0o600}}, true, nil
}

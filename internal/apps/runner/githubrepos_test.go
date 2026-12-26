package runner

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
)

// patchApp is the shipped app that reads in/_github/repos.json; its name is not
// final.
const patchApp = "1patch"

// readsGitHub gives the fixture app a GitHub source, on in the project, and its
// collect step that source in place of the AWS one.
func (r *runRig) readsGitHub() {
	r.t.Helper()
	r.app.Manifest.Sources["code"] = manifest.Source{Label: "GitHub", Egress: []string{"api.github.com"},
		GitHub: &manifest.GitHubNeed{Permissions: map[string]string{"contents": "read"}}}
	r.withSteps(func(st *manifest.Step) {
		switch st.ID {
		case "collect":
			st.Sources = "code"
		case "check":
			st.Sources = "demo"
		}
	})
	r.setProject(func(p *needs.Project) {
		p.GitHub = needs.GitHubAccess{Ceiling: map[string]string{"contents": "read"}, Owners: []needs.GitHubOwner{
			{Owner: "acme", App: "main", ClientID: "Iv1.abc", Repos: []string{"docs-site", "shop-web"}}}}
	})
	in := r.instance()
	in.SourcesOn = `["code","demo"]`
	if err := r.st.UpdateInstance(in); err != nil {
		r.t.Fatal(err)
	}
	r.confirm()
	r.play["collect"] = r.collectWith(`{"count":3}`)
}

// lists makes the runner's list of repositories this one, and notes who asks.
func (r *runRig) lists(list GitHubRepos, err error) (asked *[]string) {
	asked = &[]string{}
	r.runner.code.repos = func(project, app string) (GitHubRepos, error) {
		*asked = append(*asked, project+"/"+app)
		return list, err
	}
	return asked
}

// seeRepos notes the in/_github/repos.json a step finds, "" for none.
func (r *runRig) seeRepos() map[string]string {
	saw := map[string]string{}
	for id, p := range r.play {
		r.play[id] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			b, _ := os.ReadFile(filepath.Join(f.Dir(), "in", "_github", "repos.json"))
			r.mu.Lock()
			saw[id] = string(b)
			r.mu.Unlock()
			return p(f, s)
		}
	}
	return saw
}

var someRepos = GitHubRepos{
	Covered: []CoveredRepo{{Repo: "acme/docs-site"}, {Repo: "acme/shop-web", HandledBy: "platform"}},
	Elsewhere: []ElsewhereRepo{
		{Repo: "acme/old-tool", Projects: []string{"lab", "platform"}, Why: RepoNotListed},
		{Repo: "acme/shop-api", Projects: []string{"demo"}, Why: RepoOnToken},
	},
}

const someReposFile = `{"version":1,"covered":[{"repo":"acme/docs-site"},{"repo":"acme/shop-web","handled_by":"platform"}],` +
	`"elsewhere":[{"repo":"acme/old-tool","projects":["lab","platform"],"why":"not_listed"},` +
	`{"repo":"acme/shop-api","projects":["demo"],"why":"token"}]}`

func TestGitHubInputOnlyForGitHubSteps(t *testing.T) {
	r := newRunRig(t)
	r.readsGitHub()
	asked := r.lists(someRepos, nil)
	if err := r.st.SetStateVersion(testInst, "0.9.0"); err != nil { // the migration runs too
		t.Fatal(err)
	}
	saw := r.seeRepos()
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if saw["collect"] != someReposFile {
		t.Errorf("collect read\n%s\nwant\n%s", saw["collect"], someReposFile)
	}
	// check uses AWS, report nothing, think is an agent.
	for _, id := range []string{"migrate", "think", "check", "report"} {
		if len(r.sawIn[id]) != 1 || strings.Contains(r.sawIn[id][0], "_github") {
			t.Errorf("%s has in/ %q; want one run without _github", id, r.sawIn[id])
		}
	}
	if strings.Join(*asked, " ") != "demo/fixture" {
		t.Errorf("the list was asked for by %q; want once, for this app", *asked)
	}
	// The names of other projects stay in that one input.
	if err := filepath.WalkDir(r.inst, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if strings.Contains(string(b), "old-tool") {
			t.Errorf("%s was kept with the repositories of other projects", p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Without the list the app would say "nothing elsewhere", or that there is
// nothing to watch: the step does not start.
func TestNoListOfRepositoriesFailsTheRun(t *testing.T) {
	for name, set := range map[string]func(r *runRig){
		"it cannot be read": func(r *runRig) { r.lists(someRepos, errors.New("the projects file is damaged")) },
		"nothing covered":   func(r *runRig) { r.lists(GitHubRepos{Elsewhere: someRepos.Elsewhere}, nil) },
		"nothing to ask":    func(r *runRig) { r.runner.code.repos = nil },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			r.readsGitHub()
			set(r)
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassCrash)
			if row.Reason != "step collect: "+reasonReposUnread {
				t.Errorf("reason %q", row.Reason)
			}
			if len(r.calls) != 0 {
				t.Errorf("boxes ran: %v", r.calls)
			}
		})
	}
}

// The shipped app reads the file as it is written here, with its own reader.
func TestThePatchAppReadsTheList(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	scripts, err := filepath.Abs(filepath.Join("..", "catalog", "shipped", patchApp, "scripts"))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		list GitHubRepos
		want string
	}{
		"both lists": {someRepos, `[{"acme/docs-site": ["acme/docs-site", null], "acme/shop-web": ["acme/shop-web", "platform"]}, ` +
			`[{"repo": "acme/old-tool", "projects": ["lab", "platform"], "why": "not_listed"}, {"repo": "acme/shop-api", "projects": ["demo"], "why": "token"}]]`},
		"nothing elsewhere": {GitHubRepos{Covered: []CoveredRepo{{Repo: "Acme/Shop-Web"}}}, `[{"acme/shop-web": ["Acme/Shop-Web", null]}, []]`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRunRig(t)
			r.readsGitHub()
			r.lists(c.list, nil)
			collect := r.play["collect"]
			r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
				cmd := exec.Command(python, "-B", "-c", "import json, sys; sys.path.insert(0, sys.argv[1]); import collect; print(json.dumps(collect._listing()))", scripts)
				cmd.Dir = f.Dir()
				out, err := cmd.CombinedOutput()
				if err != nil || strings.TrimSpace(string(out)) != c.want {
					t.Errorf("the app read %s (%v)\nwant %s", out, err, c.want)
				}
				var doc map[string]json.RawMessage
				b, _ := os.ReadFile(filepath.Join(f.Dir(), "in", "_github", "repos.json"))
				if json.Unmarshal(b, &doc) != nil || string(doc["version"]) != "1" || string(doc["elsewhere"]) == "null" {
					t.Errorf("the file is %s", b)
				}
				return collect(f, s)
			}
			wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
		})
	}
}

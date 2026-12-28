package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/memhome"
	"github.com/culiops/culibox/internal/skillruns"
	"github.com/culiops/culibox/internal/web"
)

// skillDeps is the engine's dependencies with a made-up home, and one project
// "proj" that works on a copy of a repository.
func skillDeps(t *testing.T) (d appsDeps, pj *fakeAppsProjects, repo, copyDir string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d, pj, _ = appsTestDeps(t)
	d.home = filepath.Join(root, "home")
	repo, copyDir = filepath.Join(d.home, "repo"), filepath.Join(root, "copy")
	for dir, rules := range map[string]string{repo: "the source's rules", copyDir: "planted in the copy"} {
		writeFile(t, filepath.Join(dir, "AGENTS.md"), rules+"\n")
	}
	pj.set(config.AgentConfig{Name: "proj", CloneOf: repo, DefaultCwd: copyDir})
	return d, pj, repo, copyDir
}

// The step input, the picker's list and the summary are about one folder: the
// repository a project copies, else its default folder. The copy is never read:
// a box writes there.
func TestAppsSkillProject(t *testing.T) {
	d, pj, repo, copyDir := skillDeps(t)
	d.layer = &boxLayer{boxes: &box.Manager{}}
	d.accounts = func() []string { return []string{account.Default, "work"} }
	d.canonical = func(name string) string {
		if name == account.BoxAccount {
			return account.Default
		}
		return name
	}
	keys := func(workspace string) []string {
		return skillruns.ConversationKeys(d.layer.boxes.ConversationsKeyFor, workspace, "proj",
			[]string{account.Default, "work"}, otherAccountName(d.canonical))
	}
	for name, c := range map[string]struct {
		project config.AgentConfig
		folder  string
		boxes   string // the folder its boxes start in
	}{
		"a copy":         {config.AgentConfig{CloneOf: repo, DefaultCwd: copyDir}, repo, copyDir},
		"in place":       {config.AgentConfig{DefaultCwd: repo + "/"}, repo, repo + "/"},
		"no folder":      {config.AgentConfig{}, "", ""},
		"not absolute":   {config.AgentConfig{DefaultCwd: "work/repo"}, "", "work/repo"},
		"a copy, no cwd": {config.AgentConfig{CloneOf: repo}, repo, ""},
	} {
		c.project.Name = "proj"
		pj.set(c.project)
		got, err := appsSkillProject(d)("proj")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := skillruns.Project{Name: "proj", Folder: c.folder, InPlace: c.project.CloneOf == "", BoxKeys: keys(c.boxes)}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
		if c.boxes != "" && len(got.BoxKeys) < 3 {
			t.Errorf("%s: keys %v, want one for each account and name", name, got.BoxKeys)
		}
		parts := appsWiring(appsDeps{projects: pj, home: d.home, catalog: d.catalog, dataDir: d.dataDir})
		n, err := parts.svc.Project("proj")
		if err != nil || n.SkillFolder != c.folder || n.Home != d.home {
			t.Errorf("%s: the summary's folder %q home %q, %v; want %q and %q", name, n.SkillFolder, n.Home, err, c.folder, d.home)
		}
		if n, _ := appsProject(pj, "", nil)("proj"); n.SkillFolder != c.folder || n.SkillBoxes != (c.boxes != "") {
			t.Errorf("%s: the card's and the gate's folder %q, boxes %v", name, n.SkillFolder, n.SkillBoxes)
		}
	}
	// Without a box layer there are no box conversations, and no failure.
	pj.set(config.AgentConfig{Name: "proj", DefaultCwd: repo})
	for _, layer := range []*boxLayer{nil, {}} {
		d.layer = layer
		got, err := appsSkillProject(d)("proj")
		if err != nil || got.BoxKeys != nil || got.Folder != repo {
			t.Errorf("no box layer: %+v, %v", got, err)
		}
	}
	if _, err := appsSkillProject(d)("gone"); !errors.Is(err, apps.ErrNoProject) {
		t.Errorf("a project that is gone: %v", err)
	}
	pj.damaged = errors.New("damaged")
	if _, err := appsSkillProject(d)("proj"); err == nil || errors.Is(err, apps.ErrNoProject) {
		t.Errorf("an unreadable projects file: %v", err)
	}
}

// A project is in place when a box of it works in its folder and no box works on
// a copy of that folder: a copy's work comes home by a merge, which can bring
// .agents/skills there, and those are then not read as the person's.
func TestAppsSkillProjectInPlace(t *testing.T) {
	d, pj, repo, copyDir := skillDeps(t)
	link := filepath.Join(d.home, "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "svc")
	writeFile(t, filepath.Join(sub, "AGENTS.md"), "a part\n")
	was := appsFoldPaths
	t.Cleanup(func() { appsFoldPaths = was })
	for name, c := range map[string]struct {
		folder, copied string // proj's default folder, and what another project copies
		fold, want     bool
	}{
		"no other copy":              {repo, "", false, true},
		"the folder is copied":       {repo, repo, false, false},
		"copied by another spelling": {repo, link, false, false},
		"reached by a link":          {link, repo, false, false},
		"a folder that holds it":     {sub, repo, false, false},
		"a folder inside it":         {repo, sub, false, true},
		"a folder beside it":         {repo, repo + "-other", false, true},
		"another case, Linux":        {repo, strings.ToUpper(repo), false, true},
		"another case, macOS":        {repo, strings.ToUpper(repo), true, false},
		"a folder that is not there": {repo + "-gone", repo + "-gone", false, false},
	} {
		appsFoldPaths = c.fold
		pj.set(config.AgentConfig{Name: "proj", DefaultCwd: c.folder})
		pj.set(config.AgentConfig{Name: "other", CloneOf: c.copied, DefaultCwd: copyDir})
		got, err := appsSkillProject(d)("proj")
		if err != nil || got.InPlace != c.want {
			t.Errorf("%s: InPlace %v, %v; want %v", name, got.InPlace, err, c.want)
		}
	}
	// A project on a copy is never in place, whatever the others do.
	pj.set(config.AgentConfig{Name: "other"})
	pj.set(config.AgentConfig{Name: "proj", CloneOf: repo, DefaultCwd: copyDir})
	if got, err := appsSkillProject(d)("proj"); err != nil || got.InPlace {
		t.Errorf("a copy: InPlace %v, %v", got.InPlace, err)
	}
}

// The runner's collector reads the folder the config names now, and never the
// copy.
func TestAppsWiringSkillRuns(t *testing.T) {
	d, pj, _, copyDir := skillDeps(t)
	collect := appsWiring(d).run.SkillRuns
	rules := func() string {
		t.Helper()
		in, folder, err := collect(context.Background(), "proj", []string{"ship"})
		if err != nil {
			t.Fatal(err)
		}
		// The folder it read, which the runner holds against the confirmed one.
		if p, _ := appsProject(pj, "", nil)("proj"); folder != p.SkillFolder || folder == "" {
			t.Errorf("collected from %q, the summary names %q", folder, p.SkillFolder)
		}
		var texts []string
		for _, r := range in.Rules {
			texts = append(texts, r.Text)
		}
		return strings.Join(texts, "|")
	}
	if got := rules(); got != "the source's rules" {
		t.Errorf("rules %q", got)
	}
	other := filepath.Join(d.home, "other")
	writeFile(t, filepath.Join(other, "AGENTS.md"), "the other one's rules\n")
	pj.set(config.AgentConfig{Name: "proj", CloneOf: other, DefaultCwd: copyDir})
	if got := rules(); got != "the other one's rules" {
		t.Errorf("after a change of the config: rules %q", got)
	}
	if _, _, err := collect(context.Background(), "gone", nil); !errors.Is(err, apps.ErrNoProject) {
		t.Errorf("a project that is gone: %v", err)
	}
}

// The picker's list is what ran in that same project.
func TestAppsWebSkills(t *testing.T) {
	d, _, repo, _ := skillDeps(t)
	writeFile(t, filepath.Join(d.home, ".claude", "skills", "ship", "SKILL.md"), "---\nname: ship\n---\nShip.\n")
	line, err := json.Marshal(map[string]any{"type": "user", "uuid": "u-1", "sessionId": "11111111-aaaa-4aaa-8aaa-123456789012",
		"cwd": repo, "timestamp": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		"message": map[string]any{"role": "user", "content": "<command-name>/ship</command-name>\n<command-message>ship</command-message>"}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(d.home, ".claude", "projects", memhome.ClaudeProjectSlug(repo), "s1.jsonl"), string(line)+"\n")

	w := appsWeb(&appsEngine{deps: d}, nil)
	if w.Skills == nil {
		t.Fatal("the picker has no list")
	}
	got, notRead, err := w.Skills(context.Background(), "proj")
	if err != nil || len(notRead) != 0 {
		t.Fatalf("%v %q", err, notRead)
	}
	want := []web.AppSkill{{Name: "ship", Whose: "person", Place: "~/.claude/skills/ship", Runs: 1}}
	if !slices.Equal(got, want) {
		t.Errorf("skills %+v, want %+v", got, want)
	}

	// The reason is not shown, and the log has its class only.
	var logged []string
	d.logf = func(format string, a ...any) { logged = append(logged, fmt.Sprintf(format, a...)) }
	if _, _, err := appsWeb(&appsEngine{deps: d}, nil).Skills(context.Background(), "gone"); err == nil {
		t.Fatal("a project that is gone has a list")
	}
	if len(logged) != 1 || logged[0] != "apps: your past runs could not be read: the project is gone" {
		t.Errorf("log %q", logged)
	}
}

// A project with no folder has no past conversations: the picker's list is
// empty and says why, in the unmet need's words.
func TestAppsWebSkillsWithNoFolder(t *testing.T) {
	d, pj, _, _ := skillDeps(t)
	pj.set(config.AgentConfig{Name: "proj"})
	got, notRead, err := appsWeb(&appsEngine{deps: d}, nil).Skills(context.Background(), "proj")
	if err != nil || got == nil || len(got) != 0 || !slices.Equal(notRead, []string{needs.NoFolderText}) {
		t.Fatalf("%+v %q %v", got, notRead, err)
	}
}

// The card and the confirm read a project from one place, so both show the
// skill folder as ~/…; the home is in no needs hash.
func TestAppsWebShowsTheSkillFolderAsTheConfirmDoes(t *testing.T) {
	d, _, _, _ := skillDeps(t)
	m, err := manifest.Parse([]byte(`
app: skill-fixture
version: 1.0.0
summary: Looks at how skills ran.
workspace: none
params:
  skills: {type: skills, label: Skills to watch}
sources:
  past:
    label: Past runs
    skill_runs: {param: skills}
steps:
  - {id: collect, kind: code, command: [python3, a.py], sources: past, state: write}
`))
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(p needs.Project, err error) *needs.Resolution {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		r, err := needs.Resolve(m, p, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	read := appsWeb(&appsEngine{deps: d}, nil).Project
	card := resolve(read("proj"))
	confirm := resolve(appsWiring(d).svc.Project("proj"))
	if card.SkillFolderShown != "~/repo" || confirm.SkillFolderShown != "~/repo" {
		t.Errorf("the card shows %q and the confirm %q, want ~/repo in both", card.SkillFolderShown, confirm.SkillFolderShown)
	}
	bare, err := read("proj")
	bare.Home = ""
	if h := resolve(bare, err).NeedsHash; card.NeedsHash != h || confirm.NeedsHash != h {
		t.Errorf("needs hash %s on the card, %s at the confirm, %s without a home", card.NeedsHash, confirm.NeedsHash, h)
	}
}

// libraryRows stands in for the Library store.
type libraryRows struct {
	unread error
	rows   map[string]string // skill name to its Source.Type
}

func (l libraryRows) LoadErr() error { return l.unread }

func (l libraryRows) Get(k library.Kind, name string) (library.Entry, bool) {
	from, ok := l.rows[name]
	return library.Entry{Kind: k, Name: name, Source: library.Source{Type: from}}, ok && k == library.KindSkill
}

// A Library skill is the person's to edit only when it is a copy from this
// machine. Any other, and one the Library cannot be asked about, is told as a
// plugin's, in the picker and in the records alike.
func TestAppsLibrarySkillWhose(t *testing.T) {
	d, _, repo, _ := skillDeps(t)
	line, err := json.Marshal(map[string]any{"type": "assistant", "uuid": "a-1", "sessionId": "11111111-aaaa-4aaa-8aaa-123456789012",
		"cwd": repo, "timestamp": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
		"message": map[string]any{"id": "m1", "role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t1", "name": "Skill", "input": map[string]any{"skill": "culibox-library:ship"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(d.home, ".claude", "projects", memhome.ClaudeProjectSlug(repo), "s1.jsonl"), string(line)+"\n")

	if appsLibraryCopy(nil) != nil {
		t.Error("the Library that is off is asked")
	}
	for name, c := range map[string]struct {
		copy func(string) bool
		want string
	}{
		"a copy from this machine": {appsCopyOf(libraryRows{rows: map[string]string{"ship": library.SourceHost}}), "library"},
		"from a repository":        {appsCopyOf(libraryRows{rows: map[string]string{"ship": "git"}}), "plugin"},
		"no such entry":            {appsCopyOf(libraryRows{}), "plugin"},
		"the Library not read": {appsCopyOf(libraryRows{unread: errors.New("damaged"), rows: map[string]string{"ship": library.SourceHost}}),
			"plugin"},
		"no Library": {nil, "plugin"},
	} {
		d.libraryCopy = c.copy
		seen, _, err := appsSeenSkills(d)(context.Background(), "proj")
		if err != nil || len(seen) != 1 || seen[0].Whose != c.want {
			t.Errorf("%s: the picker %+v, %v; want %q", name, seen, err, c.want)
		}
		in, _, err := appsSkillRuns(d)(context.Background(), "proj", []string{"culibox-library:ship"})
		if err != nil || len(in.Skills) != 1 || in.Skills[0].Whose != c.want {
			t.Errorf("%s: the records %+v, %v; want %q", name, in.Skills, err, c.want)
		}
	}
}

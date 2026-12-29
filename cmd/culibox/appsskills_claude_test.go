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
		want := skillruns.Project{Name: "proj", Folder: c.folder, BoxKeys: keys(c.boxes)}
		if c.project.CloneOf != "" {
			want.CopiedFrom = []string{c.project.CloneOf}
		}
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

// The collector is told every repository a project copies now, of whatever
// project, by which it marks the texts a box can write.
func TestAppsSkillProjectCopiedFrom(t *testing.T) {
	d, pj, repo, copyDir := skillDeps(t)
	theirs := filepath.Join(d.home, "kit")
	writeFile(t, filepath.Join(theirs, "skills", "far", "SKILL.md"), "---\nname: far\n---\nFar.\n")
	if err := os.MkdirAll(filepath.Join(d.home, ".claude", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(theirs, "skills", "far"), filepath.Join(d.home, ".claude", "skills", "far")); err != nil {
		t.Fatal(err)
	}
	marked := func() bool {
		t.Helper()
		in, _, err := appsSkillRuns(d)(context.Background(), "proj", []string{"far"})
		if err != nil || len(in.Skills) != 1 || in.Skills[0].Text == "" {
			t.Fatalf("%+v, %v", in.Skills, err)
		}
		return in.Skills[0].BoxMayWrite
	}
	pj.set(config.AgentConfig{Name: "proj", DefaultCwd: repo})
	if got, err := appsSkillProject(d)("proj"); err != nil || len(got.CopiedFrom) != 0 || marked() {
		t.Errorf("no copy: copied %q, %v, marked %v", got.CopiedFrom, err, marked())
	}
	pj.set(config.AgentConfig{Name: "other", CloneOf: theirs, DefaultCwd: copyDir})
	if got, err := appsSkillProject(d)("proj"); err != nil || !slices.Equal(got.CopiedFrom, []string{theirs}) || !marked() {
		t.Errorf("another project copies the repository: copied %q, %v, marked %v", got.CopiedFrom, err, marked())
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

// Nobody waits for the step's reading, and a month of conversations takes over a minute on a busy machine.
func TestAppsStepReadsFiveMinutes(t *testing.T) {
	if appsReadTime != 5*time.Minute {
		t.Errorf("the step's reading has %s", appsReadTime)
	}
	// And the step's collector goes by it.
	defer func(old time.Duration) { appsReadTime = old }(appsReadTime)
	appsReadTime = time.Nanosecond
	d, _, repo, _ := skillDeps(t)
	writeFile(t, filepath.Join(d.home, ".claude", "projects", memhome.ClaudeProjectSlug(repo), "s1.jsonl"), "{}\n")
	in, _, err := appsWiring(d).run.SkillRuns(context.Background(), "proj", []string{"ship"})
	if err != nil || len(in.Late) == 0 {
		t.Errorf("with no time: late %v, %v", in.Late, err)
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

// entryRows stands in for the Library store, whole entries.
type entryRows struct {
	unread error
	rows   map[string]library.Entry // by name
}

func (l entryRows) LoadErr() error { return l.unread }

func (l entryRows) Get(k library.Kind, name string) (library.Entry, bool) {
	e, ok := l.rows[name]
	return e, ok && e.Kind == k
}

// The collector judges a Library copy by where it was made from, so the Library
// is asked for that, and the step's input is read with it.
func TestAppsLibraryCopySource(t *testing.T) {
	entry := func(k library.Kind, from library.Source) library.Entry { return library.Entry{Kind: k, Source: from} }
	rows := map[string]library.Entry{
		"ship":    entry(library.KindSkill, library.Source{Type: library.SourceHost, Path: "~/.claude/skills/ship"}),
		"nowhere": entry(library.KindSkill, library.Source{Type: library.SourceHost}),
		"git":     entry(library.KindSkill, library.Source{Type: "git", Repo: "https://example.com/r"}),
		"ours":    {Kind: library.KindSkill, Origin: library.OriginShipped},
		"kit":     entry(library.KindPlugin, library.Source{Type: library.SourceHost, Path: "~/.claude/plugins/cache/m/kit/1"}),
		"other":   entry(library.KindSkill, library.Source{Type: "image"}),
	}
	if appsLibrarySource(nil) != nil {
		t.Error("the Library that is off is asked")
	}
	source := appsSourceOf(entryRows{rows: rows})
	for _, c := range []struct {
		plugin bool
		name   string
		path   string
		known  bool
	}{
		{false, "ship", "~/.claude/skills/ship", true},
		{false, "nowhere", "", false},
		{false, "git", "", true},
		{false, "ours", "", true},
		{true, "kit", "~/.claude/plugins/cache/m/kit/1", true},
		{false, "kit", "", false},
		{false, "other", "", false},
		{false, "gone", "", false},
	} {
		if path, known := source(c.plugin, c.name); path != c.path || known != c.known {
			t.Errorf("%v %s: %q, %v; want %q, %v", c.plugin, c.name, path, known, c.path, c.known)
		}
	}
	if _, known := appsSourceOf(entryRows{unread: errors.New("damaged"), rows: rows})(false, "ship"); known {
		t.Error("a list that was not read answers")
	}

	d, _, repo, _ := skillDeps(t)
	from := filepath.Join(d.dataDir, "library-sessions", "b", "s", "plugins", "culibox-library", "skills", "git")
	writeFile(t, filepath.Join(from, "SKILL.md"), "Ship it.\n")
	var lines []byte
	for i, rec := range []map[string]any{
		{"type": "assistant", "message": map[string]any{"id": "m1", "role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t1", "name": "Skill", "input": map[string]any{"skill": "culibox-library:git"}}}}},
		{"type": "user", "isMeta": true, "sourceToolUseID": "t1", "message": map[string]any{"role": "user",
			"content": []any{map[string]any{"type": "text", "text": "Base directory for this skill: " + from + "\n\nShip it."}}}},
	} {
		rec["uuid"], rec["sessionId"], rec["cwd"] = fmt.Sprintf("a-%d", i), "11111111-aaaa-4aaa-8aaa-123456789012", repo
		rec["timestamp"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(append(lines, line...), '\n')
	}
	writeFile(t, filepath.Join(d.home, ".claude", "projects", memhome.ClaudeProjectSlug(repo), "s1.jsonl"), string(lines))
	for name, c := range map[string]struct {
		source func(bool, string) (string, bool)
		marked bool
	}{"from a repository": {source, false}, "no Library": {nil, true}} {
		d.librarySource = c.source
		in, _, err := appsSkillRuns(d)(context.Background(), "proj", []string{"culibox-library:git"})
		if err != nil || len(in.Skills) != 1 || in.Skills[0].Text == "" || in.Skills[0].BoxMayWrite != c.marked {
			t.Errorf("%s: %+v, %v; want marked %v", name, in.Skills, err, c.marked)
		}
	}
}

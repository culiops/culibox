package needs

import (
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/manifest"
)

const skillApp = `
app: skill-fixture
version: 1.0.0
summary: Looks at how skills ran.
workspace: none
schedule: {default: "0 7 * * 1", timezone: host, missed: catch_up_once}
params:
  skills: {type: skills, label: Skills to watch}
sources:
  past:
    label: Past runs
    skill_runs: {param: skills}
steps:
  - {id: collect, kind: code, command: [python3, a.py], sources: past, state: write}
  - {id: read, kind: agent, inputs: [collect], sources: none, state: none, prompt: p.md, output_schema: s.json, limits: {usd: 0.5, minutes: 15}}
`

func skillFixture(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte(skillApp))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func skillProject() Project {
	p := okProject()
	p.Home, p.SkillFolder = "/home/u", "/home/u/code/shop"
	return p
}

const skillSentence = "Reads your past conversations in ~/code/shop (Host, also ones started in a plain terminal) " +
	"and in this project's boxes, the skills you pick, notes agents saved here, and this project's rules files. " +
	"They go to the AI service of the account box-main."

func TestSkillRunsSummary(t *testing.T) {
	r := mustResolve(t, skillFixture(t), skillProject(), nil)
	want := skillSentence + " · Reads no cloud account · reaches the Claude API · writes nothing · " +
		"runs Mondays 07:00 (host time) under account box-main · no paid API fees · one agent run a week"
	if r.Summary != want {
		t.Fatalf("summary\n got: %s\nwant: %s", r.Summary, want)
	}
	if r.SkillFolder != "/home/u/code/shop" {
		t.Errorf("SkillFolder = %q", r.SkillFolder)
	}
	if st := source(t, r, "past"); !st.On {
		t.Errorf("source %+v", st)
	}
	if len(r.Unmet) != 0 || len(r.Picks) != 0 || !slices.Equal(r.Hosts, AgentHosts) {
		t.Errorf("unmet %+v picks %+v hosts %v", r.Unmet, r.Picks, r.Hosts)
	}
}

func TestSkillRunsSummaryFolderAndAccount(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(p *Project)
		want []string
		not  string
	}{
		"outside home":      {func(p *Project) { p.SkillFolder = "/srv/shop" }, []string{"conversations in /srv/shop (Host,"}, "~"},
		"beside home":       {func(p *Project) { p.SkillFolder = "/home/user/shop" }, []string{"conversations in /home/user/shop (Host,"}, "~"},
		"home itself":       {func(p *Project) { p.SkillFolder = "/home/u" }, []string{"conversations in ~ (Host,"}, "/home/u"},
		"home not known":    {func(p *Project) { p.Home = "" }, []string{"conversations in /home/u/code/shop (Host,"}, "~"},
		"the default login": {func(p *Project) { p.Account = "" }, []string{"the AI service of the default account."}, "account ."},
		"an alias of it": {func(p *Project) { p.Account, p.OnDefault = "claude-box", true },
			[]string{"the AI service of the default account."}, "claude-box"},
		"no folder": {func(p *Project) { p.SkillFolder = "" }, []string{
			"Reads your past conversations in this project's boxes (this project has no folder, so none from the Host) and the skills you pick. " +
				"They go to the AI service of the account box-main."}, "rules files"},
	} {
		p := skillProject()
		c.edit(&p)
		r := mustResolve(t, skillFixture(t), p, nil)
		for _, w := range c.want {
			if !strings.Contains(r.Summary, w) {
				t.Errorf("%s: summary lacks %q: %s", name, w, r.Summary)
			}
		}
		if strings.Contains(r.Summary, c.not) {
			t.Errorf("%s: summary holds %q: %s", name, c.not, r.Summary)
		}
	}
}

// With no agent step nothing goes to an AI service, and the summary does not
// say it does.
func TestSkillRunsSummaryWithoutAnAgent(t *testing.T) {
	m := skillFixture(t)
	m.Steps = m.Steps[:1]
	r := mustResolve(t, m, skillProject(), nil)
	if !strings.HasPrefix(r.Summary, "Reads your past conversations in ~/code/shop ") || strings.Contains(r.Summary, "AI service") {
		t.Fatalf("summary = %s", r.Summary)
	}
}

// An app without the source says nothing of the folder and has none, whatever
// the project's is.
func TestSkillFolderOnlyForSkillRuns(t *testing.T) {
	p := okProject(connA)
	p.SkillFolder = "/srv/shop"
	r := mustResolve(t, fixture(t), p, nil)
	if r.SkillFolder != "" || strings.Contains(r.Summary, "conversations") {
		t.Fatalf("folder %q, summary %s", r.SkillFolder, r.Summary)
	}
	moved := p
	moved.SkillFolder = "/srv/other"
	if mustResolve(t, fixture(t), moved, nil).NeedsHash != r.NeedsHash {
		t.Error("the folder is in the hash of an app that reads no past runs")
	}
	// Not confirmed (off): nothing is read, so nothing is said.
	off, err := ResolveConfirmed(skillFixture(t), skillProject(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if off.SkillFolder != "" || strings.Contains(off.Summary, "conversations") {
		t.Errorf("off: folder %q, summary %s", off.SkillFolder, off.Summary)
	}
}

// The person confirms the folder and the account, not which skills: those are a
// setting, which the hash never holds.
func TestSkillRunsHash(t *testing.T) {
	base := mustResolve(t, skillFixture(t), skillProject(), nil).NeedsHash
	for name, edit := range map[string]func(p *Project){
		"another folder":  func(p *Project) { p.SkillFolder = "/home/u/code/other" },
		"no folder":       func(p *Project) { p.SkillFolder = "" },
		"another account": func(p *Project) { p.Account = "other" },
	} {
		p := skillProject()
		edit(&p)
		if mustResolve(t, skillFixture(t), p, nil).NeedsHash == base {
			t.Errorf("%s: the hash is the same", name)
		}
	}
	// The account is in the source's own entry, so it counts with no agent step.
	codeOnly := skillFixture(t)
	codeOnly.Steps = codeOnly.Steps[:1]
	other := skillProject()
	other.Account = "other"
	if mustResolve(t, codeOnly, skillProject(), nil).NeedsHash == mustResolve(t, codeOnly, other, nil).NeedsHash {
		t.Error("code only: another account gives the same hash")
	}
	// Home is only how the folder is shown.
	elsewhere := skillProject()
	elsewhere.Home = "/srv"
	if mustResolve(t, skillFixture(t), elsewhere, nil).NeedsHash != base {
		t.Error("the home changes the hash")
	}
	// Which skills are picked, and which setting names them, is not in it.
	renamed := skillFixture(t)
	s := renamed.Sources["past"]
	s.SkillRuns = &manifest.SkillRunsNeed{Param: "others"}
	renamed.Sources["past"] = s
	if mustResolve(t, renamed, skillProject(), nil).NeedsHash != base {
		t.Error("the name of the setting changes the hash")
	}
}

func TestGrowsSkillRuns(t *testing.T) {
	without := func() *manifest.Manifest {
		m := skillFixture(t)
		s := m.Sources["past"]
		s.SkillRuns = nil
		m.Sources["past"] = s
		return m
	}
	noSource := func() *manifest.Manifest {
		m := skillFixture(t)
		delete(m.Sources, "past")
		m.Steps[0].Sources = "none"
		return m
	}
	for name, c := range map[string]struct {
		old, next *manifest.Manifest
		want      bool
	}{
		"the same":                          {skillFixture(t), skillFixture(t), false},
		"the source is new":                 {noSource(), skillFixture(t), true},
		"skill_runs on a source it had not": {without(), skillFixture(t), true},
		"skill_runs is dropped":             {skillFixture(t), without(), false},
		"the source is dropped":             {skillFixture(t), noSource(), false},
	} {
		if got := Grows(c.old, c.next); got != c.want {
			t.Errorf("%s: Grows = %v, want %v", name, got, c.want)
		}
	}
}

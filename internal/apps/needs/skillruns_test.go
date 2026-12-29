package needs

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/hidden"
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
	p.Home, p.SkillFolder, p.SkillBoxes = "/home/u", "/home/u/code/shop", true
	return p
}

const skillSentence = "Reads your past conversations in ~/code/shop and below it (on the Host: also ones started in a plain " +
	"terminal, and those of your other agent accounts) and in this project's boxes, the skills you pick, notes agents saved here, and this project's rules files. " +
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
		"outside home":      {func(p *Project) { p.SkillFolder = "/srv/shop" }, []string{"conversations in /srv/shop and below it (on the Host:"}, "~"},
		"beside home":       {func(p *Project) { p.SkillFolder = "/home/user/shop" }, []string{"conversations in /home/user/shop and below it (on the Host:"}, "~"},
		"home itself":       {func(p *Project) { p.SkillFolder = "/home/u" }, []string{"conversations in ~ and below it (on the Host:"}, "/home/u"},
		"home not known":    {func(p *Project) { p.Home = "" }, []string{"conversations in /home/u/code/shop and below it (on the Host:"}, "~"},
		"the default login": {func(p *Project) { p.Account = "" }, []string{"the AI service of the default account."}, "account ."},
		"an alias of it": {func(p *Project) { p.Account, p.OnDefault = "claude-box", true },
			[]string{"the AI service of the default account."}, "claude-box"},
		// A default folder that is not a full path: its boxes have conversations,
		// the Host side has no folder to look at.
		"no Host folder": {func(p *Project) { p.SkillFolder = "" }, []string{
			"Reads your past conversations in this project's boxes and the skills you pick. They go to the AI service of the account box-main."},
			"rules files"},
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
		"no Host folder":  func(p *Project) { p.SkillFolder = "" },
		"no folder":       func(p *Project) { p.SkillFolder, p.SkillBoxes = "", false },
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
	// With no folder at all nothing is confirmed to be read, so gaining one that
	// is not a full path asks again too.
	none, boxesOnly := skillProject(), skillProject()
	none.SkillFolder, none.SkillBoxes, boxesOnly.SkillFolder = "", false, ""
	if mustResolve(t, skillFixture(t), none, nil).NeedsHash == mustResolve(t, skillFixture(t), boxesOnly, nil).NeedsHash {
		t.Error("no folder and boxes only give the same hash")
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
	otherParam := func() *manifest.Manifest {
		m := skillFixture(t)
		s := m.Sources["past"]
		s.SkillRuns = &manifest.SkillRunsNeed{Param: "others"}
		m.Sources["past"] = s
		return m
	}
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
		// Another setting can hold skills nobody picked for this app.
		"another setting picks the skills": {skillFixture(t), otherParam(), true},
		"skill_runs is dropped":            {skillFixture(t), without(), false},
		"the source is dropped":            {skillFixture(t), noSource(), false},
	} {
		if got := Grows(c.old, c.next); got != c.want {
			t.Errorf("%s: Grows = %v, want %v", name, got, c.want)
		}
	}
}

// A project with no folder has nothing to read: an unmet need with its next
// step, and a summary that claims nothing.
func TestSkillRunsNoFolderIsUnmet(t *testing.T) {
	p := skillProject()
	p.SkillFolder, p.SkillBoxes = "", false
	r := mustResolve(t, skillFixture(t), p, nil)
	want := []Unmet{{Kind: UnmetFolder, Source: "past", Fix: FixChooseFolder,
		Text: "This project has no folder, so there are no past conversations to read. Choose a folder in the project's settings."}}
	if !reflect.DeepEqual(r.Unmet, want) {
		t.Fatalf("unmet %+v, want %+v", r.Unmet, want)
	}
	if strings.Contains(r.Summary, "conversations") || r.SkillFolderShown != "" {
		t.Errorf("folder %q, summary %s", r.SkillFolderShown, r.Summary)
	}
	if !source(t, r, "past").On {
		t.Error("the source is off: a folder would then ask to turn it on")
	}
}

// The folder's name is in the words a person confirms: what cannot be seen,
// turns the text around or looks like the line's separator is shown escaped.
// The hash keeps the real name.
func TestSkillRunsFolderNameInTheSummary(t *testing.T) {
	plain := mustResolve(t, skillFixture(t), skillProject(), nil)
	if plain.SkillFolderShown != "~/code/shop" {
		t.Errorf("shown %q", plain.SkillFolderShown)
	}
	for name, dir := range map[string]string{
		"the separator":    "a · Reads no cloud account",
		"a middle dot":     "a·b",
		"a new line":       "a\nb",
		"right to left":    "a\u202ebcd",
		"zero width":       "a\u200bb",
		"a line separator": "a\u2028b",
		"not UTF-8":        "a\xffb",
	} {
		p := skillProject()
		p.SkillFolder = "/home/u/" + dir
		r := mustResolve(t, skillFixture(t), p, nil)
		shown := strconv.QuoteToASCII("~/" + dir)
		if r.SkillFolderShown != shown || !strings.Contains(r.Summary, "conversations in "+shown+" and below it (on the Host:") {
			t.Errorf("%s: shown %q in %s", name, r.SkillFolderShown, r.Summary)
		}
		if hidden.In(r.Summary, "") || strings.Count(r.Summary, " · ") != strings.Count(plain.Summary, " · ") {
			t.Errorf("%s: summary %q", name, r.Summary)
		}
		if r.SkillFolder != p.SkillFolder {
			t.Errorf("%s: folder %q", name, r.SkillFolder)
		}
		as := p
		as.SkillFolder, as.Home = shown, ""
		if mustResolve(t, skillFixture(t), as, nil).NeedsHash == r.NeedsHash {
			t.Errorf("%s: the hash is of the shown words", name)
		}
	}
	// An ordinary name in any script is shown as it is.
	p := skillProject()
	p.SkillFolder = "/home/u/dự án/shop"
	if r := mustResolve(t, skillFixture(t), p, nil); r.SkillFolderShown != "~/dự án/shop" {
		t.Errorf("shown %q", r.SkillFolderShown)
	}
}

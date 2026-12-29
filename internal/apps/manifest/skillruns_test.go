package manifest

import (
	"encoding/json"
	"strings"
	"testing"
)

// skillRunsFixture is the fixture app with a source of skill records, which the
// collect step takes in place of the cloud one.
func skillRunsFixture(t *testing.T, m *Manifest) {
	t.Helper()
	m.Params["skills"] = Param{Type: ParamSkills, Label: "Skills to watch"}
	delete(m.Params, "note")
	m.Sources = map[string]Source{"past": {Label: "Past runs", SkillRuns: &SkillRunsNeed{Param: "skills"}}}
	step(t, m, "collect").Sources = "past"
}

func TestSkillRunsSource(t *testing.T) {
	edit := func(f func(s *Source)) func(*testing.T, *Manifest) {
		return func(t *testing.T, m *Manifest) { editSource(m, "past", f) }
	}
	other := func(src Source, stepSources string) func(*testing.T, *Manifest) {
		return func(t *testing.T, m *Manifest) {
			m.Sources["other"] = src
			step(t, m, "collect").Sources = stepSources
		}
	}
	web := Source{Label: "Web", Egress: []string{"feed.example.com"}}
	aws := Source{Label: "Cloud", AWS: &AWSNeed{Actions: []string{"ce:GetCostAndUsage"}}}
	paid := Source{Label: "Paid", PaidAPI: &PaidAPI{Name: "x", USDPerRequest: 0.01, PerRunRequests: 1, PerMonthUSD: 1, BackfillRequests: 1}}
	const (
		src    = `source "past"`
		alone  = "cannot be in the same source as"
		one    = "only one code step"
		noHost = "reaches no host"
	)
	cases := []struct {
		name string
		edit func(t *testing.T, m *Manifest)
		want []string // none: accepted
	}{
		{"as it is", nil, nil},
		{"all, and the source is the only one", func(t *testing.T, m *Manifest) { step(t, m, "collect").Sources = "all" }, nil},
		{"beside a website another step takes", func(t *testing.T, m *Manifest) {
			m.Sources["other"] = web
			step(t, m, "check").Sources = "other"
		}, nil},
		{"all beside a source that reaches nothing", other(Source{Label: "Nothing"}, "all"), nil},
		{"no step takes it", func(t *testing.T, m *Manifest) { step(t, m, "collect").Sources = "none" }, nil},

		{"with aws", edit(func(s *Source) { s.AWS = aws.AWS }), []string{src, "skill_runs", alone, "aws"}},
		{"with github", edit(func(s *Source) {
			s.GitHub = &GitHubNeed{Permissions: map[string]string{"contents": "read"}}
			s.Egress = []string{"api.github.com"}
		}), []string{src, "skill_runs", alone, "github"}},
		{"with a host", edit(func(s *Source) { s.Egress = web.Egress }), []string{src, "skill_runs", alone, "egress"}},
		{"with a paid API", edit(func(s *Source) { s.PaidAPI = paid.PaidAPI }), []string{src, "skill_runs", alone, "paid_api"}},

		{"no param named", edit(func(s *Source) { s.SkillRuns = &SkillRunsNeed{} }), []string{src, "skill_runs.param", "skills"}},
		{"a param that is not there", edit(func(s *Source) { s.SkillRuns = &SkillRunsNeed{Param: "nope"} }),
			[]string{src, "skill_runs.param", `"nope"`}},
		{"a param of another type", edit(func(s *Source) { s.SkillRuns = &SkillRunsNeed{Param: "window_days"} }),
			[]string{src, "skill_runs.param", `"window_days"`}},

		{"two such sources", func(t *testing.T, m *Manifest) {
			m.Sources["again"] = Source{Label: "Again", SkillRuns: &SkillRunsNeed{Param: "skills"}}
		}, []string{src, "skill_runs", "at most one"}},
		{"two steps name it", func(t *testing.T, m *Manifest) { step(t, m, "check").Sources = "past" }, []string{`step "check"`, "sources", one}},
		{"another step takes all", func(t *testing.T, m *Manifest) { step(t, m, "check").Sources = "all" },
			[]string{`step "check"`, "sources", one}},
		{"an agent step names it", func(t *testing.T, m *Manifest) { step(t, m, "think").Sources = "past" },
			[]string{`step "think"`, "sources", "none"}},

		{"the step reaches a host", other(web, "all"), []string{`step "collect"`, "sources", noHost, `"other"`}},
		{"the step gets cloud access", other(aws, "all"), []string{`step "collect"`, "sources", noHost, `"other"`}},
		{"the step gets a paid API", other(paid, "all"), []string{`step "collect"`, "sources", noHost, `"other"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, files := loadFixture(t)
			skillRunsFixture(t, m)
			if tc.edit != nil {
				tc.edit(t, m)
			}
			err := Validate(m, files)
			if len(tc.want) == 0 {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
		})
	}
}

// The field is read from app.yaml, and an app without it keeps the JSON form a
// confirm stored before it existed.
func TestParseSkillRunsSource(t *testing.T) {
	m, err := Parse([]byte("sources:\n  past:\n    label: Past runs\n    skill_runs: {param: skills}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Sources["past"].SkillRuns; got == nil || got.Param != "skills" {
		t.Fatalf("skill_runs = %+v", got)
	}
	b, err := json.Marshal(Source{Label: "Web"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "SkillRuns") {
		t.Errorf("a source without skill_runs is stored as %s", b)
	}
}

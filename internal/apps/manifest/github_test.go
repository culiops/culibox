package manifest

import (
	"encoding/json"
	"strings"
	"testing"
)

// githubFixture is the fixture app with one GitHub source in place of its own,
// named by the step that used them.
func githubFixture(t *testing.T, m *Manifest) {
	t.Helper()
	m.Sources = map[string]Source{"gh": {
		Label:  "GitHub",
		GitHub: &GitHubNeed{Permissions: map[string]string{"vulnerability_alerts": "read", "contents": "read"}},
		Egress: []string{"api.github.com"},
	}}
	step(t, m, "collect").Sources = "gh"
}

// editSource changes one source in place (the map holds values).
func editSource(m *Manifest, name string, edit func(s *Source)) {
	s := m.Sources[name]
	edit(&s)
	m.Sources[name] = s
}

func TestGitHubSource(t *testing.T) {
	web := Source{Label: "Web", Egress: []string{"feed.example.com"}}
	perms := func(p map[string]string) func(*testing.T, *Manifest) {
		return func(t *testing.T, m *Manifest) {
			editSource(m, "gh", func(s *Source) { s.GitHub = &GitHubNeed{Permissions: p} })
		}
	}
	egress := func(hosts ...string) func(*testing.T, *Manifest) {
		return func(t *testing.T, m *Manifest) {
			editSource(m, "gh", func(s *Source) { s.Egress = hosts })
		}
	}
	all := func(other Source) func(*testing.T, *Manifest) {
		return func(t *testing.T, m *Manifest) {
			m.Sources["other"] = other
			step(t, m, "collect").Sources = "all"
		}
	}
	const (
		src    = `source "gh"`
		only   = "this version only reads"
		reach  = "reaches only api.github.com"
		oneSrc = "a step that holds a GitHub token reaches GitHub only: name one source"
	)
	cases := []struct {
		name string
		edit func(t *testing.T, m *Manifest)
		want []string // none: accepted
	}{
		{"two reads", nil, nil},
		{"all, and the GitHub source is the only one", func(t *testing.T, m *Manifest) { step(t, m, "collect").Sources = "all" }, nil},
		{"beside another source, the step names one", func(t *testing.T, m *Manifest) { m.Sources["other"] = web }, nil},
		{"the step names the other source", func(t *testing.T, m *Manifest) {
			m.Sources["other"] = web
			step(t, m, "collect").Sources = "other"
		}, nil},
		{"notify needs_you", func(t *testing.T, m *Manifest) { m.Notify = NotifyNeedsYou }, nil},

		{"no permissions map", perms(nil), []string{src, "github.permissions", "names no permission"}},
		{"empty permissions", perms(map[string]string{}), []string{src, "github.permissions", "names no permission"}},
		{"unknown permission", perms(map[string]string{"administration": "read"}), []string{src, "github.permissions", `"administration"`}},
		{"permission in other letter case", perms(map[string]string{"Contents": "read"}), []string{src, "github.permissions", `"Contents"`}},
		{"contents write", perms(map[string]string{"contents": "write"}), []string{src, "github.permissions", `"contents"`, only}},
		{"alerts write", perms(map[string]string{"vulnerability_alerts": "write"}), []string{src, "github.permissions", only}},
		{"level admin", perms(map[string]string{"contents": "admin"}), []string{src, "github.permissions", only}},
		{"level empty", perms(map[string]string{"contents": ""}), []string{src, "github.permissions", only}},
		{"level READ", perms(map[string]string{"contents": "READ"}), []string{src, "github.permissions", only}},

		{"aws and github", func(t *testing.T, m *Manifest) {
			editSource(m, "gh", func(s *Source) { s.AWS = &AWSNeed{Actions: []string{"ce:GetCostAndUsage"}} })
		}, []string{src, "github", "aws", "two sources"}},

		{"no egress", egress(), []string{src, "egress", "api.github.com"}},
		{"another host", egress("api.example.com"), []string{src, "egress[0]", reach}},
		{"a second host", egress("api.github.com", "api.example.com"), []string{src, "egress[1]", reach}},
		{"github.com", egress("github.com"), []string{src, "egress[0]", reach}},
		{"codeload", egress("codeload.github.com"), []string{src, "egress[0]", reach}},
		{"wildcard over GitHub", egress("*.github.com"), []string{src, "egress[0]", reach}},
		{"wildcard under the API host", egress("*.api.github.com"), []string{src, "egress[0]", reach}},
		{"upper case", egress("API.GitHub.com"), []string{src, "egress[0]"}},
		{"trailing dot", egress("api.github.com."), []string{src, "egress[0]"}},
		{"with a port", egress("api.github.com:443"), []string{src, "egress[0]"}},

		{"all beside a website", all(web), []string{`step "collect"`, "sources", oneSrc}},
		{"all beside a source with no egress", all(Source{Label: "Nothing"}), []string{`step "collect"`, "sources", oneSrc}},
		{"all beside a second GitHub source", all(Source{Label: "GitHub too",
			GitHub: &GitHubNeed{Permissions: map[string]string{"contents": "read"}}, Egress: []string{"api.github.com"}}),
			[]string{`step "collect"`, "sources", oneSrc}},
		{"agent step names the GitHub source", func(t *testing.T, m *Manifest) { step(t, m, "think").Sources = "gh" },
			[]string{`step "think"`, "sources", "none"}},
		{"agent step takes all", func(t *testing.T, m *Manifest) { step(t, m, "think").Sources = "all" },
			[]string{`step "think"`, "sources", "none"}},

		{"notify needs_you with no report.json", func(t *testing.T, m *Manifest) {
			m.Notify = NotifyNeedsYou
			step(t, m, "report").Files = []string{"report.md"}
		}, []string{"app.yaml: notify", NotifyNeedsYou, "report.json", "files"}},
		{"notify always", func(t *testing.T, m *Manifest) { m.Notify = "always" }, []string{"app.yaml: notify", `"always"`, NotifyNeedsYou}},
		{"notify in other letter case", func(t *testing.T, m *Manifest) { m.Notify = "Needs_You" }, []string{"app.yaml: notify"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, files := loadFixture(t)
			githubFixture(t, m)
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

func TestParseGitHubSource(t *testing.T) {
	m, err := Parse([]byte("notify: needs_you\nsources:\n  gh:\n    github:\n      permissions: {contents: read}\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if g := m.Sources["gh"].GitHub; g == nil || g.Permissions["contents"] != "read" || m.Notify != NotifyNeedsYou {
		t.Fatalf("parsed github %+v, notify %q", g, m.Notify)
	}
	// Read strictly: what to reach is the project's say, never the manifest's.
	if _, err := Parse([]byte("sources:\n  gh:\n    github:\n      repos: [acme/shop-web]\n")); err == nil {
		t.Fatal("an unknown field under github was accepted")
	}
}

// A confirmed manifest is stored as JSON: an app that uses neither field must
// be stored as it was before they existed.
func TestStoredFormWithoutGitHub(t *testing.T) {
	m, _ := loadFixture(t)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"GitHub"`, `"Notify"`} {
		if strings.Contains(string(b), k) {
			t.Errorf("stored form holds %s: %s", k, b)
		}
	}
}

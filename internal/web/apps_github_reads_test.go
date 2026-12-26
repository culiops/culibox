package web

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
)

// The dialog says what an app reads on GitHub itself (appsgithub.js), and drops
// the summary's line only when both say the same. jstest/apps-github-reads.test.js
// reads this file too, so the two cannot drift.
func TestGitHubReadsSentenceAsTheDialogSaysIt(t *testing.T) {
	b, err := os.ReadFile("testdata/apps-github-reads.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name   string
		GitHub struct {
			Owners      []appGitHubOwner
			Permissions []appPermission
		} `json:"github"`
		Reads string
	}
	if err := json.Unmarshal(b, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("cases: %d, %v", len(cases), err)
	}
	for _, c := range cases {
		var perms []string
		access := needs.GitHubAccess{Ceiling: map[string]string{}}
		for _, p := range c.GitHub.Permissions {
			perms = append(perms, p.Key+": read")
			access.Ceiling[p.Key] = "read"
		}
		for _, o := range c.GitHub.Owners {
			access.Owners = append(access.Owners, needs.GitHubOwner{Owner: o.Owner, App: o.App, ClientID: "Iv1.abc", Repos: o.Repos})
		}
		m, err := manifest.Parse([]byte(`
app: alerts-fixture
version: 1.0.0
summary: Lists alerts.
workspace: none
schedule: {default: "17 */4 * * *", timezone: host, missed: catch_up_once}
sources:
  github:
    label: GitHub
    github: {permissions: {` + strings.Join(perms, ", ") + `}}
    egress: [api.github.com]
steps:
  - {id: collect, kind: code, command: [collect], sources: github}
`))
		if err != nil {
			t.Fatal(c.Name, err)
		}
		res, err := needs.Resolve(m, needs.Project{GitHub: access, EffectiveEgress: needs.Egress{Allow: []string{"api.github.com"}}}, nil)
		if err != nil {
			t.Fatal(c.Name, err)
		}
		if reads, _, _ := strings.Cut(res.Summary, " · "); reads != c.Reads {
			t.Errorf("%s: the summary says %q, the file %q", c.Name, reads, c.Reads)
		}
		v := (&AppsEngine{}).gitHubView("proj", res, gitHubReads(m), projectAt{})
		if !reflect.DeepEqual(v.Owners, c.GitHub.Owners) || !reflect.DeepEqual(v.Permissions, c.GitHub.Permissions) {
			t.Errorf("%s: the preview has %+v %+v", c.Name, v.Owners, v.Permissions)
		}
	}
}

package needs

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/manifest"
)

const githubApp = `
app: alerts-fixture
version: 1.0.0
summary: Lists alerts.
workspace: none
schedule: {default: "17 */4 * * *", timezone: host, missed: catch_up_once}
sources:
  github:
    label: GitHub
    github:
      permissions: {vulnerability_alerts: read, contents: read, metadata: read}
    egress: [api.github.com]
  lists:
    label: Public lists
    egress: [www.cisa.gov]
steps:
  - {id: collect, kind: code, command: [collect], sources: github}
`

func githubManifest(t *testing.T) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte(githubApp))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

var (
	ghAcme = GitHubOwner{Owner: "acme", App: "main", ClientID: "Iv1.abc", Repos: []string{"shop-web", "shop-api", "docs-site"}}
	ghLabs = GitHubOwner{Owner: "Acme-Labs", App: "labs", ClientID: "Iv1.def", Repos: []string{"old-tool"}}
	ghOld  = GitHubOwner{Owner: "acme-old", Token: true, Repos: []string{"old-tool"}}
	ghGone = GitHubOwner{Owner: "acme-gone", App: "removed", Repos: []string{"old-tool"}}
)

// ghProject serves the whole GitHub app with these owners.
func ghProject(owners ...GitHubOwner) Project {
	return Project{
		GitHub: GitHubAccess{Owners: owners, Ceiling: map[string]string{
			"contents": "read", "metadata": "read", "vulnerability_alerts": "read",
		}},
		EffectiveEgress: Egress{Allow: []string{"api.github.com", "www.cisa.gov"}},
	}
}

func ownerNames(owners []GitHubOwner) []string {
	var out []string
	for _, o := range owners {
		out = append(out, o.Owner)
	}
	return out
}

func TestGitHubSourceResolves(t *testing.T) {
	p := ghProject(ghLabs, ghAcme)
	r := mustResolve(t, githubManifest(t), p, nil)
	s := source(t, r, "github")
	if !s.On || !s.GitHub || s.AWS {
		t.Fatalf("source = %+v", s)
	}
	if got := ownerNames(s.Owners); !slices.Equal(got, []string{"acme", "Acme-Labs"}) {
		t.Fatalf("owners = %v", got)
	}
	acme := s.Owners[0]
	if acme.App != "main" || acme.ClientID != "Iv1.abc" || !slices.Equal(acme.Repos, []string{"docs-site", "shop-api", "shop-web"}) {
		t.Fatalf("owner = %+v", acme)
	}
	if want := []string{"contents:read", "metadata:read", "vulnerability_alerts:read"}; !slices.Equal(s.Permissions, want) {
		t.Fatalf("permissions = %v", s.Permissions)
	}
	if len(s.Skipped) != 0 || len(r.Unmet) != 0 || len(r.Picks) != 0 || len(r.Actions) != 0 {
		t.Fatalf("skipped %v, unmet %+v, picks %v, actions %v", s.Skipped, r.Unmet, r.Picks, r.Actions)
	}
	if !slices.Equal(r.Hosts, []string{"api.github.com", "www.cisa.gov"}) {
		t.Fatalf("hosts = %v", r.Hosts)
	}
	if other := source(t, r, "lists"); !other.On || other.GitHub || other.Owners != nil {
		t.Fatalf("source = %+v", other)
	}
	// The project's own lists are not reordered.
	if ghAcme.Repos[0] != "shop-web" || p.GitHub.Owners[0].Owner != "Acme-Labs" {
		t.Fatalf("the project was changed: %+v", p.GitHub.Owners)
	}
}

func TestGitHubNeedsAnApp(t *testing.T) {
	two := ghOld
	two.Owner = "acme-labs"
	noApp := func(u Unmet) bool { return u.Kind == UnmetGitHub && u.Fix == FixAddGitHub && u.Source == "github" }
	for _, c := range []struct {
		name   string
		owners []GitHubOwner
		on     bool
		kind   string
		fix    string
		text   string
	}{
		{name: "no connection", kind: UnmetGitHub, fix: FixAddGitHub,
			text: "this project has no GitHub connection: add a GitHub App connection"},
		{name: "only a personal one", owners: []GitHubOwner{{Owner: "acme", Token: true, Repos: []string{"shop-web"}}},
			kind: UnmetGitHubToken, fix: FixUseGitHubApp,
			text: "CuliBox cannot limit the personal access token of acme to this app: use a GitHub App connection"},
		{name: "two personal ones", owners: []GitHubOwner{two, ghOld}, kind: UnmetGitHubToken, fix: FixUseGitHubApp,
			text: "CuliBox cannot limit the personal access tokens of acme-labs and acme-old to this app: use a GitHub App connection"},
		{name: "App no longer defined", owners: []GitHubOwner{ghGone}, kind: UnmetGitHub, fix: FixAddGitHub,
			text: "the GitHub App removed, used for acme-gone, is no longer set up in CuliBox: add it again"},
		// The owner would not be watched, so it is not left out in silence.
		{name: "one App of two no longer defined", owners: []GitHubOwner{ghAcme, ghGone}, on: true, kind: UnmetGitHub, fix: FixAddGitHub,
			text: "the GitHub App removed, used for acme-gone, is no longer set up in CuliBox: add it again"},
	} {
		r := mustResolve(t, githubManifest(t), ghProject(c.owners...), nil)
		s := source(t, r, "github")
		if s.On != c.on || s.GitHub != c.on {
			t.Fatalf("%s: source = %+v", c.name, s)
		}
		if len(r.Unmet) != 1 {
			t.Fatalf("%s: unmet = %+v", c.name, r.Unmet)
		}
		u := r.Unmet[0]
		if u.Kind != c.kind || u.Fix != c.fix || u.Source != "github" || u.Text != c.text {
			t.Fatalf("%s: unmet = %+v", c.name, u)
		}
		if c.kind == UnmetGitHub && !noApp(u) {
			t.Fatalf("%s: unmet = %+v", c.name, u)
		}
		if got := ownerNames(s.Owners); c.on != slices.Equal(got, []string{"acme"}) {
			t.Fatalf("%s: owners = %v", c.name, got)
		}
	}

	// An App owner and a token owner: the token's repositories are named.
	r := mustResolve(t, githubManifest(t), ghProject(ghOld, ghAcme), nil)
	s := source(t, r, "github")
	if !s.On || len(r.Unmet) != 0 || !slices.Equal(s.Skipped, []string{"acme-old"}) || !slices.Equal(ownerNames(s.Owners), []string{"acme"}) {
		t.Fatalf("source = %+v, unmet = %+v", s, r.Unmet)
	}
}

func TestGitHubPermissionMissing(t *testing.T) {
	p := ghProject(ghAcme)
	delete(p.GitHub.Ceiling, "vulnerability_alerts")
	r := mustResolve(t, githubManifest(t), p, nil)
	if len(r.Unmet) != 1 {
		t.Fatalf("unmet = %+v", r.Unmet)
	}
	u := r.Unmet[0]
	if u.Kind != UnmetGitHubPermission || u.Fix != FixAllowGitHub || u.Source != "github" ||
		!slices.Equal(u.Permissions, []string{"vulnerability_alerts"}) ||
		u.Text != "this project does not let apps read Dependabot alerts yet" {
		t.Fatalf("unmet = %+v", u)
	}
	// On, as a source with a host to allow is: allowing it asks for no new confirm.
	if s := source(t, r, "github"); !s.On {
		t.Fatalf("source = %+v", s)
	}
	if r.NeedsHash != mustResolve(t, githubManifest(t), ghProject(ghAcme), nil).NeedsHash {
		t.Fatal("allowing the permission changes the hash")
	}

	// Write covers read; a level that is neither does not.
	p.GitHub.Ceiling = map[string]string{"contents": "write", "metadata": "none"}
	r = mustResolve(t, githubManifest(t), p, nil)
	if len(r.Unmet) != 1 || !slices.Equal(r.Unmet[0].Permissions, []string{"metadata", "vulnerability_alerts"}) ||
		r.Unmet[0].Text != "this project does not let apps read Dependabot alerts and metadata yet" {
		t.Fatalf("unmet = %+v", r.Unmet)
	}
}

// The manifest's validator refuses these; a stored manifest is not validated
// again, so they are refused here too, whatever the project allows.
func TestGitHubOnlyReads(t *testing.T) {
	for _, c := range []struct{ name, level string }{
		{"contents", "write"},
		{"contents", ""},
		{"administration", "read"},
	} {
		m := githubManifest(t)
		m.Sources["github"].GitHub.Permissions[c.name] = c.level
		p := ghProject(ghAcme)
		p.GitHub.Ceiling[c.name] = "write"
		r := mustResolve(t, m, p, nil)
		if s := source(t, r, "github"); s.On || s.GitHub || s.Owners != nil || s.Permissions != nil {
			t.Fatalf("%s %q: source = %+v", c.name, c.level, s)
		}
		if len(r.Unmet) != 1 || r.Unmet[0].Kind != UnmetGitHubPermission || r.Unmet[0].Fix != "" ||
			!slices.Equal(r.Unmet[0].Permissions, []string{c.name}) {
			t.Fatalf("%s %q: unmet = %+v", c.name, c.level, r.Unmet)
		}
	}
}

// A token asked for with no permission named would hold all the App has.
func TestGitHubWithoutPermissions(t *testing.T) {
	m := githubManifest(t)
	m.Sources["github"].GitHub.Permissions = nil
	r := mustResolve(t, m, ghProject(ghAcme), nil)
	if s := source(t, r, "github"); s.On || s.Owners != nil {
		t.Fatalf("source = %+v", s)
	}
	if len(r.Unmet) != 1 || r.Unmet[0].Kind != UnmetGitHubPermission {
		t.Fatalf("unmet = %+v", r.Unmet)
	}
}

func TestGitHubHash(t *testing.T) {
	hash := func(m *manifest.Manifest, owners ...GitHubOwner) string {
		t.Helper()
		return mustResolve(t, m, ghProject(owners...), nil).NeedsHash
	}
	m := githubManifest(t)
	base := hash(m, ghAcme, ghLabs, ghOld)
	with := func(o GitHubOwner, f func(*GitHubOwner)) GitHubOwner {
		o.Repos = slices.Clone(o.Repos)
		f(&o)
		return o
	}

	fewer := githubManifest(t)
	delete(fewer.Sources["github"].GitHub.Permissions, "metadata")
	for name, got := range map[string]string{
		"a permission":    hash(fewer, ghAcme, ghLabs, ghOld),
		"an owner added":  hash(m, ghAcme, ghLabs, ghOld, GitHubOwner{Owner: "acme-new", App: "main", ClientID: "Iv1.abc"}),
		"an owner gone":   hash(m, ghAcme, ghOld),
		"another owner":   hash(m, with(ghAcme, func(o *GitHubOwner) { o.Owner = "acme-two" }), ghLabs, ghOld),
		"another App":     hash(m, with(ghAcme, func(o *GitHubOwner) { o.App = "other" }), ghLabs, ghOld),
		"another client":  hash(m, with(ghAcme, func(o *GitHubOwner) { o.ClientID = "Iv1.xyz" }), ghLabs, ghOld),
		"skipped gone":    hash(m, ghAcme, ghLabs),
		"another skipped": hash(m, ghAcme, ghLabs, with(ghOld, func(o *GitHubOwner) { o.Owner = "acme-older" })),
	} {
		if got == base {
			t.Errorf("%s does not change the hash", name)
		}
	}
	for name, got := range map[string]string{
		"a repository added": hash(m, with(ghAcme, func(o *GitHubOwner) { o.Repos = append(o.Repos, "old-tool") }), ghLabs, ghOld),
		"a repository gone":  hash(m, with(ghAcme, func(o *GitHubOwner) { o.Repos = o.Repos[:1] }), ghLabs, ghOld),
		"a skipped one's":    hash(m, ghAcme, ghLabs, with(ghOld, func(o *GitHubOwner) { o.Repos = []string{"docs-site"} })),
		"the order":          hash(m, ghOld, ghLabs, ghAcme),
		"the case of owners": hash(m, with(ghAcme, func(o *GitHubOwner) { o.Owner = "Acme" }),
			with(ghLabs, func(o *GitHubOwner) { o.Owner = "acme-labs" }), with(ghOld, func(o *GitHubOwner) { o.Owner = "ACME-old" })),
	} {
		if got != base {
			t.Errorf("%s changes the hash", name)
		}
	}
}

// An app without GitHub has no such field in what is hashed: an empty one would
// change every hash already confirmed.
func TestGitHubHashFieldIsAbsentWithoutGitHub(t *testing.T) {
	b, err := json.Marshal(hashSource{Name: "demo", On: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "github") {
		t.Fatalf("encoded = %s", b)
	}
}

func TestGitHubSummary(t *testing.T) {
	m := githubManifest(t)
	r := mustResolve(t, m, ghProject(ghAcme), nil)
	want := "Reads Dependabot alerts, code and metadata of 3 repositories (acme) · " +
		"reaches api.github.com and www.cisa.gov · writes nothing · " +
		"runs every 4 hours (host time) · no paid API fees · no agent run"
	if r.Summary != want {
		t.Fatalf("summary\n got: %s\nwant: %s", r.Summary, want)
	}

	r = mustResolve(t, m, ghProject(ghAcme, ghOld), nil)
	if !strings.Contains(r.Summary, "(acme) · does not cover acme-old: it uses a personal access token · reaches ") {
		t.Fatalf("summary = %s", r.Summary)
	}

	two := ghOld
	two.Owner = "acme-older"
	r = mustResolve(t, m, ghProject(ghLabs, two, ghAcme, ghOld), nil)
	if !strings.HasPrefix(r.Summary, "Reads Dependabot alerts, code and metadata of 4 repositories (acme and Acme-Labs) · "+
		"does not cover acme-old and acme-older: they use personal access tokens · ") {
		t.Fatalf("summary = %s", r.Summary)
	}

	// One repository, spelled twice.
	one := ghAcme
	one.Repos = []string{"Shop-Web", "shop-web"}
	r = mustResolve(t, m, ghProject(one), nil)
	if !strings.HasPrefix(r.Summary, "Reads Dependabot alerts, code and metadata of 1 repository (acme) · ") {
		t.Fatalf("summary = %s", r.Summary)
	}

	// Off: nothing is said to be read.
	r = mustResolve(t, m, ghProject(ghOld), nil)
	if !strings.HasPrefix(r.Summary, "Reads no cloud account · reaches www.cisa.gov · ") {
		t.Fatalf("summary = %s", r.Summary)
	}
}

func TestDescribeScheduleEveryHours(t *testing.T) {
	for cron, want := range map[string]string{
		"17 */4 * * *":  "runs every 4 hours (host time)",
		"0 */12 * * *":  "runs every 12 hours (host time)",
		"5 */1 * * *":   "runs every hour (host time)",
		"17 */5 * * *":  "runs on schedule 17 */5 * * * (host time)",
		"17 */0 * * *":  "runs on schedule 17 */0 * * * (host time)",
		"17 */24 * * *": "runs on schedule 17 */24 * * * (host time)",
		"*/5 */4 * * *": "runs on schedule */5 */4 * * * (host time)",
		"17 */4 * * 1":  "runs on schedule 17 */4 * * 1 (host time)",
		"17  */4 * * *": "runs on schedule 17  */4 * * * (host time)",
	} {
		if got, per := describeSchedule(cron); got != want || per != perRun {
			t.Errorf("%q: %q, %q; want %q", cron, got, per, want)
		}
	}
}

package permission

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

var ghReads = []string{"contents:read", "vulnerability_alerts:read"}

func ghShop(repos ...string) Target { return GitHubTarget("acme", "main", "Iv1.abc", repos, ghReads) }

func ghPower(ts ...Target) Power {
	return Power{Format: ReadFormat, Targets: ts, Hosts: []string{"api.github.com"}}
}

func TestGitHubTarget(t *testing.T) {
	repos := []string{"Shop-Web", "docs-site", "shop-web"}
	got := GitHubTarget("Acme", "main", "Iv1.abc", repos, []string{"vulnerability_alerts:read", "contents:read"})
	if got.Provider != ProviderGitHub || got.Connection != "github:acme" || got.Account != "acme" ||
		got.Identity != "github-app:main:Iv1.abc" || got.NarrowedBy != PerTask || got.Region != "" ||
		!slices.Equal(got.Repos, []string{"docs-site", "shop-web"}) || !slices.Equal(got.Actions, ghReads) {
		t.Fatalf("target = %+v", got)
	}
	if repos[0] != "Shop-Web" {
		t.Fatalf("the caller's list was changed: %v", repos)
	}
	// Whoever is not known is nobody, and one App never reads as another.
	for name, tc := range map[string]Target{
		"no owner":          GitHubTarget("", "main", "Iv1.abc", []string{"shop-web"}, ghReads),
		"no App":            GitHubTarget("acme", "", "Iv1.abc", []string{"shop-web"}, ghReads),
		"no client id":      GitHubTarget("acme", "main", "", []string{"shop-web"}, ghReads),
		"a colon in an App": GitHubTarget("acme", "main:Iv1", "abc", []string{"shop-web"}, ghReads),
		"a colon in the id": GitHubTarget("acme", "main", "Iv1:abc", []string{"shop-web"}, ghReads),
		"no repository":     GitHubTarget("acme", "main", "Iv1.abc", nil, ghReads),
		"an empty name":     GitHubTarget("acme", "main", "Iv1.abc", []string{"shop-web", ""}, ghReads),
		"no permission":     GitHubTarget("acme", "main", "Iv1.abc", []string{"shop-web"}, nil),
	} {
		if ok, why := (Power{Targets: []Target{tc}}).CoversTarget(tc); ok || why == "" {
			t.Errorf("%s: %+v is covered by itself (%q)", name, tc, why)
		}
	}
	// An owner is one connection for GitHub; no letter that only looks alike is it.
	if a, b := GitHubTarget("acme", "a", "b", nil, nil), GitHubTarget("acme-\u212a", "a", "b", nil, nil); a.Connection == b.Connection || b.Account != "acme-\u212a" {
		t.Errorf("connections %q and %q", a.Connection, b.Connection)
	}
}

func TestGitHubAppOfATarget(t *testing.T) {
	aws := awsPower().Targets[0]
	aws.Identity = "github-app:main:Iv1.abc"
	for name, tc := range map[string]struct {
		target Target
		want   string
	}{
		"a GitHub target":          {ghShop("shop-web"), "main"},
		"an App that is not known": {GitHubTarget("acme", "", "", []string{"shop-web"}, ghReads), ""},
		"an AWS target":            {aws, ""},
	} {
		if got := tc.target.GitHubApp(); got != tc.want {
			t.Errorf("%s: App %q; want %q", name, got, tc.want)
		}
	}
}

func TestCoversRepos(t *testing.T) {
	with := func(change func(*Target), repos ...string) Target {
		g := ghShop(repos...)
		change(&g)
		return g
	}
	actions := func(list ...string) func(*Target) { return func(g *Target) { g.Actions = list } }
	aws := awsPower().Targets[0]
	awsRepos := aws
	awsRepos.Repos = []string{"shop-web"}
	for name, tc := range map[string]struct {
		approved []Target
		live     Target
		why      string // "": covered
	}{
		"the same":             {[]Target{ghShop("shop-api", "shop-web")}, ghShop("shop-web", "shop-api"), ""},
		"fewer":                {[]Target{ghShop("shop-api", "shop-web")}, ghShop("shop-web"), ""},
		"one more":             {[]Target{ghShop("shop-web")}, ghShop("shop-api", "shop-web"), `"shop-api"`},
		"another one":          {[]Target{ghShop("shop-web")}, ghShop("shop-api"), `"shop-api"`},
		"other letters, live":  {[]Target{ghShop("shop-web")}, with(func(g *Target) { g.Repos = []string{"Shop-Web"} }), ""},
		"other letters before": {[]Target{with(func(g *Target) { g.Repos = []string{"Shop-Web"} })}, ghShop("shop-web"), ""},
		"none now":             {[]Target{ghShop("shop-web")}, ghShop(), "no repository"},
		"none approved":        {[]Target{ghShop()}, ghShop("shop-web"), `"shop-web"`},
		"none on both sides":   {[]Target{ghShop()}, ghShop(), "no repository"},
		"a name that is empty": {[]Target{with(func(g *Target) { g.Repos = []string{""} })}, with(func(g *Target) { g.Repos = []string{""} }), "repository"},
		"one more permission":  {[]Target{ghShop("shop-web")}, with(actions("contents:read", "issues:read"), "shop-web"), `"issues:read"`},
		"another level":        {[]Target{ghShop("shop-web")}, with(actions("contents:write"), "shop-web"), `"contents:write"`},
		"another App":          {[]Target{ghShop("shop-web")}, GitHubTarget("acme", "labs", "Iv1.abc", []string{"shop-web"}, ghReads), "identity"},
		"another client id":    {[]Target{ghShop("shop-web")}, GitHubTarget("acme", "main", "Iv1.def", []string{"shop-web"}, ghReads), "identity"},
		"another owner":        {[]Target{ghShop("shop-web")}, GitHubTarget("acme-labs", "main", "Iv1.abc", []string{"shop-web"}, ghReads), "connection"},
		// One approved target covers, never several put together.
		"write on one, read on both: write on the other": {[]Target{with(actions("contents:read"), "docs-site", "shop-web"), with(actions("contents:write"), "docs-site")},
			with(actions("contents:write"), "shop-web"), `"shop-web"`},
		"the same, in the other order": {[]Target{with(actions("contents:write"), "docs-site"), with(actions("contents:read"), "docs-site", "shop-web")},
			with(actions("contents:write"), "shop-web"), `"contents:write"`},
		"repositories of two targets":  {[]Target{ghShop("docs-site"), ghShop("shop-web")}, ghShop("docs-site", "shop-web"), "approval does not name"},
		"permissions of two targets":   {[]Target{with(actions("contents:read"), "shop-web"), with(actions("issues:read"), "shop-web")}, with(actions("contents:read", "issues:read"), "shop-web"), "approval does not name"},
		"the second of two is enough":  {[]Target{ghShop("docs-site"), ghShop("shop-web")}, ghShop("shop-web"), ""},
		"AWS with repositories, live":  {[]Target{aws}, awsRepos, "repositories"},
		"AWS with repositories before": {[]Target{awsRepos}, aws, "repositories"},
		"AWS with them on both sides":  {[]Target{awsRepos}, awsRepos, "repositories"},
	} {
		t.Run(name, func(t *testing.T) {
			ok, why := ghPower(tc.approved...).CoversTarget(tc.live)
			checkCovered(t, ok, why, tc.why)
			ok, why = Covers(ghPower(tc.approved...), ghPower(tc.live))
			checkCovered(t, ok, why, tc.why)
			// As the store keeps it.
			ok, why = Covers(throughJSON(t, ghPower(tc.approved...)), throughJSON(t, ghPower(tc.live)))
			checkCovered(t, ok, why, tc.why)
		})
	}
}

func TestDigestHasRepos(t *testing.T) {
	read, write := []string{"contents:read"}, []string{"contents:write"}
	on := func(repo string, actions []string) Target {
		return GitHubTarget("acme", "main", "Iv1.abc", []string{repo}, actions)
	}
	base := ghPower(ghShop("shop-api", "shop-web")).Digest()
	for name, p := range map[string]Power{
		"one more":       ghPower(ghShop("docs-site", "shop-api", "shop-web")),
		"one less":       ghPower(ghShop("shop-web")),
		"none":           ghPower(ghShop()),
		"another App":    ghPower(GitHubTarget("acme", "labs", "Iv1.abc", []string{"shop-api", "shop-web"}, ghReads)),
		"another id":     ghPower(GitHubTarget("acme", "main", "Iv1.def", []string{"shop-api", "shop-web"}, ghReads)),
		"a joined name":  ghPower(ghShop("shop-api shop-web")),
		"another action": ghPower(GitHubTarget("acme", "main", "Iv1.abc", []string{"shop-api", "shop-web"}, read)),
	} {
		if p.Digest() == base {
			t.Errorf("%s has the same digest", name)
		}
	}
	mixed := ghShop("shop-api", "shop-web")
	mixed.Repos = []string{"Shop-Web", "shop-api", "shop-web"}
	if ghPower(mixed).Digest() != base {
		t.Error("the order and the letter case of the repositories change the digest")
	}
	one, two := ghPower(on("docs-site", write), on("shop-web", read)), ghPower(on("docs-site", read), on("shop-web", write))
	if one.Digest() == two.Digest() {
		t.Error("write on one and read on the other is the same as the other way round")
	}
	if back := ghPower(on("shop-web", read), on("docs-site", write)); one.Digest() != back.Digest() {
		t.Error("the order of the targets changes the digest")
	}
	// Two parts of one list are one list, as for every target.
	if a, b := ghPower(on("shop-web", read), on("shop-web", write)), ghPower(on("shop-web", append(slices.Clone(write), read...))); a.Digest() != b.Digest() {
		t.Error("the permissions of one repository in two parts have another digest")
	}
	// An approval without repositories is stored as it was.
	if b, err := json.Marshal(awsPower()); err != nil || strings.Contains(string(b), "repos") {
		t.Errorf("AWS power = %s, %v", b, err)
	}
	if got := throughJSON(t, ghPower(ghShop("shop-web"))); !slices.Equal(got.Targets[0].Repos, []string{"shop-web"}) {
		t.Errorf("read back: %+v", got.Targets[0])
	}
}

func TestOnlyMoreRepos(t *testing.T) {
	labs := func(repos ...string) Target { return GitHubTarget("acme-labs", "labs", "Iv1.def", repos, ghReads) }
	aws := awsPower().Targets[0]
	otherAWS := aws
	otherAWS.Identity += "-2"
	approved := ghPower(aws, ghShop("shop-api", "shop-web"), labs("old-tool"))
	change := func(f func(p *Power)) Power {
		p := ghPower(aws, ghShop("docs-site", "shop-api", "shop-web"), labs("old-tool"))
		f(&p)
		return p
	}
	added := []string{"acme/docs-site"}
	for name, tc := range map[string]struct {
		live  Power
		added []string
		ok    bool
	}{
		"one more":                          {change(func(*Power) {}), added, true},
		"in other letters":                  {change(func(p *Power) { p.Targets[1].Repos[0] = "Docs-Site" }), added, true},
		"one more and one less":             {change(func(p *Power) { p.Targets[1] = ghShop("docs-site", "shop-web") }), added, true},
		"one more of each owner":            {change(func(p *Power) { p.Targets[2] = labs("docs-site", "old-tool") }), []string{"acme-labs/docs-site", "acme/docs-site"}, true},
		"one more, and an owner less":       {change(func(p *Power) { p.Targets = p.Targets[:2] }), added, true},
		"one more, and less is read":        {change(func(p *Power) { p.Targets[1].Actions = p.Targets[1].Actions[:1] }), added, true},
		"nothing more":                      {approved, nil, false},
		"fewer":                             {change(func(p *Power) { p.Targets[1] = ghShop("shop-web") }), nil, false},
		"none of the approved ones is left": {change(func(p *Power) { p.Targets[1] = ghShop("docs-site") }), added, false},
		"and a new action":                  {change(func(p *Power) { p.Targets[1].Actions = append(p.Targets[1].Actions, "issues:read") }), added, false},
		"and another App":                   {change(func(p *Power) { p.Targets[1].Identity = "github-app:labs:Iv1.abc" }), nil, false},
		"and another client id":             {change(func(p *Power) { p.Targets[1].Identity = "github-app:main:Iv1.def" }), nil, false},
		"and another host":                  {change(func(p *Power) { p.Hosts = append(p.Hosts, "example.com") }), added, false},
		"and a paid API":                    {change(func(p *Power) { p.PaidAPIs = []PaidAPI{{Name: "x"}} }), added, false},
		"and other details":                 {change(func(p *Power) { p.Body = json.RawMessage(`{"a":1}`) }), added, false},
		"and another format":                {change(func(p *Power) { p.Format = "culibox.read/2" }), added, false},
		"and a new owner": {change(func(p *Power) {
			p.Targets = append(p.Targets, GitHubTarget("acme-new", "main", "Iv1.abc", []string{"shop-web"}, ghReads))
		}), added, false},
		"and another role of an AWS account": {change(func(p *Power) { p.Targets[0] = otherAWS }), added, false},
		"and AWS with repositories":          {change(func(p *Power) { p.Targets[0].Repos = []string{"shop-web"} }), added, false},
		"no repository at all":               {change(func(p *Power) { p.Targets[1] = ghShop() }), nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			if covered, _ := Covers(approved, tc.live); tc.ok && covered {
				t.Fatal("it is covered already")
			}
			got, ok := OnlyMoreRepos(approved, tc.live)
			if !slices.Equal(got, tc.added) || ok != tc.ok {
				t.Fatalf("OnlyMoreRepos = %v, %v; want %v, %v", got, ok, tc.added, tc.ok)
			}
		})
	}
	// Only while all that the grown target does is reading, also when that write
	// was approved for the others.
	mayWrite := func(repos ...string) Target {
		return GitHubTarget("acme", "main", "Iv1.abc", repos, []string{"contents:write", "metadata:read"})
	}
	if got, ok := OnlyMoreRepos(ghPower(mayWrite("shop-web")), ghPower(mayWrite("docs-site", "shop-web"))); ok || !slices.Equal(got, added) {
		t.Errorf("with a write: %v, %v", got, ok)
	}
	// A target that writes and did not grow is not in the way of one that reads.
	labsWrite := GitHubTarget("acme-labs", "labs", "Iv1.def", []string{"old-tool"}, []string{"contents:write"})
	if _, ok := OnlyMoreRepos(ghPower(ghShop("shop-web"), labsWrite), ghPower(ghShop("docs-site", "shop-web"), labsWrite)); !ok {
		t.Error("a write that did not grow is in the way")
	}
	if got, ok := OnlyMoreRepos(Power{}, ghPower(ghShop("shop-web"))); ok || got != nil {
		t.Errorf("against no approval: %v, %v", got, ok)
	}
	if live := change(func(*Power) {}); len(live.Targets[1].Repos) != 3 {
		t.Errorf("the live power was changed: %v", live.Targets[1].Repos)
	}
}

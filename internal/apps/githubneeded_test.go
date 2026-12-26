package apps

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/permission"
)

// gitHubGaps are the ways a project can fail the GitHub source of githubCatalog,
// with the words of needs.
var gitHubGaps = map[string]struct {
	access needs.GitHubAccess
	words  string
}{
	"no connection": {needs.GitHubAccess{}, "this project has no GitHub connection: add a GitHub App connection"},
	"a personal access token only": {needs.GitHubAccess{Owners: []needs.GitHubOwner{{Owner: "acme", Token: true, Repos: []string{"shop-web"}}}},
		"CuliBox cannot limit the personal access token of acme to this app: use a GitHub App connection"},
	"an App that is gone, beside a good owner": {needs.GitHubAccess{Owners: []needs.GitHubOwner{ghOwner("acme", "shop-web"),
		{Owner: "acme-labs", App: "labs", Repos: []string{"old-tool"}}}, Ceiling: map[string]string{"contents": "read", "vulnerability_alerts": "read"}},
		"the GitHub App labs, used for acme-labs, is no longer set up in CuliBox: add it again"},
	"a permission apps do not have here": {needs.GitHubAccess{Owners: []needs.GitHubOwner{ghOwner("acme", "shop-web")}, Ceiling: map[string]string{"contents": "read"}},
		"this project does not let apps read Dependabot alerts yet"},
}

func (r *rig) setGitHub(a needs.GitHubAccess) {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	r.proj.GitHub = a
}

// An app that reads GitHub is not turned on, nor confirmed, while GitHub is
// missing: it would find nothing and say so.
func TestGitHubNeededBeforeTurnOn(t *testing.T) {
	for name, gap := range gitHubGaps {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, githubCatalog(t, nil))
			r.setGitHub(gap.access)
			sh := r.shown(t, nil, nil)
			_, err := r.svc.EnableTerm("proj", "fixture", nil, nil, nil, sh, permission.Term90Days, "web")
			var need *GitHubNeeded
			if !errors.As(err, &need) || need.Text != gap.words || err.Error() != gap.words {
				t.Fatalf("turn on = %v; want %q", err, gap.words)
			}
			if list, _ := r.st.ListInstances(); len(list) != 0 || len(r.au.appActions()) != 0 {
				t.Fatalf("%d instances, rows %v", len(list), r.au.appActions())
			}

			// The same for the confirm of an app that is on, also beside a stale list.
			r.setOwners(ghOwner("acme", "shop-web"))
			in, _ := r.into(t, permission.Approved)
			if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, ReasonProjectChanged); err != nil {
				t.Fatal(err)
			}
			before, rows := r.get(t, in.ID), len(r.au.appActions())
			r.setGitHub(gap.access)
			for _, sh := range []Shown{r.shown(t, nil, nil), {NeedsHash: "stale", PowerDigest: "stale"}} {
				err := r.svc.ReconfirmShown("proj", "fixture", nil, nil, nil, sh, "web")
				if need = nil; !errors.As(err, &need) || need.Text != gap.words {
					t.Fatalf("confirm = %v; want %q", err, gap.words)
				}
			}
			if after := r.get(t, in.ID); after != before || len(r.au.appActions()) != rows {
				t.Fatalf("the refused confirm changed the app, or wrote a row: %+v", after)
			}

			// And for turning it on again.
			r.setOwners(ghOwner("acme", "shop-web"))
			r.stop(t)
			r.setGitHub(gap.access)
			if _, err := r.svc.EnableTerm("proj", "fixture", nil, nil, nil, r.shown(t, nil, nil), permission.Term90Days, "web"); !errors.As(err, &need) {
				t.Fatalf("turn on again = %v", err)
			}
		})
	}
	// An app that does not read GitHub is never asked for it.
	r := newRig(t, fixtureCatalog(t, nil))
	r.setGitHub(gitHubGaps["a personal access token only"].access)
	r.enable(t, "proj")
}

// The rows of a turn on and of a confirm name whose repositories the app reads,
// and through which App, as they name an AWS account.
func TestConfirmRowsNameGitHubOwners(t *testing.T) {
	r := newRig(t, bothCatalog(t))
	r.setOwners(ghOwner("Acme", "shop-web"), ghOwner("acme-labs", "old-tool"))
	in, _ := r.into(t, permission.Approved)
	const owners = "code=github Acme (main), acme-labs (main)"
	if rows := r.rowsOf(ActionEnable); len(rows) != 1 || !strings.Contains(rows[0], " · "+owners+" · ") || !strings.Contains(rows[0], "=prod (1234…)") {
		t.Fatalf("turn on rows %q", rows)
	}
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, ReasonProjectChanged); err != nil {
		t.Fatal(err)
	}
	r.confirm(t)
	if rows := r.rowsOf(ActionReconfirm); len(rows) != 1 || !strings.Contains(rows[0], " · "+owners+" · ") {
		t.Fatalf("confirm rows %q", rows)
	}
}

// A pause for repositories names those that are missing now: the ones of the
// moment it paused may have changed since.
func TestPauseNow(t *testing.T) {
	r := githubRig(t, githubCatalog(t, nil), "shop-web")
	in, _ := r.into(t, permission.Approved)
	r.setOwners(ghOwner("acme", "shop-web", "shop-api"))
	r.tick(t)
	pause := func(owners ...needs.GitHubOwner) (string, []string) {
		if len(owners) > 0 {
			r.setOwners(owners...)
		}
		in := r.get(t, in.ID)
		if in.PauseReason != ReasonReposAdded+" (acme/shop-api)" {
			t.Fatalf("stored reason %q", in.PauseReason)
		}
		return PauseNow(in, r.svc.Live(in))
	}
	for _, tc := range []struct {
		name   string
		owners []needs.GitHubOwner
		reason string
		added  []string
	}{
		{"as it paused", nil, ReasonReposAdded + " (acme/shop-api)", []string{"acme/shop-api"}},
		{"more since", []needs.GitHubOwner{ghOwner("acme", "shop-web", "shop-api", "Docs-Site")},
			ReasonReposAdded + " (2 repositories: acme/docs-site, acme/shop-api)", []string{"acme/docs-site", "acme/shop-api"}},
		{"another one", []needs.GitHubOwner{ghOwner("acme", "shop-web", "old-tool")}, ReasonReposAdded + " (acme/old-tool)", []string{"acme/old-tool"}},
		{"taken out again", []needs.GitHubOwner{ghOwner("acme", "shop-web")}, "", nil},
		{"cannot be said", []needs.GitHubOwner{ghOwner("acme")}, ReasonReposAdded, nil},
	} {
		if reason, added := pause(tc.owners...); reason != tc.reason || !slices.Equal(added, tc.added) {
			t.Errorf("%s: %q %v; want %q %v", tc.name, reason, added, tc.reason, tc.added)
		}
	}
	// Any other pause keeps its words.
	in = r.get(t, in.ID)
	in.PauseReason = ReasonProjectChanged
	if reason, added := PauseNow(in, r.svc.Live(in)); reason != ReasonProjectChanged || added != nil {
		t.Errorf("another pause: %q %v", reason, added)
	}
	in.Paused, in.PauseReason = "", ""
	if reason, added := PauseNow(in, r.svc.Live(in)); reason != "" || added != nil {
		t.Errorf("no pause: %q %v", reason, added)
	}
}

package apps

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
)

const githubSource = `  code:
    label: GitHub
    github:
      permissions: {contents: read, vulnerability_alerts: read}
    egress: [api.github.com]
`

// githubCatalog is the fixture app with a GitHub source in place of its AWS one.
func githubCatalog(t *testing.T, edit func(string) string) *catalog.Catalog {
	return fixtureCatalog(t, func(y string) string {
		from, to := strings.Index(y, "  demo:\n"), strings.Index(y, "steps:\n")
		if from < 0 || to < from {
			t.Fatal("fixture has no demo source")
		}
		y = replaceOnce(t, y[:from]+githubSource+y[to:], "sources: demo", "sources: code")
		if edit != nil {
			y = edit(y)
		}
		return y
	})
}

// bothCatalog is the fixture app with a GitHub source beside its AWS one.
func bothCatalog(t *testing.T) *catalog.Catalog {
	return fixtureCatalog(t, func(y string) string {
		y = replaceOnce(t, y, "steps:\n", githubSource+"steps:\n")
		return replaceOnce(t, y, "inputs: [collect, think, check]\n    sources: none", "inputs: [collect, think, check]\n    sources: code")
	})
}

func ghOwner(name string, repos ...string) needs.GitHubOwner {
	return needs.GitHubOwner{Owner: name, App: "main", ClientID: "Iv1.abc", Repos: repos}
}

func (r *rig) setOwners(owners ...needs.GitHubOwner) {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	r.proj.GitHub = needs.GitHubAccess{Owners: owners, Ceiling: map[string]string{
		"contents": "read", "metadata": "read", "vulnerability_alerts": "read"}}
}

func githubRig(t *testing.T, cat *catalog.Catalog, repos ...string) *rig {
	t.Helper()
	r := newRig(t, cat)
	r.setOwners(ghOwner("acme", repos...))
	return r
}

func onAcme(repos ...string) permission.Target {
	return permission.GitHubTarget("acme", "main", "Iv1.abc", repos, []string{"contents:read", "vulnerability_alerts:read"})
}

// mayRead says whether a credential for these repositories of acme would leave,
// under the app's newest record.
func (r *rig) mayRead(t *testing.T, id string, repos ...string) error {
	t.Helper()
	return r.svc.Approvals().Check(broker.StepApproval{RequestID: r.latest(t, id).ID, NeedsHash: r.get(t, id).NeedsHash}, onAcme(repos...), r.clock())
}

func (r *rig) nextStep(t *testing.T, id string) error {
	t.Helper()
	return r.svc.BeforeStep(broker.StepApproval{RequestID: r.latest(t, id).ID, NeedsHash: r.get(t, id).NeedsHash})
}

func (r *rig) claim(t *testing.T, id, trigger string) error {
	t.Helper()
	in := r.get(t, id)
	_, err := r.st.ClaimRun(store.Run{ID: newHex(t), InstanceID: id, Trigger: trigger, State: store.StateRunning,
		AppVersion: in.Version, NeedsHash: in.NeedsHash, CreatedAt: r.clock(), StartedAt: r.clock()})
	return err
}

// rowsOf are the details of the audit rows with this action.
func (r *rig) rowsOf(action string) []string {
	r.au.mu.Lock()
	defer r.au.mu.Unlock()
	var out []string
	for _, e := range r.au.events {
		if e.Action == action {
			out = append(out, e.Detail)
		}
	}
	return out
}

func ptr(q permission.Request) *permission.Request { return &q }

func reposOf(t *testing.T, p permission.Power, owner string) []string {
	t.Helper()
	g := targetOf(&p, "github:"+owner)
	if g == nil {
		t.Fatalf("no target for %s in %+v", owner, p.Targets)
	}
	return g.Repos
}

// asked is a signer that notes every connection it is asked about.
func (r *rig) asked(next Signer) (Signer, *[]string) {
	var got []string
	return signerFunc(func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
		got = append(got, connection)
		return next.Target(project, connection, app, actions, prev)
	}), &got
}

func TestPowerOfGitHub(t *testing.T) {
	r := newRig(t, bothCatalog(t))
	r.setOwners(ghOwner("Acme-Labs", "old-tool"), ghOwner("Acme", "Shop-Web", "docs-site"))
	sg, asked := r.asked(r.svc.cfg.Signer)
	r.svc.cfg.Signer = sg
	in, _ := r.into(t, permission.Approved)
	p := r.latest(t, in.ID).Power
	var conns []string
	for _, x := range p.Targets {
		conns = append(conns, x.Connection)
	}
	if !slices.Equal(conns, []string{"prod", "github:acme", "github:acme-labs"}) {
		t.Fatalf("targets %q; want the AWS connection and one for each owner", conns)
	}
	acme := *targetOf(&p, "github:acme")
	if want := onAcme("docs-site", "shop-web"); !slices.Equal(acme.Repos, want.Repos) || !slices.Equal(acme.Actions, want.Actions) ||
		acme.Identity != want.Identity || acme.Account != "acme" || acme.Provider != permission.ProviderGitHub || acme.NarrowedBy != permission.PerTask {
		t.Errorf("target %+v; want %+v", acme, want)
	}
	if !slices.Equal(reposOf(t, p, "acme-labs"), []string{"old-tool"}) {
		t.Errorf("the other owner: %+v", p.Targets[2])
	}

	// The role of the AWS connection changes: the GitHub targets stay as they are.
	premade, more := r.asked(r.premade())
	r.svc.cfg.Signer = premade
	if err := r.svc.Resign("prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	q := r.latest(t, in.ID)
	if q.State != permission.Approved || q.Power.Targets[0].Identity != appRole {
		t.Fatalf("record %s %+v", q.State, q.Power.Targets[0])
	}
	for _, c := range conns[1:] {
		if was, now := (permission.Power{Targets: []permission.Target{*targetOf(&p, c)}}), (permission.Power{Targets: []permission.Target{*targetOf(&q.Power, c)}}); was.Digest() != now.Digest() {
			t.Errorf("%s: %+v, was %+v", c, now, was)
		}
	}
	if ok, why := r.gate()(r.get(t, in.ID)); !ok {
		t.Errorf("gate %s", why)
	}

	// Nor does anything else ask how an owner on GitHub signs in to AWS.
	if err := r.svc.Resign("github:acme", "web", "test"); err != nil || r.latest(t, in.ID).ID != q.ID {
		t.Errorf("Resign of an owner = %v, record %q", err, r.latest(t, in.ID).ID)
	}
	if _, ok := r.svc.withoutLimit(in, q.Power, "github:acme"); ok {
		t.Error("an owner on GitHub can lose an AWS limit")
	}
	r.lastRun(t, in, "x", store.NoLimit{Connection: "github:acme", Code: "AccessDenied", Lost: true})
	if l, ok := r.lostLimit(t, in); ok {
		t.Errorf("a lost AWS limit of an owner: %+v", l)
	}
	for _, o := range r.svc.OwnRoles("fixture", q.Power) {
		if o.Connection != "prod" {
			t.Errorf("own role %+v", o)
		}
	}
	if role, err := r.svc.Approvals().AppRole(q.ID, "github:acme"); role != nil || err != nil {
		t.Errorf("AppRole of an owner = %+v, %v", role, err)
	}
	roles, err := r.svc.LiveRoles()
	if err != nil || !slices.Equal(roles, []unattended.LiveRole{{Project: "proj", App: "fixture", Connection: "prod", Account: "123456789012"}}) {
		t.Errorf("LiveRoles = %+v, %v", roles, err)
	}
	for _, c := range append(*asked, *more...) {
		if c != "prod" {
			t.Fatalf("the AWS signer was asked about %q", c)
		}
	}

	// An app that only reads GitHub asks it nothing at all, and is on no connection.
	r = githubRig(t, githubCatalog(t, nil), "shop-web")
	sg, asked = r.asked(r.svc.cfg.Signer)
	r.svc.cfg.Signer = sg
	in, _ = r.into(t, permission.Approved)
	if err := errors.Join(r.svc.Resign("prod", "web", "test"), r.nextStep(t, in.ID)); err != nil {
		t.Error(err)
	}
	if on, err := r.svc.OnConnection("prod"); err != nil || len(on) != 0 {
		t.Errorf("OnConnection = %+v, %v", on, err)
	}
	if len(*asked) != 0 {
		t.Errorf("the AWS signer was asked about %q", *asked)
	}
}

// Two sources read the same owners: one target for each owner, with what both
// read.
func TestPowerOfTwoGitHubSources(t *testing.T) {
	r := githubRig(t, githubCatalog(t, func(y string) string {
		return replaceOnce(t, y, "steps:\n", "  meta:\n    label: Metadata\n    github:\n      permissions: {contents: read, metadata: read}\n    egress: [api.github.com]\nsteps:\n")
	}), "shop-web")
	in, _ := r.into(t, permission.Approved)
	p := r.latest(t, in.ID).Power
	if len(p.Targets) != 1 || !slices.Equal(p.Targets[0].Actions, []string{"contents:read", "metadata:read", "vulnerability_alerts:read"}) {
		t.Fatalf("targets %+v", p.Targets)
	}
	if n := len(p.Hosts); n == 0 || !slices.Contains(p.Hosts, "api.github.com") {
		t.Errorf("hosts %v", p.Hosts)
	}
}

// What cannot be said of GitHub is no power, and is told as GitHub's.
func TestPowerOfGitHubNotKnown(t *testing.T) {
	for name, owners := range map[string][]needs.GitHubOwner{
		"an owner with no repository":         {ghOwner("acme")},
		"one of two has none":                 {ghOwner("acme", "shop-web"), ghOwner("acme-labs")},
		"an App whose name reads as another":  {{Owner: "acme", App: "main:x", ClientID: "Iv1.abc", Repos: []string{"shop-web"}}},
		"an owner twice, on different Apps":   {ghOwner("acme", "shop-web"), {Owner: "Acme", App: "labs", ClientID: "Iv1.def", Repos: []string{"shop-web"}}},
		"an owner twice, other repositories":  {ghOwner("acme", "shop-web"), ghOwner("ACME", "shop-api")},
		"a repository that is an empty entry": {ghOwner("acme", "shop-web", "")},
	} {
		t.Run(name, func(t *testing.T) {
			r := githubRig(t, githubCatalog(t, nil), "shop-web")
			r.setOwners(owners...)
			if _, _, err := r.svc.PreviewPower("proj", "fixture", nil, nil); !errors.Is(err, ErrPowerUnknown) || strings.Contains(err.Error(), "AWS") {
				t.Fatalf("PreviewPower = %v", err)
			}
			// The same for an app that is on.
			r.setOwners(ghOwner("acme", "shop-web"), ghOwner("acme-labs", "old-tool"))
			if len(owners) == 1 || strings.HasPrefix(name, "an owner twice") {
				r.setOwners(ghOwner("acme", "shop-web"))
			}
			in, _ := r.into(t, permission.Approved)
			r.setOwners(owners...)
			lv := r.svc.Live(in)
			if ok, why := ApprovalDecision(in, lv); ok || strings.Contains(why, "AWS") {
				t.Errorf("gate open %v: %q", ok, why)
			}
			if lv.PowerKnown || lv.Hold != ReasonGitHubUnknown {
				t.Errorf("power known %v, hold %q", lv.PowerKnown, lv.Hold)
			}
		})
	}
}

func TestRepositoryAdded(t *testing.T) {
	for name, cat := range map[string]*catalog.Catalog{"only GitHub": githubCatalog(t, nil), "beside AWS": bothCatalog(t)} {
		for _, term := range []permission.Term{permission.Term90Days, permission.TermUntilStopped} {
			t.Run(name+" "+string(term), func(t *testing.T) {
				r := githubRig(t, cat, "shop-web", "shop-api")
				in := r.turnOn(t, term)
				run := r.approve(t, in).ID
				was := r.latest(t, in.ID)
				old := r.card(t, in.ID)
				r.at(testNow.AddDate(0, 0, 10))
				r.setOwners(ghOwner("acme", "shop-web", "shop-api", "Docs-Site"))

				words := ReasonReposAdded + " (acme/docs-site)"
				if ok, why := r.gate()(r.get(t, in.ID)); ok || why != words {
					t.Fatalf("before the tick: gate %v %q", ok, why)
				}
				if err := r.mayRead(t, in.ID, "docs-site", "shop-api", "shop-web"); !errors.Is(err, permission.ErrOtherPower) {
					t.Fatalf("a credential for the wider set: %v", err)
				}
				for range 2 { // the next one changes nothing
					r.tick(t)
					got := r.get(t, in.ID)
					if got.Paused != PausedNeedReconfirm || got.PauseReason != words {
						t.Fatalf("paused %q %q", got.Paused, got.PauseReason)
					}
					if q := r.latest(t, in.ID); q.ID != was.ID || q.State != permission.Approved || got.ApprovedHash != got.NeedsHash {
						t.Fatalf("record %s %s, approved %q", q.ID, q.State, got.ApprovedHash)
					}
				}
				if rows := r.rowsOf(ActionPaused); len(rows) != 1 || rows[0] != words {
					t.Errorf("audit %q", rows)
				}
				if ok, why := r.gate()(r.get(t, in.ID)); ok || why != words {
					t.Errorf("gate %v %q", ok, why)
				}
				// Nothing runs, a run that is going stops at its next step, and only
				// what was approved can still be read.
				for _, trigger := range []string{"schedule", store.TriggerTrial} {
					if err := r.claim(t, in.ID, trigger); !errors.Is(err, store.ErrNotRunnable) {
						t.Errorf("%s: claim = %v", trigger, err)
					}
				}
				var ref *Refusal
				if err := r.nextStep(t, in.ID); !errors.As(err, &ref) || ref.Words != words {
					t.Errorf("next step = %v", err)
				}
				if err := r.mayRead(t, in.ID, "docs-site"); !errors.Is(err, permission.ErrOtherPower) {
					t.Errorf("the new repository: %v", err)
				}
				if err := r.mayRead(t, in.ID, "shop-api", "shop-web"); err != nil {
					t.Errorf("the approved ones: %v", err)
				}

				// The confirm is bound to what was on screen: the old list is not it, nor
				// is one that grew once more.
				shown := r.shown(t, nil, nil)
				if old.NeedsHash != shown.NeedsHash || old.PowerDigest == shown.PowerDigest {
					t.Fatalf("shown %+v, before %+v", shown, old)
				}
				confirm := func(sh Shown) error {
					return r.svc.ReconfirmShown("proj", "fixture", nil, nil, nil, sh, "web")
				}
				if err := confirm(old); !errors.Is(err, ErrNeedsChanged) {
					t.Fatalf("the old list: %v", err)
				}
				r.setOwners(ghOwner("acme", "shop-web", "shop-api", "docs-site", "old-tool"))
				if err := confirm(shown); !errors.Is(err, ErrNeedsChanged) {
					t.Fatalf("one more since: %v", err)
				}
				r.setOwners(ghOwner("acme", "shop-web", "shop-api", "docs-site"))
				if keeps, err := r.svc.KeepsApproval("proj", "fixture", nil, nil); err != nil || !keeps {
					t.Errorf("KeepsApproval = %v, %v", keeps, err)
				}
				// Its audit row first: without it nothing is given.
				r.au.failOn = ActionPermissionRenewed
				if err := confirm(shown); err == nil || r.latest(t, in.ID).ID != was.ID || r.get(t, in.ID).Paused == "" {
					t.Fatalf("with the audit down: %v", err)
				}
				r.au.failOn = ""
				if err := confirm(shown); err != nil {
					t.Fatal(err)
				}
				q := r.want(t, in.ID, is{state: permission.Approved, start: was.StartsAt, end: was.EndsAt, trialRun: run, approved: true, open: true})
				if q.ID == was.ID || q.Term != term || !slices.Equal(reposOf(t, q.Power, "acme"), []string{"docs-site", "shop-api", "shop-web"}) {
					t.Errorf("record %+v", q)
				}
				if got := r.get(t, in.ID); got.Paused != "" {
					t.Errorf("paused %q", got.Paused)
				}
				if err := errors.Join(r.mayRead(t, in.ID, "docs-site", "shop-api", "shop-web"), r.nextStep(t, in.ID), r.claim(t, in.ID, "schedule")); err != nil {
					t.Error(err)
				}
				rows := r.rowsOf(ActionPermissionRenewed)
				if last := rows[len(rows)-1]; !strings.HasPrefix(last, "request "+q.ID) || !strings.Contains(last, "1 more repository: acme/docs-site") {
					t.Errorf("audit %q", last)
				}
				rows = r.rowsOf(ActionReconfirm)
				if last := rows[len(rows)-1]; !strings.HasPrefix(last, "approval kept · ") {
					t.Errorf("audit %q", last)
				}
			})
		}
	}
}

// Whoever sees the new repository first pauses the app, and the approval stays.
func TestRepositoryAddedSeenFirst(t *testing.T) {
	words := ReasonReposAdded + " (acme/shop-api)"
	for name, see := range map[string]func(t *testing.T, r *rig, in store.Instance){
		"the minute's look": func(t *testing.T, r *rig, _ store.Instance) { r.tick(t) },
		"the next step of a run": func(t *testing.T, r *rig, in store.Instance) {
			if err := r.claim(t, in.ID, "schedule"); err != nil {
				t.Fatal(err)
			}
			var ref *Refusal
			if err := r.nextStep(t, in.ID); !errors.As(err, &ref) || ref.Words != words {
				t.Errorf("next step = %v", err)
			}
		},
		"with no audit log": func(t *testing.T, r *rig, in store.Instance) {
			r.au.failOn = "*"
			var ref *Refusal
			if err := r.nextStep(t, in.ID); !errors.As(err, &ref) || ref.Words != words {
				t.Errorf("next step = %v", err)
			}
			r.au.failOn = ""
		},
		"a trial": func(t *testing.T, r *rig, in store.Instance) {
			if err := r.svc.BeforeTrial(in); err != nil {
				t.Fatal(err)
			}
		},
		"an update": func(t *testing.T, r *rig, _ store.Instance) {
			r.load(t, githubCatalog(t, func(y string) string { return replaceOnce(t, y, "version: 1.0.0", "version: 1.0.1") }))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := githubRig(t, githubCatalog(t, nil), "shop-web")
			in, _ := r.into(t, permission.Approved)
			r.setOwners(ghOwner("acme", "shop-web", "shop-api"))
			see(t, r, in)
			got := r.get(t, in.ID)
			if got.Paused != PausedNeedReconfirm || got.PauseReason != words || got.ApprovedHash != got.NeedsHash || r.latest(t, in.ID).State != permission.Approved {
				t.Errorf("paused %q %q, approved %q, record %s", got.Paused, got.PauseReason, got.ApprovedHash, r.latest(t, in.ID).State)
			}
		})
	}
}

// The list of names is what an audit row or a pause leaves out, never how many
// there are or which record it was.
func TestManyRepositoriesAdded(t *testing.T) {
	r := githubRig(t, githubCatalog(t, nil), "shop-web")
	in, _ := r.into(t, permission.Approved)
	repos := []string{"shop-web"}
	for i := range 20 {
		repos = append(repos, fmt.Sprintf("%02d-%s", i, strings.Repeat("long-", 15)))
	}
	r.setOwners(ghOwner("acme", repos...))
	r.tick(t)
	why := r.get(t, in.ID).PauseReason
	if !strings.HasPrefix(why, ReasonReposAdded+" (20 repositories, such as acme/00-") || strings.Count(why, "acme/") != 3 {
		t.Errorf("paused: %q", why)
	}
	paused := r.rowsOf(ActionPaused)
	if len(paused) != 1 || !strings.HasPrefix(paused[0], ReasonReposAdded+" (20 repositories, such as acme/00-") || len(paused[0]) > maxAuditDetail || len(why) <= maxAuditDetail {
		t.Errorf("audit %q; want the count of a list that is cut", paused)
	}
	r.confirm(t)
	rows := r.rowsOf(ActionPermissionRenewed)
	last := rows[len(rows)-1]
	if !strings.HasPrefix(last, "request "+r.latest(t, in.ID).ID) || !strings.Contains(last, "20 more repositories: acme/00-") || len(last) > maxAuditDetail {
		t.Errorf("audit (%d bytes) %q", len(last), last)
	}
	if got := len(reposOf(t, r.latest(t, in.ID).Power, "acme")); got != 21 {
		t.Errorf("%d repositories are approved", got)
	}
}

func TestReposAddedWords(t *testing.T) {
	for want, added := range map[string][]string{
		" (acme/a)":                                         {"acme/a"},
		" (2 repositories: acme/a, acme/b)":                 {"acme/a", "acme/b"},
		" (3 repositories: acme/a, acme/b, acme/c)":         {"acme/a", "acme/b", "acme/c"},
		" (4 repositories, such as acme/a, acme/b, acme/c)": {"acme/a", "acme/b", "acme/c", "acme/d"},
	} {
		if got := reposAddedWords(added); got != ReasonReposAdded+want {
			t.Errorf("%v: %q", added, got)
		}
	}
}

// One confirm is enough only for an approval in force, and only for more
// repositories.
func TestRepositoryAddedNeedsATrial(t *testing.T) {
	more := func(r *rig) { r.setOwners(ghOwner("acme", "shop-web", "shop-api")) }
	for name, tc := range map[string]struct {
		from   permission.State
		change func(t *testing.T, r *rig, in store.Instance)
		reason string // of the pause; "": not looked at
		waits  bool   // the instance still holds its approval when the confirm comes
	}{
		"the trial is not approved": {permission.Trial, func(t *testing.T, r *rig, in store.Instance) { more(r); r.tick(t) }, ReasonReposAdded + " (acme/shop-api)", false},
		"a trial ran and is not approved": {permission.Trial, func(t *testing.T, r *rig, in store.Instance) {
			run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
			more(r)
			if err := r.svc.ApproveShown("proj", "fixture", run.ID, r.card(t, in.ID), "web"); !errors.Is(err, ErrTrialOutdated) {
				t.Fatalf("approve after a repository was added: %v", err)
			}
			r.tick(t)
		}, ReasonReposAdded + " (acme/shop-api)", false},
		"the approval ended": {permission.Ended, func(t *testing.T, r *rig, in store.Instance) { more(r); r.tick(t) }, "", false},
		"it ends while it waits": {permission.Approved, func(t *testing.T, r *rig, in store.Instance) {
			more(r)
			r.tick(t)
			r.at(ninety(r.clock()))
			r.tick(t)
		}, "", false},
		"it ended, and no tick saw it": {permission.Approved, func(t *testing.T, r *rig, in store.Instance) { more(r); r.tick(t); r.at(ninety(r.clock())) }, "", true},
		"the approval was stopped":     {permission.Stopped, func(t *testing.T, r *rig, in store.Instance) { more(r); r.tick(t) }, "", false},
		"the trial is not approved, and an update": {permission.Trial, func(t *testing.T, r *rig, in store.Instance) {
			more(r)
			r.load(t, githubCatalog(t, func(y string) string { return replaceOnce(t, y, "version: 1.0.0", "version: 1.0.1") }))
		}, ReasonReposAdded + " (acme/shop-api)", false},
		"another App too": {permission.Approved, func(t *testing.T, r *rig, in store.Instance) {
			r.setOwners(needs.GitHubOwner{Owner: "acme", App: "main", ClientID: "Iv1.def", Repos: []string{"shop-web", "shop-api"}})
			r.tick(t)
		}, ReasonProjectChanged, false},
		"another App, once it waits": {permission.Approved, func(t *testing.T, r *rig, in store.Instance) {
			more(r)
			r.tick(t)
			r.setOwners(needs.GitHubOwner{Owner: "acme", App: "labs", ClientID: "Iv1.abc", Repos: []string{"shop-web", "shop-api"}})
			r.tick(t)
		}, "", false},
		"a new owner": {permission.Approved, func(t *testing.T, r *rig, in store.Instance) {
			r.setOwners(ghOwner("acme", "shop-web"), ghOwner("acme-labs", "old-tool"))
			r.tick(t)
		}, ReasonProjectChanged, false},
		"another agent account too": {permission.Approved, func(t *testing.T, r *rig, in store.Instance) {
			more(r)
			r.setAccount("personal")
			r.tick(t)
		}, ReasonProjectChanged, false},
		"none of the approved ones is left": {permission.Approved, func(t *testing.T, r *rig, in store.Instance) {
			r.setOwners(ghOwner("acme", "shop-api"))
			r.tick(t)
		}, ReasonReposAdded + " (acme/shop-api)", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := githubRig(t, githubCatalog(t, nil), "shop-web")
			in, _ := r.into(t, tc.from)
			tc.change(t, r, in)
			got := r.get(t, in.ID)
			if got.Paused != PausedNeedReconfirm || tc.reason != "" && got.PauseReason != tc.reason {
				t.Fatalf("paused %q %q; want %q", got.Paused, got.PauseReason, tc.reason)
			}
			if tc.waits != (got.ApprovedHash != "") || !tc.waits && isLive(ptr(r.latest(t, in.ID))) {
				t.Errorf("approved %q, record %s; want it there %v", got.ApprovedHash, r.latest(t, in.ID).State, tc.waits)
			}
			if keeps, err := r.svc.KeepsApproval("proj", "fixture", nil, nil); err != nil || keeps {
				t.Errorf("KeepsApproval = %v, %v", keeps, err)
			}
			r.confirm(t)
			q := r.want(t, in.ID, is{state: permission.Trial})
			if err := r.claim(t, in.ID, "schedule"); err == nil {
				t.Error("it runs without a trial")
			}
			// The way on: a trial, and its approval.
			if got := r.get(t, in.ID); got.Paused != "" {
				t.Fatalf("paused %q", got.Paused)
			}
			r.approve(t, r.get(t, in.ID))
			if ok, why := r.gate()(r.get(t, in.ID)); !ok {
				t.Errorf("after a new trial: %s (record %s)", why, q.ID)
			}
		})
	}
	// Off in between: turning on again shows the longer list and starts a trial.
	r := githubRig(t, githubCatalog(t, nil), "shop-web")
	in, _ := r.into(t, permission.Approved)
	more(r)
	r.tick(t)
	r.stop(t)
	r.turnOn(t, permission.Term90Days)
	r.want(t, in.ID, is{state: permission.Trial})
}

// A pause for something else stays one: what it was for is still asked.
func TestRepositoryAddedWhileItWaits(t *testing.T) {
	r := githubRig(t, githubCatalog(t, nil), "shop-web")
	in, run := r.into(t, permission.Approved)
	was := r.latest(t, in.ID)
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidCapsUnreadable); err != nil {
		t.Fatal(err)
	}
	r.setOwners(ghOwner("acme", "shop-web", "shop-api"))
	r.tick(t)
	if got := r.get(t, in.ID); got.PauseReason != store.ReasonPaidCapsUnreadable || r.latest(t, in.ID).State != permission.Approved {
		t.Fatalf("paused %q", got.PauseReason)
	}
	var ref *Refusal
	if err := r.nextStep(t, in.ID); !errors.As(err, &ref) || ref.Words != ReasonReposAdded+" (acme/shop-api)" {
		t.Errorf("next step = %v", err)
	}
	r.confirm(t)
	r.want(t, in.ID, is{state: permission.Approved, start: was.StartsAt, end: was.EndsAt, trialRun: run, approved: true, open: true})
}

func TestRepositoryRemoved(t *testing.T) {
	r := githubRig(t, githubCatalog(t, nil), "shop-web", "shop-api")
	in, run := r.into(t, permission.Approved)
	was, rows := r.latest(t, in.ID), r.grantCount()
	r.setOwners(ghOwner("acme", "shop-web"))
	if err := r.nextStep(t, in.ID); err != nil {
		t.Errorf("next step = %v", err)
	}
	r.tick(t)
	if err := errors.Join(r.svc.Reconcile(), r.svc.OnCatalogLoad(), r.svc.BeforeTrial(in)); err != nil {
		t.Fatal(err)
	}
	q := r.want(t, in.ID, is{state: permission.Approved, start: was.StartsAt, end: was.EndsAt, trialRun: run, approved: true, open: true})
	if q.ID != was.ID || r.get(t, in.ID).Paused != "" || r.grantCount() != rows {
		t.Errorf("record %s, was %s; paused %q; %d new rows", q.ID, was.ID, r.get(t, in.ID).Paused, r.grantCount()-rows)
	}
	if err := errors.Join(r.mayRead(t, in.ID, "shop-web"), r.claim(t, in.ID, "schedule")); err != nil {
		t.Error(err)
	}
}

// The next approval, by a renewal or by turning on again, is for what is left.
func TestRepositoryRemovedAndTheNextApproval(t *testing.T) {
	for name, next := range map[string]func(t *testing.T, r *rig, in store.Instance){
		"renewed": func(t *testing.T, r *rig, in store.Instance) {
			r.at(ninety(testNow))
			r.tick(t)
			if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); err != nil {
				t.Fatal(err)
			}
		},
		"turned on again": func(t *testing.T, r *rig, _ store.Instance) { r.stop(t); r.turnOn(t, permission.Term90Days) },
	} {
		t.Run(name, func(t *testing.T) {
			r := githubRig(t, githubCatalog(t, nil), "shop-web", "shop-api")
			in, run := r.into(t, permission.Approved)
			r.setOwners(ghOwner("acme", "shop-web"))
			next(t, r, in)
			q := r.want(t, in.ID, is{state: permission.Approved, start: r.clock(), end: ninety(r.clock()), trialRun: run, approved: true, open: true})
			if !slices.Equal(reposOf(t, q.Power, "acme"), []string{"shop-web"}) {
				t.Errorf("approved: %v", reposOf(t, q.Power, "acme"))
			}
		})
	}
}

// One taken out before the trial is approved: the trial counts, and what is
// approved is the list on screen, not the longer one the trial had.
func TestRepositoryRemovedBeforeTheApproval(t *testing.T) {
	r := githubRig(t, githubCatalog(t, nil), "shop-web", "shop-api")
	in, _ := r.into(t, permission.Trial)
	long := r.card(t, in.ID)
	run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	r.setOwners(ghOwner("acme", "shop-web"))
	r.tick(t)
	if hash, err := r.svc.Approvable("proj", "fixture", run.ID); err != nil || hash != in.NeedsHash {
		t.Fatalf("Approvable = %q, %v", hash, err)
	}
	if err := r.svc.ApproveShown("proj", "fixture", run.ID, long, "web"); !errors.Is(err, ErrNeedsChanged) {
		t.Fatalf("the longer list: %v", err)
	}
	// Nothing is approved without its row, and the record changes only after its
	// own: with that one written it is still in trial, for the list on screen.
	was := r.latest(t, in.ID)
	for _, down := range []string{ActionPermissionAsked, ActionApproved} {
		r.au.failOn = down
		if err := r.svc.ApproveShown("proj", "fixture", run.ID, r.card(t, in.ID), "web"); err == nil {
			t.Fatalf("%s: approved with the audit down", down)
		}
		q := r.want(t, in.ID, is{state: permission.Trial})
		if replaced := q.ID != was.ID; replaced != (down == ActionApproved) || replaced && !slices.Equal(reposOf(t, q.Power, "acme"), []string{"shop-web"}) {
			t.Fatalf("%s: record %s for %v, was %s", down, q.ID, reposOf(t, q.Power, "acme"), was.ID)
		}
	}
	r.au.failOn = ""
	if err := r.svc.ApproveShown("proj", "fixture", run.ID, r.card(t, in.ID), "web"); err != nil {
		t.Fatal(err)
	}
	q := r.want(t, in.ID, is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: run.ID, approved: true, open: true})
	if !slices.Equal(reposOf(t, q.Power, "acme"), []string{"shop-web"}) {
		t.Errorf("approved: %v", reposOf(t, q.Power, "acme"))
	}
	if rows := r.rowsOf(ActionApproved); !strings.HasPrefix(rows[len(rows)-1], "request "+q.ID) {
		t.Errorf("audit %q does not name the record %s", rows, q.ID)
	}
	// It was not on screen, so it is asked for when it comes back.
	r.setOwners(ghOwner("acme", "shop-web", "shop-api"))
	r.tick(t)
	if got := r.get(t, in.ID); got.PauseReason != ReasonReposAdded+" (acme/shop-api)" {
		t.Errorf("paused %q", got.PauseReason)
	}
}

// A run that starts while the approval is looked at: it is refused, and no row says
// that something was approved.
func TestRepositoryRemovedAndARunStarts(t *testing.T) {
	r := githubRig(t, githubCatalog(t, nil), "shop-web", "shop-api")
	in, _ := r.into(t, permission.Trial)
	run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	r.setOwners(ghOwner("acme", "shop-web"))
	sh, was := r.card(t, in.ID), r.latest(t, in.ID)
	project, started := r.svc.cfg.Project, false
	r.svc.cfg.Project = func(name string) (needs.Project, error) { // read after the newest trial
		if !started {
			started = true
			r.startRun(t, in)
		}
		return project(name)
	}
	if err := r.svc.ApproveShown("proj", "fixture", run.ID, sh, "web"); !errors.Is(err, ErrRunning) || !started {
		t.Fatalf("ApproveShown = %v; want ErrRunning", err)
	}
	if q := r.want(t, in.ID, is{state: permission.Trial}); q.ID != was.ID {
		t.Errorf("record %s, was %s", q.ID, was.ID)
	}
	if rows := r.rowsOf(ActionApproved); len(rows) != 0 {
		t.Errorf("the log says approved: %q", rows)
	}
}

// Added and taken out again before the confirm: the app waits on, as after every
// change that is gone again, and one confirm of the list as it was lets it go on
// with the approval it had. A new start of CuliBox does the same by itself.
func TestRepositoryAddedAndTakenOut(t *testing.T) {
	setup := func(t *testing.T) (*rig, store.Instance, is, string) {
		r := githubRig(t, githubCatalog(t, nil), "shop-web")
		in, run := r.into(t, permission.Approved)
		q := r.latest(t, in.ID)
		r.at(testNow.AddDate(0, 0, 3))
		r.setOwners(ghOwner("acme", "shop-web", "shop-api"))
		r.tick(t)
		r.setOwners(ghOwner("acme", "shop-web"))
		r.tick(t)
		if got := r.get(t, in.ID); got.Paused != PausedNeedReconfirm || r.latest(t, in.ID).State != permission.Approved {
			t.Fatalf("paused %q, record %s", got.Paused, r.latest(t, in.ID).State)
		}
		return r, in, is{state: permission.Approved, start: q.StartsAt, end: q.EndsAt, trialRun: run, approved: true, open: true}, q.ID
	}
	r, in, kept, _ := setup(t)
	if keeps, err := r.svc.KeepsApproval("proj", "fixture", nil, nil); err != nil || !keeps {
		t.Errorf("KeepsApproval = %v, %v", keeps, err)
	}
	r.confirm(t)
	q := r.want(t, in.ID, kept)
	if got := r.get(t, in.ID); got.Paused != "" || !slices.Equal(reposOf(t, q.Power, "acme"), []string{"shop-web"}) {
		t.Errorf("paused %q, approved %v", got.Paused, reposOf(t, q.Power, "acme"))
	}
	if err := r.claim(t, in.ID, "schedule"); err != nil {
		t.Error(err)
	}

	r, in, kept, id := setup(t)
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if q := r.want(t, in.ID, kept); q.ID != id || r.get(t, in.ID).Paused != "" {
		t.Errorf("after a new start: record %s, paused %q", q.ID, r.get(t, in.ID).Paused)
	}

	// The same start with the repository still there asks on.
	r, in, _, id = setup(t)
	r.setOwners(ghOwner("acme", "shop-web", "shop-api"))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got := r.get(t, in.ID); got.Paused != PausedNeedReconfirm || got.ApprovedHash == "" || r.latest(t, in.ID).ID != id || r.latest(t, in.ID).State != permission.Approved {
		t.Errorf("paused %q, approved %q, record %s", got.Paused, got.ApprovedHash, r.latest(t, in.ID).State)
	}
}

// An approval taken over from an older CuliBox is known by the needs hash, which
// has no repositories in it: nobody can say which ones were approved.
func TestNoAdoptionWithGitHub(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(t *testing.T, r *rig, id string)
		runs    bool // the trial from before belongs to no record
	}{
		"another trial run": {func(t *testing.T, r *rig, id string) { r.approvedElsewhere(t, id) }, false},
		"no record at all": {func(t *testing.T, r *rig, id string) {
			r.exec(t, `DELETE FROM permission_requests`)
			r.exec(t, `UPDATE runs SET request_id = ''`)
			r.approvedElsewhere(t, id)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := githubRig(t, githubCatalog(t, nil), "shop-web")
			in, _ := r.into(t, permission.Trial)
			run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
			tc.prepare(t, r, in.ID)
			for range 2 {
				if err := r.svc.Reconcile(); err != nil {
					t.Fatal(err)
				}
			}
			r.want(t, in.ID, is{state: permission.Trial})
			if rows := r.rowsOf(ActionPermissionRenewed); len(rows) != 0 {
				t.Errorf("an approval was given: %q", rows)
			}
			if tc.runs {
				if _, err := r.svc.Approvable("proj", "fixture", run.ID); !errors.Is(err, ErrTrialOutdated) {
					t.Errorf("a trial that names no repositories can be approved: %v", err)
				}
			}
			r.approve(t, r.get(t, in.ID))
			if ok, why := r.gate()(r.get(t, in.ID)); !ok {
				t.Errorf("after a new trial: %s", why)
			}
		})
	}
}

// A permission or a website the project took back changes neither the hash nor the
// power, so the gate stays open and the run fails: only Unmet tells.
func TestLiveSaysThatANeedIsUnmet(t *testing.T) {
	r := githubRig(t, githubCatalog(t, nil), "shop-web")
	in, _ := r.into(t, permission.Approved)
	was, met := r.svc.Live(in), r.proj
	if was.Unmet {
		t.Fatal("a need is unmet from the start")
	}
	for name, take := range map[string]func(p *needs.Project){
		"a permission": func(p *needs.Project) { p.GitHub.Ceiling = map[string]string{"contents": "read"} },
		"a website":    func(p *needs.Project) { p.EffectiveEgress = needs.Egress{Allow: []string{"other.example"}} },
	} {
		p := met
		take(&p)
		r.pmu.Lock()
		r.proj = p
		r.pmu.Unlock()
		lv := r.svc.Live(in)
		if !lv.Unmet {
			t.Errorf("%s was taken back: not unmet", name)
		}
		if ok, why := ApprovalDecision(in, lv); !ok || lv.Hash != was.Hash || lv.Power.Digest() != was.Power.Digest() {
			t.Errorf("%s was taken back: open %v (%s), hash and power the same %v %v; want what was approved to be the same",
				name, ok, why, lv.Hash == was.Hash, lv.Power.Digest() == was.Power.Digest())
		}
	}
}

func TestGitHubWords(t *testing.T) {
	noAWS := func(t *testing.T, where, words string) {
		t.Helper()
		if words == "" || strings.Contains(words, "AWS") || strings.Contains(words, "signs in") {
			t.Errorf("%s: %q", where, words)
		}
	}
	// The record names another App than the project has under the same needs hash:
	// the hash holds the App, so only a record that was changed gets here.
	other := func(r *rig, id string) {
		r.exec(t, `UPDATE permission_requests SET power = replace(power, 'github-app:main:', 'github-app:labs:') WHERE instance_id = ?`, id)
	}
	r := githubRig(t, githubCatalog(t, nil), "shop-web")
	in, _ := r.into(t, permission.Approved)
	other(r, in.ID)
	lv := r.svc.Live(r.get(t, in.ID))
	if ok, why := ApprovalDecision(r.get(t, in.ID), lv); ok || why != ReasonGitHubAppChanged {
		t.Errorf("gate %v %q", ok, why)
	}
	if got := SigningChanges(lv.Request, lv.Power); len(got) != 0 {
		t.Errorf("SigningChanges %+v", got)
	}
	r.tick(t)
	if got := r.get(t, in.ID); got.PauseReason != ReasonGitHubAppChanged || r.latest(t, in.ID).State != permission.Void {
		t.Errorf("paused %q, record %s", got.PauseReason, r.latest(t, in.ID).State)
	}
	noAWS(t, "another App", ReasonGitHubAppChanged)

	// The same found by an update of the app.
	r = githubRig(t, githubCatalog(t, nil), "shop-web")
	in, _ = r.into(t, permission.Approved)
	other(r, in.ID)
	next := githubCatalog(t, func(y string) string { return replaceOnce(t, y, "version: 1.0.0", "version: 1.0.1") })
	r.load(t, next)
	if got := r.get(t, in.ID); got.PauseReason != ReasonGitHubAppChanged || got.ApprovedHash != "" {
		t.Errorf("update: paused %q, approved %q", got.PauseReason, got.ApprovedHash)
	}

	// What cannot be read, seen by the gate, by a step and by an update.
	r = githubRig(t, githubCatalog(t, nil), "shop-web")
	in, _ = r.into(t, permission.Approved)
	lv = r.svc.Live(in)
	r.setOwners(ghOwner("acme"))
	_, why := ApprovalDecision(in, r.svc.Live(in))
	noAWS(t, "gate", why)
	lv.PowerKnown = false
	_, why = ApprovalDecision(in, lv)
	noAWS(t, "gate, with no reason known", why)
	var ref *Refusal
	if err := r.nextStep(t, in.ID); !errors.As(err, &ref) {
		t.Fatalf("next step = %v", err)
	}
	noAWS(t, "next step", ref.Words)
	r.load(t, next)
	noAWS(t, "update", r.get(t, in.ID).PauseReason)
	noAWS(t, "repositories", ReasonReposAdded)

	// Beside an AWS connection each keeps its own words.
	r = githubRig(t, bothCatalog(t), "shop-web")
	in, _ = r.into(t, permission.Approved)
	lv = r.svc.Live(in)
	lv.PowerKnown = false
	if _, why := ApprovalDecision(in, lv); why != ReasonSigningUnknown {
		t.Errorf("both, not known: %q", why)
	}
	r.signsAs(otherRole)
	r.setOwners(ghOwner("acme", "shop-web", "shop-api"))
	if _, why := r.gate()(in); why != ReasonSigningChanged {
		t.Errorf("both changed: %q", why)
	}
	if lv := r.svc.Live(in); len(SigningChanges(lv.Request, lv.Power)) != 1 {
		t.Errorf("SigningChanges %+v", SigningChanges(lv.Request, lv.Power))
	}
	r.tick(t)
	if q := r.latest(t, in.ID); q.State != permission.Void {
		t.Errorf("another role and a repository: record %s", q.State)
	}
}

func TestUpgradeAndRepository(t *testing.T) {
	version := func(edit func(string) string) *catalog.Catalog {
		return githubCatalog(t, func(y string) string { return edit(replaceOnce(t, y, "version: 1.0.0", "version: 1.1.0")) })
	}
	asksMore := version(func(y string) string {
		return replaceOnce(t, y, "{contents: read, vulnerability_alerts: read}", "{contents: read, metadata: read, vulnerability_alerts: read}")
	})
	same := version(func(y string) string { return replaceOnce(t, y, `default: "0 7 * * 1"`, `default: "0 8 * * 1"`) })
	less := version(func(y string) string {
		return replaceOnce(t, y, "{contents: read, vulnerability_alerts: read}", "{contents: read}")
	})
	add := func(t *testing.T, r *rig, _ *catalog.Catalog) {
		r.setOwners(ghOwner("acme", "shop-web", "shop-api"))
	}
	tick := func(t *testing.T, r *rig, _ *catalog.Catalog) { r.tick(t) }
	load := func(t *testing.T, r *rig, c *catalog.Catalog) { r.load(t, c) }
	for name, tc := range map[string]struct {
		next  *catalog.Catalog
		steps []func(*testing.T, *rig, *catalog.Catalog)
		keeps bool
	}{
		"more and a repository":           {asksMore, []func(*testing.T, *rig, *catalog.Catalog){add, load}, false},
		"a repository, then more":         {asksMore, []func(*testing.T, *rig, *catalog.Catalog){add, tick, load}, false},
		"more, then a repository":         {asksMore, []func(*testing.T, *rig, *catalog.Catalog){load, add, tick}, false},
		"the same and a repository":       {same, []func(*testing.T, *rig, *catalog.Catalog){add, load}, true},
		"a repository, then the same":     {same, []func(*testing.T, *rig, *catalog.Catalog){add, tick, load, tick}, true},
		"less and a repository":           {less, []func(*testing.T, *rig, *catalog.Catalog){add, load}, true},
		"less, then a repository, a tick": {less, []func(*testing.T, *rig, *catalog.Catalog){load, add, tick}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := githubRig(t, githubCatalog(t, nil), "shop-web")
			in, run := r.into(t, permission.Approved)
			was := r.latest(t, in.ID)
			r.at(testNow.Add(48 * time.Hour))
			for _, step := range tc.steps {
				step(t, r, tc.next)
			}
			got := r.get(t, in.ID)
			if got.Paused != PausedNeedReconfirm {
				t.Fatalf("paused %q (%s)", got.Paused, got.PauseReason)
			}
			if approved := got.ApprovedHash != "" && r.latest(t, in.ID).State == permission.Approved; approved != tc.keeps {
				t.Errorf("approval kept %v, want %v", approved, tc.keeps)
			}
			if err := r.claim(t, in.ID, "schedule"); !errors.Is(err, store.ErrNotRunnable) {
				t.Errorf("claim = %v", err)
			}
			r.confirm(t)
			if got := r.get(t, in.ID); got.Version != "1.1.0" || got.Paused != "" {
				t.Errorf("version %s, paused %q", got.Version, got.Paused)
			}
			if tc.keeps {
				r.want(t, in.ID, is{state: permission.Approved, start: was.StartsAt, end: was.EndsAt, trialRun: run, approved: true, open: true})
			} else {
				r.want(t, in.ID, is{state: permission.Trial})
			}
		})
	}
	// No repository added: the update asks nobody.
	r := githubRig(t, githubCatalog(t, nil), "shop-web", "shop-api")
	in, run := r.into(t, permission.Approved)
	r.setOwners(ghOwner("acme", "shop-web"))
	r.load(t, same)
	q := r.want(t, in.ID, is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: run, approved: true, open: true})
	if got := r.get(t, in.ID); got.Version != "1.1.0" || got.Paused != "" || !slices.Equal(reposOf(t, q.Power, "acme"), []string{"shop-web"}) {
		t.Errorf("version %s, paused %q, approved %v", got.Version, got.Paused, reposOf(t, q.Power, "acme"))
	}
}

func TestFitsGitHub(t *testing.T) {
	manifest := func(c *catalog.Catalog) *catalog.App {
		a, ok := c.Get("fixture")
		if !ok {
			t.Fatal("no app")
		}
		return a
	}
	only, both := manifest(githubCatalog(t, nil)).Manifest, manifest(bothCatalog(t)).Manifest
	base := needs.Project{Account: "work", AccountHasToken: true, EffectiveEgress: needs.Egress{Open: true}}
	with := func(owners []needs.GitHubOwner, ceiling map[string]string, conns ...needs.AWSConn) needs.Project {
		p := base
		p.GitHub, p.AWSConnections = needs.GitHubAccess{Owners: owners, Ceiling: ceiling}, conns
		return p
	}
	all, some := map[string]string{"contents": "read", "vulnerability_alerts": "read"}, map[string]string{"contents": "read"}
	acme := []needs.GitHubOwner{ghOwner("acme", "shop-web")}
	prod := needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1"}
	for name, tc := range map[string]struct {
		p          needs.Project
		only, both bool
	}{
		"no GitHub":              {base, false, false},
		"an App owner":           {with(acme, all), true, true}, // its AWS source is optional
		"a missing permission":   {with(acme, some), false, false},
		"a personal token":       {with([]needs.GitHubOwner{{Owner: "acme", Token: true, Repos: []string{"shop-web"}}}, all), false, false},
		"an App that is gone":    {with([]needs.GitHubOwner{{Owner: "acme", App: "main", Repos: []string{"shop-web"}}}, all), false, false},
		"AWS and no GitHub":      {with(nil, nil, prod), false, false},
		"AWS and a GitHub owner": {with(acme, all, prod), true, true},
	} {
		if got := Fits(only, tc.p); got != tc.only {
			t.Errorf("%s: Fits = %v", name, got)
		}
		if got := Fits(both, tc.p); got != tc.both {
			t.Errorf("%s: Fits of the app with AWS too = %v", name, got)
		}
	}
}

// GitHub gave the app no token: the words name the owner and what helps, and no
// page or answer of GitHub.
func TestRefusedByGitHub(t *testing.T) {
	for kind, want := range map[string]string{
		broker.GitHubNotGranted: "GitHub did not give this app the access it needs to acme: allow it on the GitHub App and accept it for acme, " +
			"or take a repository the App is not installed on out of this project",
		broker.GitHubNotInstalled: "The GitHub App of this project is not installed on acme, so this app got no access to it: install it there, then run the app again",
	} {
		err := &broker.GitHubGrantError{Owner: "acme", Kind: kind, InstallURL: "https://github.com/apps/acme-app/installations/new", Err: errors.New("GitHub's words")}
		var ref *Refusal
		if got := Refused(err, time.Time{}); !errors.As(got, &ref) || ref.Words != want || !errors.Is(got, err) {
			t.Errorf("%s: %v", kind, got)
		}
	}
}

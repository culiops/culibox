package needs

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/config"
)

const fixturePath = "../catalog/testdata/fixture/app.yaml"

func fixture(t *testing.T) *manifest.Manifest {
	t.Helper()
	data, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

var (
	connA = AWSConn{Name: "main-read", Kind: KindAssumeRole, AccountID: "123456789012", Region: "us-east-1"}
	connB = AWSConn{Name: "side-read", Kind: KindAssumeRole, AccountID: "210987654321", Region: "eu-west-1"}
	connS = AWSConn{Name: "sso-all", Kind: KindSSODirect, AccountID: "123456789012", Region: "us-east-1"}
)

// okProject is a project that serves the whole fixture.
func okProject(conns ...AWSConn) Project {
	return Project{
		AWSConnections:  conns,
		Account:         "box-main",
		AccountHasToken: true,
		EffectiveEgress: Egress{Allow: []string{
			"api.anthropic.com", "*.amazonaws.com", "github.com",
		}},
	}
}

func mustResolve(t *testing.T, m *manifest.Manifest, p Project, choices map[string]string) *Resolution {
	t.Helper()
	r, err := Resolve(m, p, choices)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestResolveNilManifestIsAnError(t *testing.T) {
	r, err := Resolve(nil, okProject(connA), nil)
	if err == nil || r != nil {
		t.Fatalf("got %v, %v", r, err)
	}
}

func source(t *testing.T, r *Resolution, name string) SourceState {
	t.Helper()
	for _, s := range r.Sources {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no source %q in %+v", name, r.Sources)
	return SourceState{}
}

func TestKindsMatchConfig(t *testing.T) {
	if KindSSODirect != config.AWSModeSSODirect {
		t.Fatalf("KindSSODirect %q is not config's %q", KindSSODirect, config.AWSModeSSODirect)
	}
}

func TestResolveOneConnectionFills(t *testing.T) {
	r := mustResolve(t, fixture(t), okProject(connA), nil)
	s := source(t, r, "demo")
	if !s.On || s.Connection != "main-read" || s.AccountID != "123456789012" {
		t.Fatalf("source = %+v", s)
	}
	if !s.AWS || !s.Narrowed {
		t.Fatalf("an assume_role source is narrowed: %+v", s)
	}
	if len(r.Picks) != 0 || len(r.Unmet) != 0 {
		t.Fatalf("picks %v unmet %v", r.Picks, r.Unmet)
	}
}

func TestResolveTwoConnectionsAsksOnePick(t *testing.T) {
	// Options come back sorted, whatever order the project lists them in.
	r := mustResolve(t, fixture(t), okProject(connB, connA), nil)
	if len(r.Picks) != 1 {
		t.Fatalf("picks = %+v", r.Picks)
	}
	p := r.Picks[0]
	if p.Source != "demo" || !slices.Equal(p.Options, []string{"main-read", "side-read"}) {
		t.Fatalf("pick = %+v", p)
	}
	s := source(t, r, "demo")
	if !s.On || s.Connection != "" {
		t.Fatalf("source waits for the pick: %+v", s)
	}
	pending := r.NeedsHash

	// A valid choice fills it and changes what was shown.
	r2 := mustResolve(t, fixture(t), okProject(connB, connA), map[string]string{"demo": "side-read"})
	if len(r2.Picks) != 0 {
		t.Fatalf("picks after a choice = %+v", r2.Picks)
	}
	s = source(t, r2, "demo")
	if s.Connection != "side-read" || s.AccountID != "210987654321" {
		t.Fatalf("source = %+v", s)
	}
	if r2.NeedsHash == pending {
		t.Fatal("a pick must change the needs hash")
	}
	r3 := mustResolve(t, fixture(t), okProject(connB, connA), map[string]string{"demo": "main-read"})
	if r3.NeedsHash == r2.NeedsHash {
		t.Fatal("a different connection must give a different hash")
	}
}

func TestResolveChoiceOfMissingConnection(t *testing.T) {
	// A connection confirmed earlier and since removed: unmet, and the other
	// connection is offered again.
	r := mustResolve(t, fixture(t), okProject(connA, connB), map[string]string{"demo": "gone"})
	if len(r.Unmet) != 1 || r.Unmet[0].Kind != UnmetConnection || r.Unmet[0].Connection != "gone" || r.Unmet[0].Source != "demo" {
		t.Fatalf("unmet = %+v", r.Unmet)
	}
	if r.Unmet[0].Fix != FixChooseConnection {
		t.Fatalf("fix = %q", r.Unmet[0].Fix)
	}
	if len(r.Picks) != 1 {
		t.Fatalf("picks = %+v", r.Picks)
	}
	// No connection left at all: add one.
	r = mustResolve(t, fixture(t), okProject(), map[string]string{"demo": "gone"})
	if len(r.Unmet) != 1 || r.Unmet[0].Fix != FixAddConnection {
		t.Fatalf("unmet = %+v", r.Unmet)
	}
}

func TestResolveNoConnectionSourceOff(t *testing.T) {
	r := mustResolve(t, fixture(t), okProject(), nil)
	s := source(t, r, "demo")
	if s.On || s.Connection != "" {
		t.Fatalf("source = %+v", s)
	}
	for _, u := range r.Unmet {
		if u.Kind == UnmetConnection || u.Kind == UnmetEgress {
			t.Fatalf("an optional source that is off is not an error: %+v", u)
		}
	}
	if len(r.Picks) != 0 {
		t.Fatalf("picks = %+v", r.Picks)
	}
	// An off source needs no host: the project may lack ce.us-east-1 entirely.
	p := okProject()
	p.EffectiveEgress = Egress{Allow: []string{"api.anthropic.com"}}
	if r := mustResolve(t, fixture(t), p, nil); len(r.Unmet) != 0 {
		t.Fatalf("unmet = %+v", r.Unmet)
	}
	if strings.Contains(r.Summary, "ce.us-east-1") || strings.Contains(r.Summary, "Cost Explorer") {
		t.Fatalf("an off source is not in the summary: %s", r.Summary)
	}
}

func TestResolveUnknownKindIsNotASource(t *testing.T) {
	odd := AWSConn{Name: "odd", Kind: "future_kind", AccountID: "111122223333"}
	r := mustResolve(t, fixture(t), okProject(odd), nil)
	if s := source(t, r, "demo"); s.On {
		t.Fatalf("a kind the engine does not know must not serve a source: %+v", s)
	}
}

func TestResolveSSODirectFlagsNoNarrowing(t *testing.T) {
	r := mustResolve(t, fixture(t), okProject(connS), nil)
	s := source(t, r, "demo")
	if !s.On || s.Connection != "sso-all" || !s.AWS || s.Narrowed {
		t.Fatalf("source = %+v", s)
	}
	if !strings.Contains(r.Summary, "this connection cannot be limited to these actions") {
		t.Fatalf("summary lacks the known limit: %s", r.Summary)
	}
	ok := mustResolve(t, fixture(t), okProject(connA), nil)
	if strings.Contains(ok.Summary, "cannot be limited") {
		t.Fatalf("assume_role can be limited: %s", ok.Summary)
	}
	if ok.NeedsHash == r.NeedsHash {
		t.Fatal("the connection kind is shown, so it must be in the hash")
	}
}

func TestResolveHostNotAllowed(t *testing.T) {
	p := okProject(connA)
	p.EffectiveEgress = Egress{Allow: []string{"api.anthropic.com", "ce.us-east-1.amazonaws.com"}}
	r := mustResolve(t, fixture(t), p, nil)
	if len(r.Unmet) != 1 {
		t.Fatalf("unmet = %+v", r.Unmet)
	}
	u := r.Unmet[0]
	if u.Kind != UnmetEgress || u.Host != "sts.us-east-1.amazonaws.com" || u.Fix != FixAddHost || u.Source != "demo" {
		t.Fatalf("unmet = %+v", u)
	}
	if u.Text == "" || strings.Contains(strings.ToLower(u.Text), "profile") {
		t.Fatalf("text = %q", u.Text)
	}
}

func TestResolveAgentHostNeedsCeiling(t *testing.T) {
	p := okProject(connA)
	p.EffectiveEgress = Egress{Allow: []string{"*.amazonaws.com"}}
	r := mustResolve(t, fixture(t), p, nil)
	if len(r.Unmet) != 1 || r.Unmet[0].Host != "api.anthropic.com" || r.Unmet[0].Fix != FixAddHost || r.Unmet[0].Source != "" {
		t.Fatalf("unmet = %+v", r.Unmet)
	}
}

func TestResolveOpenEgressCoversEverything(t *testing.T) {
	p := okProject(connA)
	p.EffectiveEgress = Egress{Open: true}
	if r := mustResolve(t, fixture(t), p, nil); len(r.Unmet) != 0 {
		t.Fatalf("unmet = %+v", r.Unmet)
	}
}

func TestResolveAccountWithoutToken(t *testing.T) {
	p := okProject(connA)
	p.AccountHasToken = false
	r := mustResolve(t, fixture(t), p, nil)
	if len(r.Unmet) != 1 {
		t.Fatalf("unmet = %+v", r.Unmet)
	}
	if u := r.Unmet[0]; u.Kind != UnmetAccount || u.Fix != FixOpenAccounts || u.Text == "" {
		t.Fatalf("unmet = %+v", u)
	}
	// An app with no agent step needs no account token.
	m := fixture(t)
	m.Steps = slices.DeleteFunc(m.Steps, func(s manifest.Step) bool { return s.Kind == "agent" })
	if r := mustResolve(t, m, p, nil); len(r.Unmet) != 0 {
		t.Fatalf("code-only app: unmet = %+v", r.Unmet)
	}
}

func TestEgressCoverage(t *testing.T) {
	cases := []struct {
		allow    []string
		declared string
		want     bool
	}{
		{[]string{"a.example.com"}, "a.example.com", true},
		{[]string{"a.example.com"}, "b.example.com", false},
		{[]string{"*.example.com"}, "a.example.com", true},
		{[]string{"*.example.com"}, "a.b.example.com", true},
		{[]string{"*.example.com"}, "example.com", false},
		// A declared wildcard needs an equal or broader project pattern.
		{[]string{"*.example.com"}, "*.example.com", true},
		{[]string{"*.example.com"}, "*.a.example.com", true},
		{[]string{"a.example.com"}, "*.example.com", false},
		{[]string{"*.a.example.com"}, "*.example.com", false},
		{[]string{"a.example.com", "b.example.com"}, "*.example.com", false},
		{[]string{"example.com"}, "*.example.com", false},
		// Not a host the matcher accepts: fail closed.
		{[]string{"*.example.com"}, "127.0.0.1", false},
		{[]string{"*.example.com"}, "*.*.example.com", false},
		{[]string{"*.example.com"}, "", false},
		{nil, "a.example.com", false},
	}
	for _, c := range cases {
		if got := (Egress{Allow: c.allow}).Covers(c.declared); got != c.want {
			t.Errorf("allow %v covers %q = %v, want %v", c.allow, c.declared, got, c.want)
		}
	}
	if !(Egress{Open: true}).Covers("anything.example.com") {
		t.Error("open egress covers a host")
	}
}

func TestAgentHostsIsTheClaudeAPIOnly(t *testing.T) {
	if !slices.Equal(AgentHosts, []string{"api.anthropic.com"}) {
		t.Fatalf("AgentHosts = %v", AgentHosts)
	}
}

func TestResolveDoesNotChangeTheManifest(t *testing.T) {
	m := fixture(t)
	before := *m
	beforeHosts := slices.Clone(m.Sources["demo"].Egress)
	mustResolve(t, m, okProject(connA), nil)
	if !slices.Equal(beforeHosts, m.Sources["demo"].Egress) || before.Steps[0].ID != m.Steps[0].ID {
		t.Fatal("Resolve changed the manifest")
	}
}

func TestResolveIsDeterministic(t *testing.T) {
	a := mustResolve(t, fixture(t), okProject(connB, connA), map[string]string{"demo": "main-read"})
	for i := 0; i < 20; i++ {
		b := mustResolve(t, fixture(t), okProject(connA, connB), map[string]string{"demo": "main-read"})
		if a.NeedsHash != b.NeedsHash || a.Summary != b.Summary {
			t.Fatalf("run %d differs", i)
		}
	}
}

func TestNeedsHashBindsWhatIsShown(t *testing.T) {
	base := mustResolve(t, fixture(t), okProject(connA), nil).NeedsHash
	if len(base) != 64 {
		t.Fatalf("hash = %q", base)
	}
	change := map[string]func(m *manifest.Manifest, p *Project){
		"action": func(m *manifest.Manifest, p *Project) {
			s := m.Sources["demo"]
			s.AWS = &manifest.AWSNeed{Actions: append(slices.Clone(s.AWS.Actions), "cloudtrail:LookupEvents")}
			m.Sources["demo"] = s
		},
		"host": func(m *manifest.Manifest, p *Project) {
			s := m.Sources["demo"]
			s.Egress = append(slices.Clone(s.Egress), "ce.eu-west-1.amazonaws.com")
			m.Sources["demo"] = s
		},
		"typical": func(m *manifest.Manifest, p *Project) {
			s := m.Sources["demo"]
			pa := *s.PaidAPI
			pa.TypicalRequests = 7
			s.PaidAPI = &pa
			m.Sources["demo"] = s
		},
		"month cap": func(m *manifest.Manifest, p *Project) {
			s := m.Sources["demo"]
			pa := *s.PaidAPI
			pa.PerMonthUSD = 6
			s.PaidAPI = &pa
			m.Sources["demo"] = s
		},
		"price": func(m *manifest.Manifest, p *Project) {
			s := m.Sources["demo"]
			pa := *s.PaidAPI
			pa.USDPerRequest = 0.02
			s.PaidAPI = &pa
			m.Sources["demo"] = s
		},
		"schedule time":       func(m *manifest.Manifest, p *Project) { m.Schedule.Default = "30 8 * * 1" },
		"schedule more often": func(m *manifest.Manifest, p *Project) { m.Schedule.Default = "* * * * *" },
		"backfill": func(m *manifest.Manifest, p *Project) {
			s := m.Sources["demo"]
			pa := *s.PaidAPI
			pa.BackfillRequests = 101
			s.PaidAPI = &pa
			m.Sources["demo"] = s
		},
		"account": func(m *manifest.Manifest, p *Project) { p.Account = "other" },
		"connection": func(m *manifest.Manifest, p *Project) {
			p.AWSConnections = []AWSConn{connS}
		},
		"source off": func(m *manifest.Manifest, p *Project) { p.AWSConnections = nil },
		"no agent": func(m *manifest.Manifest, p *Project) {
			m.Steps = slices.DeleteFunc(m.Steps, func(s manifest.Step) bool { return s.Kind == "agent" })
		},
	}
	seen := map[string]string{}
	for name, f := range change {
		m := fixture(t)
		p := okProject(connA)
		f(m, &p)
		h := mustResolve(t, m, p, nil).NeedsHash
		if h == base {
			t.Errorf("%s: hash did not change", name)
		}
		if other, dup := seen[h]; dup {
			t.Errorf("%s and %s share a hash", name, other)
		}
		seen[h] = name
	}

	// Not shown, so not bound: the model,
	// the connection region, or the project's own spare hosts.
	same := map[string]func(m *manifest.Manifest, p *Project){
		"model":  func(m *manifest.Manifest, p *Project) { m.Steps[1].Model = "opus" },
		"region": func(m *manifest.Manifest, p *Project) { p.AWSConnections[0].Region = "ap-southeast-1" },
		"ceiling": func(m *manifest.Manifest, p *Project) {
			p.EffectiveEgress.Allow = append(p.EffectiveEgress.Allow, "extra.example.com")
		},
		"token": func(m *manifest.Manifest, p *Project) { p.AccountHasToken = false },
		"version": func(m *manifest.Manifest, p *Project) {
			m.Version = "1.0.1"
		},
	}
	for name, f := range same {
		m := fixture(t)
		p := okProject(connA)
		f(m, &p)
		if h := mustResolve(t, m, p, nil).NeedsHash; h != base {
			t.Errorf("%s: hash changed", name)
		}
	}
}

func TestGrowthNeedsReconfirm(t *testing.T) {
	clone := func() *manifest.Manifest { return fixture(t) }
	old := clone()
	if Grows(old, clone()) {
		t.Fatal("the same manifest does not grow")
	}
	grow := map[string]func(m *manifest.Manifest){
		"action": func(m *manifest.Manifest) {
			s := m.Sources["demo"]
			s.AWS = &manifest.AWSNeed{Actions: append(slices.Clone(s.AWS.Actions), "cloudwatch:GetMetricData")}
			m.Sources["demo"] = s
		},
		"host": func(m *manifest.Manifest) {
			s := m.Sources["demo"]
			s.Egress = append(slices.Clone(s.Egress), "monitoring.us-east-1.amazonaws.com")
			m.Sources["demo"] = s
		},
		"source": func(m *manifest.Manifest) {
			m.Sources["other"] = manifest.Source{Label: "Other", Egress: []string{"api.example.com"}}
		},
		"source with no need": func(m *manifest.Manifest) {
			m.Sources["bare"] = manifest.Source{Label: "Bare"}
		},
		"aws credential kind": func(m *manifest.Manifest) {
			m.Sources["web"] = manifest.Source{Label: "Web", Egress: []string{"api.example.com"}}
		},
		"paid api kind": func(m *manifest.Manifest) {
			s := m.Sources["web"]
			s.PaidAPI = &manifest.PaidAPI{Name: "Other API"}
			m.Sources["web"] = s
		},
	}
	// "aws credential kind" and "paid api kind" need a base source without them.
	withWeb := func() *manifest.Manifest {
		m := clone()
		m.Sources["web"] = manifest.Source{Label: "Web", Egress: []string{"api.example.com"}}
		return m
	}
	for name, f := range grow {
		switch name {
		case "aws credential kind":
			m := withWeb()
			s := m.Sources["web"]
			s.AWS = &manifest.AWSNeed{Actions: []string{"ce:GetTags"}}
			m.Sources["web"] = s
			if !Grows(withWeb(), m) {
				t.Errorf("%s: want growth", name)
			}
		case "paid api kind":
			m := withWeb()
			f(m)
			if !Grows(withWeb(), m) {
				t.Errorf("%s: want growth", name)
			}
		default:
			m := clone()
			f(m)
			if !Grows(old, m) {
				t.Errorf("%s: want growth", name)
			}
		}
	}

	// A host already covered by a wildcard the old version held is not growth.
	o := clone()
	s := o.Sources["demo"]
	s.Egress = []string{"*.us-east-1.amazonaws.com"}
	o.Sources["demo"] = s
	n := clone()
	if Grows(o, n) {
		t.Error("a host covered by an old wildcard is not growth")
	}
	if !Grows(n, o) {
		t.Error("a wildcard over exact hosts is growth")
	}

	// A first agent step adds a credential kind (the account).
	noAgent := clone()
	noAgent.Steps = slices.DeleteFunc(noAgent.Steps, func(s manifest.Step) bool { return s.Kind == "agent" })
	if !Grows(noAgent, clone()) {
		t.Error("a new agent step is growth")
	}
	if Grows(clone(), noAgent) {
		t.Error("dropping the agent step is not growth")
	}
}

func TestShrinkingAndCapsAndModelAreNotGrowth(t *testing.T) {
	old := fixture(t)

	fewer := fixture(t)
	s := fewer.Sources["demo"]
	s.AWS = &manifest.AWSNeed{Actions: []string{"ce:GetCostAndUsage"}}
	s.Egress = []string{"ce.us-east-1.amazonaws.com"}
	fewer.Sources["demo"] = s
	if Grows(old, fewer) {
		t.Error("fewer actions and hosts are not growth")
	}
	delete(fewer.Sources, "demo")
	if Grows(old, fewer) {
		t.Error("a dropped source is not growth")
	}

	caps := fixture(t)
	s = caps.Sources["demo"]
	pa := *s.PaidAPI
	pa.TypicalRequests = 20 // the expected count is shown, not a cap
	s.PaidAPI = &pa
	caps.Sources["demo"] = s
	caps.Steps[1].Model = "opus"
	caps.Schedule.Default = "30 9 * * 1"
	if Grows(old, caps) {
		t.Error("the typical count, the model and the time of day are not growth")
	}

	// Same set of actions in another order.
	re := fixture(t)
	s = re.Sources["demo"]
	s.AWS = &manifest.AWSNeed{Actions: []string{"ce:GetTags", "ce:GetCostAndUsage"}}
	re.Sources["demo"] = s
	if Grows(old, re) {
		t.Error("order is not growth")
	}
}

// Money is a need: a higher cap or limit asks the person for more than they
// confirmed. Lower or equal ones are not growth.
func TestMoneyIncreasesAreGrowth(t *testing.T) {
	paid := func(f func(pa *manifest.PaidAPI)) func(m *manifest.Manifest) {
		return func(m *manifest.Manifest) {
			s := m.Sources["demo"]
			pa := *s.PaidAPI
			f(&pa)
			s.PaidAPI = &pa
			m.Sources["demo"] = s
		}
	}
	for name, change := range map[string]func(m *manifest.Manifest){
		"per_month_usd":     paid(func(pa *manifest.PaidAPI) { pa.PerMonthUSD *= 2 }),
		"per_run_requests":  paid(func(pa *manifest.PaidAPI) { pa.PerRunRequests++ }),
		"usd_per_request":   paid(func(pa *manifest.PaidAPI) { pa.USDPerRequest += 0.01 }),
		"backfill_requests": paid(func(pa *manifest.PaidAPI) { pa.BackfillRequests++ }),
		"step usd":          func(m *manifest.Manifest) { m.Steps[1].Limits.USD += 0.5 },
		"step minutes":      func(m *manifest.Manifest) { m.Steps[0].Limits.Minutes++ },
		"a new step": func(m *manifest.Manifest) {
			m.Steps = append(m.Steps, manifest.Step{ID: "extra", Kind: "code", Limits: manifest.Limits{Minutes: 1}})
		},
	} {
		next := fixture(t)
		change(next)
		if !Grows(fixture(t), next) {
			t.Errorf("%s: a higher value is not growth", name)
		}
	}
	for name, change := range map[string]func(m *manifest.Manifest){
		"per_month_usd":     paid(func(pa *manifest.PaidAPI) { pa.PerMonthUSD /= 2 }),
		"per_run_requests":  paid(func(pa *manifest.PaidAPI) { pa.PerRunRequests-- }),
		"usd_per_request":   paid(func(pa *manifest.PaidAPI) { pa.USDPerRequest /= 2 }),
		"backfill_requests": paid(func(pa *manifest.PaidAPI) { pa.BackfillRequests-- }),
		"step usd":          func(m *manifest.Manifest) { m.Steps[1].Limits.USD -= 0.5 },
		"step minutes":      func(m *manifest.Manifest) { m.Steps[0].Limits.Minutes-- },
		"a dropped step":    func(m *manifest.Manifest) { m.Steps = m.Steps[:len(m.Steps)-1] },
	} {
		next := fixture(t)
		change(next)
		if Grows(fixture(t), next) {
			t.Errorf("%s: a lower value is growth", name)
		}
	}
}

func TestGrowsWithNoOldManifest(t *testing.T) {
	if !Grows(nil, fixture(t)) {
		t.Error("everything is new against no old version")
	}
	if Grows(fixture(t), nil) {
		t.Error("no new manifest asks for nothing")
	}
	if Grows(nil, nil) {
		t.Error("nothing against nothing")
	}
	if Grows(nil, &manifest.Manifest{App: "x"}) {
		t.Error("a manifest with no needs asks for nothing")
	}
}

func TestGrowsWhenTheScheduleFiresMoreOften(t *testing.T) {
	with := func(cron string) *manifest.Manifest {
		m := fixture(t)
		m.Schedule.Default = cron
		return m
	}
	cases := []struct {
		old, next string
		want      bool
	}{
		// A pure time-of-day change is not growth.
		{"0 7 * * 1", "30 18 * * 1", false},
		{"0 7 * * 1", "0 7 * * 1", false},
		{"5 0 * * 1", "59 23 * * 1", false},
		// Day, month or weekday fields change: growth.
		{"0 7 * * 1", "0 7 * * *", true},
		{"0 7 * * 1", "0 7 * * 1,3", true},
		{"0 7 * * 1", "0 7 * * 2", true},
		{"0 7 * * 1", "0 7 1 * 1", true},
		{"0 7 * * 1", "0 7 * 6 1", true},
		{"0 7 * * *", "0 7 * * 1", true}, // the field changed, however narrower: the ruling is by field
		// Minute or hour stop being single values.
		{"0 7 * * 1", "*/15 7 * * 1", true},
		{"0 7 * * 1", "0 * * * 1", true},
		{"0 7 * * 1", "* * * * *", true},
		{"0 7 * * 1", "0,30 7 * * 1", true},
		// Unchanged multi-value minute or hour: nothing new.
		{"*/15 7 * * 1", "*/15 7 * * 1", false},
		// Not single before, single after: less often.
		{"*/15 7 * * 1", "0 7 * * 1", false},
		// A schedule where there was none is more often than never.
		{"", "0 7 * * 1", true},
		{"0 7 * * 1", "", false},
		{"", "", false},
		// Not a 5-field cron: any change is growth.
		{"0 7 * * 1", "0 7 * *", true},
	}
	for _, c := range cases {
		if got := Grows(with(c.old), with(c.next)); got != c.want {
			t.Errorf("Grows(%q -> %q) = %v, want %v", c.old, c.next, got, c.want)
		}
	}
	// Nothing confirmed yet, and a schedule: new.
	if !Grows(nil, &manifest.Manifest{App: "x", Schedule: manifest.Schedule{Default: "0 7 * * 1"}}) {
		t.Error("a schedule against no old version is growth")
	}
}

// One-agent rule: the Claude-specific host and words live in a Claude-named
// file; the generic files name only the seam.
func TestClaudeWordsLiveInAClaudeNamedFile(t *testing.T) {
	for _, f := range []string{"needs.go", "summary.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"anthropic", "Claude"} {
			for i, line := range strings.Split(string(b), "\n") {
				if strings.Contains(line, word) && !strings.HasPrefix(strings.TrimSpace(line), "//") {
					t.Errorf("%s:%d names %s outside a comment: %s", f, i+1, word, line)
				}
			}
		}
	}
	b, err := os.ReadFile("agent_claude.go")
	if err != nil || !strings.Contains(string(b), "api.anthropic.com") || !strings.Contains(string(b), "the Claude API") {
		t.Fatalf("agent_claude.go: %v", err)
	}
}

// E5 fix round 1, Minor 1: an sso_direct connection whose account could not
// be read (the host's AWS config) is not "no account": the source that uses it
// is unmet, in words that send the person to the AWS config, so nothing waits
// on a trial or a reconfirm for it. A connection the instance does not use
// asks for nothing.
func TestResolveUnreadAccountIsUnmet(t *testing.T) {
	unread := AWSConn{Name: "sso-all", Kind: KindSSODirect, Region: "us-east-1", AccountUnknown: true}
	want := Unmet{Kind: UnmetAccountUnread, Source: "demo", Connection: "sso-all", Fix: FixCheckAWSConfig,
		Text: "Can't read the AWS account for sso-all; check the AWS config"}
	for name, choices := range map[string]map[string]string{"one connection": nil, "chosen": {"demo": "sso-all"}} {
		r := mustResolve(t, fixture(t), okProject(unread, connB), choices)
		if choices == nil {
			r = mustResolve(t, fixture(t), okProject(unread), nil)
		}
		if len(r.Unmet) != 1 || !reflect.DeepEqual(r.Unmet[0], want) {
			t.Fatalf("%s: unmet %+v; want %+v", name, r.Unmet, want)
		}
	}
	// Another source's connection, or a connection nobody chose, asks for
	// nothing.
	if r := mustResolve(t, fixture(t), okProject(unread, connB), map[string]string{"demo": "side-read"}); len(r.Unmet) != 0 {
		t.Fatalf("an unread connection the source does not use: %+v", r.Unmet)
	}
}

// TestIdentityIsNotInTheHash: the identity is compared on its own. In the hash
// it would make every app turned on before it existed ask for a new confirm.
func TestIdentityIsNotInTheHash(t *testing.T) {
	a, b := connA, connA
	a.Identity = "arn:aws:iam::123456789012:role/agentbox-read"
	b.Identity = "arn:aws:iam::123456789012:role/agentbox-other"
	none := mustResolve(t, fixture(t), okProject(connA), nil).NeedsHash
	for _, c := range []AWSConn{a, b} {
		if got := mustResolve(t, fixture(t), okProject(c), nil).NeedsHash; got != none {
			t.Fatalf("identity %q changed the needs hash", c.Identity)
		}
	}
}

// More tools for an agent step is more than was confirmed: it can then run
// commands over what it is given. From none, to read, to all ("").
func TestToolsGrow(t *testing.T) {
	with := func(tools string) *manifest.Manifest {
		m := fixture(t)
		for i := range m.Steps {
			if m.Steps[i].Kind == "agent" {
				m.Steps[i].Tools = tools
			}
		}
		return m
	}
	for _, c := range []struct {
		old, next string
		want      bool
	}{
		{"none", "read", true},
		{"none", "", true},
		{"read", "", true},
		{"read", "none", false},
		{"", "none", false},
		{"", "read", false},
		{"none", "none", false},
		{"read", "read", false},
		{"", "", false},
	} {
		if got := Grows(with(c.old), with(c.next)); got != c.want {
			t.Errorf("tools %q to %q: Grows = %v, want %v", c.old, c.next, got, c.want)
		}
	}
}

// An update that only gives a step more tools adds nothing else to the summary a
// person confirms again, so the step is named there.
func TestAddWidenedTools(t *testing.T) {
	with := func(tools string) *manifest.Manifest {
		m := fixture(t)
		for i := range m.Steps {
			if m.Steps[i].Kind == "agent" {
				m.Steps[i].Tools = tools
			}
		}
		return m
	}
	for _, c := range []struct{ old, next, want string }{
		{"none", "read", "before · the agent step think may now read files (before: no tool)"},
		{"none", "", "before · the agent step think may now read and change files and run commands (before: no tool)"},
		{"read", "", "before · the agent step think may now read and change files and run commands (before: only read files)"},
		{"read", "none", "before"},
		{"", "read", "before"},
		{"none", "none", "before"},
	} {
		if got := AddWidenedTools("before", with(c.old), with(c.next)); got != c.want {
			t.Errorf("tools %q to %q: %q, want %q", c.old, c.next, got, c.want)
		}
	}
	// A step the old manifest did not have is not a widened one.
	old := with("")
	old.Steps = slices.DeleteFunc(old.Steps, func(s manifest.Step) bool { return s.Kind == "agent" })
	if got := AddWidenedTools("before", old, with("")); got != "before" {
		t.Errorf("a new step: %q", got)
	}
}

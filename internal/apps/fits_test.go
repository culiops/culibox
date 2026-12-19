package apps

import (
	"testing"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
)

// Fits (controller ruling F3): the Library's "Turn on in <project>" offer.
// Preview's resolver with no picks: nothing unmet (connections, websites, the
// agent account), and an app that reads AWS has at least one AWS source on.
func TestFits(t *testing.T) {
	awsApp := &manifest.Manifest{Sources: map[string]manifest.Source{
		"cost":  {AWS: &manifest.AWSNeed{Actions: []string{"ce:GetCostAndUsage"}}},
		"notes": {},
	}}
	webApp := &manifest.Manifest{Sources: map[string]manifest.Source{
		"feed": {Egress: []string{"example.com"}},
	}}
	agentApp := &manifest.Manifest{Steps: []manifest.Step{{ID: "think", Kind: "agent"}}}
	open := needs.Egress{Open: true}
	conn := func(name, acct string) needs.AWSConn {
		return needs.AWSConn{Name: name, Kind: needs.KindAssumeRole, AccountID: acct, Region: "us-east-1"}
	}
	for _, c := range []struct {
		name string
		m    *manifest.Manifest
		p    needs.Project
		want bool
	}{
		{"one connection", awsApp, needs.Project{EffectiveEgress: open, AWSConnections: []needs.AWSConn{conn("prod", "123456789012")}}, true},
		{"two connections: a pick, still fits", awsApp, needs.Project{EffectiveEgress: open,
			AWSConnections: []needs.AWSConn{conn("dev", "111122223333"), conn("prod", "123456789012")}}, true},
		{"no connection: nothing to read", awsApp, needs.Project{EffectiveEgress: open}, false},
		{"an unread account", awsApp, needs.Project{EffectiveEgress: open,
			AWSConnections: []needs.AWSConn{{Name: "sso", Kind: needs.KindSSODirect, AccountUnknown: true}}}, false},
		{"no AWS need", webApp, needs.Project{EffectiveEgress: open}, true},
		{"a website the project does not reach", webApp, needs.Project{EffectiveEgress: needs.Egress{Allow: []string{"other.example"}}}, false},
		{"the website is allowed", webApp, needs.Project{EffectiveEgress: needs.Egress{Allow: []string{"example.com"}}}, true},
		{"an agent without a token", agentApp, needs.Project{EffectiveEgress: open, Account: "a"}, false},
		{"an agent with a token", agentApp, needs.Project{EffectiveEgress: open, Account: "a", AccountHasToken: true}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Fits(c.m, c.p); got != c.want {
				t.Fatalf("Fits = %v, want %v", got, c.want)
			}
		})
	}
	if Fits(nil, needs.Project{}) {
		t.Fatal("a nil manifest fits")
	}
}

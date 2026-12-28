package needs

import (
	"testing"

	"github.com/culiops/culibox/internal/apps/catalog"
)

// A new field of a manifest or of the hash must not change what a person already
// confirmed: another hash asks them to confirm a shipped app again for nothing.
// These literals are of the apps as they were before agent steps could ask for
// fewer tools. Change one only when that app really asks for something else.
func TestShippedNeedsHashesUnchanged(t *testing.T) {
	p := okProject(connA)
	p.GitHub = GitHubAccess{
		Owners:  []GitHubOwner{{Owner: "example-org", App: "example-app", ClientID: "Iv1.example", Repos: []string{"web"}}},
		Ceiling: map[string]string{"vulnerability_alerts": "read", "contents": "read", "metadata": "read"},
	}
	p.EffectiveEgress = Egress{Open: true}
	for name, want := range map[string]string{
		"1cost":  "c66f6e9dfcadc4abe99cbb58bdef8508c9f29fe9d9c9ad8535a629d57938d5f7",
		"1patch": "fc60ec2e49e384f57e6efd09b8b79f5ee9a1a93d604d01ddc9fb10421432170e",
	} {
		app, ok := catalog.Default().Get(name)
		if !ok {
			t.Fatalf("no shipped app %s", name)
		}
		r := mustResolve(t, app.Manifest, p, nil)
		// Every source on, so the hash covers all the app can ask for.
		for _, s := range r.Sources {
			if !s.On {
				t.Fatalf("%s: source %s is off", name, s.Name)
			}
		}
		if len(r.Unmet) != 0 {
			t.Fatalf("%s: unmet %+v", name, r.Unmet)
		}
		if r.NeedsHash != want {
			t.Errorf("%s: needs hash %s, want %s", name, r.NeedsHash, want)
		}
	}
}

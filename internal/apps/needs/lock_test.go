package needs_test

import (
	"encoding/json"
	"testing"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
)

func TestShippedNeedsHashIsLocked(t *testing.T) {
	// 1cost v1.0.0. Another value here means every person who turned it on is asked again.
	want := "b7a5950e36a0f8e6057e5d18ff9a73102081b89fa85c7f1385546ce5325d5b96"
	app, ok := catalog.Default().Get("1cost")
	if !ok {
		t.Fatalf("1cost is not in the catalog: %v", catalog.Default().Errors())
	}
	p := needs.Project{
		AWSConnections: []needs.AWSConn{{Name: "main", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1",
			Identity: "arn:aws:iam::111122223333:role/agentbox-read"}},
		Account:         "box",
		AccountHasToken: true,
		EffectiveEgress: needs.Egress{Open: true},
	}
	hash := func(m *manifest.Manifest) string {
		t.Helper()
		r, err := needs.Resolve(m, p, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r.NeedsHash
	}
	if got := hash(app.Manifest); got != want {
		t.Errorf("needs hash of 1cost = %s, want %s", got, want)
	}

	// The confirmed manifest is stored as JSON and read back from it.
	b, err := json.Marshal(app.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	var back manifest.Manifest
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if got := hash(&back); got != want {
		t.Errorf("needs hash of the stored 1cost = %s, want %s", got, want)
	}
	if needs.Grows(&back, app.Manifest) {
		t.Error("the shipped 1cost asks for more than its stored copy")
	}
}

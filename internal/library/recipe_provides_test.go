package library_test

import (
	"testing"

	"github.com/culiops/culibox/internal/credtemplates"
	"github.com/culiops/culibox/internal/library"
)

// A token made from a shipped recipe always passes the entry's own matching
// rule (spec 6.1, G4). It lives here, outside the package, because credtemplates
// imports library.
func TestRecipeTokenProvides(t *testing.T) {
	inputs := map[string][]map[string]string{
		"sentry":    {{"region": "us"}, {"region": "eu"}, {"region": "self", "url": "https://s.example.com"}},
		"grafana":   {{"url": "https://g.grafana.net"}},
		"atlassian": {{"url": "https://a.atlassian.net", "email": "a@b.c", "kind": "classic"}},
	}
	rs := library.ShippedRecipes()
	for _, e := range library.Shipped() {
		if e.Needs.Recipe == nil {
			continue
		}
		sr := rs[e.Name]
		for _, f := range inputs[e.Name] {
			toks, err := credtemplates.BuildRecipe(sr.Recipe, sr.Provider, sr.Label, e.Name, "tok", "", false, f)
			if err != nil || len(toks) != 1 {
				t.Fatalf("%s %v: %v, %d tokens", e.Name, f, err, len(toks))
			}
			if toks[0].Provider != e.Needs.Provider {
				t.Errorf("%s: token provider %q, entry %q", e.Name, toks[0].Provider, e.Needs.Provider)
			}
			if !library.TokenProvides(toks[0], e.Needs.Vars) {
				t.Errorf("%s %v: the made token fails tokenProvides", e.Name, f)
			}
		}
	}
}

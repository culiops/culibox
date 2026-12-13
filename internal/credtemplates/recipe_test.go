package credtemplates

import (
	"encoding/json"
	"testing"

	"github.com/culiops/culibox/internal/library"
)

// BuildRecipe over the shipped recipes makes the tokens the golden file holds:
// the tiles' Build goes through it, and this runs it directly as well.
func TestGolden448Direct(t *testing.T) {
	b, err := readGolden()
	if err != nil {
		t.Fatal(err)
	}
	want := b
	shipped := library.ShippedRecipes()
	for _, in := range goldenInputs() {
		sr, ok := shipped[in.ID]
		if !ok {
			t.Fatalf("%s: no shipped recipe", in.ID)
		}
		toks, err := BuildRecipe(sr.Recipe, sr.Provider, sr.Label, in.ID, "tok", in.Label, in.Prod, in.Fields)
		var got goldenCase
		if err != nil {
			got = goldenCase{Refused: refusedField(err)}
		} else {
			got = goldenCase{Tokens: toks}
		}
		gj, _ := json.Marshal(got)
		wj, _ := json.Marshal(want[in.Name])
		if string(gj) != string(wj) {
			t.Errorf("%s:\n got  %s\n want %s", in.Name, gj, wj)
		}
	}
}

func TestRecipeTilesAreDerived(t *testing.T) {
	for _, id := range []string{"sentry", "grafana", "atlassian"} {
		sr := library.ShippedRecipes()[id]
		var tile Template
		for _, c := range All() {
			if c.ID == id {
				tile = c
			}
		}
		if tile.ID != id || tile.Provider != sr.Provider || tile.Label != sr.Label {
			t.Fatalf("%s: tile %+v does not follow the recipe entry %+v", id, tile, sr)
		}
		if len(tile.Values) != 1 || tile.Values[0] != sr.Recipe.Value.Label {
			t.Errorf("%s: values %v, want the recipe's value label", id, tile.Values)
		}
		if len(tile.Fields) != len(sr.Recipe.Fields) {
			t.Fatalf("%s: %d fields, want %d", id, len(tile.Fields), len(sr.Recipe.Fields))
		}
		for i, f := range sr.Recipe.Fields {
			kind := f.Kind
			if kind == "email" {
				kind = "text"
			}
			if tile.Fields[i].Key != f.Key || tile.Fields[i].Label != f.Label || tile.Fields[i].Kind != kind ||
				len(tile.Fields[i].Options) != len(f.Options) {
				t.Errorf("%s field %d: %+v does not follow %+v", id, i, tile.Fields[i], f)
			}
		}
	}
}

func TestRecipePlainRefusalExample(t *testing.T) {
	sr := library.ShippedRecipes()["atlassian"]
	_, err := BuildRecipe(sr.Recipe, sr.Provider, sr.Label, "atlassian", "t", "", false,
		map[string]string{"url": "https://a.atlassian.net/x", "email": "a@b.c"})
	if err == nil || err.Error() != "site address: use the plain address, such as https://your-site.atlassian.net" {
		t.Fatalf("got %v", err)
	}
}

// The tiles as the Go literals of base bbbca25b had them (catalog.go before
// #448). A label typo in the shipped recipes shows here; comparing a tile with
// the recipe it came from would not. The one addition is the sentry url's `when`
// (the form used to hard-code it by id).
func TestRecipeTilesMatchTheOldLiterals(t *testing.T) {
	type opt = Option
	type fld = Field
	want := map[string]struct {
		provider, label string
		values          []string
		fields          []fld
	}{
		"sentry": {"sentry", "Sentry", []string{"Auth token"}, []fld{
			{Key: "region", Label: "Region", Kind: "select", Options: []opt{{"us", "US (us.sentry.io)"}, {"eu", "EU (de.sentry.io)"}, {"self", "Self-hosted"}}},
			{Key: "url", Label: "Self-hosted URL (https://sentry.example.com)", Kind: "url", When: &Cond{Key: "region", Values: []string{"self"}}},
		}},
		"grafana": {"grafana", "Grafana", []string{"Service account token"}, []fld{
			{Key: "url", Label: "Stack URL (https://<stack>.grafana.net)", Kind: "url"},
		}},
		"atlassian": {"atlassian", "Atlassian", []string{"API token"}, []fld{
			{Key: "url", Label: "Site address (https://your-site.atlassian.net)", Kind: "url"},
			{Key: "email", Label: "Email", Kind: "text"},
		}},
	}
	for id, w := range want {
		var tile Template
		for _, c := range All() {
			if c.ID == id {
				tile = c
			}
		}
		got, _ := json.Marshal(tile)
		exp, _ := json.Marshal(Template{ID: id, Provider: w.provider, Label: w.label, Group: "tokens", Values: w.values, Fields: w.fields})
		if string(got) != string(exp) {
			t.Errorf("%s tile:\n got  %s\n want %s", id, got, exp)
		}
	}
}

func TestTileID(t *testing.T) {
	for _, c := range []struct{ entry, provider, want string }{
		{"sentry", "sentry", "sentry"},
		{"grafana", "grafana", "grafana"},
		{"atlassian", "atlassian", "atlassian"},
		{"sentry", "other", ""},   // a tile's name with another provider
		{"docs-kb", "sentry", ""}, // an entry no tile derives from
		{"playwright", "", ""},
		{"", "", ""},
	} {
		if got := TileID(c.entry, c.provider); got != c.want {
			t.Errorf("TileID(%q, %q) = %q, want %q", c.entry, c.provider, got, c.want)
		}
	}
}

package credtemplates

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/config"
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
		// A recipe with kinds adds the kind select and a field per lookup after
		// the recipe's own fields (TestRecipeFormKinds); the rest are one to one.
		wantFields := len(sr.Recipe.Fields)
		if len(sr.Recipe.Kinds) > 0 {
			wantFields += 1 + len(sr.Recipe.Lookups)
		}
		if len(tile.Fields) != wantFields {
			t.Fatalf("%s: %d fields, want %d", id, len(tile.Fields), wantFields)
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
		map[string]string{"url": "https://a.atlassian.net/x", "email": "a@b.c", "kind": "classic"})
	if err == nil || err.Error() != "site address: use the plain address, such as https://your-site.atlassian.net" {
		t.Fatalf("got %v", err)
	}
}

// The tiles as the Go literals of base bbbca25b had them (catalog.go before
// #448). A label typo in the shipped recipes shows here; comparing a tile with
// the recipe it came from would not. The additions are the sentry url's `when`
// (the form used to hard-code it by id) and, with #460, the value hint of each
// tile and the atlassian kind select and cloud ID field.
func TestRecipeTilesMatchTheOldLiterals(t *testing.T) {
	type opt = Option
	type fld = Field
	want := map[string]struct {
		provider, label string
		values          []string
		fields          []fld
		valueHint       string
	}{
		"sentry": {"sentry", "Sentry", []string{"Auth token"}, []fld{
			{Key: "region", Label: "Region", Kind: "select", Options: []opt{{"us", "US (us.sentry.io)"}, {"eu", "EU (de.sentry.io)"}, {"self", "Self-hosted"}}},
			{Key: "url", Label: "Self-hosted URL (https://sentry.example.com)", Kind: "url", When: &Cond{Key: "region", Values: []string{"self"}}},
		}, library.ShippedRecipes()["sentry"].Recipe.Value.Hint},
		"grafana": {"grafana", "Grafana", []string{"Service account token"}, []fld{
			{Key: "url", Label: "Stack URL (https://<stack>.grafana.net)", Kind: "url"},
		}, library.ShippedRecipes()["grafana"].Recipe.Value.Hint},
		"atlassian": {"atlassian", "Atlassian", []string{"API token"}, []fld{
			{Key: "url", Label: "Site address (https://your-site.atlassian.net)", Kind: "url"},
			{Key: "email", Label: "Email", Kind: "text"},
			{Key: "kind", Label: "Token kind", Kind: "select", Options: []opt{{"detect", "Detect"}, {"classic", "Classic API token"},
				{"jira-scoped", "Scoped API token for Jira"}, {"confluence-scoped", "Scoped API token for Confluence"}}},
			{Key: "cloud_id", Label: "Cloud ID (from https://<site>/_edge/tenant_info)", Kind: "text",
				When: &Cond{Key: "kind", Values: []string{"jira-scoped", "confluence-scoped"}}},
		}, library.ShippedRecipes()["atlassian"].Recipe.Value.Hint},
	}
	for id, w := range want {
		var tile Template
		for _, c := range All() {
			if c.ID == id {
				tile = c
			}
		}
		got, _ := json.Marshal(tile)
		exp, _ := json.Marshal(Template{ID: id, Provider: w.provider, Label: w.label, Group: "tokens", Values: w.values, Fields: w.fields, ValueHint: w.valueHint})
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

func atlassian(t *testing.T) library.ShippedRecipe {
	t.Helper()
	return library.ShippedRecipes()["atlassian"]
}

func buildAtlassian(t *testing.T, fields map[string]string) ([]config.StaticToken, error) {
	t.Helper()
	sr := atlassian(t)
	return BuildRecipe(sr.Recipe, sr.Provider, sr.Label, "atlassian", "tok", "", false, fields)
}

func TestBuildRecipeAtlassianKinds(t *testing.T) {
	const id = "01234567-89ab-cdef-0123-456789abcdef"
	site := "https://a.atlassian.net"
	cases := []struct {
		name     string
		fields   map[string]string
		env      []string
		config   map[string]string
		egress   []config.TokenEgress
		wantKind string
	}{
		{"classic", map[string]string{"url": site, "email": "a@b.c", "kind": "classic"},
			[]string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"},
			map[string]string{"JIRA_URL": site, "CONFLUENCE_URL": site + "/wiki", "JIRA_USERNAME": "a@b.c",
				"CONFLUENCE_USERNAME": "a@b.c", "ATLASSIAN_SITE_URL": site},
			[]config.TokenEgress{{Host: "a.atlassian.net"}}, ""},
		{"jira-scoped", map[string]string{"url": site + "/", "email": "a@b.c", "kind": "jira-scoped", "cloud_id": id},
			[]string{"JIRA_API_TOKEN"},
			map[string]string{"JIRA_URL": "https://api.atlassian.com/ex/jira/" + id, "JIRA_USERNAME": "a@b.c", "ATLASSIAN_SITE_URL": site},
			[]config.TokenEgress{{Host: "api.atlassian.com"}}, "jira-scoped"},
		{"confluence-scoped", map[string]string{"url": site, "email": "a@b.c", "kind": "confluence-scoped", "cloud_id": id},
			[]string{"CONFLUENCE_API_TOKEN"},
			map[string]string{"CONFLUENCE_URL": "https://api.atlassian.com/ex/confluence/" + id + "/wiki", "CONFLUENCE_USERNAME": "a@b.c", "ATLASSIAN_SITE_URL": site},
			[]config.TokenEgress{{Host: "api.atlassian.com"}}, "confluence-scoped"},
	}
	for _, c := range cases {
		toks, err := buildAtlassian(t, c.fields)
		if err != nil || len(toks) != 1 {
			t.Fatalf("%s: %v %v", c.name, toks, err)
		}
		g := toks[0]
		if !slices.Equal(g.Env, c.env) || !maps.Equal(g.ConfigEnv, c.config) || !slices.Equal(g.Egress, c.egress) || g.Kind != c.wantKind {
			t.Errorf("%s: got env %v config %v egress %v kind %q", c.name, g.Env, g.ConfigEnv, g.Egress, g.Kind)
		}
	}
}

func TestBuildRecipeKindRefusals(t *testing.T) {
	site := "https://a.atlassian.net"
	good := "01234567-89ab-cdef-0123-456789abcdef"
	for _, c := range []struct {
		name, wantKey string
		fields        map[string]string
	}{
		{"missing kind", "kind", map[string]string{"url": site, "email": "a@b.c"}},
		{"detect", "kind", map[string]string{"url": site, "email": "a@b.c", "kind": "detect"}},
		{"unknown kind", "kind", map[string]string{"url": site, "email": "a@b.c", "kind": "moon"}},
		{"scoped without cloud id", "cloud_id", map[string]string{"url": site, "email": "a@b.c", "kind": "jira-scoped"}},
		{"dot dot", "cloud_id", map[string]string{"url": site, "email": "a@b.c", "kind": "jira-scoped", "cloud_id": "../x"}},
		{"slash", "cloud_id", map[string]string{"url": site, "email": "a@b.c", "kind": "confluence-scoped", "cloud_id": "a/b"}},
		{"query", "cloud_id", map[string]string{"url": site, "email": "a@b.c", "kind": "jira-scoped", "cloud_id": good + "?x=1"}},
		{"too short", "cloud_id", map[string]string{"url": site, "email": "a@b.c", "kind": "jira-scoped", "cloud_id": "abc"}},
	} {
		_, err := buildAtlassian(t, c.fields)
		var fe *config.FieldError
		if !errors.As(err, &fe) || fe.Path != c.wantKey {
			t.Errorf("%s: got %v, want a refusal on %q", c.name, err, c.wantKey)
		}
	}
	// A classic token ignores a stray cloud id: it is not read.
	if _, err := buildAtlassian(t, map[string]string{"url": site, "email": "a@b.c", "kind": "classic", "cloud_id": "../x"}); err != nil {
		t.Errorf("classic with an unused cloud_id: %v", err)
	}
}

// A Match like ^a|b$ is anchored as a whole, not branch by branch.
func TestBuildRecipeMatchIsAnchoredAsAWhole(t *testing.T) {
	sr := atlassian(t)
	r := sr.Recipe.Clone()
	r.Lookups[0].Match = `^a|b$` // read bare, "axyz" would match its first branch
	_, err := BuildRecipe(r, sr.Provider, sr.Label, "atlassian", "tok", "", false,
		map[string]string{"url": "https://a.atlassian.net", "email": "a@b.c", "kind": "jira-scoped", "cloud_id": "axyz"})
	var fe *config.FieldError
	if !errors.As(err, &fe) || fe.Path != "cloud_id" {
		t.Fatalf("got %v", err)
	}
}

func TestRecoverFields(t *testing.T) {
	r := atlassian(t).Recipe
	site := "https://a.atlassian.net"
	cases := []struct {
		name string
		tok  config.StaticToken
		want map[string]string
	}{
		{"new classic", config.StaticToken{ConfigEnv: map[string]string{"ATLASSIAN_SITE_URL": site, "JIRA_URL": site,
			"CONFLUENCE_URL": site + "/wiki", "JIRA_USERNAME": "a@b.c", "CONFLUENCE_USERNAME": "a@b.c"}},
			map[string]string{"url": site, "email": "a@b.c", "kind": "classic"}},
		{"old classic", config.StaticToken{ConfigEnv: map[string]string{"JIRA_URL": site + "/",
			"CONFLUENCE_URL": site + "/wiki", "JIRA_USERNAME": "a@b.c", "CONFLUENCE_USERNAME": "a@b.c"}},
			map[string]string{"url": site, "email": "a@b.c", "kind": "classic"}},
		{"jira scoped", config.StaticToken{Kind: "jira-scoped", ConfigEnv: map[string]string{"ATLASSIAN_SITE_URL": site,
			"JIRA_URL": "https://api.atlassian.com/ex/jira/x", "JIRA_USERNAME": "j@b.c"}},
			map[string]string{"url": site, "email": "j@b.c", "kind": "jira-scoped"}},
		{"confluence scoped", config.StaticToken{Kind: "confluence-scoped", ConfigEnv: map[string]string{"ATLASSIAN_SITE_URL": site,
			"CONFLUENCE_URL": "https://api.atlassian.com/ex/confluence/x/wiki", "CONFLUENCE_USERNAME": "c@b.c"}},
			map[string]string{"url": site, "email": "c@b.c", "kind": "confluence-scoped"}},
	}
	for _, c := range cases {
		if got := RecoverFields(r, c.tok); !maps.Equal(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	// Only the token's own kind's rows are read: a scoped token with no
	// ATLASSIAN_SITE_URL must not "recover" api.atlassian.com as its site from a
	// classic row, so it recovers no site (and the edit makes no detection).
	scoped := config.StaticToken{Kind: "jira-scoped", ConfigEnv: map[string]string{
		"JIRA_URL": "https://api.atlassian.com/ex/jira/x", "JIRA_USERNAME": "j@b.c"}}
	if got, want := RecoverFields(r, scoped), map[string]string{"email": "j@b.c", "kind": "jira-scoped"}; !maps.Equal(got, want) {
		t.Errorf("scoped without a site row: got %v want %v", got, want)
	}
	// The looked-up cloud ID is read back from the token's own kind's row, and
	// only when it fits the lookup (it ends up in a URL path).
	const id = "0123abcd-0123-0123-0123-0123456789ab"
	withID := config.StaticToken{Kind: "jira-scoped", ConfigEnv: map[string]string{"ATLASSIAN_SITE_URL": site,
		"JIRA_URL": "https://api.atlassian.com/ex/jira/" + id, "JIRA_USERNAME": "j@b.c"}}
	if got, want := RecoverFields(r, withID), map[string]string{"url": site, "email": "j@b.c", "kind": "jira-scoped", "cloud_id": id}; !maps.Equal(got, want) {
		t.Errorf("scoped with a cloud id: got %v want %v", got, want)
	}
	conf := config.StaticToken{Kind: "confluence-scoped", ConfigEnv: map[string]string{"CONFLUENCE_URL": "https://api.atlassian.com/ex/confluence/" + id + "/wiki"}}
	if got := RecoverFields(r, conf); got["cloud_id"] != id {
		t.Errorf("confluence scoped: %v", got)
	}
	for _, bad := range []string{"https://api.atlassian.com/ex/jira/../x", "https://api.atlassian.com/ex/jira/" + id + "/x", "https://evil.example/" + id, "https://api.atlassian.com/ex/jira/" + id + "?a=b"} {
		tampered := withID.Clone()
		tampered.ConfigEnv["JIRA_URL"] = bad
		if got := RecoverFields(r, tampered); got["cloud_id"] != "" {
			t.Errorf("tampered %q recovered %q", bad, got["cloud_id"])
		}
	}
	// A classic token has no row holding a cloud ID.
	if got := RecoverFields(r, config.StaticToken{ConfigEnv: map[string]string{"JIRA_URL": site}}); got["cloud_id"] != "" {
		t.Errorf("classic: %v", got)
	}
	// A recipe without kinds recovers no kind.
	g := library.ShippedRecipes()["grafana"].Recipe
	got := RecoverFields(g, config.StaticToken{ConfigEnv: map[string]string{"GRAFANA_URL": "https://g.grafana.net"}})
	if !maps.Equal(got, map[string]string{"url": "https://g.grafana.net"}) {
		t.Errorf("grafana: %v", got)
	}
}

func TestShippedRecipeWarningsAndHints(t *testing.T) {
	sr := library.ShippedRecipes()
	for id, prefix := range map[string]string{"sentry": "sntrys_", "grafana": "glc_"} {
		r := sr[id].Recipe
		if len(r.Warnings) != 1 || r.Warnings[0].Prefix != prefix || r.Warnings[0].Warning == "" {
			t.Errorf("%s: warnings %+v", id, r.Warnings)
		}
		if err := r.Validate(); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
	a := sr["atlassian"].Recipe
	if len(a.Kinds) != 3 || a.Kinds[0].ID != "classic" || len(a.Lookups) != 1 {
		t.Fatalf("atlassian kinds/lookups: %+v", a)
	}
	for _, k := range a.Kinds {
		for _, p := range k.Probes {
			if p.User != "email" {
				t.Errorf("%s: probe user %q", k.ID, p.User)
			}
		}
	}
}

// #460: tokens BuildRecipe makes, composed by the engine: a jira-scoped one starts the Atlassian server holding only JIRA_* and the site
// (nothing in compose filters env: it is the token's own), a confluence-scoped one is left out with the entry's reason, a classic one starts.
func TestComposeBuiltAtlassianTokens(t *testing.T) {
	const id = "01234567-89ab-cdef-0123-456789abcdef"
	site := "https://a.atlassian.net"
	var entry library.Entry
	for _, e := range library.Shipped() {
		if e.Name == "atlassian" {
			entry = e
		}
	}
	build := func(kind string) config.StaticToken {
		f := map[string]string{"url": site, "email": "a@b.c", "kind": kind, "cloud_id": id}
		toks, err := buildAtlassian(t, f)
		if err != nil || len(toks) != 1 {
			t.Fatalf("%s: %v %v", kind, toks, err)
		}
		toks[0].Name = "atl-" + kind
		return toks[0]
	}
	resolve := func(tok config.StaticToken) library.SessionSet {
		return library.Resolve([]library.Entry{entry}, []config.LibraryPick{{Kind: "mcp", Name: "atlassian"}}, []config.StaticToken{tok},
			func(library.Kind, string, string) (string, error) { return "", errors.New("no") }, "agentbox-env", library.ResolveEnv{})
	}
	j := build("jira-scoped")
	if got := resolve(j); len(got.Drops) != 0 || len(got.MCP) != 1 || got.MCP[0].Token != j.Name {
		t.Fatalf("jira-scoped: %+v", got)
	}
	for _, v := range j.Env {
		if v != "JIRA_API_TOKEN" {
			t.Errorf("jira-scoped env %v", j.Env)
		}
	}
	for k := range j.ConfigEnv {
		if k != "JIRA_URL" && k != "JIRA_USERNAME" && k != "ATLASSIAN_SITE_URL" {
			t.Errorf("jira-scoped config %v", j.ConfigEnv)
		}
	}
	c := build("confluence-scoped")
	got := resolve(c)
	if len(got.MCP) != 0 || len(got.Drops) != 1 || got.Drops[0].Code != "token_kind" || got.Drops[0].Reason != entry.Needs.LeaveOut[0].Reason {
		t.Fatalf("confluence-scoped: %+v", got)
	}
	if got := resolve(build("classic")); len(got.Drops) != 0 || len(got.MCP) != 1 {
		t.Fatalf("classic: %+v", got)
	}
}

package library

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

func TestRecipeShippedValid(t *testing.T) {
	rs := ShippedRecipes()
	for _, name := range []string{"grafana", "sentry", "atlassian"} {
		sr, ok := rs[name]
		if !ok {
			t.Fatalf("%s has no shipped recipe", name)
		}
		if err := sr.Recipe.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, ok := rs["playwright"]; ok {
		t.Error("playwright has a recipe")
	}
	for _, e := range Shipped() {
		if err := e.Validate(); err != nil {
			t.Errorf("shipped %s: %v", e.Name, err)
		}
		sr, has := rs[e.Name]
		if has != (e.Needs.Recipe != nil) {
			t.Errorf("%s: ShippedRecipes and the entry disagree about having a recipe", e.Name)
		}
		if has && (sr.Provider != e.Needs.Provider || sr.Label != e.Needs.ProviderLabel) {
			t.Errorf("%s: ShippedRecipes says %q/%q, the entry %q/%q", e.Name, sr.Provider, sr.Label, e.Needs.Provider, e.Needs.ProviderLabel)
		}
	}
}

// The Vars rule: a recipe-made token must carry what the entry's Vars read.
func TestRecipeVarsCoverage(t *testing.T) {
	sentry := func() Entry {
		for _, e := range Shipped() {
			if e.Name == "sentry" {
				return e
			}
		}
		t.Fatal("no sentry")
		return Entry{}
	}()
	if err := sentry.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(e *Entry){
		"an empty Want whose From the recipe never makes": func(e *Entry) {
			e.Needs.Vars = []VarMap{{Want: "", From: []string{"X"}}}
		},
		"a Want the recipe does not make and no From": func(e *Entry) {
			e.Needs.Vars = []VarMap{{Want: "OTHER_TOKEN"}}
		},
		"a Want no variable of the recipe carries": func(e *Entry) {
			e.Needs.Vars = []VarMap{{Want: "OTHER_TOKEN", From: []string{"OTHER"}}}
		},
		"a variable only a conditional field sets": func(e *Entry) {
			// SENTRY_URL is set only with the "self" option: not always made.
			e.Needs.Vars = []VarMap{{Want: "SENTRY_HOST", From: []string{"SENTRY_URL"}}}
		},
		"a recipe with no provider":       func(e *Entry) { e.Needs.Provider = "" },
		"a recipe with no provider label": func(e *Entry) { e.Needs.ProviderLabel = "" },
		"a recipe on a skill": func(e *Entry) {
			e.Kind = KindSkill
			e.Source = Source{Type: "git", Repo: "github.com/o/r", Path: "s"}
			e.Version.Commit = commitOf('a')
		},
		"an invalid recipe": func(e *Entry) { r := *e.Needs.Recipe; r.Value.Env = nil; e.Needs.Recipe = &r },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			e := sentry.clone()
			edit(&e)
			if err := e.Validate(); err == nil {
				t.Fatal("want a refusal")
			}
		})
	}
}

// A row with no Want is matched through its From, as tokenProvides does: one
// the sentry recipe makes validates.
func TestRecipeVarsEmptyWantUsesFrom(t *testing.T) {
	e := shippedEntry(t, "sentry")
	e.Needs.Vars = []VarMap{{Want: "", From: []string{"SENTRY_AUTH_TOKEN"}}}
	if err := e.Validate(); err != nil {
		t.Fatalf("an empty Want covered by From is refused: %v", err)
	}
}

func shippedEntry(t *testing.T, name string) Entry {
	t.Helper()
	for _, e := range Shipped() {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("no shipped %s", name)
	return Entry{}
}

// The recipe vocabulary is what the shipped recipes use, and each piece is used.
func TestRecipeVocabularyUsed(t *testing.T) {
	used := map[string]bool{}
	for _, sr := range ShippedRecipes() {
		for _, f := range sr.Recipe.Fields {
			if f.Plain {
				used["plain"] = true
			}
			if f.Hosts {
				used["hosts"] = true
			}
			if f.Kind == "email" {
				used["email"] = true
			}
			for _, o := range f.Options {
				if len(o.Needs) > 0 {
					used["needs"] = true
				}
				if len(o.Hosts) > 0 {
					used["option hosts"] = true
				}
			}
		}
	}
	// The Atlassian recipe builds its URLs from kind config parts, so no shipped
	// recipe uses a field config suffix any more (#460); the vocabulary stays.
	for _, sr := range ShippedRecipes() {
		r := sr.Recipe
		if len(r.Kinds) > 0 {
			used["kinds"] = true
		}
		if len(r.Lookups) > 0 {
			used["lookups"] = true
		}
		if len(r.Warnings) > 0 {
			used["warnings"] = true
		}
		if r.Value.Hint != "" {
			used["hint"] = true
		}
		for _, k := range r.Kinds {
			if len(k.Probes) > 0 {
				used["probes"] = true
			}
		}
	}
	for _, k := range []string{"plain", "hosts", "needs", "option hosts", "email", "kinds", "lookups", "warnings", "hint", "probes"} {
		if !used[k] {
			t.Errorf("no shipped recipe uses %s", k)
		}
	}
}

// recipeEntry is an added entry with a plain recipe written inline here (one
// secret variable and one url field that opens its host). It borrows nothing
// from the shipped data, so it stays valid whatever the shipped recipes gain.
func recipeEntry(name string) Entry {
	e := mcpEntry(name)
	r := config.TokenRecipe{
		Value: config.RecipeValue{Label: "Service account token", Env: []string{"GX_SERVICE_ACCOUNT_TOKEN"}},
		Fields: []config.RecipeField{
			{Key: "url", Label: "Stack URL", Name: "stack URL", Kind: config.RecipeURL,
				Hosts: true, Config: []config.RecipeConfig{{Env: "GX_URL"}}},
		},
	}
	e.Needs = Needs{Provider: "gx", ProviderLabel: "GX", Recipe: &r}
	return e
}

func TestStoreFormatV3(t *testing.T) {
	if FormatVersion != 7 {
		t.Fatalf("FormatVersion = %d, want 7", FormatVersion)
	}
	ts := newTestStore(t)
	if err := ts.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 1 {
		t.Errorf("a file with no recipe and no auth has version %d, want 1", v)
	}
	if err := ts.Add(bearerEntry("kb"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 2 {
		t.Errorf("a file with an auth has version %d, want 2", v)
	}
	if err := ts.Add(recipeEntry("gx"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 3 {
		t.Errorf("a file with a recipe has version %d, want 3", v)
	}
	got, ok := ts.Get(KindMCP, "gx")
	if !ok || got.Needs.Recipe == nil || got.Needs.Recipe.Value.Label != "Service account token" {
		t.Fatalf("the recipe row did not read back: %+v", got)
	}
	// The copy the store hands out does not share the recipe.
	got.Needs.Recipe.Value.Env[0] = "CHANGED"
	again, _ := ts.Get(KindMCP, "gx")
	if again.Needs.Recipe.Value.Env[0] == "CHANGED" {
		t.Error("Get shares the recipe with the store")
	}
	if err := ts.Remove(KindMCP, "gx", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, ts.data); v != 2 {
		t.Errorf("after the recipe row is removed the version is %d, want 2", v)
	}

	// A build that knows only version 2 reads the version 3 file as newer.
	if err := ts.Add(recipeEntry("gx"), "", "a"); err != nil {
		t.Fatal(err)
	}
	was := FormatVersion
	FormatVersion = 2
	defer func() { FormatVersion = was }()
	s2, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s2.LoadErr(), ErrNewerFile) || errors.Is(s2.LoadErr(), ErrCorrupt) {
		t.Errorf("LoadErr = %v, want ErrNewerFile and not ErrCorrupt", s2.LoadErr())
	}
}

// A kept row (one this build does not load) that carries a recipe keeps the
// file at version 3, as a kept auth row keeps it at 2.
func TestStoreKeptRecipeRowKeepsVersion3(t *testing.T) {
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	kept := `{"name":"grafana","kind":"mcp","origin":"added","source":{"type":"url","url":"https://grafana.example.com/mcp"},"needs":{"provider":"g","provider_label":"G","recipe":{"value":{"label":"T","env":["G_TOKEN"]},"fields":[{"key":"url","label":"URL","name":"URL","kind":"url","hosts":true}]}}}`
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(`{"version":3,"entries":[`+kept+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, nil, nil)
	if err != nil || s.LoadErr() != nil {
		t.Fatalf("Open = %v, LoadErr = %v", err, s.LoadErr())
	}
	if err := s.Add(mcpEntry("kb"), "", "a"); err != nil {
		t.Fatal(err)
	}
	if v := fileVersion(t, data); v != 3 {
		t.Errorf("version %d after a write with a kept recipe row, want 3", v)
	}
}

// The recipe is plain data in the file: snake_case keys.
func TestRecipeJSONKeys(t *testing.T) {
	b, err := json.Marshal(ShippedRecipes()["atlassian"].Recipe)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"value", "fields"} {
		if _, ok := m[k]; !ok {
			t.Errorf("no %q key in %s", k, b)
		}
	}
	var back config.TokenRecipe
	if err := json.Unmarshal(b, &back); err != nil || back.Validate() != nil {
		t.Errorf("round trip: %v / %v", err, back.Validate())
	}
}

// kindsEntry is a shipped-origin mcp entry whose recipe has kinds, one lookup,
// a prefix warning and hints: the shape Task 3 ships for Atlassian, built
// inline here so the guard is tested without the shipped data.
func kindsEntry(name string) Entry {
	const gw = "https://api.atlassian.com/ex/"
	part := func(text, field, lookup string) config.RecipePart {
		return config.RecipePart{Text: text, Field: field, Lookup: lookup}
	}
	r := config.TokenRecipe{
		Value: config.RecipeValue{Label: "API token", Env: []string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"}, Hint: "Read scopes"},
		Fields: []config.RecipeField{
			{Key: "url", Label: "Site address", Name: "site address", Kind: "url", Plain: true,
				Config: []config.RecipeConfig{{Env: "ATLASSIAN_SITE_URL"}}},
			{Key: "email", Label: "Email", Name: "email", Kind: "email", Hint: "The account email"},
		},
		Kinds: []config.RecipeKind{
			{ID: "classic", Label: "Classic", Env: []string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"},
				Config: []config.RecipeKindConfig{
					{Env: "JIRA_URL", Parts: []config.RecipePart{part("", "url", "")}},
					{Env: "JIRA_USERNAME", Parts: []config.RecipePart{part("", "email", "")}},
				},
				FieldHosts: []string{"url"},
				Probes:     []config.RecipeProbe{{URL: []config.RecipePart{part("", "url", ""), part("/rest/api/2/myself", "", "")}, User: "email"}}},
			{ID: "confluence-scoped", Label: "Confluence scoped", Env: []string{"CONFLUENCE_API_TOKEN"},
				Config: []config.RecipeKindConfig{
					{Env: "CONFLUENCE_URL", Parts: []config.RecipePart{part(gw+"confluence/", "", ""), part("", "", "cloud_id"), part("/wiki", "", "")}},
					{Env: "CONFLUENCE_USERNAME", Parts: []config.RecipePart{part("", "email", "")}},
				},
				Hosts:  []string{"api.atlassian.com"},
				Probes: []config.RecipeProbe{{URL: []config.RecipePart{part(gw+"confluence/", "", ""), part("", "", "cloud_id"), part("/wiki/api/v2/pages?limit=1", "", "")}, User: "email"}}},
		},
		Lookups: []config.RecipeLookup{{Key: "cloud_id", Label: "Cloud ID", Field: "url", Path: "/_edge/tenant_info", JSON: "cloudId",
			Match: `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`, HostSuffixes: []string{".atlassian.net"}}},
		Warnings: []config.RecipeWarning{{Prefix: "sntrys_", Warning: "This is an organization token."}},
	}
	e := mcpEntry(name)
	e.Origin = OriginShipped
	e.Needs = Needs{Provider: "atl", ProviderLabel: "Atlassian", Recipe: &r}
	return e
}

// The new recipe keys are for a shipped entry only: the same recipe is valid
// on a shipped entry and refused on one a user added.
func TestRecipeShippedOnlyKeysRefusedOnAddedEntry(t *testing.T) {
	if err := kindsEntry("atl").Validate(); err != nil {
		t.Fatalf("the shipped control entry: %v", err)
	}
	// Each case starts from recipeEntry's plain recipe (valid on an added entry)
	// and adds one key, so the key alone is what is refused.
	cases := map[string]func(r *config.TokenRecipe){
		"kinds":   func(r *config.TokenRecipe) { *r = *kindsEntry("x").Needs.Recipe },
		"lookups": func(r *config.TokenRecipe) { r.Lookups = kindsEntry("x").Needs.Recipe.Lookups },
		"warnings": func(r *config.TokenRecipe) {
			r.Warnings = []config.RecipeWarning{{Prefix: "sntrys_", Warning: "An organization token."}}
		},
		"a value hint": func(r *config.TokenRecipe) { r.Value.Hint = "a hint" },
		"a field hint": func(r *config.TokenRecipe) { r.Fields[0].Hint = "a hint" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			e := recipeEntry("gx")
			r := *e.Needs.Recipe
			r.Fields = append([]config.RecipeField(nil), r.Fields...)
			mutate(&r)
			e.Needs.Recipe = &r
			if !r.HasShippedOnly() {
				t.Fatalf("the case does not use a shipped-only key")
			}
			err := e.Validate()
			if err == nil || !strings.Contains(err.Error(), "shipped") {
				t.Fatalf("added entry Validate = %v, want a refusal that says shipped only", err)
			}
		})
	}
	// An added entry with a plain recipe is still accepted.
	if err := recipeEntry("gx").Validate(); err != nil {
		t.Errorf("a plain recipe on an added entry: %v", err)
	}
}

func TestFormatVersionStaysSeven(t *testing.T) {
	if FormatVersion != 7 {
		t.Fatalf("FormatVersion = %d, want 7 (the new recipe keys are shipped-only and live in code)", FormatVersion)
	}
}

func TestLeaveOutValidation(t *testing.T) {
	with := func(lo ...KindLeaveOut) Entry {
		e := kindsEntry("atl")
		e.Needs.LeaveOut = lo
		return e
	}
	ok := KindLeaveOut{Kind: "confluence-scoped", Reason: "The atlassian server does not serve a Confluence-only token."}
	if err := with(ok).Validate(); err != nil {
		t.Fatalf("a valid leave-out: %v", err)
	}
	// It survives a round trip through JSON under its key.
	b, err := json.Marshal(with(ok).Needs)
	if err != nil || !strings.Contains(string(b), `"leave_out":[{"kind":"confluence-scoped"`) {
		t.Errorf("Needs JSON = %s (%v), want a leave_out key", b, err)
	}
	if b, _ := json.Marshal(kindsEntry("atl").Needs); strings.Contains(string(b), "leave_out") {
		t.Errorf("an empty leave-out is written: %s", b)
	}

	bad := map[string]Entry{
		"the first (default) kind": with(KindLeaveOut{Kind: "classic", Reason: "x"}),
		"a kind the recipe lacks":  with(KindLeaveOut{Kind: "nope", Reason: "x"}),
		"an empty kind":            with(KindLeaveOut{Kind: "", Reason: "x"}),
		"an empty reason":          with(KindLeaveOut{Kind: "confluence-scoped"}),
		"a 201-character reason":   with(KindLeaveOut{Kind: "confluence-scoped", Reason: strings.Repeat("a", 201)}),
		"a control character":      with(KindLeaveOut{Kind: "confluence-scoped", Reason: "line\nbreak"}),
		"the same kind twice":      with(ok, ok),
	}
	for name, e := range bad {
		if err := e.Validate(); err == nil {
			t.Errorf("%s: Validate = nil, want a refusal", name)
		}
	}
	if err := with(KindLeaveOut{Kind: "confluence-scoped", Reason: strings.Repeat("a", 200)}).Validate(); err != nil {
		t.Errorf("a 200-character reason: %v", err)
	}

	// Never on an added entry, whatever the recipe.
	added := with(ok)
	added.Origin = OriginAdded
	if err := added.Validate(); err == nil {
		t.Error("a leave-out on an added entry was accepted")
	}
	// Not without a recipe with kinds to name.
	none := mcpEntry("plain")
	none.Origin = OriginShipped
	none.Needs.LeaveOut = []KindLeaveOut{ok}
	if err := none.Validate(); err == nil {
		t.Error("a leave-out on an entry with no recipe was accepted")
	}
	noKinds := recipeEntry("gx")
	noKinds.Origin = OriginShipped
	noKinds.Needs.LeaveOut = []KindLeaveOut{ok}
	if err := noKinds.Validate(); err == nil {
		t.Error("a leave-out on a recipe with no kinds was accepted")
	}
}

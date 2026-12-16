package library

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
			for _, c := range f.Config {
				if c.Suffix != "" {
					used["suffix"] = true
				}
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
	for _, k := range []string{"plain", "hosts", "needs", "option hosts", "suffix", "email"} {
		if !used[k] {
			t.Errorf("no shipped recipe uses %s", k)
		}
	}
}

func recipeEntry(name string) Entry {
	e := mcpEntry(name)
	r := ShippedRecipes()["grafana"].Recipe
	e.Needs = Needs{Provider: "gx", ProviderLabel: "GX", Recipe: &r}
	return e
}

func TestStoreFormatV3(t *testing.T) {
	if FormatVersion != 4 {
		t.Fatalf("FormatVersion = %d, want 4", FormatVersion)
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

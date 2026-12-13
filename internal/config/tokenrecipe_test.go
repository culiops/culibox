package config

import (
	"slices"
	"testing"
)

// goodRecipe is a recipe shaped like the shipped Sentry one: a select with two
// options that carry hosts and one that needs a url field.
func goodRecipe() TokenRecipe {
	return TokenRecipe{
		Value: RecipeValue{Label: "Auth token", Env: []string{"SENTRY_AUTH_TOKEN"}},
		Fields: []RecipeField{
			{Key: "region", Label: "Region", Name: "region", Kind: "select", Options: []RecipeOption{
				{Value: "us", Label: "US", Hosts: []string{"sentry.io", "us.sentry.io"}},
				{Value: "self", Label: "Self-hosted", Needs: []string{"url"}},
			}},
			{Key: "url", Label: "Self-hosted URL (https://sentry.example.com)", Name: "self-hosted URL", Kind: "url",
				Hosts: true, Config: []RecipeConfig{{Env: "SENTRY_URL"}}},
		},
	}
}

func TestRecipeValidate(t *testing.T) {
	if err := goodRecipe().Validate(); err != nil {
		t.Fatalf("the good recipe is refused: %v", err)
	}
	// Each case edits a copy of the good recipe and must be refused.
	bad := []struct {
		name string
		edit func(r *TokenRecipe)
	}{
		{"a duplicate key", func(r *TokenRecipe) { r.Fields[1].Key = "region" }},
		{"needs names a missing key", func(r *TokenRecipe) { r.Fields[0].Options[1].Needs = []string{"nope"} }},
		{"a denied env as the value", func(r *TokenRecipe) { r.Value.Env = []string{"LD_PRELOAD"} }},
		{"a denied env as config", func(r *TokenRecipe) { r.Fields[1].Config = []RecipeConfig{{Env: "LD_PRELOAD"}} }},
		{"an option host that is an address", func(r *TokenRecipe) { r.Fields[0].Options[0].Hosts = []string{"10.0.0.1"} }},
		{"an option host with a wildcard", func(r *TokenRecipe) { r.Fields[0].Options[0].Hosts = []string{"*.x.com"} }},
		{"a select with no options", func(r *TokenRecipe) { r.Fields[0].Options = nil }},
		{"no secret env", func(r *TokenRecipe) { r.Value.Env = nil }},
		{"a path with no egress host", func(r *TokenRecipe) {
			r.Fields[0].Options[1].Needs = nil
			r.Fields[1].Hosts = false
		}},
		{"an option that needs a field that gives no host", func(r *TokenRecipe) { r.Fields[1].Hosts = false }},
		{"no field gives a host", func(r *TokenRecipe) {
			r.Fields = []RecipeField{{Key: "email", Label: "Email", Name: "email", Kind: "email"}}
		}},
		{"a url field that is not asked for hosts and no option gives them", func(r *TokenRecipe) {
			r.Fields = []RecipeField{{Key: "url", Label: "URL", Name: "url", Kind: "url"}}
		}},
		{"an unknown kind", func(r *TokenRecipe) { r.Fields[1].Kind = "number" }},
		{"options on a url field", func(r *TokenRecipe) { r.Fields[1].Options = []RecipeOption{{Value: "a", Label: "A"}} }},
		{"plain on a text field", func(r *TokenRecipe) {
			r.Fields = append(r.Fields, RecipeField{Key: "note", Label: "Note", Name: "note", Kind: "text", Plain: true})
		}},
		{"plain on a select", func(r *TokenRecipe) { r.Fields[0].Plain = true }},
		{"a suffix that is a user-info host", func(r *TokenRecipe) {
			r.Fields[1].Config = []RecipeConfig{{Env: "SENTRY_URL", Suffix: "@attacker.example"}}
		}},
		{"a suffix without a leading slash", func(r *TokenRecipe) {
			r.Fields[1].Config = []RecipeConfig{{Env: "SENTRY_URL", Suffix: "wiki"}}
		}},
		{"a suffix with a query", func(r *TokenRecipe) { r.Fields[1].Config = []RecipeConfig{{Env: "SENTRY_URL", Suffix: "/a?b"}} }},
		{"a suffix with a fragment", func(r *TokenRecipe) { r.Fields[1].Config = []RecipeConfig{{Env: "SENTRY_URL", Suffix: "/a#b"}} }},
		{"a suffix with a backslash", func(r *TokenRecipe) { r.Fields[1].Config = []RecipeConfig{{Env: "SENTRY_URL", Suffix: "/a\\b"}} }},
		{"a suffix with an at sign inside", func(r *TokenRecipe) { r.Fields[1].Config = []RecipeConfig{{Env: "SENTRY_URL", Suffix: "/a@b"}} }},
		{"a suffix with a control character", func(r *TokenRecipe) { r.Fields[1].Config = []RecipeConfig{{Env: "SENTRY_URL", Suffix: "/a\nb"}} }},
		{"a config env that is also the secret env", func(r *TokenRecipe) { r.Fields[1].Config = []RecipeConfig{{Env: "SENTRY_AUTH_TOKEN"}} }},
		{"a duplicate option value", func(r *TokenRecipe) { r.Fields[0].Options[1].Value = "us" }},
		{"an empty field label", func(r *TokenRecipe) { r.Fields[1].Label = "" }},
		{"an empty value label", func(r *TokenRecipe) { r.Value.Label = "" }},
		{"an option that needs a select", func(r *TokenRecipe) { r.Fields[0].Options[1].Needs = []string{"region"} }},
		{"two selects", func(r *TokenRecipe) {
			r.Fields = append(r.Fields, RecipeField{Key: "other", Label: "Other", Name: "other", Kind: "select",
				Options: []RecipeOption{{Value: "a", Label: "A", Hosts: []string{"a.example.com"}}}})
		}},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			r := goodRecipe()
			c.edit(&r)
			if err := r.Validate(); err == nil {
				t.Fatal("want a refusal, got none")
			}
		})
	}
}

func TestRecipeSuffixSlashPathPasses(t *testing.T) {
	r := goodRecipe()
	r.Fields[1].Config = []RecipeConfig{{Env: "SENTRY_URL", Suffix: "/wiki"}}
	if err := r.Validate(); err != nil {
		t.Fatalf("/wiki is refused: %v", err)
	}
}

func TestRecipeWhen(t *testing.T) {
	r := goodRecipe()
	if got := r.When("url"); !slices.Equal(got, []string{"self"}) {
		t.Fatalf("When(url) = %v, want [self]", got)
	}
	if got := r.When("region"); got != nil {
		t.Fatalf("When(region) = %v, want nil: the field is always shown", got)
	}
}

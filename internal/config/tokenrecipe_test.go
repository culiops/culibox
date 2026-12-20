package config

import (
	"reflect"
	"slices"
	"strings"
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

func tx(s string) RecipePart { return RecipePart{Text: s} }
func fl(s string) RecipePart { return RecipePart{Field: s} }
func lk(s string) RecipePart { return RecipePart{Lookup: s} }

// kindsRecipe is the spec 5.2 Atlassian shape: classic and two scoped kinds,
// one cloud id lookup, prefix warnings and hints.
func kindsRecipe() TokenRecipe {
	const gw = "https://api.atlassian.com/ex/"
	return TokenRecipe{
		Value: RecipeValue{Label: "API token", Env: []string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"}, Hint: "Read scopes: read:jira-work"},
		Fields: []RecipeField{
			{Key: "url", Label: "Site address", Name: "site address", Kind: "url", Plain: true,
				Config: []RecipeConfig{{Env: "ATLASSIAN_SITE_URL"}}},
			{Key: "email", Label: "Email", Name: "email", Kind: "email", Hint: "The Atlassian account email"},
		},
		Kinds: []RecipeKind{
			{ID: "classic", Label: "Classic", Env: []string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"},
				Config: []RecipeKindConfig{
					{Env: "JIRA_URL", Parts: []RecipePart{fl("url")}},
					{Env: "CONFLUENCE_URL", Parts: []RecipePart{fl("url"), tx("/wiki")}},
					{Env: "JIRA_USERNAME", Parts: []RecipePart{fl("email")}},
					{Env: "CONFLUENCE_USERNAME", Parts: []RecipePart{fl("email")}},
				},
				FieldHosts: []string{"url"},
				Probes: []RecipeProbe{
					{URL: []RecipePart{fl("url"), tx("/rest/api/2/myself")}, User: "email"},
					{URL: []RecipePart{fl("url"), tx("/wiki/rest/api/user/current")}, User: "email"},
				}},
			{ID: "jira-scoped", Label: "Jira scoped", Env: []string{"JIRA_API_TOKEN"},
				Config: []RecipeKindConfig{
					{Env: "JIRA_URL", Parts: []RecipePart{tx(gw + "jira/"), lk("cloud_id")}},
					{Env: "JIRA_USERNAME", Parts: []RecipePart{fl("email")}},
				},
				Hosts:  []string{"api.atlassian.com"},
				Probes: []RecipeProbe{{URL: []RecipePart{tx(gw + "jira/"), lk("cloud_id"), tx("/rest/api/2/myself")}, User: "email"}},
				Scopes: "read:jira-work, read:jira-user"},
			{ID: "confluence-scoped", Label: "Confluence scoped", Env: []string{"CONFLUENCE_API_TOKEN"},
				Config: []RecipeKindConfig{
					{Env: "CONFLUENCE_URL", Parts: []RecipePart{tx(gw + "confluence/"), lk("cloud_id"), tx("/wiki")}},
					{Env: "CONFLUENCE_USERNAME", Parts: []RecipePart{fl("email")}},
				},
				Hosts:  []string{"api.atlassian.com"},
				Probes: []RecipeProbe{{URL: []RecipePart{tx(gw + "confluence/"), lk("cloud_id"), tx("/wiki/api/v2/pages?limit=1")}, User: "email"}}},
		},
		Lookups: []RecipeLookup{{Key: "cloud_id", Label: "Cloud ID", Field: "url", Path: "/_edge/tenant_info", JSON: "cloudId",
			Match: `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`, HostSuffixes: []string{".atlassian.net"}}},
		Warnings: []RecipeWarning{{Prefix: "sntrys_", Warning: "This is an organization token."}},
	}
}

func TestRecipeKindsValid(t *testing.T) {
	if err := kindsRecipe().Validate(); err != nil {
		t.Fatalf("the Atlassian shape is refused: %v", err)
	}
}

func TestRecipeKindsRefusals(t *testing.T) {
	long := strings.Repeat("x", maxRecipeText+1)
	bad := []struct {
		name string
		edit func(r *TokenRecipe)
	}{
		{"one kind only", func(r *TokenRecipe) { r.Kinds = r.Kinds[:1] }},
		{"five kinds", func(r *TokenRecipe) {
			for _, id := range []string{"a", "b"} {
				k := r.Kinds[0]
				k.ID = id
				r.Kinds = append(r.Kinds, k)
			}
		}},
		{"a duplicate kind id", func(r *TokenRecipe) { r.Kinds[1].ID = "classic" }},
		{"a kind id that is not a key", func(r *TokenRecipe) { r.Kinds[1].ID = "Jira Scoped" }},
		{"the kind id detect", func(r *TokenRecipe) { r.Kinds[1].ID = "detect" }},
		{"a select field next to kinds", func(r *TokenRecipe) {
			r.Fields = append(r.Fields, RecipeField{Key: "region", Label: "Region", Name: "region", Kind: "select",
				Options: []RecipeOption{{Value: "a", Label: "A", Hosts: []string{"a.example.com"}}}})
		}},
		{"a url field that sets hosts", func(r *TokenRecipe) { r.Fields[0].Hosts = true }},
		{"a field keyed kind", func(r *TokenRecipe) { r.Fields[1].Key = "kind" }},
		{"a kind with no label", func(r *TokenRecipe) { r.Kinds[1].Label = "" }},
		{"a kind with no env", func(r *TokenRecipe) { r.Kinds[1].Env = nil }},
		{"a kind env outside the value's", func(r *TokenRecipe) { r.Kinds[1].Env = []string{"OTHER_TOKEN"} }},
		{"a kind env listed twice", func(r *TokenRecipe) { r.Kinds[1].Env = []string{"JIRA_API_TOKEN", "JIRA_API_TOKEN"} }},
		{"a kind config env set twice", func(r *TokenRecipe) {
			r.Kinds[1].Config = append(r.Kinds[1].Config, RecipeKindConfig{Env: "JIRA_URL", Parts: []RecipePart{tx("https://x.example.com")}})
		}},
		{"a kind config env that is the secret", func(r *TokenRecipe) { r.Kinds[1].Config[0].Env = "JIRA_API_TOKEN" }},
		{"a kind config env that is denied", func(r *TokenRecipe) { r.Kinds[1].Config[0].Env = "LD_PRELOAD" }},
		{"a kind config env also set by a field", func(r *TokenRecipe) { r.Kinds[1].Config[0].Env = "ATLASSIAN_SITE_URL" }},
		{"a kind config row with no parts", func(r *TokenRecipe) { r.Kinds[1].Config[0].Parts = nil }},
		{"a part with nothing set", func(r *TokenRecipe) { r.Kinds[1].Config[0].Parts = []RecipePart{{}} }},
		{"a part with two things set", func(r *TokenRecipe) { r.Kinds[1].Config[0].Parts = []RecipePart{{Text: "a", Field: "url"}} }},
		{"a part naming a missing field", func(r *TokenRecipe) { r.Kinds[1].Config[1].Parts = []RecipePart{fl("nope")} }},
		{"a part naming a missing lookup", func(r *TokenRecipe) { r.Kinds[1].Config[0].Parts[1] = lk("nope") }},
		{"a text part too long", func(r *TokenRecipe) { r.Kinds[1].Config[0].Parts[0] = tx(long) }},
		{"a text part with an at sign", func(r *TokenRecipe) { r.Kinds[1].Config[0].Parts[0] = tx("https://a@b") }},
		{"a text part with a hash", func(r *TokenRecipe) { r.Kinds[1].Config[0].Parts[0] = tx("https://a/#b") }},
		{"a text part with a backslash", func(r *TokenRecipe) { r.Kinds[1].Config[0].Parts[0] = tx(`https://a\b`) }},
		{"a text part with a control character", func(r *TokenRecipe) { r.Kinds[1].Config[0].Parts[0] = tx("https://a\nb") }},
		{"a config part with a query", func(r *TokenRecipe) { r.Kinds[2].Config[0].Parts[2] = tx("/wiki?x=1") }},
		{"a non-last probe part with a query", func(r *TokenRecipe) { r.Kinds[2].Probes[0].URL[0] = tx("https://api.atlassian.com/ex/confluence/?a=1") }},
		{"a last probe part with an at sign", func(r *TokenRecipe) { r.Kinds[2].Probes[0].URL[2] = tx("/wiki/a@b?limit=1") }},
		{"a last probe part with a hash", func(r *TokenRecipe) { r.Kinds[2].Probes[0].URL[2] = tx("/wiki#x") }},
		{"a kind that opens no host", func(r *TokenRecipe) { r.Kinds[1].Hosts = nil }},
		{"a kind host that is an address", func(r *TokenRecipe) { r.Kinds[1].Hosts = []string{"10.0.0.1"} }},
		{"a kind host with a wildcard", func(r *TokenRecipe) { r.Kinds[1].Hosts = []string{"*.atlassian.com"} }},
		{"a kind field host that is not a field", func(r *TokenRecipe) { r.Kinds[0].FieldHosts = []string{"nope"} }},
		{"a kind field host that is not a url field", func(r *TokenRecipe) { r.Kinds[0].FieldHosts = []string{"email"} }},
		{"a probe url that starts with plain http", func(r *TokenRecipe) { r.Kinds[1].Probes[0].URL[0] = tx("http://api.atlassian.com/ex/jira/") }},
		{"a probe url that starts with a lookup", func(r *TokenRecipe) { r.Kinds[1].Probes[0].URL = []RecipePart{lk("cloud_id"), tx("/x")} }},
		{"a probe url that starts with a non-url field", func(r *TokenRecipe) { r.Kinds[0].Probes[0].URL[0] = fl("email") }},
		{"a probe with no url", func(r *TokenRecipe) { r.Kinds[1].Probes[0].URL = nil }},
		{"a probe user that is not a field", func(r *TokenRecipe) { r.Kinds[1].Probes[0].User = "nope" }},
		{"a probe user that is a url field", func(r *TokenRecipe) { r.Kinds[1].Probes[0].User = "url" }},
		{"five probes", func(r *TokenRecipe) {
			for range 4 {
				r.Kinds[0].Probes = append(r.Kinds[0].Probes, r.Kinds[0].Probes[0])
			}
		}},
		{"three lookups", func(r *TokenRecipe) {
			for _, k := range []string{"a", "b"} {
				l := r.Lookups[0]
				l.Key = k
				r.Lookups = append(r.Lookups, l)
			}
		}},
		{"a lookup key that is a field key", func(r *TokenRecipe) {
			r.Lookups = append(r.Lookups, RecipeLookup{Key: "email", Label: "L", Field: "url", Path: "/p", JSON: "j", Match: "^a$", HostSuffixes: []string{".example.com"}})
		}},
		{"a lookup key that is kind", func(r *TokenRecipe) {
			r.Lookups = append(r.Lookups, RecipeLookup{Key: "kind", Label: "L", Field: "url", Path: "/p", JSON: "j", Match: "^a$", HostSuffixes: []string{".example.com"}})
		}},
		{"a lookup key that is not a key", func(r *TokenRecipe) {
			r.Lookups = append(r.Lookups, RecipeLookup{Key: "Cloud-ID", Label: "L", Field: "url", Path: "/p", JSON: "j", Match: "^a$", HostSuffixes: []string{".example.com"}})
		}},
		{"a duplicate lookup key", func(r *TokenRecipe) { r.Lookups = append(r.Lookups, r.Lookups[0]) }},
		{"a lookup on a field that is not a url field", func(r *TokenRecipe) { r.Lookups[0].Field = "email" }},
		{"a lookup path without a slash", func(r *TokenRecipe) { r.Lookups[0].Path = "_edge" }},
		{"a lookup path with a query", func(r *TokenRecipe) { r.Lookups[0].Path = "/a?b" }},
		{"a lookup path with a fragment", func(r *TokenRecipe) { r.Lookups[0].Path = "/a#b" }},
		{"a lookup path with an at sign", func(r *TokenRecipe) { r.Lookups[0].Path = "/a@b" }},
		{"a lookup path with a backslash", func(r *TokenRecipe) { r.Lookups[0].Path = `/a\b` }},
		{"a lookup with no json key", func(r *TokenRecipe) { r.Lookups[0].JSON = "" }},
		{"a lookup match that does not compile", func(r *TokenRecipe) { r.Lookups[0].Match = "^[a-$" }},
		{"a lookup match not anchored at the start", func(r *TokenRecipe) { r.Lookups[0].Match = "[0-9a-f]+$" }},
		{"a lookup match not anchored at the end", func(r *TokenRecipe) { r.Lookups[0].Match = "^[0-9a-f]+" }},
		{"a lookup with no host suffix", func(r *TokenRecipe) { r.Lookups[0].HostSuffixes = nil }},
		{"a lookup host suffix without a dot", func(r *TokenRecipe) { r.Lookups[0].HostSuffixes = []string{"atlassian.net"} }},
		{"nine warnings", func(r *TokenRecipe) {
			for range 8 {
				r.Warnings = append(r.Warnings, r.Warnings[0])
			}
		}},
		{"a warning prefix too short", func(r *TokenRecipe) { r.Warnings[0].Prefix = "ab" }},
		{"a warning prefix too long", func(r *TokenRecipe) { r.Warnings[0].Prefix = strings.Repeat("a", 33) }},
		{"a warning text too long", func(r *TokenRecipe) { r.Warnings[0].Warning = long }},
		{"a warning with no text", func(r *TokenRecipe) { r.Warnings[0].Warning = "" }},
		{"a value hint too long", func(r *TokenRecipe) { r.Value.Hint = long }},
		{"a field hint too long", func(r *TokenRecipe) { r.Fields[1].Hint = long }},
		{"a scopes line too long", func(r *TokenRecipe) { r.Kinds[1].Scopes = long }},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			r := kindsRecipe().Clone()
			c.edit(&r)
			if err := r.Validate(); err == nil {
				t.Fatal("want a refusal, got none")
			}
		})
	}
}

// A probe's last part may carry a fixed query suffix; no other text part may.
func TestRecipeProbeQuerySuffix(t *testing.T) {
	r := kindsRecipe()
	if got := r.Kinds[2].Probes[0].URL; !strings.Contains(got[len(got)-1].Text, "?limit=1") {
		t.Fatalf("the confluence probe lost its query suffix: %v", got)
	}
	if err := r.Validate(); err != nil {
		t.Fatalf("a last probe part with a query is refused: %v", err)
	}
	// The same text as a config row part is refused.
	r.Kinds[2].Config[0].Parts[2] = tx("/wiki/api/v2/pages?limit=1")
	if err := r.Validate(); err == nil {
		t.Fatal("a config part with a query is accepted")
	}
}

func TestRecipeCloneKinds(t *testing.T) {
	orig := kindsRecipe()
	c := orig.Clone()
	c.Value.Env[0] = "CHANGED"
	c.Kinds[0].ID = "changed"
	c.Kinds[0].Env[0] = "CHANGED"
	c.Kinds[0].Config[0].Env = "CHANGED"
	c.Kinds[0].Config[1].Parts[1].Text = "changed"
	c.Kinds[0].FieldHosts[0] = "changed"
	c.Kinds[0].Probes[0].URL[1].Text = "changed"
	c.Kinds[1].Hosts[0] = "changed"
	c.Lookups[0].Key = "changed"
	c.Lookups[0].HostSuffixes[0] = ".changed"
	c.Warnings[0].Prefix = "changed"
	if !reflect.DeepEqual(orig, kindsRecipe()) {
		t.Fatal("mutating the clone changed the original")
	}
	if !reflect.DeepEqual(orig.Clone(), orig) {
		t.Fatal("a clone differs from its original")
	}
}

func TestRecipeKindDefault(t *testing.T) {
	r := kindsRecipe()
	k, ok := r.Kind("")
	if !ok || k.ID != "classic" {
		t.Fatalf("Kind(\"\") = %q, %v; want classic, true", k.ID, ok)
	}
	if k, ok := r.Kind("jira-scoped"); !ok || k.ID != "jira-scoped" {
		t.Fatalf("Kind(jira-scoped) = %q, %v", k.ID, ok)
	}
	if _, ok := r.Kind("nope"); ok {
		t.Fatal("Kind(nope) found a kind")
	}
	if _, ok := goodRecipe().Kind(""); ok {
		t.Fatal("a recipe with no kinds has a default kind")
	}
	if got, want := r.KindEnvs(), []string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"}; !slices.Equal(got, want) {
		t.Fatalf("KindEnvs = %v, want %v", got, want)
	}
}

func TestRecipeHasShippedOnly(t *testing.T) {
	if goodRecipe().HasShippedOnly() {
		t.Fatal("a plain recipe reports shipped-only keys")
	}
	for name, edit := range map[string]func(r *TokenRecipe){
		"kinds":      func(r *TokenRecipe) { r.Kinds = []RecipeKind{{ID: "a"}} },
		"lookups":    func(r *TokenRecipe) { r.Lookups = []RecipeLookup{{Key: "a"}} },
		"warnings":   func(r *TokenRecipe) { r.Warnings = []RecipeWarning{{Prefix: "abc"}} },
		"value hint": func(r *TokenRecipe) { r.Value.Hint = "h" },
		"field hint": func(r *TokenRecipe) { r.Fields[0].Hint = "h" },
	} {
		r := goodRecipe()
		edit(&r)
		if !r.HasShippedOnly() {
			t.Errorf("%s: not reported", name)
		}
	}
}

func TestRecipeLookupAccepts(t *testing.T) {
	l := RecipeLookup{Match: "[0-9a-f]{4}"}
	for v, want := range map[string]bool{"0a1f": true, "  0a1f\n": true, "0a1f/..": false, "../0a1f": false, "0A1F": false, "": false, "0a1f0a1f": false} {
		if got := l.Accepts(v); got != want {
			t.Errorf("Accepts(%q) = %v, want %v", v, got, want)
		}
	}
	// An alternation cannot escape the anchors.
	alt := RecipeLookup{Match: "aa|bb"}
	if alt.Accepts("aa/../x") || alt.Accepts("x/bb") || !alt.Accepts("bb") {
		t.Error("alternation escaped the anchors")
	}
	if (RecipeLookup{Match: "("}).Accepts("x") {
		t.Error("an invalid pattern accepted a value")
	}
}

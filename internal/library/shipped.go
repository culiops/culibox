package library

import "github.com/culiops/culibox/internal/config"

// The shipped table: the MCP servers the box image carries. It is a literal
// table, like internal/credtemplates/catalog.go, and it is pinned to the image:
// each Version.Label equals the Dockerfile ARG named in shippedVersionArgs, so a
// Dockerfile bump fails TestLibraryShippedVersionsMatchTheImage
// (docker/culibox/boximage_test.go) until this table follows.
//
// Sentry needs no host mapping: sentry-mcp reads SENTRY_ACCESS_TOKEN for the
// token and SENTRY_URL or SENTRY_HOST itself for a self-hosted address (measured
// in Task 0, design section 12 item 5). Grafana and Atlassian need no Vars:
// mcp-grafana reads GRAFANA_URL and GRAFANA_SERVICE_ACCOUNT_TOKEN, and
// mcp-atlassian reads the JIRA_* and CONFLUENCE_* variables the Atlassian token
// template sets.
//
// Grafana, Sentry and Atlassian carry their token recipe (#448): how a token for
// them is made, as data. The Credentials tiles of the same names are built from
// these recipes by credtemplates.BuildRecipe, and a golden test
// (credtemplates/golden_test.go) holds that they make the tokens the Go
// builders made before. The Sentry Vars row stays, so a token made before the
// recipe (SENTRY_ACCESS_TOKEN) keeps matching.
//
// Docs checked per recipe (checked 2026-10-20, as in the catalog they came from):
// sentry https://docs.sentry.io/cli/configuration/ and https://docs.sentry.io/api/;
// grafana https://github.com/grafana/mcp-grafana; atlassian mcp-atlassian 0.23.1
// (JIRA_* and CONFLUENCE_*, measured in Library 1a Task 0).
var shipped = []Entry{
	{
		Name: "grafana", Kind: KindMCP, Origin: OriginShipped,
		Description: "Dashboards, metrics and logs from your Grafana",
		Source:      Source{Type: "image", Command: "mcp-grafana"},
		Needs: Needs{Provider: "grafana", ProviderLabel: "Grafana", Recipe: &config.TokenRecipe{
			Value: config.RecipeValue{Label: "Service account token", Env: []string{"GRAFANA_SERVICE_ACCOUNT_TOKEN"}},
			Fields: []config.RecipeField{
				{Key: "url", Label: "Stack URL (https://<stack>.grafana.net)", Name: "stack URL", Kind: config.RecipeURL,
					Hosts: true, Config: []config.RecipeConfig{{Env: "GRAFANA_URL"}}},
			}}},
		Version: Version{Label: "2.3.0"},
	},
	{
		Name: "sentry", Kind: KindMCP, Origin: OriginShipped,
		Description: "Errors and issues from Sentry",
		Source:      Source{Type: "image", Command: "sentry-mcp"},
		Needs: Needs{Provider: "sentry", ProviderLabel: "Sentry",
			Vars: []VarMap{{Want: "SENTRY_ACCESS_TOKEN", From: []string{"SENTRY_ACCESS_TOKEN", "SENTRY_AUTH_TOKEN"}}},
			Recipe: &config.TokenRecipe{
				Value: config.RecipeValue{Label: "Auth token", Env: []string{"SENTRY_AUTH_TOKEN"}},
				Fields: []config.RecipeField{
					{Key: "region", Label: "Region", Name: "region", Kind: config.RecipeSelect, Options: []config.RecipeOption{
						{Value: "us", Label: "US (us.sentry.io)", Hosts: []string{"sentry.io", "us.sentry.io"}},
						{Value: "eu", Label: "EU (de.sentry.io)", Hosts: []string{"sentry.io", "de.sentry.io"}},
						{Value: "self", Label: "Self-hosted", Needs: []string{"url"}},
					}},
					{Key: "url", Label: "Self-hosted URL (https://sentry.example.com)", Name: "self-hosted URL", Kind: config.RecipeURL,
						Hosts: true, Config: []config.RecipeConfig{{Env: "SENTRY_URL"}}},
				}}},
		Version: Version{Label: "0.49.0"},
	},
	{
		Name: "atlassian", Kind: KindMCP, Origin: OriginShipped,
		Description: "Jira issues and Confluence pages",
		Source:      Source{Type: "image", Command: "mcp-atlassian"},
		Needs: Needs{Provider: "atlassian", ProviderLabel: "Atlassian", Recipe: &config.TokenRecipe{
			Value: config.RecipeValue{Label: "API token", Env: []string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"}},
			Fields: []config.RecipeField{
				{Key: "url", Label: "Site address (https://your-site.atlassian.net)", Name: "site address", Kind: config.RecipeURL,
					Plain: true, Hosts: true, Config: []config.RecipeConfig{{Env: "JIRA_URL"}, {Env: "CONFLUENCE_URL", Suffix: "/wiki"}}},
				{Key: "email", Label: "Email", Name: "email", Kind: config.RecipeEmail,
					Config: []config.RecipeConfig{{Env: "JIRA_USERNAME"}, {Env: "CONFLUENCE_USERNAME"}}},
			}}},
		Version: Version{Label: "0.23.1"},
	},
	{
		Name: "playwright", Kind: KindMCP, Origin: OriginShipped,
		Description: "A browser the agent can drive",
		Source:      Source{Type: "image"},
		EveryBox:    true,
		Version:     Version{Label: "0.0.83"},
	},
}

// Shipped returns a deep copy of the shipped entries, in the order grafana,
// sentry, atlassian, playwright.
func Shipped() []Entry {
	out := make([]Entry, len(shipped))
	for i, e := range shipped {
		out[i] = e.clone()
	}
	return out
}

// ShippedRecipe is what BuildRecipe needs of a shipped entry: its provider, the
// provider's label, and the recipe.
type ShippedRecipe struct {
	Provider, Label string
	Recipe          config.TokenRecipe
}

// ShippedRecipes returns the token recipes of the shipped entries, by entry
// name (grafana, sentry, atlassian). The caller may modify the result.
func ShippedRecipes() map[string]ShippedRecipe {
	out := map[string]ShippedRecipe{}
	for _, e := range shipped {
		if e.Needs.Recipe != nil {
			out[e.Name] = ShippedRecipe{Provider: e.Needs.Provider, Label: e.Needs.ProviderLabel, Recipe: e.Needs.Recipe.Clone()}
		}
	}
	return out
}

// ShippedVersionArgs maps each shipped entry name to the Dockerfile ARG that
// pins its version.
func ShippedVersionArgs() map[string]string {
	return map[string]string{
		"grafana":    "GRAFANA_MCP_VERSION",
		"sentry":     "SENTRY_MCP_VERSION",
		"atlassian":  "MCP_ATLASSIAN_VERSION",
		"playwright": "PLAYWRIGHT_MCP_VERSION",
	}
}

// ShippedCommands lists the programs of the shipped servers that a box probe
// looks for (playwright is launched through npx and has none).
func ShippedCommands() []string {
	return []string{"mcp-grafana", "sentry-mcp", "mcp-atlassian"}
}

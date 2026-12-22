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
//
// Docs checked 2026-12-19 (#460, token kinds and prefix warnings; the Atlassian
// kinds and scopes are the design's §5.2 table, the warnings §5.4):
//   - sentry token prefixes (sntryu_ personal, sntrys_ organization):
//     https://docs.sentry.io/security-legal-pii/security/token-formats/
//   - an organization token has the one scope org:ci:
//     https://docs.sentry.io/api/organizations/create-an-org-auth-token/
//   - the scopes sentry-mcp needs of a User Auth Token (org:read, project:read,
//     project:write, team:read, team:write, event:write): its README, read with
//     gh api repos/getsentry/sentry-mcp/contents/README.md
//   - grafana Cloud access policy tokens start with glc_:
//     https://grafana.com/docs/grafana-cloud/developer-resources/api-reference/cloud-api/
//   - grafana service account tokens start with glsa_:
//     https://grafana.com/blog/new-in-grafana-9-1-service-accounts-are-now-ga/
//   - atlassian: the scoped token gateway https://api.atlassian.com/ex/jira/<cloudId>
//     and /ex/confluence/<cloudId>, the cloud ID at https://<site>/_edge/tenant_info,
//     and the scopes read:jira-work, read:jira-user, search:confluence and
//     read:page:confluence, as the design's §5.2 records them.
var shipped = []Entry{
	{
		Name: "grafana", Kind: KindMCP, Origin: OriginShipped,
		Description: "Dashboards, metrics and logs from your Grafana",
		Source:      Source{Type: "image", Command: "mcp-grafana"},
		Needs: Needs{Provider: "grafana", ProviderLabel: "Grafana", Recipe: &config.TokenRecipe{
			Value: config.RecipeValue{Label: "Service account token", Env: []string{"GRAFANA_SERVICE_ACCOUNT_TOKEN"},
				Hint: "Service account token (glsa_…), Viewer role is enough to read"},
			Fields: []config.RecipeField{
				{Key: "url", Label: "Stack URL (https://<stack>.grafana.net)", Name: "stack URL", Kind: config.RecipeURL,
					Hosts: true, Config: []config.RecipeConfig{{Env: "GRAFANA_URL"}}},
			},
			Warnings: []config.RecipeWarning{{Prefix: "glc_",
				Warning: "This is a Grafana Cloud access policy token. The Grafana server needs a service account token (starts with glsa_)."}},
		}},
		Version: Version{Label: "2.3.0"},
	},
	{
		Name: "sentry", Kind: KindMCP, Origin: OriginShipped,
		Description: "Errors and issues from Sentry",
		Source:      Source{Type: "image", Command: "sentry-mcp"},
		Needs: Needs{Provider: "sentry", ProviderLabel: "Sentry",
			Vars: []VarMap{{Want: "SENTRY_ACCESS_TOKEN", From: []string{"SENTRY_ACCESS_TOKEN", "SENTRY_AUTH_TOKEN"}}},
			Recipe: &config.TokenRecipe{
				Value: config.RecipeValue{Label: "Auth token", Env: []string{"SENTRY_AUTH_TOKEN"},
					Hint: "User auth token with scopes org:read, project:read, project:write, team:read, team:write, event:write (sentry-mcp README)"},
				Fields: []config.RecipeField{
					{Key: "region", Label: "Region", Name: "region", Kind: config.RecipeSelect, Options: []config.RecipeOption{
						{Value: "us", Label: "US (us.sentry.io)", Hosts: []string{"sentry.io", "us.sentry.io"}},
						{Value: "eu", Label: "EU (de.sentry.io)", Hosts: []string{"sentry.io", "de.sentry.io"}},
						{Value: "self", Label: "Self-hosted", Needs: []string{"url"}},
					}},
					{Key: "url", Label: "Self-hosted URL (https://sentry.example.com)", Name: "self-hosted URL", Kind: config.RecipeURL,
						Hosts: true, Config: []config.RecipeConfig{{Env: "SENTRY_URL"}}},
				},
				Warnings: []config.RecipeWarning{{Prefix: "sntrys_",
					Warning: "This is an organization token: it can only do CI work (releases, source maps) and cannot read issues or events. Use a personal token or an internal integration."}},
			}},
		Version: Version{Label: "0.49.0"},
	},
	{
		Name: "atlassian", Kind: KindMCP, Origin: OriginShipped,
		Description: "Jira issues and Confluence pages",
		Source:      Source{Type: "image", Command: "mcp-atlassian"},
		Needs: Needs{Provider: "atlassian", ProviderLabel: "Atlassian", Recipe: &config.TokenRecipe{
			Value: config.RecipeValue{Label: "API token", Env: []string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"},
				Hint: "Scoped tokens are recommended. Jira: read:jira-work, read:jira-user. Confluence: search:confluence, read:page:confluence"},
			Fields: []config.RecipeField{
				{Key: "url", Label: "Site address (https://your-site.atlassian.net)", Name: "site address", Kind: config.RecipeURL,
					Plain: true, Config: []config.RecipeConfig{{Env: "ATLASSIAN_SITE_URL"}}},
				{Key: "email", Label: "Email", Name: "email", Kind: config.RecipeEmail},
			},
			Lookups: []config.RecipeLookup{{Key: "cloud_id", Label: "Cloud ID (from https://<site>/_edge/tenant_info)",
				Field: "url", Path: "/_edge/tenant_info", JSON: "cloudId", Match: "^[0-9a-fA-F-]{36}$", HostSuffixes: []string{".atlassian.net"}}},
			Kinds: []config.RecipeKind{
				{ID: "classic", Label: "Classic API token", Env: []string{"JIRA_API_TOKEN", "CONFLUENCE_API_TOKEN"},
					Config: []config.RecipeKindConfig{
						{Env: "JIRA_URL", Parts: []config.RecipePart{{Field: "url"}}},
						{Env: "CONFLUENCE_URL", Parts: []config.RecipePart{{Field: "url"}, {Text: "/wiki"}}},
						{Env: "JIRA_USERNAME", Parts: []config.RecipePart{{Field: "email"}}},
						{Env: "CONFLUENCE_USERNAME", Parts: []config.RecipePart{{Field: "email"}}},
					},
					FieldHosts: []string{"url"},
					Probes: []config.RecipeProbe{
						{URL: []config.RecipePart{{Field: "url"}, {Text: "/rest/api/2/myself"}}, User: "email"},
						{URL: []config.RecipePart{{Field: "url"}, {Text: "/wiki/rest/api/user/current"}}, User: "email"},
					}},
				{ID: "jira-scoped", Label: "Scoped API token for Jira", Env: []string{"JIRA_API_TOKEN"},
					Config: []config.RecipeKindConfig{
						{Env: "JIRA_URL", Parts: []config.RecipePart{{Text: "https://api.atlassian.com/ex/jira/"}, {Lookup: "cloud_id"}}},
						{Env: "JIRA_USERNAME", Parts: []config.RecipePart{{Field: "email"}}},
					},
					Hosts: []string{"api.atlassian.com"},
					Probes: []config.RecipeProbe{
						{URL: []config.RecipePart{{Text: "https://api.atlassian.com/ex/jira/"}, {Lookup: "cloud_id"}, {Text: "/rest/api/2/myself"}}, User: "email"},
					},
					Scopes: "read:jira-work, read:jira-user"},
				{ID: "confluence-scoped", Label: "Scoped API token for Confluence", Env: []string{"CONFLUENCE_API_TOKEN"},
					Config: []config.RecipeKindConfig{
						{Env: "CONFLUENCE_URL", Parts: []config.RecipePart{{Text: "https://api.atlassian.com/ex/confluence/"}, {Lookup: "cloud_id"}, {Text: "/wiki"}}},
						{Env: "CONFLUENCE_USERNAME", Parts: []config.RecipePart{{Field: "email"}}},
					},
					Hosts: []string{"api.atlassian.com"},
					Probes: []config.RecipeProbe{
						{URL: []config.RecipePart{{Text: "https://api.atlassian.com/ex/confluence/"}, {Lookup: "cloud_id"}, {Text: "/wiki/api/v2/pages?limit=1"}}, User: "email"},
					},
					Scopes: "search:confluence, read:page:confluence"},
			}},
			LeaveOut: []KindLeaveOut{{Kind: "confluence-scoped",
				Reason: "mcp-atlassian cannot read Confluence with a scoped token; use the CLI: agentbox-env <token> -- curl …"}},
		},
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

// Shipped returns a deep copy of the shipped entries: the MCP servers in the
// order grafana, sentry, atlassian, playwright, then the tools (ShippedTools).
func Shipped() []Entry {
	out := make([]Entry, len(shipped))
	for i, e := range shipped {
		out[i] = e.clone()
	}
	return append(out, ShippedTools()...)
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

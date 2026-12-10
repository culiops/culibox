package library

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
var shipped = []Entry{
	{
		Name: "grafana", Kind: KindMCP, Origin: OriginShipped,
		Description: "Dashboards, metrics and logs from your Grafana",
		Source:      Source{Type: "image", Command: "mcp-grafana"},
		Needs:       Needs{Provider: "grafana", ProviderLabel: "Grafana"},
		Version:     Version{Label: "2.3.0"},
	},
	{
		Name: "sentry", Kind: KindMCP, Origin: OriginShipped,
		Description: "Errors and issues from Sentry",
		Source:      Source{Type: "image", Command: "sentry-mcp"},
		Needs: Needs{Provider: "sentry", ProviderLabel: "Sentry",
			Vars: []VarMap{{Want: "SENTRY_ACCESS_TOKEN", From: []string{"SENTRY_ACCESS_TOKEN", "SENTRY_AUTH_TOKEN"}}}},
		Version: Version{Label: "0.49.0"},
	},
	{
		Name: "atlassian", Kind: KindMCP, Origin: OriginShipped,
		Description: "Jira issues and Confluence pages",
		Source:      Source{Type: "image", Command: "mcp-atlassian"},
		Needs:       Needs{Provider: "atlassian", ProviderLabel: "Atlassian"},
		Version:     Version{Label: "0.23.1"},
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
		e.Source.Args = append([]string(nil), e.Source.Args...)
		if e.Source.Follows != nil {
			f := *e.Source.Follows
			e.Source.Follows = &f
		}
		e.Needs.Hosts = append([]string(nil), e.Needs.Hosts...)
		if e.Needs.Vars != nil {
			vars := make([]VarMap, len(e.Needs.Vars))
			for j, v := range e.Needs.Vars {
				v.From = append([]string(nil), v.From...)
				vars[j] = v
			}
			e.Needs.Vars = vars
		}
		out[i] = e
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

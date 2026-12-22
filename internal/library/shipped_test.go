package library

import (
	"reflect"
	"testing"
)

func TestShippedTable(t *testing.T) {
	got := Shipped()
	var names []string
	for _, e := range got {
		names = append(names, e.Name)
	}
	if want := []string{"grafana", "sentry", "atlassian", "playwright",
		"eksctl", "terragrunt", "opentofu", "sops", "gitleaks", "gcloud"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	for _, e := range got {
		if err := e.Validate(); err != nil {
			t.Errorf("%s: %v", e.Name, err)
		}
		if e.Kind == KindTool {
			continue // TestShippedToolsAreInTheList
		}
		if e.Kind != KindMCP || e.Origin != OriginShipped || e.Source.Type != "image" {
			t.Errorf("%s: kind %q origin %q source %q", e.Name, e.Kind, e.Origin, e.Source.Type)
		}
		if e.Version.Label == "" || e.Description == "" {
			t.Errorf("%s: missing version label or description", e.Name)
		}
		if e.Name == "playwright" {
			if !e.EveryBox || e.Needs.Provider != "" {
				t.Errorf("playwright: EveryBox=%v provider=%q", e.EveryBox, e.Needs.Provider)
			}
			continue
		}
		if e.EveryBox {
			t.Errorf("%s: only playwright is EveryBox", e.Name)
		}
		if e.Needs.Provider == "" || e.Needs.ProviderLabel == "" {
			t.Errorf("%s: needs a provider and a label", e.Name)
		}
	}
	byName := map[string]Entry{}
	for _, e := range got {
		byName[e.Name] = e
	}
	if g := byName["grafana"]; g.Description != "Dashboards, metrics and logs from your Grafana" ||
		g.Source.Command != "mcp-grafana" || g.Needs.Provider != "grafana" || g.Needs.ProviderLabel != "Grafana" ||
		g.Version.Label != "2.3.0" || len(g.Needs.Vars) != 0 {
		t.Errorf("grafana = %+v", g)
	}
	wantSentry := []VarMap{{Want: "SENTRY_ACCESS_TOKEN", From: []string{"SENTRY_ACCESS_TOKEN", "SENTRY_AUTH_TOKEN"}}}
	if s := byName["sentry"]; s.Description != "Errors and issues from Sentry" || s.Source.Command != "sentry-mcp" ||
		s.Needs.Provider != "sentry" || s.Needs.ProviderLabel != "Sentry" || s.Version.Label != "0.49.0" ||
		!reflect.DeepEqual(s.Needs.Vars, wantSentry) {
		t.Errorf("sentry = %+v", s)
	}
	if a := byName["atlassian"]; a.Description != "Jira issues and Confluence pages" || a.Source.Command != "mcp-atlassian" ||
		a.Needs.Provider != "atlassian" || a.Needs.ProviderLabel != "Atlassian" || a.Version.Label != "0.23.1" {
		t.Errorf("atlassian = %+v", a)
	}
	if p := byName["playwright"]; p.Description != "A browser the agent can drive" || p.Version.Label != "0.0.83" {
		t.Errorf("playwright = %+v", p)
	}

	// A copy: changing one result changes neither a second call nor the table.
	got[0].Name = "x"
	got[1].Needs.Vars[0].From[0] = "x"
	got[1].Needs.Vars[0].Want = "x"
	again := Shipped()
	if again[0].Name != "grafana" || again[1].Needs.Vars[0].From[0] != "SENTRY_ACCESS_TOKEN" || again[1].Needs.Vars[0].Want != "SENTRY_ACCESS_TOKEN" {
		t.Fatalf("Shipped() shares memory with its caller: %+v", again[:2])
	}
}

func TestShippedVersionArgsAndCommands(t *testing.T) {
	want := map[string]string{"grafana": "GRAFANA_MCP_VERSION", "sentry": "SENTRY_MCP_VERSION",
		"atlassian": "MCP_ATLASSIAN_VERSION", "playwright": "PLAYWRIGHT_MCP_VERSION"}
	if got := ShippedVersionArgs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ShippedVersionArgs = %v", got)
	}
	cmds := ShippedCommands()
	if !reflect.DeepEqual(cmds, []string{"mcp-grafana", "sentry-mcp", "mcp-atlassian"}) {
		t.Fatalf("ShippedCommands = %v", cmds)
	}
	cmds[0] = "x"
	if ShippedCommands()[0] != "mcp-grafana" {
		t.Fatal("ShippedCommands shares memory")
	}
}

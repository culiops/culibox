package egress

import (
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

func TestMCPReachAgreesWithProxy(t *testing.T) {
	aws := &config.AWSBinding{SourceProfile: "p", RoleARN: "arn:aws:iam::123456789012:role/r", Region: "us-east-1"}
	awsOnly := config.Bindings{AWS: aws}
	bad := MCPVerdict{Code: MCPBadURL}
	tests := []struct {
		name string
		bs   config.Bindings
		url  string
		want MCPVerdict
	}{
		{"allowed", awsOnly, "https://api.anthropic.com/mcp", MCPVerdict{Host: "api.anthropic.com", Port: 443}},
		{"case, trailing dot, explicit 443", awsOnly, "HTTPS://API.Anthropic.com.:443/x", MCPVerdict{Host: "api.anthropic.com", Port: 443}},
		{"not listed", awsOnly, "https://mcp.example-kb.com/mcp?token=S3CRET", MCPVerdict{Host: "mcp.example-kb.com", Port: 443, Code: MCPNotAllowed, Allowable: true}},
		{"wildcard entry", awsOnly, "https://something.amazonaws.com/mcp", MCPVerdict{Host: "something.amazonaws.com", Port: 443}},
		{"non-443", awsOnly, "https://api.anthropic.com:8443/", MCPVerdict{Host: "api.anthropic.com", Port: 8443, Code: MCPPort}},
		{"entry-declared port", config.Bindings{Tokens: []config.StaticToken{{Name: "g", Egress: []config.TokenEgress{{Host: "grafana.example.com", Port: 8443}}}}},
			"https://grafana.example.com:8443/", MCPVerdict{Host: "grafana.example.com", Port: 8443}},
		{"http on a listed host", awsOnly, "http://api.anthropic.com/", MCPVerdict{Host: "api.anthropic.com", Code: MCPHTTP}},
		{"IPv4", awsOnly, "https://10.0.0.5/", MCPVerdict{Host: "10.0.0.5", Port: 443, Code: MCPLocal}},
		{"IPv6", awsOnly, "https://[::1]:443/", MCPVerdict{Host: "::1", Port: 443, Code: MCPLocal}},
		{"single label", awsOnly, "https://intranet/", MCPVerdict{Host: "intranet", Port: 443, Code: MCPLocal}},
		{"local zone listed", config.Bindings{AWS: aws, EgressAllow: []string{"mcp.corp.internal"}}, "https://mcp.corp.internal/", MCPVerdict{Host: "mcp.corp.internal", Port: 443}},
		{"local zone not listed", awsOnly, "https://mcp.corp.internal/", MCPVerdict{Host: "mcp.corp.internal", Port: 443, Code: MCPNotAllowed}},
		{"egress_open", config.Bindings{AWS: aws, EgressOpen: true}, "https://mcp.example-kb.com/", MCPVerdict{Host: "mcp.example-kb.com", Port: 443}},
		{"egress_open, other port", config.Bindings{AWS: aws, EgressOpen: true}, "https://mcp.example-kb.com:8443/", MCPVerdict{Host: "mcp.example-kb.com", Port: 8443, Code: MCPPort}},
		{"unbound", config.Bindings{}, "https://mcp.example-kb.com/", MCPVerdict{Host: "mcp.example-kb.com", Port: 443}},
		{"GitHub shard host", config.Bindings{GitHub: &config.GitHubBinding{}}, "https://productionresultssa5.blob.core.windows.net/", MCPVerdict{Host: "productionresultssa5.blob.core.windows.net", Port: 443}},
		{"shard host without GitHub", awsOnly, "https://productionresultssa5.blob.core.windows.net/", MCPVerdict{Host: "productionresultssa5.blob.core.windows.net", Port: 443, Code: MCPNotAllowed, Allowable: true}},
		{"http with an explicit port", awsOnly, "http://api.anthropic.com:8080/", MCPVerdict{Host: "api.anthropic.com", Code: MCPHTTP}},
		{"userinfo is dropped", awsOnly, "https://u:S3CRET@mcp.example-kb.com/", MCPVerdict{Host: "mcp.example-kb.com", Port: 443, Code: MCPNotAllowed, Allowable: true}},
		{"port but no host", awsOnly, "https://:443/", bad},
		{"userinfo and port but no host", awsOnly, "https://u@:8443/", bad},
		{"bad scheme", awsOnly, "ftp://x.example.com/", bad},
		{"no host", awsOnly, "https:///nohost", bad},
		{"no scheme", awsOnly, "://x", bad},
		{"port with leading zero", awsOnly, "https://x.example.com:0443/", bad},
		{"port too big", awsOnly, "https://x.example.com:99999/", bad},
		{"opaque", awsOnly, "mailto:a@b.example.com", bad},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := MCPReach(tc.bs, tc.url)
			if got != tc.want {
				t.Fatalf("MCPReach(%q) = %+v, want %+v", tc.url, got, tc.want)
			}
			// No part of the url beyond host and port may reach a verdict.
			for _, f := range []string{got.Host, got.Code} {
				for _, leak := range []string{"S3CRET", "/mcp", "://"} {
					if strings.Contains(f, leak) {
						t.Fatalf("verdict field %q carries %q", f, leak)
					}
				}
			}
			// For an https url whose host the proxy can read, the proxy's own
			// re-check must agree with the verdict.
			switch got.Code {
			case MCPHTTP, MCPLocal, MCPBadURL:
				return
			}
			if kept := policyFor(tc.bs).holds(got.Host, got.Port, false); kept != (got.Code == "") {
				t.Fatalf("policy.holds(%q, %d) = %v, but verdict code is %q", got.Host, got.Port, kept, got.Code)
			}
		})
	}
}

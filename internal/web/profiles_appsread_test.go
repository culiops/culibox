package web

import (
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// GetWithBindings is Get and DraftBindings under one hold of the lock, so the
// apps engine never pairs one version of a project with bindings resolved
// against another (a save in between).
func TestGetWithBindings(t *testing.T) {
	seed := config.AgentConfig{Name: "proj", Bin: "claude", AWSConnections: []string{"conn", "gone"}, EgressAllow: []string{"x.example.org"}}
	pm := NewProfileManager([]config.AgentConfig{seed}, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	pm.SetAWSConnections([]config.AWSConnection{{Name: "conn", AWSBinding: config.AWSBinding{Region: "us-east-1", RoleARN: "arn:aws:iam::123456789012:role/x"}}})
	p, bs, ok := pm.GetWithBindings("proj")
	if !ok || p.Name != "proj" {
		t.Fatalf("GetWithBindings(proj) = %+v, %v", p, ok)
	}
	if len(bs.AWSConns) != 1 || bs.AWSConns[0].Name != "conn" || bs.AWSConns[0].Region != "us-east-1" {
		t.Fatalf("bindings %+v; want only the host's conn", bs.AWSConns)
	}
	if len(bs.EgressAllow) != 1 || bs.EgressAllow[0] != "x.example.org" {
		t.Fatalf("egress_allow %v", bs.EgressAllow)
	}
	if _, bs, ok := pm.GetWithBindings("nosuch"); ok || bs.Any() {
		t.Fatalf("GetWithBindings(nosuch) = %+v, %v", bs, ok)
	}
}

// A web save installs another list: an App that is gone has no client id any more.
func TestGitHubAppClientIDs(t *testing.T) {
	pm := NewProfileManager(nil, nil, "", nil, newFakeStore(), func([]config.AgentConfig) {})
	pm.SetGitHubApps([]config.GitHubApp{{Name: "main", ClientID: "Iv1.abc"}, {Name: "old", ClientID: "Iv1.def"}})
	if ids := pm.GitHubAppClientIDs(); len(ids) != 2 || ids["main"] != "Iv1.abc" || ids["old"] != "Iv1.def" {
		t.Fatalf("client ids %v", ids)
	}
	pm.SetGitHubApps([]config.GitHubApp{{Name: "main", ClientID: "Iv1.new"}})
	if ids := pm.GitHubAppClientIDs(); len(ids) != 1 || ids["main"] != "Iv1.new" {
		t.Fatalf("client ids after a save %v", ids)
	}
}

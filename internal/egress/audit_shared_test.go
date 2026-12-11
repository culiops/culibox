package egress_test

// These tests open the broker's audit store on the same file, so they live in
// the external test package: broker imports mcpfwd, which imports egress, and
// an in-package test importing broker would be an import cycle.

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/egress"
)

func TestAuditRoundTripAndCoexistsWithBroker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	b, err := broker.OpenAudit(path) // test-only import: proves the shared file works
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	a, err := egress.OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	now := time.Unix(1792166400, 0)
	if err := b.Record(broker.Row{Time: now, SessionID: "s1", Outcome: broker.OutcomeMinted}); err != nil {
		t.Fatal(err)
	}
	r := egress.Row{Time: now, SessionID: "s1", Box: "ab-box-1", Host: "api.anthropic.com", Port: 443,
		Outcome: egress.OutcomeAllowed, BytesUp: 10, BytesDown: 20, Duration: 1500 * time.Millisecond}
	if err := a.Record(r); err != nil {
		t.Fatal(err)
	}
	got, err := a.ForSession("s1", 10)
	if err != nil || len(got) != 1 || got[0].Host != r.Host || got[0].Duration != r.Duration || got[0].BytesDown != 20 {
		t.Fatalf("ForSession = %+v, %v", got, err)
	}
	// The broker's table is untouched by the egress writes, and vice versa.
	if br, err := b.ForSession("s1", 10); err != nil || len(br) != 1 {
		t.Fatalf("broker rows = %+v, %v", br, err)
	}
}

func TestPruneBatchesAndKeepsOthers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	b, err := broker.OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	a, err := egress.OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	now := time.Unix(1792166400, 0)
	old, recent := now.Add(-100*24*time.Hour), now.Add(-time.Hour)
	for i := 0; i < 2500; i++ {
		if err := a.Record(egress.Row{Time: old.Add(time.Duration(i) * time.Second), SessionID: "s1", Host: "old.example", Port: 443, Outcome: egress.OutcomeAllowed}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		if err := a.Record(egress.Row{Time: recent, SessionID: "s1", Host: "new.example", Port: 443, Outcome: egress.OutcomeAllowed}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 3; i++ {
		if err := b.Record(broker.Row{Time: old, SessionID: "s1", Outcome: broker.OutcomeMinted}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := a.Prune(context.Background(), now.Add(-90*24*time.Hour), 1000)
	if err != nil || n != 2500 {
		t.Fatalf("Prune = %d, %v; want 2500", n, err)
	}
	got, err := a.ForSession("s1", 100)
	if err != nil || len(got) != 10 {
		t.Fatalf("egress rows left = %d, %v; want 10", len(got), err)
	}
	for _, r := range got {
		if r.Host != "new.example" {
			t.Fatalf("an old row survived: %+v", r)
		}
	}
	if br, err := b.ForSession("s1", 100); err != nil || len(br) != 3 {
		t.Fatalf("broker rows = %d, %v; want 3 (Prune must touch egress only)", len(br), err)
	}
	if n, err := a.Prune(context.Background(), now.Add(-90*24*time.Hour), 1000); err != nil || n != 0 {
		t.Fatalf("second Prune = %d, %v; want 0", n, err)
	}
}

// PruneMCP deletes the broker's MCP exchange rows past the cutoff, in batches,
// and nothing else; on a file without the table it prunes nothing.
func TestPruneMCPKeepsRetention(t *testing.T) {
	fresh, err := egress.OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if n, err := fresh.PruneMCP(context.Background(), time.Now(), 10); err != nil || n != 0 {
		t.Fatalf("no mcp_audit table: PruneMCP = %d, %v", n, err)
	}

	path := filepath.Join(t.TempDir(), "audit.db")
	b, err := broker.OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	a, err := egress.OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	now := time.Unix(1792166400, 0)
	old, recent := now.Add(-100*24*time.Hour), now.Add(-time.Hour)
	for i := 0; i < 25; i++ {
		if err := b.RecordMCP(broker.MCPRow{Time: old.Add(time.Duration(i) * time.Second), SessionID: "s1", Entry: "linear", Host: "example.com", Outcome: "mcp_ok"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.RecordMCP(broker.MCPRow{Time: recent, SessionID: "s1", Entry: "linear", Host: "example.com", Outcome: "mcp_ok"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Record(egress.Row{Time: old, SessionID: "s1", Host: "old.example", Port: 443, Outcome: egress.OutcomeAllowed}); err != nil {
		t.Fatal(err)
	}
	n, err := a.PruneMCP(context.Background(), now.Add(-90*24*time.Hour), 10)
	if err != nil || n != 25 {
		t.Fatalf("PruneMCP = %d, %v; want 25", n, err)
	}
	if ids, err := b.SessionIDs(); err != nil || len(ids) != 1 {
		t.Fatalf("session ids %v, %v: the recent MCP row must stay", ids, err)
	}
	if rows, err := a.ForSession("s1", 10); err != nil || len(rows) != 1 {
		t.Fatalf("egress rows %d, %v: PruneMCP must not touch them", len(rows), err)
	}
}

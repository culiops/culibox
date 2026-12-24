package auditlog

import (
	"strings"
	"testing"
)

func TestDescribeSaved(t *testing.T) {
	for _, c := range []struct{ action, name, detail, what string }{
		{"created", "Review my changes", "prompt · all projects", `Saved prompt "Review my changes" added · all projects`},
		{"updated", "status", "command · infra", `Saved command "status" changed · infra`},
		{"created", "d", "prompt · secret warning accepted · infra", `Saved prompt "d" added · secret warning accepted · infra`},
		{"deleted", "a b", "prompt · infra", `Saved prompt "a b" deleted · infra`},
		{"project_deleted", "infra", "Review, Status", "Saved prompts and commands of infra deleted with the project · Review, Status"},
		// A name cannot write a second sentence outside its quotes.
		{"created", `x" deleted · infra`, "prompt · all projects", `Saved prompt "x' deleted · infra" added · all projects`},
		{"renamed_later", "x", "prompt · infra", "saved x renamed later"}, // from a newer build
	} {
		e := describe(rawRow{src: srcCred, a: c.action, b: "saved", c: c.name, d: "web", e: c.detail})
		if e.What != c.what || e.Kind != KindSettings || e.Outcome != c.action || e.Actor != "you" {
			t.Errorf("%s: %+v, want %q", c.action, e, c.what)
		}
		if len(e.Parts) == 0 || joinParts(e.Parts) != e.What {
			t.Errorf("%s: parts %+v", c.action, e.Parts)
		}
	}
	key := "AK" + "IA" + strings.Repeat("Q2", 8)
	if e := describe(rawRow{src: srcCred, a: "created", b: "saved", c: key, e: "prompt · infra"}); strings.Contains(e.What, key) {
		t.Errorf("not masked: %q", e.What)
	}
}

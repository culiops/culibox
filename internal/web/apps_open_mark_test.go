package web

import (
	"os"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

// Final review B m5: the Audit page repeats stepbox.OpenIDMark to word an Open
// session's network rows as its own. A changed mark in one place only would
// quietly word them as an unattended step's again.
func TestAuditPageRepeatsTheOpenSessionMark(t *testing.T) {
	b, err := os.ReadFile("static/auditmodel.js")
	if err != nil {
		t.Fatal(err)
	}
	if want := `const AUD_OPEN_MARK = "` + stepbox.OpenIDMark + `";`; !strings.Contains(string(b), want) {
		t.Fatalf("static/auditmodel.js lacks %s", want)
	}
}

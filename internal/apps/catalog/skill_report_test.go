package catalog

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/findings"
)

// What 1skill's report step writes passes the findings contract whole: one entry CuliBox refused would hide every other.
func TestTheSkillAppsReportsParse(t *testing.T) {
	parse := func(t *testing.T, path string) []findings.Finding {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if info, err := f.Stat(); err != nil || info.Size() > findings.MaxBytes {
			t.Fatalf("report.json is too large to be read (%v)", err)
		}
		list, listed, err := findings.ParseListed(f)
		if err != nil || !listed {
			t.Fatalf("the report is refused (listed %v): %v", listed, err)
		}
		return list
	}
	count := func(list []findings.Finding) (edits, stopped int) {
		for _, f := range list {
			if f.Edit != nil {
				edits++
			}
			if strings.HasPrefix(f.ID, "stopped-") {
				stopped++
			}
		}
		return edits, stopped
	}
	tests := filepath.Join("testdata", skillApp+"_tests")

	// The stored example, which the python tests keep as the code prints it.
	example := parse(t, filepath.Join(tests, "report.json"))
	if len(example) != 3 || len(findings.NeedsYou(example)) != 3 {
		t.Fatalf("want 3 suggestions that need the person, got %d and %d", len(example), len(findings.NeedsYou(example)))
	}

	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	// made runs the report step on a state the app's test helpers build.
	made := func(t *testing.T, what string) []findings.Finding {
		t.Helper()
		out := t.TempDir()
		cmd := exec.Command(python, "-B", "made_reports.py", what, out)
		cmd.Dir = tests
		cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
		if said, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, said)
		}
		return parse(t, filepath.Join(out, "report.json"))
	}
	t.Run("from a state no step would write", func(t *testing.T) {
		if edits, stopped := count(made(t, "hostile")); edits != 4 || stopped != 3 {
			t.Fatalf("want 4 suggestions and 3 stops, got %d and %d", edits, stopped)
		}
	})
	t.Run("from more than fits", func(t *testing.T) {
		if list := made(t, "many"); len(list) < 10 || len(list) >= 520 {
			t.Fatalf("%d findings", len(list))
		}
	})
}

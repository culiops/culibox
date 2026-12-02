package culibox

import (
	"io/fs"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestGuidesFileSetExact(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	out, err := exec.Command("git", "ls-files", "README.md", "docs").Output()
	if err != nil {
		t.Skipf("git ls-files failed: %v", err)
	}
	tracked := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" {
			tracked[l] = true
		}
	}

	var want []string
	if tracked["README.md"] {
		want = append(want, "README.md")
	}
	for _, pat := range []string{"docs/*.md", "docs/images/*"} {
		m, err := filepath.Glob(pat)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range m {
			p = filepath.ToSlash(p)
			if tracked[p] {
				want = append(want, p)
			}
		}
	}

	var got []string
	err = fs.WalkDir(Guides(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			got = append(got, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	sort.Strings(want)
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("embedded guides differ from tracked set\n got: %v\nwant: %v", got, want)
	}
	if len(got) == 0 {
		t.Fatal("no guides embedded")
	}

	for _, p := range got {
		for _, pre := range []string{"docs/superpowers/", "docs/handover/", "docs/aws/"} {
			if strings.HasPrefix(p, pre) {
				t.Errorf("%s must not be embedded (prefix %s)", p, pre)
			}
		}
		switch path.Base(p) {
		case "CLAUDE.md", "AGENTS.md", "GEMINI.md":
			t.Errorf("%s must not be embedded", p)
		}
	}
}

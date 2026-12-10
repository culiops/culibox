package library

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// writeTree writes files (slash path to content) under a new folder; a path
// ending in "*" gets the executable bit (and loses the star).
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, body := range files {
		mode := os.FileMode(0o644)
		if strings.HasSuffix(p, "*") {
			p, mode = strings.TrimSuffix(p, "*"), 0o755
		}
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(full, mode); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func scriptsOf(t *testing.T, files map[string]string) []string {
	t.Helper()
	inv, err := BuildInventory(writeTree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	return inv.Scripts
}

func TestInventoryScripts(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"exec bit alone", map[string]string{"tool*": "plain text\n"}, []string{"tool"}},
		{"shebang without exec bit", map[string]string{"run": "#!/bin/sh\necho hi\n"}, []string{"run"}},
		{"binary, not UTF-8", map[string]string{"data": "\xff\xfe\x00\x01"}, []string{"data"}},
		{"binary, NUL in valid UTF-8", map[string]string{"data": "ab\x00cd"}, []string{"data"}},
		{"plain markdown is not a script", map[string]string{"SKILL.md": "# hi\n", "notes.md": "text\n"}, []string{}},
		{"plain text is not a script", map[string]string{"notes.txt": "hello\n", "Makefile": "all:\n"}, []string{}},
		{"a shebang is only the first two bytes", map[string]string{"a.txt": " #!/bin/sh\n"}, []string{}},
	}
	for _, ext := range strings.Fields(".sh .bash .zsh .fish .ksh .csh .ps1 .psm1 .bat .cmd .vbs .py .pyw .rb .pl .pm .php .js .mjs .cjs .ts .mts .lua .r .tcl .awk .sed .applescript .scpt .command .jar .exe .bin .so .dylib .wasm .go") {
		cases = append(cases, struct {
			name  string
			files map[string]string
			want  []string
		}{"extension " + ext, map[string]string{"x/f" + ext: "plain\n"}, []string{"x/f" + ext}})
	}
	// Capitals count too.
	cases = append(cases, struct {
		name  string
		files map[string]string
		want  []string
	}{"extension in capitals", map[string]string{"X.PY": "plain\n"}, []string{"X.PY"}})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := scriptsOf(t, c.files)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Scripts = %#v, want %#v", got, c.want)
			}
		})
	}
}

func TestInventoryRecords(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"SKILL.md":      "---\nname: x\n---\nline two\nline three",
		"docs/a.md":     "one\ntwo\n",
		"scripts/b.sh*": "#!/bin/sh\n",
		"empty.txt":     "",
	})
	inv, err := BuildInventory(dir)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range inv.Files {
		paths = append(paths, f.Path)
	}
	if want := []string{"SKILL.md", "docs/a.md", "empty.txt", "scripts/b.sh"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v, want %v (sorted)", paths, want)
	}
	// SKILL.md: 5 lines (the last has no newline); docs/a.md: 2. A script is not an instruction file.
	if inv.Lines != 7 {
		t.Errorf("Lines = %d, want 7", inv.Lines)
	}
	f := inv.Files[3]
	if !f.Exec || !f.Script || f.Size != 10 || len(f.SHA256) != 64 {
		t.Errorf("scripts/b.sh record = %+v", f)
	}
	if inv.Files[2].Size != 0 || inv.Files[2].SHA256 != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Errorf("empty file record = %+v", inv.Files[2])
	}
	if inv.Files[0].Exec || inv.Files[0].Script {
		t.Errorf("SKILL.md record = %+v", inv.Files[0])
	}
}

func TestInventoryRefusesLinks(t *testing.T) {
	dir := writeTree(t, map[string]string{"SKILL.md": "x\n"})
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildInventory(dir); err == nil {
		t.Fatal("a symlink was listed")
	}
}

func TestInventoryExtraSettings(t *testing.T) {
	cases := []struct {
		name, md string
		want     []string
	}{
		{"three settings, sorted", "---\nname: x\ndescription: d\nmodel: opus\nallowed-tools: Bash\nhooks:\n  a: b\n---\nbody\n", []string{"allowed-tools", "hooks", "model"}},
		{"name and description only", "---\nname: x\ndescription: d\n---\n", []string{}},
		{"no front matter", "# Title\nallowed-tools: Bash\n", []string{}},
		{"unterminated header", "---\nname: x\nallowed-tools: Bash\n", []string{}},
		{"a nested key is not top level", "---\nname: x\nmeta:\n  allowed-tools: Bash\n---\n", []string{"meta"}},
		{"a key after the header is not counted", "---\nname: x\n---\nmodel: opus\n", []string{}},
		{"CRLF", "---\r\nname: x\r\nmodel: y\r\n---\r\n", []string{"model"}},
		{"closing line past 200 lines", "---\n" + strings.Repeat("model: x\n", 250) + "---\n", []string{}},
		{"closing line is the 200th after the opening", "---\n" + strings.Repeat("a: x\n", 199) + "---\n", []string{"a"}},
		{"a repeated key once", "---\nmodel: a\nmodel: b\n---\n", []string{"model"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			inv, err := BuildInventory(writeTree(t, map[string]string{"SKILL.md": c.md}))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(inv.Extra, c.want) {
				t.Fatalf("Extra = %#v, want %#v", inv.Extra, c.want)
			}
		})
	}
	// The header of another .md file is not read.
	inv, err := BuildInventory(writeTree(t, map[string]string{"SKILL.md": "---\nname: x\n---\n", "other.md": "---\nmodel: x\n---\n"}))
	if err != nil || !slices.Equal(inv.Extra, []string{}) {
		t.Fatalf("Extra = %#v, err %v", inv.Extra, err)
	}
}

func TestInventoryComparable(t *testing.T) {
	files := map[string]string{"SKILL.md": "---\nname: x\nmodel: y\n---\nbody\n", "scripts/a.sh*": "#!/bin/sh\n", "b/c.txt": "c"}
	a, err := BuildInventory(writeTree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildInventory(writeTree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("two inventories of the same tree differ:\n%+v\n%+v", a, b)
	}
	files["b/c.txt"] = "d"
	c, _ := BuildInventory(writeTree(t, files))
	if reflect.DeepEqual(a, c) {
		t.Fatal("a changed file left the inventory equal")
	}
}

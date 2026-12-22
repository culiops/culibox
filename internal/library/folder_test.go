package library

import (
	"encoding/json"
	"strings"
	"testing"
)

func folderEntry(name string) Entry {
	return Entry{
		Name: name, Kind: KindFolder, Origin: OriginAdded,
		Source: Source{Type: SourceFolder, Path: "/srv/tools/" + name},
		Facts:  &FolderFacts{BoxHas: []string{"jq"}, Checked: fixedNow},
	}
}

func TestEntryValidateFolder(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(e *Entry)
		wantErr bool
	}{
		{"valid", func(e *Entry) {}, false},
		{"valid without facts", func(e *Entry) { e.Facts = nil }, false},
		{"valid facts with a dot name", func(e *Entry) { e.Facts.BoxHas = []string{"aws-sso.py", "jq"} }, false},
		{"relative path", func(e *Entry) { e.Source.Path = "tools/x" }, true},
		{"empty path", func(e *Entry) { e.Source.Path = "" }, true},
		{"path with ..", func(e *Entry) { e.Source.Path = "/srv/tools/../x" }, true},
		{"path with a colon", func(e *Entry) { e.Source.Path = "/srv/tools:x" }, true},
		{"path in the image", func(e *Entry) { e.Source.Path = "/usr/local/bin" }, true},
		{"a url source", func(e *Entry) { e.Source = Source{Type: "url", URL: "https://example.com/x"} }, true},
		{"a url on the folder source", func(e *Entry) { e.Source.URL = "https://example.com/x" }, true},
		{"a repo on the folder source", func(e *Entry) { e.Source.Repo = "github.com/o/r" }, true},
		{"a command on the folder source", func(e *Entry) { e.Source.Command = "x" }, true},
		{"args on the folder source", func(e *Entry) { e.Source.Args = []string{"x"} }, true},
		{"follows on the folder source", func(e *Entry) { e.Source.Follows = &Follows{Kind: "tag", Name: "v1"} }, true},
		{"a host source", func(e *Entry) { e.Source = Source{Type: SourceHost, Path: "~/tools"} }, true},
		{"shipped", func(e *Entry) { e.Origin = OriginShipped }, true},
		{"a version", func(e *Entry) { e.Version = Version{Commit: commitOf('a')} }, true},
		{"a version label", func(e *Entry) { e.Version = Version{Label: "1.0"} }, true},
		{"a previous version", func(e *Entry) { e.Previous = &Version{Commit: commitOf('a')} }, true},
		{"update bookkeeping", func(e *Entry) { e.Update = &Update{} }, true},
		{"needs", func(e *Entry) { e.Needs.Provider = "grafana" }, true},
		{"every box", func(e *Entry) { e.EveryBox = true }, true},
		{"a description", func(e *Entry) { e.Description = "my tools" }, true},
		{"a bad box_has name", func(e *Entry) { e.Facts.BoxHas = []string{"jq", "Not A Name"} }, true},
		{"a bad name", func(e *Entry) { e.Name = "ops.bin" }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := folderEntry("ops-bin")
			c.mutate(&e)
			if err := e.Validate(); (err != nil) != c.wantErr {
				t.Fatalf("Validate() err = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
}

// Each other kind lists the sources it takes, so a folder source is refused on
// all of them, and only a folder carries facts.
// "Not asked" is what a row says that has no word of it.
func TestFolderFactsBoxAsked(t *testing.T) {
	for asked, want := range map[bool]string{true: `{"box_asked":true,"checked":"2026-12-10T09:30:00Z"}`, false: `{"checked":"2026-12-10T09:30:00Z"}`} {
		if b, err := json.Marshal(FolderFacts{BoxAsked: asked, Checked: fixedNow}); err != nil || string(b) != want {
			t.Errorf("asked %v: %s, %v, want %s", asked, b, err, want)
		}
	}
}

func TestEntryValidateFolderSourceAndFactsOnOtherKinds(t *testing.T) {
	others := map[string]Entry{
		"skill":  skillEntry("s", 'a'),
		"plugin": pluginEntry("p", 'a'),
		"mcp":    mcpEntry("m"),
		"app":    {Name: "a", Kind: KindApp, Origin: OriginShipped, Source: Source{Type: SourceBuiltin}},
	}
	for name, e := range others {
		if err := e.Validate(); err != nil {
			t.Fatalf("%s: the base entry is invalid: %v", name, err)
		}
		withFacts := e
		withFacts.Facts = &FolderFacts{Checked: fixedNow}
		if err := withFacts.Validate(); err == nil {
			t.Errorf("%s: facts accepted", name)
		}
		e.Source = Source{Type: SourceFolder, Path: "/srv/tools"}
		if err := e.Validate(); err == nil || !strings.Contains(err.Error(), `"folder" source`) {
			t.Errorf("%s with a folder source: err = %v", name, err)
		}
	}
}

func TestFolderEntryJSON(t *testing.T) {
	b, err := json.Marshal(folderEntry("ops-bin"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"name":"ops-bin","kind":"folder","origin":"added","source":{"type":"folder","path":"/srv/tools/ops-bin"},` +
		`"facts":{"box_has":["jq"],"checked":"2026-12-10T09:30:00Z"}}`
	if string(b) != want {
		t.Errorf("json =\n%s\nwant\n%s", b, want)
	}
}

func TestValidProgramName(t *testing.T) {
	for _, ok := range []string{"a", "9x", "deploy", "deploy.sh", "aws-sso.py", "a_b", "x.", strings.Repeat("a", 63)} {
		if !ValidProgramName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{
		"", ".hidden", "-x", "_x", "a..b", "..", "Deploy", "a b", "a\n", "a\x01", "a\x1b[31m", "a/b", "a:b",
		"d\u00e9ploy", "\u0430ws", strings.Repeat("a", 64),
	} {
		if ValidProgramName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

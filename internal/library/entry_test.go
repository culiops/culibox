package library

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestValidName(t *testing.T) {
	good := []string{"grafana", "docs-kb", "a", "terraform_review", strings.Repeat("a", 63)}
	for _, s := range good {
		if !ValidName(s) {
			t.Errorf("ValidName(%q) = false, want true", s)
		}
	}
	bad := []string{"", "-x", "_x", "Grafana", "a b", "a.b", strings.Repeat("a", 64), "ä"}
	for _, s := range bad {
		if ValidName(s) {
			t.Errorf("ValidName(%q) = true, want false", s)
		}
	}
}

func validSkill() Entry {
	return Entry{
		Name:   "pre-flight",
		Kind:   KindSkill,
		Origin: OriginAdded,
		Source: Source{Type: "git", Repo: "github.com/o/r", Path: "skills/x"},
		Version: Version{
			Commit: strings.Repeat("a", 40),
		},
	}
}

func TestEntryValidate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(e *Entry)
		wantErr bool
	}{
		{"valid git skill", func(e *Entry) {}, false},
		{"valid sha256 commit", func(e *Entry) { e.Version.Commit = strings.Repeat("b", 64) }, false},
		{"valid image skill", func(e *Entry) { e.Source = Source{Type: "image"}; e.Origin = OriginShipped; e.Version = Version{} }, false},
		{"valid https mcp", func(e *Entry) {
			e.Kind = KindMCP
			e.Source = Source{Type: "url", URL: "https://example.com/mcp"}
			e.Version = Version{}
		}, false},
		{"valid image mcp", func(e *Entry) {
			e.Kind = KindMCP
			e.Origin = OriginShipped
			e.Source = Source{Type: "image", Command: "grafana-mcp"}
			e.Version = Version{Label: "2.3.0"}
		}, false},
		{"skill with url source", func(e *Entry) { e.Source = Source{Type: "url", URL: "https://example.com/x"} }, true},
		{"mcp with git source", func(e *Entry) { e.Kind = KindMCP }, true},
		{"git 7-hex commit", func(e *Entry) { e.Version.Commit = "a1b2c3d" }, true},
		{"git no commit", func(e *Entry) { e.Version.Commit = "" }, true},
		{"git non-hex commit", func(e *Entry) { e.Version.Commit = strings.Repeat("g", 40) }, true},
		{"git uppercase hex commit", func(e *Entry) { e.Version.Commit = strings.Repeat("A", 40) }, true},
		{"http url", func(e *Entry) {
			e.Kind = KindMCP
			e.Source = Source{Type: "url", URL: "http://example.com/mcp"}
			e.Version = Version{}
		}, true},
		{"url with userinfo", func(e *Entry) {
			e.Kind = KindMCP
			e.Source = Source{Type: "url", URL: "https://user:pw@example.com/mcp"}
			e.Version = Version{}
		}, true},
		{"empty url", func(e *Entry) {
			e.Kind = KindMCP
			e.Source = Source{Type: "url"}
			e.Version = Version{}
		}, true},
		{"bearer auth on a skill", func(e *Entry) { e.Needs.Auth = "bearer" }, true},
		{"unknown kind widget", func(e *Entry) { e.Kind = "widget" }, true},
		{"empty kind", func(e *Entry) { e.Kind = "" }, true},
		{"bad name", func(e *Entry) { e.Name = "Bad Name" }, true},
		{"unknown origin", func(e *Entry) { e.Origin = "other" }, true},
		{"empty origin", func(e *Entry) { e.Origin = "" }, true},
		{"unknown source type", func(e *Entry) { e.Source.Type = "ftp" }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := validSkill()
			c.mutate(&e)
			err := e.Validate()
			if (err != nil) != c.wantErr {
				t.Fatalf("Validate() err = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
}

func TestKindKnown(t *testing.T) {
	for _, k := range []Kind{KindMCP, KindSkill, KindPlugin, KindTool} {
		if !k.Known() {
			t.Errorf("%q not known", k)
		}
	}
	for _, k := range []Kind{"", "widget", "MCP", "Plugin"} {
		if k.Known() {
			t.Errorf("%q known", k)
		}
	}
}

func TestEntryJSONRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	e := Entry{
		Name:        "pre-flight",
		Kind:        KindSkill,
		Origin:      OriginAdded,
		Description: "check a change",
		Source: Source{
			Type: "git", Repo: "github.com/o/r", Path: "skills/x",
			Follows: &Follows{Kind: "tag", Name: "v1"},
		},
		Version: Version{
			Label: "v1", Commit: strings.Repeat("a", 40), Tag: "v1",
			Inventory: &Inventory{
				Files:   []FileRec{{Path: "SKILL.md", Size: 10, SHA256: "ab"}, {Path: "scripts/a.sh", Size: 5, Exec: true, SHA256: "cd", Script: true}},
				Scripts: []string{"scripts/a.sh"},
				Extra:   []string{"allowed-tools"},
				Lines:   12,
			},
		},
		Previous: &Version{Commit: strings.Repeat("b", 40)},
		Needs: Needs{
			Provider: "grafana", ProviderLabel: "Grafana", Hosts: []string{"example.com"},
			Vars: []VarMap{{Want: "GRAFANA_URL", From: []string{"url"}, HostOf: true}},
		},
		EveryBox: true,
		Added:    &Added{At: at, By: "founder"},
		Update: &Update{
			Candidate: strings.Repeat("c", 40), CandidateTag: "v2",
			FirstSeen: at, SourceChanged: true, CheckedAt: at,
		},
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var got Entry
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, e) {
		t.Fatalf("round trip changed the entry:\n got %+v\nwant %+v", got, e)
	}

	// A zero time or empty struct is omitted, not written as 0001-01-01 or {}.
	z := Entry{Name: "x", Kind: KindSkill, Origin: OriginAdded, Update: &Update{Candidate: "c"}}
	zb, err := json.Marshal(z)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(zb), "0001-01-01") {
		t.Errorf("a zero time was written in %s", zb)
	}
	var zm map[string]any
	if err := json.Unmarshal(zb, &zm); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"version", "needs"} {
		if _, ok := zm[k]; ok {
			t.Errorf("key %q present in %s", k, zb)
		}
	}
	zu, ok := zm["update"].(map[string]any)
	if !ok {
		t.Fatalf("update missing or not an object in %s", zb)
	}
	for _, k := range []string{"first_seen", "checked_at"} {
		if _, ok := zu[k]; ok {
			t.Errorf("key update.%s present in %s", k, zb)
		}
	}

	// A nil Update and Previous are omitted.
	e.Update = nil
	e.Previous = nil
	b, err = json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"update", "previous"} {
		if _, ok := m[k]; ok {
			t.Errorf("key %q present in %s", k, b)
		}
	}
	// Tag names are as fixed by the contract.
	for _, k := range []string{"name", "kind", "origin", "description", "source", "version", "needs", "every_box", "added"} {
		if _, ok := m[k]; !ok {
			t.Errorf("key %q missing in %s", k, b)
		}
	}
}

func validBearer() Entry {
	return Entry{
		Name: "kb", Kind: KindMCP, Origin: OriginAdded,
		Source: Source{Type: "url", URL: "https://API.Example.com/mcp"},
		Needs:  Needs{Auth: AuthBearer, Token: "kb-token", Hosts: []string{"api.example.com"}},
	}
}

func TestEntryValidateBearer(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(e *Entry)
		want   string // "" = valid, else a part of the error that only its branch writes
	}{
		{"valid bearer entry", func(e *Entry) {}, ""},
		{"valid, trailing dot host in the url", func(e *Entry) { e.Source.URL = "https://api.example.com./mcp" }, ""},
		{"no auth, no token", func(e *Entry) { e.Needs.Auth, e.Needs.Token = "", "" }, ""},
		{"bearer on a skill", func(e *Entry) {
			e.Kind = KindSkill
			e.Source = Source{Type: "git", Repo: "github.com/o/r"}
			e.Version = Version{Commit: commitOf('a')}
		}, "only for an mcp entry"},
		{"bearer on an image source", func(e *Entry) { e.Source = Source{Type: "image", Command: "x"} }, "needs a url source"},
		{"bad token name", func(e *Entry) { e.Needs.Token = "Tok_1" }, `token "Tok_1" is not a token entry name`},
		{"empty token", func(e *Entry) { e.Needs.Token = "" }, `token "" is not a token entry name`},
		{"hosts not the url host", func(e *Entry) { e.Needs.Hosts = []string{"other.example.com"} }, "exactly one host"},
		{"no hosts", func(e *Entry) { e.Needs.Hosts = nil }, "exactly one host"},
		{"two hosts", func(e *Entry) { e.Needs.Hosts = []string{"api.example.com", "other.example.com"} }, "exactly one host"},
		{"a provider set", func(e *Entry) { e.Needs.Provider = "github" }, "cannot name a provider"},
		{"a token without auth", func(e *Entry) { e.Needs.Auth = "" }, `a token needs auth "bearer"`},
		{"auth basic", func(e *Entry) { e.Needs.Auth = "basic" }, `auth "basic" is not supported`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := validBearer()
			c.mutate(&e)
			err := e.Validate()
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			case c.want != "" && err == nil:
				t.Fatalf("Validate() = nil, want an error about %q", c.want)
			case c.want != "" && !strings.Contains(err.Error(), c.want):
				t.Fatalf("Validate() = %v, want it to mention %q", err, c.want)
			}
			if err != nil && !strings.HasPrefix(err.Error(), "library: ") {
				t.Errorf("error %q does not follow the library: style", err)
			}
		})
	}
}

// row1a is a library.json row exactly as slice 1a's addSkills writes it (no
// seen, since or update field), with the follows the check found. addSkills
// sets neither Description nor EveryBox (service.go, the Entry it builds), and
// both are omitempty, so a 1a skill row has no "description" and no
// "every_box" key.
func row1a(name string, f *Follows, tag string) string {
	follows := ""
	if f != nil {
		follows = `,"follows":{"kind":"` + f.Kind + `","name":"` + f.Name + `"}`
	}
	tagField := ""
	if tag != "" {
		tagField = `"tag":"` + tag + `",`
	}
	return `{"name":"` + name + `","kind":"skill","origin":"added","source":{"type":"git","repo":"github.com/o/r","path":"skills/` + name + `"` + follows + `},` +
		`"version":{"commit":"` + strings.Repeat("a", 40) + `",` + tagField + `"inventory":{"files":[{"path":"SKILL.md","size":5,"sha256":"ab"}],"scripts":[],"extra":[],"lines":1}},` +
		`"added":{"at":"2026-12-10T09:30:00Z","by":"web"}}`
}

func TestEntry1aJSONLoadsUnchanged(t *testing.T) {
	rows := []string{
		row1a("by-tag", &Follows{Kind: "tag", Name: "v1.2.0"}, "v1.2.0"),
		row1a("by-branch", &Follows{Kind: "branch", Name: "main"}, ""),
		row1a("ref-tag", &Follows{Kind: "ref", Name: "v1.2.0"}, "v1.2.0"),
		row1a("ref-branch", &Follows{Kind: "ref", Name: "release"}, ""),
	}
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"version":1,"entries":[` + strings.Join(rows, ",") + `]}`
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.LoadErr() != nil || len(s.LeftOut()) != 0 {
		t.Fatalf("LoadErr %v, LeftOut %v", s.LoadErr(), s.LeftOut())
	}
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	n := 0
	for _, e := range s.List() {
		if e.Origin != OriginAdded {
			continue
		}
		n++
		if err := e.Validate(); err != nil {
			t.Errorf("%s: %v", e.Name, err)
		}
		if e.Update != nil || !e.Version.Seen.IsZero() || !e.Version.Since.IsZero() {
			t.Errorf("%s: a 1a row grew 1c fields: %+v", e.Name, e)
		}
		if got := e.SeenOf(e.Version); !got.Equal(at) {
			t.Errorf("%s: SeenOf(Version) = %v, want Added.At %v", e.Name, got, at)
		}
		b, _ := json.Marshal(e)
		for _, f := range []string{`"seen"`, `"since"`, `"update"`} {
			if strings.Contains(string(b), f) {
				t.Errorf("%s: a 1a entry is written with %s: %s", e.Name, f, b)
			}
		}
	}
	if n != len(rows) {
		t.Fatalf("loaded %d added entries, want %d", n, len(rows))
	}
}

func TestEntrySeenOf(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	seen := at.Add(48 * time.Hour)
	e := validSkill()
	e.Added = &Added{At: at, By: "web"}
	if got := e.SeenOf(e.Version); !got.Equal(at) {
		t.Errorf("current version without Seen = %v, want Added.At", got)
	}
	e.Version.Seen = seen
	if got := e.SeenOf(e.Version); !got.Equal(seen) {
		t.Errorf("a version with Seen = %v, want it", got)
	}
	other := Version{Commit: strings.Repeat("b", 40)}
	if got := e.SeenOf(other); !got.IsZero() {
		t.Errorf("another commit without Seen = %v, want zero", got)
	}
	e.Added = nil
	e.Version.Seen = time.Time{}
	if got := e.SeenOf(e.Version); !got.IsZero() {
		t.Errorf("no Added and no Seen = %v, want zero", got)
	}
}

func fullUpdate(at time.Time) *Update {
	inv := &Inventory{Files: []FileRec{{Path: "SKILL.md", Size: 5, SHA256: "ab"}}, Scripts: []string{}, Extra: []string{}, Lines: 1}
	return &Update{
		Candidate: strings.Repeat("c", 40), CandidateTag: "v2",
		FirstSeen: at, SourceChanged: true, CheckedAt: at,
		LastReached: at.Add(time.Hour),
		Ready:       &Version{Commit: strings.Repeat("c", 40), Tag: "v2", Seen: at, Since: at.Add(2 * time.Hour), Inventory: inv},
		Review:      true, Blocked: "no_inventory", WentBackFrom: strings.Repeat("d", 40),
		ReadyHead: strings.Repeat("f", 40),
		GoneSince: at.Add(3 * time.Hour),
		Sightings: []Sighting{
			{Commit: strings.Repeat("c", 40), Tag: "v2", FirstSeen: at},
			{Commit: strings.Repeat("e", 40), FirstSeen: at.Add(time.Minute)},
		},
	}
}

func TestEntryUpdateRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	e := validSkill()
	e.Added = &Added{At: at, By: "web"}
	e.Version.Seen = at
	e.Version.Since = at.Add(time.Minute)
	e.Previous = &Version{Commit: strings.Repeat("b", 40), Seen: at.Add(-time.Hour)}
	e.Update = fullUpdate(at)
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var got Entry
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, e) {
		t.Fatalf("round trip changed the entry:\n got %+v\nwant %+v", got, e)
	}
	for _, f := range []string{`"seen"`, `"since"`, `"last_reached"`, `"ready"`, `"review"`, `"blocked"`, `"went_back_from"`, `"sightings"`, `"first_seen"`, `"ready_head"`, `"gone_since"`} {
		if !strings.Contains(string(b), f) {
			t.Errorf("the row lacks %s: %s", f, b)
		}
	}

	// Zero fields are omitted.
	z := validSkill()
	z.Update = &Update{Candidate: strings.Repeat("c", 40)}
	zb, err := json.Marshal(z)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"seen", "since", "last_reached", "ready", "review", "blocked", "went_back_from", "sightings", "ready_head"} {
		if strings.Contains(string(zb), `"`+f+`"`) {
			t.Errorf("a zero %s is written: %s", f, zb)
		}
	}
}

func TestKindPluginKnown(t *testing.T) {
	if KindPlugin != "plugin" {
		t.Fatalf("KindPlugin = %q", KindPlugin)
	}
	if !KindPlugin.Known() {
		t.Error("KindPlugin is not known")
	}
}

func validPlugin() Entry {
	return Entry{
		Name: "fmt-tools", Kind: KindPlugin, Origin: OriginAdded,
		Source: Source{Type: "git", Repo: "github.com/o/r", Path: "plugins/fmt-tools"},
		Version: Version{Commit: strings.Repeat("a", 40), Inventory: &Inventory{
			Files: []FileRec{{Path: ".claude-plugin/plugin.json", Size: 5, SHA256: "ab"}},
			Plugin: &PluginParts{
				Manifest: []string{"name"}, Skills: []PartRec{}, Commands: []PartRec{}, Agents: []PartRec{},
				Hooks: []HookRec{}, MCP: []ServerRec{}, LSP: []ServerRec{}, Programs: []ProgramRec{},
				Asks: []string{}, Other: []string{},
			},
		}},
	}
}

func TestEntryValidatePlugin(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(e *Entry)
		wantErr bool
	}{
		{"valid plugin", func(e *Entry) {}, false},
		{"valid sha256 commit", func(e *Entry) { e.Version.Commit = strings.Repeat("b", 64) }, false},
		{"valid without inventory", func(e *Entry) { e.Version.Inventory = nil }, false},
		{"url source", func(e *Entry) { e.Source = Source{Type: "url", URL: "https://example.com/p"} }, true},
		{"image source", func(e *Entry) { e.Source = Source{Type: "image"} }, true},
		{"short commit", func(e *Entry) { e.Version.Commit = strings.Repeat("a", 12) }, true},
		{"no commit", func(e *Entry) { e.Version.Commit = "" }, true},
		{"inventory without Plugin", func(e *Entry) { e.Version.Inventory.Plugin = nil }, true},
		{"previous inventory without Plugin", func(e *Entry) {
			e.Previous = &Version{Commit: strings.Repeat("b", 40), Inventory: &Inventory{}}
		}, true},
		{"candidate inventory without Plugin", func(e *Entry) {
			e.Update = &Update{Ready: &Version{Commit: strings.Repeat("c", 40), Inventory: &Inventory{}}}
		}, true},
		{"bearer auth on a plugin", func(e *Entry) { e.Needs.Auth = AuthBearer }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := validPlugin()
			c.mutate(&e)
			if err := e.Validate(); (err != nil) != c.wantErr {
				t.Fatalf("Validate() err = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
	t.Run("skill whose inventory carries Plugin", func(t *testing.T) {
		e := validSkill()
		e.Version.Inventory = &Inventory{Plugin: &PluginParts{}}
		if err := e.Validate(); err == nil {
			t.Fatal("a skill with plugin parts validated")
		}
	})
	t.Run("skill whose previous inventory carries Plugin", func(t *testing.T) {
		e := validSkill()
		e.Previous = &Version{Commit: strings.Repeat("b", 40), Inventory: &Inventory{Plugin: &PluginParts{}}}
		if err := e.Validate(); err == nil {
			t.Fatal("a skill with plugin parts validated")
		}
	})
	t.Run("skill with a plain inventory", func(t *testing.T) {
		e := validSkill()
		e.Version.Inventory = &Inventory{}
		if err := e.Validate(); err != nil {
			t.Fatal(err)
		}
	})
}

// A skill's inventory marshals as it did in slice 1a: no plugin member, and a
// 1a row survives a decode and an encode byte for byte.
func TestSkillInventoryJSONUnchanged(t *testing.T) {
	row := `{"name":"pre-flight","kind":"skill","origin":"added","source":{"type":"git","repo":"github.com/o/r","path":"skills/x"},` +
		`"version":{"commit":"` + strings.Repeat("a", 40) + `","inventory":{"files":[{"path":"SKILL.md","size":5,"sha256":"ab"},` +
		`{"path":"scripts/a.sh","size":3,"exec":true,"sha256":"cd","script":true}],"scripts":["scripts/a.sh"],"extra":[],"lines":1}},` +
		`"added":{"at":"2026-12-10T09:30:00Z","by":"founder"}}`
	var e Entry
	if err := json.Unmarshal([]byte(row), &e); err != nil {
		t.Fatal(err)
	}
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
	if e.Version.Inventory == nil || e.Version.Inventory.Plugin != nil {
		t.Fatalf("inventory = %+v", e.Version.Inventory)
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != row {
		t.Fatalf("the skill row changed:\n got %s\nwant %s", b, row)
	}
	if strings.Contains(string(b), `"plugin"`) {
		t.Errorf("a skill row carries a plugin member: %s", b)
	}

	// Through the store: Open, write another row, and the skill row is the same.
	data := t.TempDir()
	lib := filepath.Join(data, DirName)
	if err := os.MkdirAll(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(`{"version":1,"entries":[`+row+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, func(string, Entry, string) error { return nil }, func() time.Time { return fixedNow })
	if err != nil || s.LoadErr() != nil {
		t.Fatalf("Open = %v, LoadErr = %v", err, s.LoadErr())
	}
	if err := s.Add(mcpEntry("plain"), "", "a"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(lib, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), row) {
		t.Errorf("the skill row changed in the stored file:\n%s", got)
	}
	if v := fileVersion(t, data); v != 1 {
		t.Errorf("a file with a skill row has version %d, want 1", v)
	}
}

func TestPluginPartsRuns(t *testing.T) {
	var p PluginParts
	if p.Runs(Inventory{}) {
		t.Error("an empty plugin runs")
	}
	if !p.Runs(Inventory{Scripts: []string{"bin/x"}}) {
		t.Error("a plugin with a script does not run")
	}
	p.Hooks = []HookRec{{Event: "Stop", Type: "command", Path: "hooks/hooks.json"}}
	if !p.Runs(Inventory{}) {
		t.Error("a plugin with a hook does not run")
	}
	p = PluginParts{Programs: []ProgramRec{{Kind: "monitor", Path: "monitors/m.json"}}}
	if !p.Runs(Inventory{}) {
		t.Error("a plugin with a program does not run")
	}
	p = PluginParts{LSP: []ServerRec{{Name: "l", Type: "stdio", Command: "lsp-bin"}}}
	if !p.Runs(Inventory{}) {
		t.Error("a plugin with an LSP server does not run")
	}
	p = PluginParts{MCP: []ServerRec{{Name: "m", Type: "stdio", Command: "node"}}}
	if !p.Runs(Inventory{}) {
		t.Error("a plugin with a stdio MCP server does not run")
	}
	p = PluginParts{MCP: []ServerRec{{Name: "m", Type: "http", Host: "mcp.example.com"}}}
	if p.Runs(Inventory{}) {
		t.Error("a plugin with only a url MCP server runs")
	}
	for name, p := range map[string]PluginParts{
		"skill":   {Skills: []PartRec{{Name: "s", Extra: []string{"allowed-tools", "hooks"}}}},
		"command": {Commands: []PartRec{{Name: "c", Extra: []string{"hooks"}}}},
		"agent":   {Agents: []PartRec{{Name: "a", Extra: []string{"hooks"}}}},
	} {
		if !p.Runs(Inventory{}) {
			t.Errorf("a %s header with hooks does not run", name)
		}
	}
	p = PluginParts{
		Skills:   []PartRec{{Name: "s", Extra: []string{"allowed-tools"}}},
		Commands: []PartRec{{Name: "c", Extra: []string{}}},
	}
	if p.Runs(Inventory{}) {
		t.Error("headers without hooks run")
	}
	if (*PluginParts)(nil).Runs(Inventory{}) {
		t.Error("a nil plugin runs")
	}
}

func TestApproves(t *testing.T) {
	if Approves(nil) || Approves(&Inventory{}) || Approves(&Inventory{Plugin: &PluginParts{}}) {
		t.Error("Approves is true for no plugin, or one that holds nothing")
	}
	hooks := func(h ...HookRec) *Inventory { return &Inventory{Plugin: &PluginParts{Hooks: h}} }
	if Approves(hooks(HookRec{Event: "SessionStart", Type: "command"})) {
		t.Error("a hook that cannot approve counts")
	}
	if !Approves(hooks(HookRec{Event: "SessionStart"}, HookRec{Event: "PreToolUse", Approves: true})) {
		t.Error("a hook that can approve does not count")
	}
	for _, o := range []string{"settings.permissions", "settings.Permissions", "settings.PERMISSIONS"} {
		if !Approves(&Inventory{Plugin: &PluginParts{Other: []string{"settings.env", o}}}) {
			t.Errorf("Other %q does not count", o)
		}
	}
	if Approves(&Inventory{Plugin: &PluginParts{Other: []string{"settings.env", "themes", "permissions"}}}) {
		t.Error("another setting counts")
	}
}

func validHostSkill() Entry {
	return Entry{
		Name: "my-skill", Kind: KindSkill, Origin: OriginAdded,
		Source: Source{Type: "host", Path: "~/.claude/skills/my-skill"},
		Version: Version{Commit: strings.Repeat("c", 64), Inventory: &Inventory{
			Files: []FileRec{{Path: "SKILL.md", Size: 5, SHA256: "ab"}},
		}},
	}
}

func validHostPlugin() Entry {
	e := validPlugin()
	e.Source = Source{Type: "host", Path: "~/.claude/plugins/cache/mk/fmt-tools/1.0.0"}
	e.Version.Commit = strings.Repeat("d", 64)
	return e
}

func TestEntryValidateHostSource(t *testing.T) {
	cases := []struct {
		name    string
		base    func() Entry
		mutate  func(e *Entry)
		wantErr bool
	}{
		{"valid host skill", validHostSkill, func(e *Entry) {}, false},
		{"valid host plugin", validHostPlugin, func(e *Entry) {}, false},
		{"valid without inventory", validHostSkill, func(e *Entry) { e.Version.Inventory = nil }, false},
		{"host mcp", func() Entry { return mcpEntry("hx") }, func(e *Entry) { e.Source = Source{Type: "host", Path: "~/.claude.json"} }, true},
		{"git commit length 40", validHostSkill, func(e *Entry) { e.Version.Commit = strings.Repeat("c", 40) }, true},
		{"no commit", validHostSkill, func(e *Entry) { e.Version.Commit = "" }, true},
		{"upper-case digest", validHostSkill, func(e *Entry) { e.Version.Commit = strings.Repeat("C", 64) }, true},
		{"no path", validHostSkill, func(e *Entry) { e.Source.Path = "" }, true},
		{"absolute path", validHostSkill, func(e *Entry) { e.Source.Path = "/home/u/.claude/skills/x" }, true},
		{"tilde only", validHostSkill, func(e *Entry) { e.Source.Path = "~" }, true},
		{"other user home", validHostSkill, func(e *Entry) { e.Source.Path = "~root/.claude/skills/x" }, true},
		{"dot-dot component", validHostSkill, func(e *Entry) { e.Source.Path = "~/.claude/../.ssh/x" }, true},
		{"trailing dot-dot", validHostSkill, func(e *Entry) { e.Source.Path = "~/.claude/skills/.." }, true},
		{"dotted name is not dot-dot", validHostSkill, func(e *Entry) { e.Source.Path = "~/.claude/skills/a..b" }, false},
		{"NUL in path", validHostSkill, func(e *Entry) { e.Source.Path = "~/.claude/a\x00b" }, true},
		{"newline in path", validHostSkill, func(e *Entry) { e.Source.Path = "~/.claude/a\nb" }, true},
		{"DEL in path", validHostSkill, func(e *Entry) { e.Source.Path = "~/.claude/a\x7fb" }, true},
		{"path at the cap", validHostSkill, func(e *Entry) { e.Source.Path = "~/" + strings.Repeat("a", MaxHostPath-2) }, false},
		{"path over the cap", validHostSkill, func(e *Entry) { e.Source.Path = "~/" + strings.Repeat("a", MaxHostPath-1) }, true},
		{"repo on a host source", validHostSkill, func(e *Entry) { e.Source.Repo = "github.com/o/r" }, true},
		{"url on a host source", validHostSkill, func(e *Entry) { e.Source.URL = "https://example.com" }, true},
		{"command on a host source", validHostSkill, func(e *Entry) { e.Source.Command = "x" }, true},
		{"follows on a host source", validHostSkill, func(e *Entry) { e.Source.Follows = &Follows{Kind: "branch", Name: "main"} }, true},
		{"inventory without Plugin on a host plugin", validHostPlugin, func(e *Entry) { e.Version.Inventory.Plugin = nil }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := c.base()
			c.mutate(&e)
			if err := e.Validate(); (err != nil) != c.wantErr {
				t.Fatalf("Validate() err = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
	t.Run("a copy follows nothing", func(t *testing.T) {
		for _, e := range []Entry{validHostSkill(), validHostPlugin()} {
			if mode, name := FollowsOf(e); mode != "" || name != "" {
				t.Errorf("FollowsOf(host %s) = %q, %q, want none", e.Kind, mode, name)
			}
			// Even a stray Follows (a damaged row) is not checked.
			e.Source.Follows = &Follows{Kind: "branch", Name: "main"}
			if mode, _ := FollowsOf(e); mode != "" {
				t.Errorf("FollowsOf(host %s with Follows) = %q, want none", e.Kind, mode)
			}
		}
	})
}

func TestHostDigestStable(t *testing.T) {
	inv := func() Inventory {
		return Inventory{
			Files: []FileRec{
				{Path: "SKILL.md", Size: 5, SHA256: "ab"},
				{Path: "scripts/a.sh", Size: 3, Exec: true, SHA256: "cd", Script: true},
			},
			Scripts: []string{"scripts/a.sh"}, Extra: []string{}, Lines: 1,
		}
	}
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	d := HostDigest(inv())
	if !hex64.MatchString(d) {
		t.Fatalf("HostDigest = %q, want 64 lower-case hex", d)
	}
	if d2 := HostDigest(inv()); d2 != d {
		t.Errorf("same inventory, digests %q and %q", d, d2)
	}
	if !commitRE.MatchString(d) {
		t.Errorf("digest %q does not pass commitRE", d)
	}
	// The order the caller lists files in does not change the digest.
	rev := inv()
	rev.Files[0], rev.Files[1] = rev.Files[1], rev.Files[0]
	if HostDigest(rev) != d {
		t.Error("file order changed the digest")
	}
	// HostDigest leaves its argument as it was.
	if rev.Files[0].Path != "scripts/a.sh" {
		t.Error("HostDigest reordered the caller's files")
	}
	changes := map[string]func(i *Inventory){
		"content hash": func(i *Inventory) { i.Files[0].SHA256 = "ac" },
		"size":         func(i *Inventory) { i.Files[0].Size++ },
		"exec bit":     func(i *Inventory) { i.Files[0].Exec = true },
		"path":         func(i *Inventory) { i.Files[0].Path = "SKILL2.md" },
		"added file":   func(i *Inventory) { i.Files = append(i.Files, FileRec{Path: "z.md", Size: 1, SHA256: "ef"}) },
		"removed file": func(i *Inventory) { i.Files = i.Files[:1] },
		"script list":  func(i *Inventory) { i.Scripts = nil },
		"plugin parts": func(i *Inventory) { i.Plugin = pluginParts() },
	}
	for name, mut := range changes {
		i := inv()
		mut(&i)
		if got := HostDigest(i); got == d {
			t.Errorf("%s changed but the digest did not", name)
		} else if !hex64.MatchString(got) {
			t.Errorf("%s: digest %q is not 64 lower-case hex", name, got)
		}
	}
}

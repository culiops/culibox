package library

import (
	"encoding/json"
	"reflect"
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
		{"unknown kind plugin", func(e *Entry) { e.Kind = "plugin" }, true},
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
	for _, k := range []Kind{KindMCP, KindSkill} {
		if !k.Known() {
			t.Errorf("%q not known", k)
		}
	}
	for _, k := range []Kind{"", "plugin", "tool", "MCP"} {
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

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
)

func libProfile(runtime string, picks ...LibraryPick) AgentConfig {
	return AgentConfig{Name: "p", Bin: "claude", Runtime: runtime, Library: picks}
}

func TestValidateLibrary(t *testing.T) {
	many := make([]LibraryPick, MaxLibraryPicks+1)
	for i := range many {
		many[i] = LibraryPick{Kind: "skill", Name: fmt.Sprintf("s%d", i)}
	}
	cases := []struct {
		name    string
		a       AgentConfig
		field   string // "" = valid
		wantMsg string
	}{
		{"valid list", libProfile(RuntimeBox,
			LibraryPick{Kind: "mcp", Name: "sentry", Tokens: []string{"sentry-prod"}},
			LibraryPick{Kind: "mcp", Name: "grafana"},
			LibraryPick{Kind: "skill", Name: "pre-flight"},
			LibraryPick{Kind: "skill", Name: "sentry"}), "", ""},
		{"empty list needs no runtime", libProfile(""), "", ""},
		{"64 picks", libProfile(RuntimeBox, many[:MaxLibraryPicks]...), "", ""},
		{"bad kind", libProfile(RuntimeBox, LibraryPick{Kind: "widget", Name: "x"}), "library[0]", "kind"},
		{"empty kind", libProfile(RuntimeBox, LibraryPick{Name: "x"}), "library[0]", "kind"},
		{"bad name", libProfile(RuntimeBox, LibraryPick{Kind: "skill", Name: "Bad Name"}), "library[0]", "name"},
		{"duplicate", libProfile(RuntimeBox,
			LibraryPick{Kind: "skill", Name: "a"}, LibraryPick{Kind: "skill", Name: "a"}), "library[1]", "twice"},
		{"65 picks", libProfile(RuntimeBox, many...), "library", "at most 64"},
		{"token on a skill", libProfile(RuntimeBox, LibraryPick{Kind: "skill", Name: "a", Tokens: []string{"t"}}), "library[0]", "token"},
		{"bad token name", libProfile(RuntimeBox, LibraryPick{Kind: "mcp", Name: "a", Tokens: []string{"Bad_Token"}}), "library[0]", "token"},
		{"host runtime, any kind", libProfile(RuntimeHost, LibraryPick{Kind: "skill", Name: "a"},
			LibraryPick{Kind: "mcp", Name: "sentry", Tokens: []string{"sentry-prod"}}, LibraryPick{Kind: "folder", Name: "bin"}), "", ""},
		{"unset runtime", libProfile("", LibraryPick{Kind: "tool", Name: "a"}), "", ""},
		{"host runtime keeps the other rules", libProfile(RuntimeHost, LibraryPick{Kind: "widget", Name: "x"}), "library[0]", "kind"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateLibrary(tc.a)
			if tc.field == "" {
				if err != nil {
					t.Fatalf("validateLibrary = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("validateLibrary = nil, want an error")
			}
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Path != tc.field {
				t.Fatalf("error %v: field = %+v, want %q", err, fe, tc.field)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("error %q does not mention %q", err, tc.wantMsg)
			}
		})
	}
}

// The list is part of every validation path a profile takes.
func TestValidateProfileAndConfigRunLibraryCheck(t *testing.T) {
	bad := libProfile(RuntimeBox, LibraryPick{Kind: "widget", Name: "x"})
	if err := ValidateProfile(bad, nil); err == nil || !strings.Contains(err.Error(), "library") {
		t.Fatalf("ValidateProfile = %v, want a library refusal", err)
	}
	if err := ValidateProfile(libProfile(RuntimeBox, LibraryPick{Kind: "skill", Name: "ok"}), nil); err != nil {
		t.Fatalf("ValidateProfile on a valid list = %v", err)
	}
	c := Config{BindAddr: "127.0.0.1:7777", Agents: []AgentConfig{bad}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "library") {
		t.Fatalf("Validate = %v, want a library refusal", err)
	}
	// config.json validation checks the shape only: an unknown name is not its question.
	c = Config{BindAddr: "127.0.0.1:7777", Agents: []AgentConfig{libProfile(RuntimeBox, LibraryPick{Kind: "skill", Name: "not-in-library"})}}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate with an unknown but well-formed entry = %v, want nil", err)
	}
	if _, err := c.ValidateTolerating(func(UndefinedRefError) bool { return true }); err != nil {
		t.Fatalf("ValidateTolerating = %v", err)
	}
}

func TestCheckLibraryUnknownEntry(t *testing.T) {
	known := func(kind, name string) bool { return kind == "mcp" && name == "grafana" }
	a := libProfile(RuntimeBox, LibraryPick{Kind: "mcp", Name: "grafana"}, LibraryPick{Kind: "skill", Name: "nope"})
	err := CheckLibrary(a, nil, known)
	var ur *UndefinedRefError
	if !errors.As(err, &ur) {
		t.Fatalf("CheckLibrary = %v, want an UndefinedRefError", err)
	}
	if ur.Kind != RefLibrary || ur.Name != "skill/nope" {
		t.Fatalf("ref = %+v, want {library skill/nope}", ur)
	}
	var fe *FieldError
	if !errors.As(err, &fe) || fe.Path != "library[1]" {
		t.Fatalf("field = %+v, want library[1]", fe)
	}
	if !strings.Contains(err.Error(), "skill/nope") {
		t.Fatalf("error %q does not name the entry", err)
	}
	if err := CheckLibrary(libProfile(RuntimeBox, LibraryPick{Kind: "mcp", Name: "grafana"}), nil, known); err != nil {
		t.Fatalf("a known entry = %v", err)
	}
	if err := CheckLibrary(libProfile(RuntimeBox), nil, known); err != nil {
		t.Fatalf("an empty list = %v", err)
	}
}

// A save refuses only the picks it adds: one the stored project already has
// passes when the Library cannot confirm it now (library.json newer or
// damaged, or the entry left out); one that is new in the save must be known.
func TestCheckLibraryRefusesOnlyAddedPicks(t *testing.T) {
	known := func(kind, name string) bool { return kind == "mcp" && name == "grafana" }
	gone := LibraryPick{Kind: "skill", Name: "gone"}
	prev := []LibraryPick{{Kind: "mcp", Name: "grafana"}, gone}
	a := libProfile(RuntimeBox, LibraryPick{Kind: "mcp", Name: "grafana"}, LibraryPick{Kind: "skill", Name: "gone"})
	if err := CheckLibrary(a, prev, known); err != nil {
		t.Fatalf("a pick the stored project has = %v, want nil", err)
	}
	// Same kind and name is the same pick, whatever else it carries.
	a = libProfile(RuntimeBox, LibraryPick{Kind: "mcp", Name: "sentry", Tokens: []string{"t2"}})
	if err := CheckLibrary(a, []LibraryPick{{Kind: "mcp", Name: "sentry", Tokens: []string{"t1"}}}, known); err != nil {
		t.Fatalf("a kept pick with another token = %v, want nil", err)
	}
	// A new unknown pick is refused as before, with the index in the save.
	a = libProfile(RuntimeBox, gone, LibraryPick{Kind: "skill", Name: "nope"})
	err := CheckLibrary(a, prev, known)
	var ur *UndefinedRefError
	if !errors.As(err, &ur) || ur.Kind != RefLibrary || ur.Name != "skill/nope" {
		t.Fatalf("CheckLibrary = %v, want an UndefinedRefError for skill/nope", err)
	}
	var fe *FieldError
	if !errors.As(err, &fe) || fe.Path != "library[1]" {
		t.Fatalf("field = %+v, want library[1]", fe)
	}
	// The same name of another kind is not the stored pick.
	a = libProfile(RuntimeBox, LibraryPick{Kind: "mcp", Name: "gone"})
	if err := CheckLibrary(a, prev, known); err == nil {
		t.Fatal("mcp/gone passed because skill/gone was stored")
	}
}

func TestLibraryPickJSON(t *testing.T) {
	in := `{"kind":"mcp","name":"sentry","tokens":["sentry-prod"]}`
	var p LibraryPick
	if err := json.Unmarshal([]byte(in), &p); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p, LibraryPick{Kind: "mcp", Name: "sentry", Tokens: []string{"sentry-prod"}}) {
		t.Fatalf("decoded %+v", p)
	}
	out, _ := json.Marshal(p)
	if string(out) != in {
		t.Fatalf("round trip = %s, want %s", out, in)
	}
	out, _ = json.Marshal(LibraryPick{Kind: "skill", Name: "x"})
	if string(out) != `{"kind":"skill","name":"x"}` {
		t.Fatalf("an empty token must be omitted: %s", out)
	}
	out, _ = json.Marshal(AgentConfig{Name: "p", Bin: "b"})
	if strings.Contains(string(out), "library") {
		t.Fatalf("an empty list must be omitted: %s", out)
	}
	out, _ = json.Marshal(AgentConfig{Name: "p", Bin: "b", Library: []LibraryPick{{Kind: "skill", Name: "x"}}})
	if !strings.Contains(string(out), `"library":[{"kind":"skill","name":"x"}]`) {
		t.Fatalf("list not encoded: %s", out)
	}
}

func TestLibraryGrantJSON(t *testing.T) {
	g := LibraryGrant{Name: "kb", URL: "https://api.example.com/mcp", Host: "api.example.com", Token: "kb-token",
		Added: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"name", "url", "host", "token", "added"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("key %q missing in %s", k, b)
		}
	}
	if len(keys) != 5 {
		t.Errorf("keys = %v, want exactly name, url, host, token, added", keys)
	}
	var back LibraryGrant
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back != g {
		t.Errorf("round trip: got %+v, want %+v", back, g)
	}
}

func TestLibraryGrantJSONEntryChosen(t *testing.T) {
	g := LibraryGrant{Name: "sentry-prod", Entry: "sentry", URL: "https://s.example.com/mcp", Host: "s.example.com",
		Token: "sentry-prod", Chosen: true, Added: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)}
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	if keys["entry"] != "sentry" || keys["chosen"] != true || len(keys) != 7 {
		t.Errorf("keys = %v, want name, entry, url, host, token, chosen, added", keys)
	}
	var back LibraryGrant
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back != g {
		t.Errorf("round trip: got %+v, want %+v", back, g)
	}
	// An old grant has neither key; a grant with neither writes neither.
	old, _ := json.Marshal(LibraryGrant{Name: "kb", URL: "u", Host: "h", Token: "t"})
	if strings.Contains(string(old), "entry") || strings.Contains(string(old), "chosen") {
		t.Errorf("an empty entry and chosen must be omitted: %s", old)
	}
}

func TestLibraryPickLegacyToken(t *testing.T) {
	var p LibraryPick
	if err := json.Unmarshal([]byte(`{"kind":"mcp","name":"sentry","token":"a"}`), &p); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Tokens, []string{"a"}) {
		t.Fatalf("Tokens = %v, want [a]", p.Tokens)
	}
	out, _ := json.Marshal(p)
	if string(out) != `{"kind":"mcp","name":"sentry","tokens":["a"]}` {
		t.Fatalf("re-encoded = %s", out)
	}
	// An empty legacy token is no choice.
	var q LibraryPick
	if err := json.Unmarshal([]byte(`{"kind":"mcp","name":"sentry","token":""}`), &q); err != nil || len(q.Tokens) != 0 {
		t.Fatalf("empty token: %+v, %v", q, err)
	}
}

func TestLibraryPickBothKeysRefused(t *testing.T) {
	var p LibraryPick
	err := json.Unmarshal([]byte(`{"kind":"mcp","name":"sentry","token":"a","tokens":["b"]}`), &p)
	if err == nil || !strings.Contains(err.Error(), "use tokens") {
		t.Fatalf("err = %v, want one containing %q", err, "use tokens")
	}
}

func TestValidateLibraryTokens(t *testing.T) {
	names := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("t%d", i)
		}
		return out
	}
	if MaxPickTokens != 8 {
		t.Fatalf("MaxPickTokens = %d, want 8", MaxPickTokens)
	}
	cases := []struct {
		name string
		pick LibraryPick
		ok   bool
	}{
		{"9 tokens", LibraryPick{Kind: "mcp", Name: "a", Tokens: names(9)}, false},
		{"duplicate", LibraryPick{Kind: "mcp", Name: "a", Tokens: []string{"x", "y", "x"}}, false},
		{"bad name", LibraryPick{Kind: "mcp", Name: "a", Tokens: []string{"Bad_Name"}}, false},
		{"tokens on a skill", LibraryPick{Kind: "skill", Name: "a", Tokens: []string{"x"}}, false},
		{"8 tokens", LibraryPick{Kind: "mcp", Name: "a", Tokens: names(8)}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateLibrary(libProfile(RuntimeBox, tc.pick))
			if tc.ok && err != nil {
				t.Fatalf("validateLibrary = %v, want nil", err)
			}
			if !tc.ok {
				var fe *FieldError
				if err == nil || !errors.As(err, &fe) || fe.Path != "library[0]" {
					t.Fatalf("validateLibrary = %v, want a library[0] error", err)
				}
			}
		})
	}
}

// A plugin is a kind a project may pick; a token applies only to an mcp entry,
// so a plugin pick with "tokens" (or the old "token" key, which reads as a list
// of one) is refused as a skill pick is.
func TestValidateLibraryPluginKind(t *testing.T) {
	if LibraryKindPlugin != "plugin" {
		t.Fatalf("LibraryKindPlugin = %q", LibraryKindPlugin)
	}
	if err := validateLibrary(libProfile(RuntimeBox, LibraryPick{Kind: LibraryKindPlugin, Name: "x"})); err != nil {
		t.Fatalf("a plugin pick: %v", err)
	}
	var old LibraryPick
	if err := json.Unmarshal([]byte(`{"kind":"plugin","name":"x","token":"t"}`), &old); err != nil {
		t.Fatal(err)
	}
	for name, pick := range map[string]LibraryPick{
		"tokens":    {Kind: LibraryKindPlugin, Name: "x", Tokens: []string{"t"}},
		"old token": old,
	} {
		t.Run(name, func(t *testing.T) {
			err := validateLibrary(libProfile(RuntimeBox, pick))
			var fe *FieldError
			if err == nil || !errors.As(err, &fe) || fe.Path != "library[0]" || !strings.Contains(err.Error(), "token") {
				t.Fatalf("validateLibrary = %v, want a library[0] token error", err)
			}
		})
	}
}

// An app is not a Library pick: it is turned on from the project's Apps block,
// so a pick of kind app is refused with those words (Task A4). The list of
// kinds a pick may name is pinned to the Library's own in
// internal/library.TestKindListsAgree.
func TestConfigRefusesAppPick(t *testing.T) {
	if LibraryKindApp != "app" {
		t.Fatalf("LibraryKindApp = %q", LibraryKindApp)
	}
	err := validateLibrary(libProfile(RuntimeBox, LibraryPick{Kind: LibraryKindApp, Name: "x"}))
	var fe *FieldError
	if err == nil || !errors.As(err, &fe) || fe.Path != "library[0]" {
		t.Fatalf("validateLibrary = %v, want a library[0] error", err)
	}
	if !strings.Contains(err.Error(), "apps are turned on from the project's Apps block") {
		t.Fatalf("error = %q", err)
	}
	if want := []string{"mcp", "skill", "plugin", "folder", "tool"}; !slices.Equal(LibraryPickKinds, want) {
		t.Fatalf("LibraryPickKinds = %v, want %v", LibraryPickKinds, want)
	}
}

func TestValidateLibraryFolderPick(t *testing.T) {
	picks := func(n int) []LibraryPick {
		out := make([]LibraryPick, n)
		for i := range out {
			out[i] = LibraryPick{Kind: LibraryKindFolder, Name: fmt.Sprintf("f%d", i)}
		}
		return out
	}
	if err := validateLibrary(libProfile(RuntimeBox, picks(8)...)); err != nil {
		t.Fatalf("eight folder picks: %v", err)
	}
	// Other kinds do not count against the folder cap.
	mixed := append(picks(8), LibraryPick{Kind: LibraryKindSkill, Name: "s"}, LibraryPick{Kind: LibraryKindMCP, Name: "m"})
	if err := validateLibrary(libProfile(RuntimeBox, mixed...)); err != nil {
		t.Fatalf("eight folders and two other picks: %v", err)
	}
	err := validateLibrary(libProfile(RuntimeBox, picks(9)...))
	want := fmt.Sprintf("A project can turn on at most 8 %ss.", box.ToolFolderKind)
	var fe *FieldError
	if err == nil || !errors.As(err, &fe) || fe.Path != "library" || err.Error() != want {
		t.Fatalf("nine folder picks: %v, want %q", err, want)
	}
	err = validateLibrary(libProfile(RuntimeBox, LibraryPick{Kind: LibraryKindFolder, Name: "f", Tokens: []string{"t"}}))
	if err == nil || !strings.Contains(err.Error(), "a token applies only to an mcp entry") {
		t.Fatalf("a token on a folder pick: %v", err)
	}
}

// A tool is a kind a project may pick; it takes no token, and the refusal of a
// kind nobody knows names every kind a pick may have.
func TestConfigLibraryToolPick(t *testing.T) {
	if LibraryKindTool != "tool" {
		t.Fatalf("LibraryKindTool = %q", LibraryKindTool)
	}
	if err := validateLibrary(libProfile(RuntimeBox, LibraryPick{Kind: LibraryKindTool, Name: "x"})); err != nil {
		t.Fatalf("a tool pick: %v", err)
	}
	err := validateLibrary(libProfile(RuntimeBox, LibraryPick{Kind: LibraryKindTool, Name: "x", Tokens: []string{"t"}}))
	var fe *FieldError
	if err == nil || !errors.As(err, &fe) || fe.Path != "library[0]" || !strings.Contains(err.Error(), "a token applies only to an mcp entry") {
		t.Fatalf("a token on a tool pick: %v", err)
	}
	err = validateLibrary(libProfile(RuntimeBox, LibraryPick{Kind: "widget", Name: "x"}))
	if err == nil || !strings.Contains(err.Error(), "(want mcp|skill|plugin|folder|tool)") {
		t.Fatalf("an unknown kind: %v", err)
	}
}

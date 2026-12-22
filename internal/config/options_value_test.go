package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestValidModelID(t *testing.T) {
	for s, want := range map[string]bool{
		"opus": true, "claude-opus-5-6": true, "opus[1m]": true, "claude-haiku-4-5-20251001": true,
		"a": true, strings.Repeat("a", 64): true,
		"": false, "-opus": false, "--model": false, "Claude-Opus": false, "opus 5": false,
		"opus;rm": false, "$(evil)": false, "a/b": false, "opus\n": false, strings.Repeat("a", 65): false,
	} {
		if got := ValidModelID(s); got != want {
			t.Errorf("ValidModelID(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestValidOptionValue(t *testing.T) {
	closed := OptionDef{Key: "effort", Type: OptEnum, Choices: []string{"low", "high"}}
	open := OptionDef{Key: "model", Type: OptEnum, Choices: []string{"opus"}, AllowCustom: true}
	flag := OptionDef{Key: "skip", Type: OptBool}
	for _, c := range []struct {
		name string
		def  OptionDef
		v    any
		want bool
	}{
		{"closed listed", closed, "low", true},
		{"closed unlisted id", closed, "claude-opus-5-6", false},
		{"closed non-string", closed, 3, false},
		{"open listed", open, "opus", true},
		{"open typed id", open, "claude-opus-5-6", true},
		{"open leading dash", open, "-x", false},
		{"open empty", open, "", false},
		{"open bool", open, true, false},
		{"open upper case", open, "Claude Opus 5.6", false},
		{"bool true", flag, true, true},
		{"bool string", flag, "true", false},
		{"unknown type", OptionDef{Key: "x", Type: "text"}, "a", false},
	} {
		if got := ValidOptionValue(c.def, c.v); got != c.want {
			t.Errorf("%s: ValidOptionValue(%v) = %v, want %v", c.name, c.v, got, c.want)
		}
	}
}

// allow_custom only means something on an enum; a bool that sets it is refused
// at load, naming the key.
func TestLoadRefusesAllowCustomOnBool(t *testing.T) {
	c, err := parseConfig([]byte(`{"bind_addr":"127.0.0.1:8899","options":[{"key":"skip","label":"Skip","type":"bool","flag":"--skip","allow_custom":true}],"agents":[{"name":"a","bin":"claude"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	err = c.Validate()
	if err == nil || !strings.Contains(err.Error(), `"skip"`) || !strings.Contains(err.Error(), "allow_custom") {
		t.Fatalf("err = %v, want a refusal naming the key and allow_custom", err)
	}
}

// A declared enum with allow_custom takes a typed id as an agent default and as
// a profile option; one without it still refuses the same id.
func TestValidateAcceptsCustomValueOnlyWhenAllowed(t *testing.T) {
	cfg := func(allow string) string {
		return `{"bind_addr":"127.0.0.1:8899","options":[{"key":"m","label":"M","type":"enum","choices":["a"],"flag":"--m"` + allow + `}],"agents":[{"name":"a","bin":"x","options":{"m":"claude-opus-5-6"}}]}`
	}
	c, err := parseConfig([]byte(cfg(`,"allow_custom":true`)))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("validate with allow_custom: %v", err)
	}
	defs := map[string]OptionDef{}
	for _, o := range c.Options {
		defs[o.Key] = o
	}
	if err := ValidateProfile(c.Agents[0], defs); err != nil {
		t.Fatalf("ValidateProfile with allow_custom: %v", err)
	}
	c, err = parseConfig([]byte(cfg(``)))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err == nil {
		t.Fatal("validate without allow_custom accepted a typed id")
	}
}

// Pins "every site": no enum membership check on a Choices slice may bypass
// ValidOptionValue. A line that is not a value validation must be shown to a
// human, not matched around.
func TestNoEnumCheckOutsideValidOptionValue(t *testing.T) {
	re := regexp.MustCompile(`(?:slices\.Contains|contains)\([A-Za-z0-9_.\[\]]+\.Choices`)
	var files []string
	for _, dir := range []string{".", filepath.Join("..", "launcher")} {
		fs, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, fs...)
	}
	if len(files) < 10 {
		t.Fatalf("guard found only %d files: wrong working directory?", len(files))
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || filepath.Base(f) == "options_value.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if re.MatchString(line) {
				t.Errorf("%s:%d checks an enum value outside ValidOptionValue: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// suggest names where the picker gets a list of suggested values. Only "" (none)
// and "models" mean anything; any other value is refused at load, naming the key.
func TestLoadRefusesUnknownSuggest(t *testing.T) {
	cfg := func(suggest string) string {
		return `{"bind_addr":"127.0.0.1:8899","options":[{"key":"m","label":"M","type":"enum","choices":["a"],"flag":"--m"` + suggest + `}],"agents":[{"name":"a","bin":"x"}]}`
	}
	c, err := parseConfig([]byte(cfg(`,"suggest":"nope"`)))
	if err != nil {
		t.Fatal(err)
	}
	err = c.Validate()
	if err == nil || !strings.Contains(err.Error(), `"m"`) || !strings.Contains(err.Error(), "suggest") {
		t.Fatalf("err = %v, want a refusal naming the key and suggest", err)
	}
	for _, ok := range []string{``, `,"suggest":""`, `,"suggest":"models"`} {
		c, err := parseConfig([]byte(cfg(ok)))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Validate(); err != nil {
			t.Errorf("suggest %q was refused: %v", ok, err)
		}
	}
}

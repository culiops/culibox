package manifest

import (
	"strings"
	"testing"
	"testing/fstest"
)

// validateWithSchema runs Validate on the fixture app with this output schema
// and returns the error text ("" when the app passes).
func validateWithSchema(t *testing.T, schema string) string {
	t.Helper()
	m, files := loadFixture(t)
	files["schemas/think.json"] = &fstest.MapFile{Data: []byte(schema)}
	if err := Validate(m, files); err != nil {
		return err.Error()
	}
	return ""
}

// What the agent CLI (Claude Code 2.1.345, Ajv draft-07 strict) refuses at
// --json-schema must be refused at validation, with the first offending place
// and the fix named.
func TestSchemaDialectRefusals(t *testing.T) {
	const fix = "draft-07"
	cases := []struct {
		name, schema string
		want         []string
	}{
		{"2020-12", `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}`, []string{`"$schema"`, "draft 2020-12", "remove the", "http://json-schema.org/draft-07/schema#"}},
		{"2019-09", `{"$schema":"https://json-schema.org/draft/2019-09/schema","type":"object"}`, []string{`"$schema"`, "draft 2019-09", fix}},
		{"draft-04", `{"$schema":"http://json-schema.org/draft-04/schema#","type":"object"}`, []string{`"$schema"`, "draft-04", fix}},
		{"draft-07 https", `{"$schema":"https://json-schema.org/draft-07/schema#","type":"object"}`, []string{`"$schema"`, "https", fix}},
		{"$schema not a string", `{"$schema":7,"type":"object"}`, []string{`"$schema"`, fix}},
		{"prefixItems", `{"type":"array","prefixItems":[{"type":"string"}]}`, []string{`"prefixItems"`, "the top level", "items as an array for tuples", "dependencies for dependentRequired"}},
		{"unevaluatedProperties", `{"type":"object","unevaluatedProperties":false}`, []string{`"unevaluatedProperties"`}},
		{"unevaluatedItems", `{"type":"array","unevaluatedItems":false}`, []string{`"unevaluatedItems"`}},
		{"dependentRequired", `{"type":"object","dependentRequired":{"a":["b"]}}`, []string{`"dependentRequired"`}},
		{"dependentSchemas", `{"type":"object","dependentSchemas":{"a":{}}}`, []string{`"dependentSchemas"`}},
		{"minContains", `{"type":"array","contains":{},"minContains":2}`, []string{`"minContains"`}},
		{"maxContains", `{"type":"array","contains":{},"maxContains":2}`, []string{`"maxContains"`}},
		{"$anchor", `{"$anchor":"a"}`, []string{`"$anchor"`}},
		{"$dynamicAnchor", `{"$dynamicAnchor":"a"}`, []string{`"$dynamicAnchor"`}},
		{"$dynamicRef", `{"$dynamicRef":"#a"}`, []string{`"$dynamicRef"`}},
		{"$recursiveAnchor", `{"$recursiveAnchor":true}`, []string{`"$recursiveAnchor"`}},
		{"unknown foo", `{"type":"object","foo":1}`, []string{`"foo"`, "the top level"}},
		{"unknown x-foo", `{"type":"object","x-foo":1}`, []string{`"x-foo"`}},
		{"deprecated", `{"type":"object","deprecated":true}`, []string{`"deprecated"`}},
		{"contentSchema", `{"type":"string","contentSchema":{}}`, []string{`"contentSchema"`}},
		{"$vocabulary", `{"$vocabulary":{}}`, []string{`"$vocabulary"`}},
		{"nullable", `{"type":"string","nullable":true}`, []string{`"nullable"`}},
		{"nested in properties", `{"type":"object","properties":{"x":{"type":"array","prefixItems":[]}}}`, []string{`"prefixItems"`, "/properties/x"}},
		{"nested in items", `{"type":"array","items":{"type":"object","foo":1}}`, []string{`"foo"`, "/items"}},
		{"nested in items array", `{"type":"array","items":[{"type":"string"},{"foo":1}]}`, []string{`"foo"`, "/items/1"}},
		{"nested in allOf", `{"allOf":[{"type":"object"},{"foo":1}]}`, []string{`"foo"`, "/allOf/1"}},
		{"nested in definitions", `{"definitions":{"a":{"foo":1}}}`, []string{`"foo"`, "/definitions/a"}},
		{"nested in $defs", `{"$defs":{"a":{"foo":1}}}`, []string{`"foo"`, "/$defs/a"}},
		{"nested in dependencies", `{"dependencies":{"a":{"foo":1}}}`, []string{`"foo"`, "/dependencies/a"}},
		{"nested in if then else", `{"if":{},"then":{},"else":{"foo":1}}`, []string{`"foo"`, "/else"}},
		{"pointer escapes", `{"properties":{"a/b~c":{"foo":1}}}`, []string{`"foo"`, "/properties/a~1b~0c"}},
		{"nested $schema 2020-12", `{"type":"object","properties":{"x":{"$schema":"https://json-schema.org/draft/2020-12/schema","$id":"http://example.com/x","type":"string"}}}`, []string{`"$schema"`, "/properties/x", "draft 2020-12", "remove the", "http://json-schema.org/draft-07/schema#"}},
		{"nested $schema x", `{"definitions":{"a":{"$schema":"x"}}}`, []string{`"$schema"`, "/definitions/a", `"x"`, "remove the"}},
		{"nested $schema not a string", `{"items":{"$schema":1}}`, []string{`"$schema"`, "/items", "remove the"}},
		{"not an object true", `true`, []string{"JSON object"}},
		{"not an object list", `[]`, []string{"JSON object"}},
		{"remote ref", `{"$ref":"https://example.com/s.json"}`, []string{"self-contained"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := validateWithSchema(t, c.schema)
			if got == "" {
				t.Fatalf("Validate accepted %s", c.schema)
			}
			for _, w := range append([]string{`step "think"`, "output_schema"}, c.want...) {
				if !strings.Contains(got, w) {
					t.Errorf("error lacks %q:\n%s", w, got)
				}
			}
		})
	}
}

// The first problem only, and the same one every time.
func TestSchemaDialectFirstProblemOnly(t *testing.T) {
	const s = `{"$schema":"https://json-schema.org/draft/2020-12/schema","foo":1,"bar":2}`
	got := validateWithSchema(t, s)
	if !strings.Contains(got, "2020-12") || strings.Contains(got, `"foo"`) || strings.Contains(got, `"bar"`) {
		t.Fatalf("want the $schema problem only: %s", got)
	}
	const u = `{"zeta":1,"alpha":2,"mid":3}`
	for i := 0; i < 20; i++ {
		if got := validateWithSchema(t, u); !strings.Contains(got, `"alpha"`) || strings.Contains(got, `"zeta"`) {
			t.Fatalf("run %d: want alpha first: %s", i, got)
		}
	}
}

// The whole draft-07 vocabulary in one schema passes Validate and compiles.
const draft07Everything = `{
  "$schema": "http://json-schema.org/draft-07/schema#",
  "$id": "http://example.com/root.json",
  "$comment": "c", "title": "t", "description": "d", "default": {}, "examples": [{}],
  "readOnly": true, "writeOnly": false,
  "type": "object",
  "enum": [{"a": 1}, null],
  "const": null,
  "required": ["a"],
  "properties": {
    "a": {"type": "string", "minLength": 1, "maxLength": 9, "pattern": "^x", "format": "bogus", "contentEncoding": "base64", "contentMediaType": "text/plain"},
    "n": {"type": "number", "minimum": 0, "maximum": 9, "exclusiveMinimum": 0, "exclusiveMaximum": 10, "multipleOf": 1},
    "l": {"type": "array", "items": {"type": "string"}, "contains": {"type": "string"}, "minItems": 0, "maxItems": 5, "uniqueItems": true},
    "t": {"type": "array", "items": [{"type": "string"}, {"type": "number"}], "additionalItems": false},
    "b": true,
    "c": false,
    "d": {"$ref": "#/definitions/d"},
    "e": {"$ref": "#/$defs/e"}
  },
  "patternProperties": {"^p": {"type": "string"}},
  "additionalProperties": {"type": "string"},
  "propertyNames": {"pattern": "^[a-z]"},
  "minProperties": 0, "maxProperties": 50,
  "dependencies": {"a": ["n"], "n": {"required": ["a"]}},
  "definitions": {"d": {"type": "string"}},
  "$defs": {"e": {"type": "string"}},
  "allOf": [{"type": "object"}], "anyOf": [{"type": "object"}], "oneOf": [{"type": "object"}],
  "not": {"type": "string"},
  "if": {"type": "object"}, "then": {"type": "object"}, "else": {"type": "object"}
}`

func TestSchemaDialectAcceptsWholeDraft07(t *testing.T) {
	if got := validateWithSchema(t, draft07Everything); got != "" {
		t.Fatalf("Validate refused the draft-07 vocabulary: %s", got)
	}
	if _, err := CompileSchema([]byte(draft07Everything)); err != nil {
		t.Fatalf("CompileSchema: %v", err)
	}
	for _, s := range []string{
		`{"properties":{"x":{"$schema":"http://json-schema.org/draft-07/schema#","type":"string"}}}`,
		`{"definitions":{"a":{"$schema":"http://json-schema.org/draft-07/schema"}}}`,
		`{"$schema":"http://json-schema.org/draft-07/schema"}`,
		`{"type":"object"}`,
		`{}`,
	} {
		if got := validateWithSchema(t, s); got != "" {
			t.Errorf("Validate refused %s: %s", s, got)
		}
	}
}

// Keyword names as property names, and as data, are not keywords.
func TestSchemaDialectKeywordNamesAsData(t *testing.T) {
	const s = `{
  "type": "object",
  "properties": {
    "prefixItems": {"type": "string", "default": "prefixItems", "examples": [{"unevaluatedProperties": 1}]},
    "foo": {"enum": [{"dependentRequired": 1}, "$anchor"], "const": {"foo": 1}}
  },
  "patternProperties": {"^minContains$": {"type": "string"}},
  "required": ["prefixItems"],
  "default": {"nullable": true},
  "definitions": {"$anchor": {"type": "string"}},
  "dependencies": {"foo": ["prefixItems"]}
}`
	if got := validateWithSchema(t, s); got != "" {
		t.Fatalf("Validate refused keyword names used as data: %s", got)
	}
}

// $defs and $ref compile under the draft-07 default, with no $schema line.
func TestCompileSchemaDefaultsToDraft07(t *testing.T) {
	sch, err := CompileSchema([]byte(`{"type":"object","properties":{"x":{"$ref":"#/$defs/s"}},"$defs":{"s":{"type":"string"}}}`))
	if err != nil {
		t.Fatalf("$defs + $ref: %v", err)
	}
	if err := sch.Validate(map[string]any{"x": "ok"}); err != nil {
		t.Errorf("valid value refused: %v", err)
	}
	if err := sch.Validate(map[string]any{"x": 1}); err == nil {
		t.Error("a number passed a $ref'd string schema")
	}
	// draft-07 reads "items" as a list (tuples) and "dependencies"; 2020-12 would not.
	tup, err := CompileSchema([]byte(`{"type":"array","items":[{"type":"string"},{"type":"number"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := tup.Validate([]any{"a", float64(1)}); err != nil {
		t.Errorf("tuple refused: %v", err)
	}
	if err := tup.Validate([]any{float64(1), "a"}); err == nil {
		t.Error("items as an array was not read as a tuple: the default dialect is not draft-07")
	}
	dep, err := CompileSchema([]byte(`{"type":"object","dependencies":{"a":["b"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := dep.Validate(map[string]any{"a": 1}); err == nil {
		t.Error("dependencies was not enforced: the default dialect is not draft-07")
	}
}

// Measured: under draft-07 the compiler asserts "format" for the formats it
// knows (email, date-time, ...) and lets one it does not know through.
func TestCompileSchemaFormatUnderDraft07(t *testing.T) {
	sch, err := CompileSchema([]byte(`{"type":"object","properties":{"e":{"type":"string","format":"email"},"z":{"type":"string","format":"bogus"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	asserted := sch.Validate(map[string]any{"e": "not-an-email"}) != nil
	t.Logf("format email asserted under draft-07 default: %v", asserted)
	if !asserted {
		t.Error("format is not asserted under draft-07 (the report must say so)")
	}
	if err := sch.Validate(map[string]any{"z": "anything"}); err != nil {
		t.Errorf("an unknown format refused: %v", err)
	}
}

// A hostile file cannot stall the walk: deep nesting is refused at a bound.
func TestSchemaDialectDepthBound(t *testing.T) {
	deep := func(n int) string {
		return strings.Repeat(`{"not":`, n) + `{}` + strings.Repeat(`}`, n)
	}
	if got := validateWithSchema(t, deep(60)); got != "" {
		t.Errorf("60 levels refused: %s", got)
	}
	got := validateWithSchema(t, deep(3000))
	if !strings.Contains(got, "64 levels") {
		t.Errorf("3000 levels: %s", got)
	}
}

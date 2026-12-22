package manifest

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"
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

// What the agent CLI (Claude Code 2.1.345 and again 2.1.354, Ajv draft-07
// strict) refuses at --json-schema must be refused at validation, with the
// first offending place and the fix named.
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
		{"remote ref", `{"$ref":"https://example.com/s.json"}`, []string{"a $ref may point only at an entry of the top-level definitions"}},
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

// The walk is depth-bounded: deep nesting is refused at 64 levels.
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

// Item 1: structure forms Ajv strict mode refuses and the Go compiler takes
// (measured on Claude Code 2.1.345, 2026-12-19; same result on 2.1.354,
// 2026-12-22).
func TestSchemaDialectStructureRefusals(t *testing.T) {
	cases := []struct {
		name, schema string
		want         []string
	}{
		{"if alone", `{"if":{"type":"object"}}`, []string{`"if"`, "the top level", "add a then or else, or remove the if"}},
		{"if alone nested", `{"properties":{"a":{"if":{}}}}`, []string{`"if"`, "/properties/a", "add a then or else, or remove the if"}},
		{"then alone", `{"then":{"type":"object"}}`, []string{`"then"`, "add an if, or remove the then"}},
		{"else alone", `{"else":{"type":"object"}}`, []string{`"else"`, "add an if, or remove the else"}},
		{"then and else without if", `{"then":{},"else":{}}`, []string{"add an if"}},
		{"additionalItems with items object", `{"type":"array","items":{"type":"string"},"additionalItems":false}`, []string{`"additionalItems"`, "only works with items as an array", "remove it or make items an array"}},
		{"additionalItems with no items", `{"properties":{"l":{"type":"array","additionalItems":{"type":"string"}}}}`, []string{`"additionalItems"`, "/properties/l", "only works with items as an array"}},
		{"empty enum", `{"properties":{"a":{"enum":[]}}}`, []string{`"enum"`, "/properties/a", "at least one value"}},
		// santhosh's draft-07 metaschema refuses these too: no code needed, pinned here.
		{"required with duplicates", `{"required":["a","a"]}`, nil},
		{"type with duplicates", `{"type":["string","string"]}`, nil},
		{"unknown type name", `{"type":"strng"}`, nil},
		{"$ref to a missing local target", `{"properties":{"a":{"$ref":"#/definitions/nope"}}}`, nil},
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
	for _, ok := range []string{
		`{"if":{},"then":{}}`, `{"if":{},"else":{}}`, `{"if":{},"then":{},"else":{}}`,
		`{"type":"array","items":[{"type":"string"}],"additionalItems":false}`,
		`{"enum":[null]}`,
		`{"properties":{"if":{"type":"string"},"then":{},"enum":{"type":"array"}}}`, // names, not keywords
		`{"default":{"if":1,"then":2,"enum":[]}}`,
		`{"type":"string","minLength":5,"maxLength":2,"format":"bogus"}`,
	} {
		if got := validateWithSchema(t, ok); got != "" {
			t.Errorf("Validate refused %s: %s", ok, got)
		}
	}
}

func patternSchema(p string) string {
	b, _ := json.Marshal(p)
	return `{"type":"object","properties":{"x":{"type":"string","pattern":` + string(b) + `}}}`
}

// Item 2: a pattern is read by the agent as JavaScript (new RegExp(p, "u")) and
// by the engine as Go RE2. Only the grammar both read the same way is accepted.
func TestSchemaDialectPatternRefusals(t *testing.T) {
	refused := []struct{ pat, frag string }{
		{`(?i)abc`, `(?i`}, {`(?P<n>x)`, `(?P`}, {`(?=a)`, `(?=`}, {`(?!a)`, `(?!`}, {`(?<=a)b`, `(?<`}, {`(?<n>x)`, `(?<`},
		{`\pL`, `\p`}, {`a\z`, `\z`}, {`a\Z`, `\Z`}, {`\_`, `\_`}, {`^a\-b$`, `\-`}, {`\x{41}`, `\x{`}, {`\Qa\E`, `\Q`}, {`\Aabc`, `\A`},
		{`[[:alpha:]]`, `[`}, {`a]`, `]`}, {`]`, `]`}, {`{`, `{`}, {`a{2`, `{`}, {`a{,3}`, `{`}, {`a}`, `}`}, {`\8`, `\8`}, {`\1`, `\1`},
		{`\cA`, `\c`}, {`\u0041`, `\u`}, {`\x4`, `\x`}, {`\pL`, `\p`}, {`a\`, `\`},
		{`[a`, `[`}, {`[]a]`, `[`}, {`[^]a]`, `[`}, {`[a\b]`, `\b`}, {`[\_]`, `\_`}, {`[a[b]`, `[`}, {`[\cA]`, `\c`},
		{`^*`, `^*`}, {`$+`, `$+`}, {`\b?`, `\b?`},
	}
	for _, c := range refused {
		t.Run("refused "+c.pat, func(t *testing.T) {
			got := validateWithSchema(t, patternSchema(c.pat))
			if got == "" {
				t.Fatalf("Validate accepted pattern %q", c.pat)
			}
			for _, w := range []string{"pattern at /properties/x uses", "agent (JavaScript) and the engine (Go) read differently", `use only literal characters`, `\xHH`, `\p{Xx}`} {
				if !strings.Contains(got, w) {
					t.Errorf("error lacks %q:\n%s", w, got)
				}
			}
			if !strings.Contains(got, `"`+c.frag) {
				t.Errorf("error does not name %q:\n%s", c.frag, got)
			}
		})
	}
	accepted := []string{
		`\p{L}`, `\P{Lu}`, `^[a-z\-]+$`, `\x41`, `^\d+(\.\d+)?$`, `[\w.-]+@[\w.-]+`, `a/b`, `\/`, `(?:ab)+?`,
		`^[^\]]*$`, `[\d\s]`, `[a-z0-9_]{2,8}`, `a{3}`, `a{3,}?`, `x*?`, `^(a|b)$`, `[\p{L}\-]`, `\bword\b`, `[\n\r\t]`,
		`[^a^]`, `[-a]`, `[a-]`, ``, `\{\}`, `-,;:=!<>@#%&~'"`,
	}
	for _, p := range accepted {
		if got := validateWithSchema(t, patternSchema(p)); got != "" {
			t.Errorf("Validate refused pattern %q: %s", p, got)
		}
	}
}

// pattern in a position that is not a keyword is data, not checked.
func TestSchemaDialectPatternPositions(t *testing.T) {
	const bad = `(?i)abc`
	pb, _ := json.Marshal(bad)
	if got := validateWithSchema(t, `{"properties":{"pattern":{"type":"string"}},"default":{"pattern":`+string(pb)+`},"enum":[{"pattern":`+string(pb)+`}]}`); got != "" {
		t.Errorf("a property named pattern, or data holding one, was checked: %s", got)
	}
	got := validateWithSchema(t, `{"patternProperties":{`+string(pb)+`:{"type":"string"}}}`)
	if !strings.Contains(got, "/patternProperties/(?i)abc") || !strings.Contains(got, `"(?i`) {
		t.Errorf("patternProperties key: %s", got)
	}
	got = validateWithSchema(t, `{"patternProperties":{"^ok$":{"type":"string"},"a/b":{"patternProperties":{"x\\z":{}}}}}`)
	if !strings.Contains(got, "/patternProperties/a~1b/patternProperties/x\\z") {
		t.Errorf("nested patternProperties key: %s", got)
	}
	got = validateWithSchema(t, `{"propertyNames":{"pattern":"(?i)a"}}`)
	if !strings.Contains(got, "pattern at /propertyNames uses") {
		t.Errorf("propertyNames.pattern: %s", got)
	}
	if got := validateWithSchema(t, `{"propertyNames":{"pattern":"^[a-z]+$"},"patternProperties":{"^x_":{}}}`); got != "" {
		t.Errorf("good propertyNames/patternProperties refused: %s", got)
	}
}

// M6: when the compiler (not a dialect check) refuses, the words say the schema
// is not valid draft-07 and keep the compiler's own text.
func TestSchemaCompileErrorSaysDraft07(t *testing.T) {
	got := validateWithSchema(t, `{"type":"object","required":"a"}`)
	if !strings.Contains(got, "is not a valid draft-07 JSON Schema") || !strings.Contains(got, "required") {
		t.Errorf("got %s", got)
	}
}

// Item 3: keywords beside $ref are ignored by the engine's draft-07 check but
// applied by the agent: refuse, say to use allOf.
func TestSchemaDialectRefSiblings(t *testing.T) {
	const withSiblings = `{"definitions":{"s":{"type":"string"}},"properties":{"a":{"$ref":"#/definitions/s","maxLength":3}}}`
	got := validateWithSchema(t, withSiblings)
	for _, w := range []string{`"$ref"`, "/properties/a", `"maxLength"`, "put $ref and the other keywords in an allOf"} {
		if !strings.Contains(got, w) {
			t.Errorf("error lacks %q:\n%s", w, got)
		}
	}
	const viaAllOf = `{"definitions":{"s":{"type":"string"}},"properties":{"a":{"allOf":[{"$ref":"#/definitions/s"},{"maxLength":3}]}}}`
	if got := validateWithSchema(t, viaAllOf); got != "" {
		t.Fatalf("the allOf form refused: %s", got)
	}
	sch, err := CompileSchema([]byte(viaAllOf))
	if err != nil {
		t.Fatal(err)
	}
	if err := sch.Validate(map[string]any{"a": "abc"}); err != nil {
		t.Errorf("short value refused: %v", err)
	}
	if err := sch.Validate(map[string]any{"a": "abcd"}); err == nil {
		t.Error("the maxLength beside the $ref in the allOf form is not enforced")
	}
	for _, ok := range []string{
		`{"definitions":{"s":{}},"properties":{"a":{"$ref":"#/definitions/s","$comment":"c","title":"t","description":"d","default":"x","examples":["y"],"readOnly":true,"writeOnly":false,"$schema":"http://json-schema.org/draft-07/schema#"}}}`,
		`{"definitions":{"s":{}},"$defs":{},"$ref":"#/definitions/s","$schema":"http://json-schema.org/draft-07/schema#"}`,
	} {
		if got := validateWithSchema(t, ok); got != "" {
			t.Errorf("annotations beside $ref refused: %s", got)
		}
	}
	for _, kw := range []string{`"type":"string"`, `"enum":["a"]`, `"pattern":"^a"`, `"properties":{}`, `"required":[]`, `"minimum":1`, `"if":{}`, `"not":{}`} {
		if got := validateWithSchema(t, `{"definitions":{"s":{}},"properties":{"a":{"$ref":"#/definitions/s",`+kw+`}}}`); !strings.Contains(got, "allOf") {
			t.Errorf("%s beside $ref accepted: %q", kw, got)
		}
	}
}

// Item 4: the dialect check fails closed. A number out of float64 range must not
// switch it off, and a document it cannot read is refused.
func TestSchemaDialectFailsClosed(t *testing.T) {
	for _, s := range []string{
		`{"$schema":"https://json-schema.org/draft/2020-12/schema","maxItems":1e400}`,
		`{"type":"array","prefixItems":[],"default":1e400}`,
		`{"properties":{"a":{"$schema":"https://json-schema.org/draft/2020-12/schema"}},"default":-1e999}`,
		`{"foo":1,"maximum":1e400}`,
	} {
		if got := validateWithSchema(t, s); got == "" {
			t.Errorf("Validate accepted %s", s)
		}
	}
	// Big numbers alone are fine in draft-07.
	if got := validateWithSchema(t, `{"type":"number","maximum":1e300,"default":1e300}`); got != "" {
		t.Errorf("a big number refused: %s", got)
	}
	for _, s := range []string{`{`, ``, `nope`, `{"a":1} {"b":2}`, `{"a":1}x`} {
		got := validateWithSchema(t, s)
		if !strings.Contains(got, "not valid JSON") {
			t.Errorf("%q: want a not valid JSON refusal: %s", s, got)
		}
	}
}

// Fix wave 2, A: a deliberately small reference dialect. $id is refused, and a
// $ref may point only at an entry of the top-level definitions (or $defs) that
// exists; the references among definitions have no cycle.
func TestSchemaRefDialectRefusals(t *testing.T) {
	const refWords = "a $ref may point only at an entry of the top-level definitions (or $defs), like #/definitions/name"
	defs := `"definitions":{"a":{"type":"string"},"a/b":{"type":"string"}}`
	cases := []struct {
		name, schema string
		want         []string
	}{
		{"$id at the root", `{"$id":"http://x.test/s.json"}`, []string{`"$id"`, "the top level", `remove "$id": the agent and the engine resolve it differently`}},
		{"$id nested", `{"properties":{"a":{"$id":"http://x.test/a.json"}}}`, []string{`"$id"`, "/properties/a", `remove "$id"`}},
		{"$id anchor", `{"definitions":{"d1":{"$id":"#d1","type":"string"}}}`, []string{`"$id"`, "/definitions/d1"}},
		{"ref to #", `{"properties":{"a":{"$ref":"#"}}}`, []string{"/properties/a", refWords}},
		{"ref to a property", `{"properties":{"a":{"type":"string"},"b":{"$ref":"#/properties/a"}}}`, []string{refWords}},
		{"ref into default", `{"properties":{"a":{"$ref":"#/default"}},"default":{"x":1}}`, []string{refWords}},
		{"ref into enum", `{"properties":{"a":{"$ref":"#/enum/0"}},"enum":[{"foo":1}]}`, []string{refWords}},
		{"ref below a definition", `{` + defs + `,"properties":{"a":{"$ref":"#/definitions/a/properties/b"}}}`, []string{refWords}},
		{"ref to an anchor", `{` + defs + `,"properties":{"a":{"$ref":"#a"}}}`, []string{refWords}},
		{"ref to a URL", `{"properties":{"a":{"$ref":"http://x.test/s.json#/definitions/a"}}}`, []string{refWords}},
		{"ref to a missing definition", `{` + defs + `,"properties":{"a":{"$ref":"#/definitions/nope"}}}`, []string{"/properties/a", refWords}},
		{"ref to a missing $defs entry", `{"properties":{"a":{"$ref":"#/$defs/nope"}}}`, []string{refWords}},
		{"ref to the wrong holder", `{` + defs + `,"properties":{"a":{"$ref":"#/$defs/a"}}}`, []string{refWords}},
		{"nested definitions", `{"properties":{"a":{"definitions":{"x":{}}}}}`, []string{`"definitions"`, "/properties/a", "put definitions at the top level"}},
		{"nested $defs", `{"items":{"$defs":{"x":{}}}}`, []string{`"$defs"`, "/items", "put definitions at the top level"}},
		{"a definition refers to itself", `{"definitions":{"a":{"type":"array","items":{"$ref":"#/definitions/a"}}}}`, []string{`"a"`, "a $ref may not lead back to the definition it is in; write the shape out to a fixed depth"}},
		{"two definitions refer to each other", `{"definitions":{"a":{"$ref":"#/definitions/b"},"b":{"items":{"$ref":"#/definitions/a"}}}}`, []string{"a $ref may not lead back to the definition it is in"}},
		{"a cycle through $defs", `{"definitions":{"a":{"allOf":[{"$ref":"#/$defs/b"}]}},"$defs":{"b":{"not":{"$ref":"#/definitions/a"}}}}`, []string{"a $ref may not lead back"}},
		// The re-review's measured bypasses.
		{"recursive items with two $ref #", `{"type":"array","items":{"allOf":[{"$ref":"#"},{"$ref":"#"}]}}`, []string{refWords}},
		{"anchor chain", `{"definitions":{"d0":{"$id":"#d0"},"d1":{"$id":"#d1","allOf":[{"$ref":"#d0"},{"$ref":"#d0"}]}}}`, []string{`"$id"`}},
		{"ref through a nested $id", `{"definitions":{"d0":{"type":"integer"}},"properties":{"x":{"$id":"http://x.test/s.json","allOf":[{"$ref":"#/definitions/d0"}]}}}`, []string{`"$id"`}},
		{"ref to a URL with a base", `{"definitions":{"d0":{"type":"integer"}},"allOf":[{"$ref":"http://x.test/s.json#/definitions/d0"}]}`, []string{refWords}},
		{"ref into default with junk", `{"properties":{"a":{"$ref":"#/default"}},"default":{"foo":1,"pattern":"(?i)a","prefixItems":[],"if":{}}}`, []string{refWords}},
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
	for _, ok := range []string{
		`{"definitions":{"a":{"type":"string"}},"properties":{"x":{"$ref":"#/definitions/a"},"y":{"$ref":"#/definitions/a"}}}`,
		`{"$defs":{"b":{"type":"integer"}},"properties":{"x":{"$ref":"#/$defs/b"}}}`,
		`{"definitions":{"a/b":{"type":"string"},"c~d":{"type":"string"}},"properties":{"x":{"$ref":"#/definitions/a~1b"},"y":{"$ref":"#/definitions/c~0d"}}}`,
		// a few shared definitions, one referring to another (a DAG)
		`{"definitions":{"id":{"type":"string","pattern":"^[a-z]+$"},"pair":{"type":"object","properties":{"a":{"$ref":"#/definitions/id"},"b":{"$ref":"#/definitions/id"}}},"list":{"type":"array","items":{"$ref":"#/definitions/pair"}}},"type":"object","properties":{"l":{"$ref":"#/definitions/list"},"p":{"$ref":"#/definitions/pair"}}}`,
		`{"definitions":{"a":{"type":"string"}},"$ref":"#/definitions/a"}`,
		`{"properties":{"id":{"type":"string"},"$id":{"type":"string"}},"default":{"$id":"x","$ref":"#"},"required":["$id"]}`,
	} {
		if got := validateWithSchema(t, ok); got != "" {
			t.Errorf("Validate refused %s: %s", ok, got)
		}
	}
}

// Every definition is a schema position: the dialect checks reach inside it.
func TestSchemaDefinitionsAreWalked(t *testing.T) {
	for _, holder := range []string{"definitions", "$defs"} {
		for name, in := range map[string]string{
			"prefixItems": `{"prefixItems":[]}`,
			"lone if":     `{"if":{}}`,
			"bad pattern": `{"pattern":"(?i)a"}`,
			"ref sibling": `{"$ref":"#/` + holder + `/ok","maxLength":3}`,
			"2020 schema": `{"$schema":"https://json-schema.org/draft/2020-12/schema"}`,
		} {
			got := validateWithSchema(t, `{"`+holder+`":{"ok":{"type":"string"},"bad":`+in+`}}`)
			if got == "" || !strings.Contains(got, "/"+holder+"/bad") && name != "2020 schema" {
				t.Errorf("%s in %s: %q", name, holder, got)
			}
		}
	}
}

// validateWithin is validateWithSchema with a deadline: a Validate that does not
// return in time fails the test (its goroutine is left behind).
func validateWithin(t *testing.T, schema string, limit time.Duration) string {
	t.Helper()
	m, files := loadFixture(t)
	files["schemas/think.json"] = &fstest.MapFile{Data: []byte(schema)}
	done := make(chan string, 1)
	go func() {
		if err := Validate(m, files); err != nil {
			done <- err.Error()
			return
		}
		done <- ""
	}()
	select {
	case got := <-done:
		return got
	case <-time.After(limit):
		t.Fatalf("Validate did not return within %v", limit)
		return ""
	}
}

// What Validate bounds (see the comment above maxSchemaDepth): the walk depth,
// the data keywords it never reads as a schema, acyclic refs to top-level
// definitions and the 10,000 expanded parts. It does NOT bound a pattern's
// compiled size, an enum's length or a wide anyOf (F4). The exponential cases
// below took 20+ s before the bounds and never end without them, so each
// Validate call gets a generous deadline (a loaded machine under -race is
// slower, but not 100x) and a call that does not return fails the test.
func TestSchemaValidateIsFast(t *testing.T) {
	deep := strings.Repeat(`{"not":`, 3000) + `{}` + strings.Repeat(`}`, 3000)
	chain := func(k int) string {
		var b strings.Builder
		b.WriteString(`{"definitions":{"d0":{"type":"integer"}`)
		for i := 1; i <= k; i++ {
			fmt.Fprintf(&b, `,"d%d":{"allOf":[{"$ref":"#/definitions/d%d"},{"$ref":"#/definitions/d%d"}]}`, i, i-1, i-1)
		}
		fmt.Fprintf(&b, `},"allOf":[{"$ref":"#/definitions/d%d"}]}`, k)
		return b.String()
	}
	long := func(k int) string { // one reference each: linear, not exponential
		var b strings.Builder
		b.WriteString(`{"definitions":{"d0":{"type":"integer"}`)
		for i := 1; i <= k; i++ {
			fmt.Fprintf(&b, `,"d%d":{"allOf":[{"$ref":"#/definitions/d%d"}]}`, i, i-1)
		}
		fmt.Fprintf(&b, `},"allOf":[{"$ref":"#/definitions/d%d"}]}`, k)
		return b.String()
	}
	cases := []struct {
		name, schema, want string
	}{
		{"3000 levels under default, referenced", `{"properties":{"a":{"$ref":"#/default"}},"default":` + deep + `}`, "a $ref may point only at"},
		{"3000 levels under default, not referenced", `{"type":"object","default":` + deep + `}`, ""},
		{"3000 levels in a definition", `{"definitions":{"a":` + deep + `}}`, "64 levels"},
		{"2^20 chain", chain(20), "expands to more than 10000 parts through $ref"},
		{"2^300 chain", chain(300), "expands to more than 10000 parts through $ref"},
		{"a long acyclic chain refers once each", long(150), ""},
		{"a longer one, still linear", long(1000), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := validateWithin(t, c.schema, 10*time.Second)
			if c.want == "" && got != "" || !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
	if got := validateWithSchema(t, chain(5)); got != "" {
		t.Errorf("a small chain refused: %s", got)
	}
}

// Fix wave 2, B: more of the pattern grammar. A class escape is not a range
// end; \p names are the General_Category names both engines know.
func TestSchemaPatternRangesAndProperties(t *testing.T) {
	const rangeFix = "put the - first or last in the class, or escape it as \\-"
	for _, pat := range []string{`[\w-.]`, `[\d-z]`, `[a-\d]`, `[\p{L}-z]`, `[\s-a]`, `[\W-a]`, `[a-\p{L}]`, `^[\w-\.]+@([\w-]+\.)+[\w-]{2,4}$`} {
		got := validateWithSchema(t, patternSchema(pat))
		if !strings.Contains(got, rangeFix) || !strings.Contains(got, "pattern at /properties/x uses") {
			t.Errorf("%q: %s", pat, got)
		}
	}
	const catFix = "L Lu Ll Lt Lm Lo M Mn Mc Me N Nd Nl No P Pc Pd Ps Pe Pi Pf Po S Sm Sc Sk So Z Zs Zl Zp C Cc Cf Co Cs"
	for _, pat := range []string{`\p{Yi}`, `\P{yi}`, `[\p{Yi}]`, `\p{l}`, `\p{lu}`, `\p{Greek}`, `\p{Letter}`, `\P{Lowercase_Letter}`, `\p{LC}`, `\p{Cn}`, `\p{}`} {
		got := validateWithSchema(t, patternSchema(pat))
		if !strings.Contains(got, catFix) || !strings.Contains(got, "case-sensitive") {
			t.Errorf("%q: %s", pat, got)
		}
	}
	for _, name := range strings.Fields(catFix) {
		for _, pat := range []string{`\p{` + name + `}`, `\P{` + name + `}`, `[\p{` + name + `}x]`} {
			if got := validateWithSchema(t, patternSchema(pat)); got != "" {
				t.Errorf("%q refused: %s", pat, got)
			}
		}
	}
	// What JavaScript accepts (measured with node, u flag): a class escape next to a literal -.
	for _, pat := range []string{`[\w-]`, `[-\w]`, `[a-z\d-]`, `[\-\w]`, `[a-z-\d]`, `[\w.-]+@[\w.-]+`, `[+-]`, `[a-z0-9_-]`, `[\s-]`} {
		if got := validateWithSchema(t, patternSchema(pat)); got != "" {
			t.Errorf("%q refused: %s", pat, got)
		}
	}
	// \S inside a class is read differently by the two engines.
	for _, pat := range []string{`[\S]`, `[^\S]`, `[a\S]`} {
		got := validateWithSchema(t, patternSchema(pat))
		if !strings.Contains(got, `\S inside a [...] class is read differently; use a negated class instead`) {
			t.Errorf("%q: %s", pat, got)
		}
	}
	for _, pat := range []string{`\S+`, `[^\s]`, `[\s,]`, `^\s*$`, `.`, `[.]`} {
		if got := validateWithSchema(t, patternSchema(pat)); got != "" {
			t.Errorf("%q refused: %s", pat, got)
		}
	}
}

// jsSpace is what JavaScript's \s matches, measured on Node 24 with
// /^\s$/u.test(String.fromCodePoint(c)) over 0..0x10FFFF on 2026-12-19.
var jsSpace = [][2]rune{{0x9, 0xd}, {0x20, 0x20}, {0xa0, 0xa0}, {0x1680, 0x1680}, {0x2000, 0x200a}, {0x2028, 0x2029}, {0x202f, 0x202f}, {0x205f, 0x205f}, {0x3000, 0x3000}, {0xfeff, 0xfeff}}

func isJSSpace(r rune) bool {
	for _, p := range jsSpace {
		if r >= p[0] && r <= p[1] {
			return true
		}
	}
	return false
}

// The engine's check reads ., \s and \S the JavaScript way.
func TestCompileSchemaReadsPatternsLikeJavaScript(t *testing.T) {
	match := func(pat, s string) bool {
		t.Helper()
		sch, err := CompileSchema([]byte(patternSchema(pat)))
		if err != nil {
			t.Fatalf("pattern %q: %v", pat, err)
		}
		return sch.Validate(map[string]any{"x": s}) == nil
	}
	for _, c := range []struct {
		pat, s string
		want   bool
	}{
		{`^\S+$`, "ab", true}, {`^\S+$`, "a b", false}, {`^\S+$`, "a\u00a0b", false}, {`^\S+$`, "a\ufeffb", false},
		{`^\S+$`, "a\u2028b", false}, {`^\S+$`, "a\u3000b", false}, {`^\S+$`, "a\u200bb", true}, // U+200B is not JS whitespace
		{`^.$`, "a", true}, {`^.$`, "\r", false}, {`^.$`, "\n", false}, {`^.$`, "\u2028", false}, {`^.$`, "\u2029", false},
		{`^.$`, "é", true}, {`^.$`, "\u0085", true}, {`^.$`, "😀", true},
		{`^.+$`, "a\rb", false}, {`^.+$`, "a b", true},
		{`^\s$`, "\u00a0", true}, {`^\s$`, "\ufeff", true}, {`^\s$`, "\u3000", true}, {`^\s$`, "a", false}, {`^\s$`, "\u200b", false},
		{`^[\s,]+$`, "a", false}, {`^[\s,]+$`, ", \u00a0,", true}, {`^[^\s]+$`, "a b", false}, {`^[^\s]+$`, "a\u00a0", false},
		{`^[.]$`, "a", false}, {`^[.]$`, ".", true},
		{`^[\w.-]+@[\w.-]+$`, "a.b@c-d.e", true}, {`^\d+(\.\d+)?$`, "12.5", true}, {`^\p{Lu}\p{Ll}+$`, "Éa", true},
		{`^[a-z\-]+$`, "a-b", true}, {`\x41`, "xAx", true}, {`^\s*$`, "", true},
	} {
		if got := match(c.pat, c.s); got != c.want {
			t.Errorf("pattern %q on %q: matched=%v, want %v", c.pat, c.s, got, c.want)
		}
	}
	// \s over the whole code space against the measured set, outside and inside a class.
	for _, pat := range []string{`^\s$`, `^[\s]$`, `^[a\s]$`} {
		sch, err := CompileSchema([]byte(patternSchema(pat)))
		if err != nil {
			t.Fatal(err)
		}
		for r := rune(0); r < 0x20000; r++ {
			if r >= 0xd800 && r < 0xe000 {
				continue
			}
			want := isJSSpace(r) || (pat == `^[a\s]$` && r == 'a')
			if got := sch.Validate(map[string]any{"x": string(r)}) == nil; got != want {
				t.Fatalf("pattern %q on U+%04X: matched=%v, want %v", pat, r, got, want)
			}
		}
	}
	// \S is the complement.
	sch, err := CompileSchema([]byte(patternSchema(`^\S$`)))
	if err != nil {
		t.Fatal(err)
	}
	for r := rune(0); r < 0x20000; r++ {
		if r >= 0xd800 && r < 0xe000 {
			continue
		}
		if got := sch.Validate(map[string]any{"x": string(r)}) == nil; got == isJSSpace(r) {
			t.Fatalf(`\S on U+%04X: matched=%v`, r, got)
		}
	}
	// patternProperties keys go through the same engine.
	pp, err := CompileSchema([]byte(`{"type":"object","patternProperties":{"^\\S+$":{"type":"string"}},"additionalProperties":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if pp.Validate(map[string]any{"ab": "x"}) != nil || pp.Validate(map[string]any{"a\u00a0b": "x"}) == nil {
		t.Error("a patternProperties key is not read the JavaScript way")
	}
}

// format "regex" would be checked on the agent's output strings by the engine
// with the translating compiler and by the agent with JavaScript: refused.
func TestSchemaFormatRegexRefused(t *testing.T) {
	got := validateWithSchema(t, `{"type":"object","properties":{"x":{"type":"string","format":"regex"}}}`)
	if !strings.Contains(got, `"format"`) || !strings.Contains(got, "/properties/x") || !strings.Contains(got, "regex") {
		t.Errorf("got %q", got)
	}
	if got := validateWithSchema(t, `{"type":"object","properties":{"x":{"type":"string","format":"email"}}}`); got != "" {
		t.Errorf("format email refused: %s", got)
	}
}

package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The one dialect an agent step's output schema may use: JSON Schema draft-07.
// The agent CLI (Claude Code's --json-schema) checks the schema with Ajv in
// draft-07 strict mode and refuses a document that declares another draft, a
// keyword outside draft-07 or an unknown keyword, so a step with such a schema
// could never finish. Validate refuses it up front instead, with words that
// name the fix, and CompileSchema reads the same dialect, so the engine's own
// shape check (D6) and the agent agree.
//
// The allow-list below was measured on Claude Code 2.1.345 (the version
// docker/culibox/Dockerfile pins as CLAUDE_CODE_VERSION). Re-measure it when
// that version moves: hand the CLI each keyword and see which it refuses.

// schemaDraft7 is the only $schema value accepted (the CLI also refuses the
// https spelling); the same URL without the trailing # is accepted too.
const (
	schemaDraft7       = "http://json-schema.org/draft-07/schema#"
	schemaDraft7NoHash = "http://json-schema.org/draft-07/schema"
)

// maxSchemaDepth bounds how deep the walk follows nested schemas, so a hostile
// file cannot stall it (the 64 KiB cap bounds the rest).
const maxSchemaDepth = 64

// schemaKeywords is the draft-07 vocabulary the CLI accepts, plus $schema
// (its value is checked at every schema position) and $defs. deprecated, contentSchema, $vocabulary and
// nullable are accepted by the CLI but are 2019+ or Ajv-only words with no
// shared meaning, so they are left out on purpose.
var schemaKeywords = map[string]bool{
	"$schema": true, "$id": true, "$comment": true, "$ref": true, "$defs": true, "definitions": true,
	"title": true, "description": true, "default": true, "examples": true, "readOnly": true, "writeOnly": true,
	"type": true, "enum": true, "const": true,
	"required": true, "properties": true, "patternProperties": true, "additionalProperties": true,
	"propertyNames": true, "minProperties": true, "maxProperties": true, "dependencies": true,
	"items": true, "additionalItems": true, "contains": true, "minItems": true, "maxItems": true, "uniqueItems": true,
	"minLength": true, "maxLength": true, "pattern": true, "format": true, "contentEncoding": true, "contentMediaType": true,
	"minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true, "multipleOf": true,
	"allOf": true, "anyOf": true, "oneOf": true, "not": true, "if": true, "then": true, "else": true,
}

// Keywords whose value is one schema, a list of schemas, or a map of schemas.
// Every other keyword holds data and is not walked.
var (
	schemaOne  = map[string]bool{"additionalItems": true, "additionalProperties": true, "contains": true, "propertyNames": true, "not": true, "if": true, "then": true, "else": true}
	schemaList = map[string]bool{"allOf": true, "anyOf": true, "oneOf": true}
	schemaMap  = map[string]bool{"properties": true, "patternProperties": true, "definitions": true, "$defs": true}
)

// schemaDialectProblem returns what is wrong with the schema's dialect, or ""
// when it is draft-07 or the document is not JSON at all (CompileSchema says
// that). It names the first problem only, and the fix.
func schemaDialectProblem(data []byte) string {
	dec := json.NewDecoder(bytes.NewReader(data))
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return ""
	}
	root, ok := doc.(map[string]any)
	if !ok {
		return fmt.Sprintf("must be a JSON object (a schema), not %s", jsonKind(doc))
	}
	// The top-level $schema is checked first, so it is the first problem; a
	// nested one is checked at its position in walkSchema.
	if why := dollarSchemaProblem(root, ""); why != "" {
		return why
	}
	return walkSchema(root, "", 0)
}

// dollarSchemaProblem refuses a "$schema" at this schema position unless it is
// one of the two draft-07 spellings. A nested value the agent ignores would
// still make the Go compiler load it (or switch dialect for that subtree), so
// the engine and the agent could read the schema differently.
func dollarSchemaProblem(obj map[string]any, at string) string {
	v, has := obj["$schema"]
	if !has {
		return ""
	}
	if s, _ := v.(string); s == schemaDraft7 || s == schemaDraft7NoHash {
		return ""
	}
	if at == "" {
		return fmt.Sprintf("%q is %s; the agent reads JSON Schema draft-07: remove the \"$schema\" line or use %s",
			"$schema", draftName(v), schemaDraft7)
	}
	return fmt.Sprintf("%q at %s is %s; the agent reads JSON Schema draft-07: remove the \"$schema\" line there (only the top level needs one) or use %s",
		"$schema", at, draftName(v), schemaDraft7)
}

func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "true or false"
	case float64:
		return "a number"
	case string:
		return "a string"
	case []any:
		return "a list"
	}
	return "an object"
}

// draftName says what a $schema value is, in words.
func draftName(v any) string {
	s, ok := v.(string)
	if !ok {
		return fmt.Sprintf("not a web address (%s)", jsonKind(v))
	}
	switch strings.TrimSuffix(s, "#") {
	case "https://json-schema.org/draft/2020-12/schema":
		return "draft 2020-12"
	case "https://json-schema.org/draft/2019-09/schema":
		return "draft 2019-09"
	case "http://json-schema.org/draft-04/schema":
		return "draft-04"
	case "https://json-schema.org/draft-07/schema":
		return "draft-07 in the https spelling, which the agent refuses"
	}
	return fmt.Sprintf("%q", s)
}

// walkSchema checks the keywords of one schema position and then every
// sub-schema position inside it, in sorted order so the first problem is the
// same each time. at is the JSON pointer of this position.
func walkSchema(s any, at string, depth int) string {
	obj, ok := s.(map[string]any)
	if !ok {
		return "" // true / false, or a position the schema keywords do not make a schema (the compiler reports it)
	}
	if depth > maxSchemaDepth {
		return fmt.Sprintf("is nested more than %d levels deep (at %s): flatten it with definitions and $ref", maxSchemaDepth, pointerOrTop(at))
	}
	if at != "" {
		if why := dollarSchemaProblem(obj, at); why != "" {
			return why
		}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !schemaKeywords[k] {
			return fmt.Sprintf("uses %q at %s, which the agent's draft-07 check does not know: use only draft-07 keywords (items as an array for tuples, dependencies for dependentRequired)",
				k, pointerOrTop(at))
		}
	}
	for _, k := range keys {
		v := obj[k]
		child := at + "/" + escapePointer(k)
		switch {
		case schemaOne[k]:
			if why := walkSchema(v, child, depth+1); why != "" {
				return why
			}
		case k == "items":
			if list, ok := v.([]any); ok {
				if why := walkList(list, child, depth); why != "" {
					return why
				}
			} else if why := walkSchema(v, child, depth+1); why != "" {
				return why
			}
		case schemaList[k]:
			if list, ok := v.([]any); ok {
				if why := walkList(list, child, depth); why != "" {
					return why
				}
			}
		case schemaMap[k] || k == "dependencies":
			m, ok := v.(map[string]any)
			if !ok {
				continue
			}
			names := make([]string, 0, len(m))
			for n := range m {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				// a dependencies value that is a list is property names, not a schema
				if why := walkSchema(m[n], child+"/"+escapePointer(n), depth+1); why != "" {
					return why
				}
			}
		}
	}
	return ""
}

func walkList(list []any, at string, depth int) string {
	for i, e := range list {
		if why := walkSchema(e, fmt.Sprintf("%s/%d", at, i), depth+1); why != "" {
			return why
		}
	}
	return ""
}

func pointerOrTop(p string) string {
	if p == "" {
		return "the top level"
	}
	return p
}

func escapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

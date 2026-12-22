package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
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
// The allow-list below was measured on Claude Code 2.1.345 and re-measured on
// 2.1.354 with the same result (the version docker/culibox/Dockerfile pins as
// CLAUDE_CODE_VERSION). Re-measure it when that version moves: hand the CLI
// each keyword and see which it refuses.

// schemaDraft7 is the only $schema value accepted (the CLI also refuses the
// https spelling); the same URL without the trailing # is accepted too.
const (
	schemaDraft7       = "http://json-schema.org/draft-07/schema#"
	schemaDraft7NoHash = "http://json-schema.org/draft-07/schema"
)

// What Validate bounds, and what it does not.
//
// Bounded:
//   - the file is at most 64 KiB (MaxSchemaBytes);
//   - the walk goes at most maxSchemaDepth levels deep (data keywords such as
//     default, enum, const and examples are never read as a schema, since no
//     $ref can point into them);
//   - $id is refused and a $ref may point only at a top-level definition, and
//     the references among definitions have no cycle, so the engine's output
//     check reads a finite tree;
//   - that tree has at most maxExpandedParts parts once every $ref is expanded.
//
// Not bounded (pre-existing, to be bounded before third-party apps are allowed,
// F4): the compiled size of a pattern, the length of an enum, and a wide anyOf
// or oneOf, each of which multiplies with the size of the agent's output. A
// hostile app author can therefore make the engine's output check (D6) slow.
// Until F4 the catalog is embedded and trusted, so this is accepted.
const (
	maxSchemaDepth   = 64
	maxExpandedParts = 10000
)

// refSiblingOK are the keywords that may sit beside a $ref: annotations and
// holders of definitions, which the check does not apply to the data. Under
// draft-07 the engine ignores every other sibling while the agent applies it.
var refSiblingOK = map[string]bool{
	"$comment": true, "title": true, "description": true, "definitions": true, "$defs": true,
	"$schema": true, "default": true, "examples": true, "readOnly": true, "writeOnly": true,
}

// defHolders are the two keywords whose entries a $ref may point at. They are
// read at the top level only.
var defHolders = []string{"definitions", "$defs"}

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
// when it is draft-07. It fails closed: a document it cannot read is a problem,
// never "no problem". It names the first problem only, and the fix.
func schemaDialectProblem(data []byte) string {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // a number out of float64 range is still a number, as CompileSchema reads it
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return fmt.Sprintf("is not valid JSON: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "is not valid JSON: there is more after the first value"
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
	if why := walkSchema(root, root, "", 0); why != "" {
		return why
	}
	if why := refCycleProblem(root); why != "" {
		return why
	}
	if schemaExpandedSize(root) > maxExpandedParts {
		return fmt.Sprintf("expands to more than %d parts through $ref; the engine checks the agent's answer against every part. Make definitions refer to each other fewer times, or flatten them", maxExpandedParts)
	}
	return ""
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
	case float64, json.Number:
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
func walkSchema(root map[string]any, s any, at string, depth int) string {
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
	keys := sortedKeys(obj)
	for _, k := range keys {
		if !schemaKeywords[k] {
			return fmt.Sprintf("uses %q at %s, which the agent's draft-07 check does not know: use only draft-07 keywords (items as an array for tuples, dependencies for dependentRequired)",
				k, pointerOrTop(at))
		}
	}
	if why := structureProblem(root, obj, keys, at); why != "" {
		return why
	}
	for _, c := range schemaChildren(obj, keys, at) {
		if why := walkSchema(root, c.node, c.at, depth+1); why != "" {
			return why
		}
	}
	return ""
}

// structureProblem refuses the forms the agent's strict check refuses and the
// engine's compiler takes, or reads differently: $id, definitions below the top
// level, a $ref that is not a top-level definition, a lone if, then or else,
// additionalItems beside items that is not a list, an empty enum, format regex,
// keywords beside a $ref, and a pattern the two engines would read differently.
func structureProblem(root, obj map[string]any, keys []string, at string) string {
	if _, has := obj["$id"]; has {
		return fmt.Sprintf("has \"$id\" at %s: remove \"$id\": the agent and the engine resolve it differently", pointerOrTop(at))
	}
	if at != "" {
		for _, h := range defHolders {
			if _, has := obj[h]; has {
				return fmt.Sprintf("has %q at %s: put definitions at the top level (a $ref can point only at the top-level ones)", h, at)
			}
		}
	}
	if ref, has := obj["$ref"]; has {
		if s, isStr := ref.(string); isStr {
			if _, ok := refTarget(root, s); !ok {
				return fmt.Sprintf("has the $ref %q at %s: a $ref may point only at an entry of the top-level definitions (or $defs), like #/definitions/name", s, pointerOrTop(at))
			}
		}
		for _, k := range keys {
			if k != "$ref" && !refSiblingOK[k] {
				return fmt.Sprintf("has %q beside \"$ref\" at %s, which the engine ignores and the agent applies: put $ref and the other keywords in an allOf",
					k, pointerOrTop(at))
			}
		}
	}
	_, hasIf := obj["if"]
	_, hasThen := obj["then"]
	_, hasElse := obj["else"]
	switch {
	case hasIf && !hasThen && !hasElse:
		return fmt.Sprintf("has \"if\" with no \"then\" or \"else\" at %s, which the agent refuses: add a then or else, or remove the if", pointerOrTop(at))
	case hasThen && !hasIf:
		return fmt.Sprintf("has \"then\" with no \"if\" at %s, which the agent refuses: add an if, or remove the then", pointerOrTop(at))
	case hasElse && !hasIf:
		return fmt.Sprintf("has \"else\" with no \"if\" at %s, which the agent refuses: add an if, or remove the else", pointerOrTop(at))
	}
	if _, has := obj["additionalItems"]; has {
		if _, isList := obj["items"].([]any); !isList {
			return fmt.Sprintf("has \"additionalItems\" at %s, which only works with items as an array, and the agent refuses it otherwise: remove it or make items an array", pointerOrTop(at))
		}
	}
	if f, ok := obj["format"].(string); ok && f == "regex" {
		return fmt.Sprintf("has \"format\": \"regex\" at %s: the agent checks it as JavaScript and the engine as Go, so they would accept different strings: remove it (use \"pattern\" for the shape)", pointerOrTop(at))
	}
	if list, ok := obj["enum"].([]any); ok && len(list) == 0 {
		return fmt.Sprintf("has an empty \"enum\" at %s, which the agent refuses: list at least one value, or remove it", pointerOrTop(at))
	}
	if p, ok := obj["pattern"].(string); ok {
		if _, iss := translatePattern(p); iss != nil {
			return iss.words(pointerOrTop(at))
		}
	}
	if m, ok := obj["patternProperties"].(map[string]any); ok {
		for _, name := range sortedKeys(m) {
			if _, iss := translatePattern(name); iss != nil {
				return iss.words(at + "/patternProperties/" + escapePointer(name))
			}
		}
	}
	return ""
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// schemaChild is one sub-schema position: its JSON pointer and its value.
type schemaChild struct {
	at   string
	node any
}

// schemaChildren lists the sub-schema positions inside one schema, in sorted
// order. Every keyword that holds data is skipped.
func schemaChildren(obj map[string]any, keys []string, at string) []schemaChild {
	var out []schemaChild
	list := func(l []any, child string) {
		for i, e := range l {
			out = append(out, schemaChild{fmt.Sprintf("%s/%d", child, i), e})
		}
	}
	for _, k := range keys {
		v := obj[k]
		child := at + "/" + escapePointer(k)
		switch {
		case schemaOne[k]:
			out = append(out, schemaChild{child, v})
		case k == "items":
			if l, ok := v.([]any); ok {
				list(l, child)
			} else {
				out = append(out, schemaChild{child, v})
			}
		case schemaList[k]:
			if l, ok := v.([]any); ok {
				list(l, child)
			}
		case schemaMap[k] || k == "dependencies":
			if m, ok := v.(map[string]any); ok {
				// a dependencies value that is a list is property names, not a schema
				for _, n := range sortedKeys(m) {
					out = append(out, schemaChild{child + "/" + escapePointer(n), m[n]})
				}
			}
		}
	}
	return out
}

// refKey names one top-level definition: its holder and its name.
type refKey struct{ holder, name string }

// refTarget reads a $ref value: it must be #/definitions/<name> or
// #/$defs/<name>, <name> one JSON-pointer segment, naming an entry that exists
// in that top-level holder.
func refTarget(root map[string]any, ref string) (refKey, bool) {
	for _, h := range defHolders {
		rest, ok := strings.CutPrefix(ref, "#/"+h+"/")
		if !ok {
			continue
		}
		rest, err := url.PathUnescape(rest)
		if err != nil || strings.Contains(rest, "/") {
			return refKey{}, false
		}
		name := strings.ReplaceAll(strings.ReplaceAll(rest, "~1", "/"), "~0", "~")
		if m, ok := root[h].(map[string]any); ok {
			if _, has := m[name]; has {
				return refKey{h, name}, true
			}
		}
		return refKey{}, false
	}
	return refKey{}, false
}

// definitions returns the entries of the top-level holders in a fixed order.
func definitions(root map[string]any) []refKey {
	var out []refKey
	for _, h := range defHolders {
		if m, ok := root[h].(map[string]any); ok {
			for _, n := range sortedKeys(m) {
				out = append(out, refKey{h, n})
			}
		}
	}
	return out
}

// walkEvaluated calls fn for the node and every schema position below it that
// the engine evaluates: the definition holders are not entered (an entry is
// read only through a $ref that names it).
func walkEvaluated(node any, at string, fn func(obj map[string]any)) {
	obj, ok := node.(map[string]any)
	if !ok {
		return
	}
	fn(obj)
	for _, c := range schemaChildren(obj, sortedKeys(obj), at) {
		if strings.HasPrefix(c.at, at+"/definitions/") || strings.HasPrefix(c.at, at+"/$defs/") {
			continue
		}
		walkEvaluated(c.node, c.at, fn)
	}
}

// refsOf lists the definitions a schema node refers to, directly or in the
// sub-schemas it evaluates.
func refsOf(root map[string]any, node any, at string) []refKey {
	var out []refKey
	walkEvaluated(node, at, func(obj map[string]any) {
		if s, ok := obj["$ref"].(string); ok {
			if k, ok := refTarget(root, s); ok {
				out = append(out, k)
			}
		}
	})
	return out
}

// refCycleProblem refuses a definition that reaches itself through $ref,
// directly or through others: the engine's check would descend for as long as
// the data does, with fan-out at every turn.
func refCycleProblem(root map[string]any) string {
	state := map[refKey]int{} // 1 = on the path, 2 = done
	var visit func(k refKey) string
	visit = func(k refKey) string {
		switch state[k] {
		case 1:
			return fmt.Sprintf("has the definition %q (at /%s/%s) reach itself: a $ref may not lead back to the definition it is in; write the shape out to a fixed depth",
				k.name, k.holder, escapePointer(k.name))
		case 2:
			return ""
		}
		state[k] = 1
		node := root[k.holder].(map[string]any)[k.name]
		for _, next := range refsOf(root, node, "/"+k.holder+"/"+escapePointer(k.name)) {
			if why := visit(next); why != "" {
				return why
			}
		}
		state[k] = 2
		return ""
	}
	// The root's own references cannot close a cycle: nothing refers to the root.
	for _, k := range definitions(root) {
		if why := visit(k); why != "" {
			return why
		}
	}
	return ""
}

// schemaExpandedSize is how many schema positions the engine's output check has
// to read: the root and every position below it that is evaluated, with each
// $ref counted as the size of its definition (once per definition: memoized, so
// the time is linear in the schema). The references have no cycle by now
// (refCycleProblem). The count stops growing just past maxExpandedParts, so the
// numbers cannot overflow.
func schemaExpandedSize(root map[string]any) int {
	memo := map[refKey]int{}
	const limit = maxExpandedParts + 1
	add := func(a, b int) int { return min(a+b, limit) }
	var size func(node any, at string) int
	var defSize func(k refKey) int
	size = func(node any, at string) int {
		obj, ok := node.(map[string]any)
		if !ok {
			return 1
		}
		n := 1
		if s, ok := obj["$ref"].(string); ok {
			if k, ok := refTarget(root, s); ok {
				n = add(n, defSize(k))
			}
		}
		for _, c := range schemaChildren(obj, sortedKeys(obj), at) {
			if strings.HasPrefix(c.at, at+"/definitions/") || strings.HasPrefix(c.at, at+"/$defs/") {
				continue
			}
			n = add(n, size(c.node, c.at))
			if n >= limit {
				break
			}
		}
		return n
	}
	defSize = func(k refKey) int {
		if n, ok := memo[k]; ok {
			return n
		}
		n := size(root[k.holder].(map[string]any)[k.name], "/"+k.holder+"/"+escapePointer(k.name))
		memo[k] = n
		return n
	}
	return size(root, "")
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

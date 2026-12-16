package library

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// errPluginJSON is any plugin JSON file (plugin.json, marketplace.json,
// hooks.json, .mcp.json, .lsp.json) that cannot be read with certainty. The
// caller refuses the check; it never reads a part of the file.
var errPluginJSON = errors.New("library: a plugin JSON file could not be read")

// reasonPluginJSON is P18, for UnsafeFormat: any plugin JSON that cannot be
// read. Task 3 uses it for the plugin's own JSON files.
const reasonPluginJSON = "its plugin settings could not be read"

// reasonPluginNoName: the plugin has no .claude-plugin/plugin.json, or one with
// no name or an empty one. The agent loads a plugin from a --plugin-dir folder
// only by that name (#453 review M3, measured on claude 2.1.325), so the
// Library would show it as loading when it never does. Draft (founder): the
// <reason> of UnsafeFormat, "CuliBox did not add this: <reason>.".
const reasonPluginNoName = "it has no plugin.json with its name"

// readStrictJSON reads one JSON document of untrusted content as data. It
// refuses what encoding/json would accept without a word and a second reader
// could take differently: more than maxBytes; bytes that are not UTF-8; a byte
// order mark; anything after the first value; a key that is used twice in one
// object, at any depth (decoded, so "a" and "a" are one key); a key that
// holds a NUL; and nesting deeper than maxDepth (arrays and objects count).
// The result holds map[string]any, []any, string, json.Number, bool and nil.
func readStrictJSON(b []byte, maxBytes, maxDepth int) (any, error) {
	if len(b) > maxBytes || !utf8.Valid(b) || bytes.HasPrefix(b, []byte("\xef\xbb\xbf")) {
		return nil, errPluginJSON
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := walkJSON(dec, 0, maxDepth)
	if err != nil {
		return nil, errPluginJSON
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errPluginJSON
	}
	return v, nil
}

// walkJSON reads the next value token by token. depth is how many containers
// enclose it. The recursion is as deep as maxDepth, never deeper.
func walkJSON(dec *json.Decoder, depth, maxDepth int) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return tok, nil // a string, number, bool or null
	}
	if depth+1 > maxDepth {
		return nil, errPluginJSON
	}
	switch d {
	case '{':
		m := map[string]any{}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, ok := kt.(string)
			if !ok || strings.IndexByte(k, 0) >= 0 {
				return nil, errPluginJSON
			}
			if _, dup := m[k]; dup {
				return nil, errPluginJSON
			}
			v, err := walkJSON(dec, depth+1, maxDepth)
			if err != nil {
				return nil, err
			}
			m[k] = v
		}
		if _, err := dec.Token(); err != nil { // the closing brace
			return nil, err
		}
		return m, nil
	case '[':
		a := []any{}
		for dec.More() {
			v, err := walkJSON(dec, depth+1, maxDepth)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		if _, err := dec.Token(); err != nil { // the closing bracket
			return nil, err
		}
		return a, nil
	}
	return nil, errPluginJSON
}

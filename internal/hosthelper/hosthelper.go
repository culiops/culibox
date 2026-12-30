// Package hosthelper is the credential helpers of a Host session, run by the
// culibox program itself: agentbox-env, the gh wrapper, git's credential helper
// and the AWS credential_process.
//
// A box runs the same helpers as node scripts (internal/broker/agentbox-*.js):
// its image always has node, and it mounts single files. A Host session cannot
// count on node, so there they are Go. The two must not drift, so
// internal/broker/boxscripts_test.go runs every case against both.
//
// It imports nothing from internal/broker: a helper knows the wire format, not
// the broker.
package hosthelper

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// IO is what a helper reads and writes. A stream that is an *os.File is handed
// to the child as it is, so a terminal stays a terminal.
type IO struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Environ        []string // the process env; the helper reads its variables from here
	Dir            string   // "" = the current folder
}

// Main runs one helper and returns the exit code. kind: "env", "cred", "gh".
func Main(kind string, args []string, std IO) int {
	switch kind {
	case "env":
		return envMain(args, std)
	case "cred":
		return credMain(args, std)
	case "gh":
		return ghMain(args, std)
	}
	fmt.Fprintf(std.Stderr, "culibox: unknown helper %q\n", kind)
	return 2
}

// getenv is the variable's value in environ, "" when it is not there. Of two
// entries the last one counts, as it does for a child (os/exec).
func getenv(environ []string, key string) string {
	v, _ := lookupEnv(environ, key)
	return v
}

func lookupEnv(environ []string, key string) (string, bool) {
	for i := len(environ) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(environ[i], "="); ok && k == key {
			return v, true
		}
	}
	return "", false
}

// at is p as seen from dir, for a check this process does itself.
func at(dir, p string) string {
	if dir == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

// maxText caps a broker reply and git's request, counted as the scripts count
// (a JavaScript string's length).
const maxText = 65536

func tooLong(b []byte) bool {
	return len(b) > maxText && len(utf16.Encode([]rune(string(b)))) > maxText
}

// --- JSON as the scripts read it ---
//
// Replies and listings are read as plain values, not into structs:
// encoding/json matches a struct's keys without regard to case, and one field of
// the wrong type fails the whole value. The scripts take what is there and print
// the rest the way JavaScript turns a value into text, so this does too.

// undefined is a key that is not there, which is not the same as null.
type undefined struct{}

// parseJSON reads one JSON value; ok is false for anything else.
func parseJSON(text string) (v any, ok bool) {
	err := json.Unmarshal([]byte(text), &v)
	return v, err == nil
}

// field is v's value for key, undefined when v is not an object or lacks it.
func field(v any, key string) any {
	if m, ok := v.(map[string]any); ok {
		if f, ok := m[key]; ok {
			return f
		}
	}
	return undefined{}
}

func truthy(v any) bool {
	switch v := v.(type) {
	case nil, undefined:
		return false
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	}
	return true
}

// str is v as text in a message or a listing.
func str(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case undefined:
		return "undefined"
	case string:
		return v
	case []any:
		return join(v, ",")
	case map[string]any:
		return "[object Object]"
	}
	return quote(v) // a number or a bool: the same digits in both languages
}

// strOr is str for a value that counts, else other.
func strOr(v any, other string) string {
	if truthy(v) {
		return str(v)
	}
	return other
}

// join is Array.join: null and a missing value are empty.
func join(items []any, sep string) string {
	parts := make([]string, len(items))
	for i, v := range items {
		switch v.(type) {
		case nil, undefined:
		default:
			parts[i] = str(v)
		}
	}
	return strings.Join(parts, sep)
}

// quote is JSON.stringify: encoding/json without its HTML escaping.
func quote(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return `""` // only strings, numbers, bools and plain structs come here
	}
	return strings.TrimSuffix(b.String(), "\n")
}

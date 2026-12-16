package library

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func nested(n int) string {
	return strings.Repeat(`{"a":`, n) + `1` + strings.Repeat(`}`, n)
}

func TestReadStrictJSON(t *testing.T) {
	const max, depth = 256 << 10, 32
	big := `{"k":"` + strings.Repeat("x", max) + `"}` // longer than max
	exact := `{"k":"` + strings.Repeat("x", max-8) + `"}`
	if len(exact) != max {
		t.Fatalf("test input is %d bytes, want %d", len(exact), max)
	}
	cases := []struct {
		name string
		in   string
		ok   bool
	}{
		{"valid document", `{"name":"x","list":[1,2.5,"s",true,null,{"a":[]}],"n":{"m":{}}}`, true},
		{"valid scalar", `"text"`, true},
		{"surrounding space", " \n\t{\"a\":1}\r\n ", true},
		{"depth 32", nested(32), true},
		{"depth 33", nested(33), false},
		{"array depth 33", strings.Repeat("[", 33) + strings.Repeat("]", 33), false},
		{"exactly the size limit", exact, true},
		{"over the size limit by one", exact[:len(exact)-1] + ` ` + "}", false},
		{"far over the size limit", big, false},
		{"duplicate key at depth 1", `{"a":1,"a":2}`, false},
		{"duplicate key at depth 5", `{"a":{"b":{"c":{"d":{"e":1,"e":2}}}}}`, false},
		{"duplicate key after escape", `{"a":1,"\u0061":2}`, false},
		{"same key in two objects", `{"x":{"a":1},"y":{"a":2},"z":[{"a":1},{"a":2}]}`, true},
		{"keys differing in case", `{"Hooks":1,"hooks":2}`, true},
		{"BOM", "\xef\xbb\xbf{}", false},
		{"trailing object", `{} {}`, false},
		{"trailing garbage", `{}x`, false},
		{"trailing comma data", `{},`, false},
		{"invalid UTF-8 in a value", "{\"a\":\"\xff\"}", false},
		{"invalid UTF-8 outside a string", "{\"a\":1}\xff", false},
		{"NUL in a key", `{"a\u0000b":1}`, false},
		{"NUL in a nested key", `{"x":[{"\u0000":1}]}`, false},
		{"empty", ``, false},
		{"unterminated", `{"a":`, false},
		{"not JSON", `hello`, false},
		{"single quotes", `{'a':1}`, false},
		{"comment", `{"a":1 /* c */}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := readStrictJSON([]byte(tc.in), max, depth)
			if tc.ok {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, errPluginJSON) || v != nil {
				t.Fatalf("got %v, %v; want errPluginJSON", v, err)
			}
		})
	}

	t.Run("shape of the result", func(t *testing.T) {
		v, err := readStrictJSON([]byte(`{"a":[1,"s",true,null,{"b":2.50}]}`), max, depth)
		if err != nil {
			t.Fatal(err)
		}
		list := v.(map[string]any)["a"].([]any)
		if list[0] != json.Number("1") || list[1] != "s" || list[2] != true || list[3] != nil {
			t.Fatalf("list = %#v", list)
		}
		if n := list[4].(map[string]any)["b"]; n != json.Number("2.50") {
			t.Fatalf("number = %#v, want the text as written", n)
		}
	})
	t.Run("the limits are the caller's", func(t *testing.T) {
		if _, err := readStrictJSON([]byte(`{"a":[1]}`), 8, depth); err == nil {
			t.Fatal("9 bytes passed a limit of 8")
		}
		if _, err := readStrictJSON([]byte(`{"a":[1]}`), max, 1); err == nil {
			t.Fatal("two levels passed a depth limit of 1")
		}
	})
}

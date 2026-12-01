package health

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

var timeType = reflect.TypeOf(time.Time{})

// walkTypes visits every struct type reachable from t through pointers,
// slices, arrays and maps. time.Time is a leaf (its internals are not part of
// the contract) and unexported fields are skipped.
func walkTypes(t reflect.Type, seen map[reflect.Type]bool, visit func(st reflect.Type, f reflect.StructField)) {
	switch t.Kind() {
	case reflect.Ptr, reflect.Slice, reflect.Array:
		walkTypes(t.Elem(), seen, visit)
	case reflect.Map:
		walkTypes(t.Key(), seen, visit)
		walkTypes(t.Elem(), seen, visit)
	case reflect.Struct:
		if t == timeType || seen[t] {
			return
		}
		seen[t] = true
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			visit(t, f)
			walkTypes(f.Type, seen, visit)
		}
	}
}

// holdsString reports whether a field of type t carries text: a string, a
// slice or array of strings, or a map whose key or value is a string.
func holdsString(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.String:
		return true
	case reflect.Ptr, reflect.Slice, reflect.Array:
		return holdsString(t.Elem())
	case reflect.Map:
		return holdsString(t.Key()) || holdsString(t.Elem())
	}
	return false
}

// carriesFreeText reports whether a field of type t can hold arbitrary text
// the string allowlist cannot see: an interface (any, error), or a byte slice
// or array (including json.RawMessage).
func carriesFreeText(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Interface:
		return true
	case reflect.Ptr:
		return carriesFreeText(t.Elem())
	case reflect.Slice, reflect.Array:
		return t.Elem().Kind() == reflect.Uint8 || carriesFreeText(t.Elem())
	case reflect.Map:
		return carriesFreeText(t.Key()) || carriesFreeText(t.Elem())
	}
	return false
}

// leafTypes unwraps pointers, slices, arrays and maps (key and element) down
// to the types they hold.
func leafTypes(t reflect.Type) []reflect.Type {
	switch t.Kind() {
	case reflect.Ptr, reflect.Slice, reflect.Array:
		return leafTypes(t.Elem())
	case reflect.Map:
		return append(leafTypes(t.Key()), leafTypes(t.Elem())...)
	}
	return []reflect.Type{t}
}

func TestSnapshotStringFieldsAllowlisted(t *testing.T) {
	allowed := map[string]string{
		"Disk.Roles":                "role enum",
		"Disk.Level":                "level enum",
		"Disk.Unavailable":          "fixed reason text",
		"Category.Key":              "category enum",
		"DockerStorage.Scope":       "enum",
		"DockerStorage.Unavailable": "fixed reason",
		"Server.Version":            "build stamp",
		"Server.Unavailable":        "fixed reason text",
		"Children.Method":           "enum",
		"Children.ByKind":           "map key is the kind enum",
		"Children.Unavailable":      "fixed reason text",
		"Box.Name":                  "box hash name ab-box-<hex>",
		"Box.CPUOf":                 "enum cap|cores",
		"Box.PSIUnavailable":        "fixed reason text",
		"Box.Unavailable":           "fixed reason text",
		"VM.DiskUnavailable":        "fixed reason text",
		"Host.Method":               "fixed enum (proc | sysctl+ps (approximate))",
		"Host.Unavailable":          "fixed reason text",
		"VM.Unavailable":            "fixed reason text",
		"SessionUsage.ID":           "session id",
		"SessionUsage.Box":          "box hash name ab-box-<hex>, validated",
		"SessionUsage.Unavailable":  "fixed reason text",
	}
	banned := []string{"Path", "Dir", "File", "Args", "Cmd", "Env", "Title",
		"Workspace", "Repo", "Profile", "Account", "Comm"}
	walkTypes(reflect.TypeOf(Snapshot{}), map[reflect.Type]bool{}, func(st reflect.Type, f reflect.StructField) {
		key := st.Name() + "." + f.Name
		for _, b := range banned {
			if f.Name == b {
				t.Errorf("%s: field name %q may not appear in a snapshot", key, b)
			}
		}
		if f.Name == "Name" && key != "Box.Name" {
			t.Errorf("%s: Name is only allowed as Box.Name (a box hash)", key)
		}
		if holdsString(f.Type) {
			if _, ok := allowed[key]; !ok && key != "Box.Name" {
				t.Errorf("%s holds text but is not in the allowlist; add it with a reason (no paths, names or args)", key)
			}
		}
		if carriesFreeText(f.Type) {
			t.Errorf("%s is an interface or byte slice: it can carry free text past the allowlist", key)
		}
		tag := f.Tag.Get("json")
		name := strings.Split(tag, ",")[0]
		switch {
		case tag == "":
			t.Errorf("%s has no json tag; pin a snake_case name", key)
		case name == "":
			t.Errorf("%s json tag %q has an empty name; pin a snake_case name", key, tag)
		case name == "-":
			t.Errorf("%s json tag %q hides the field; a snapshot field is always pinned", key, tag)
		case name != strings.ToLower(name) || strings.ContainsAny(name, "-"):
			t.Errorf("%s json name %q is not snake_case", key, name)
		}
	})
}

func TestSnapshotHasNoProcessNames(t *testing.T) {
	forbidden := map[string]bool{"ProcList": true, "ProcRow": true, "BoxTop": true}
	walkTypes(reflect.TypeOf(Snapshot{}), map[reflect.Type]bool{}, func(st reflect.Type, f reflect.StructField) {
		if forbidden[st.Name()] {
			t.Errorf("Snapshot reaches %s", st.Name())
		}
		for _, ft := range leafTypes(f.Type) {
			if forbidden[ft.Name()] {
				t.Errorf("Snapshot reaches %s via %s.%s", ft.Name(), st.Name(), f.Name)
			}
		}
	})
}

func TestSchemaIsOne(t *testing.T) {
	b, err := json.Marshal(Snapshot{Schema: Schema})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"schema":1`) {
		t.Fatalf("got %s, want schema 1", b)
	}
}

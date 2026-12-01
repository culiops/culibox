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

func TestSnapshotStringFieldsAllowlisted(t *testing.T) {
	allowed := map[string]string{
		"Disk.Roles":                "role enum",
		"Disk.Level":                "level enum",
		"Disk.Unavailable":          "fixed reason text",
		"Category.Key":              "category enum",
		"DockerStorage.Scope":       "enum",
		"DockerStorage.Unavailable": "fixed reason",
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
		if tag := f.Tag.Get("json"); tag == "" {
			t.Errorf("%s has no json tag; pin a snake_case name", key)
		} else if name := strings.Split(tag, ",")[0]; name != strings.ToLower(name) || strings.ContainsAny(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ-") {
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
		ft := f.Type
		for ft.Kind() == reflect.Ptr || ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array {
			ft = ft.Elem()
		}
		if forbidden[ft.Name()] {
			t.Errorf("Snapshot reaches %s via %s.%s", ft.Name(), st.Name(), f.Name)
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

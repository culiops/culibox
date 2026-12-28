package findings

import (
	"encoding/json"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// editDoc is a report.json with one finding whose "edit" is the given JSON.
func editDoc(edit string) string {
	return `{"findings":[{"id":"a","group":"g","title":"t","edit":` + edit + `,"options":[{"id":"ok","label":"OK"}]}]}`
}

// anEdit is a valid edit, changed by mut, as JSON.
func anEdit(mut func(m map[string]any)) string {
	m := map[string]any{"target": "review-notes", "changes": []any{map[string]any{"old": "a", "new": "b"}},
		"lines": []any{"Seen in: 2 runs"}, "warn": "Removes a line."}
	if mut != nil {
		mut(m)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func changes(n int) []any {
	c := []any{} // not nil, which is null as JSON
	for i := 0; i < n; i++ {
		c = append(c, map[string]any{"old": "a", "new": "b"})
	}
	return c
}

func oneChange(old, new string) func(map[string]any) {
	return func(m map[string]any) { m["changes"] = []any{map[string]any{"old": old, "new": new}} }
}

func lines(n int, s string) []any {
	l := []any{}
	for i := 0; i < n; i++ {
		l = append(l, s)
	}
	return l
}

func TestEditIsRead(t *testing.T) {
	list, err := Parse(strings.NewReader(editDoc(`{"target":"review-notes","changes":[{"old":"Wait.\n\tAlways.","new":"Ask first."},{"old":"","new":"One more line."}],"lines":["Seen in: 2 runs","Tested: in words only"],"warn":"Removes a line.","later":1}`)))
	if err != nil {
		t.Fatal(err)
	}
	want := &Edit{Target: "review-notes", Changes: []Change{{Old: "Wait.\n\tAlways.", New: "Ask first."}, {New: "One more line."}},
		Lines: []string{"Seen in: 2 runs", "Tested: in words only"}, Warn: "Removes a line."}
	if len(list) != 1 || !reflect.DeepEqual(list[0].Edit, want) {
		t.Fatalf("edit = %+v", list[0].Edit)
	}
	// lines and warn are optional; a repeated key replaces what was there, as json.Unmarshal's last key does.
	for name, edit := range map[string]string{
		"no lines, no warn": `{"target":"x","changes":[{"new":"b"}]}`,
		"changes twice":     `{"target":"x","changes":[{"new":"a"},{"new":"a"},{"new":"a"},{"new":"a"}],"changes":[{"new":"b"}]}`,
	} {
		list, err := Parse(strings.NewReader(editDoc(edit)))
		if err != nil || !reflect.DeepEqual(list[0].Edit, &Edit{Target: "x", Changes: []Change{{New: "b"}}}) {
			t.Errorf("%s: %+v %v", name, list, err)
		}
	}
}

func TestEditLimits(t *testing.T) {
	// é is two bytes: the limits count characters.
	s := func(n int) string { return strings.Repeat("é", n) }
	set := func(k string, v any) func(map[string]any) { return func(m map[string]any) { m[k] = v } }
	for name, edit := range map[string]string{
		"target of 1":     anEdit(set("target", s(1))),
		"target of 80":    anEdit(set("target", s(80))),
		"1 change":        anEdit(set("changes", changes(1))),
		"4 changes":       anEdit(set("changes", changes(4))),
		"old of 4000":     anEdit(oneChange(s(4000), "b")),
		"new of 4000":     anEdit(oneChange("a", s(4000))),
		"old empty":       anEdit(oneChange("", "b")),
		"new empty":       anEdit(oneChange("a", "")),
		"no lines":        anEdit(func(m map[string]any) { delete(m, "lines") }),
		"0 lines":         anEdit(set("lines", lines(0, ""))),
		"8 lines":         anEdit(set("lines", lines(8, "x"))),
		"line of 200":     anEdit(set("lines", lines(1, s(200)))),
		"warn of 200":     anEdit(set("warn", s(200))),
		"warn empty":      anEdit(set("warn", "")),
		"old only space":  anEdit(oneChange(" \n\t", "b")), // a change of white space is a change
		"new only space":  anEdit(oneChange("a", "\n")),
		"no warn":         anEdit(func(m map[string]any) { delete(m, "warn") }),
		"4 changes, long": anEdit(set("changes", []any{map[string]any{"old": s(4000), "new": s(4000)}, map[string]any{"new": s(4000)}, map[string]any{"new": "b"}, map[string]any{"new": "b"}})),
	} {
		if list, err := Parse(strings.NewReader(editDoc(edit))); err != nil || len(list) != 1 || list[0].Edit == nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	for name, edit := range map[string]string{
		"null":                "null",
		"a string":            `"x"`,
		"a number":            "1",
		"an array":            "[]",
		"a bool":              "false",
		"empty object":        "{}",
		"no target":           anEdit(func(m map[string]any) { delete(m, "target") }),
		"empty target":        anEdit(set("target", "")),
		"target of 81":        anEdit(set("target", s(81))),
		"target not a string": anEdit(set("target", 3)),
		"no changes":          anEdit(func(m map[string]any) { delete(m, "changes") }),
		"0 changes":           anEdit(set("changes", changes(0))),
		"5 changes":           anEdit(set("changes", changes(5))),
		"changes null":        anEdit(set("changes", nil)),
		"changes an object":   anEdit(set("changes", map[string]any{})),
		"a change null":       anEdit(set("changes", []any{nil})),
		"a change a string":   anEdit(set("changes", []any{"x"})),
		"old and new empty":   anEdit(oneChange("", "")),
		"old and new blank":   anEdit(oneChange(" \n\t", "\n")),
		"old blank, no new":   anEdit(oneChange("  ", "")),
		"new blank, no old":   anEdit(oneChange("", "\u00a0")),
		"blank target":        anEdit(set("target", " \u00a0\u3000")),
		"blank warn":          anEdit(set("warn", "  ")),
		"blank line":          anEdit(set("lines", []any{"x", "   "})),
		"empty line":          anEdit(set("lines", []any{""})),
		"one empty among two": anEdit(set("changes", []any{map[string]any{"new": "b"}, map[string]any{}})),
		"old of 4001":         anEdit(oneChange(s(4001), "b")),
		"new of 4001":         anEdit(oneChange("a", s(4001))),
		"old not a string":    anEdit(set("changes", []any{map[string]any{"old": 1, "new": "b"}})),
		"9 lines":             anEdit(set("lines", lines(9, "x"))),
		"line of 201":         anEdit(set("lines", lines(1, s(201)))),
		"lines null":          anEdit(set("lines", nil)),
		"lines a string":      anEdit(set("lines", "x")),
		"a line not a string": anEdit(set("lines", []any{1})),
		"warn of 201":         anEdit(set("warn", s(201))),
		"warn not a string":   anEdit(set("warn", []any{"x"})),
	} {
		if list, err := Parse(strings.NewReader(editDoc(edit))); err != ErrBad || list != nil {
			t.Errorf("%s: %+v %v, want ErrBad and no list", name, list, err)
		}
	}
	// A second "edit" key does not rescue a bad first.
	doc := `{"findings":[{"id":"a","group":"g","title":"t","edit":null,"edit":` + anEdit(nil) + `,"options":[{"id":"ok","label":"OK"}]}]}`
	if _, err := Parse(strings.NewReader(doc)); err != ErrBad {
		t.Errorf("a null edit before a good one: %v", err)
	}
}

// The lists of an edit are cut as they are read: a hostile one is never held whole.
func TestEditListsAreBounded(t *testing.T) {
	for name, edit := range map[string]string{
		"changes": `{"target":"x","changes":[` + strings.Repeat(`{"new":"b"},`, 1<<18) + `{"new":"b"}]}`,
		"lines":   `{"target":"x","changes":[{"new":"b"}],"lines":[` + strings.Repeat(`"x",`, 3<<18) + `"x"]}`,
	} {
		doc := editDoc(edit)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, err := Parse(strings.NewReader(doc))
		runtime.ReadMemStats(&after)
		if err != ErrBad {
			t.Errorf("%s: %v", name, err)
		}
		// The entry's own bytes are ~3 MB, held by the decoder and its growing buffer; decoding the list whole takes several times that.
		if got := after.TotalAlloc - before.TotalAlloc; got > 20<<20 {
			t.Errorf("%s: a %d-byte document allocated %d bytes", name, len(doc), got)
		}
	}
}

func TestEditRefusesHiddenCharacters(t *testing.T) {
	fields := map[string]func(string) string{
		"target": func(c string) string { return anEdit(func(m map[string]any) { m["target"] = "a" + c }) },
		"old":    func(c string) string { return anEdit(oneChange("a"+c, "b")) },
		"new":    func(c string) string { return anEdit(oneChange("a", "b"+c)) },
		"line":   func(c string) string { return anEdit(func(m map[string]any) { m["lines"] = []any{"a" + c} }) },
		"warn":   func(c string) string { return anEdit(func(m map[string]any) { m["warn"] = "a" + c }) },
	}
	hidden := map[string]string{"U+202E": "\u202e", "U+200B": "\u200b", "U+E0041": "\U000e0041", "NUL": "\x00", "CR": "\r",
		"ESC": "\x1b", "DEL": "\x7f", "U+0085": "\u0085", "U+2028": "\u2028", "U+2029": "\u2029", "U+FEFF": "\ufeff",
		// Drawn as nothing without being a control or format character: variation selectors, blank fillers, reserved ignorables.
		"U+FE00": "\ufe00", "U+FE0F after a letter": "\ufe0f", "U+E0100": "\U000e0100", "U+E01EF": "\U000e01ef", "U+E0000": "\U000e0000",
		"U+3164": "\u3164", "U+115F": "\u115f", "U+FFA0": "\uffa0", "U+034F": "\u034f", "U+2065": "\u2065", "U+17B4": "\u17b4",
		"U+180B": "\u180b", "U+2800": "\u2800", "a second U+FE0F": "\u26a0\ufe0f\ufe0f"}
	for field, doc := range fields {
		for name, c := range hidden {
			if list, err := Parse(strings.NewReader(editDoc(doc(c)))); err != ErrBad || list != nil {
				t.Errorf("%s with %s: %+v %v", field, name, list, err)
			}
		}
		// U+FE0F right after a pictograph is part of the emoji.
		if _, err := Parse(strings.NewReader(editDoc(doc(" \u26a0\ufe0f ok")))); err != nil {
			t.Errorf("%s with a warning sign: %v", field, err)
		}
		// Line breaks and tabs are part of the words of a change, and of nothing else.
		for name, c := range map[string]string{"a line break": "\n", "a tab": "\t"} {
			_, err := Parse(strings.NewReader(editDoc(doc(c))))
			if words := field == "old" || field == "new"; words != (err == nil) {
				t.Errorf("%s with %s: %v", field, name, err)
			}
		}
	}
}

// Only the edit's words are pasted to an agent: a title and a button's label are read as they always were.
func TestTitleAndLabelKeepTheirRule(t *testing.T) {
	doc := `{"findings":[{"id":"a","group":"g","title":"a\ufe0f\u3164\u2800  ","options":[{"id":"ok","label":"  \ufe0f"}]}]}`
	if list, err := Parse(strings.NewReader(doc)); err != nil || len(list) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestFindingWithoutEditUnchanged(t *testing.T) {
	list, err := Parse(strings.NewReader(`{"findings":[{"id":"a","group":"g","title":"t","options":[{"id":"ok","label":"OK"}]}]}`))
	if err != nil || len(list) != 1 || list[0].Edit != nil {
		t.Fatalf("%+v %v", list, err)
	}
	b, err := json.Marshal(list[0])
	want := `{"id":"a","group":"g","title":"t","collapsed":false,"options":[{"id":"ok","label":"OK"}],"needs_you":false}`
	if err != nil || string(b) != want {
		t.Fatalf("%s %v", b, err)
	}
}

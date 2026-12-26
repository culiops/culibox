package findings

import (
	"slices"
	"strings"
	"testing"
)

func TestNeedsYouContract(t *testing.T) {
	entry := func(id, extra string) string {
		return `{"id":"` + id + `","group":"g","title":"t",` + extra + `"options":[{"id":"ok","label":"OK"}]}`
	}
	parse := func(entries ...string) ([]Finding, error) {
		return Parse(strings.NewReader(`{"findings":[` + strings.Join(entries, ",") + `]}`))
	}

	list, err := parse(entry("a", `"needs_you":true,`), entry("b", ``), entry("c", `"needs_you":false,`),
		entry("d", `"collapsed":true,"needs_you":true,`), entry("e", `"needs_you":true,"collapsed":true,`),
		entry("f", `"needs_you":true,"collapsed":false,`))
	if err != nil {
		t.Fatal(err)
	}
	var marked []string
	for _, f := range list {
		if f.NeedsYou {
			marked = append(marked, f.ID)
		}
	}
	if !slices.Equal(marked, []string{"a", "f"}) {
		t.Fatalf("marked %v: a collapsed finding never needs the person", marked)
	}
	if got := NeedsYou(list); !slices.Equal(got, []string{"a", "f"}) {
		t.Fatalf("NeedsYou = %v", got)
	}
	if n := OpenCount(list); n != 4 {
		t.Fatalf("OpenCount = %d, want 4", n)
	}
	if got := NeedsYou(nil); len(got) != 0 {
		t.Fatalf("NeedsYou(nil) = %v", got)
	}
	for _, bad := range []string{`"yes"`, `1`, `"true"`, `{}`, `[]`} {
		if list, err := parse(entry("a", ``), entry("b", `"needs_you":`+bad+`,`)); err == nil {
			t.Errorf("needs_you %s: parsed %+v", bad, list)
		}
	}
}

// A caller for which silence means something needs to tell an empty list from
// no list at all.
func TestParseListed(t *testing.T) {
	for doc, want := range map[string]bool{
		`{}`:                             false,
		`{"readings":3}`:                 false,
		`{"finding":[]}`:                 false,
		`{"nested":{"findings":[]}}`:     false,
		`{"findings":[]}`:                true,
		`{"Findings":[]}`:                true, // the key is matched as Parse matches it
		`{"readings":3,"findings":[]}`:   true,
		`{"findings":[],"readings":"x"}`: true,
	} {
		list, listed, err := ParseListed(strings.NewReader(doc))
		if err != nil || listed != want || len(list) != 0 {
			t.Errorf("%s: %v, listed %v, %v; want listed %v", doc, list, listed, err, want)
		}
		if list, err := Parse(strings.NewReader(doc)); err != nil || len(list) != 0 {
			t.Errorf("%s: Parse = %v, %v; it takes a document with no list", doc, list, err)
		}
	}
	if _, listed, err := ParseListed(strings.NewReader(`{"findings":null}`)); err == nil || listed {
		t.Errorf("a null list: listed %v, %v", listed, err)
	}
}

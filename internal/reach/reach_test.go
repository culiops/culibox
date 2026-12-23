package reach

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func TestDiffSameNameGainedWrite(t *testing.T) {
	was := Of([]Item{{Kind: AWS, Name: "staging", Digest: Digest("read")}})
	now := Of([]Item{{Kind: AWS, Name: "staging", Write: true, Digest: Digest("write")}})
	if got, want := Diff(was, now), []string{"AWS connection staging can now write"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Diff = %q, want %q", got, want)
	}
	if got, want := Diff(now, was), []string{"AWS connection staging changed"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Diff back = %q, want %q", got, want)
	}
}

// Most serious first: gained write, added (one that can write before the
// others), changed, removed.
func TestDiffOrder(t *testing.T) {
	was := Of([]Item{
		{Kind: AWS, Name: "gone", Digest: "1"},
		{Kind: AWS, Name: "other", Digest: "1"},
		{Kind: Token, Name: "jira", Digest: "1"},
		{Kind: Web, Digest: "1"},
	})
	now := Of([]Item{
		{Kind: AWS, Name: "new", Digest: "1"},
		{Kind: AWS, Name: "newwrite", Write: true, Digest: "1"},
		{Kind: AWS, Name: "other", Digest: "2"},
		{Kind: Token, Name: "jira", Digest: "1"},
		{Kind: Web, Write: true, Digest: "2"},
	})
	want := []string{
		"Websites: now open to all",
		"AWS connection newwrite was added",
		"AWS connection new was added",
		"AWS connection other changed",
		"AWS connection gone was removed",
	}
	if got := Diff(was, now); !reflect.DeepEqual(got, want) {
		t.Errorf("Diff = %q\nwant %q", got, want)
	}
}

func TestDiffSentences(t *testing.T) {
	for _, c := range []struct {
		kind, name              string
		added, changed, removed string
	}{
		{AWS, "staging", "AWS connection staging was added", "AWS connection staging changed", "AWS connection staging was removed"},
		{GitHub, "", "GitHub access was added", "GitHub access changed", "GitHub access was removed"},
		{Token, "jira", "Token jira was added", "Token jira changed", "Token jira was removed"},
		{Secret, "X", "Secret X was added", "Secret X changed", "Secret X was removed"},
		{Env, "", "The project's variables changed", "The project's variables changed", "The project's variables changed"},
		{Web, "", "Websites changed", "Websites changed", "Websites changed"},
		{Folder, "~/x", "Shared folder ~/x was added", "Shared folder ~/x changed", "Shared folder ~/x was removed"},
		{Copy, "", "The private copy was added", "The private copy's settings changed", "The private copy was removed"},
		{Library, "server grafana", "Library server grafana was added", "Library server grafana changed", "Library server grafana was removed"},
		{Personal, "", "Your own settings now go into the box", "What goes into the box of your own settings changed", "Your own settings no longer go into the box"},
		{Program, "", "The project starts another program", "The project starts another program", "The project starts another program"},
		{Option, "Fast", "Fast is now on", "Fast changed", "Fast is now off"},
		{"later", "thing", "later thing was added", "later thing changed", "later thing was removed"},
	} {
		a, b := Of([]Item{{Kind: c.kind, Name: c.name, Digest: "1"}}), Of([]Item{{Kind: c.kind, Name: c.name, Digest: "2"}})
		for _, d := range []struct {
			was, now Set
			want     string
		}{{nil, a, c.added}, {a, b, c.changed}, {a, nil, c.removed}} {
			if got := Diff(d.was, d.now); !reflect.DeepEqual(got, []string{d.want}) {
				t.Errorf("%s: Diff = %q, want %q", c.kind, got, d.want)
			}
		}
	}
}

func TestDigestNoBoundaryCollision(t *testing.T) {
	if Digest("ab", "c") == Digest("a", "bc") || Digest("a") == Digest("a", "") || Digest() == Digest("") {
		t.Error("two different lists of parts have one digest")
	}
	if d := Digest("a", "b"); len(d) != 12 || d != Digest("a", "b") {
		t.Errorf("Digest = %q, want 12 stable hex", d)
	}
}

func TestEqualIgnoresOrder(t *testing.T) {
	a, b := Item{Kind: AWS, Name: "a", Digest: "1"}, Item{Kind: Token, Name: "b", Digest: "2"}
	if !(Set{b, a}).Equal(Set{a, b}) || !Of([]Item{b, a}).Equal(Of([]Item{a, b})) {
		t.Error("the order of the items decides equality")
	}
	if !(Set)(nil).Equal(Set{}) {
		t.Error("nil and empty differ")
	}
	w := a
	w.Write = true
	if (Set{a}).Equal(Set{w}) || (Set{a}).Equal(Set{a, b}) || (Set{a, b}).Equal(Set{a}) {
		t.Error("different sets are equal")
	}
}

// Two items of one name are one item that stands for both, so a change of
// either is seen.
func TestOfMergesOneName(t *testing.T) {
	a, b := Item{Kind: Folder, Name: "~/x", Digest: "1"}, Item{Kind: Folder, Name: "~/x", Digest: "2"}
	ab := Of([]Item{a, b})
	if len(ab) != 1 || !ab.Equal(Of([]Item{b, a})) || !Of(ab).Equal(ab) {
		t.Fatalf("Of = %+v", ab)
	}
	if got := Diff(Of([]Item{a}), ab); !reflect.DeepEqual(got, []string{"Shared folder ~/x changed"}) {
		t.Errorf("Diff = %q", got)
	}
	if !Of([]Item{a, a}).Equal(Of([]Item{a})) {
		t.Error("the same item twice is not the same item")
	}
	w := a
	w.Write = true
	if got := Of([]Item{a, w}); len(got) != 1 || !got[0].Write {
		t.Errorf("a merge lost Write: %+v", got)
	}
}

// Diff says something exactly when the sets differ: a difference with no
// sentence would be a change nobody is told about.
func TestDiffEmptyMeansEqual(t *testing.T) {
	var sets []Set
	for _, d := range []string{"1", "2"} {
		for _, w := range []bool{false, true} {
			for _, k := range []string{AWS, Web, Personal, "later"} {
				sets = append(sets, Set{{Kind: k, Name: "n", Digest: d, Write: w}}, Set{{Kind: k, Name: "n", Digest: d, Write: w}, {Kind: Env, Digest: d}})
			}
		}
	}
	sets = append(sets, nil)
	for _, a := range sets {
		for _, b := range sets {
			if eq, diff := a.Equal(b), Diff(a, b); eq != (len(diff) == 0) {
				t.Errorf("%+v and %+v: Equal %v, Diff %q", a, b, eq, diff)
			}
		}
	}
}

func TestSetJSON(t *testing.T) {
	in := Of([]Item{{Kind: Web, Write: true, Digest: "2"}, {Kind: AWS, Name: "a", Digest: "1"}})
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if want := `[{"kind":"aws","name":"a","digest":"1"},{"kind":"web","write":true,"digest":"2"}]`; string(raw) != want {
		t.Errorf("JSON = %s, want %s", raw, want)
	}
	var out Set
	if err := json.Unmarshal(raw, &out); err != nil || !out.Equal(in) || !slices.Equal(out, in) {
		t.Errorf("read back %+v (%v)", out, err)
	}
}

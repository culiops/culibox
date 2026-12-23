package reach

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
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
		{Personal, Account, "Your own settings now go into this account's sessions", "Your own settings in this account's sessions changed", "Your own settings no longer go into this account's sessions"},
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
	o := b
	o.Own = true
	if got := Of([]Item{a, o}); len(got) != 1 || !got[0].Own {
		t.Errorf("a merge lost Own: %+v", got)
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

// A label is the words for an item, not which one it is: a new label is no
// change, and the sentence uses it.
func TestLabelIsOnlyWords(t *testing.T) {
	was, now := Set{{Kind: Option, Name: "net", Label: "Network", Digest: "1"}}, Set{{Kind: Option, Name: "net", Label: "Network tools", Digest: "1"}}
	if !was.Equal(now) || Diff(was, now) != nil {
		t.Errorf("another label is a change: %q", Diff(was, now))
	}
	if got := Diff(nil, now); !slices.Equal(got, []string{"Network tools is now on"}) {
		t.Errorf("Diff = %q", got)
	}
}

func TestDiffAWSWithoutLabel(t *testing.T) {
	was, now := Set{{Kind: AWS, Digest: "1"}}, Set{{Kind: AWS, Digest: "2", Write: true}}
	if got := Diff(was, now); !slices.Equal(got, []string{"An AWS connection can now write"}) {
		t.Errorf("Diff = %q", got)
	}
	now[0].Label = "Deploy"
	if got := Diff(was, now); !slices.Equal(got, []string{"AWS connection Deploy can now write"}) {
		t.Errorf("Diff = %q", got)
	}
}

// This machine's own login in place of a binding is more, not less.
func TestDiffOwnLogin(t *testing.T) {
	own := func(kind string) Item { return Item{Kind: kind, Own: true, Write: true, Digest: "own"} }
	gh := Item{Kind: GitHub, Digest: "1"}
	named, inline := Item{Kind: AWS, Name: "staging", Digest: "1"}, Item{Kind: AWS, Label: "Read", Digest: "1"}
	for _, c := range []struct {
		was, now Set
		want     []string
	}{
		{Set{gh}, Set{own(GitHub)}, []string{"GitHub now uses this machine's login"}},
		{Set{own(GitHub)}, Set{gh}, []string{"GitHub no longer uses this machine's login"}},
		{Set{inline}, Set{own(AWS)}, []string{"AWS now uses this machine's login"}},
		{Set{own(AWS)}, Set{inline}, []string{"AWS no longer uses this machine's login"}},
		{Set{named}, Set{own(AWS)}, []string{"AWS now uses this machine's login", "AWS connection staging was removed"}},
		{Set{own(AWS)}, Set{named}, []string{"AWS connection staging was added", "AWS no longer uses this machine's login"}},
	} {
		if got := Diff(c.was, c.now); !slices.Equal(got, c.want) {
			t.Errorf("Diff = %q\nwant %q", got, c.want)
		}
	}
	a, b := own(GitHub), own(GitHub)
	b.Own = false
	if (Set{a}).Equal(Set{b}) || Diff(Set{a}, Set{b}) == nil {
		t.Error("a binding is taken for this machine's login")
	}
}

// A name can come from a config file or a record: nothing in it may break,
// reorder or hide a part of the sentence.
func TestDiffCleansNames(t *testing.T) {
	const bad = " a\x1b[2J\u202eb\u200b\n\u2028\u2066c\u0085 "
	for _, kind := range []string{AWS, Token, Secret, Folder, Library, Option, "later\u202e"} {
		for _, i := range []Item{{Kind: kind, Name: bad, Digest: "1"}, {Kind: kind, Name: "x", Label: bad, Digest: "1"}} {
			next := i
			next.Digest = "2"
			wide := next
			wide.Write = true
			for _, got := range slices.Concat(Diff(nil, Set{i}), Diff(Set{i}, nil), Diff(Set{i}, Set{next}), Diff(Set{i}, Set{wide})) {
				if i.Label == "" && !strings.Contains(got, "a [2J b c ") || strings.ContainsAny(got, "\x1b\n\u202e\u200b\u2028\u2066\u0085") {
					t.Errorf("%q: %+q", kind, got)
				}
			}
		}
	}
	if got := Diff(nil, Set{{Kind: Secret, Name: "\u202e", Digest: "1"}}); !slices.Equal(got, []string{"Secret (no readable name) was added"}) {
		t.Errorf("Diff = %q", got)
	}
}

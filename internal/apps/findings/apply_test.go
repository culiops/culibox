package findings

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"reflect"
	"strings"
	"testing"
)

// applying is anEdit that names the file its words are for, then changed by mut.
func applying(mut func(edit, apply map[string]any)) string {
	return anEdit(func(m map[string]any) {
		a := map[string]any{"skill": "release-notes", "whose": "project", "base": strings.Repeat("a", 64)}
		m["target"], m["apply"] = "release-notes", a
		if mut != nil {
			mut(m, a)
		}
	})
}

func TestApplyIsValidated(t *testing.T) {
	list, err := Parse(strings.NewReader(editDoc(applying(func(_, a map[string]any) { a["later"] = []any{1} }))))
	want := &Apply{Skill: "release-notes", Whose: "project", Base: strings.Repeat("a", 64)}
	if err != nil || !reflect.DeepEqual(list[0].Edit.Apply, want) {
		t.Fatalf("%+v %v", list, err)
	}
	if b, err := json.Marshal(list[0].Edit); err != nil || !strings.Contains(string(b), `"apply":{"skill":"release-notes","whose":"project","base":"aaaa`) {
		t.Fatalf("served: %s %v", b, err)
	}
	// An edit without it is served as before.
	list, err = Parse(strings.NewReader(editDoc(`{"target":"x","changes":[{"new":"b"}]}`)))
	if err != nil || list[0].Edit.Apply != nil {
		t.Fatalf("%+v %v", list, err)
	}
	if b, err := json.Marshal(list[0].Edit); err != nil || string(b) != `{"target":"x","changes":[{"old":"","new":"b"}]}` {
		t.Fatalf("served: %s %v", b, err)
	}

	set := func(k string, v any) func(_, _ map[string]any) { return func(_, a map[string]any) { a[k] = v } }
	// The page names the target, and CuliBox writes apply's skill: one name for both.
	name := func(v string) func(_, _ map[string]any) {
		return func(m, a map[string]any) { m["target"], a["skill"] = v, v }
	}
	target := func(v string) func(_, _ map[string]any) { return func(m, _ map[string]any) { m["target"] = v } }
	drop := func(k string) func(_, _ map[string]any) { return func(_, a map[string]any) { delete(a, k) } }
	with := func(changes ...any) func(_, _ map[string]any) {
		return func(m, _ map[string]any) { m["changes"] = changes }
	}
	change := func(old, new string) map[string]any { return map[string]any{"old": old, "new": new} }
	for name, edit := range map[string]string{
		"skill of 1":  applying(name("é")),
		"skill of 80": applying(name(strings.Repeat("é", 80))),
		"all digits":  applying(set("base", strings.Repeat("0123456789abcdef", 4))),
		"two changes": applying(with(change("a", "b"), change("c", ""))),
		"a person's":  applying(set("whose", "person")),
	} {
		if list, err := Parse(strings.NewReader(editDoc(edit))); err != nil || len(list) != 1 || list[0].Edit.Apply == nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	whole := func(v any) string { return anEdit(func(m map[string]any) { m["apply"] = v }) }
	for name, edit := range map[string]string{
		"null":                whole(nil),
		"a string":            whole("x"),
		"a number":            whole(1),
		"an array":            whole([]any{}),
		"a bool":              whole(false),
		"empty object":        whole(map[string]any{}),
		"no skill":            applying(drop("skill")),
		"empty skill":         applying(name("")),
		"blank skill":         applying(name(" \u00a0")),
		"skill of 81":         applying(name(strings.Repeat("é", 81))),
		"skill with a break":  applying(name("a\nb")),
		"skill with a tab":    applying(name("a\tb")),
		"hidden in the skill": applying(name("a\u200bb")),
		"skill not a string":  applying(set("skill", 1)),
		"another target":      applying(target("review-notes")),
		"target in capitals":  applying(target("Release-notes")),
		"target with a space": applying(target("release-notes ")),
		"no whose":            applying(drop("whose")),
		"empty whose":         applying(set("whose", "")),
		"whose null":          applying(set("whose", nil)),
		"a plugin's":          applying(set("whose", "plugin")),
		"a Library copy":      applying(set("whose", "library")),
		"whose upper case":    applying(set("whose", "Project")),
		"whose with a space":  applying(set("whose", "person ")),
		"whose not a string":  applying(set("whose", 1)),
		"no base":             applying(drop("base")),
		"empty base":          applying(set("base", "")),
		"base of 63":          applying(set("base", strings.Repeat("a", 63))),
		"base of 65":          applying(set("base", strings.Repeat("a", 65))),
		"base upper case":     applying(set("base", strings.Repeat("A", 64))),
		"base not hex":        applying(set("base", strings.Repeat("g", 64))),
		"base with a break":   applying(set("base", strings.Repeat("a", 64)+"\n")),
		"base not a string":   applying(set("base", 1)),
		"an addition":         applying(with(change("", "b"))),
		"old of white space":  applying(with(change(" \n\t", "b"))),
		"the second adds":     applying(with(change("a", "b"), change("", "c"))),
	} {
		if list, err := Parse(strings.NewReader(editDoc(edit))); err != ErrBad || list != nil {
			t.Errorf("%s: %+v %v, want ErrBad and no list", name, list, err)
		}
	}
	// A value of the wrong type refuses the list, also where a good one of the same key stands before it.
	for _, again := range []string{`"skill":1`, `"whose":true`, `"base":[]`} {
		doc := editDoc(`{"target":"x","changes":[{"old":"a","new":"b"}],"apply":{"skill":"x","whose":"person","base":"` +
			strings.Repeat("a", 64) + `",` + again + `}}`)
		if _, err := Parse(strings.NewReader(doc)); err != ErrBad {
			t.Errorf("%s after a good value: %v", again, err)
		}
	}
	// A second "apply" key does not rescue a bad first.
	good := `{"skill":"x","whose":"person","base":"` + strings.Repeat("a", 64) + `"}`
	doc := editDoc(`{"target":"x","changes":[{"old":"a","new":"b"}],"apply":null,"apply":` + good + `}`)
	if _, err := Parse(strings.NewReader(doc)); err != ErrBad {
		t.Errorf("a null apply before a good one: %v", err)
	}
}

type applyCase struct {
	Name    string   `json:"name"`
	Text    string   `json:"text"`
	Changes []Change `json:"changes"`
	After   *string  `json:"after"` // nil: the words do not fit
}

// The same list as the app's test_apply_cases.py reads: CuliBox and the app give the same answer to every case.
func TestApplyEdit(t *testing.T) {
	raw, err := os.ReadFile("testdata/apply.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []applyCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 30 {
		t.Fatalf("%d cases", len(cases))
	}
	for _, c := range cases {
		got, err := ApplyEdit(c.Text, c.Changes)
		switch {
		case c.After == nil && (err != ErrDoesNotFit || got != ""):
			t.Errorf("%s: %q %v, want ErrDoesNotFit and no text", c.Name, got, err)
		case c.After != nil && (err != nil || got != *c.After):
			t.Errorf("%s: %q %v, want %q", c.Name, got, err, *c.After)
		}
	}
}

// Where CuliBox says no and the app's check does not: the file is not one the app can see byte for byte, and a text that
// already runs something is not written at all.
func TestApplyEditIsStricterThanTheApp(t *testing.T) {
	text := "---\nname: x\n---\nRead the changes.\nAsk first.\n"
	one := []Change{{Old: "Ask first.", New: "Ask twice."}}
	if got, err := ApplyEdit(text, one); err != nil || got != strings.Replace(text, "first", "twice", 1) {
		t.Fatalf("%q %v", got, err)
	}
	for name, c := range map[string]struct {
		text    string
		changes []Change
	}{
		"a BOM":                            {"\ufeff" + text, one},
		"a BOM and no header":              {"\ufeffAsk first.\n", one},
		"CRLF":                             {strings.ReplaceAll(text, "\n", "\r\n"), one},
		"one CR far from the words":        {text + "a\rb\n", one},
		"a CR in the new words":            {text, []Change{{Old: "Ask first.", New: "Ask\rtwice."}}},
		"no changes":                       {text, nil},
		"old words replaced by themselves": {"aabb\n", []Change{{Old: "ab", New: "ab"}}},
		"a command elsewhere":              {text + "Status: !`git status`\n", one},
		"a command in the header":          {"---\ndescription: !`date`\n---\nAsk first.\n", one},
		"a name of the header with a mark": {"---\narguments: what\n---\nAsk first.\n!$what`x`\n", one},
		"a name before code elsewhere":     {text + "$HOME`x`\n", one},
	} {
		if got, err := ApplyEdit(c.text, c.changes); err != ErrDoesNotFit || got != "" {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

func TestBodyStart(t *testing.T) {
	for text, want := range map[string]int{
		"":                           0,
		"a\n---\n":                   0,
		" --- \na: 1\n---\nbody\n":   15,
		"---\na: 1\n---\nbody\n":     13,
		"---\na: 1\n---":             12,
		"---\na\n --- \nbody\n":      12,
		"---\na\n --- \nb\n --- \nc": 12,
		"---\na\n --- \nb\n---\nc":   18,
		"---\na: 1\nbody\n":          -1,
		"---":                        -1,
	} {
		if got := bodyStart(text); got != want {
			t.Errorf("%q: %d, want %d", text, got, want)
		}
	}
}

// Small texts and edits made at random, each result held against one built the plain way: the words found by looking at
// every place, the header as the lines up to the second "---".
func TestApplyEditAgainstAPlainBuild(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(from []string, n int) string {
		var b strings.Builder
		for range n {
			b.WriteString(from[r.IntN(len(from))])
		}
		return b.String()
	}
	// No "!", "`", "~" or "$": what runs is the case list's to test.
	parts := []string{"a", "b", "é", " ", "\n", "-", ".", "aa"}
	fitted := 0
	for range 6000 {
		header := ""
		if r.IntN(3) > 0 {
			header = "---\n" + pick([]string{"a", "b", "é", " ", "\n", "- ", ": "}, r.IntN(8)) + "\n---\n"
		}
		text := header + pick(parts, 4+r.IntN(20))
		var changes []Change
		for range 1 + r.IntN(3) {
			at := r.IntN(len([]rune(text)))
			old := string([]rune(text)[at:min(at+1+r.IntN(6), len([]rune(text)))])
			changes = append(changes, Change{Old: old, New: pick(parts, r.IntN(5))})
		}
		want, fits := plainBuild(text, header, changes)
		got, err := ApplyEdit(text, changes)
		if fits != (err == nil) || got != want {
			t.Fatalf("%q %+v: %q %v, want %q %v", text, changes, got, err, want, fits)
		}
		if err == nil {
			fitted++
			if !strings.HasPrefix(got, header) {
				t.Fatalf("%q %+v: the header changed: %q", text, changes, got)
			}
		}
	}
	if fitted < 300 {
		t.Fatalf("only %d of the edits fit: the test says little", fitted)
	}
}

// plainBuild is ApplyEdit written the slow way, for a text whose header, when it has one, is `header`.
func plainBuild(text, header string, changes []Change) (string, bool) {
	// A body that begins as a header would is taken for one.
	if header == "" && strings.TrimSpace(strings.Split(text, "\n")[0]) == "---" {
		return "", false
	}
	used := make([]int, len(text)) // 1 + the change that takes this byte
	for i, c := range changes {
		var at []int
		for p := 0; p+len(c.Old) <= len(text); p++ {
			if text[p:p+len(c.Old)] == c.Old {
				at = append(at, p)
			}
		}
		if strings.TrimSpace(c.Old) == "" || len(at) != 1 || at[0] < len(header) ||
			strings.Contains(c.New, c.Old) && !strings.Contains(strings.ReplaceAll(text, c.New, ""), c.Old) {
			return "", false
		}
		for p := at[0]; p < at[0]+len(c.Old); p++ {
			if used[p] != 0 {
				return "", false
			}
			used[p] = i + 1
		}
	}
	var b strings.Builder
	for p := 0; p < len(text); p++ {
		switch {
		case used[p] == 0:
			b.WriteByte(text[p])
		case p == 0 || used[p-1] != used[p]:
			b.WriteString(changes[used[p]-1].New)
		}
	}
	after := b.String()
	if after == text {
		return "", false
	}
	// The header ends where it ended: a text without one gets none, and one with one keeps it.
	if header == "" && strings.TrimSpace(strings.Split(after, "\n")[0]) == "---" {
		return "", false
	}
	return after, true
}

type wordsCase struct {
	Name string `json:"name"`
	Old  string `json:"old"`
	New  string `json:"new"`
	Body string `json:"body"`
	In   bool   `json:"in"`
}

// The same list as the app's tests of words_in read: CuliBox and the app say the same of every case.
func TestWordsStand(t *testing.T) {
	raw, err := os.ReadFile("testdata/words_in.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []wordsCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 26 {
		t.Fatalf("%d cases", len(cases))
	}
	for _, c := range cases {
		change := Change{Old: c.Old, New: c.New}
		if got := WordsStand(change, c.Body); got != c.In {
			t.Errorf("%s: %v, want %v", c.Name, got, c.In)
		}
		// In a whole file the header is not looked at.
		header := "---\nname: x\ndescription: " + strings.ReplaceAll(c.New, "\n", " ") + "\n---\n"
		if got := WordsStand(change, header+c.Body); got != c.In {
			t.Errorf("%s, under a header: %v, want %v", c.Name, got, c.In)
		}
	}
}

// Words that stood twice after the write and stand once now: the one that is left may be the other.
func TestWordsStandSince(t *testing.T) {
	c := Change{Old: "- Write it short.", New: "- Send it."}
	const own, now = "- Send it.\n- Read.\n- Send it.\n", "- Send it.\n- Read.\n- Check it.\n"
	if !WordsStand(c, now) || WordsStandSince(c, own, now) || !WordsStandSince(c, own, own) {
		t.Fatalf("%v %v %v", WordsStand(c, now), WordsStandSince(c, own, now), WordsStandSince(c, own, own))
	}
}

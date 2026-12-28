package skillruns

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// What a picker is shown is bounded and holds nothing that cannot be seen.
func TestNotReadIsBounded(t *testing.T) {
	w := newWorld(t)
	w.host(w.proj, "s1", w.run("a", sidA, w.proj, "ship", "one"))
	w.host(w.proj, "s2", w.run("b", sidA, w.proj, "ship", "two"))
	w.c.Clock = Limits{Files: 1}
	var picked []string
	for i := range 40 {
		picked = append(picked, fmt.Sprintf("kit:skill-%02d", i))
	}
	in := w.collect(w.project(), picked...)
	if len(in.NotRead) != maxNotRead {
		t.Fatalf("%d lines: %q", len(in.NotRead), in.NotRead)
	}
	// The counts stay, and the last line says how much is not told.
	wantLine(t, in, "1 conversation file not read")
	if last := in.NotRead[maxNotRead-1]; last != "22 more lines about what was not read are left out" {
		t.Errorf("last line %q", last)
	}
}

func TestPlaceIsBounded(t *testing.T) {
	w := newWorld(t)
	long := func(c string) string { return strings.Repeat(c, 150) }
	skills := filepath.Join(w.home, ".claude", "skills")
	for name, dir := range map[string]string{
		"deep": filepath.Join(w.home, long("a"), long("b"), "kit", "deep"),
		"wide": filepath.Join(w.root, "srv", long("c"), strings.Repeat("d", 220)),
	} {
		w.write(filepath.Join(dir, "SKILL.md"), skillFile(name, "Far."))
		w.link(dir, filepath.Join(skills, name))
	}
	unseen := filepath.Join(w.home, "a\u202eb", "odd")
	w.write(filepath.Join(unseen, "SKILL.md"), skillFile("odd", "Odd."))
	w.link(unseen, filepath.Join(skills, "odd"))

	in := w.collect(w.project(), "deep", "wide", "odd")
	for name, want := range map[string]string{"deep": "kit/deep", "wide": "", "odd": ""} {
		s := skillNamed(t, in, name)
		if s.Place != want || utf8.RuneCountInString(s.Place) > maxPlaceRunes || s.Text == "" {
			t.Errorf("%s: place %q, text of %d", name, s.Place, len(s.Text))
		}
	}
}

// leaving is a caller that goes away after it was asked left times whether it
// is still there.
type leaving struct {
	context.Context
	left *int
}

func (c leaving) Err() error {
	if *c.left--; *c.left < 0 {
		return context.Canceled
	}
	return nil
}

// Whenever the caller goes, the call comes back without doing the rest, and
// says that it did not read everything.
func TestStopsWhereverTheCallerGoes(t *testing.T) {
	w := newWorld(t)
	c := w.convo("a", sidA, w.proj)
	var picked []string
	for i := range 5 {
		name := fmt.Sprintf("s%d", i)
		picked = append(picked, name)
		c.skill(name).say("words")
		w.write(filepath.Join(w.memory(), name+".md"), note(sidA, "A lesson of "+name))
	}
	w.host(w.proj, "s1", c)

	for what, size := range map[string]func(ctx context.Context) (int, []string){
		"seen": func(ctx context.Context) (int, []string) {
			seen, lines, err := w.c.Seen(ctx, w.project())
			if err != nil {
				t.Fatal(err)
			}
			return len(seen), lines
		},
		"notes": func(ctx context.Context) (int, []string) {
			in, err := w.c.Collect(ctx, w.project(), picked)
			if err != nil {
				t.Fatal(err)
			}
			return len(in.Notes), in.NotRead
		},
	} {
		part := false
		for n := 0; n < 200; n++ {
			left := n
			got, lines := size(leaving{context.Background(), &left})
			if left >= 0 { // it never had to stop
				if got != 5 {
					t.Errorf("%s: %d of 5 with a caller that stays", what, got)
				}
				break
			}
			part = part || got > 0 && got < 5
			if got < 5 && !strings.Contains(strings.Join(lines, "\n"), "Not everything") {
				t.Errorf("%s: %d after %d, and no word of it: %q", what, got, n, lines)
			}
		}
		if !part {
			t.Errorf("%s: the caller's leaving does not stop the loop", what)
		}
	}
}

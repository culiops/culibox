package skillruns

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSeen(t *testing.T) {
	w := newWorld(t)
	w.write(filepath.Join(w.proj, ".claude", "skills", "ship", "SKILL.md"), skillFile("ship", "Ship."))
	w.write(filepath.Join(w.home, ".claude", "skills", "typed", "SKILL.md"), skillFile("typed", "Typed."))
	plugin := filepath.Join(w.home, ".claude", "plugins", "cache", "m", "kit", "1", "skills", "plan")
	c := w.convo("a", sidA, w.proj).
		skill("ship").say("one").
		skill("kit:plan").loaded(plugin, "Plan.").say("two").
		command("model").say("three"). // a built-in command is no skill
		command("typed").say("four").  // a skill the person typed, known from disk
		skill("ship").say("five")
	w.age(w.host(w.proj, "s1", c), time.Hour)
	// A resumed copy counts once.
	w.host(w.proj, "s2", w.convo("a", sidB, w.proj).skill("ship").say("one"))
	w.box(keyA, "-w", "s3", w.convo("b", sidC, "/w").
		skill("ship").
		skill("x.y").
		skill("gh"+"p_"+"a1B2c3a1B2c3a1B2c3a1B2c3a1B2c3a1B2c3").
		skill("-flag").
		skill("_private").
		skill(strings.Repeat("l", 101)).
		skill("Gone"))
	old := w.convo("o", sidC, w.proj)
	old.at = w.now.Add(-31 * 24 * time.Hour).UTC()
	w.host(w.proj, "s4", old.skill("ancient").say("old"))

	got, lines, err := w.c.Seen(context.Background(), w.project())
	if err != nil || len(lines) != 0 {
		t.Fatalf("%v %q", err, lines)
	}
	want := []SeenSkill{
		{Name: "ship", Whose: "project", Place: "~/proj/.claude/skills/ship", Runs: 3},
		{Name: "Gone", Whose: "missing", Runs: 1},
		{Name: "kit:plan", Whose: "plugin", Runs: 1},
		{Name: "typed", Whose: "person", Place: "~/.claude/skills/typed", Runs: 1},
		{Name: "x.y", Whose: "missing", Runs: 1},
	}
	if !slices.Equal(got, want) {
		t.Errorf("seen %+v, want %+v", got, want)
	}
}

func TestSeenSaysWhatItDidNotRead(t *testing.T) {
	w := newWorld(t)
	w.host(w.proj, "s1", w.run("a", sidA, w.proj, "ship", "one"))
	w.host(w.proj, "s2", w.run("b", sidA, w.proj, "ship", "two"))
	w.c.Clock = Limits{Files: 1}
	got, lines, err := w.c.Seen(context.Background(), w.project())
	if err != nil || len(got) != 1 || got[0].Runs != 1 || len(lines) != 1 {
		t.Errorf("%v %+v %q", err, got, lines)
	}
}

// A linked skill is named by where it really is.
func TestSeenNamesALinkedSkillsPlace(t *testing.T) {
	w := newWorld(t)
	far := filepath.Join(w.root, "srv", "kit", "far")
	w.write(filepath.Join(far, "SKILL.md"), skillFile("far", "Far."))
	w.link(far, filepath.Join(w.home, ".claude", "skills", "far"))
	w.host(w.proj, "s1", w.run("a", sidA, w.proj, "far", "one"))
	got, _, err := w.c.Seen(context.Background(), w.project())
	want := []SeenSkill{{Name: "far", Whose: "linked", Place: "kit/far", Runs: 1}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("seen %+v (%v), want %+v", got, err, want)
	}
}

// A box makes up what names it likes: they do not push the Host's out.
func TestSeenKeepsTheHostsNames(t *testing.T) {
	w := newWorld(t)
	w.host(w.proj, "s1", w.run("a", sidA, w.proj, "zz-host", "one"))
	// Several files: one holds at most maxRuns runs.
	for f := range 6 {
		flood := w.convo(fmt.Sprintf("b%d", f), sidB, "/w")
		for i := range 100 {
			flood.skill(fmt.Sprintf("made-up-%d-%d", f, i))
		}
		w.box(keyA, "-w", fmt.Sprintf("flood-%d", f), flood)
	}
	got, lines, err := w.c.Seen(context.Background(), w.project())
	if err != nil || len(got) != maxSeenSkills || !slices.Equal(lines, []string{"101 more skills ran and are not listed"}) {
		t.Fatalf("%v, %d skills, %q", err, len(got), lines)
	}
	if !slices.ContainsFunc(got, func(s SeenSkill) bool { return s.Name == "zz-host" }) {
		t.Errorf("the Host's skill was pushed out")
	}
}

// The cheap read of Seen finds every start the full one finds.
func TestStartsAreTheRunsOfAFullRead(t *testing.T) {
	files, err := filepath.Glob("testdata/*.jsonl")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	type start struct {
		skill, uuid string
		command     bool
		sha, dir    string
	}
	starts := func(tr Transcript) (out []start) {
		for _, r := range tr.Runs {
			out = append(out, start{r.Skill, r.UUID, r.Command, r.TextSHA, r.BaseDir})
		}
		return out
	}
	total := 0
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		full, err1 := ReadClaude(bytes.NewReader(b), TierHost, func(string) bool { return true })
		cheap, err2 := readClaudeStarts(bytes.NewReader(b), TierHost)
		if err1 != nil || err2 != nil || !slices.Equal(starts(cheap), starts(full)) {
			t.Errorf("%s: %+v, want %+v (%v %v)", file, starts(cheap), starts(full), err1, err2)
		}
		total += len(full.Runs)
	}
	if total < 10 {
		t.Errorf("only %d runs in the fixtures", total)
	}
}

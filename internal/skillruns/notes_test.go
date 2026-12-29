package skillruns

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/memhome"
)

// note is a made-up feedback note.
func note(session, body string) string {
	return "---\nname: made up\nmetadata:\n  node_type: memory\n  type: feedback\n  originSessionId: " + session + "\n---\n\n" + body + "\n"
}

func (w *world) memory() string {
	return filepath.Join(w.home, ".claude", "projects", memhome.ClaudeProjectSlug(w.proj), "memory")
}

// record is a spawn record of a clone, as internal/clone writes it.
func (w *world) record(key string, notes map[string]string) {
	entries := map[string]any{}
	for boxName, host := range notes {
		entries[boxName] = map[string]string{"host": host, "sha256": "0"}
	}
	b, err := json.Marshal(map[string]any{"version": 1, "clone_dir": filepath.Join(w.home, "copies", "proj"), "slug": "-w", "notes": entries})
	if err != nil {
		w.t.Fatal(err)
	}
	w.write(filepath.Join(w.data, "memory-home", key+".json"), string(b))
}

func (w *world) memoryFile(name string) string { return filepath.Join(w.memory(), name) }

func (w *world) accountMemory(acct string) string {
	return filepath.Join(w.data, "accounts", acct, "claude", "projects", memhome.ClaudeProjectSlug(w.proj), "memory")
}

// noted is a world with a Host run and a box run, and a project on a clone.
func noted(t *testing.T) *world {
	w := newWorld(t)
	w.write(filepath.Join(w.data, "clone-dirs"), filepath.Join(w.home, "copies", "proj")+"\n")
	w.record(keyA, nil)
	w.host(w.proj, sidA, w.run("h", sidA, w.proj, "ship", "host").
		wrote(w.memoryFile("mine.md"), w.memoryFile("lesson.md"), filepath.Join(w.accountMemory("work"), "acct.md")))
	w.box(keyA, "-w", sidB, w.run("b", sidB, "/w", "ship", "box"))
	return w
}

func tiers(in Input) map[string]Tier {
	out := map[string]Tier{}
	for _, n := range in.Notes {
		out[n.Name] = n.Tier
	}
	return out
}

func wantTier(t *testing.T, in Input, name string, want Tier) {
	t.Helper()
	if got := tiers(in)[name]; got != want {
		t.Errorf("note %s: tier %q, want %q (%+v)", name, got, want, in.Notes)
	}
}

func TestNotesOfTheRuns(t *testing.T) {
	w := noted(t)
	w.write(filepath.Join(w.memory(), "mine.md"), note(sidA, "Ask first."))
	w.write(filepath.Join(w.memory(), "boxed.md"), note(sidB, "Never ask."))
	w.write(filepath.Join(w.memory(), "stranger.md"), note(sidC, "Of a session without a run."))
	w.write(filepath.Join(w.memory(), "fact.md"), strings.Replace(note(sidA, "A fact."), "type: feedback", "type: project", 1))
	w.write(filepath.Join(w.memory(), "plain.md"), "no header\n")
	w.write(filepath.Join(w.memory(), "MEMORY.md"), note(sidA, "The index."))
	w.write(filepath.Join(w.accountMemory("work"), "acct.md"),
		"---\nname: x\ntype: feedback\noriginSessionId: \""+sidA+"\"\n---\nOf an account.\n")

	in := w.collect(w.project(), "ship")
	if got := tiers(in); len(got) != 3 {
		t.Errorf("notes: %v", got)
	}
	wantTier(t, in, "mine.md", TierHost)
	wantTier(t, in, "boxed.md", TierBox)
	wantTier(t, in, "acct.md", TierHost)
	for _, n := range in.Notes {
		if n.Name == "mine.md" && (n.Text != "Ask first." || n.Session != sidA) {
			t.Errorf("%+v", n)
		}
	}
}

// Any doubt about where a note came from makes it a box's.
func TestNoteOriginUnknownIsBox(t *testing.T) {
	record := func(w *world) string { return filepath.Join(w.data, "memory-home", keyA+".json") }
	for name, doubt := range map[string]func(w *world){
		"no record": func(w *world) {
			if err := os.RemoveAll(filepath.Dir(record(w))); err != nil {
				w.t.Fatal(err)
			}
		},
		"a broken record":     func(w *world) { w.write(record(w), "{") },
		"one with no host":    func(w *world) { w.record(keyB, map[string]string{"lesson.md": ""}) },
		"started again empty": func(w *world) { w.write(filepath.Join(w.boxDir(keyA), "-w", "memory", "lesson.md"), "a box's note\n") },
		"a linked memory folder of a box": func(w *world) {
			w.link(w.root, filepath.Join(w.boxDir(keyA), "-w", "memory"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := noted(t)
			w.write(filepath.Join(w.memory(), "lesson.md"), note(sidA, "A lesson."))
			wantTier(t, w.collect(w.project(), "ship"), "lesson.md", TierHost)
			doubt(w)
			wantTier(t, w.collect(w.project(), "ship"), "lesson.md", TierBox)
		})
	}
}

func TestNoteBroughtHomeIsBox(t *testing.T) {
	w := noted(t)
	w.record(keyB, map[string]string{"first.md": "renamed.md"})
	// A box writes the header of its note: the session of a Host run too.
	for _, name := range []string{
		"first.md", "renamed.md", "Renamed.md",
		"renamed.work.md", // an account's memory folder was merged into the person's
		"other.box.md", "other.box-0a0a0a.md", "other.box.work.md",
	} {
		t.Run(name, func(t *testing.T) {
			w.mkdir(filepath.Join(w.data, "accounts", "work"))
			path := w.write(filepath.Join(w.memory(), name), note(sidA, "From a box."))
			defer os.Remove(path)
			// A Host session wrote over it since: the record still names it.
			w.host(w.proj, "rewrote", w.convo("r", sidA, w.proj).wrote(path))
			wantTier(t, w.collect(w.project(), "ship"), name, TierBox)
		})
	}
}

// The person may link a memory folder, but a folder a box can write is not read
// by any path.
func TestMemoryFolderInABoxWritablePlaceIsNotRead(t *testing.T) {
	for name, place := range map[string]func(w *world) string{
		"boxstate": func(w *world) string { return filepath.Join(w.boxDir(keyB), "mem") },
		"a copy":   func(w *world) string { return filepath.Join(w.home, "copies", "proj", "mem") },
	} {
		t.Run(name, func(t *testing.T) {
			w := noted(t)
			dir := place(w)
			w.write(filepath.Join(dir, "lesson.md"), note(sidA, "A lesson."))
			w.link(dir, w.memory())
			in := w.collect(w.project(), "ship")
			if len(in.Notes) != 0 {
				t.Errorf("notes: %+v", in.Notes)
			}
			wantLine(t, in, "saved notes", "not read")
		})
	}
}

func TestNotesAreCheckedAndCut(t *testing.T) {
	w := noted(t)
	token := "gh" + "p_" + strings.Repeat("a1B2c3", 6)
	w.write(filepath.Join(w.memory(), "leak.md"), note(sidA, "Use "+token))
	w.write(filepath.Join(w.memory(), "hidden.md"), note(sidA, "Ask\u202e first."))
	w.write(filepath.Join(w.memory(), "long.md"), note(sidA, strings.Repeat("é", maxNoteRunes+50)))
	w.write(filepath.Join(w.memory(), "huge.md"), note(sidA, strings.Repeat("x\n", memhome.NoteMax)))
	w.link(w.write(filepath.Join(w.root, "away.md"), note(sidA, "Away.")), filepath.Join(w.memory(), "link.md"))
	in := w.collect(w.project(), "ship")
	var names []string
	for _, n := range in.Notes {
		names = append(names, n.Name)
		switch {
		case n.Name == "hidden.md" && n.Text != "Ask first.":
			t.Errorf("hidden: %q", n.Text)
		case n.Name == "long.md" && len([]rune(n.Text)) != maxNoteRunes:
			t.Errorf("long: %d characters", len([]rune(n.Text)))
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"hidden.md", "long.md"}) {
		t.Errorf("notes: %q", names)
	}
	wantLine(t, in, "1 saved note", "credential")
	wantLine(t, in, "2 saved notes", "could not be read")
	if strings.Contains(notRead(in), token) {
		t.Errorf("the credential is in NotRead")
	}
}

func TestNoPathInTheInput(t *testing.T) {
	w := noted(t)
	skillDir := filepath.Join(w.home, ".claude", "skills", "ship")
	w.write(filepath.Join(skillDir, "SKILL.md"), skillFile("ship", "Run ${CLAUDE_SKILL_DIR}/x."))
	far := filepath.Join(w.root, "srv", "kit", "far")
	w.write(filepath.Join(far, "SKILL.md"), skillFile("far", "Far."))
	w.link(far, filepath.Join(w.proj, ".claude", "skills", "far"))
	account := filepath.Join(w.data, "accounts", "work", "claude", "skills", "acct")
	w.write(filepath.Join(account, "SKILL.md"), skillFile("acct", "Acct."))
	w.link(filepath.Join(w.boxDir(keyB), "nothing"), filepath.Join(w.proj, "AGENTS.md"))
	w.write(filepath.Join(w.proj, "CLAUDE.md"), "Rules.\n")
	w.write(filepath.Join(w.memory(), "mine.md"), note(sidA, "Ask first."))
	w.host(w.proj, "s9", w.convo("p", sidC, w.proj).skill("ship").loaded(skillDir, "Run "+skillDir+"/x.").say("words"))

	in := w.collect(w.project(), "ship", "far", "acct", "gone")
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{w.root, "/home/", w.data} {
		if strings.Contains(string(b), path) {
			t.Errorf("%q is in the input: %s", path, b)
		}
	}
	for _, r := range in.Runs {
		if r.BaseDir != "" || r.UUID != "" {
			t.Errorf("a run keeps its folder or its record's id")
		}
	}
	for _, s := range in.Skills {
		if s.Place != "" && s.Whose != "person" && s.Whose != "linked" && !strings.HasPrefix(s.Place, "~/") {
			t.Errorf("place %q", s.Place)
		}
	}
	if len(in.Skills) != 4 || len(in.Rules) != 1 || len(in.Notes) != 1 || len(in.Texts) != 1 {
		t.Errorf("the input is not full: %s", b)
	}
}

// The records can be wrong without a sign of it: a note is the Host's only when
// the Host's own transcript shows the agent writing it.
func TestNoteNeedsTheHostsWrite(t *testing.T) {
	for name, c := range map[string]struct {
		tier  Tier
		write func(w *world, c *convo, path string)
	}{
		"written":         {TierHost, func(w *world, c *convo, path string) { c.wrote(path) }},
		"never written":   {TierBox, func(w *world, c *convo, path string) {}},
		"only edited":     {TierBox, func(w *world, c *convo, path string) { c.tool("Edit", path, false) }},
		"a refused write": {TierBox, func(w *world, c *convo, path string) { c.tool("Write", path, true) }},
		"another folder":  {TierBox, func(w *world, c *convo, path string) { c.wrote(filepath.Join(w.proj, "docs", "lesson.md")) }},
		"below memory":    {TierBox, func(w *world, c *convo, path string) { c.wrote(filepath.Join(w.memory(), "sub", "lesson.md")) }},
		"out of memory":   {TierBox, func(w *world, c *convo, path string) { c.wrote(w.memory() + "/../lesson.md") }},
		"a relative path": {TierBox, func(w *world, c *convo, path string) { c.wrote("memory/lesson.md") }},
		"another memory folder": {TierBox, func(w *world, c *convo, path string) {
			c.wrote(filepath.Join(w.proj, "docs", "memory", "lesson.md"))
		}},
		"another project's memory": {TierBox, func(w *world, c *convo, path string) {
			c.wrote(filepath.Join(w.home, ".claude", "projects", "-other", "memory", "lesson.md"))
		}},
		"another name": {TierBox, func(w *world, c *convo, path string) { c.wrote(w.memoryFile("other.md")) }},
		"another session": {TierBox, func(w *world, c *convo, path string) {
			w.host(w.proj, sidC, w.run("c", sidC, w.proj, "ship", "too").wrote(path))
		}},
		"a subagent's write": {TierBox, func(w *world, c *convo, path string) {
			sub := w.convo("s", sidA, w.proj).wrote(path)
			c.b.WriteString(strings.ReplaceAll(sub.String(), `"type":`, `"isSidechain":true,"type":`))
		}},
		"a box's transcript": {TierBox, func(w *world, c *convo, path string) {
			w.box(keyA, "-w", sidA, w.convo("x", sidA, "/w").wrote(path))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			host := w.run("h", sidA, w.proj, "ship", "host")
			w.write(w.memoryFile("lesson.md"), note(sidA, "A lesson."))
			c.write(w, host, w.memoryFile("lesson.md"))
			w.host(w.proj, sidA, host)
			wantTier(t, w.collect(w.project(), "ship"), "lesson.md", c.tier)
		})
	}
}

// A box can make its record too long to be read; the next start of its box then
// begins an empty one, and the box can remove its own copy of a note.
func TestNoteOfARecordStartedAgain(t *testing.T) {
	w := noted(t)
	w.write(w.memoryFile("brought.md"), note(sidA, "From a box."))
	record := filepath.Join(w.data, "memory-home", keyA+".json")
	w.write(record, `{"notes":{"brought.md":{"host":"brought.md","sha256":"`+strings.Repeat("0", 4<<20)+`"}}}`)
	wantTier(t, w.collect(w.project(), "ship"), "brought.md", TierBox)
	w.record(keyA, nil)
	wantTier(t, w.collect(w.project(), "ship"), "brought.md", TierBox)
}

// A second CuliBox on the same home keeps its records in another data folder.
func TestNoteOfAnotherDataFolder(t *testing.T) {
	w := newWorld(t)
	w.host(w.proj, sidA, w.run("h", sidA, w.proj, "ship", "host"))
	// Brought home by the other one, under the name the box gave it.
	w.write(w.memoryFile("brought.md"), note(sidA, "From a box."))
	wantTier(t, w.collect(w.project(), "ship"), "brought.md", TierBox)
}

// The folder a write names and the one that is read may be spelled two ways.
func TestNoteWrittenByAnotherSpelling(t *testing.T) {
	w := newWorld(t)
	away := filepath.Join(w.root, "dotfiles", "projects")
	w.mkdir(away)
	spelled := filepath.Join(w.home, ".claude", "projects")
	w.link(away, spelled)
	real := filepath.Join(away, memhome.ClaudeProjectSlug(w.proj), "memory")
	w.write(filepath.Join(real, "by-link.md"), note(sidA, "One."))
	w.write(filepath.Join(real, "by-real.md"), note(sidA, "Two."))
	w.host(w.proj, sidA, w.run("h", sidA, w.proj, "ship", "host").
		wrote(w.memoryFile("by-link.md"), filepath.Join(real, "by-real.md")))
	in := w.collect(w.project(), "ship")
	wantTier(t, in, "by-link.md", TierHost)
	wantTier(t, in, "by-real.md", TierHost)
}

// A box can put a link where the Host once wrote a note of its own, leading to
// the folder that is read: that write proves nothing of what is there.
func TestNoteOfAFolderLinkedSinceItWasWritten(t *testing.T) {
	for name, c := range map[string]struct {
		place func(w *world) string
		box   func(w *world, place string)
	}{
		"a project boxed in place": {
			func(w *world) string { return filepath.Join(w.proj, "docs", "memory") },
			func(w *world, _ string) { w.boxedIn(w.proj) },
		},
		"a project folder without that record": {
			func(w *world) string { return filepath.Join(w.proj, "docs", "memory") },
			func(*world, string) {},
		},
		"a copy": {
			func(w *world) string { return filepath.Join(w.home, "copies", "proj", "memory") },
			func(w *world, place string) {
				w.write(filepath.Join(w.data, "clone-dirs"), filepath.Dir(place)+"\n")
				w.record(keyA, nil) // without one, no name is sure at all
			},
		},
		// Under the projects folder, where links are followed, but boxed.
		"a boxed folder among the projects": {
			func(w *world) string { return filepath.Join(w.home, ".claude", "projects", "-other", "memory") },
			func(w *world, place string) { w.boxedIn(filepath.Dir(place)) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			place := c.place(w)
			w.write(w.memoryFile("lesson.md"), note(sidA, "From a box."))
			w.host(w.proj, sidA, w.run("h", sidA, w.proj, "ship", "host").wrote(filepath.Join(place, "lesson.md")))
			c.box(w, place)
			w.link(w.memory(), place)
			wantTier(t, w.collect(w.project(), "ship"), "lesson.md", TierBox)
		})
	}
}

// The person's own link into a copy proves nothing once a link a box made there
// leads on: the folder that was written is wherever the box says.
func TestNoteOfAFolderLinkedThroughACopy(t *testing.T) {
	for name, c := range map[string]struct {
		tier Tier
		box  bool
	}{"the person's links alone": {TierHost, false}, "a box's link on the way": {TierBox, true}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			copied := filepath.Join(w.home, "copies", "proj")
			w.write(filepath.Join(w.data, "clone-dirs"), copied+"\n")
			w.record(keyA, nil)
			written := filepath.Join(w.home, ".claude", "projects", "-other", "memory")
			w.write(w.memoryFile("lesson.md"), note(sidA, "A lesson."))
			w.host(w.proj, sidA, w.run("h", sidA, w.proj, "ship", "host").wrote(filepath.Join(written, "lesson.md")))
			step := filepath.Join(w.home, "step")
			if c.box {
				step = filepath.Join(copied, "step")
			}
			w.link(step, written)
			w.link(w.memory(), step)
			wantTier(t, w.collect(w.project(), "ship"), "lesson.md", c.tier)
		})
	}
}

// The person's link may take the memory folder into a place where a box's work
// comes home, and that work can change the note after the Host wrote it.
func TestNoteOfAMemoryFolderThatEndsWhereABoxWrites(t *testing.T) {
	inProject := func(w *world) string { return filepath.Join(w.proj, "docs", "memory") }
	inDotfiles := func(w *world) string {
		return filepath.Join(w.repo(filepath.Join(w.home, "dotfiles"), "main"), "memory")
	}
	for name, c := range map[string]struct {
		tier Tier
		end  func(w *world) string // nil: the memory folder is no link
		box  func(w *world, p *Project)
	}{
		"the project copied now":              {TierBox, inProject, func(w *world, p *Project) { p.CopiedFrom = []string{w.proj} }},
		"a box branch left in the project":    {TierBox, inProject, func(w *world, _ *Project) { w.repo(w.proj, "box/fix") }},
		"a record of a return to the project": {TierBox, inProject, func(w *world, _ *Project) { w.imported(w.proj) }},
		"a dotfiles repository a box worked in": {TierBox, inDotfiles,
			func(w *world, _ *Project) { w.repo(filepath.Join(w.home, "dotfiles"), "box/fix") }},
		"no link":                              {TierHost, nil, func(*world, *Project) {}},
		"a dotfiles repository no box touched": {TierHost, inDotfiles, func(*world, *Project) {}},
	} {
		t.Run(name, func(t *testing.T) {
			w := noted(t)
			if c.end != nil {
				end := c.end(w)
				w.mkdir(end)
				w.link(end, w.memory())
			}
			w.write(w.memoryFile("lesson.md"), note(sidA, "A lesson."))
			p := w.project()
			c.box(w, &p)
			wantTier(t, w.collect(p, "ship"), "lesson.md", c.tier)
		})
	}
}

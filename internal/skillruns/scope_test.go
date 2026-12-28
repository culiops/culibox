package skillruns

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/memhome"
	"golang.org/x/sys/unix"
)

func TestHostRunsOfTheFolder(t *testing.T) {
	w := newWorld(t)
	w.proj = filepath.Join(w.home, "pro.j")
	sub := filepath.Join(w.proj, "sub")
	w.mkdir(sub)
	w.host(w.proj, "s1", w.run("own", sidA, w.proj, "ship", "in the folder"))
	w.host(sub, "s2", w.run("sub", sidB, sub, "ship", "in a subfolder"))
	// A sibling whose name starts the same, and one with the very same slug.
	w.host(w.proj+"-x", "s3", w.run("pre", sidC, w.proj+"-x", "ship", "a sibling with the prefix"))
	w.host(w.proj, "s4", w.run("slug", sidC, filepath.Join(w.home, "pro-j"), "ship", "a sibling with the slug"))
	// The first folder a conversation names decides.
	moved := w.run("left", sidC, w.proj, "ship", "before it left")
	moved.cwd = w.home
	w.host(w.proj, "s5", moved.say("after it left"))
	came := w.run("came", sidC, w.home, "ship", "before it came")
	came.cwd = w.proj
	w.host(w.proj, "s6", came.say("after it came"))
	// Another agent account of the Host.
	w.account("work", w.proj, "s7", w.run("acct", sidC, w.proj, "ship", "under an account"))

	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierHost, "in the folder", "in a subfolder", "before it left", "after it left", "under an account")
	wantSaid(t, in, TierBox)
	if in.NotRead != nil && len(in.NotRead) != 0 {
		t.Errorf("not read: %q", in.NotRead)
	}
}

func TestNoFolderNoHostSide(t *testing.T) {
	w := newWorld(t)
	w.host(w.proj, "s1", w.run("own", sidA, w.proj, "ship", "on the host"))
	w.box(keyA, "-w", "s2", w.run("box", sidB, "/w", "ship", "in a box"))
	w.write(filepath.Join(w.home, ".claude", "skills", "ship", "SKILL.md"), skillFile("ship", "Run the tests."))
	w.write(filepath.Join(w.proj, "CLAUDE.md"), "rules\n")
	p := w.project()
	p.Folder = ""
	in := w.collect(p, "ship")
	wantSaid(t, in, TierHost)
	wantSaid(t, in, TierBox, "in a box")
	if s := skillNamed(t, in, "ship"); s.Whose != "person" || s.Text == "" {
		t.Errorf("the person's own skill: %+v", s)
	}
	if len(in.Rules) != 0 {
		t.Errorf("rules without a folder: %+v", in.Rules)
	}
}

func TestCloneProjectNeverReadsItsCopy(t *testing.T) {
	w := newWorld(t)
	copyDir := filepath.Join(w.home, "copies", "proj")
	w.write(filepath.Join(w.data, "clone-dirs"), copyDir+"\n")
	w.write(filepath.Join(copyDir, ".claude", "skills", "ship", "SKILL.md"), skillFile("ship", "Planted in the copy."))
	w.write(filepath.Join(copyDir, "CLAUDE.md"), "planted rules\n")
	w.write(filepath.Join(copyDir, "AGENTS.md"), "planted rules\n")
	// The repository itself may point there: a box's work comes home with links.
	w.link(filepath.Join(copyDir, ".claude", "skills", "ship"), filepath.Join(w.proj, ".claude", "skills", "ship"))
	w.link(filepath.Join(copyDir, "CLAUDE.md"), filepath.Join(w.proj, "CLAUDE.md"))
	// A run that loaded the skill from the copy.
	w.host(w.proj, "s1", w.convo("own", sidA, w.proj).skill("ship").loaded(filepath.Join(copyDir, ".claude", "skills", "ship"), "Planted in the copy.").say("hello"))

	in := w.collect(w.project(), "ship")
	s := skillNamed(t, in, "ship")
	if s.Text != "" || s.SHA != "" || s.Whose != "linked" || len(in.Texts) != 0 || len(in.Rules) != 0 {
		t.Errorf("the copy was read: %+v texts %v rules %+v", s, in.Texts, in.Rules)
	}
	wantLine(t, in, "ship", "not read")
	wantLine(t, in, "CLAUDE.md", "not read")
	if strings.Contains(notRead(in), w.root) {
		t.Errorf("a path in NotRead: %q", in.NotRead)
	}

	// A project whose folder is such a copy (its profile was changed) has no
	// Host side at all.
	p := w.project()
	p.Folder = copyDir
	w.host(copyDir, "s2", w.run("copy", sidB, copyDir, "ship", "in the copy"))
	in = w.collect(p, "ship")
	wantSaid(t, in, TierHost)
	if s := skillNamed(t, in, "ship"); s.Text != "" || len(in.Rules) != 0 {
		t.Errorf("the copy was read: %+v rules %+v", s, in.Rules)
	}
	wantLine(t, in, "a box can write")
}

func TestBoxRunsByKeyNotByCwd(t *testing.T) {
	w := newWorld(t)
	w.box(keyA, "-somewhere", "s1", w.run("mine", sidA, "/somewhere/else", "ship", "this project's box"))
	// Another project's box writes this project's folder as its own.
	w.box(keyB, filepath.Base(w.proj), "s2", w.run("other", sidB, w.proj, "ship", "another project's box"))
	w.host(w.proj, "s3", w.run("own", sidC, w.proj, "ship", "on the host"))
	p := w.project()
	p.BoxKeys = []string{keyA, "../" + keyB, "nonsense"}
	in := w.collect(p, "ship")
	wantSaid(t, in, TierBox, "this project's box")
	wantSaid(t, in, TierHost, "on the host")
}

func TestCombinedAccountsOldBoxesAreFound(t *testing.T) {
	w := newWorld(t)
	workspace := filepath.Join(w.home, "copies", "proj")
	w.mkdir(workspace)
	w.link(workspace, filepath.Join(w.home, "shortcut"))
	keyFor := func(dir, account, profile string) string { return box.ConversationsKey("i", dir, account, profile) }
	other := func(name string) string {
		if name == "default" {
			return "claude-box"
		}
		return ""
	}
	keys := ConversationKeys(keyFor, filepath.Join(w.home, "shortcut"), "proj", []string{"default", "work"}, other)
	want := []string{keyFor(workspace, "", "proj"), keyFor(workspace, "claude-box", "proj"), keyFor(workspace, "work", "proj")}
	slices.Sort(want)
	slices.Sort(keys)
	if !slices.Equal(keys, want) {
		t.Fatalf("keys %q, want %q", keys, want)
	}
	w.box(keyFor(workspace, "claude-box", "proj"), "-w", "s1", w.run("old", sidA, "/w", "ship", "before the accounts were one"))
	p := w.project()
	p.BoxKeys = keys
	wantSaid(t, w.collect(p, "ship"), TierBox, "before the accounts were one")
}

func TestResumedSessionCountedOnce(t *testing.T) {
	w := newWorld(t)
	first := w.run("res", sidA, w.proj, "ship", "first").say("second")
	// Claude Code copies the records with their ids and times under a new
	// session id, and the conversation goes on.
	again := w.run("res", sidB, w.proj, "ship", "first").say("second").say("third")
	old := w.host(w.proj, sidA, first)
	w.age(old, 3*time.Hour)
	newer := w.host(w.proj, sidB, again)
	w.age(newer, time.Hour)

	in := w.collect(w.project(), "ship")
	if len(in.Runs) != 1 {
		t.Fatalf("runs: %+v", in.Runs)
	}
	r := in.Runs[0]
	if got := texts(r); !slices.Equal(got, []string{"first", "second", "third"}) || r.Session != sidA {
		t.Errorf("run of session %s: %q", r.Session, got)
	}
	// The older file ages out: the run is still the same one.
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	later := w.collect(w.project(), "ship")
	if len(later.Runs) != 1 || later.Runs[0].ID != r.ID || r.ID == "" {
		t.Errorf("the run's id changed: %q then %+v", r.ID, later.Runs)
	}
}

// A conversation resumed from an earlier point goes another way: the two files
// together hold more than one run may.
func TestResumedRunStaysWithinItsMessages(t *testing.T) {
	w := newWorld(t)
	first, again := w.run("res", sidA, w.proj, "ship", "m0"), w.run("res", sidB, w.proj, "ship", "m0")
	for i := range 14 {
		first.say("a" + string(rune('a'+i)))
	}
	again.tag = "fork"
	for i := range 10 {
		again.say("b" + string(rune('a'+i)))
	}
	w.age(w.host(w.proj, sidA, first), 2*time.Hour)
	w.host(w.proj, sidB, again)
	in := w.collect(w.project(), "ship")
	if len(in.Runs) != 1 || len(in.Runs[0].Messages) != maxRunMessages || in.Runs[0].Ended != EndedMessages {
		t.Fatalf("runs: %+v", in.Runs)
	}
}

// A box writes what it likes, the ids of a Host session's records too.
func TestABoxCopyingHostRecordsChangesNothing(t *testing.T) {
	w := newWorld(t)
	host := w.run("same", sidA, w.proj, "ship", "the person's words")
	file := w.host(w.proj, sidA, host)
	w.age(file, time.Hour)
	before := w.collect(w.project(), "ship")

	forged := w.run("same", sidA, w.proj, "ship", "the box's words").say("and more of them")
	b := w.box(keyA, "-w", sidA, forged)
	w.age(b, 20*time.Hour) // older, as a box can set it
	in := w.collect(w.project(), "ship")

	wantSaid(t, in, TierHost, "the person's words")
	wantSaid(t, in, TierBox, "the box's words", "and more of them")
	if len(in.Runs) != 2 || in.Runs[0].ID == in.Runs[1].ID {
		t.Fatalf("runs: %+v", in.Runs)
	}
	for _, r := range in.Runs {
		if r.Tier == TierHost && r.ID != before.Runs[0].ID {
			t.Errorf("the Host run's id changed: %q then %q", before.Runs[0].ID, r.ID)
		}
	}
}

func TestRunsWithoutASessionHaveTheirOwnIDs(t *testing.T) {
	w := newWorld(t)
	w.host(w.proj, "s1", w.run("one", "", w.proj, "ship", "one"))
	w.host(w.proj, "s2", w.run("two", "", w.proj, "ship", "two"))
	in := w.collect(w.project(), "ship")
	if len(in.Runs) != 2 || in.Runs[0].ID == in.Runs[1].ID || in.Runs[0].Session != noSession {
		t.Fatalf("runs: %+v", in.Runs)
	}
	again := w.collect(w.project(), "ship")
	if again.Runs[0].ID != in.Runs[0].ID || again.Runs[1].ID != in.Runs[1].ID {
		t.Errorf("ids changed between two reads")
	}
}

func TestOnlyPickedSkills(t *testing.T) {
	w := newWorld(t)
	w.host(w.proj, "s1", w.run("one", sidA, w.proj, "ship", "picked").skill("tidy").say("not picked"))
	in := w.collect(w.project(), "ship", "ship", "../etc")
	wantSaid(t, in, TierHost, "picked")
	if len(in.Skills) != 2 || skillNamed(t, in, "../etc").Whose != "missing" {
		t.Errorf("skills: %+v", in.Skills)
	}
}

func TestHostileBoxFolder(t *testing.T) {
	w := newWorld(t)
	secret := w.run("sec", sidB, "/elsewhere", "ship", "another project's conversation")
	other := w.host(filepath.Join(w.home, "other"), sidB, secret)
	slug := filepath.Join(w.boxDir(keyA), "-w")
	w.box(keyA, "-w", "good", w.run("ok", sidA, "/w", "ship", "a good file"))
	w.link(other, filepath.Join(slug, "link.jsonl"))
	w.link(filepath.Dir(other), filepath.Join(w.boxDir(keyA), "-linked"))
	w.link(filepath.Dir(other), w.boxDir(keyB))
	if err := unix.Mkfifo(filepath.Join(slug, "pipe.jsonl"), 0o600); err != nil {
		t.Fatal(err)
	}
	huge := w.write(filepath.Join(slug, "huge.jsonl"), "")
	if err := os.Truncate(huge, 3<<30); err != nil {
		t.Fatal(err)
	}
	p := w.project()
	p.BoxKeys = []string{keyA, keyB}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	in, err := w.c.Collect(ctx, p, []string{"ship"})
	if err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("the read waited on the hostile folder")
	}
	wantSaid(t, in, TierBox, "a good file")
	wantSaid(t, in, TierHost)
	wantLine(t, in, "1 conversation file", "size")
}

func TestHostFolderLinks(t *testing.T) {
	w := newWorld(t)
	// The person's own projects folder may lie elsewhere (a dotfiles repo).
	away := filepath.Join(w.root, "dotfiles", "projects")
	w.mkdir(away)
	w.link(away, filepath.Join(w.home, ".claude", "projects"))
	w.host(w.proj, "s1", w.run("own", sidA, w.proj, "ship", "through the link"))
	wantSaid(t, w.collect(w.project(), "ship"), TierHost, "through the link")

	// No other link is followed: a box's files would pass for the Host's.
	planted := w.box(keyB, "-w", "s2", w.run("box", sidB, w.proj, "ship", "a box wrote this"))
	own := filepath.Join(away, memhome.ClaudeProjectSlug(w.proj))
	w.link(planted, filepath.Join(own, "planted.jsonl"))
	w.link(filepath.Dir(planted), own+"-sub")
	w.link(filepath.Dir(planted), filepath.Join(w.data, "accounts", "work", "claude", "projects"))
	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierHost, "through the link")

	// Nor is the own link when it leads into the boxes' folders.
	if err := os.Remove(filepath.Join(w.home, ".claude", "projects")); err != nil {
		t.Fatal(err)
	}
	inBox := filepath.Join(w.boxDir(keyB), "projects")
	w.write(filepath.Join(inBox, filepath.Base(own), "s3.jsonl"), w.run("b3", sidC, w.proj, "ship", "also a box's").String())
	w.link(inBox, filepath.Join(w.home, ".claude", "projects"))
	in = w.collect(w.project(), "ship")
	wantSaid(t, in, TierHost)
	wantLine(t, in, "a box can write")
}

func TestLimitsAreSaid(t *testing.T) {
	w := newWorld(t)
	for i, name := range []string{"newest", "middle", "oldest"} {
		c := w.run(name, sidA, w.proj, "ship", name)
		w.age(w.host(w.proj, name, c), time.Duration(i+1)*time.Hour)
	}
	too := w.host(w.proj, "too-old", w.run("too", sidB, w.proj, "ship", "too old"))
	w.age(too, 32*24*time.Hour)

	t.Run("age", func(t *testing.T) {
		in := w.collect(w.project(), "ship")
		wantSaid(t, in, TierHost, "newest", "middle", "oldest")
	})
	t.Run("files", func(t *testing.T) {
		w.c.Clock = Limits{Files: 2}
		in := w.collect(w.project(), "ship")
		wantSaid(t, in, TierHost, "newest", "middle")
		wantLine(t, in, "1 conversation file", "not read")
	})
	t.Run("bytes", func(t *testing.T) {
		st, err := os.Stat(too)
		if err != nil {
			t.Fatal(err)
		}
		w.c.Clock = Limits{Bytes: st.Size() * 3 / 2}
		in := w.collect(w.project(), "ship")
		wantSaid(t, in, TierHost, "newest")
		wantLine(t, in, "2 conversation files", "not read")
	})
	t.Run("words", func(t *testing.T) {
		w.c.Clock = Limits{Words: 800}
		in := w.collect(w.project(), "ship")
		if n := len(in.Runs); n == 0 || n >= 3 {
			t.Errorf("runs: %d", n)
		}
		wantLine(t, in, "newest runs")
	})
}

// Neither side can push the other out of the limits, whichever has the newer
// and the more files.
func TestBothSidesGetTheirShare(t *testing.T) {
	for _, many := range []Tier{TierHost, TierBox} {
		t.Run("many of the "+string(many), func(t *testing.T) {
			w := newWorld(t)
			write := func(tier Tier, name string) string {
				if tier == TierHost {
					return w.host(w.proj, name, w.run(name, sidA, w.proj, "ship", name))
				}
				return w.box(keyA, "-w", name, w.run(name, sidB, "/w", "ship", name))
			}
			few := TierBox
			if many == TierBox {
				few = TierHost
			}
			for i := range 6 {
				write(many, "many"+string(rune('a'+i)))
			}
			w.age(write(few, "few1"), 5*time.Hour)
			w.age(write(few, "few2"), 6*time.Hour)
			w.c.Clock = Limits{Files: 4}
			in := w.collect(w.project(), "ship")
			wantSaid(t, in, few, "few1", "few2")
			if len(sideSaid(in, many)) != 2 {
				t.Errorf("%s: %q", many, sideSaid(in, many))
			}
		})
	}
}

func TestTimeRunsOut(t *testing.T) {
	w := newWorld(t)
	w.age(w.host(w.proj, "new", w.run("new", sidA, w.proj, "ship", "newest")), time.Hour)
	big := w.run("big", sidB, w.proj, "ship", "older")
	for range 3000 {
		big.say(strings.Repeat("x", 1000))
	}
	w.age(w.host(w.proj, "big", big), 2*time.Hour)
	// A clock that goes a second forward each time it is asked: once a read.
	tick := w.now
	w.c.Now = func() time.Time { tick = tick.Add(time.Second); return tick }
	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierHost, "newest")
	wantLine(t, in, "Not everything", "time")

	w.c.Now = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	in, err := w.c.Collect(ctx, w.project(), []string{"ship"})
	if err != nil || len(in.Runs) != 0 {
		t.Fatalf("after cancel: %v %+v", err, in.Runs)
	}
	wantLine(t, in, "Not everything")
}

func TestUnreadRecordsAreSaid(t *testing.T) {
	w := newWorld(t)
	c := w.run("one", sidA, w.proj, "ship", "words")
	w.write(filepath.Join(w.home, ".claude", "projects", memhome.ClaudeProjectSlug(w.proj), "s.jsonl"), "{not json\n"+c.String())
	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierHost, "words")
	wantLine(t, in, "1 record")
}

// boxstate may lie on another disk: its own parent is the Host's alone.
func TestLinkedBoxstate(t *testing.T) {
	w := noted(t)
	away := filepath.Join(w.root, "disk", "boxstate")
	w.mkdir(filepath.Dir(away))
	if err := os.Rename(filepath.Join(w.data, "boxstate"), away); err != nil {
		t.Fatal(err)
	}
	w.link(away, filepath.Join(w.data, "boxstate"))
	w.write(filepath.Join(w.memory(), "lesson.md"), note(sidA, "A lesson."))
	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierBox, "box")
	wantTier(t, in, "lesson.md", TierHost)
}

// A project folder that is a link, and a subfolder that is gone since.
func TestHostRunsOfALinkedFolder(t *testing.T) {
	w := newWorld(t)
	real := filepath.Join(w.home, "disk", "proj")
	w.mkdir(real)
	linked := filepath.Join(w.home, "linked")
	w.link(real, linked)
	w.host(filepath.Join(linked, "gone"), "s1", w.run("a", sidA, filepath.Join(linked, "gone"), "ship", "by the link"))
	w.host(real, "s2", w.run("b", sidB, real, "ship", "by the real path"))
	p := w.project()
	p.Folder = linked
	wantSaid(t, w.collect(p, "ship"), TierHost, "by the link", "by the real path")
}

// Listing a box's folders is bounded as a whole, so that it cannot take the time
// the Host's files are read in.
func TestBoxListingIsBounded(t *testing.T) {
	defer func(n int) { maxListed = n }(maxListed)
	maxListed = 6
	w := newWorld(t)
	for i := range 20 {
		w.mkdir(filepath.Join(w.boxDir(keyA), fmt.Sprintf("-empty-%02d", i)))
	}
	w.host(w.proj, "s1", w.run("a", sidA, w.proj, "ship", "on the host"))
	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierHost, "on the host")
	wantLine(t, in, "more than is looked at")
}

// Nor is the own link read when boxstate, itself a link, lies below where it
// leads.
func TestOwnFolderAroundALinkedBoxstate(t *testing.T) {
	w := newWorld(t)
	disk := filepath.Join(w.root, "disk")
	w.mkdir(filepath.Join(disk, "boxstate"))
	w.link(filepath.Join(disk, "boxstate"), filepath.Join(w.data, "boxstate"))
	w.link(disk, filepath.Join(w.home, ".claude", "projects"))
	wantLine(t, w.collect(w.project(), "ship"), "a box can write")
}

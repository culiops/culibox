package skillruns

import (
	"context"
	"fmt"
	"maps"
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

// Each side has its own half of the files: tiny files of a box cost it next to
// no bytes, and it took turns by bytes.
func TestTinyBoxFilesDoNotPushTheHostOut(t *testing.T) {
	w := newWorld(t)
	var want []string
	for i := range 8 {
		name := fmt.Sprintf("host%d", i)
		want = append(want, name)
		c := w.run(name, sidA, w.proj, "ship", name).say(strings.Repeat("y ", 600))
		w.age(w.host(w.proj, name, c), time.Duration(i+2)*time.Hour)
		want = append(want, strings.TrimSpace(strings.Repeat("y ", 600)))
	}
	// More of them than the files read in all.
	for i := range 500 {
		w.write(filepath.Join(w.boxDir(keyA), "-w", fmt.Sprintf("tiny%03d.jsonl", i)), "{}\n")
	}
	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierHost, want...)
	wantLine(t, in, "conversation files not read")
}

func TestASparseBoxFileDoesNotEatTheHostsBytes(t *testing.T) {
	w := newWorld(t)
	long := strings.TrimSpace(strings.Repeat("y ", 700))
	for i := range 3 {
		c := w.run(fmt.Sprintf("host%d", i), sidA, w.proj, "ship", fmt.Sprintf("host%d", i))
		for range 8 {
			c.say(long)
		}
		w.age(w.host(w.proj, fmt.Sprintf("s%d", i), c), time.Duration(i+2)*time.Hour)
	}
	w.sparse(filepath.Join(w.boxDir(keyA), "-w", "sparse.jsonl"), 84_000)
	w.c.Clock = Limits{Bytes: 100_000}
	in := w.collect(w.project(), "ship")
	for i := range 3 {
		if !slices.Contains(sideSaid(in, TierHost), fmt.Sprintf("host%d", i)) {
			t.Errorf("host%d was not read: %q", i, in.NotRead)
		}
	}
	wantLine(t, in, "1 conversation file not read")
}

func TestASlowBoxFileDoesNotEatTheHostsTime(t *testing.T) {
	w := newWorld(t)
	for i := range 3 {
		name := fmt.Sprintf("host%d", i)
		w.age(w.host(w.proj, name, w.run(name, sidA, w.proj, "ship", name)), time.Duration(i+2)*time.Hour)
	}
	w.sparse(filepath.Join(w.boxDir(keyA), "-w", "sparse.jsonl"), 200<<20)
	// A clock that goes a second forward each time it is asked: once a read.
	tick := w.now
	w.c.Now = func() time.Time { tick = tick.Add(time.Second); return tick }
	w.c.Clock = Limits{Time: 90 * time.Second}
	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierHost, "host0", "host1", "host2")
	wantLine(t, in, "time")
}

// And the other way round: a long conversation of the Host's leaves the boxes
// their half.
func TestASlowHostFileLeavesTheBoxesTheirTime(t *testing.T) {
	w := newWorld(t)
	big := w.host(w.proj, "big", w.run("big", sidA, w.proj, "ship", "host"))
	if err := os.Truncate(big, 200<<20); err != nil {
		t.Fatal(err)
	}
	w.box(keyA, "-w", "s1", w.run("box", sidB, "/w", "ship", "box"))
	// A clock that goes a second forward each time it is asked: once a read.
	tick := w.now
	w.c.Now = func() time.Time { tick = tick.Add(time.Second); return tick }
	w.c.Clock = Limits{Time: 90 * time.Second}
	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierBox, "box")
	wantLine(t, in, "time")
}

// What is read after the transcripts has time of its own.
func TestTheTranscriptsLeaveTimeForTheRest(t *testing.T) {
	w := noted(t)
	w.write(filepath.Join(w.home, ".claude", "skills", "ship", "SKILL.md"), skillFile("ship", "Ship."))
	w.write(filepath.Join(w.proj, "CLAUDE.md"), "Rules.\n")
	w.write(w.memoryFile("mine.md"), note(sidA, "Ask first."))
	big := w.sparse(filepath.Join(w.boxDir(keyA), "-w", "big.jsonl"), 50<<20)
	w.age(big, 3*time.Hour)
	// The transcripts' time is over in the middle of the big file.
	w.clock(60, 135*time.Second)
	w.c.Clock = Limits{Time: 150 * time.Second}
	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierHost, "host")
	wantLine(t, in, "time")
	if s := skillNamed(t, in, "ship"); s.Text == "" || len(in.Rules) != 1 {
		t.Errorf("the skill and the rules: %+v %+v (%q)", s, in.Rules, in.NotRead)
	}
	wantTier(t, in, "mine.md", TierHost)
}

func TestOneDeadlineForTheWholeCall(t *testing.T) {
	w := noted(t)
	w.write(filepath.Join(w.home, ".claude", "skills", "ship", "SKILL.md"), skillFile("ship", "Ship."))
	w.write(filepath.Join(w.proj, "CLAUDE.md"), "Rules.\n")
	w.write(w.memoryFile("mine.md"), note(sidA, "Ask first."))
	w.clock(1, 151*time.Second)
	w.c.Clock = Limits{Time: 150 * time.Second}
	in := w.collect(w.project(), "ship")
	if s := skillNamed(t, in, "ship"); s.Text != "" || len(in.Rules) != 0 || len(in.Notes) != 0 || len(in.Runs) != 0 {
		t.Errorf("read after the time: %+v %+v %+v", s, in.Rules, in.Notes)
	}
	wantLine(t, in, "time")
	wantLine(t, in, "ship", "SKILL.md", "not read")

	w.clock(1, 151*time.Second)
	seen, lines, err := w.c.Seen(context.Background(), w.project())
	if err != nil || len(seen) != 0 || !strings.Contains(strings.Join(lines, "\n"), "time") {
		t.Errorf("seen %+v %q %v", seen, lines, err)
	}
}

// What is left unread is said, each kind of it.
func TestSilentKindsAreSaid(t *testing.T) {
	closed := func(w *world, dir string) {
		if os.Geteuid() == 0 {
			w.t.Skip("root reads every folder")
		}
		w.mkdir(dir)
		if err := os.Chmod(dir, 0); err != nil {
			w.t.Fatal(err)
		}
		w.t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	}
	projects := func(w *world) string { return filepath.Join(w.home, ".claude", "projects") }
	slug := func(w *world) string { return filepath.Join(projects(w), memhome.ClaudeProjectSlug(w.proj)) }
	for name, c := range map[string]struct {
		line  []string
		setup func(w *world)
	}{
		"a linked accounts folder": {[]string{"agent accounts", "link"}, func(w *world) {
			w.link(w.root, filepath.Join(w.data, "accounts"))
		}},
		"a closed accounts folder": {[]string{"agent accounts", "could not"}, func(w *world) { closed(w, filepath.Join(w.data, "accounts")) }},
		"a linked account":         {[]string{"agent account", "link"}, func(w *world) { w.link(w.root, filepath.Join(w.data, "accounts", "work")) }},
		"a closed projects folder": {[]string{"Host conversations", "could not"}, func(w *world) { closed(w, projects(w)) }},
		"a closed boxstate":        {[]string{"box conversations", "could not"}, func(w *world) { closed(w, filepath.Join(w.data, "boxstate")) }},
		"a linked Host transcript": {[]string{"linked conversation file"}, func(w *world) {
			w.link(w.root+"/x", filepath.Join(slug(w), "l.jsonl"))
		}},
		"a linked box transcript": {[]string{"linked conversation file"}, func(w *world) {
			w.link(w.root+"/x", filepath.Join(w.boxDir(keyA), "-w", "l.jsonl"))
		}},
		"a linked box folder": {[]string{"linked folder of box"}, func(w *world) { w.link(w.root, filepath.Join(w.boxDir(keyA), "-l")) }},
		"a transcript without a folder": {[]string{"1 conversation file", "no folder"}, func(w *world) {
			w.write(filepath.Join(slug(w), "n.jsonl"), `{"type":"summary"}`+"\n")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c.setup(w)
			wantLine(t, w.collect(w.project(), "ship"), c.line...)
		})
	}
	t.Run("records that cannot be read", func(t *testing.T) {
		w := noted(t)
		w.write(w.memoryFile("mine.md"), note(sidA, "Ask first."))
		w.write(filepath.Join(w.data, "memory-home", keyB+".json"), "{")
		wantLine(t, w.collect(w.project(), "ship"), "records", "from a box")
	})
}

// A folder that was boxed in place can be written by that box: nothing in it
// passes for the Host's. The project's own folder is read all the same.
func TestBoxedWorkspaces(t *testing.T) {
	projects := func(w *world) string { return filepath.Join(w.home, ".claude", "projects") }
	const whole, one = "The folder of Host conversations leads into", "A folder of Host conversations is one"
	for name, c := range map[string]struct {
		line  string
		boxed func(w *world) string
	}{
		"the projects folder": {whole, projects},
		"around it":           {whole, func(w *world) string { return filepath.Join(w.home, ".claude") }},
		"one folder of it": {one, func(w *world) string {
			return filepath.Join(projects(w), memhome.ClaudeProjectSlug(w.proj))
		}},
		"where it links to": {whole, func(w *world) string {
			dots := filepath.Join(w.home, "dotfiles")
			w.mkdir(filepath.Join(dots, "projects"))
			w.link(filepath.Join(dots, "projects"), projects(w))
			return dots
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			dir := c.boxed(w)
			w.host(w.proj, "s1", w.run("a", sidA, w.proj, "ship", "written by a box"))
			w.boxedIn(dir)
			in := w.collect(w.project(), "ship")
			wantSaid(t, in, TierHost)
			wantLine(t, in, c.line, "a box can write")
		})
	}
	t.Run("an account's projects", func(t *testing.T) {
		w := newWorld(t)
		w.account("work", w.proj, "s1", w.run("a", sidA, w.proj, "ship", "written by a box"))
		w.boxedIn(filepath.Join(w.data, "accounts", "work"))
		in := w.collect(w.project(), "ship")
		wantSaid(t, in, TierHost)
		wantLine(t, in, "a box can write")
	})
	t.Run("a memory folder", func(t *testing.T) {
		w := noted(t)
		dir := filepath.Join(w.home, "notes", "mem")
		w.write(filepath.Join(dir, "mine.md"), note(sidA, "Ask first."))
		w.link(dir, w.memory())
		w.boxedIn(filepath.Join(w.home, "notes"))
		in := w.collect(w.project(), "ship")
		if len(in.Notes) != 0 {
			t.Errorf("notes: %+v", in.Notes)
		}
		wantLine(t, in, "saved notes", "not read")
	})
	t.Run("a linked skill and the project's folder", func(t *testing.T) {
		w := newWorld(t)
		other := filepath.Join(w.home, "other", "skills", "far")
		w.write(filepath.Join(other, "SKILL.md"), skillFile("far", "A box wrote this."))
		w.link(other, filepath.Join(w.home, ".claude", "skills", "far"))
		w.write(filepath.Join(w.proj, ".claude", "skills", "mine", "SKILL.md"), skillFile("mine", "Of the project."))
		w.write(filepath.Join(w.proj, "CLAUDE.md"), "Rules.\n")
		w.host(w.proj, "s1", w.run("a", sidA, w.proj, "mine", "on the host"))
		w.boxedIn(filepath.Join(w.home, "other"), w.proj)
		in := w.collect(w.project(), "mine", "far")
		// Boxed in place, the person's linked skill is read, and marked.
		if s := skillNamed(t, in, "far"); s.Text == "" || !s.BoxMayWrite {
			t.Errorf("far: %+v", s)
		}
		if s := skillNamed(t, in, "mine"); s.Text == "" || len(in.Rules) != 1 {
			t.Errorf("the project's folder: %+v %+v (%q)", s, in.Rules, in.NotRead)
		}
		wantSaid(t, in, TierHost, "on the host")
	})
	t.Run("a plugin's folder", func(t *testing.T) {
		w := newWorld(t)
		dir := filepath.Join(w.home, "other", "skills", "plan")
		w.write(filepath.Join(dir, "SKILL.md"), skillFile("plan", "A box wrote this."))
		w.host(w.proj, "s1", w.convo("a", sidA, w.proj).skill("kit:plan").loaded(dir, "Plan.").say("x"))
		w.boxedIn(filepath.Join(w.home, "other"))
		if s := skillNamed(t, w.collect(w.project(), "kit:plan"), "kit:plan"); s.Text == "" || !s.BoxMayWrite {
			t.Errorf("%+v", s)
		}
	})
	t.Run("a record that cannot be read", func(t *testing.T) {
		w := newWorld(t)
		w.host(w.proj, "s1", w.run("a", sidA, w.proj, "ship", "on the host"))
		w.write(filepath.Join(w.data, "boxed-workspaces.json"), "{")
		in := w.collect(w.project(), "ship")
		wantSaid(t, in, TierHost)
		wantLine(t, in, "could not be read", "Host conversations")
	})
}

// A list of the copies that cannot be read leaves every folder in doubt.
func TestUnreadableCloneDirs(t *testing.T) {
	w := newWorld(t)
	w.host(w.proj, sidA, w.run("h", sidA, w.proj, "ship", "host").wrote(w.memoryFile("mine.md")))
	w.box(keyA, "-w", "s2", w.run("b", sidB, "/w", "ship", "box"))
	w.write(w.memoryFile("mine.md"), note(sidA, "Ask first."))
	w.mkdir(filepath.Join(w.data, "clone-dirs"))
	in := w.collect(w.project(), "ship")
	wantSaid(t, in, TierHost)
	wantSaid(t, in, TierBox, "box")
	if len(in.Notes) != 0 {
		t.Errorf("notes: %+v", in.Notes)
	}
	wantLine(t, in, "Host conversations", "could not be read")
}

// A conversation started in a copy a box works on is not the Host's, wherever
// the copy lies.
func TestHostRunsNotFromACopyBelowTheFolder(t *testing.T) {
	w := newWorld(t)
	copyDir := filepath.Join(w.proj, "copies", "other")
	w.mkdir(copyDir)
	w.write(filepath.Join(w.data, "clone-dirs"), copyDir+"\n")
	w.host(w.proj, "s1", w.run("a", sidA, w.proj, "ship", "on the host"))
	w.host(copyDir, "s2", w.run("b", sidB, copyDir, "ship", "in another project's copy"))
	wantSaid(t, w.collect(w.project(), "ship"), TierHost, "on the host")
}

// dialog is a conversation with one question dialog of n answers, each to a
// question of about size bytes.
func dialog(w *world, n, size int) *convo {
	c := w.convo("d", sidB, "/w").skill("ship")
	answers := map[string]string{}
	for i := range n {
		answers[fmt.Sprintf("%s question %02d", strings.Repeat("word ", size/5), i)] = "yes"
	}
	c.record("assistant", map[string]any{"message": map[string]any{"id": "m-ask", "role": "assistant",
		"content": []any{map[string]any{"type": "tool_use", "id": "ask-1", "name": "AskUserQuestion", "input": map[string]any{}}}}})
	return c.record("user", map[string]any{"toolUseResult": map[string]any{"answers": answers},
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "ask-1"}}}})
}

// One line can hold a dialog of many long answers, seconds of work: the time is
// looked at between them.
func TestTheTimeIsCheckedBetweenAnswers(t *testing.T) {
	w := newWorld(t)
	line := dialog(w, 16, 870<<10).String()
	if len(line) < 13<<20 {
		t.Fatalf("a line of %d bytes", len(line))
	}
	c := newClaudeReader(TierBox, func(string) bool { return true })
	asked := 0
	c.stop = func() bool { asked++; return asked > 4 }
	tr, err := c.read(strings.NewReader(line))
	if err != nil || len(tr.Runs) != 1 || len(tr.Runs[0].Messages) != 4 {
		t.Fatalf("%v, %d runs, asked %d", err, len(tr.Runs), asked)
	}
}

// A reading hands its clock to that look.
func TestTheReadersClockIsTheReadings(t *testing.T) {
	asked := func(answers int) int {
		w := newWorld(t)
		w.box(keyA, "-w", "s1", dialog(w, answers, 10))
		n := 0
		w.c.Now = func() time.Time { n++; return w.now }
		if in := w.collect(w.project(), "ship"); len(in.Runs) != 1 || len(in.Runs[0].Messages) != answers {
			t.Fatalf("runs: %+v", in.Runs)
		}
		return n
	}
	if one, all := asked(1), asked(16); all-one < 15 {
		t.Errorf("the clock was asked %d times for one answer, %d for sixteen", one, all)
	}
}

// Which side the time ran out for, and how many of its files were left.
func TestLateIsToldOfEachSide(t *testing.T) {
	many := func(w *world) {
		for i := range 6 {
			name := fmt.Sprintf("host%d", i)
			w.age(w.host(w.proj, name, w.run(name, sidA, w.proj, "ship", name)), time.Duration(i+2)*time.Hour)
		}
		w.box(keyA, "-w", "s1", w.run("box", sidB, "/w", "ship", "box"))
	}
	t.Run("enough time", func(t *testing.T) {
		w := newWorld(t)
		many(w)
		if in := w.collect(w.project(), "ship"); in.Late == nil || len(in.Late) != 0 {
			t.Errorf("late %v", in.Late)
		}
	})
	t.Run("files of the Host are left", func(t *testing.T) {
		w := newWorld(t)
		many(w)
		if err := os.RemoveAll(w.boxDir(keyA)); err != nil {
			t.Fatal(err)
		}
		// Past the transcripts' time, and within the notes'.
		w.clock(40, 135*time.Second)
		w.c.Clock = Limits{Time: 150 * time.Second}
		in := w.collect(w.project(), "ship")
		read := len(sideSaid(in, TierHost))
		if read == 0 || read == 6 {
			t.Fatalf("the clock of this test: %d Host runs", read)
		}
		if want := map[Tier]int{TierHost: 6 - read}; !maps.Equal(in.Late, want) {
			t.Errorf("late %v, want %v", in.Late, want)
		}
		wantLine(t, in, "time")
	})
	t.Run("the notes are left", func(t *testing.T) {
		w := newWorld(t)
		many(w)
		w.write(w.memoryFile("mine.md"), note(sidA, "Ask first."))
		// How often the clock is asked until the transcripts are read.
		calls := 0
		w.c.Now = func() time.Time { calls++; return w.now }
		r, err := w.c.newReading(context.Background(), w.project())
		if err != nil {
			t.Fatal(err)
		}
		r.readRuns(w.project(), func(string) bool { return true }, false)
		w.clock(calls, 145*time.Second)
		w.c.Clock = Limits{Time: 150 * time.Second}
		in := w.collect(w.project(), "ship")
		if len(sideSaid(in, TierHost)) != 6 || len(in.Notes) != 0 {
			t.Fatalf("the clock of this test: %q, notes %+v", sideSaid(in, TierHost), in.Notes)
		}
		if !maps.Equal(in.Late, map[Tier]int{TierHost: 0, TierBox: 0}) {
			t.Errorf("late %v", in.Late)
		}
	})
	t.Run("a list that is not whole gives no number", func(t *testing.T) {
		w := newWorld(t)
		many(w)
		for calls := 1; calls < 60; calls++ {
			w.clock(calls, 131*time.Second)
			w.c.Clock = Limits{Time: 150 * time.Second}
			r, err := w.c.newReading(context.Background(), w.project())
			if err != nil {
				t.Fatal(err)
			}
			r.readRuns(w.project(), func(string) bool { return true }, false)
			if r.unlisted && (r.left[TierHost] != 0 || r.left[TierBox] != 0) {
				t.Fatalf("after %d: %v", calls, r.left)
			}
		}
	})
	t.Run("nothing was listed", func(t *testing.T) {
		w := newWorld(t)
		many(w)
		w.clock(1, 151*time.Second)
		w.c.Clock = Limits{Time: 150 * time.Second}
		if in := w.collect(w.project(), "ship"); !maps.Equal(in.Late, map[Tier]int{TierHost: 0, TierBox: 0}) {
			t.Errorf("late %v", in.Late)
		}
	})
}

// A person waits for the picker, which has the default.
func TestThePickerKeepsItsTime(t *testing.T) {
	if got := (Limits{}).withDefaults().Time; got != 45*time.Second {
		t.Errorf("the default is %s", got)
	}
}

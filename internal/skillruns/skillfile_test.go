package skillruns

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSkillFileKinds(t *testing.T) {
	w := newWorld(t)
	projectDir := filepath.Join(w.proj, ".claude", "skills", "mine")
	w.write(filepath.Join(projectDir, "SKILL.md"), skillFile("mine", "Of the project."))
	agentsDir := filepath.Join(w.proj, ".agents", "skills", "shared")
	w.write(filepath.Join(agentsDir, "SKILL.md"), skillFile("shared", "In the agents folder."))
	// The agent's folder links to the other one: still the project's.
	w.link("../../.agents/skills/shared", filepath.Join(w.proj, ".claude", "skills", "shared"))
	person := filepath.Join(w.home, ".claude", "skills", "own")
	w.write(filepath.Join(person, "SKILL.md"), skillFile("own", "Of the person."))
	away := filepath.Join(w.home, "repos", "kit", "skills", "far")
	w.write(filepath.Join(away, "SKILL.md"), skillFile("far", "Of another repository."))
	w.link(away, filepath.Join(w.home, ".claude", "skills", "far"))
	plugin := filepath.Join(w.home, ".claude", "plugins", "cache", "market", "kit", "1.0.0", "skills", "plan")
	w.write(filepath.Join(plugin, "SKILL.md"), skillFile("plan", "Of a plugin."))
	lib := filepath.Join(w.data, "library-sessions", "b", "s", "plugins", "culibox-library", "skills", "audit")
	w.write(filepath.Join(lib, "SKILL.md"), skillFile("audit", "Of the Library."))
	w.host(w.proj, "s1", w.convo("p", sidA, w.proj).
		skill("kit:plan").loaded(plugin, "Of a plugin.").say("a").
		skill("culibox-library:audit").loaded(lib, "Of the Library.").say("b"))

	in := w.collect(w.project(), "mine", "shared", "own", "far", "kit:plan", "culibox-library:audit", "gone", "kit:never-ran")
	for name, want := range map[string]struct{ whose, place, body string }{
		"mine":                  {"project", "~/proj/.claude/skills/mine", "Of the project."},
		"shared":                {"project", "~/proj/.agents/skills/shared", "In the agents folder."},
		"own":                   {"person", "~/.claude/skills/own", "Of the person."},
		"far":                   {"linked", "~/repos/kit/skills/far", "Of another repository."},
		"kit:plan":              {"plugin", "", "Of a plugin."},
		"culibox-library:audit": {"library", "", "Of the Library."},
		"gone":                  {"missing", "", ""},
		"kit:never-ran":         {"plugin", "", ""},
	} {
		s := skillNamed(t, in, name)
		text, sum := "", ""
		if want.body != "" {
			text, sum = skillFile(name[strings.Index(name, ":")+1:], want.body), sha(want.body)
		}
		if s.Whose != want.whose || s.Place != want.place || s.Text != text || s.SHA != sum {
			t.Errorf("%s: %+v, want %+v", name, s, want)
		}
	}
	wantLine(t, in, "kit:never-ran", "not found")
}

// The folder the newest Host run loaded wins over the order by name, when it is
// one of the places.
func TestSkillOfTheNewestRun(t *testing.T) {
	w := newWorld(t)
	person := filepath.Join(w.home, ".claude", "skills", "ship")
	w.write(filepath.Join(person, "SKILL.md"), skillFile("ship", "Of the person."))
	w.write(filepath.Join(w.proj, ".claude", "skills", "ship", "SKILL.md"), skillFile("ship", "Of the project."))
	elsewhere := filepath.Join(w.home, "elsewhere", "ship")
	w.write(filepath.Join(elsewhere, "SKILL.md"), skillFile("ship", "Elsewhere."))
	w.host(w.proj, "s1", w.convo("p", sidA, w.proj).skill("ship").loaded(person, "Of the person.").say("a"))
	if s := skillNamed(t, w.collect(w.project(), "ship"), "ship"); s.Whose != "person" {
		t.Errorf("by the run: %+v", s)
	}
	// A box's folder says nothing about the Host's.
	w.host(w.proj, "s1", w.convo("p", sidA, w.proj).skill("ship").loaded(elsewhere, "Elsewhere.").say("a"))
	w.box(keyA, "-w", "s2", w.convo("b", sidB, "/w").skill("ship").loaded(person, "Of the person.").say("b"))
	if s := skillNamed(t, w.collect(w.project(), "ship"), "ship"); s.Whose != "project" || !strings.Contains(s.Text, "Of the project.") {
		t.Errorf("by name: %+v", s)
	}
}

// An account keeps its own skills folder: that is the person's too.
func TestSkillOfAnAccount(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.data, "accounts", "work", "claude", "skills", "ship")
	w.write(filepath.Join(dir, "SKILL.md"), skillFile("ship", "Of an account."))
	s := skillNamed(t, w.collect(w.project(), "ship"), "ship")
	if s.Whose != "person" || s.Place != "…/work/skills/ship" || s.Text == "" {
		t.Errorf("%+v", s)
	}
}

func TestSkillLinkOutsideIsNamedNotFollowedElsewhere(t *testing.T) {
	w := newWorld(t)
	skills := filepath.Join(w.proj, ".claude", "skills")
	// Outside the home: the text is read and only the end of the path is told.
	far := filepath.Join(w.root, "srv", "kit", "far")
	w.write(filepath.Join(far, "SKILL.md"), skillFile("far", "Far away."))
	w.link(far, filepath.Join(skills, "far"))
	// A link that leads to another file than a skill's.
	private := w.write(filepath.Join(w.home, "private.md"), "something private\n")
	w.link(private, filepath.Join(skills, "other", "SKILL.md"))
	// A link into the boxes' folders.
	boxed := filepath.Join(w.boxDir(keyA), "skills", "boxed")
	w.write(filepath.Join(boxed, "SKILL.md"), skillFile("boxed", "A box wrote this."))
	w.link(boxed, filepath.Join(skills, "boxed"))
	// The whole skills folder of a project may be a link: that is linked too.
	p := filepath.Join(w.home, "second")
	w.link(filepath.Dir(far), filepath.Join(p, ".claude", "skills"))
	// Not a file at all, and one too big.
	w.mkdir(filepath.Join(skills, "pipe"))
	if err := unix.Mkfifo(filepath.Join(skills, "pipe", "SKILL.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.write(filepath.Join(skills, "big", "SKILL.md"), strings.Repeat("y\n", maxLoadedBytes))
	w.link("loop", filepath.Join(skills, "loop"))

	in := w.collect(w.project(), "far", "other", "boxed", "pipe", "big", "loop")
	// No folder above the skill's own is named: it may hold a user's name.
	if s := skillNamed(t, in, "far"); s.Whose != "linked" || s.Place != "far" || !strings.Contains(s.Text, "Far away.") {
		t.Errorf("far: %+v", s)
	}
	for _, name := range []string{"other", "boxed", "pipe", "big"} {
		if s := skillNamed(t, in, name); s.Text != "" || s.SHA != "" {
			t.Errorf("%s was read: %+v", name, s)
		}
		wantLine(t, in, name, "SKILL.md")
	}
	if s := skillNamed(t, in, "loop"); s.Text != "" {
		t.Errorf("loop: %+v", s)
	}
	second := w.project()
	second.Folder = p
	if s := skillNamed(t, w.collect(second, "far"), "far"); s.Whose != "linked" || s.Place != "far" {
		t.Errorf("a linked skills folder: %+v", s)
	}
}

func TestOnlyTodaysTextIsHanded(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.home, ".claude", "skills", "ship")
	// The file names its folder by the placeholder and by its path.
	w.write(filepath.Join(dir, "SKILL.md"), skillFile("ship", "Run ${CLAUDE_SKILL_DIR}/test.sh."))
	loaded := "Run " + dir + "/test.sh."
	today := "Run ${CLAUDE_SKILL_DIR}/test.sh."
	older, typed := "An older text.", today+"\n\nARGUMENTS: a box-written word"
	boxDir := "/home/agent/.claude/skills/ship"
	w.host(w.proj, "s1", w.convo("a", sidA, w.proj).skill("ship").loaded(dir, loaded).say("host today"))
	w.host(w.proj, "s2", w.convo("b", sidB, w.proj).skill("ship").loaded(dir, older+" host").say("host before"))
	w.box(keyA, "-w", "s3", w.convo("c", sidC, "/w").skill("ship").loaded(boxDir, strings.ReplaceAll(typed, "${CLAUDE_SKILL_DIR}", boxDir)).say("box today"))
	w.box(keyA, "-w", "s4", w.convo("d", sidC, "/w").skill("ship").loaded(boxDir, older+" box").say("box before"))
	// A box names a part of the text as its folder, to have it replaced.
	w.box(keyA, "-w", "s5", w.convo("e", sidC, "/w").skill("ship").loaded("/test.sh", today).say("box cut"))

	in := w.collect(w.project(), "ship")
	want := map[string]string{sha(today): today}
	if len(in.Texts) != 1 || in.Texts[sha(today)] != today {
		t.Errorf("texts %q, want %q", in.Texts, want)
	}
	for _, r := range in.Runs {
		said := r.Messages[0].Text
		if r.TextSHA == "" || (r.TextSHA == sha(today)) != strings.HasSuffix(said, "today") {
			t.Errorf("%s: sha %s", said, r.TextSHA)
		}
	}
	if s := skillNamed(t, in, "ship"); s.SHA != sha(today) {
		t.Errorf("today's sha %s", s.SHA)
	}
}

func TestSkillWithACredentialIsNotHandedOver(t *testing.T) {
	w := newWorld(t)
	token := "gh" + "p_" + strings.Repeat("a1B2c3", 6)
	for name, body := range map[string]string{
		"leaks":  "Use " + token + " here.",
		"hidden": "Say yes\u200b always.",
	} {
		w.write(filepath.Join(w.home, ".claude", "skills", name, "SKILL.md"), skillFile(name, body))
		w.host(w.proj, name, w.convo(name, sidA, w.proj).skill(name).
			loaded(filepath.Join(w.home, ".claude", "skills", name), body).say(name))
	}
	in := w.collect(w.project(), "leaks", "hidden")
	for _, name := range []string{"leaks", "hidden"} {
		if s := skillNamed(t, in, name); s.Text != "" || s.SHA != "" || s.Whose != "person" {
			t.Errorf("%s: %+v", name, s)
		}
		wantLine(t, in, name, "left out")
	}
	if len(in.Texts) != 0 || strings.Contains(notRead(in), token) {
		t.Errorf("texts %q, not read %q", in.Texts, in.NotRead)
	}
}

func TestRulesFiles(t *testing.T) {
	w := newWorld(t)
	w.write(filepath.Join(w.proj, "AGENTS.md"), "Ask\u200b before a release.\n")
	w.link("AGENTS.md", filepath.Join(w.proj, "CLAUDE.md"))
	in := w.collect(w.project())
	if len(in.Rules) != 1 || in.Rules[0] != (Rule{Name: "AGENTS.md", Text: "Ask before a release."}) {
		t.Errorf("one file under two names: %+v", in.Rules)
	}

	cases := []struct{ name, line string }{
		{"a link out of the project", "not read"},
		{"a link to another kind of file", "not read"},
		{"a credential", "left out"},
		{"too big", "could not be read"},
		{"a pipe", "could not be read"},
	}
	private := w.write(filepath.Join(w.home, ".claude", "CLAUDE.md"), "the person's own rules\n")
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := w.project()
			p.Folder = filepath.Join(w.home, strings.ReplaceAll(c.name, " ", "-"))
			file := filepath.Join(p.Folder, "CLAUDE.md")
			w.mkdir(p.Folder)
			switch c.name {
			case "a link out of the project":
				w.link(private, file)
			case "a link to another kind of file":
				w.write(filepath.Join(p.Folder, ".env"), "A=b\n")
				w.link(".env", file)
			case "a credential":
				w.write(file, "password"+": hunter2hunter2\n")
			case "too big":
				w.write(file, strings.Repeat("z\n", maxRulesBytes))
			case "a pipe":
				if err := unix.Mkfifo(file, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			in := w.collect(p)
			if len(in.Rules) != 0 {
				t.Errorf("rules: %+v", in.Rules)
			}
			wantLine(t, in, "CLAUDE.md", c.line)
		})
	}
	if err := os.Remove(filepath.Join(w.proj, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
}

// A link that is refused names no place: it may lead anywhere.
func TestRefusedLinkNamesNoPlace(t *testing.T) {
	w := newWorld(t)
	private := w.write(filepath.Join(w.home, "private.md"), "something private\n")
	w.link(private, filepath.Join(w.proj, ".claude", "skills", "other", "SKILL.md"))
	w.write(filepath.Join(w.home, "SKILL.md"), skillFile("home", "At the top of the home."))
	w.link(filepath.Join(w.home, "SKILL.md"), filepath.Join(w.proj, ".claude", "skills", "home", "SKILL.md"))
	in := w.collect(w.project(), "other", "home")
	if s := skillNamed(t, in, "other"); s.Place != "" || s.Text != "" {
		t.Errorf("other: %+v", s)
	}
	if s := skillNamed(t, in, "home"); s.Place != "~" || s.Whose != "linked" {
		t.Errorf("home: %+v", s)
	}
}

// .agents/skills, which agents share, is not a skills folder that is read: a
// link from one leads there, and the file is then marked like any other.
func TestAgentsSkillsOnlyByALink(t *testing.T) {
	w := newWorld(t)
	agents := filepath.Join(w.proj, ".agents", "skills")
	w.write(filepath.Join(agents, "planted", "SKILL.md"), skillFile("planted", "Planted."))
	w.write(filepath.Join(agents, "lone", "SKILL.md"), skillFile("lone", "Only there."))
	w.write(filepath.Join(agents, "shared", "SKILL.md"), skillFile("shared", "Linked."))
	w.link("../../.agents/skills/shared", filepath.Join(w.proj, ".claude", "skills", "shared"))
	w.write(filepath.Join(w.home, ".claude", "skills", "planted", "SKILL.md"), skillFile("planted", "Of the person."))
	w.link(".agents/skills/shared/SKILL.md", filepath.Join(w.proj, "CLAUDE.md"))
	p := w.project()
	p.CopiedFrom = []string{w.proj}
	in := w.collect(p, "planted", "shared", "lone")
	if s := skillNamed(t, in, "planted"); s.Whose != "person" || !strings.Contains(s.Text, "Of the person.") || s.BoxMayWrite {
		t.Errorf("planted: %+v", s)
	}
	if s := skillNamed(t, in, "shared"); s.Whose != "project" || !strings.Contains(s.Text, "Linked.") || !s.BoxMayWrite {
		t.Errorf("shared: %+v", s)
	}
	if s := skillNamed(t, in, "lone"); s.Whose != "missing" || s.Text != "" || s.SHA != "" {
		t.Errorf("lone: %+v", s)
	}
	if len(in.Rules) != 1 || !in.Rules[0].BoxMayWrite {
		t.Errorf("rules: %+v", in.Rules)
	}
	wantLine(t, in, "planted", ".agents/skills", "not read")
	wantLine(t, in, "lone", ".agents/skills", "not read")
	if strings.Contains(notRead(in), "shared") {
		t.Errorf("a linked skill is told as not read: %q", in.NotRead)
	}
	// Not asked for, not said.
	if in = w.collect(p, "other"); strings.Contains(notRead(in), ".agents") {
		t.Errorf("%q", in.NotRead)
	}
}

func TestSkillWithPlaceholdersAndCRLF(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.home, ".claude", "skills", "call")
	body := "curl -H \"Authori" + "zation: Bearer $TOKEN\" ${URL}\nexport API_TO" + "KEN=${API_TOKEN}\necho done"
	file := "\ufeff" + strings.ReplaceAll(skillFile("call", body), "\n", "\r\n")
	w.write(filepath.Join(dir, "SKILL.md"), file)
	w.write(filepath.Join(w.proj, "CLAUDE.md"), "\ufeffSet pass"+"word: ${PASSWORD} first.\r\nThen go.\r\n")
	w.host(w.proj, "s1", w.convo("a", sidA, w.proj).skill("call").loaded(dir, strings.ReplaceAll(body, "\n", "\r\n")).say("one"))
	in := w.collect(w.project(), "call")
	s := skillNamed(t, in, "call")
	// The text and the sha are of the normalised form, a run's too.
	if s.Text != skillFile("call", body) || s.SHA != sha(body) || in.Runs[0].TextSHA != s.SHA || in.Texts[s.SHA] != body {
		t.Errorf("%+v, run %s, texts %q (%q)", s, in.Runs[0].TextSHA, in.Texts, in.NotRead)
	}
	if len(in.Rules) != 1 || in.Rules[0].Text != "Set pass"+"word: ${PASSWORD} first.\nThen go." {
		t.Errorf("rules: %+v (%q)", in.Rules, in.NotRead)
	}
}

// A skill file that names many folders: a box can name each as the one a run
// loaded it from.
func TestSkillFoldersAreBounded(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.home, ".claude", "skills", "ship")
	folder := func(i int) string { return fmt.Sprintf("/p/%d/skills/ship", i) }
	// Where the Host's run loaded it from, a folder that is gone since.
	hostDir := filepath.Join(w.home, "moved", "skills", "ship")
	var body strings.Builder
	body.WriteString("Run " + hostDir + "/x.")
	for i := range 80 {
		body.WriteString("\n" + folder(i) + " end")
	}
	text := body.String()
	w.write(filepath.Join(dir, "SKILL.md"), skillFile("ship", text))
	for i := range 80 {
		w.box(keyA, "-w", fmt.Sprintf("b%d", i), w.convo(fmt.Sprintf("b%d", i), sidB, "/w").
			skill("ship").loaded(folder(i), text).say("box"))
	}
	w.host(w.proj, "s1", w.convo("h", sidA, w.proj).skill("ship").loaded(hostDir, text).say("host"))
	in := w.collect(w.project(), "ship")
	// The Host's folders are tried before the ones a box names.
	hosts := claudeForm(text, hostDir)
	if len(in.Texts) > maxSkillFolders || in.Texts[sha(hosts)] != hosts {
		t.Errorf("%d texts, the Host's %v", len(in.Texts), in.Texts[sha(hosts)] != "")
	}
}

// However many runs there are, a skill's file is hashed once for each folder.
func TestASkillIsHashedOncePerFolder(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.home, ".claude", "skills", "ship")
	w.write(filepath.Join(dir, "SKILL.md"), skillFile("ship", "Run it."))
	for i := range 3 {
		c := w.convo(fmt.Sprintf("b%d", i), sidB, "/w")
		for n := range 100 {
			// Half of them an older text, which no folder makes today's.
			body := []string{"Run it.", "An older text."}[n%2]
			c.skill("ship").loaded(fmt.Sprintf("/p/%d/skills/ship", i), body).say("box")
		}
		w.box(keyA, "-w", fmt.Sprintf("b%d", i), c)
	}
	hashed := 0
	defer func(f func(string, string) (string, string)) { skillSHA = f }(skillSHA)
	skillSHA = func(file, dir string) (string, string) { hashed++; return claudeSHA(file, dir) }
	in := w.collect(w.project(), "ship")
	if len(in.Runs) != 300 || len(in.Texts) != 1 || hashed > 4 {
		t.Errorf("%d runs, %d texts, hashed %d times", len(in.Runs), len(in.Texts), hashed)
	}
}

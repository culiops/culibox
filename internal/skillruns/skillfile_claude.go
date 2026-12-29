package skillruns

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/bundle"
)

const claudeSkillFile = "SKILL.md"

// claudeRulesNames are the rules files of a project's folder.
var claudeRulesNames = []string{"AGENTS.md", "CLAUDE.md"}

// maxRulesBytes is the longest rules file read.
const maxRulesBytes = 256 << 10

// skillAt is today's file of one skill.
type skillAt struct {
	whose string
	dir   string // the folder it is loaded from, as it is spelled
	real  string // its SKILL.md with the links resolved; "" when it is not to be read
	// turned says a box has a hand in which file that is: see boxTurn.
	turned bool
	// copied says it is a copy of what a box can write: see claudeCopyMarked.
	copied bool
	place  string // what is told of where it is
	why    string // why it is not to be read; "" when it is, or there is none
}

// shownSkill is a skill's name as a line of NotRead may hold it.
func shownSkill(name string) string {
	if !safeSkill(name) || credential(name) {
		return "(a name that is not shown)"
	}
	return name
}

// claudeSkill finds the skill name. loadedFrom is the folder the newest Host
// run loaded it from, "" when that is not known.
func (r *reading) claudeSkill(name, loadedFrom string) skillAt {
	if !safeSkill(name) {
		return skillAt{whose: WhoseMissing}
	}
	if plugin, skill, ok := strings.Cut(name, ":"); ok {
		return r.claudePluginSkill(plugin, skill, loadedFrom)
	}
	var places []string
	// The folder .agents/skills, which agents share, is not looked in: only a
	// link from a skills folder leads there. Said when the name has a file there
	// that is not the one read, so that the skill does not only look gone.
	shared := ""
	if r.folder != "" {
		places = append(places, filepath.Join(r.spelled, ".claude", "skills", name))
		file := filepath.Join(r.spelled, ".agents", "skills", name, claudeSkillFile)
		if _, err := os.Lstat(file); !absent(err) {
			shared = file
		}
	}
	passed := func(read string) {
		if shared != "" && !samePath(read, resolved(shared)) {
			r.gaps.say("Skill %s: its SKILL.md in .agents/skills is not read: no skills folder that is read links to it", shownSkill(name))
		}
	}
	for _, skills := range r.claudePersonSkills(filepath.Clean(r.c.Home), filepath.Clean(r.c.DataDir)) {
		places = append(places, filepath.Join(skills, name))
	}
	// What the newest Host run loaded comes first, when it is one of them.
	if loadedFrom != "" {
		real := resolved(loadedFrom)
		if i := slices.IndexFunc(places, func(d string) bool { return samePath(resolved(d), real) }); i > 0 {
			places = slices.Concat(places[i:i+1], places[:i], places[i+1:])
		}
	}
	for _, dir := range places {
		real, err := filepath.EvalSymlinks(filepath.Join(dir, claudeSkillFile))
		switch {
		case absent(err):
			continue
		case err != nil:
			passed("")
			return skillAt{whose: WhoseMissing, why: "could not be read"}
		}
		passed(real)
		at := skillAt{whose: r.claudeWhose(filepath.Dir(real)), dir: dir}
		// A link that is refused may lead anywhere: its place is not named.
		linked := at.whose == WhoseLinked
		if at.turned, at.why = r.claudeRefused(filepath.Join(dir, claudeSkillFile), real, linked); at.why == "" {
			at.real, at.place = real, r.place(filepath.Dir(real), linked)
		}
		return at
	}
	passed("")
	return skillAt{whose: WhoseMissing}
}

// claudePluginSkill is a skill of a plugin, or of the Library's plugin. It is
// read only from the folder a Host run loaded it from.
func (r *reading) claudePluginSkill(plugin, skill, loadedFrom string) skillAt {
	at := skillAt{whose: WhosePlugin, why: "was not found"}
	if layout, ok := bundle.LayoutFor(claudeAgent); ok && plugin == layout.LibrarySkillsPlugin {
		at.whose = WhoseLibrary
	}
	if loadedFrom == "" || !samePath(filepath.Base(loadedFrom), skill) {
		return at
	}
	real, err := filepath.EvalSymlinks(filepath.Join(loadedFrom, claudeSkillFile))
	if err != nil {
		return at
	}
	at.dir = filepath.Clean(loadedFrom)
	if at.turned, at.why = r.claudeRefused(filepath.Join(loadedFrom, claudeSkillFile), real, true); at.why == "" {
		at.real = real
		at.copied = r.claudeCopyMarked(plugin, skill, at.dir)
	}
	return at
}

// claudePersonSkills are the person's own skills folders under home and under
// each agent account in data.
func (r *reading) claudePersonSkills(home, data string) []string {
	out := []string{filepath.Join(home, ".claude", "skills")}
	for _, a := range r.accounts {
		out = append(out, filepath.Join(data, "accounts", a, "claude", "skills"))
	}
	return out
}

// claudeWhose says whose a skill is by the folder it really is in: a link that
// leaves the project's and the person's skills folders is linked.
func (r *reading) claudeWhose(realDir string) string {
	in := func(skills string) bool { return samePath(filepath.Dir(realDir), skills) }
	if r.folder != "" && (in(filepath.Join(r.folder, ".claude", "skills")) || in(filepath.Join(r.folder, ".agents", "skills"))) {
		return WhoseProject
	}
	if slices.ContainsFunc(r.claudePersonSkills(r.home, r.data), in) {
		return WhosePerson
	}
	return WhoseLinked
}

// claudeRefused says why the SKILL.md really at real, asked for as path, is not
// read, "" when it is. A link may name any file of the machine, so only a file
// of a skill's name is read, none of a copy or a box's workspace, and none that
// a link a box can write leads out to (boxTurn). turned is boxTurn's.
func (r *reading) claudeRefused(path, real string, away bool) (turned bool, why string) {
	const refused = "is a link to a place that is not read"
	if !samePath(filepath.Base(real), claudeSkillFile) || r.fence.holds(real) || away && r.fence.unsure {
		return false, refused
	}
	turned, ok := r.boxTurn(path, real)
	if !ok {
		return turned, refused
	}
	return turned, ""
}

// place is how a folder of a skill is told: from the home with ~/, else, and
// when that is too long, from the folder that holds the skills folder
// (heldBy). Never a path of CuliBox's data or of the machine; "" for one that
// cannot be shown. A linked skill outside the home is told by its own folder's
// name alone: one above may be a user's name.
func (r *reading) place(dir string, linked bool) string {
	out := filepath.Base(filepath.Dir(dir)) + "/" + filepath.Base(dir)
	if !linked && samePath(filepath.Base(filepath.Dir(dir)), "skills") {
		out = r.heldBy(dir)
	}
	switch {
	case samePath(dir, r.home):
		return "~"
	case under(dir, r.home) && !under(dir, r.data):
		if home := "~" + filepath.ToSlash(dir[len(r.home):]); utf8.RuneCountInString(home) <= maxPlaceRunes {
			out = home
		}
	case linked:
		out = filepath.Base(dir)
	}
	if utf8.RuneCountInString(out) > maxPlaceRunes || !safeText(out) || strings.ContainsAny(out, "\n\t") {
		return ""
	}
	return out
}

// heldBy names a skill's folder from the one that holds its skills folder, which
// tells two projects or two accounts apart: …/<project>/.claude/skills/<name>,
// or …/<account>/skills/<name>, an account's skills folder being in its "claude".
func (r *reading) heldBy(dir string) string {
	skills := filepath.Dir(dir)
	holder, kept := filepath.Dir(skills), filepath.Base(skills)+"/"+filepath.Base(dir)
	switch dot := filepath.Base(holder); {
	case samePath(dot, ".claude") || samePath(dot, ".agents"):
		holder, kept = filepath.Dir(holder), dot+"/"+kept
	case under(holder, filepath.Join(r.data, "accounts")):
		holder = filepath.Dir(holder)
	}
	return "…/" + filepath.Base(holder) + "/" + kept
}

// claudeText reads today's SKILL.md; sum is the digest of the bytes read. A text
// with a credential, or with what cannot be seen, is not handed over: it goes to
// an AI service.
func (r *reading) claudeText(name string, at skillAt) (text, sum string) {
	why := at.why
	if at.real != "" {
		b, ok := r.readReal(at.real, maxLoadedBytes)
		text := claudeNormal(string(b))
		switch {
		case !ok:
			why = "could not be read"
		case !safeReadText(text):
			why = "is left out: it holds a credential or a character that cannot be seen"
		default:
			return text, fileSHA(b)
		}
	}
	if why != "" {
		r.gaps.say("Skill %s: its SKILL.md %s", shownSkill(name), why)
	}
	return "", ""
}

// claudeHeader parts a file into the header between its --- lines and the body.
func claudeHeader(content string) (header, body string, ok bool) {
	rest, ok := strings.CutPrefix(content, "---\n")
	if !ok {
		if rest, ok = strings.CutPrefix(content, "---\r\n"); !ok {
			return "", content, false
		}
	}
	for n := 0; n < len(rest); {
		line, _, more := strings.Cut(rest[n:], "\n")
		next := n + len(line)
		if more {
			next++
		}
		if strings.TrimRight(line, "\r") == "---" {
			return rest[:n], rest[next:], true
		}
		n = next
	}
	return "", content, false
}

// claudeSHA is the sha a run holds of a text it loaded from dir, when the text
// was today's file; body is that loaded form.
func claudeSHA(file, dir string) (body, sha string) {
	_, body, _ = claudeHeader(file)
	body = claudeForm(body, dir)
	sum := sha256.Sum256([]byte(body))
	return body, hex.EncodeToString(sum[:])
}

// claudeRules is the rules files of the project's folder. A link is followed
// only inside the folder and only to a Markdown file: the person's own rules,
// and every other file of the machine, stay unread.
func (r *reading) claudeRules() []Rule {
	out := []Rule{}
	if r.folder == "" {
		return out
	}
	var read []string
	for _, name := range claudeRulesNames {
		if r.late() {
			break
		}
		file := filepath.Join(r.folder, name)
		if _, err := os.Lstat(file); absent(err) {
			continue
		}
		real, err := filepath.EvalSymlinks(file)
		switch {
		case err != nil:
			r.gaps.say("The project's %s could not be read", name)
			continue
		case !under(real, r.folder) || r.fence.holds(real) || !strings.EqualFold(filepath.Ext(real), ".md"):
			r.gaps.say("The project's %s is not read: it links to a place that is not read", name)
			continue
		case slices.ContainsFunc(read, func(o string) bool { return samePath(o, real) }):
			continue
		}
		turned, ok := r.boxTurn(filepath.Join(r.spelled, name), real)
		if !ok {
			r.gaps.say("The project's %s is not read: it links to a place that is not read", name)
			continue
		}
		read = append(read, real)
		b, ok := r.readReal(real, maxRulesBytes)
		if !ok {
			r.gaps.say("The project's %s could not be read", name)
			continue
		}
		text, secret := Clean(string(b), maxRulesBytes)
		if secret {
			r.gaps.say("The project's %s is left out: it holds a credential", name)
			continue
		}
		// One of the two that links to the other is told by the real one.
		if base := filepath.Base(real); slices.Contains(claudeRulesNames, base) {
			name = base
		}
		if text != "" {
			out = append(out, Rule{Name: name, Text: text, BoxMayWrite: turned || r.boxMayWrite(real)})
		}
	}
	return out
}

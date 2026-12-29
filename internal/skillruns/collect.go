package skillruns

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Note is a feedback note an agent saved in a session of the runs.
type Note struct {
	Name    string `json:"name"`
	Session string `json:"session"`
	Text    string `json:"text"`
	Tier    Tier   `json:"tier"`
}

// Whose a skill is.
const (
	WhoseProject = "project"
	WhosePerson  = "person"
	WhoseLinked  = "linked" // linked from a place that is neither of the two
	WhoseLibrary = "library"
	WhosePlugin  = "plugin"
	WhoseMissing = "missing"
)

// Skill is a picked skill as it is today.
type Skill struct {
	Name string `json:"name"`
	// Text is the whole SKILL.md, header included. "" when it was not read: see
	// Input.NotRead. SHA is then "" too.
	Text string `json:"text"`
	// SHA is what Run.TextSHA of a run of this very text holds.
	SHA string `json:"sha"`
	// FileSHA is the SHA-256 (hex) of the file's bytes as they are, of the same
	// read as Text; "" when Text is "". FindSkill finds the file again by it.
	FileSHA string `json:"file_sha"`
	Whose   string `json:"whose"` // project|person|linked|library|plugin|missing
	Place   string `json:"place"`
	// BoxMayWrite says a box can write the file Text is of, or has written
	// there, or could have chosen it by a link on the way: see writtenBy and
	// boxTurn.
	BoxMayWrite bool `json:"box_may_write,omitempty"`
}

// Rule is a rules file of the project's folder.
type Rule struct {
	Name string `json:"name"`
	Text string `json:"text"`
	// BoxMayWrite is as Skill's.
	BoxMayWrite bool `json:"box_may_write,omitempty"`
}

// Input is everything one step of an app is given about a project's skills.
// Nothing CuliBox puts in it is a path of the machine; what a person or an
// agent wrote is as they wrote it.
type Input struct {
	Runs []Run `json:"runs"`
	// Texts holds, by its sha, a text a run loaded, only when it is today's
	// SKILL.md. Every other version is its sha alone, in Run.TextSHA.
	Texts  map[string]string `json:"texts"`
	Notes  []Note            `json:"notes"`
	Skills []Skill           `json:"skills"`
	Rules  []Rule            `json:"rules"`
	// NotRead says what was not read, without a path.
	NotRead []string `json:"not_read"`
	// Late has an entry for each side whose records were not all read because
	// the time for reading ran out: how many of its conversation files were left,
	// 0 when that is not known or only its notes are missing. Whose project the
	// files left are about was not looked at yet.
	Late map[Tier]int `json:"late"`
}

// Collector reads the records of this machine. It reads only.
type Collector struct {
	Home, DataDir string
	Now           func() time.Time // nil: time.Now
	Clock         Limits
	// LibrarySource says where the Library's copy of a skill, or (plugin) of a
	// plugin, was made from: a path of this machine, "~/..." under the home, or
	// "" for one that was fetched from elsewhere or ships with CuliBox. known is
	// false when that cannot be told, as with a nil LibrarySource.
	LibrarySource func(plugin bool, name string) (path string, known bool)
}

// Collect is everything about the picked skills in one project. A file that
// cannot be read is a line in NotRead; an error means nothing could be done.
func (c Collector) Collect(ctx context.Context, p Project, skills []string) (Input, error) {
	r, err := c.newReading(ctx, p)
	if err != nil {
		return Input{}, err
	}
	var picked []string
	for _, name := range skills {
		if !slices.Contains(picked, name) {
			picked = append(picked, name)
		}
	}
	got := r.readRuns(p, func(skill string) bool { return slices.Contains(picked, skill) }, false)

	in := Input{Runs: merge(got, r.gone), Texts: map[string]string{}, Skills: []Skill{}, Late: map[Tier]int{}}
	host, boxes := map[string]bool{}, map[string]bool{}
	saved := map[SavedNote]bool{}
	for _, f := range got {
		if r.gone() {
			break
		}
		maps.Copy(saved, f.saved)
		for _, run := range f.runs {
			// Also of a copy that merge drops: a resumed conversation saves its
			// notes under its new id.
			if run.Session != noSession {
				if run.Tier == TierHost {
					host[run.Session] = true
				} else {
					boxes[run.Session] = true
				}
			}
		}
	}
	r.deadline = r.until.Add(-r.reserve)
	late := r.gaps.late
	r.gaps.late = false
	in.Notes = r.claudeNotes(host, boxes, saved)
	for tier, left := range r.left {
		if left > 0 || r.unlisted || r.gaps.late { // the notes' own time, or the caller left
			in.Late[tier] = left
		}
	}
	r.gaps.late = r.gaps.late || late
	r.deadline = r.until
	newest := loadedFrom(in.Runs)
	for _, name := range picked {
		if r.late() {
			r.gaps.say("Skill %s: its SKILL.md was not read: the time for reading ran out", shownSkill(name))
			in.Skills = append(in.Skills, Skill{Name: name, Whose: WhoseMissing})
			continue
		}
		at := r.claudeSkill(name, newest[name])
		s := Skill{Name: name, Whose: at.whose, Place: at.place}
		s.Text, s.FileSHA = r.claudeText(name, at)
		if s.Text != "" {
			s.BoxMayWrite = at.turned || at.copied || r.boxMayWrite(at.real)
			var forms map[string]string
			s.SHA, forms = r.skillForms(name, s.Text, at.dir, in.Runs)
			for _, run := range in.Runs {
				if body, ok := forms[run.TextSHA]; ok && run.Skill == name {
					in.Texts[run.TextSHA] = body
				}
			}
		}
		in.Skills = append(in.Skills, s)
	}
	in.Rules = r.claudeRules()
	for i := range in.Runs {
		in.Runs[i].BaseDir, in.Runs[i].UUID = "", ""
	}
	in.NotRead = r.gaps.lines()
	return in, nil
}

// skillSHA is claudeSHA; a test counts its calls.
var skillSHA = claudeSHA

// maxSkillFolders bounds the folders a skill's text is tried under: a box names
// what folders it likes, and each is a hash of the whole file.
const maxSkillFolders = 32

// skillForms is today's file of a skill as a run can hold it, by sha: one for
// each folder it can have been loaded from, at most maxSkillFolders of them.
// sha is the one of dir, the folder it is loaded from today; then come the
// folders the Host's runs name, then a box's. The file is hashed once for each.
func (r *reading) skillForms(name, file, dir string, runs []Run) (sha string, forms map[string]string) {
	body, sha := skillSHA(file, dir)
	forms = map[string]string{sha: body}
	tried := map[string]bool{dir: true}
	for _, tier := range []Tier{TierHost, TierBox} {
		for _, run := range runs {
			if r.gone() || len(tried) == maxSkillFolders {
				return sha, forms
			}
			if _, known := forms[run.TextSHA]; known || run.Tier != tier || run.Skill != name || run.TextSHA == "" {
				continue
			}
			// The folder a run loaded it from, when it is a skill's of this name:
			// a box could name any words of the text as one.
			if !tried[run.BaseDir] && isSkillFolder(run.BaseDir, filepath.Base(dir)) {
				tried[run.BaseDir] = true
				body, sum := skillSHA(file, run.BaseDir)
				forms[sum] = body
			}
		}
	}
	return sha, forms
}

// isSkillFolder reports a path that ends in skills/<name>.
func isSkillFolder(dir, name string) bool {
	return samePath(filepath.Base(dir), name) && samePath(filepath.Base(filepath.Dir(dir)), "skills")
}

// SeenSkill is a skill that ran in a project.
type SeenSkill struct {
	Name  string `json:"name"`
	Whose string `json:"whose"`
	Place string `json:"place"` // as Skill's
	Runs  int    `json:"runs"`
}

const (
	// seenDays is how far back Seen counts.
	seenDays = 30
	// maxSeenSkills bounds the list: a box makes up what names it likes.
	maxSeenSkills = 500
)

// seenName is what a picker takes for a skill's name (the app's setting has the
// same rule).
var seenName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,99}$`)

// Seen lists the skills that ran in a project in the last 30 days, the most
// used first.
func (c Collector) Seen(ctx context.Context, p Project) (seen []SeenSkill, notRead []string, err error) {
	r, err := c.newReading(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	runs := merge(r.readRuns(p, nil, true), r.gone)
	r.deadline = r.until
	since := r.now.AddDate(0, 0, -seenDays)
	type count struct {
		runs        int
		skill, host bool
	}
	counts := map[string]*count{}
	for _, run := range runs {
		if !run.Start.IsZero() && run.Start.Before(since) || !seenName.MatchString(run.Skill) || credential(run.Skill) {
			continue
		}
		n := counts[run.Skill]
		if n == nil {
			n = &count{}
			counts[run.Skill] = n
		}
		n.runs++
		n.host = n.host || run.Tier == TierHost
		// A typed command with no loaded text may be no skill (/model).
		n.skill = n.skill || !run.Command || run.BaseDir != "" || run.TextSHA != ""
	}
	// The Host's first, so that names a box makes up cannot push them out.
	names := slices.Collect(maps.Keys(counts))
	slices.SortFunc(names, func(a, b string) int {
		x, y := counts[a], counts[b]
		if x.host != y.host {
			if x.host {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(y.runs, x.runs), strings.Compare(a, b))
	})
	newest := loadedFrom(runs)
	seen = []SeenSkill{}
	for _, name := range names {
		if r.late() {
			break
		}
		n := counts[name]
		if len(seen) == maxSeenSkills {
			if n.skill {
				r.gaps.unlisted++
			}
			continue
		}
		at := r.claudeSkill(name, newest[name])
		if n.skill || at.whose != WhoseMissing {
			seen = append(seen, SeenSkill{Name: name, Whose: at.whose, Place: at.place, Runs: n.runs})
		}
	}
	slices.SortFunc(seen, func(a, b SeenSkill) int { return cmp.Or(cmp.Compare(b.Runs, a.Runs), strings.Compare(a.Name, b.Name)) })
	return seen, r.gaps.lines(), nil
}

// fileRuns is what one transcript holds.
type fileRuns struct {
	mod   time.Time
	rel   string
	runs  []Run
	saved map[SavedNote]bool
}

// side is the transcripts of the Host's or of the boxes', and what of the
// limits they used.
type side struct {
	queue []transcript // the newest first
	files int
	bytes int64
	words int
}

// readRuns reads the project's transcripts, the newest first, within the
// limits. Each side has its own half of the files, the bytes and the time, and
// only what one side does not need goes to the other: so a box cannot use up
// what the Host's files are read in, nor the other way round.
func (r *reading) readRuns(p Project, want func(string) bool, startsOnly bool) []fileRuns {
	host, boxes, done := r.claudeTranscripts(p)
	defer done()
	r.unlisted = r.gaps.late
	sides := [2]*side{{queue: host}, {queue: boxes}}
	for _, s := range sides {
		slices.SortFunc(s.queue, func(a, b transcript) int { return cmp.Or(b.mod.Compare(a.mod), strings.Compare(a.rel, b.rel)) })
	}
	var (
		out   []fileRuns
		files int   // read, both sides
		size  int64 // of them
	)
	// read goes through a side's queue. In its own half, what does not fit stays
	// in the queue; in the rest (last), it is counted and given up.
	read := func(s *side, last bool) {
		maxFiles, maxBytes := r.limits.Files/2, r.limits.Bytes/2
		queue := s.queue
		s.queue = nil
		for i, t := range queue {
			if r.expired() || !last && s.files >= maxFiles {
				s.queue = append(s.queue, queue[i:]...)
				break
			}
			if s.words > r.limits.Words {
				continue // older than what was cut
			}
			if !r.claudeBelongs(t) {
				if r.expired() {
					s.queue = append(s.queue, t)
				}
				continue
			}
			if last && files >= r.limits.Files {
				r.gaps.over++
				continue
			}
			room := maxBytes - s.bytes
			if last {
				room = r.limits.Bytes - size
			}
			tr, n, over, err := r.claudeRead(t, room, want, startsOnly)
			switch {
			case over && last:
				r.gaps.over++
			case over || r.expired(): // a file that is not whole is not kept
				s.queue = append(s.queue, t)
			case err != nil:
				r.gaps.failed++
			default:
				s.files, files = s.files+1, files+1
				s.bytes, size = s.bytes+n, size+n
				r.gaps.records += tr.Unread
				// The newest runs of the file first; what is older than the
				// first one that does not fit is left out.
				from := len(tr.Runs)
				for from > 0 {
					if s.words += weight(tr.Runs[from-1]); s.words > r.limits.Words {
						r.gaps.cut = true
						break
					}
					from--
				}
				out = append(out, fileRuns{mod: t.mod, rel: t.rel, runs: tr.Runs[from:], saved: tr.Saved})
			}
		}
		// Only the time leaves a file in the queue of the last round.
		r.gaps.late = r.gaps.late || last && len(s.queue) > 0
	}
	end := r.deadline
	half := end.Sub(r.time()) / 2
	for _, s := range sides {
		if r.deadline = r.time().Add(half); r.deadline.After(end) {
			r.deadline = end
		}
		read(s, false)
	}
	r.deadline = end
	for _, s := range sides { // the Host's first
		read(s, true)
	}
	r.left = map[Tier]int{TierHost: 0, TierBox: 0}
	if !r.unlisted { // else the number would be too low
		r.left[TierHost], r.left[TierBox] = len(sides[0].queue), len(sides[1].queue)
	}
	return out
}

// weight is about what a run takes in the input, in bytes.
func weight(r Run) int {
	n := 300
	for _, m := range r.Messages {
		n += 200 + len(m.Before) + len(m.Text)
	}
	return n
}

// merge makes one list of the runs of all files. A conversation that was
// resumed is in two files, which hold the same records under the same ids: each
// run and message counts once, as the oldest file has it. Each side apart: a
// box writes any id it likes, and must not take the place of a Host record, nor
// add to one. stop says the caller left.
func merge(files []fileRuns, stop func() bool) []Run {
	files = slices.Clone(files)
	slices.SortFunc(files, func(a, b fileRuns) int { return cmp.Or(a.mod.Compare(b.mod), strings.Compare(a.rel, b.rel)) })
	type runKey struct {
		tier      Tier
		skill, id string
	}
	type record struct {
		tier Tier
		uuid string
	}
	at := map[runKey]int{}
	taken := map[record]int{} // messages kept of a record: a dialog's share one
	out := []Run{}
	for _, f := range files {
		if stop() {
			break
		}
		for _, run := range f.runs {
			key := runKey{run.Tier, run.Skill, run.UUID}
			if run.UUID == "" {
				key.id = run.ID + " " + run.Start.Format(time.RFC3339Nano)
			}
			i, again := at[key]
			here := map[string]int{}
			fresh := []Message{}
			for _, m := range run.Messages {
				if m.UUID == "" {
					if !again {
						fresh = append(fresh, m)
					}
					continue
				}
				if here[m.UUID]++; here[m.UUID] > taken[record{run.Tier, m.UUID}] {
					fresh = append(fresh, m)
				}
			}
			for uuid, n := range here {
				k := record{run.Tier, uuid}
				taken[k] = max(taken[k], n)
			}
			if !again {
				// The id is of the record, not of the file: it stays when the
				// older file is gone.
				sum := sha256.Sum256([]byte(string(key.tier) + "\x00" + key.skill + "\x00" + key.id))
				run.ID, run.Messages = "r"+hex.EncodeToString(sum[:8]), fresh
				at[key] = len(out)
				out = append(out, run)
				continue
			}
			old := &out[i]
			if run.End.After(old.End) {
				old.End, old.Ended = run.End, run.Ended
			}
			if old.Messages = append(old.Messages, fresh...); len(old.Messages) > maxRunMessages {
				old.Messages, old.Ended = old.Messages[:maxRunMessages], EndedMessages
			}
			old.Interrupts = max(old.Interrupts, run.Interrupts)
			old.Refused = max(old.Refused, run.Refused)
			old.LeftOut = max(old.LeftOut, run.LeftOut)
			old.Unread = max(old.Unread, run.Unread)
			old.TextSHA = cmp.Or(old.TextSHA, run.TextSHA)
			old.BaseDir = cmp.Or(old.BaseDir, run.BaseDir)
		}
	}
	slices.SortFunc(out, func(a, b Run) int { return cmp.Or(a.Start.Compare(b.Start), strings.Compare(a.ID, b.ID)) })
	return out
}

// loadedFrom is, by skill, the folder the newest Host run loaded it from. A
// box's folders say nothing of the Host's.
func loadedFrom(runs []Run) map[string]string {
	out := map[string]string{}
	for _, run := range runs { // oldest first
		if run.Tier == TierHost && run.BaseDir != "" {
			out[run.Skill] = run.BaseDir
		}
	}
	return out
}

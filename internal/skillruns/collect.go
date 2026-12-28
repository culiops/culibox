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
	SHA   string `json:"sha"`
	Whose string `json:"whose"` // project|person|linked|library|plugin|missing
	Place string `json:"place"`
}

// Rule is a rules file of the project's folder.
type Rule struct {
	Name string `json:"name"`
	Text string `json:"text"`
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
}

// Collector reads the records of this machine. It reads only.
type Collector struct {
	Home, DataDir string
	Now           func() time.Time // nil: time.Now
	Clock         Limits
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

	in := Input{Runs: merge(got), Texts: map[string]string{}, Skills: []Skill{}}
	host, boxes := map[string]bool{}, map[string]bool{}
	for _, f := range got {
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
	in.Notes = r.claudeNotes(host, boxes)
	newest := loadedFrom(in.Runs)
	for _, name := range picked {
		at := r.claudeSkill(name, newest[name])
		s := Skill{Name: name, Text: r.claudeText(name, at), Whose: at.whose, Place: at.place}
		if s.Text != "" {
			_, s.SHA = claudeSHA(s.Text, at.dir)
			for _, run := range in.Runs {
				if run.Skill != name || run.TextSHA == "" {
					continue
				}
				// The folder that run loaded it from, when it is a skill's of
				// this name: a box could name any words of the text as one.
				dir := at.dir
				if isSkillFolder(run.BaseDir, filepath.Base(at.dir)) {
					dir = run.BaseDir
				}
				if body, sha := claudeSHA(s.Text, dir); sha == run.TextSHA {
					in.Texts[sha] = body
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
	runs := merge(r.readRuns(p, nil, true))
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
		if r.gone() {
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
	mod  time.Time
	rel  string
	runs []Run
}

// readRuns reads the project's transcripts, the newest first, within the
// limits. The two sides take turns, the one that used less going next, so that
// neither can use up the limits of the other.
func (r *reading) readRuns(p Project, want func(string) bool, startsOnly bool) []fileRuns {
	host, boxes, done := r.claudeTranscripts(p)
	defer done()
	sides := [2][]transcript{host, boxes}
	for _, s := range sides {
		slices.SortFunc(s, func(a, b transcript) int { return cmp.Or(b.mod.Compare(a.mod), strings.Compare(a.rel, b.rel)) })
	}
	var (
		out   []fileRuns
		used  [2]int64
		words [2]int
		files int
	)
	for len(sides[0])+len(sides[1]) > 0 && !r.late() {
		i := 0
		if len(sides[0]) == 0 || len(sides[1]) > 0 && used[1] < used[0] {
			i = 1
		}
		t := sides[i][0]
		sides[i] = sides[i][1:]
		if words[i] > r.limits.Words || !r.claudeBelongs(t) || r.late() {
			continue
		}
		left := r.limits.Bytes - used[0] - used[1]
		if files == r.limits.Files {
			r.gaps.over++
			continue
		}
		tr, size, over, err := r.claudeRead(t, left, want, startsOnly)
		switch {
		case over:
			r.gaps.over++
		case r.late(): // the file is not whole: none of it is kept
		case err != nil:
			r.gaps.failed++
		default:
			files++
			used[i] += size
			r.gaps.records += tr.Unread
			// The newest runs of the file first; what is older than the first
			// one that does not fit is left out.
			from := len(tr.Runs)
			for from > 0 {
				if words[i] += weight(tr.Runs[from-1]); words[i] > r.limits.Words {
					r.gaps.cut = true
					break
				}
				from--
			}
			out = append(out, fileRuns{mod: t.mod, rel: t.rel, runs: tr.Runs[from:]})
		}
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
// add to one.
func merge(files []fileRuns) []Run {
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

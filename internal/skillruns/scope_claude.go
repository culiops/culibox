package skillruns

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxread"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/memhome"
)

// Where Claude Code keeps transcripts and notes, and which of them belong to a
// project. The side of a record, Host or box, is said here and nowhere else,
// and only by the folder the file was found in:
//
//	Host: <home>/.claude/projects and <data>/accounts/<a>/claude/projects
//	box:  <data>/boxstate/.conversations/<key>, everything below it hostile

// claudeBoxes is where the conversations folders are, under boxstate.
const claudeBoxes = ".conversations"

// transcript is one file that may hold runs of the project.
type transcript struct {
	tier Tier
	root *os.Root
	rel  string
	mod  time.Time
}

// claudeTranscripts lists the files of the two sides that changed within the
// limit. done closes what they are read through.
func (r *reading) claudeTranscripts(p Project) (host, boxes []transcript, done func()) {
	var roots []*os.Root
	open := func(dir string) *os.Root {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil
		}
		roots = append(roots, root)
		return root
	}
	done = func() {
		for _, root := range roots {
			root.Close()
		}
	}
	switch {
	case r.folder == "":
	case r.fence.unsure:
		r.gaps.say(claudeUnsure)
	default:
		if own := r.claudeOwnProjects(); own != "" {
			if root := open(own); root != nil {
				host = r.hostTranscripts(host, root, own, ".")
			} else {
				r.gaps.say("The folder of Host conversations could not be read")
			}
		}
		if data := open(r.data); data != nil {
			for _, a := range r.accounts {
				projects := path.Join("accounts", a, "claude", "projects")
				// CuliBox's data can lie in a repository too.
				if dir := filepath.Join(r.data, filepath.FromSlash(projects)); exists(dir) && r.boxWroteIn(dir) {
					r.gaps.say("A folder of Host conversations is one a box can write: it is not read")
					continue
				}
				host = r.hostTranscripts(host, data, r.data, projects)
			}
		}
	}
	if len(p.BoxKeys) == 0 {
		return host, nil, done
	}
	// boxstate itself may be a link, to another disk: its parent is the Host's
	// alone. Nothing below it is followed.
	state := filepath.Join(r.data, "boxstate")
	if root := open(state); root != nil {
		boxes = r.boxTranscripts(root, p.BoxKeys)
	} else if _, err := os.Stat(state); !absent(err) {
		r.gaps.say("The folder of box conversations could not be read")
	}
	return host, boxes, done
}

// claudeUnsure is said when it cannot be known what a box can write.
const claudeUnsure = "The list of folders a box can write could not be read: Host conversations and saved notes are not read"

// claudeOwnProjects is the person's own projects folder, "" when there is none
// to read. It alone may be a link, as people keep it on another disk; never one
// into, or around, a folder a box can write.
func (r *reading) claudeOwnProjects() string {
	dir := filepath.Join(r.home, ".claude", "projects")
	real, err := filepath.EvalSymlinks(dir)
	switch {
	case absent(err):
		return ""
	case err != nil:
		r.gaps.say("The folder of Host conversations could not be read")
		return ""
	// writtenBy also: a repository that boxes copy takes their commits, so a
	// dotfiles repository or a home under git can hold transcripts a box made up.
	case r.fence.leads(real) || under(resolved(filepath.Join(r.data, "boxstate")), real) || r.boxWroteIn(real):
		r.gaps.say("The folder of Host conversations leads into a place a box can write: it is not read")
		return ""
	}
	return real
}

// boxWroteIn reports a folder that a box can write in, or has: writtenBy of a
// file in it, so that the folder itself counts too.
func (r *reading) boxWroteIn(dir string) bool {
	_, can := r.writtenBy(filepath.Join(dir, "x"))
	return can
}

// hostTranscripts adds the files of the folders under base that Claude Code may
// have named after the project's folder or one below it. The name proves
// nothing: see claudeBelongs. No link is followed; dir is where root really is.
func (r *reading) hostTranscripts(out []transcript, root *os.Root, dir, base string) []transcript {
	slugs := []string{memhome.ClaudeProjectSlug(r.folder), memhome.ClaudeProjectSlug(r.spelled)}
	for _, e := range r.list(root, base) {
		named := slices.ContainsFunc(slugs, func(s string) bool {
			return len(e.Name) >= len(s) && samePath(e.Name[:len(s)], s)
		})
		switch {
		case !named:
		case e.Mode&fs.ModeSymlink != 0:
			r.gaps.say("A linked folder of Host conversations is not read")
		case !e.Mode.IsDir():
		case r.fence.leads(filepath.Join(dir, filepath.FromSlash(base), e.Name)):
			r.gaps.say("A folder of Host conversations is one a box can write: it is not read")
		default:
			out, _ = r.files(out, TierHost, root, path.Join(base, e.Name))
		}
	}
	return out
}

func (r *reading) boxTranscripts(state *os.Root, keys []string) []transcript {
	var out []transcript
	var done []string
	looked := 0
	for _, key := range keys {
		if !box.ValidConversationsKey(key) || slices.Contains(done, key) {
			continue
		}
		done = append(done, key)
		for _, e := range r.list(state, path.Join(claudeBoxes, key)) {
			// All box folders together: a tree of millions of entries would
			// take the time the Host's files are read in.
			if looked++; looked > maxListed {
				r.gaps.more = true
				return out
			}
			switch {
			case e.Mode&fs.ModeSymlink != 0:
				r.gaps.say("A linked folder of box conversations is not read")
			case e.Mode.IsDir():
				var n int
				out, n = r.files(out, TierBox, state, path.Join(claudeBoxes, key, e.Name))
				looked += n
			}
		}
	}
	return out
}

// list is the entries of rel under root; none when it is not there.
func (r *reading) list(root *os.Root, rel string) []boxread.Entry {
	if r.late() {
		return nil
	}
	ents, more, ok := boxread.ReadDirIn(root, rel, maxDirEntries)
	r.gaps.more = r.gaps.more || more
	if !ok {
		if _, err := root.Lstat(rel); !absent(err) {
			r.gaps.say("A folder of conversations could not be read")
		}
	}
	return ents
}

// files adds the transcripts of one folder that changed within the limit. n is
// how many entries the folder had.
func (r *reading) files(out []transcript, tier Tier, root *os.Root, dir string) (_ []transcript, n int) {
	ents := r.list(root, dir)
	for _, e := range ents {
		switch {
		case !strings.HasSuffix(e.Name, ".jsonl"):
		case e.Mode&fs.ModeSymlink != 0:
			r.gaps.say("A linked conversation file is not read")
		case !e.Mode.IsRegular() || r.now.Sub(e.ModTime) > r.limits.Age:
		case len(out) == maxListed:
			r.gaps.more = true
			return out, len(ents)
		default:
			out = append(out, transcript{tier: tier, root: root, rel: path.Join(dir, e.Name), mod: e.ModTime})
		}
	}
	return out, len(ents)
}

// claudeHeadLines is how far into a transcript its first folder is looked for.
const claudeHeadLines = 200

// claudeBelongs reports a transcript of the project. A box's was found by the
// project's own key, and what it says about its folder is never read. A Host
// one is the project's when the first folder it names is the project's or one
// below it, and no copy a box works on.
func (r *reading) claudeBelongs(t transcript) bool {
	if t.tier != TierHost {
		return true
	}
	f, _, ok := boxread.OpenIn(t.root, t.rel)
	if !ok {
		r.gaps.failed++
		return false
	}
	defer f.Close()
	// A file without a new line is not read to its end.
	lines := boxread.NewLineReader(io.LimitReader(timedReader{f, r}, boxread.MaxLineBytes), boxread.MaxLineBytes)
	for range claudeHeadLines {
		line, _, _, err := lines.Next()
		if bytes.Contains(line, []byte(`"cwd"`)) {
			var head struct {
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(line, &head) == nil && head.Cwd != "" {
				// As spelled too: a folder below may be gone, and cannot be
				// resolved then.
				cwd := filepath.Clean(head.Cwd)
				real := resolved(cwd)
				// Another project's copy may lie below this one's folder.
				if r.fence.holds(cwd) || r.fence.holds(real) {
					return false
				}
				return under(cwd, r.folder) || under(cwd, r.spelled) || under(real, r.folder)
			}
		}
		if err != nil {
			break
		}
	}
	if !r.expired() {
		r.gaps.noFolder++
	}
	return false
}

// claudeRead reads one transcript, of at most max bytes. size is what it took
// of the limit; over says it holds more than max and was not read.
func (r *reading) claudeRead(t transcript, max int64, want func(string) bool, startsOnly bool) (tr Transcript, size int64, over bool, err error) {
	f, fi, ok := boxread.OpenIn(t.root, t.rel)
	if !ok {
		return tr, 0, false, fs.ErrInvalid
	}
	defer f.Close()
	if size = fi.Size(); size > max {
		return tr, 0, true, nil
	}
	whole := func() io.Reader { return timedReader{io.LimitReader(f, size), r} }
	if !startsOnly {
		// Most conversations hold no wanted run, and a look at the lines that
		// can start one is many times faster than reading them all.
		look := newClaudeStartsReader(t.tier)
		look.want, look.look, look.stop = want, true, r.expired
		tr, err = look.read(whole())
		if err != nil || len(tr.Runs) == 0 && look.open == nil {
			tr.Texts = nil
			return tr, size, false, err
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil { // the same open file
			return Transcript{}, size, false, err
		}
	}
	c := newClaudeReader(t.tier, want)
	if startsOnly {
		c = newClaudeStartsReader(t.tier)
	}
	c.stop = r.expired
	tr, err = c.read(whole())
	// Today's file is what an app is given, never a loaded text.
	tr.Texts = nil
	return tr, size, false, err
}

const (
	// maxNoteRunes cuts a note; real ones are a few thousand characters.
	maxNoteRunes = 8000
	// maxNoteFiles is the most files read of one memory folder, maxNotes the
	// most notes handed on, the newest first.
	maxNoteFiles = 2000
	maxNotes     = 500
	// maxNoteName bounds a note's file name in bytes.
	maxNoteName = 200
)

// boxNoteName is how CuliBox names a box's note when the name is taken
// (clone.NotesHome), with or without an account's name after it.
var boxNoteName = regexp.MustCompile(`(?i)\.box(-[0-9a-f]{6})?\.`)

// claudeNotes is the feedback notes of the project's memory folders that were
// written by a session of the runs. Which side a note is of cannot be read from
// it: a box writes its own header, and notes of boxes are copied into the
// Host's folder. A note is the Host's only on proof: a Host run has its
// session, the Host's own transcript of that session shows the agent writing
// that file of that folder (saved), CuliBox's records show no box with a note of
// its name, and no box can write the file itself (boxMayWrite). The records
// alone are no proof, as they can be lost. Anything else is box.
func (r *reading) claudeNotes(host, boxes map[string]bool, saved map[SavedNote]bool) []Note {
	out := []Note{}
	if r.folder == "" || len(host)+len(boxes) == 0 {
		return out
	}
	if r.fence.unsure {
		r.gaps.say(claudeUnsure)
		return out
	}
	names, sure := clone.BoxNoteNames(r.data, r.late)
	boxName := map[string]bool{}
	for n := range names {
		boxName[strings.ToLower(n)] = true
	}
	def := filepath.Join(r.home, ".claude")
	var dirs []string
	for _, a := range append([]string{""}, r.accounts...) {
		if r.late() {
			break
		}
		acct := ""
		if a != "" {
			acct = filepath.Join(r.data, "accounts", a, "claude")
		}
		dir, exists, err := clone.MemorySource(acct, def, false, r.folder)
		switch {
		case err != nil:
			r.gaps.say("A folder of saved notes could not be read")
		case exists && !slices.Contains(dirs, dir):
			dirs = append(dirs, dir)
		}
	}
	// The folders each session's writes named, by the file's name.
	wrote := map[[2]string][]string{}
	for n := range saved {
		k := [2]string{n.Session, n.Name}
		wrote[k] = append(wrote[k], filepath.FromSlash(n.Dir))
	}
	type found struct {
		Note
		mod time.Time
	}
	var notes []found
	at := map[[3]string]int{}
	for _, dir := range dirs {
		if r.late() {
			break
		}
		// The person may link a memory folder; one that leads into a folder a
		// box can write is not read.
		if r.fence.leads(dir) {
			r.gaps.say("A folder of saved notes is one a box can write: it is not read")
			continue
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			r.gaps.say("A folder of saved notes could not be read")
			continue
		}
		defer root.Close()
		ents, more, ok := boxread.ReadDirIn(root, ".", maxDirEntries)
		if !ok {
			r.gaps.say("A folder of saved notes could not be read")
		}
		r.gaps.more = r.gaps.more || more
		ents = slices.DeleteFunc(ents, func(e boxread.Entry) bool {
			return !strings.HasSuffix(e.Name, ".md") || strings.EqualFold(e.Name, "MEMORY.md") || e.Mode.IsDir()
		})
		slices.SortFunc(ents, func(a, b boxread.Entry) int { return b.ModTime.Compare(a.ModTime) })
		if len(ents) > maxNoteFiles {
			ents, r.gaps.more = ents[:maxNoteFiles], true
		}
		for _, e := range ents {
			if r.late() {
				break
			}
			content, ok := []byte(nil), e.Mode.IsRegular() && e.Size <= memhome.NoteMax
			if ok {
				content, ok = readIn(root, e.Name, memhome.NoteMax)
			}
			if !ok {
				r.gaps.noteFailed++
				continue
			}
			typ, session, body := claudeNote(string(content))
			if typ != "feedback" || !host[session] && !boxes[session] {
				continue
			}
			text, secret := Clean(body, maxNoteRunes)
			switch {
			case secret || credential(e.Name):
				r.gaps.noteSecret++
				continue
			case !utf8.ValidString(e.Name) || visible(e.Name) != e.Name || len(e.Name) > maxNoteName:
				r.gaps.noteFailed++
				continue
			case text == "":
				continue
			}
			tier := TierBox
			// The write proves this folder's file only.
			here := func(d string) bool {
				return samePath(d, dir) || r.claudeMayResolve(d) && r.claudeLeadsTo(d, dir)
			}
			if sure && host[session] && slices.ContainsFunc(wrote[[2]string{session, e.Name}], here) &&
				!boxName[strings.ToLower(e.Name)] && !boxNoteName.MatchString(e.Name) &&
				// The folder the links end in counts too: a box's work there can change the note.
				!r.boxMayWrite(filepath.Join(dir, e.Name)) {
				tier = TierHost
			}
			key := [3]string{e.Name, session, text}
			if i, again := at[key]; again {
				if tier == TierBox {
					notes[i].Tier = TierBox
				}
				continue
			}
			at[key] = len(notes)
			notes = append(notes, found{Note{Name: e.Name, Session: session, Text: text, Tier: tier}, e.ModTime})
		}
	}
	slices.SortStableFunc(notes, func(a, b found) int { return b.mod.Compare(a.mod) })
	if len(notes) > maxNotes {
		notes, r.gaps.more = notes[:maxNotes], true
	}
	for _, n := range notes {
		out = append(out, n.Note)
	}
	if !sure && len(out) > 0 {
		r.gaps.say("The records of the boxes' notes could not be read whole: saved notes count as from a box")
	}
	return out
}

// claudeMayResolve reports a written folder whose links may be followed to
// where it is now: one spelled under the projects folder or an account's, and
// not where a box can write. Anywhere else a box may since have put a link, in
// the place the Host once wrote to, leading to the folder that is read.
func (r *reading) claudeMayResolve(dir string) bool {
	roots := []string{
		filepath.Join(r.c.Home, ".claude", "projects"), filepath.Join(r.home, ".claude", "projects"),
		filepath.Join(r.c.DataDir, "accounts"), filepath.Join(r.data, "accounts"),
	}
	return slices.ContainsFunc(roots, func(root string) bool { return under(dir, root) }) &&
		!r.fence.leads(dir) && !r.fence.leads(resolved(filepath.Dir(dir)))
}

// claudeLeadsTo reports that the written folder leads to dir now by links that
// no box had a hand in. They are followed one by one (boxTurn): the person's own
// link may lead into a folder a box writes, and the box's link there anywhere.
func (r *reading) claudeLeadsTo(written, dir string) bool {
	turned, ok := r.boxTurn(written, dir)
	return ok && !turned
}

// claudeNote reads the header of a memory note: its type and the session that
// wrote it, at any depth of the header. body is what follows the header.
func claudeNote(content string) (typ, session, body string) {
	header, body, ok := claudeHeader(content)
	if !ok {
		return "", "", content
	}
	for line := range strings.SplitSeq(header, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		switch {
		case key == "type" && typ == "":
			typ = value
		case key == "originSessionId" && session == "" && claudeSession.MatchString(value):
			session = value
		}
	}
	return typ, session, body
}

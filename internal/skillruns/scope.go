package skillruns

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/boxedws"
	"github.com/culiops/culibox/internal/boxread"
)

// Project is what one reading is about.
type Project struct {
	Name string
	// Folder is the repository the project is about: the one it copies
	// (clone_of), else its default folder; "" for none. Never the copy: a box
	// writes there, so it could plant a skill, a rules file or words.
	Folder string
	// CopiedFrom is the clone_of of every project of the config now: a box's work
	// comes home into each by a merge. It marks texts (Skill.BoxMayWrite) and
	// bounds where a link a box can write may lead.
	CopiedFrom []string
	// BoxKeys name the conversations folders of the project's boxes (see
	// ConversationKeys). A box's transcripts are found by these alone.
	BoxKeys []string
}

// ConversationKeys are the keys of the conversations folders of a project's
// boxes. keyFor is box.Manager.ConversationsKeyFor. workspace is the folder the
// boxes start in (the copy, for a project that works on one): its links are
// resolved first, as the spawn does, and nothing in it is read. accounts are
// the agent accounts; other gives the second name of an account on an install
// whose accounts were combined, for the keys made with the first one.
func ConversationKeys(keyFor func(workspace, account, profile string) string, workspace, project string,
	accounts []string, other func(string) string) []string {
	if workspace == "" {
		return nil
	}
	if real, err := filepath.EvalSymlinks(workspace); err == nil {
		workspace = real
	}
	var keys []string
	for _, a := range append([]string{""}, accounts...) {
		names := []string{a}
		if other != nil && other(a) != "" {
			names = append(names, other(a))
		}
		for _, n := range names {
			if k := keyFor(workspace, n, project); k != "" && !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	return keys
}

// Limits bound one reading. A field that is zero takes its default.
type Limits struct {
	Age   time.Duration // a transcript changed longer ago than this is left out
	Files int           // transcripts read
	Bytes int64         // of the transcripts read
	Time  time.Duration // for the whole reading; the default is for one a person waits for
	Words int           // bytes of the runs kept from one side, Host or box
}

func (l Limits) withDefaults() Limits {
	if l.Age == 0 {
		l.Age = 31 * 24 * time.Hour
	}
	if l.Files == 0 {
		l.Files = 400
	}
	if l.Bytes == 0 {
		l.Bytes = 2 << 30
	}
	if l.Time == 0 {
		l.Time = 45 * time.Second
	}
	// Some thousands of real runs. 400 files of a box that means harm would
	// hold gigabytes.
	if l.Words == 0 {
		l.Words = 12 << 20
	}
	return l
}

// maxDirEntries bounds the listing of one folder.
const maxDirEntries = 10_000

// maxListed bounds the transcripts of one side that are listed to pick the
// newest from, and the entries looked at in all of a project's box folders. A
// variable so a test can lower it.
var maxListed = 50_000

// What a dialog is shown is bounded: the lines about what was not read, and
// the place of a skill in characters.
const (
	maxNotRead    = 20
	maxPlaceRunes = 200
)

// gaps is what a reading did not read. It is told without a path, and without a
// word of what a file holds.
type gaps struct {
	late, cut, more        bool
	over, failed, records  int
	noFolder               int // transcripts that name no folder
	noteSecret, noteFailed int
	unlisted               int      // skills over the list's limit
	whole                  []string // lines of their own, each once
}

func (g *gaps) say(format string, a ...any) {
	if line := fmt.Sprintf(format, a...); !slices.Contains(g.whole, line) {
		g.whole = append(g.whole, line)
	}
}

func (g *gaps) lines() []string {
	out := []string{}
	if g.late {
		out = append(out, "Not everything was read: the time for reading ran out")
	}
	count := func(n int, one, many, rest string) {
		if n == 1 {
			out = append(out, "1 "+one+rest)
		} else if n > 1 {
			out = append(out, fmt.Sprintf("%d %s%s", n, many, rest))
		}
	}
	count(g.over, "conversation file", "conversation files", " not read: over the limit of files or size")
	count(g.failed, "conversation file", "conversation files", " could not be read")
	count(g.records, "record", "records", " of the conversation files could not be read")
	count(g.noFolder, "conversation file names no folder in its first lines", "conversation files name no folder in their first lines",
		": not read")
	count(g.noteSecret, "saved note", "saved notes", " left out: a credential")
	count(g.noteFailed, "saved note", "saved notes", " could not be read")
	count(g.unlisted, "more skill ran and is not listed", "more skills ran and are not listed", "")
	if g.more {
		out = append(out, "Some folders hold more than is looked at")
	}
	if g.cut {
		out = append(out, "Only the newest runs are here: older ones are over the limit of text")
	}
	// The counts come first, so that a long list of single lines cannot push
	// them out.
	if out = append(out, g.whole...); len(out) > maxNotRead {
		left := len(out) - (maxNotRead - 1)
		out = append(out[:maxNotRead-1], fmt.Sprintf("%d more lines about what was not read are left out", left))
	}
	return out
}

// reading is one call of Collect or Seen.
type reading struct {
	c      Collector
	ctx    context.Context
	limits Limits
	now    time.Time
	// The one time limit, until, is used up in stages, so that what is read after
	// the transcripts has time left: deadline is the end of the stage under way.
	// reserve is what each later stage is kept.
	until, deadline time.Time
	reserve         time.Duration
	// boxed are the folders boxed in place and copied those of
	// Project.CopiedFrom (copiedFrom); boxedGit and copiedGit are their git
	// folders, found once (listed). records and repos keep what was found out
	// about a folder and a repository, refBytes what was read of packed-refs.
	boxed, copied, boxedGit, copiedGit []boxFolder
	copiedFrom                         []string
	listed                             bool
	records                            map[string]gitRepo
	repos                              map[string]gitRepo
	refBytes                           int64
	// homes is the home folder and those above it. neverBoxed says that nothing
	// tells of a box that ever worked by this CuliBox, and that all that would
	// was read: both lists of the fence and Project.CopiedFrom are empty, no
	// work ever came home (clone.ReadImportRecord) and there is no box's folder
	// (noBoxFolder).
	homes      []boxFolder
	neverBoxed bool
	// home and data are the machine's home and CuliBox's data folder; folder is
	// the project's, "" when there is none to read. All three with their links
	// resolved; spelled is folder as the project names it.
	home, data, folder, spelled string
	fence                       fence
	accounts                    []string // the folders in <data>/accounts
	// accountsUnlisted says that accounts is not all of them: FindSkill judges
	// nothing then. untold says that a look boxTurn needed failed, so that its
	// refusal says nothing of a box.
	accountsUnlisted, untold bool
	gaps                     gaps
	// left is how many transcripts of each side the time ran out for; unlisted
	// says that it ran out before all of them were listed.
	left     map[Tier]int
	unlisted bool
}

func (c Collector) newReading(ctx context.Context, p Project) (*reading, error) {
	if !filepath.IsAbs(c.Home) || !filepath.IsAbs(c.DataDir) {
		return nil, errors.New("skillruns: the home and data folder must be absolute paths")
	}
	r := &reading{c: c, ctx: ctx, limits: c.Clock.withDefaults(), home: resolved(c.Home), data: resolved(c.DataDir)}
	r.now = r.time()
	r.until = r.now.Add(r.limits.Time)
	// The transcripts, then the notes, then the skills and the rules.
	r.reserve = r.limits.Time / 15
	r.deadline = r.until.Add(-2 * r.reserve)
	r.fence = newFence(r.data, r.gone)
	r.boxed, r.copied, r.copiedFrom = boxFolders(r.fence.boxed), boxFolders(p.CopiedFrom), p.CopiedFrom
	r.records, r.repos = map[string]gitRepo{}, map[string]gitRepo{}
	r.homes = boxFolders(append([]string{r.home}, parents(r.home)...))
	_, err := os.Lstat(filepath.Join(r.data, "clone-imports"))
	r.neverBoxed = r.fence.none && len(p.CopiedFrom) == 0 && errors.Is(err, fs.ErrNotExist) && noBoxFolder(r.data)
	if filepath.IsAbs(p.Folder) {
		r.folder, r.spelled = resolved(p.Folder), filepath.Clean(p.Folder)
		if r.fence.holds(r.folder) {
			r.folder, r.spelled = "", ""
			r.gaps.say("The project's folder is one a box can write: nothing is read from it")
		}
	}
	r.listAccounts()
	return r, nil
}

// noBoxFolder reports that <data>/boxstate holds no folder of a box: no home of
// one (those are the names with no leading dot; an app's step boxes work under a
// dot name) and no box's conversations. What cannot be read counts as one.
func noBoxFolder(data string) bool {
	state := filepath.Join(data, "boxstate")
	if _, err := os.Lstat(state); errors.Is(err, fs.ErrNotExist) {
		return true
	}
	root, err := os.OpenRoot(state) // boxstate itself may be a link, to another disk
	if err != nil {
		return false
	}
	defer root.Close()
	ents, more, ok := boxread.ReadDirIn(root, ".", maxDirEntries)
	if !ok || more || slices.ContainsFunc(ents, func(e boxread.Entry) bool { return !strings.HasPrefix(e.Name, ".") }) {
		return false
	}
	if _, err := root.Lstat(".conversations"); errors.Is(err, fs.ErrNotExist) {
		return true
	}
	ents, more, ok = boxread.ReadDirIn(root, ".conversations", maxDirEntries)
	return ok && !more && len(ents) == 0
}

// maxAccountEntries bounds the listing of the accounts' folder. A variable so a
// test can lower it.
var maxAccountEntries = maxDirEntries

// listAccounts finds the agent accounts' folders. Links are not followed: one
// may lead into a folder a box can write.
func (r *reading) listAccounts() {
	const unread = "The folder of agent accounts could not be read"
	unlisted := func(line string) {
		r.accountsUnlisted = true
		r.gaps.say("%s", line)
	}
	root, err := os.OpenRoot(r.data)
	if err != nil {
		if !absent(err) {
			unlisted("CuliBox's data folder could not be read")
		}
		return
	}
	defer root.Close()
	switch fi, err := root.Lstat("accounts"); {
	case absent(err):
		return
	case err != nil:
		unlisted(unread)
		return
	case fi.Mode()&fs.ModeSymlink != 0:
		unlisted("The folder of agent accounts is a link: it is not read")
		return
	}
	// A folder that can be listed but not looked into gives an empty list.
	if _, err := root.Lstat("accounts/."); err != nil {
		unlisted(unread)
		return
	}
	ents, more, ok := boxread.ReadDirIn(root, "accounts", maxAccountEntries)
	if !ok {
		unlisted(unread)
	}
	r.gaps.more = r.gaps.more || more
	r.accountsUnlisted = r.accountsUnlisted || more
	for _, e := range ents {
		switch {
		case e.Mode&fs.ModeSymlink != 0:
			unlisted("A linked agent account folder is not read")
		case e.Mode.IsDir():
			r.accounts = append(r.accounts, e.Name)
		}
	}
	slices.Sort(r.accounts)
}

func (r *reading) time() time.Time {
	if r.c.Now != nil {
		return r.c.Now()
	}
	return time.Now()
}

var errLate = errors.New("skillruns: the time for reading ran out")

// expired reports that the time of the stage under way, or the caller, ran out.
func (r *reading) expired() bool { return r.ctx.Err() != nil || !r.time().Before(r.deadline) }

// late is expired, asked where something is then given up: that is said.
func (r *reading) late() bool {
	if !r.expired() {
		return false
	}
	r.gaps.late = true
	return true
}

// gone is late for the caller alone, for work that reads nothing.
func (r *reading) gone() bool {
	if r.ctx.Err() == nil {
		return false
	}
	r.gaps.late = true
	return true
}

// timedReader fails once the reading is late: ReadClaude takes no context.
type timedReader struct {
	r  io.Reader
	of *reading
}

func (t timedReader) Read(p []byte) (int, error) {
	if t.of.expired() {
		return 0, errLate
	}
	return t.r.Read(p)
}

// fence is the folders a box can write.
type fence struct {
	// dirs are boxstate and every copy a box works on. Nothing in them is read
	// as the Host's, a project's folder included.
	dirs []string
	// boxed are the folders that were ever boxed in place: their boxes can
	// write them too. A project's own folder is read all the same.
	boxed []string
	// unsure says one of the two lists could not be read.
	unsure bool
	// none says both lists were read and name nothing.
	none bool
}

// maxCloneDirs bounds the read of the list of copies.
const maxCloneDirs = 1 << 20

func newFence(data string, stop func() bool) fence {
	f := fence{dirs: []string{filepath.Join(data, "boxstate"), resolved(filepath.Join(data, "boxstate"))}}
	if fi, err := os.Stat(data); err != nil || !fi.IsDir() {
		return f
	}
	// The daemon's record of every folder it boxed in place (internal/boxedws).
	if reg, _, err := boxedws.Open(data, nil); err != nil {
		f.unsure = true
	} else {
		f.boxed = reg.List()
	}
	f.none = !f.unsure && len(f.boxed) == 0
	// The daemon's list of every folder it made a copy in (cmd/culibox). It
	// outlives the profile that made the copy.
	if _, err := os.Lstat(filepath.Join(data, "clone-dirs")); errors.Is(err, fs.ErrNotExist) {
		return f
	}
	b, _, ok := boxread.ReadFile(data, "clone-dirs", maxCloneDirs)
	f.unsure = f.unsure || !ok
	for line := range strings.SplitSeq(string(b), "\n") {
		if stop() {
			f.unsure = true
			break
		}
		line = strings.TrimSpace(line)
		f.none = f.none && line == ""
		if filepath.IsAbs(line) {
			f.dirs = append(f.dirs, filepath.Clean(line), resolved(line))
		}
	}
	f.none = f.none && !f.unsure
	return f
}

// holds reports that path, its links resolved, is in boxstate or a copy.
func (f fence) holds(path string) bool {
	return slices.ContainsFunc(f.dirs, func(d string) bool { return under(path, d) })
}

// leads is holds, the folders boxed in place counted too.
func (f fence) leads(path string) bool {
	return f.holds(path) || slices.ContainsFunc(f.boxed, func(d string) bool { return under(path, d) })
}

// resolved is p with its links resolved, or p as it is when that fails.
func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// samePath compares two clean paths: macOS's disk ignores case.
func samePath(a, b string) bool {
	return a == b || runtime.GOOS == "darwin" && strings.EqualFold(a, b)
}

// under reports that path is dir or lies below it.
func under(path, dir string) bool {
	dir = strings.TrimSuffix(dir, "/")
	return len(path) >= len(dir) && samePath(path[:len(dir)], dir) && (len(path) == len(dir) || path[len(dir)] == '/')
}

// readReal reads a regular file of at most max bytes at real, an absolute path
// with its links resolved. No link is followed on the way, so what was checked
// is what is read, however a box moves things meanwhile; a pipe is never
// opened.
func (r *reading) readReal(real string, max int) ([]byte, bool) {
	base := "/"
	for _, dir := range []string{r.folder, r.home, r.data} {
		if dir != "" && real != dir && under(real, dir) {
			base = dir
			break
		}
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, false
	}
	defer root.Close()
	return readIn(root, strings.TrimPrefix(real[len(strings.TrimSuffix(base, "/")):], "/"), max)
}

// readIn reads rel under root as readReal does.
func readIn(root *os.Root, rel string, max int) ([]byte, bool) {
	f, _, ok := boxread.OpenIn(root, rel)
	if !ok {
		return nil, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	return b, err == nil && len(b) <= max
}

// exists reports that something is at path, or cannot be told not to be.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !absent(err)
}

// absent reports that err says there is nothing at a path.
func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

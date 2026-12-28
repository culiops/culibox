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

	"github.com/culiops/culibox/internal/boxread"
)

// Project is what one reading is about.
type Project struct {
	Name string
	// Folder is the repository the project is about: the one it copies
	// (clone_of), else its default folder; "" for none. Never the copy: a box
	// writes there, so it could plant a skill, a rules file or words.
	Folder string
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
	Time  time.Duration // for reading transcripts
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
	until  time.Time
	// home and data are the machine's home and CuliBox's data folder; folder is
	// the project's, "" when there is none to read. All three with their links
	// resolved; spelled is folder as the project names it.
	home, data, folder, spelled string
	fence                       fence
	accounts                    []string // the folders in <data>/accounts
	gaps                        gaps
}

func (c Collector) newReading(ctx context.Context, p Project) (*reading, error) {
	if !filepath.IsAbs(c.Home) || !filepath.IsAbs(c.DataDir) {
		return nil, errors.New("skillruns: the home and data folder must be absolute paths")
	}
	r := &reading{c: c, ctx: ctx, limits: c.Clock.withDefaults(), home: resolved(c.Home), data: resolved(c.DataDir)}
	r.now = r.time()
	r.until = r.now.Add(r.limits.Time)
	r.fence = newFence(r.data)
	if filepath.IsAbs(p.Folder) {
		r.folder, r.spelled = resolved(p.Folder), filepath.Clean(p.Folder)
		if r.fence.holds(r.folder) {
			r.folder, r.spelled = "", ""
			r.gaps.say("The project's folder is one a box can write: nothing is read from it")
		}
	}
	if root, err := os.OpenRoot(r.data); err == nil {
		defer root.Close()
		ents, more, _ := boxread.ReadDirIn(root, "accounts", maxDirEntries)
		r.gaps.more = r.gaps.more || more
		for _, e := range ents {
			if e.Mode.IsDir() {
				r.accounts = append(r.accounts, e.Name)
			}
		}
		slices.Sort(r.accounts)
	}
	return r, nil
}

func (r *reading) time() time.Time {
	if r.c.Now != nil {
		return r.c.Now()
	}
	return time.Now()
}

var errLate = errors.New("skillruns: the time for reading ran out")

// late reports that the time, or the caller, ran out.
func (r *reading) late() bool {
	if !r.gaps.late && !r.gone() && !r.time().Before(r.until) {
		r.gaps.late = true
	}
	return r.gaps.late
}

// gone reports that the caller left: what is read after the transcripts stops
// for that alone, not for their time.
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
	if t.of.late() {
		return 0, errLate
	}
	return t.r.Read(p)
}

// fence is the folders a box can write: boxstate and every copy a box works on.
type fence struct {
	dirs []string
	// unsure says the list of the copies could not be read.
	unsure bool
}

// maxCloneDirs bounds the read of the list of copies.
const maxCloneDirs = 1 << 20

func newFence(data string) fence {
	f := fence{dirs: []string{filepath.Join(data, "boxstate"), resolved(filepath.Join(data, "boxstate"))}}
	// The daemon's list of every folder it made a copy in (cmd/culibox). It
	// outlives the profile that made the copy.
	list := filepath.Join(data, "clone-dirs")
	if _, err := os.Lstat(list); errors.Is(err, fs.ErrNotExist) {
		return f
	}
	b, _, ok := boxread.ReadFile(data, "clone-dirs", maxCloneDirs)
	f.unsure = !ok
	for line := range strings.SplitSeq(string(b), "\n") {
		if line = strings.TrimSpace(line); filepath.IsAbs(line) {
			f.dirs = append(f.dirs, filepath.Clean(line), resolved(line))
		}
	}
	return f
}

// holds reports that path, its links resolved, is one a box can write.
func (f fence) holds(path string) bool {
	return slices.ContainsFunc(f.dirs, func(d string) bool { return under(path, d) })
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

// absent reports that err says there is nothing at a path.
func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

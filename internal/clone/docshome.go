package clone

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/boxread"
	"github.com/culiops/culibox/internal/memhome"
)

// Box docs come home (#316). A document a box wrote in a path clone_of's git
// ignores is copied to the same path in clone_of, by the host, after each
// return. Nothing runs git in the clone: the clone is read through os.Root
// with no link followed, and git runs only on clone_of (the merger's hardened
// calls and env). A file the host wrote is never replaced; a file host tools
// load or run by themselves is never copied.

// DocsRequest is one DocsHome call.
type DocsRequest struct {
	Of      string        // clone_of, the host repo
	Dir     string        // the clone
	Shares  []string      // clone_share entries: relative paths under Of, the host's own tree
	DataDir string        // where the ledger lives (<DataDir>/docs-home/)
	Home    string        // the user's home, as in MergeRequest.Home
	Budget  time.Duration // walk budget; 0 = 2 s
	// ToolDirs are the program folders of the Library, as in
	// MergeRequest.ToolDirs: a doc under one is counted as HostLoaded.
	ToolDirs []string
	// ToolDirsErr is as in MergeRequest: no doc comes home then.
	ToolDirsErr error
}

// DocsResult is what one DocsHome run did. Every count is of what this run
// newly found: a file reported once is not reported again until its content
// changes (or, for a doc looked at again because the home side changed, until
// its outcome changes). Paths and KeptPaths hold the first 5, sanitized.
type DocsResult struct {
	Copied     int // written to clone_of (new or an update of CuliBox's own copy)
	Kept       int // the host's file differs and was not CuliBox's: the box version stays in the clone
	NotIgnored int // untracked at home and not gitignored there: not copied
	HostLoaded int // a file host tools load or run by themselves: not copied
	Paths      []string
	KeptPaths  []string
	// HostLoadedWhere names the first refused path: the file name of an agent
	// instruction file ("CLAUDE.md"), else its top dir with a trailing "/"
	// (".claude/"), or its file name when it sits at the top.
	HostLoadedWhere string
	Error           string
}

// The caps of one run (spec D).
const (
	docsWalkEntries  = 50000
	docsWalkBudget   = 2 * time.Second
	docsFileMax      = 16 << 20
	docsCopyFiles    = 1000
	docsCopyBytes    = 64 << 20
	docsPathsShown   = 5
	docsLedgerDir    = "docs-home"
	docsLedgerMax    = 32 << 20
	docsLedgerKeyLen = 16
)

// docsListBatch is how many paths one check-ignore call gets (a var for a test).
var docsListBatch = 200

// Test seams: the clock of the walk budget, and every read of a box doc.
var (
	docsNow     = time.Now
	hookDocRead func(rel string)
)

// docsExts are the document-like extensions, compared lowercase. No .json
// (ruling R14): gitignored JSON is often config a tool loads by itself
// (*.auto.tfvars.json, local.settings.json).
var docsExts = map[string]bool{".md": true, ".txt": true, ".html": true, ".pdf": true, ".png": true,
	".jpg": true, ".jpeg": true, ".svg": true, ".csv": true}

// docsSkipDirs are never entered: build output, caches, dependencies, git.
var docsSkipDirs = []string{".git", "node_modules", ".cache", "target", "dist", "build", "vendor",
	"__pycache__", ".venv", ".terraform"}

// agentInstructionNames are files agent tools load as instructions by name,
// in any letter case. Only names a tool's own docs or code show it loading by
// itself: Claude Code (CLAUDE.md, CLAUDE.local.md), Codex (AGENTS.md,
// AGENTS.override.md), Gemini CLI (GEMINI.md), Warp (WARP.md), Qwen Code
// (QWEN.md), Crush (CRUSH.md, CRUSH.local.md) and Amp (AGENT.md). Dot names
// (.cursorrules, .github/copilot-instructions.md) are never copied anyway.
var agentInstructionNames = []string{"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", "AGENTS.override.md", "GEMINI.md",
	"WARP.md", "QWEN.md", "CRUSH.md", "CRUSH.local.md", "AGENT.md"}

func agentInstructionName(name string) bool {
	for _, n := range agentInstructionNames {
		if foldEq(name, n) {
			return true
		}
	}
	return strings.HasSuffix(foldKey(name), ".mdc")
}

func docLike(name string) bool { return docsExts[strings.ToLower(path.Ext(name))] }

// hasDotComponent reports whether a component of rel starts with ".", also behind
// a character some disks skip.
func hasDotComponent(rel string) bool {
	for _, c := range foldComps(rel) {
		if strings.HasPrefix(c, ".") {
			return true
		}
	}
	return false
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return true
		}
	}
	return false
}

// underShare reports whether rel is a clone_share entry or under one, with
// case folded (on a case-insensitive disk the spellings are one path).
func underShare(rel string, shares []string) bool {
	comps := strings.Split(rel, "/")
	for _, s := range shares {
		s = strings.Trim(filepath.ToSlash(s), "/")
		if s == "" {
			continue
		}
		if foldPrefix(strings.Split(s, "/"), comps) {
			return true
		}
	}
	return false
}

// dotDirWanted reports whether the walk enters the dot dir rel: only when the
// merge guard denies what is under it (.claude/, .vscode/), or a denied top
// path lies under it (.github/instructions), so a file there can be counted.
// Other dot dirs (.next/) hold nothing that is ever copied, and are not worth
// the walk budget.
func dotDirWanted(rel string) bool {
	if _, ok := mergeDeniedKind(rel+"/\x00", nil); ok {
		return true
	}
	comps := strings.Split(rel, "/")
	for _, tp := range MergeDenyTopPaths {
		if tc := strings.Split(tp, "/"); len(tc) > len(comps) && foldPrefix(comps, tc) {
			return true
		}
	}
	return false
}

func skipDocsDir(name string) bool {
	for _, d := range docsSkipDirs {
		if foldEq(name, d) {
			return true
		}
	}
	return false
}

// cmpPath orders two slash paths the way the sorted walk meets them: by
// component, each compared as bytes.
func cmpPath(a, b string) int {
	ac, bc := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(ac) && i < len(bc); i++ {
		if c := strings.Compare(ac[i], bc[i]); c != 0 {
			return c
		}
	}
	return len(ac) - len(bc)
}

// pathAbove reports whether dir is a strict ancestor of rel.
func pathAbove(dir, rel string) bool { return strings.HasPrefix(rel, dir+"/") }

// statKey is what says a file did not change since it was last read: size,
// modification time and inode, as Lstat sees them.
type statKey struct {
	Size    int64  `json:"size"`
	MtimeNs int64  `json:"mtime_ns"`
	Ino     uint64 `json:"ino"`
}

func keyOf(fi fs.FileInfo) statKey {
	k := statKey{Size: fi.Size(), MtimeNs: fi.ModTime().UnixNano()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		k.Ino = uint64(st.Ino)
	}
	return k
}

// destKey is the Lstat of rel under root in one string: "-" when missing.
func destKey(root *os.Root, rel string) string {
	fi, err := root.Lstat(rel)
	if err != nil {
		return "-"
	}
	k := keyOf(fi)
	return fmt.Sprintf("%d:%d:%d:%o", k.Size, k.MtimeNs, k.Ino, uint32(fi.Mode().Type()))
}

// homeStamp is the Lstat of the files that decide what git tracks and ignores
// at clone_of's top: .git/index, .gitignore and .git/info/exclude.
func homeStamp(root *os.Root) string {
	var b strings.Builder
	for _, p := range []string{".git/index", ".gitignore", ".git/info/exclude"} {
		if fi, err := root.Lstat(p); err == nil {
			fmt.Fprintf(&b, "%d:%d;", fi.Size(), fi.ModTime().UnixNano())
		} else {
			b.WriteString("-;")
		}
	}
	return b.String()
}

// The states a box doc of one clone is left in (docsSeen.State).
const (
	seenCopied     = "copied"      // CuliBox wrote it at Dest
	seenHome       = "home"        // another clone already wrote these bytes at its path
	seenTracked    = "tracked"     // tracked at home: travels by commits
	seenHostLoaded = "host_loaded" // host tools load it: never copied, counted
	seenDot        = "dot"         // a dot path the guard does not deny: never copied, never counted
	seenNotIgnored = "not_ignored" // untracked and not ignored at home: counted
	seenUnanswered = "unanswered"  // the ignore check did not answer for it: treated as not ignored, not counted
	seenKept       = "kept"        // the host's file at Dest stays: counted
	seenSame       = "same"        // the host's file at Dest holds these bytes
	seenRefused    = "refused"     // a dir on the way at home is a link or a file
)

// docsSeen is what one clone's doc was found to be, for its content and its
// stat key: the doc is not read again while the key holds, and is looked at
// again (silently) when the home side changes (DestKey, the home stamp, the
// destination dirs).
type docsSeen struct {
	SHA string `json:"sha256"`
	statKey
	State   string `json:"state"`
	Dest    string `json:"dest,omitempty"`
	DestKey string `json:"dest_key,omitempty"`
}

// docsLedger is the record of one clone_of: which files CuliBox wrote there
// (files, by destination path), what each clone's docs were found to be
// (reported, by clone dir then path), where a cut walk resumes (cursor) and
// the home stamp each clone's not-ignored answers were given
// under (home_stamp).
type docsLedger struct {
	Version   int                            `json:"version"`
	Of        string                         `json:"of"`
	Files     map[string]docsLedgerFile      `json:"files"`
	Reported  map[string]map[string]docsSeen `json:"reported"`
	Cursor    map[string]string              `json:"cursor,omitempty"`
	HomeStamp map[string]string              `json:"home_stamp,omitempty"`
}

type docsLedgerFile struct {
	SHA      string `json:"sha256"`
	CloneDir string `json:"clone_dir"`
}

var docsLedgerLocks sync.Map // ledger path -> *sync.Mutex

func docsLedgerName(of string) string {
	sum := sha256.Sum256([]byte(of))
	return path.Join(docsLedgerDir, hex.EncodeToString(sum[:])[:docsLedgerKeyLen]+".json")
}

// readDocsLedger reads the ledger; a missing one is empty. One that cannot be
// read starts empty, which only makes CuliBox treat its own earlier copies as
// host files (kept, never replaced) and report once more.
func readDocsLedger(root *os.Root, name, of string) docsLedger {
	l := docsLedger{Version: 1, Of: of}
	f, err := root.Open(name)
	if err == nil {
		b, rerr := io.ReadAll(io.LimitReader(f, docsLedgerMax+1))
		f.Close()
		switch {
		case rerr != nil:
			log.Printf("clone: docs ledger %s: %v; starting a new one", name, rerr)
		case len(b) > docsLedgerMax:
			log.Printf("clone: docs ledger %s is too large; starting a new one", name)
		default:
			var got docsLedger
			if err := json.Unmarshal(b, &got); err != nil {
				log.Printf("clone: docs ledger %s: %v; starting a new one", name, err)
			} else {
				l.Files, l.Reported, l.Cursor, l.HomeStamp = got.Files, got.Reported, got.Cursor, got.HomeStamp
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		log.Printf("clone: docs ledger %s: %v; starting a new one", name, err)
	}
	if l.Files == nil {
		l.Files = map[string]docsLedgerFile{}
	}
	if l.Reported == nil {
		l.Reported = map[string]map[string]docsSeen{}
	}
	if l.Cursor == nil {
		l.Cursor = map[string]string{}
	}
	if l.HomeStamp == nil {
		l.HomeStamp = map[string]string{}
	}
	return l
}

// writeDocsLedger writes the ledger: dir 0700, file 0600, by a random temp
// file and a rename through root.
func writeDocsLedger(root *os.Root, name string, l docsLedger) error {
	if st, err := root.Lstat(docsLedgerDir); errors.Is(err, fs.ErrNotExist) {
		if err := root.Mkdir(docsLedgerDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if err := root.Chmod(docsLedgerDir, 0o700); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", docsLedgerDir)
	}
	l.Version = 1
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	f, tmp, err := createTemp(root, docsLedgerDir)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Chmod(tmp, 0o600); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

// docCand is a box doc this run decides about.
type docCand struct {
	rel  string
	size int64
	key  statKey
	sum  string
	prev string // the state it was in before, when it is looked at again with the same content
}

// docsRun is the state of one DocsHome call.
type docsRun struct {
	r         DocsRequest
	ctx       context.Context
	src, dst  *os.Root
	clone     string // the resolved clone dir: the ledger's clone_dir and reported key
	base      string // its base name, for another clone's copy
	led       docsLedger
	seen      map[string]docsSeen // led.Reported[clone]
	stamp     string              // homeStamp now
	stampOld  bool                // the not-ignored answers were given under another stamp
	dirty     bool
	m         *merger
	rules     *hostRules
	tracked   *trackedDocs // the doc-like paths git tracks in clone_of, loaded at first need
	trackErr  error
	res       DocsResult
	copiedLen int64

	// the walk
	deadline time.Time
	visited  int
	cut      bool
	last     string          // the last doc path the walk reached
	met      map[string]bool // every doc path the walk reached
	pending  []docCand
}

func appendShown(list []string, p string) []string {
	if len(list) < docsPathsShown {
		list = append(list, Sanitize(p))
	}
	return list
}

// settle records what c was found to be and counts it, once per content: a
// doc looked at again with the same content counts only when its state changed.
func (d *docsRun) settle(c docCand, state, dest string) {
	s := docsSeen{SHA: c.sum, statKey: c.key, State: state}
	switch state {
	case seenCopied, seenKept, seenSame:
		s.Dest = dest
		s.DestKey = destKey(d.dst, dest)
	}
	if old, ok := d.seen[c.rel]; !ok || old != s {
		d.seen[c.rel] = s
		d.dirty = true
	}
	count := c.prev == "" || c.prev != state
	switch state {
	case seenCopied:
		d.res.Copied++
		d.res.Paths = appendShown(d.res.Paths, dest)
		d.led.Files[dest] = docsLedgerFile{SHA: c.sum, CloneDir: d.clone}
	case seenHostLoaded:
		if count {
			d.res.HostLoaded++
			if d.res.HostLoadedWhere == "" {
				d.res.HostLoadedWhere = Sanitize(where(c.rel))
			}
		}
	case seenNotIgnored:
		if count {
			d.res.NotIgnored++
		}
	case seenKept:
		if count {
			d.res.Kept++
			d.res.KeptPaths = appendShown(d.res.KeptPaths, dest)
		}
	}
}

func (d *docsRun) stop() bool {
	if d.cut || d.visited >= docsWalkEntries || docsNow().After(d.deadline) || d.ctx.Err() != nil {
		d.cut = true
	}
	return d.cut
}

// walk visits the docs of the dir rel whose paths lie after lo and at or
// before hi in walk order ("" = no bound), sorted, never entering a link, a
// skipped dir, a dir holding CACHEDIR.TAG, a share or a dot dir the guard does
// not deny.
func (d *docsRun) walk(rel, lo, hi string) {
	if d.stop() {
		return
	}
	ents, more, ok := boxread.ReadDirIn(d.src, rel, docsWalkEntries-d.visited)
	if !ok {
		return
	}
	d.visited += len(ents)
	if more {
		d.cut = true // the rest of this dir would be skipped: resume here next run
	}
	for _, e := range ents {
		if e.Name == "CACHEDIR.TAG" {
			return
		}
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name < ents[j].Name })
	for _, e := range ents {
		if d.stop() {
			return
		}
		if hasControl(e.Name) {
			continue
		}
		child := e.Name
		if rel != "." {
			child = rel + "/" + e.Name
		}
		if underShare(child, d.r.Shares) {
			continue
		}
		switch {
		case e.Mode == fs.ModeDir:
			if skipDocsDir(e.Name) || (strings.HasPrefix(e.Name, ".") && !dotDirWanted(child)) {
				continue
			}
			if lo != "" && cmpPath(child, lo) < 0 && !pathAbove(child, lo) {
				continue // all of it lies before lo
			}
			if hi != "" && cmpPath(child, hi) > 0 {
				continue // all of it lies after hi
			}
			d.walk(child, lo, hi)
		case e.Mode == 0: // a regular file, as lstat saw it
			if (lo != "" && cmpPath(child, lo) <= 0) || (hi != "" && cmpPath(child, hi) > 0) {
				continue
			}
			if e.Size <= docsFileMax && (docLike(e.Name) || agentInstructionName(e.Name)) {
				d.visit(child)
			}
		}
	}
}

// visit decides whether the doc rel needs a decision this run: new or changed
// content, or the same content whose home side changed. It reads the doc only
// when its stat key changed.
func (d *docsRun) visit(rel string) {
	d.last = rel
	d.met[rel] = true
	// A tracked doc travels by commits: it is never read, never copied and
	// gets no ledger entry, so a big repo's docs cost nothing per run.
	if d.isTracked(rel) {
		if _, ok := d.seen[rel]; ok {
			delete(d.seen, rel)
			d.dirty = true
		}
		return
	}
	if d.trackErr != nil {
		return
	}
	fi, err := d.src.Lstat(rel)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > docsFileMax {
		return
	}
	c := docCand{rel: rel, size: fi.Size(), key: keyOf(fi)}
	s, has := d.seen[rel]
	if has && s.statKey == c.key {
		c.sum = s.SHA
	} else {
		sum, ok := hashIn(d.src, rel, docsFileMax)
		if !ok {
			return
		}
		c.sum = sum
		if has && s.SHA == sum { // touched, not changed
			s.statKey = c.key
			d.seen[rel] = s
			d.dirty = true
		}
	}
	if has && s.SHA == c.sum {
		if d.homeChanged(s, rel) {
			c.prev = s.State
			d.pending = append(d.pending, c)
		}
		return
	}
	if f, ok := d.led.Files[rel]; ok && f.SHA == c.sum {
		d.seen[rel] = docsSeen{SHA: c.sum, statKey: c.key, State: seenHome}
		d.dirty = true
		return
	}
	d.pending = append(d.pending, c)
}

// homeChanged reports whether the home side of a doc whose content is
// unchanged moved since its state was decided: no git call.
func (d *docsRun) homeChanged(s docsSeen, rel string) bool {
	switch s.State {
	case seenKept, seenSame:
		return destKey(d.dst, s.Dest) != s.DestKey
	case seenRefused:
		return destDirsOK(d.dst, path.Dir(rel))
	case seenNotIgnored, seenUnanswered:
		return d.stampOld
	case seenTracked:
		return true // an entry of an older ledger, of a doc no longer tracked: decide it again
	}
	return false
}

// hashIn is the sha256 of the regular file rel under root, read with no link
// followed, at most max bytes; ok is false for anything else.
func hashIn(root *os.Root, rel string, max int64) (string, bool) {
	if hookDocRead != nil {
		hookDocRead(rel)
	}
	f, fi, ok := boxread.OpenIn(root, rel)
	if !ok {
		return "", false
	}
	defer f.Close()
	if fi.Size() > max {
		return "", false
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, max+1))
	if err != nil || n > max {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// DocsHome copies the docs a box wrote in gitignored paths of its clone to
// the same paths of clone_of (#316). See DocsRequest and DocsResult. It never
// runs git in the clone, never replaces a file the host wrote and never copies
// a file host tools load or run by themselves (spec D).
func DocsHome(ctx context.Context, g Git, r DocsRequest) (res DocsResult) {
	if r.Of == "" || r.Dir == "" || r.DataDir == "" || !filepath.IsAbs(r.Of) || !filepath.IsAbs(r.Dir) {
		return res
	}
	if r.Budget <= 0 {
		r.Budget = docsWalkBudget
	}
	defer func() {
		if p := recover(); p != nil {
			log.Printf("clone: bringing docs home from %s stopped with an internal error: %v", r.Dir, p)
			res = DocsResult{Error: "bringing docs home stopped with an internal error"}
		}
	}()
	d := &docsRun{r: r, ctx: ctx, clone: resolvedDir(r.Dir), met: map[string]bool{}}
	d.m = &merger{ctx: ctx, g: g, of: r.Of, toolDirs: r.ToolDirs, toolDirsErr: r.ToolDirsErr}
	d.base = filepath.Base(d.clone)
	if hasControl(d.base) || d.base == "" || d.base == "." || d.base == "/" {
		d.base = "box"
	}
	of := resolvedDir(r.Of)

	data, err := os.OpenRoot(r.DataDir)
	if err != nil {
		return DocsResult{Error: Sanitize(err.Error())}
	}
	defer data.Close()
	name := docsLedgerName(of)
	mu, _ := docsLedgerLocks.LoadOrStore(filepath.Join(r.DataDir, name), &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()

	if d.src, err = os.OpenRoot(r.Dir); err != nil {
		return res // no clone dir: nothing to bring home
	}
	defer d.src.Close()
	if d.dst, err = os.OpenRoot(r.Of); err != nil {
		return DocsResult{Error: Sanitize(err.Error())}
	}
	defer d.dst.Close()

	d.led = readDocsLedger(data, name, of)
	if d.seen = d.led.Reported[d.clone]; d.seen == nil {
		d.seen = map[string]docsSeen{}
		d.led.Reported[d.clone] = d.seen
	}
	d.stamp = homeStamp(d.dst)
	d.stampOld = d.led.HomeStamp[d.clone] != d.stamp

	// From where the last cut run stopped to the end, then from the start to
	// there: every doc is reached in turn, however often runs are cut.
	d.deadline = docsNow().Add(r.Budget)
	cursor := d.led.Cursor[d.clone]
	d.walk(".", cursor, "")
	if cursor != "" && !d.cut {
		d.walk(".", "", cursor)
	}
	if d.trackErr != nil {
		return DocsResult{Error: Sanitize("cannot list the files tracked at home: " + d.trackErr.Error())}
	}
	complete := !d.cut
	if complete {
		if _, ok := d.led.Cursor[d.clone]; ok {
			delete(d.led.Cursor, d.clone)
			d.dirty = true
		}
		for rel := range d.seen {
			if !d.met[rel] {
				delete(d.seen, rel) // gone from the clone
				d.dirty = true
			}
		}
	} else if d.last != "" && d.last != cursor {
		d.led.Cursor[d.clone] = d.last
		d.dirty = true
	}

	if len(d.pending) > 0 {
		if msg := d.process(); msg != "" {
			return DocsResult{Error: msg}
		}
	}
	// The answers are now those of this stamp, for every doc, once a whole walk saw them.
	if complete && d.stampOld {
		d.led.HomeStamp[d.clone] = d.stamp
		d.dirty = true
	}
	if d.dirty {
		for dir := range d.led.Reported {
			if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
				delete(d.led.Reported, dir) // a clone that is gone
				delete(d.led.Cursor, dir)
				delete(d.led.HomeStamp, dir)
			}
		}
		if err := writeDocsLedger(data, name, d.led); err != nil {
			d.res.Error = Sanitize("cannot write the docs ledger: " + err.Error())
		}
	}
	return d.res
}

// process filters the pending docs with git on clone_of and copies what is
// left. A non-empty return is the error of a step that failed before anything
// was written; the ledger is then left as it was. A failure of the alternate
// name step, which comes after the first copies, is d.res.Error instead, and
// the caller still saves the ledger. The docs of that step stay unsettled and
// are tried again next run.
func (d *docsRun) process() string {
	m := d.m
	rules, mres := m.hostRules(d.r.Home)
	if mres != nil {
		return Sanitize(mres.Detail)
	}
	if rules.tools.err != nil {
		return Sanitize(rules.tools.errWhat() + ": " + rules.tools.err.Error())
	}
	d.rules = rules
	// A dir of the destination that is a link or a file: git refuses every path
	// beyond a link ("beyond a symbolic link"), which would fail the whole run,
	// and nothing is written through one anyway.
	pending := d.reachable(d.pending, func(c docCand) {
		log.Printf("clone: doc %s not brought home: a folder on its path in the repository is a link or a file", Sanitize(c.rel))
		d.settle(c, seenRefused, "")
	})
	// The index may have moved since the walk: look again (no git call when it did not).
	if err := d.refreshTracked(); err != nil {
		return Sanitize("cannot list the files tracked at home: " + err.Error())
	}
	var rest []docCand
	for _, c := range pending {
		if d.isTracked(c.rel) {
			continue // tracked since the walk: the next run drops it
		}
		if d.hostLoaded(c.rel) {
			d.settle(c, seenHostLoaded, "")
			continue
		}
		if hasDotComponent(c.rel) {
			d.settle(c, seenDot, "")
			continue
		}
		rest = append(rest, c)
	}
	ignored, unanswered, err := d.ignored(m, relsOf(rest))
	if err != nil {
		return Sanitize("cannot check ignore rules: " + err.Error())
	}
	var alts []docCand
	for _, c := range rest {
		switch {
		case unanswered[c.rel]:
			log.Printf("clone: doc %s not brought home: git's ignore check did not answer for it", Sanitize(c.rel))
			d.settle(c, seenUnanswered, "")
		case !ignored[c.rel]:
			d.settle(c, seenNotIgnored, "")
		case d.full(c):
			// the rest go in the next run
		default:
			if d.copyOne(c, c.rel, true) {
				alts = append(alts, c)
			}
		}
	}
	if len(alts) > 0 {
		// The first pass may have written files: a failure now is the run's
		// Error, and the ledger is still saved for what was written.
		if msg := d.copyAlts(m, alts); msg != "" {
			d.res.Error = msg
		}
	}
	return ""
}

func relsOf(cs []docCand) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.rel
	}
	return out
}

// reachable is the docs whose destination dirs at home are real dirs (or not
// there yet); refuse gets each of the others.
func (d *docsRun) reachable(cs []docCand, refuse func(docCand)) []docCand {
	dirOK := map[string]bool{}
	var out []docCand
	for _, c := range cs {
		dir := path.Dir(c.rel)
		ok, known := dirOK[dir]
		if !known {
			ok = destDirsOK(d.dst, dir)
			dirOK[dir] = ok
		}
		if !ok {
			refuse(c)
			continue
		}
		out = append(out, c)
	}
	return out
}

// full reports whether this run copied its share (1,000 files or 64 MiB).
func (d *docsRun) full(c docCand) bool {
	return d.res.Copied >= docsCopyFiles || d.copiedLen+c.size > docsCopyBytes || d.ctx.Err() != nil
}

// copyAlts writes the docs whose path holds another clone's unedited copy
// under <stem>.<clone base><ext>, only where git at home says that name, too,
// is untracked and ignored; anywhere else the host's file is kept. A non-empty
// return is the error of its git checks, which come before it writes anything.
func (d *docsRun) copyAlts(m *merger, alts []docCand) string {
	kept := func(c docCand) { d.settle(c, seenKept, c.rel) }
	var cands []docCand
	altOf := map[string]string{}
	for _, c := range alts {
		other := altName(c.rel, d.base)
		if _, err := d.src.Lstat(other); err == nil || hasDotComponent(other) || d.hostLoaded(other) {
			kept(c) // the clone has its own file of that name, or the name is one host tools load
			continue
		}
		altOf[c.rel] = other
		cands = append(cands, c)
	}
	others := make([]string, len(cands))
	for i, c := range cands {
		others[i] = altOf[c.rel]
	}
	if err := d.refreshTracked(); err != nil {
		return Sanitize("cannot list the files tracked at home: " + err.Error())
	}
	ignored, _, err := d.ignored(m, others)
	if err != nil {
		return Sanitize("cannot check ignore rules: " + err.Error())
	}
	for _, c := range cands {
		other := altOf[c.rel]
		switch {
		case d.isTracked(other) || !ignored[other]:
			kept(c)
		case d.full(c):
		default:
			d.copyOne(c, other, false)
		}
	}
	return ""
}

// hostLoaded reports whether rel is counted as a file host tools load: an
// agent instruction name, a path the merge guard denies, or one of a program
// folder of the Library.
func (d *docsRun) hostLoaded(rel string) bool {
	if agentInstructionName(path.Base(rel)) {
		return true
	}
	_, denied := d.rules.stageOne(rel, false)
	return denied || d.rules.tools.denied(d.rules.fold(rel))
}

// where names a refused path in the end-state line: the file name of an agent
// instruction file (refused by its name), else the top dir with a trailing
// "/", or the name of a file at the top.
func where(rel string) string {
	if base := path.Base(rel); agentInstructionName(base) {
		return base
	}
	if top, _, ok := strings.Cut(rel, "/"); ok {
		return top + "/"
	}
	return rel
}

// trackedDocs is the set (case folded) of the doc-like paths git tracks in
// clone_of, and the stamp of the index it was listed under.
type trackedDocs struct {
	stamp string
	set   map[string]bool
}

// docsTrackedCache keeps the last listing per clone_of (resolved path): an
// index that did not move since is not listed again, so a run on an unchanged
// repo runs no git at all.
var docsTrackedCache sync.Map // of -> *trackedDocs

// indexStamp keys clone_of's .git/index: its size, mtime and inode, and its
// trailing checksum (the last 32 bytes hold the SHA-1 trailer of 20 bytes, or
// the SHA-256 one), so an index rewritten in place within one mtime tick at
// the same size still gets a new key. It is read with no link followed; ""
// when it cannot be (missing, a link, not a regular file, behind a .git file):
// then the listing is never reused.
func indexStamp(root *os.Root) string {
	f, fi, ok := boxread.OpenIn(root, ".git/index")
	if !ok {
		return ""
	}
	defer f.Close()
	k := keyOf(fi)
	tail := make([]byte, min(k.Size, 32))
	if _, err := f.ReadAt(tail, k.Size-int64(len(tail))); err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d:%x", k.Size, k.MtimeNs, k.Ino, tail)
}

// isTracked reports whether git tracks rel in clone_of, listing the index at
// the first call. A listing that fails stops the walk (d.trackErr).
func (d *docsRun) isTracked(rel string) bool {
	if d.tracked == nil && d.trackErr == nil {
		if err := d.refreshTracked(); err != nil {
			d.trackErr, d.cut = err, true
		}
	}
	return d.tracked != nil && d.tracked.set[foldKey(rel)]
}

// refreshTracked makes d.tracked the listing of the index as it is now: the
// cached one when the index stamp did not change, else one new ls-files.
func (d *docsRun) refreshTracked() error {
	of := resolvedDir(d.r.Of)
	stamp := indexStamp(d.dst) // taken before the listing: a change during it lists again next time
	if d.tracked != nil && stamp != "" && d.tracked.stamp == stamp {
		return nil
	}
	if v, ok := docsTrackedCache.Load(of); ok && stamp != "" && v.(*trackedDocs).stamp == stamp {
		d.tracked = v.(*trackedDocs)
		return nil
	}
	set, err := d.listTracked()
	if err != nil {
		return err
	}
	d.tracked = &trackedDocs{stamp: stamp, set: set}
	if stamp != "" {
		docsTrackedCache.Store(of, d.tracked)
	} else {
		docsTrackedCache.Delete(of)
	}
	return nil
}

// listTracked is one `git ls-files -z` of the whole index of clone_of, kept to
// the doc-like names a run can ask about (case folded). Streamed when the git
// can, so a big index is never held whole.
func (d *docsRun) listTracked() (map[string]bool, error) {
	set := map[string]bool{}
	add := func(p []byte) {
		if base := path.Base(string(p)); docLike(base) || agentInstructionName(base) {
			set[foldKey(string(p))] = true
		}
	}
	m := d.m
	if sg, ok := m.g.(StreamGit); ok {
		var bad error
		split := &nulSplitter{max: maxRawToken, fn: func(tok []byte, over bool) error {
			if over {
				bad = errors.New("an entry of the file list is too long")
				return bad
			}
			add(tok)
			return nil
		}}
		err := sg.Stream(m.ctx, m.of, m.env(), nil, split, hardened("ls-files", "-z")...)
		switch {
		case bad != nil:
			return nil, bad
		case err != nil:
			return nil, err
		}
		if err := split.close(); err != nil {
			return nil, errors.New("the file list is cut short")
		}
		return set, nil
	}
	b, err := m.run(m.env(), "ls-files", "-z")
	if err != nil {
		return nil, err
	}
	for _, p := range bytes.Split(b, []byte{0}) {
		if len(p) > 0 {
			add(p)
		}
	}
	return set, nil
}

// ignored asks the host's ignore rules about rels in batches. A batch git
// answered with a path it was not given (on macOS, a name in another Unicode
// form) is left unanswered rather than failing the run.
func (d *docsRun) ignored(m *merger, rels []string) (hit, unanswered map[string]bool, err error) {
	hit, unanswered = map[string]bool{}, map[string]bool{}
	for i := 0; i < len(rels); i += docsListBatch {
		batch := rels[i:min(i+docsListBatch, len(rels))]
		got, err := m.ignored(batch, d.rules.gc, d.r.Home)
		if errors.Is(err, errIgnoreUnknownPath) {
			for _, p := range batch {
				unanswered[p] = true
			}
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		for _, p := range got {
			hit[p] = true
		}
	}
	return hit, unanswered, nil
}

// copyOne brings the ignored doc c home at dest and settles it. It reports
// true when dest holds another clone's unedited copy and alt is allowed: the
// caller then tries the alternate name.
func (d *docsRun) copyOne(c docCand, dest string, alt bool) (needAlt bool) {
	if hookDocRead != nil {
		hookDocRead(c.rel)
	}
	data := readRoot(d.src, c.rel, docsFileMax)
	if data == nil || memhome.SHA(data) != c.sum {
		return false // changed or gone since it was hashed: the next run sees it
	}
	outcome := d.place(dest, data, c.sum, alt)
	switch outcome {
	case placeCopied:
		d.copiedLen += int64(len(data))
		d.settle(c, seenCopied, dest)
	case placeKept:
		d.settle(c, seenKept, dest)
	case placeSame:
		d.settle(c, seenSame, dest)
	case placeRefused:
		d.settle(c, seenRefused, "")
	case placeNeedAlt:
		return true
	case placeFailed:
		// not recorded: the next run tries again
	}
	return false
}

type placeOutcome int

const (
	placeCopied  placeOutcome = iota
	placeSame                 // the destination already holds these bytes
	placeKept                 // the host's file stays
	placeRefused              // a destination dir is a link or not a dir
	placeFailed               // a write failed
	placeNeedAlt              // another clone's unedited copy is there
)

// place writes data at rel in clone_of when rel is free, or replaces it when
// it still holds CuliBox's own copy from this clone. Another clone's unedited
// copy is placeNeedAlt when alt is allowed, else the host's file is kept.
func (d *docsRun) place(rel string, data []byte, sum string, alt bool) placeOutcome {
	if err := ensureDocsDirs(d.dst, path.Dir(rel)); err != nil {
		log.Printf("clone: doc %s not brought home: %v", Sanitize(rel), err)
		return placeRefused
	}
	for try := 0; try < 2; try++ {
		exists, cur, err := destSHA(d.dst, rel)
		if err != nil {
			log.Printf("clone: doc %s not brought home: %v", Sanitize(rel), err)
			return placeFailed
		}
		if !exists {
			err := linkNew(d.dst, rel, data)
			if errors.Is(err, fs.ErrExist) {
				continue // another writer got there first: look again
			}
			if err != nil {
				log.Printf("clone: doc %s not brought home: %v", Sanitize(rel), err)
				return placeFailed
			}
			return placeCopied
		}
		if cur == sum {
			return placeSame
		}
		own, ok := d.led.Files[rel]
		if !ok || cur == "" || cur != own.SHA {
			return placeKept // the host wrote or edited it
		}
		if own.CloneDir == d.clone {
			done, err := replaceOwn(d.dst, rel, data, own.SHA)
			if err != nil {
				log.Printf("clone: doc %s not brought home: %v", Sanitize(rel), err)
				return placeFailed
			}
			if !done {
				return placeKept
			}
			return placeCopied
		}
		if alt {
			return placeNeedAlt
		}
		return placeKept
	}
	return placeKept
}

// altName is rel with "."+base inserted before its extension.
func altName(rel, base string) string {
	ext := path.Ext(rel)
	return strings.TrimSuffix(rel, ext) + "." + base + ext
}

// ensureDocsDirs makes every component of dir under root a real directory,
// creating missing ones 0755. A link or a non-directory is an error. On a
// case-insensitive disk Lstat finds a dir spelled another way, so no second
// spelling is made.
func ensureDocsDirs(root *os.Root, dir string) error {
	if dir == "." || dir == "" {
		return nil
	}
	cur := ""
	for _, part := range strings.Split(dir, "/") {
		cur = path.Join(cur, part)
		st, err := root.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			if err := root.Mkdir(cur, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			if st, err = root.Lstat(cur); err != nil {
				return err
			}
			if st.IsDir() {
				if err := root.Chmod(cur, 0o755); err != nil {
					return err
				}
			}
		} else if err != nil {
			return err
		}
		if !st.IsDir() {
			return fmt.Errorf("%s is a link or not a directory", cur)
		}
	}
	return nil
}

// destDirsOK reports whether every existing component of dir under root is a
// real directory (a missing one is made later).
func destDirsOK(root *os.Root, dir string) bool {
	if dir == "." || dir == "" {
		return true
	}
	cur := ""
	for _, part := range strings.Split(dir, "/") {
		cur = path.Join(cur, part)
		st, err := root.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return true
		}
		if err != nil || !st.IsDir() {
			return false
		}
	}
	return true
}

// destSHA reports whether rel exists under root and, when it is a regular file
// of at most docsFileMax, its sha256 ("" for anything else).
func destSHA(root *os.Root, rel string) (bool, string, error) {
	fi, err := root.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if !fi.Mode().IsRegular() {
		return true, "", nil
	}
	sum, _ := hashHome(root, rel)
	return true, sum, nil
}

// hashHome is the sha256 of a file at home (not a box read: no test hook).
func hashHome(root *os.Root, rel string) (string, bool) {
	f, fi, ok := boxread.OpenIn(root, rel)
	if !ok {
		return "", false
	}
	defer f.Close()
	if fi.Size() > docsFileMax {
		return "", false
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, docsFileMax+1))
	if err != nil || n > docsFileMax {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// docsTemp writes data to a new temp file .culibox-<rand>.tmp (O_EXCL, 0644)
// in dir under root and returns its path. Only that file is ever removed.
func docsTemp(root *os.Root, dir string, data []byte) (string, error) {
	for i := 0; i < 10; i++ {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return "", err
		}
		tmp := path.Join(dir, ".culibox-"+hex.EncodeToString(rnd[:])+".tmp")
		f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if err == nil {
			err = f.Chmod(0o644)
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = root.Remove(tmp)
			return "", err
		}
		return tmp, nil
	}
	return "", errors.New("no free temp name")
}

// hookBeforeDocWrite lets a test change the destination between the last
// check and the link of linkNew or the rename of replaceOwn.
var hookBeforeDocWrite func(rel string)

// linkNew writes data at rel, which must not exist: a temp file hard-linked to
// the name, never replacing anything (fs.ErrExist when rel appeared).
func linkNew(root *os.Root, rel string, data []byte) error {
	tmp, err := docsTemp(root, path.Dir(rel), data)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	if hookBeforeDocWrite != nil {
		hookBeforeDocWrite(rel)
	}
	return root.Link(tmp, rel)
}

// replaceOwn replaces rel with data only while it still holds wantSHA, the
// copy CuliBox wrote: checked again right before the rename.
func replaceOwn(root *os.Root, rel string, data []byte, wantSHA string) (bool, error) {
	tmp, err := docsTemp(root, path.Dir(rel), data)
	if err != nil {
		return false, err
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = root.Remove(tmp)
		}
	}()
	if hookBeforeDocWrite != nil {
		hookBeforeDocWrite(rel)
	}
	if exists, cur, err := destSHA(root, rel); err != nil {
		return false, err
	} else if !exists || cur != wantSHA {
		return false, nil
	}
	if err := root.Rename(tmp, rel); err != nil {
		return false, err
	}
	renamed = true
	return true, nil
}

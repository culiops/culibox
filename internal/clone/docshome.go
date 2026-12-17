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
}

// DocsResult is what one DocsHome run did. Every count is of what this run
// newly found: a file reported once is not reported again until its content
// changes. Paths and KeptPaths hold the first 5, sanitized.
type DocsResult struct {
	Copied     int // written to clone_of (new or an update of CuliBox's own copy)
	Kept       int // the host's file differs and was not CuliBox's: the box version stays in the clone
	NotIgnored int // untracked at home and not gitignored there: not copied
	HostLoaded int // a file host tools load or run by themselves: not copied
	Paths      []string
	KeptPaths  []string
	// HostLoadedWhere is the first refused path's top dir with a trailing "/"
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
	docsListBatch    = 200
	docsPathsShown   = 5
	docsLedgerDir    = "docs-home"
	docsLedgerMax    = 32 << 20
	docsLedgerKeyLen = 16
)

// docsExts are the document-like extensions, compared lowercase.
var docsExts = map[string]bool{".md": true, ".txt": true, ".html": true, ".pdf": true, ".png": true,
	".jpg": true, ".jpeg": true, ".svg": true, ".csv": true, ".json": true}

// docsSkipDirs are never entered: build output, caches, dependencies, git.
var docsSkipDirs = []string{".git", "node_modules", ".cache", "target", "dist", "build", "vendor",
	"__pycache__", ".venv", ".terraform"}

// agentInstructionNames are files agents load as instructions by name, in any letter case.
var agentInstructionNames = []string{"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", "GEMINI.md"}

func agentInstructionName(name string) bool {
	for _, n := range agentInstructionNames {
		if strings.EqualFold(name, n) {
			return true
		}
	}
	return strings.HasSuffix(strings.ToLower(name), ".mdc")
}

func docLike(name string) bool { return docsExts[strings.ToLower(path.Ext(name))] }

// hasDotComponent reports whether a component of rel starts with ".".
func hasDotComponent(rel string) bool {
	for _, c := range strings.Split(rel, "/") {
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
// Other dot dirs (.next/) hold nothing that is ever copied or counted by
// name alone worth the walk budget.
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

type docCand struct {
	rel  string
	size int64
	sum  string
}

// docsWalk lists the candidate docs of the clone: regular files, doc-like or
// an agent instruction name, at most docsFileMax, not under a share, with no
// control character in the path. It never enters a link, a skipped dir or a
// dir holding CACHEDIR.TAG. complete is false when a cap or the deadline cut it.
type docsWalk struct {
	root     *os.Root
	shares   []string
	deadline time.Time
	ctx      context.Context
	visited  int
	cut      bool
	cands    []docCand
}

func (w *docsWalk) stop() bool {
	if w.cut || w.visited >= docsWalkEntries || time.Now().After(w.deadline) || w.ctx.Err() != nil {
		w.cut = true
	}
	return w.cut
}

func (w *docsWalk) dir(rel string) {
	if w.stop() {
		return
	}
	ents, more, ok := boxread.ReadDirIn(w.root, rel, docsWalkEntries-w.visited)
	if !ok {
		return
	}
	w.visited += len(ents)
	if more {
		w.cut = true
	}
	for _, e := range ents {
		if e.Name == "CACHEDIR.TAG" {
			return
		}
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name < ents[j].Name })
	for _, e := range ents {
		if w.stop() {
			return
		}
		if hasControl(e.Name) {
			continue
		}
		child := e.Name
		if rel != "." {
			child = rel + "/" + e.Name
		}
		if underShare(child, w.shares) {
			continue
		}
		switch {
		case e.Mode == fs.ModeDir:
			if skipDocsDir(e.Name) || (strings.HasPrefix(e.Name, ".") && !dotDirWanted(child)) {
				continue
			}
			w.dir(child)
		case e.Mode == 0: // a regular file, as lstat saw it
			if e.Size <= docsFileMax && (docLike(e.Name) || agentInstructionName(e.Name)) {
				w.cands = append(w.cands, docCand{rel: child, size: e.Size})
			}
		}
	}
}

func skipDocsDir(name string) bool {
	for _, d := range docsSkipDirs {
		if strings.EqualFold(name, d) {
			return true
		}
	}
	return false
}

// hashIn is the sha256 of the regular file rel under root, read with no link
// followed, at most max bytes; ok is false for anything else.
func hashIn(root *os.Root, rel string, max int64) (string, bool) {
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

// docsLedger is the record of one clone_of: which files CuliBox wrote there
// (files, by destination path) and which box files each clone already had
// handled with their content (reported: refused, kept, not ignored, tracked,
// copied under another name), so the same content is never reported twice.
type docsLedger struct {
	Version  int                          `json:"version"`
	Of       string                       `json:"of"`
	Files    map[string]docsLedgerFile    `json:"files"`
	Reported map[string]map[string]string `json:"reported"`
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
				l.Files, l.Reported = got.Files, got.Reported
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		log.Printf("clone: docs ledger %s: %v; starting a new one", name, err)
	}
	if l.Files == nil {
		l.Files = map[string]docsLedgerFile{}
	}
	if l.Reported == nil {
		l.Reported = map[string]map[string]string{}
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

// docsRun is the state of one DocsHome call.
type docsRun struct {
	r         DocsRequest
	src, dst  *os.Root
	clone     string // the resolved clone dir: the ledger's clone_dir and reported key
	base      string // its base name, for another clone's copy
	led       docsLedger
	dirty     bool
	rules     *hostRules
	inClone   map[string]bool // every candidate path of the walk
	res       DocsResult
	copiedLen int64
}

func (d *docsRun) report(rel, sum string) {
	m := d.led.Reported[d.clone]
	if m == nil {
		m = map[string]string{}
		d.led.Reported[d.clone] = m
	}
	if m[rel] != sum {
		m[rel] = sum
		d.dirty = true
	}
}

func appendShown(list []string, p string) []string {
	if len(list) < docsPathsShown {
		list = append(list, Sanitize(p))
	}
	return list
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
	d := &docsRun{r: r, clone: resolvedDir(r.Dir)}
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
	w := &docsWalk{root: d.src, shares: r.Shares, deadline: time.Now().Add(r.Budget), ctx: ctx}
	w.dir(".")
	d.inClone = make(map[string]bool, len(w.cands))
	var hashed []docCand
	for _, c := range w.cands {
		d.inClone[c.rel] = true
	}
	complete := !w.cut
	for _, c := range w.cands {
		if time.Now().After(w.deadline) || ctx.Err() != nil {
			complete = false
			break
		}
		sum, ok := hashIn(d.src, c.rel, docsFileMax)
		if !ok {
			continue
		}
		c.sum = sum
		hashed = append(hashed, c)
	}

	d.led = readDocsLedger(data, name, of)
	var pending []docCand
	seen := d.led.Reported[d.clone]
	for _, c := range hashed {
		if f, ok := d.led.Files[c.rel]; ok && f.SHA == c.sum {
			continue // CuliBox already wrote this content here
		}
		if seen != nil && seen[c.rel] == c.sum {
			continue // handled before with this content
		}
		pending = append(pending, c)
	}
	if complete && seen != nil {
		for rel := range seen {
			if !d.inClone[rel] {
				delete(seen, rel) // gone from the clone
				d.dirty = true
			}
		}
	}
	if len(pending) > 0 {
		if msg := d.process(ctx, g, pending); msg != "" {
			return DocsResult{Error: msg}
		}
	}
	if d.dirty {
		for dir := range d.led.Reported {
			if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
				delete(d.led.Reported, dir) // a clone that is gone
			}
		}
		if err := writeDocsLedger(data, name, d.led); err != nil {
			d.res.Error = Sanitize("cannot write the docs ledger: " + err.Error())
		}
	}
	return d.res
}

// process filters the pending candidates with git on clone_of and copies what
// is left. A non-empty return is the error of a step that failed before
// anything was written; the ledger is then left as it was.
func (d *docsRun) process(ctx context.Context, g Git, pending []docCand) string {
	m := &merger{ctx: ctx, g: g, of: d.r.Of}
	rules, mres := m.hostRules(d.r.Home)
	if mres != nil {
		return Sanitize(mres.Detail)
	}
	d.rules = rules
	var err error
	if d.dst, err = os.OpenRoot(d.r.Of); err != nil {
		return Sanitize(err.Error())
	}
	defer d.dst.Close()
	// A dir of the destination that is a link or a file: git refuses every path
	// beyond a link ("beyond a symbolic link"), which would fail the whole run,
	// and nothing is written through one anyway.
	dirOK := map[string]bool{}
	reachable := pending[:0:0]
	for _, c := range pending {
		dir := path.Dir(c.rel)
		ok, seen := dirOK[dir]
		if !seen {
			ok = destDirsOK(d.dst, dir)
			dirOK[dir] = ok
		}
		if !ok {
			log.Printf("clone: doc %s not brought home: a folder on its path in the repository is a link or a file", Sanitize(c.rel))
			d.report(c.rel, c.sum)
			continue
		}
		reachable = append(reachable, c)
	}
	pending = reachable
	tracked, err := d.tracked(m, pending)
	if err != nil {
		return Sanitize("cannot list the files tracked at home: " + err.Error())
	}
	var rest []docCand
	for _, c := range pending {
		if tracked[foldKey(c.rel)] {
			d.report(c.rel, c.sum) // travels by commits
			continue
		}
		if counted := d.hostLoaded(c.rel); counted || hasDotComponent(c.rel) {
			d.report(c.rel, c.sum)
			if counted {
				d.res.HostLoaded++
				if d.res.HostLoadedWhere == "" {
					d.res.HostLoadedWhere = Sanitize(where(c.rel))
				}
			}
			continue
		}
		rest = append(rest, c)
	}
	paths := make([]string, len(rest))
	for i, c := range rest {
		paths[i] = c.rel
	}
	hits, err := m.ignored(paths, rules.gc, d.r.Home)
	if err != nil {
		return Sanitize("cannot check ignore rules: " + err.Error())
	}
	ignored := make(map[string]bool, len(hits))
	for _, p := range hits {
		ignored[p] = true
	}
	var copyList []docCand
	for _, c := range rest {
		if !ignored[c.rel] {
			d.res.NotIgnored++
			d.report(c.rel, c.sum)
			continue
		}
		copyList = append(copyList, c)
	}
	for _, c := range copyList {
		if d.res.Copied >= docsCopyFiles || d.copiedLen+c.size > docsCopyBytes || ctx.Err() != nil {
			break // the rest go in the next run
		}
		d.copyOne(c)
	}
	return ""
}

// hostLoaded reports whether rel is counted as a file host tools load: an
// agent instruction name, or a path the merge guard denies.
func (d *docsRun) hostLoaded(rel string) bool {
	if agentInstructionName(path.Base(rel)) {
		return true
	}
	_, denied := d.rules.stageOne(rel, false)
	return denied
}

// where is rel's top dir with a trailing "/", or its name at the top.
func where(rel string) string {
	if top, _, ok := strings.Cut(rel, "/"); ok {
		return top + "/"
	}
	return rel
}

// tracked is the set (case folded) of the candidates git tracks in clone_of,
// asked with literal pathspecs in batches.
func (d *docsRun) tracked(m *merger, cands []docCand) (map[string]bool, error) {
	out := map[string]bool{}
	for i := 0; i < len(cands); i += docsListBatch {
		args := []string{"ls-files", "-z", "--"}
		for _, c := range cands[i:min(i+docsListBatch, len(cands))] {
			args = append(args, ":(literal)"+c.rel)
		}
		b, err := m.run(m.env(), args...)
		if err != nil {
			return nil, err
		}
		for _, p := range bytes.Split(b, []byte{0}) {
			if len(p) > 0 {
				out[foldKey(string(p))] = true
			}
		}
	}
	return out, nil
}

// copyOne brings one ignored candidate home and records the outcome.
func (d *docsRun) copyOne(c docCand) {
	data := readRoot(d.src, c.rel, docsFileMax)
	if data == nil || memhome.SHA(data) != c.sum {
		return // changed or gone since it was hashed: the next run sees it
	}
	dest, outcome := d.place(c.rel, data, c.sum, true)
	switch outcome {
	case placeCopied:
		d.res.Copied++
		d.copiedLen += int64(len(data))
		d.res.Paths = appendShown(d.res.Paths, dest)
		d.led.Files[dest] = docsLedgerFile{SHA: c.sum, CloneDir: d.clone}
		d.dirty = true
		if dest != c.rel {
			d.report(c.rel, c.sum)
		}
	case placeKept:
		d.res.Kept++
		d.res.KeptPaths = appendShown(d.res.KeptPaths, dest)
		d.report(c.rel, c.sum)
	case placeSame, placeRefused:
		d.report(c.rel, c.sum)
	case placeFailed:
		// not recorded: the next run tries again
	}
}

type placeOutcome int

const (
	placeCopied  placeOutcome = iota
	placeSame                 // the destination already holds these bytes
	placeKept                 // the host's file stays
	placeRefused              // a destination dir is a link or not a dir
	placeFailed               // a write failed
)

// place writes data at rel in clone_of when rel is free, or replaces it when
// it still holds CuliBox's own copy from this clone. A copy another clone
// wrote, unedited, sends this clone's version to <stem>.<clone base><ext>
// (alt is false there: no third name).
func (d *docsRun) place(rel string, data []byte, sum string, alt bool) (string, placeOutcome) {
	if err := ensureDocsDirs(d.dst, path.Dir(rel)); err != nil {
		log.Printf("clone: doc %s not brought home: %v", Sanitize(rel), err)
		return rel, placeRefused
	}
	for try := 0; try < 2; try++ {
		exists, cur, err := destSHA(d.dst, rel)
		if err != nil {
			log.Printf("clone: doc %s not brought home: %v", Sanitize(rel), err)
			return rel, placeFailed
		}
		if !exists {
			err := linkNew(d.dst, rel, data)
			if errors.Is(err, fs.ErrExist) {
				continue // another writer got there first: look again
			}
			if err != nil {
				log.Printf("clone: doc %s not brought home: %v", Sanitize(rel), err)
				return rel, placeFailed
			}
			return rel, placeCopied
		}
		if cur == sum {
			return rel, placeSame
		}
		own, ok := d.led.Files[rel]
		if !ok || cur == "" || cur != own.SHA {
			return rel, placeKept // the host wrote or edited it
		}
		if own.CloneDir == d.clone {
			done, err := replaceOwn(d.dst, rel, data, own.SHA)
			if err != nil {
				log.Printf("clone: doc %s not brought home: %v", Sanitize(rel), err)
				return rel, placeFailed
			}
			if !done {
				return rel, placeKept
			}
			return rel, placeCopied
		}
		if !alt {
			return rel, placeKept
		}
		other := altName(rel, d.base)
		if d.inClone[other] || hasDotComponent(other) || d.hostLoaded(other) {
			return rel, placeKept
		}
		return d.place(other, data, sum, false)
	}
	return rel, placeKept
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
	sum, _ := hashIn(root, rel, docsFileMax)
	return true, sum, nil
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

package desk

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// ErrGuides: guides/ cannot be made a real folder (or cannot be opened), so a
// Desk spawn is refused. It is not a marker problem: Repair does not help.
var ErrGuides = errors.New("Desk's guides folder cannot be used")

// GuidesDir is the folder inside Desk that CuliBox owns and keeps current.
const GuidesDir = "guides"

const (
	aboutName    = "ABOUT.md"
	manifestName = ".culibox-guides"
	tmpPrefix    = ".culibox-tmp-"
)

// guidesSource is where the guides come from and the build they belong to.
// The source never changes once SetGuides set it, so its plan (the bytes and
// each file's sha256) is built once and reused by every Prepare.
type guidesSource struct {
	fsys    fs.FS
	version string
	commit  string

	mu     sync.Mutex
	cached *plan // nil until a plan was built without error
}

// SetGuides says where the user guides come from (the embedded docs; fsys has
// README.md, docs/<NAME>.md and docs/images/<file>) and which build they belong
// to. A dev build has an empty version. Call it before Create or Prepare; with
// none set, Prepare still makes an empty guides/ that says so.
func (d *Desk) SetGuides(fsys fs.FS, version, commit string) {
	d.gmu.Lock()
	defer d.gmu.Unlock()
	d.guides = &guidesSource{fsys: fsys, version: version, commit: commit}
}

func (d *Desk) guidesSource() *guidesSource {
	d.gmu.Lock()
	defer d.gmu.Unlock()
	return d.guides
}

// label is the build as a person reads it: the version, or dev (<commit>).
func (g *guidesSource) label() string {
	if g.version != "" {
		return g.version
	}
	if g.commit != "" {
		return "dev (" + g.commit + ")"
	}
	return "dev"
}

type guideFile struct {
	rel  string // slash path inside guides/
	data []byte
	sum  string // hex sha256 of data
}

// files reads the guides set from the source: README.md, docs/*.md (top level)
// and docs/images/* (files), nothing else. A missing folder is an empty one.
func (g *guidesSource) files() ([]guideFile, error) {
	var out []guideFile
	add := func(rel string) error {
		b, err := fs.ReadFile(g.fsys, rel)
		if err != nil {
			return err
		}
		out = append(out, newGuideFile(rel, b))
		return nil
	}
	if b, err := fs.Stat(g.fsys, "README.md"); err == nil && b.Mode().IsRegular() {
		if err := add("README.md"); err != nil {
			return nil, err
		}
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, dir := range []struct {
		name string
		keep func(string) bool
	}{
		{"docs", func(n string) bool { return strings.HasSuffix(n, ".md") }},
		{"docs/images", func(string) bool { return true }},
	} {
		ents, err := fs.ReadDir(g.fsys, dir.name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			if !e.Type().IsRegular() || !dir.keep(e.Name()) || strings.HasPrefix(e.Name(), tmpPrefix) {
				continue
			}
			if err := add(path.Join(dir.name, e.Name())); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

type manifest struct {
	Version string            `json:"version"`
	Commit  string            `json:"commit"`
	Files   map[string]string `json:"files"`
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

const aboutRule = "CuliBox replaces this folder on every update and every Desk session; edits here are lost. Put your notes outside `guides/`."

// about is ABOUT.md, one paragraph: the build as "<version> (<commit>)", or
// "dev (<commit>)" for a dev build.
func (g *guidesSource) about() string {
	build := g.label()
	if g.version != "" && g.commit != "" {
		build += " (" + g.commit + ")"
	}
	return "Managed by CuliBox " + build + ". " + aboutRule + "\n"
}

const aboutUnavailable = "Managed by CuliBox. " + aboutRule + " The user guides are not available in this build of CuliBox.\n"

// plan is what guides/ must hold: every file's bytes, and the entries each
// folder may contain (files and the folders that lead to them).
type plan struct {
	files       []guideFile // the guides, then ABOUT.md; the manifest is last and separate
	manifest    []byte      // nil when there is no manifest
	manifestSum string      // hex sha256 of manifest
	want        map[string]map[string]bool
}

// plan is the source's plan, built on the first call and reused after (the
// caller only reads it). A failed build is not kept, so the next call tries
// again.
func (g *guidesSource) plan() (plan, error) {
	if g == nil {
		return buildPlan(nil)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cached != nil {
		return *g.cached, nil
	}
	p, err := buildPlan(g)
	if err == nil {
		g.cached = &p
	}
	return p, err
}

func newGuideFile(rel string, data []byte) guideFile {
	return guideFile{rel: rel, data: data, sum: sum(data)}
}

func buildPlan(g *guidesSource) (plan, error) {
	var p plan
	if g == nil || g.fsys == nil {
		p.files = []guideFile{newGuideFile(aboutName, []byte(aboutUnavailable))}
	} else {
		fl, err := g.files()
		if err != nil {
			return p, err
		}
		p.files = append(fl, newGuideFile(aboutName, []byte(g.about())))
		m := manifest{Version: g.label(), Commit: g.commit, Files: map[string]string{}}
		for _, f := range p.files {
			m.Files[f.rel] = f.sum
		}
		b, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return p, err
		}
		p.manifest = append(b, '\n')
		p.manifestSum = sum(p.manifest)
	}
	p.want = map[string]map[string]bool{}
	mark := func(rel string) {
		for rel != "." {
			dir, name := path.Split(rel)
			dir = path.Clean(dir)
			if p.want[dir] == nil {
				p.want[dir] = map[string]bool{}
			}
			p.want[dir][name] = true
			rel = dir
		}
	}
	for _, f := range p.files {
		mark(f.rel)
	}
	if p.manifest != nil {
		mark(manifestName)
	}
	return p, nil
}

// dirs is every folder p.want names, parents first.
func (p plan) dirs() []string {
	out := make([]string, 0, len(p.want))
	for d := range p.want {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		di, dj := strings.Count(out[i], "/"), strings.Count(out[j], "/")
		if out[i] == "." {
			di = -1
		}
		if out[j] == "." {
			dj = -1
		}
		if di != dj {
			return di < dj
		}
		return out[i] < out[j]
	})
	return out
}

// openGuides opens guides/ inside Desk's handle and requires that the handle
// and an Lstat of the name are the same real directory, as openDesk does for
// Desk itself: os.Root.OpenRoot follows a link that stays inside Desk.
func openGuides(dr *os.Root) (*os.Root, error) {
	gr, err := dr.OpenRoot(GuidesDir)
	if err != nil {
		return nil, err
	}
	hst, herr := gr.Stat(".")
	lst, lerr := dr.Lstat(GuidesDir)
	if herr != nil || lerr != nil || !lst.IsDir() || lst.Mode()&fs.ModeSymlink != 0 || !os.SameFile(hst, lst) {
		gr.Close()
		return nil, fmt.Errorf("%s changed while CuliBox was opening it", GuidesDir)
	}
	return gr, nil
}

// ensureGuidesDir makes guides/ a real directory inside Desk and returns a
// handle on it. A link or file there is removed (Remove through the root never
// follows a link) and the folder made. The error is the one case that refuses a
// Desk spawn.
func ensureGuidesDir(dr *os.Root, deskPath string) (*os.Root, error) {
	fail := func(cause error) error {
		return &deskError{kind: ErrGuides, cause: cause,
			msg: fmt.Sprintf("CuliBox cannot make %s a real folder (%v), so Desk cannot start. Remove or rename %s yourself and try again.",
				filepath.Join(deskPath, GuidesDir), cause, filepath.Join(deskPath, GuidesDir))}
	}
	for try := 0; try < 2; try++ {
		st, err := dr.Lstat(GuidesDir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := dr.Mkdir(GuidesDir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return nil, fail(err)
			}
		case err != nil:
			return nil, fail(err)
		case !st.IsDir():
			if err := dr.Remove(GuidesDir); err != nil {
				return nil, fail(err)
			}
			continue
		}
		gr, err := openGuides(dr)
		if err == nil {
			return gr, nil
		}
		if try == 1 {
			return nil, fail(err)
		}
	}
	return nil, fail(errors.New("it keeps changing"))
}

// syncGuides brings guides/ to the plan through gr. It never stops at the first
// problem: it does what it can and returns the first error, and the manifest is
// written only when everything else was.
func syncGuides(gr *os.Root, p plan) error {
	var first error
	note := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	// Folders, parents first: a link or file in a folder's place is removed.
	// Extras go first, so a leftover temp name is gone before a write.
	okDir := map[string]bool{".": true}
	for _, dir := range p.dirs() {
		if dir != "." {
			if !okDir[path.Dir(dir)] {
				continue
			}
			st, err := gr.Lstat(dir)
			if err == nil && !st.IsDir() {
				if err = gr.Remove(dir); err != nil {
					note(err)
					continue
				}
				err = fs.ErrNotExist
			}
			if errors.Is(err, fs.ErrNotExist) {
				if err := gr.Mkdir(dir, 0o755); err != nil {
					note(err)
					continue
				}
			} else if err != nil {
				note(err)
				continue
			}
		}
		okDir[dir] = true
		names, err := readNames(gr, dir)
		if err != nil {
			note(err)
			continue
		}
		for _, n := range names {
			if !p.want[dir][n] {
				note(gr.RemoveAll(path.Join(dir, n)))
			}
		}
	}
	for _, f := range p.files {
		if okDir[path.Dir(f.rel)] {
			note(writeIfChanged(gr, f.rel, f.data, f.sum))
		}
	}
	if first == nil && p.manifest != nil {
		note(writeIfChanged(gr, manifestName, p.manifest, p.manifestSum))
	}
	return first
}

func readNames(gr *os.Root, dir string) ([]string, error) {
	h, err := gr.Open(dir)
	if err != nil {
		return nil, err
	}
	defer h.Close()
	return h.Readdirnames(-1)
}

// writeIfChanged makes rel hold data: nothing when a regular file already has
// those bytes (its sha256 is want, data's own, computed once per plan), else a temp file in the same folder renamed
// over it. Rename replaces a link without following it; a folder in the way is
// removed first.
func writeIfChanged(gr *os.Root, rel string, data []byte, want string) error {
	st, err := gr.Lstat(rel)
	switch {
	case err == nil && st.Mode().IsRegular():
		if st.Size() == int64(len(data)) && sameBytes(gr, rel, int64(len(data)), want) {
			return nil
		}
	case err == nil && st.IsDir():
		if err := gr.RemoveAll(rel); err != nil {
			return err
		}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	tmp := path.Join(path.Dir(rel), tmpPrefix+path.Base(rel))
	f, err := gr.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = gr.Remove(tmp)
		return werr
	}
	if err := gr.Rename(tmp, rel); err != nil {
		_ = gr.Remove(tmp)
		return err
	}
	return nil
}

// sameBytes: the file rel (at most size+1 bytes read) hashes to want.
func sameBytes(gr *os.Root, rel string, size int64, want string) bool {
	f, err := gr.Open(rel)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, size+1)); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == want
}

// GuidesVersion is the build that wrote the guides in the Desk folder at
// deskPath, from guides/.culibox-guides: the version, or dev (<commit>).
// It reads through handles and never follows a link.
func GuidesVersion(deskPath string) (string, bool) {
	dr, err := openDesk(deskPath)
	if err != nil {
		return "", false
	}
	defer dr.Close()
	gr, err := openGuides(dr)
	if err != nil {
		return "", false
	}
	defer gr.Close()
	st, err := gr.Lstat(manifestName)
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	f, err := gr.Open(manifestName)
	if err != nil {
		return "", false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return "", false
	}
	var m manifest
	if json.Unmarshal(b, &m) != nil || m.Version == "" {
		return "", false
	}
	return m.Version, true
}

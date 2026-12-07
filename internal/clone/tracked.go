package clone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/culiops/culibox/internal/config"
)

// TrackedShare is one clone_share entry that the repo's HEAD already tracks.
type TrackedShare struct {
	// Path is the clone_share entry as written.
	Path string `json:"path"`
	// Files is how many tracked paths of HEAD are at or under it.
	Files int `json:"files"`
}

// TrackedShares says which of shares (clean relative paths, as config.ParseShare
// leaves them) the HEAD of the repo of already tracks, and how many tracked
// files each holds. A tracked path is a copy the clone carries, and a read-only
// share over it is not what the user expects. The result is in the order of
// shares; an entry that matches no tracked path is left out. A repo with no
// commit, or no shares, gives nil.
//
// An entry matches a tracked path that equals it or lies under it, by whole
// path components ("doc" does not match "docs/x"). fold compares both sides
// lower-cased, for a copy location whose file system folds case. git runs as in
// treeBytes: hardened, with the clean environment, and the listing is read as
// it streams (-z: no quoting of odd names, no glob).
//
// dir is the copy (clone's default_cwd). HEAD is what the copy holds only when
// it is made: later starts move the copy's base branch only by fast-forward,
// and a box branch not at all. So once dir exists, a share is named only when
// the copy also holds every file the host share shows (copyHolds reads it as
// it reads the host: os.Root, no git). A missing dir is a copy not made yet.
func TrackedShares(ctx context.Context, g Git, of, dir string, shares []string, fold bool) ([]TrackedShare, error) {
	if len(shares) == 0 {
		return nil, nil
	}
	if _, err := g.Run(ctx, of, CleanEnv(), hardened("rev-parse", "--verify", "--quiet", "HEAD")...); err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return nil, nil // --quiet: exit 1 and no message is "no such commit"
		}
		return nil, fmt.Errorf("reading HEAD of %s: %w", of, err)
	}
	m := newShareMatcher(shares, fold)
	m.collect = true
	args := hardened("ls-tree", "-r", "-z", "--full-tree", "HEAD")
	if sg, ok := g.(StreamGit); ok {
		// A big repo lists more than Run's 16 MiB cap; the names are matched as
		// they come.
		if err := sg.Stream(ctx, of, CleanEnv(), nil, m, args...); err != nil {
			return nil, fmt.Errorf("listing HEAD of %s: %w", of, err)
		}
	} else {
		out, err := g.Run(ctx, of, CleanEnv(), args...)
		if err != nil {
			return nil, fmt.Errorf("listing HEAD of %s: %w", of, err)
		}
		m.Write(out)
	}
	m.flush()
	// A path a git filter processes (Git LFS, git-crypt, ...) is not what the copy
	// holds: the copy has the pointer or the encrypted blob, not the content, so a
	// share over it is how the box sees the content. The attributes are read by
	// git itself (nested .gitattributes, .git/info/attributes), as merge.go's
	// filtered does. Anything that cannot be checked is not named: the line is
	// advice, and must never be a false "the copy already has it".
	hit, ok := filteredPaths(ctx, g, of, m.paths)
	if !ok {
		return nil, nil
	}
	for _, p := range hit {
		m.block(p)
	}
	if m.dropped {
		// A record too long to read may be a file or a submodule of any share.
		return nil, nil
	}
	// HEAD tracking a share is not enough: a folder share may also hold files
	// the repo does not track (ignored, untracked), and a tracked file may hold
	// edits not committed. The copy lacks both, so the share is named only when
	// every file it shows on the host is HEAD's (copyHolds).
	root, err := os.OpenRoot(of)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", of, err)
	}
	defer root.Close()
	cp, err := openCopy(of, dir)
	if err != nil {
		return nil, err
	}
	if cp != nil {
		defer cp.Close()
		m.copy = cp
	}
	b := &verifyBudget{entries: maxVerifyEntries, bytes: maxVerifyBytes}
	var res []TrackedShare
	for i, n := range m.counts {
		if n > 0 && !m.blocked[i] && !m.unverified[i] && m.copyHolds(ctx, root, shares[i], b) {
			res = append(res, TrackedShare{Path: shares[i], Files: n})
		}
	}
	return res, nil
}

// maxFilterPaths and maxFilterPathBytes bound the paths fed to one check-attr: a share
// over more tracked files than this is not named, as it cannot be checked whole.
const (
	maxFilterPaths     = 20000
	maxFilterPathBytes = 4 << 20
)

// filteredPaths returns those of paths that have a filter attribute set to any
// value (the rule of merge.go's filtered). ok is false when the check cannot
// run or its answer is not whole.
func filteredPaths(ctx context.Context, g Git, of string, paths []string) (hit []string, ok bool) {
	if len(paths) == 0 {
		return nil, true
	}
	sg, isStdin := g.(StdinGit)
	if !isStdin {
		return nil, false
	}
	var in bytes.Buffer
	for _, p := range paths {
		in.WriteString(p)
		in.WriteByte(0)
	}
	out, err := sg.RunStdin(ctx, of, CleanEnv(), &in, hardened("check-attr", "-z", "--stdin", "filter")...)
	if err != nil || len(out) == 0 || out[len(out)-1] != 0 {
		return nil, false
	}
	toks := strings.Split(string(out[:len(out)-1]), "\x00")
	if len(toks) != 3*len(paths) {
		return nil, false
	}
	for i := 0; i < len(toks); i += 3 {
		if toks[i+1] != "filter" {
			return nil, false
		}
		if v := toks[i+2]; v != "unspecified" && v != "unset" {
			hit = append(hit, toks[i])
		}
	}
	return hit, true
}

// maxTrackedName bounds the unfinished record kept between writes; a record is
// well under it (a path is under PATH_MAX, 4096 on the platforms that matter,
// and the header is about 60 bytes), and a longer record is skipped whole rather
// than grown.
const maxTrackedName = 8 << 10

// shareMatcher reads the NUL-separated records of "ls-tree -r -z" written to it
// ("<mode> SP <type> SP <oid> TAB <path>") and counts, per share, the files at
// or under it. A gitlink (a submodule, mode 160000) is never a file; a share
// that is one or holds one is blocked, as the copy is made without submodules
// and lacks it.
type shareMatcher struct {
	shares     []string
	want       []string // shares, folded when fold
	counts     []int
	blocked    []bool // the share is, or holds, a gitlink or a filtered file
	unverified []bool // collect ran out of room before every file of it was kept
	fold       bool
	rest       []byte // the unfinished last record
	skip       bool   // the current record outgrew maxTrackedName: drop it
	dropped    bool   // a record was dropped as too long: the listing is not whole

	collect   bool     // keep the matched file paths for the filter check
	paths     []string // matched file paths, as written, once each
	pathBytes int
	// heads holds, by normalised path, HEAD's mode and blob id of each kept
	// path, for copyHolds. A path that two tracked names fold to is ambiguous.
	heads map[string]headEntry
	// copy is the copy's folder when it exists: copyHolds checks each file
	// there too.
	copy *os.Root
}

// headEntry is one tracked path's ls-tree mode and object id.
type headEntry struct {
	mode, oid string
	ambiguous bool
}

func newShareMatcher(shares []string, fold bool) *shareMatcher {
	m := &shareMatcher{
		shares: shares, fold: fold,
		want:       make([]string, len(shares)),
		counts:     make([]int, len(shares)),
		blocked:    make([]bool, len(shares)),
		unverified: make([]bool, len(shares)),
	}
	for i, s := range shares {
		m.want[i] = m.norm(s)
	}
	return m
}

func (m *shareMatcher) norm(s string) string {
	if m.fold {
		return strings.ToLower(s)
	}
	return s
}

func (m *shareMatcher) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, 0)
		if i < 0 {
			if !m.skip {
				if len(m.rest)+len(p) > maxTrackedName {
					m.skip, m.rest, m.dropped = true, nil, true
				} else {
					m.rest = append(m.rest, p...)
				}
			}
			break
		}
		rec := p[:i]
		switch {
		case m.skip:
			m.skip = false
		case len(m.rest)+i > maxTrackedName:
			// too long, whole or split across writes: dropped the same way
			m.dropped = true
		case len(m.rest) > 0:
			m.match(string(append(m.rest, rec...)))
		default:
			m.match(string(rec))
		}
		m.rest = nil
		p = p[i+1:]
	}
	return n, nil
}

func (m *shareMatcher) flush() {
	if len(m.rest) > 0 && !m.skip {
		m.match(string(m.rest))
	}
	m.rest, m.skip = nil, false
}

// shareUnder is whether path f (already normalised) is the share want or lies under it.
func shareUnder(f, want string) bool {
	return f == want || strings.HasPrefix(f, want+"/")
}

// match takes one ls-tree record.
func (m *shareMatcher) match(rec string) {
	tab := strings.IndexByte(rec, '\t')
	if tab < 0 {
		return
	}
	hdr, path := rec[:tab], rec[tab+1:]
	if path == "" {
		return
	}
	gitlink := false
	var head headEntry
	if f := strings.Fields(hdr); len(f) >= 2 {
		gitlink = f[0] == "160000" || f[1] == "commit"
		head.mode = f[0]
		if len(f) >= 3 {
			head.oid = f[2]
		}
	}
	f := m.norm(path)
	if gitlink {
		m.block(path)
		return
	}
	kept := false
	for i, s := range m.want {
		if !shareUnder(f, s) {
			continue
		}
		m.counts[i]++
		if !m.collect {
			continue
		}
		if len(m.paths) >= maxFilterPaths || m.pathBytes+len(path)+1 > maxFilterPathBytes {
			m.unverified[i] = true
			continue
		}
		if !kept {
			m.paths = append(m.paths, path)
			m.pathBytes += len(path) + 1
			m.keepHead(f, head)
			kept = true
		}
	}
}

// block marks every share that is path or holds it.
func (m *shareMatcher) block(path string) {
	f := m.norm(path)
	for i, s := range m.want {
		if shareUnder(f, s) {
			m.blocked[i] = true
		}
	}
}

// keepHead records HEAD's entry for the normalised path f.
func (m *shareMatcher) keepHead(f string, e headEntry) {
	if m.heads == nil {
		m.heads = map[string]headEntry{}
	}
	if _, seen := m.heads[f]; seen {
		e = headEntry{ambiguous: true}
	}
	m.heads[f] = e
}

// openCopy opens the copy dir for copyHolds; nil and no error when it does not
// exist yet. A box can write the copy, and another box may write above it, so
// it gets create.go's guards before it is read: no symlink in its parent chain
// (checkParents), and dir itself a real folder, not a symlink. The open never
// blocks on a FIFO swapped in (the trailing slash makes os.Root refuse a
// non-folder before it opens it), and what opened must be the folder Lstat'd,
// and not the repo itself (a copy that is the repo would name every share).
func openCopy(of, dir string) (*os.Root, error) {
	if err := checkParents(config.Clone{Dir: dir}); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading the copy %s: %w", dir, err)
	case st.Mode()&fs.ModeSymlink != 0 || !st.IsDir():
		return nil, fmt.Errorf("the copy %s is not a real folder", dir)
	}
	slash, err := os.OpenRoot("/")
	if err != nil {
		return nil, err
	}
	defer slash.Close()
	cp, err := slash.OpenRoot(strings.TrimPrefix(dir, "/") + "/")
	if err != nil {
		return nil, fmt.Errorf("opening the copy %s: %w", dir, err)
	}
	got, err := cp.Stat(".")
	ofSt, oerr := os.Stat(of)
	if err != nil || oerr != nil || !os.SameFile(got, st) || os.SameFile(got, ofSt) {
		cp.Close()
		return nil, fmt.Errorf("the copy %s changed while it was opened, or is the repo", dir)
	}
	return cp, nil
}

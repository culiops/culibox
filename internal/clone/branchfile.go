package clone

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/handback"
)

// What kind of thing a path of a box branch is at the branch's tip (#405).
const (
	FileText    = "text"    // a regular file git would diff as text
	FileBinary  = "binary"  // a regular file with NUL bytes (or that git's attributes call binary)
	FileSymlink = "symlink" // a link; Target is where it points
	FileGitlink = "gitlink" // a submodule pointer; Target is the commit it names
	FileDeleted = "deleted" // the path is not in the branch's tip
)

// MaxFileDiffBytes is how much of one file's diff ReadBranchFile returns. It is
// the cap of /api/git/diff (internal/gitview maxDiffBytes), so a file reads the
// same wherever it is opened.
const MaxFileDiffBytes = 2 << 20

const (
	fileReadTimeout = 20 * time.Second
	binarySniff     = 8000 // git's own look for a NUL (buffer_is_binary)
)

// ErrNotChanged says the branch does not change the path asked for.
var ErrNotChanged = errors.New("the branch does not change that path")

// BranchFile is what ReadBranchFile knows of one path of a box branch. Which
// fields mean something depends on Kind: a text file has Diff (and Truncated);
// binary, symlink and gitlink have Size/Mode/Target as below; deleted has none.
type BranchFile struct {
	Kind      string
	Diff      string // text: unified diff from the merge base to the tip, at most MaxFileDiffBytes
	Truncated bool   // text: the diff was cut at the cap
	Size      *int64 // blob size at the tip: binary, symlink
	Mode      string // git mode at the tip: 100644, 100755, 120000, 160000
	Exec      *bool  // binary: the executable bit
	SHA256    string // binary: of the blob's bytes; empty when the blob is over the hash cap
	Target    string // symlink: where it points (cut at 4 KiB); gitlink: the commit id
	Note      string // why a field is missing
}

// BoxBranchTip is the commit refs/heads/box/<name> points at in clone_of, or ""
// (and no error) when there is no such branch. name must pass ValidBranch.
func BoxBranchTip(ctx context.Context, g Git, of, name string) (string, error) {
	if err := ValidBranch(name); err != nil {
		return "", err
	}
	out, err := g.Run(ctx, of, CleanEnv(), hardened("rev-parse", "--verify", "--quiet", "--end-of-options",
		boxRefPrefix+name+"^{commit}")...)
	if err != nil {
		if code, ok := exitCode(err); ok && code == 1 { // --quiet: no such ref
			return "", nil
		}
		return "", boxBranchErr("rev-parse", err)
	}
	id := strings.TrimSpace(string(out))
	if !blobIDRE.MatchString(id) {
		return "", fmt.Errorf("rev-parse %s%s: unexpected output %q", boxRefPrefix, name, sanitize(id))
	}
	return id, nil
}

// ReadBranchFile opens one file of the changes of a box branch, read-only: base
// and tip are commit ids (the caller resolved them, so what it caches and what
// it shows are the same commits). path must be one the branch changes (the
// guard's own list of changed paths, any file, not only the host-run ones),
// else ErrNotChanged; it reaches git only then, as one literal pathspec after
// "--". Text comes back as the diff from the merge base of base and tip to tip,
// capped at MaxFileDiffBytes; anything else as metadata read from the tip's
// tree and blob, never rendered or run.
func ReadBranchFile(ctx context.Context, g Git, of, base, tip, path string) (bf BranchFile, err error) {
	defer func() {
		if p := recover(); p != nil {
			bf, err = BranchFile{}, fmt.Errorf("reading the file stopped with an internal error: %v", p)
		}
	}()
	if !blobIDRE.MatchString(base) || !blobIDRE.MatchString(tip) {
		return BranchFile{}, errors.New("read a branch file: base and tip must be commit ids")
	}
	ctx, cancel := context.WithTimeout(ctx, fileReadTimeout)
	defer cancel()
	m := &merger{ctx: ctx, g: g, of: of}
	fail := func(what string, err error) (BranchFile, error) {
		return BranchFile{}, fmt.Errorf("%s: %s", what, sanitize(err.Error()))
	}
	treeFrom := base
	if out, err := m.run(m.env(), "merge-base", base, tip); err == nil {
		if id := strings.TrimSpace(string(out)); blobIDRE.MatchString(id) {
			treeFrom = id
		}
	} else if code, ok := exitCode(err); !ok || code != 1 { // 1: no common ancestor
		return fail("cannot find where the branch started", err)
	}
	_, paths, res := m.rangeEntries(base, treeFrom, tip, true)
	if res != nil {
		return BranchFile{}, errors.New(res.Detail)
	}
	found := false
	for _, p := range paths {
		if p == path {
			found = true
			break
		}
	}
	if !found || path == "" {
		return BranchFile{}, ErrNotChanged
	}

	mode, objType, id, size, err := m.lsTree(tip, path)
	if err != nil {
		return fail("cannot read the branch's tree", err)
	}
	switch {
	case objType == "": // not in the tip (a file added then removed, or removed)
		return BranchFile{Kind: FileDeleted}, nil
	case objType == "commit" || mode == "160000":
		return BranchFile{Kind: FileGitlink, Mode: mode, Target: id}, nil
	case objType != "blob":
		return BranchFile{Kind: FileDeleted}, nil // a folder now: the file is gone
	case mode == "120000":
		head, err := m.blobHead(id, maxSymlinkBytes)
		if err != nil {
			return fail("cannot read the link", err)
		}
		return BranchFile{Kind: FileSymlink, Mode: mode, Size: &size, Target: sanitizeN(string(head), maxSymlinkBytes)}, nil
	}
	head, err := m.blobHead(id, binarySniff)
	if err != nil {
		return fail("cannot read the file", err)
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return m.binaryFile(id, mode, size)
	}
	diff, truncated, err := m.fileDiff(treeFrom, tip, path)
	if err != nil {
		return fail("cannot diff the file", err)
	}
	if strings.HasPrefix(diff, "diff --git ") && strings.Contains(diff, "\nBinary files ") && !truncated {
		return m.binaryFile(id, mode, size) // an attribute marks it binary
	}
	return BranchFile{Kind: FileText, Diff: diff, Truncated: truncated, Mode: mode}, nil
}

func (m *merger) binaryFile(id, mode string, size int64) (BranchFile, error) {
	exec := mode == "100755"
	bf := BranchFile{Kind: FileBinary, Mode: mode, Size: &size, Exec: &exec}
	if size > handback.DefaultHashPerFile {
		bf.Note = fmt.Sprintf("larger than %d MiB: not hashed", handback.DefaultHashPerFile>>20)
		return bf, nil
	}
	h := sha256.New()
	if err := m.streamBlob(id, h, handback.DefaultHashPerFile); err != nil {
		return BranchFile{}, fmt.Errorf("cannot hash the file: %s", sanitize(err.Error()))
	}
	bf.SHA256 = hex.EncodeToString(h.Sum(nil))
	return bf, nil
}

// lsTree is the entry of path at commit, or objType "" when there is none. The
// path is matched whole, so a pathspec that names a folder or a name's prefix
// never stands in for it.
func (m *merger) lsTree(commit, path string) (mode, objType, id string, size int64, err error) {
	out, err := m.run(m.env(), "ls-tree", "-z", "-l", "--full-tree", commit, "--", ":(literal)"+path)
	if err != nil {
		return "", "", "", 0, err
	}
	for _, rec := range bytes.Split(out, []byte{0}) {
		meta, name, ok := bytes.Cut(rec, []byte{'\t'})
		if !ok || string(name) != path {
			continue
		}
		f := strings.Fields(string(meta))
		if len(f) != 4 || !blobIDRE.MatchString(f[2]) {
			return "", "", "", 0, fmt.Errorf("ls-tree: unexpected entry %q", sanitizeN(string(meta), 120))
		}
		if f[3] != "-" {
			if size, err = strconv.ParseInt(f[3], 10, 64); err != nil || size < 0 {
				return "", "", "", 0, fmt.Errorf("ls-tree: unexpected size %q", sanitizeN(f[3], 40))
			}
		}
		return f[0], f[1], f[2], size, nil
	}
	return "", "", "", 0, nil
}

var errCapReached = errors.New("output cap reached")

// headWriter keeps the first max bytes written and stops the writer's source
// (Stream kills git) on the byte after.
type headWriter struct {
	buf bytes.Buffer
	max int
	hit bool
}

func (c *headWriter) Write(p []byte) (int, error) {
	room := c.max - c.buf.Len()
	if len(p) > room {
		c.buf.Write(p[:room])
		c.hit = true
		return room, errCapReached
	}
	return c.buf.Write(p)
}

// stream runs git with its stdout going to w; a Git that cannot stream is run
// whole, which its own output cap bounds.
func (m *merger) stream(w io.Writer, args ...string) error {
	if sg, ok := m.g.(StreamGit); ok {
		return sg.Stream(m.ctx, m.of, m.env(), nil, w, hardened(args...)...)
	}
	out, err := m.run(m.env(), args...)
	if err != nil {
		return err
	}
	_, err = w.Write(out)
	return err
}

// blobHead is the first max bytes of a blob; a larger blob is not read past them.
func (m *merger) blobHead(id string, max int) ([]byte, error) {
	var c headWriter
	c.max = max
	if err := m.stream(&c, "cat-file", "blob", id); err != nil && !(c.hit && errors.Is(err, errCapReached)) {
		return nil, err
	}
	return c.buf.Bytes(), nil
}

// streamBlob copies a blob of at most max bytes to w.
func (m *merger) streamBlob(id string, w io.Writer, max int64) error {
	return m.stream(&limitWriter{w: w, left: max}, "cat-file", "blob", id)
}

// limitWriter fails on the byte past its limit, so a blob that grew since the
// size was read is not hashed in part.
type limitWriter struct {
	w    io.Writer
	left int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.left {
		return 0, errors.New("the blob is larger than its size said")
	}
	l.left -= int64(len(p))
	return l.w.Write(p)
}

// fileDiff is the unified diff of one path between two commits, cut at
// MaxFileDiffBytes on a whole character. The path is one literal pathspec after
// "--"; no user or host config can add a driver (--no-ext-diff, --no-textconv).
func (m *merger) fileDiff(from, to, path string) (string, bool, error) {
	c := &headWriter{max: MaxFileDiffBytes}
	err := m.stream(c, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		"--src-prefix=a/", "--dst-prefix=b/", "--submodule=short", from, to, "--", ":(literal)"+path)
	if err != nil && !(c.hit && errors.Is(err, errCapReached)) {
		return "", false, err
	}
	b := c.buf.Bytes()
	if c.hit {
		b = trimPartialRune(b)
	}
	return string(b), c.hit, nil
}

// trimPartialRune drops a character cut in half at the end of b (the same
// helper as gitview's). It looks at the last bytes only, so an invalid byte
// anywhere else in a capped diff costs nothing and does not move the cut.
func trimPartialRune(b []byte) []byte {
	for i := 1; i < utf8.UTFMax && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if !utf8.FullRune(b[len(b)-i:]) {
				return b[:len(b)-i]
			}
			return b
		}
	}
	return b
}

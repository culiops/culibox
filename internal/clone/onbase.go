package clone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// OnBase is the verdict of BranchOnBase.
type OnBase int

const (
	OnBaseWaiting  OnBase = iota // a change not on the base (or a merge commit, or nothing to compare)
	OnBaseSame                   // every commit's exact patch is on the base
	OnBaseTooLarge               // gave up: a diff stream over MaxStream or more than MaxPaths paths
)

// OnBaseLimits bounds one verdict. A zero field takes its default.
type OnBaseLimits struct {
	MaxPaths  int   // distinct paths the branch changes; default 5000
	MaxStream int64 // bytes of one `git log -p` stream; default 64 MiB
}

func (l OnBaseLimits) withDefaults() OnBaseLimits {
	if l.MaxPaths <= 0 {
		l.MaxPaths = 5000
	}
	if l.MaxStream <= 0 {
		l.MaxStream = 64 << 20
	}
	return l
}

var errOnBaseTooLarge = errors.New("diff stream over the limit")

// logPatchArgs are the arguments both sides' `git log -p` start with. --binary,
// --no-renames, --no-ext-diff and --no-textconv make the diff the commit's own
// bytes (a binary change carries its content, so two different binary changes
// never share a patch id; a driver from the repo's config is never run). -U3 and
// --submodule=short pin what the repo's own config (diff.context, diff.submodule)
// could change: with diff.context=0 or diff.submodule=log two different changes
// got the same verbatim id. --ignore-submodules=none: a .gitmodules "ignore = all"
// (even an untracked one) hid a new gitlink from the diff, so a branch that
// changed one read as the same changes. --no-show-signature: a repo's
// log.showSignature=true with its gpg.program must not run.
var logPatchArgs = []string{"log", "-p", "--binary", "--no-renames", "--no-merges", "--no-ext-diff", "--no-textconv", "--no-color", "-U3", "--submodule=short", "--ignore-submodules=none", "--no-show-signature", "--format=commit %H"}

// BranchOnBase judges whether every commit of tip (a branch tip not merged into
// base) already has a patch on base that is byte-for-byte the same, ignoring
// only the commit message and dates. It answers OnBaseSame only on a positive,
// exact match; a merge commit, an empty commit, a change `git patch-id` cannot
// pair, and anything it could not read are OnBaseWaiting. An error means "not
// decided": the caller lists the branch as waiting and does not cache it.
//
// `git cherry` alone is not trusted: it ignores whitespace (a change of a YAML
// indent reads as "already applied") and skips merge commits. It is one gate
// among others; the verdict is the exact `patch-id --verbatim` comparison.
//
// base and tip are commit ids, never names. Every call is hardened, runs with a
// clean environment (and no replace refs), and keeps box-written paths off argv:
// they go on stdin with --literal-pathspecs. Both goroutines of each pipe end
// with ctx.
func BranchOnBase(ctx context.Context, g StreamGit, of, baseSha, tipSha string, lim OnBaseLimits) (OnBase, error) {
	if !shaRE.MatchString(baseSha) || !shaRE.MatchString(tipSha) {
		return OnBaseWaiting, fmt.Errorf("on base: not a commit id: %q, %q", sanitize(baseSha), sanitize(tipSha))
	}
	lim = lim.withDefaults()
	rng := baseSha + ".." + tipSha
	run := func(args ...string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		out, err := g.Run(ctx, of, CleanEnv(), hardened(args...)...)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return "", cerr
			}
			return "", &boxBranchError{msg: "on base: " + sanitize(err.Error()), err: err}
		}
		return string(out), nil
	}

	// A shallow file that cuts the range hides commits whose patches the base
	// may not have (#422): not provably the same, so waiting.
	if err := shallowCut(ctx, g, of, baseSha, tipSha); errors.Is(err, errShallowCut) {
		return OnBaseWaiting, nil
	} else if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return OnBaseWaiting, cerr
		}
		return OnBaseWaiting, &boxBranchError{msg: "on base: " + sanitize(err.Error()), err: err}
	}

	// A merge commit has no patch id: the branch is waiting.
	out, err := run("rev-list", "--count", "--min-parents=2", "--end-of-options", rng)
	if err != nil {
		return OnBaseWaiting, err
	}
	if n, err := strconv.Atoi(strings.TrimSpace(out)); err != nil || n != 0 {
		if err != nil {
			return OnBaseWaiting, fmt.Errorf("on base: rev-list --count: unexpected output %q", sanitize(out))
		}
		return OnBaseWaiting, nil
	}

	// Cheap gate: a commit `git cherry` finds no equivalent for is waiting.
	out, err = run("cherry", "--end-of-options", baseSha, tipSha)
	if err != nil {
		return OnBaseWaiting, err
	}
	if !cherryAllEquivalent(out) {
		return OnBaseWaiting, nil
	}

	out, err = run("rev-list", "--no-merges", "--end-of-options", rng)
	if err != nil {
		return OnBaseWaiting, err
	}
	var set []string
	for _, l := range strings.Fields(out) {
		if !shaRE.MatchString(l) {
			return OnBaseWaiting, fmt.Errorf("on base: rev-list: unexpected output %q", sanitize(l))
		}
		set = append(set, l)
	}
	if len(set) == 0 {
		return OnBaseWaiting, nil
	}

	// The branch's own patch ids, one per commit. The MaxStream cut on this side
	// is not redundant with the base side's: it also bounds the memory of the path
	// set and of this map, so it must stay.
	inSet := make(map[string]bool, len(set))
	for _, c := range set {
		inSet[c] = true
	}
	ids := make(map[string]string, len(set)) // commit -> patch id
	odd := false                             // a commit printed twice, or one outside the set
	err = patchIDs(ctx, g, of, nil, append(append([]string{}, logPatchArgs...), "--end-of-options", rng), lim.MaxStream,
		func(id, commit string) {
			if _, dup := ids[commit]; dup || !inSet[commit] {
				odd = true
			}
			ids[commit] = id
		})
	if err != nil {
		return verdictOf(err)
	}
	if odd {
		return OnBaseWaiting, nil
	}
	// Two commits with the same patch (a change, its removal, the change again)
	// need two base commits with it: ids are counted, not collected.
	want := make(map[string]int, len(set))
	for _, c := range set {
		id, ok := ids[c]
		if !ok {
			return OnBaseWaiting, nil // an empty commit: nothing to compare
		}
		want[id]++
	}

	// The paths the branch touched.
	paths, tooMany, err := branchPaths(ctx, g, of, rng, lim.MaxPaths)
	if err != nil {
		return OnBaseWaiting, err
	}
	if tooMany {
		return OnBaseTooLarge, nil
	}
	if len(paths) == 0 {
		return OnBaseWaiting, nil
	}

	out, err = run("merge-base", "--end-of-options", baseSha, tipSha)
	if err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return OnBaseWaiting, nil // no common ancestor: nothing to compare against
		}
		return OnBaseWaiting, err
	}
	mb := strings.TrimSpace(out)
	if !shaRE.MatchString(mb) {
		return OnBaseWaiting, fmt.Errorf("on base: merge-base: unexpected output %q", sanitize(mb))
	}

	// The base's patch ids for the commits since the fork that touch those paths
	// (--full-diff: the whole commit's diff, as the branch side hashed it).
	var stdin strings.Builder
	stdin.WriteString(mb + ".." + baseSha + "\n--\n")
	for _, p := range paths {
		stdin.WriteString(p + "\n")
	}
	baseArgs := append([]string{"--literal-pathspecs", "log", "--full-diff"}, logPatchArgs[1:]...)
	baseArgs = append(baseArgs, "--stdin")
	have := make(map[string]int)
	err = patchIDs(ctx, g, of, strings.NewReader(stdin.String()), baseArgs, lim.MaxStream,
		func(id, _ string) { have[id]++ })
	if err != nil {
		return verdictOf(err)
	}
	for id, n := range want {
		if have[id] < n {
			return OnBaseWaiting, nil
		}
	}
	return OnBaseSame, nil
}

// verdictOf maps a pipeline error: too large is a verdict, anything else is "not decided".
func verdictOf(err error) (OnBase, error) {
	if errors.Is(err, errOnBaseTooLarge) {
		return OnBaseTooLarge, nil
	}
	return OnBaseWaiting, err
}

// cherryAllEquivalent reports whether `git cherry` printed at least one line
// and every line starts with "-".
func cherryAllEquivalent(out string) bool {
	n := 0
	for _, l := range strings.Split(out, "\n") {
		if l == "" {
			continue
		}
		if !strings.HasPrefix(l, "- ") {
			return false
		}
		n++
	}
	return n > 0
}

// branchPaths lists the distinct paths the commits of rng change. A path with a
// newline cannot be sent one per line, so it is left out (the base-side search
// then misses a commit and the verdict is stricter, never looser). tooMany is
// set when there are more than max paths.
func branchPaths(ctx context.Context, g StreamGit, of, rng string, max int) (paths []string, tooMany bool, err error) {
	seen := map[string]bool{}
	w := &pathSplitter{fn: func(p string) error {
		if p == "" || strings.Contains(p, "\n") || seen[p] {
			return nil
		}
		if len(seen) >= max {
			return errOnBaseTooLarge
		}
		seen[p] = true
		paths = append(paths, p)
		return nil
	}}
	err = g.Stream(ctx, of, CleanEnv(), nil, w, hardened("log", "--no-merges", "--no-renames", "--no-show-signature", "--ignore-submodules=none", "--name-only", "-z", "--format=", "--end-of-options", rng)...)
	if err == nil {
		err = w.flush()
	}
	if err != nil {
		if errors.Is(err, errOnBaseTooLarge) {
			return nil, true, nil
		}
		if cerr := ctx.Err(); cerr != nil {
			return nil, false, cerr
		}
		return nil, false, &boxBranchError{msg: "on base: " + sanitize(err.Error()), err: err}
	}
	return paths, false, nil
}

// pathSplitter hands each NUL-terminated field written to it to fn. A field
// longer than maxPathField is an error, so a hostile path cannot grow the buffer.
type pathSplitter struct {
	buf []byte
	fn  func(string) error
}

const maxPathField = 64 << 10

func (s *pathSplitter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, 0)
		if i < 0 {
			if len(s.buf)+len(p) > maxPathField {
				return 0, errors.New("a path is longer than allowed")
			}
			s.buf = append(s.buf, p...)
			break
		}
		field := append(s.buf, p[:i]...)
		s.buf = s.buf[:0]
		if len(field) > maxPathField {
			return 0, errors.New("a path is longer than allowed")
		}
		if err := s.fn(string(field)); err != nil {
			return 0, err
		}
		p = p[i+1:]
	}
	return n, nil
}

func (s *pathSplitter) flush() error {
	if len(s.buf) == 0 {
		return nil
	}
	f := string(s.buf)
	s.buf = nil
	return s.fn(f)
}

// patchIDs runs `git <logArgs>` and pipes its output into `git patch-id
// --verbatim`, calling emit(patchID, commit) for each line patch-id prints. The
// log stream is counted: past max bytes both gits are stopped and the error is
// errOnBaseTooLarge. Both gits end with ctx, and neither goroutine is left
// behind: each side closes its end of the pipe with its own result, so the other
// never waits on a reader or writer that is gone.
func patchIDs(ctx context.Context, g StreamGit, of string, logStdin io.Reader, logArgs []string, max int64, emit func(id, commit string)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pr, pw := io.Pipe()
	var wg sync.WaitGroup
	var logErr, idErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		logErr = g.Stream(ctx, of, CleanEnv(), logStdin, &countingWriter{w: pw, max: max}, hardened(logArgs...)...)
		pw.CloseWithError(logErr) // nil is io.EOF for the reader
	}()
	go func() {
		defer wg.Done()
		idErr = g.Stream(ctx, of, CleanEnv(), pr, &patchIDLines{emit: emit}, hardened("patch-id", "--verbatim")...)
		if idErr != nil {
			pr.CloseWithError(idErr) // frees the log side if patch-id ended first
		} else {
			pr.CloseWithError(io.ErrClosedPipe)
		}
	}()
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, err := range []error{logErr, idErr} {
		if errors.Is(err, errOnBaseTooLarge) {
			return errOnBaseTooLarge
		}
	}
	for _, err := range []error{logErr, idErr} {
		if err != nil {
			return &boxBranchError{msg: "on base: " + sanitize(err.Error()), err: err}
		}
	}
	return nil
}

// countingWriter fails with errOnBaseTooLarge once more than max bytes passed.
type countingWriter struct {
	w   io.Writer
	n   int64
	max int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	if c.n > c.max {
		return 0, errOnBaseTooLarge
	}
	return c.w.Write(p)
}

// patchIDLines parses the "<patch-id> <commit-id>" lines of `git patch-id`.
type patchIDLines struct {
	buf  []byte
	emit func(id, commit string)
}

func (l *patchIDLines) Write(p []byte) (int, error) {
	n := len(p)
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			if len(l.buf) > 1024 {
				return 0, errors.New("patch-id printed a line that is too long")
			}
			return n, nil
		}
		f := strings.Fields(string(l.buf[:i]))
		l.buf = l.buf[i+1:]
		if len(f) != 2 || !shaRE.MatchString(f[0]) || !shaRE.MatchString(f[1]) {
			return 0, fmt.Errorf("patch-id printed an unexpected line")
		}
		l.emit(f[0], f[1])
	}
}

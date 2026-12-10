package clone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
)

// The bounds of ListBranchChanges (#426): what the review panel's Changes
// section shows of one branch. More is cut, and says so.
const (
	MaxChangeCommits = 200
	MaxChangeFiles   = 2000
	// maxChangePath is the longest path a changed file carries: the file route
	// takes no longer one, so a longer path could be listed but never opened.
	maxChangePath = 4096
)

// BranchCommit is one commit of a branch's change: its id and subject line
// (sanitized, at most 200 runes).
type BranchCommit struct {
	ID      string
	Subject string
}

// BranchChange is one changed path: the path as git names it (raw, it is what
// ReadBranchFile takes back) and the status letter: A added, M modified,
// D deleted, T type changed.
type BranchChange struct {
	Path   string
	Status string
}

// BranchChanges is what the branch changes against its base: the commits of
// base..tip newest first, and the files that differ between where the branch
// started and its tip (the same list ReadBranchFile opens a file from). A cut
// flag says the list was bounded or that a path too long to open was left out.
type BranchChanges struct {
	Commits    []BranchCommit
	CommitsCut bool
	Files      []BranchChange
	FilesCut   bool
}

// ListBranchChanges reads the commits and changed files of base..tip, read-only.
// base and tip are commit ids (the caller resolved them). It runs host git,
// hardened, with no replace refs, no grafts and no commit graph, never asks for
// a signature, and never runs a diff or text conversion program.
func ListBranchChanges(ctx context.Context, g Git, of, base, tip string) (bc BranchChanges, err error) {
	defer func() {
		if p := recover(); p != nil {
			bc, err = BranchChanges{}, fmt.Errorf("listing the changes stopped with an internal error: %v", p)
		}
	}()
	if !blobIDRE.MatchString(base) || !blobIDRE.MatchString(tip) {
		return BranchChanges{}, errors.New("list a branch's changes: base and tip must be commit ids")
	}
	ctx, cancel := context.WithTimeout(ctx, fileReadTimeout)
	defer cancel()
	run := func(args ...string) ([]byte, error) {
		return g.Run(ctx, of, deleteEnv(), deleteHardened(args...)...)
	}
	fail := func(what string, err error) (BranchChanges, error) {
		return BranchChanges{}, fmt.Errorf("%s: %s", what, sanitize(err.Error()))
	}

	// One more than the cap, so a branch of exactly the cap is not called cut.
	out, err := run("log", "--no-show-signature", "--no-ext-diff", "--no-textconv", "-z",
		fmt.Sprintf("--max-count=%d", MaxChangeCommits+1), "--format=%H %s", base+".."+tip, "--")
	if err != nil {
		return fail("cannot list the commits", err)
	}
	for _, rec := range bytes.Split(out, []byte{0}) {
		rec = bytes.TrimPrefix(rec, []byte("\n"))
		if len(rec) == 0 {
			continue
		}
		id, subject, ok := strings.Cut(string(rec), " ")
		if !ok || !blobIDRE.MatchString(id) {
			return BranchChanges{}, errors.New("cannot read the commit list: unexpected output")
		}
		if len(bc.Commits) == MaxChangeCommits {
			bc.CommitsCut = true
			break
		}
		bc.Commits = append(bc.Commits, BranchCommit{ID: id, Subject: sanitize(subject)})
	}

	treeFrom := base
	if out, err := run("merge-base", base, tip); err == nil {
		if id := strings.TrimSpace(string(out)); blobIDRE.MatchString(id) {
			treeFrom = id
		}
	} else if code, ok := exitCode(err); !ok || code != 1 { // 1: no common ancestor
		return fail("cannot find where the branch started", err)
	}
	out, err = run("diff-tree", "-r", "-z", "--raw", "--no-renames", "--no-abbrev",
		"--no-ext-diff", "--no-textconv", treeFrom, tip, "--")
	if err != nil {
		return fail("cannot diff the branch", err)
	}
	files, err := parseChangeList(out)
	if err != nil {
		return BranchChanges{}, err
	}
	for _, f := range files {
		switch {
		case len(f.Path) > maxChangePath:
			bc.FilesCut = true
		case len(bc.Files) == MaxChangeFiles:
			bc.FilesCut = true
		default:
			bc.Files = append(bc.Files, f)
		}
	}
	return bc, nil
}

// parseChangeList reads `diff-tree -r -z --raw --no-renames --no-abbrev` output:
// a strict alternation of change line and path (a path shaped like a change line
// is never taken for one). Anything else is an error. Empty output is no files.
func parseChangeList(out []byte) ([]BranchChange, error) {
	if len(out) == 0 {
		return nil, nil
	}
	if out[len(out)-1] != 0 {
		return nil, errors.New("cannot read the file list: the output is cut short")
	}
	toks := bytes.Split(out[:len(out)-1], []byte{0})
	var files []BranchChange
	for i := 0; i < len(toks); i++ {
		tok := toks[i]
		if len(tok) == 0 || tok[0] != ':' {
			return nil, errors.New("cannot read the file list: unexpected output")
		}
		f := strings.Fields(string(tok[1:]))
		if len(f) != 5 || !octalMode(f[0]) || !octalMode(f[1]) || !blobIDRE.MatchString(f[2]) ||
			!blobIDRE.MatchString(f[3]) || len(f[4]) != 1 || !strings.Contains("ADMT", f[4]) {
			return nil, errors.New("cannot read the file list: unexpected change line")
		}
		i++
		if i >= len(toks) || len(toks[i]) == 0 {
			return nil, errors.New("cannot read the file list: a change without a path")
		}
		files = append(files, BranchChange{Path: string(toks[i]), Status: f[4]})
	}
	return files, nil
}

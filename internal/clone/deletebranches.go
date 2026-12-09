package clone

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// KeptBranch is a branch DeleteMergedBoxBranches did not delete, and why.
type KeptBranch struct{ Branch, Why string }

// DeleteResult is what one DeleteMergedBoxBranches did. Both lists are
// non-nil, in the order of the request.
type DeleteResult struct {
	Deleted []string // names after "box/"
	Kept    []KeptBranch
}

// ErrBranchesMoved: a ref changed between the checks and the delete, so the
// transaction refused and nothing was deleted.
var ErrBranchesMoved = errors.New("the branches changed while deleting; nothing was deleted")

// DeleteMergedBoxBranches deletes the refs/heads/box/<Name> of want that are
// still at their Tip, checked out in no worktree of of, and an ancestor of
// baseSha, all in one `update-ref --stdin` transaction: every delete carries
// its tip as the old value and the base ref must still be at baseSha, so a ref
// that moved since the checks fails the whole transaction and nothing is
// deleted. Same-changes branches are not ancestors and so are never deleted.
//
// before runs once, with the branches about to be deleted, before the
// transaction; an error from it deletes nothing and is returned as it is (the
// caller writes its audit rows there). It does not run when nothing is to be
// deleted.
//
// Only refs/heads/box/<name> can be named: a name must pass ValidBranch and a
// tip a commit id before any git runs, names and ids travel on stdin and in
// argv only after those checks. Host git, CleanEnv and hardened.
func DeleteMergedBoxBranches(ctx context.Context, g StdinGit, of, base, baseSha string, want []BoxBranch, before func(del []BoxBranch) error) (DeleteResult, error) {
	res := DeleteResult{Deleted: []string{}, Kept: []KeptBranch{}}
	if err := ValidBranch(base); err != nil {
		return res, err
	}
	if !shaRE.MatchString(baseSha) {
		return res, fmt.Errorf("delete box branches: the base is not a commit id")
	}
	var list []BoxBranch
	seen := map[string]bool{}
	for _, b := range want {
		if err := ValidBranch(b.Name); err != nil {
			return res, err
		}
		if !shaRE.MatchString(b.Tip) {
			return res, fmt.Errorf("delete box branches: box/%s: the tip is not a commit id", b.Name)
		}
		if !seen[b.Name] {
			seen[b.Name] = true
			list = append(list, b)
		}
	}
	if len(list) == 0 {
		return res, nil
	}
	fail := func(err error) error {
		if ctx.Err() != nil {
			return fmt.Errorf("delete box branches: %w", ctx.Err())
		}
		return fmt.Errorf("delete box branches: %s", sanitizeN(err.Error(), maxLongErr))
	}

	checkedOut, err := CheckedOutRefs(ctx, g, of)
	if err != nil {
		return res, fail(err)
	}
	tips, err := boxRefTips(ctx, g, of, "")
	if err != nil {
		return res, fail(err)
	}
	merged, err := boxRefTips(ctx, g, of, baseSha)
	if err != nil {
		return res, fail(err)
	}
	var del []BoxBranch
	for _, b := range list {
		ref := boxRefPrefix + b.Name
		switch {
		case tips[ref] != b.Tip:
			res.Kept = append(res.Kept, KeptBranch{b.Name, "moved"})
		case checkedOut[ref]:
			res.Kept = append(res.Kept, KeptBranch{b.Name, "checked out"})
		case merged[ref] != b.Tip:
			res.Kept = append(res.Kept, KeptBranch{b.Name, "not merged into " + base})
		default:
			del = append(del, b)
		}
	}
	if len(del) == 0 {
		return res, nil
	}
	if before != nil {
		if err := before(del); err != nil {
			return res, err
		}
	}

	var tx strings.Builder
	tx.WriteString("start\n")
	fmt.Fprintf(&tx, "verify refs/heads/%s %s\n", base, baseSha)
	for _, b := range del {
		fmt.Fprintf(&tx, "delete %s%s %s\n", boxRefPrefix, b.Name, b.Tip)
	}
	tx.WriteString("prepare\ncommit\n")
	_, err = g.RunStdin(ctx, of, CleanEnv(), strings.NewReader(tx.String()), hardened("update-ref", "--stdin")...)
	if err != nil {
		if ctx.Err() == nil {
			// A ref that no longer holds what was sent (or a base that moved)
			// made the transaction refuse: say so, not "git failed".
			if now, rerr := boxRefTips(ctx, g, of, ""); rerr == nil {
				for _, b := range del {
					if now[boxRefPrefix+b.Name] != b.Tip {
						return DeleteResult{Deleted: []string{}, Kept: res.Kept}, ErrBranchesMoved
					}
				}
				if sha, _, _ := baseTip(ctx, g, of, base); sha != baseSha {
					return DeleteResult{Deleted: []string{}, Kept: res.Kept}, ErrBranchesMoved
				}
			}
		}
		return DeleteResult{Deleted: []string{}, Kept: res.Kept}, fail(err)
	}
	for _, b := range del {
		res.Deleted = append(res.Deleted, b.Name)
	}
	return res, nil
}

// boxRefTips maps every refs/heads/box/* ref to its commit id; with mergedInto
// set, only those whose commit is an ancestor of (or is) that commit. mergedInto
// is a commit id checked by the caller; it is passed as --merged=<id>.
func boxRefTips(ctx context.Context, g Git, of, mergedInto string) (map[string]string, error) {
	args := []string{"for-each-ref", "--format=%(refname) %(objectname)"}
	if mergedInto != "" {
		if !shaRE.MatchString(mergedInto) {
			return nil, fmt.Errorf("for-each-ref: not a commit id")
		}
		args = append(args, "--merged="+mergedInto)
	}
	args = append(args, boxRefPrefix)
	out, err := g.Run(ctx, of, CleanEnv(), hardened(args...)...)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if ref, tip, ok := strings.Cut(l, " "); ok && strings.HasPrefix(ref, boxRefPrefix) && shaRE.MatchString(tip) {
			m[ref] = tip
		}
	}
	return m, nil
}

// baseTip is the commit id of refs/heads/<base> ("" when it is gone).
func baseTip(ctx context.Context, g Git, of, base string) (string, bool, error) {
	out, err := g.Run(ctx, of, CleanEnv(), hardened("rev-parse", "--verify", "--quiet", "--end-of-options", "refs/heads/"+base+"^{commit}")...)
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(string(out)), true, nil
}

package clone

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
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

// ErrDeleteUnconfirmed: the transaction failed and a ref it was to delete is
// gone, so the repo may be partly changed. The caller must not say nothing was
// deleted; the repo's box/* branches are the truth.
var ErrDeleteUnconfirmed = errors.New("the delete did not finish cleanly; check the repo's box/* branches")

// deleteTxTimeout bounds the transaction (and the read after a failure) once
// the audit rows are written: it runs on a context the request cannot cancel,
// so a closed browser tab or the request's deadline never kills git mid-commit.
const deleteTxTimeout = 10 * time.Second

// deleteRereadTimeout bounds each read that follows a failed transaction. It
// starts fresh (not from what is left of deleteTxTimeout), so the answer to
// "what did the repo end up as" is not lost to a slow lock.
const deleteRereadTimeout = 5 * time.Second

// ErrBoxRefsLinked: refs/heads, refs/heads/box or a folder under it (or the
// same under logs/) is a symbolic link in the repo's git dir. A delete of refs/heads/box/<name> would
// then remove another ref (measured: box -> "." deleted refs/heads/<name>; a logs/ link removed the reflog of another branch), so
// the whole request is refused and nothing is audited or deleted.
var ErrBoxRefsLinked = errors.New("a refs folder of this repo is a link, so nothing was deleted")

// refsLinked reports ErrBoxRefsLinked when refs/heads, refs/heads/box, the
// folders between box/ and a requested branch, or the same folders under logs/
// are symbolic links in the repo's common git dir (where refs live, also for a
// linked worktree). refs itself is not checked: a git-new-workdir checkout
// links it to the shared repo and is fine; a name can only be aliased through
// refs/heads or below.
func refsLinked(ctx context.Context, g Git, of string, list []BoxBranch) error {
	out, err := g.Run(ctx, of, CleanEnv(), hardened("rev-parse", "--git-common-dir")...)
	if err != nil {
		return err
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		return fmt.Errorf("rev-parse --git-common-dir printed nothing")
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(of, dir)
	}
	return refsFoldersLinked(dir, list)
}

// refsFoldersLinked is the Lstat part of refsLinked, over the git dir dir. A path
// that does not exist, or has a regular file where a folder would be (the
// reftable backend keeps refs/heads as a file), is not a link.
func refsFoldersLinked(dir string, list []BoxBranch) error {
	linked := func(rel string) (bool, error) {
		fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return fi.Mode()&os.ModeSymlink != 0, nil
	}
	check := map[string]bool{}
	for _, root := range []string{"refs/heads", "logs/refs/heads"} {
		check[root] = true
		check[root+"/box"] = true
		for _, b := range list {
			parts := strings.Split(b.Name, "/")
			for i := 1; i < len(parts); i++ {
				check[root+"/box/"+strings.Join(parts[:i], "/")] = true
			}
		}
	}
	for rel := range check {
		l, err := linked(rel)
		if err != nil {
			return err
		}
		if l {
			return ErrBoxRefsLinked
		}
	}
	return nil
}

// DeleteMergedBoxBranches deletes the refs/heads/box/<Name> of want that are
// still at their Tip, checked out in no worktree of of, and an ancestor of
// baseSha, all in one `update-ref --stdin` transaction: every delete carries
// its tip as the old value and the base ref must still be at baseSha, so a ref
// that moved since the checks fails the whole transaction and nothing is
// deleted. A ref under box/ that is a symbolic ref is never deleted
// ("not a plain branch"): update-ref's delete follows it and would remove the
// branch it points at, so the transaction also runs with --no-deref. Same-changes branches are not ancestors and so are never deleted.
//
// before runs once, with the branches about to be deleted, before the
// transaction; an error from it deletes nothing and is returned as it is (the
// caller writes its audit rows there). It does not run when nothing is to be
// deleted.
//
// Only refs/heads/box/<name> can be named: a name must pass ValidBranch and a
// tip a commit id before any git runs, names and ids travel on stdin and in
// argv only after those checks. Host git, CleanEnv and hardenFlags (no grafts, replace refs or commit-graph).
func DeleteMergedBoxBranches(ctx context.Context, g StdinGit, of, base, baseSha string, want []BoxBranch, before func(del []BoxBranch) error) (DeleteResult, error) {
	return deleteBoxBranches(ctx, g, of, base, baseSha, want, true, before)
}

// DiscardBoxBranch deletes the one branch refs/heads/box/<b.Name> although its
// commits may be on no other branch, and remembers it in the repo's deleted
// list, so no return brings the work home again while the box still has it.
// Every guard of DeleteMergedBoxBranches applies except "merged". kept is the
// word of the guard that said no ("moved", "checked out", "not a plain branch"),
// "" otherwise; nothing was audited, listed or deleted then.
//
// Order: the list's lock; the checks; the import record; before (the caller's
// audit row, required); the entry; the delete; the lock's release. A failure on
// the way deletes nothing.
//
//   - The lock is held until the ref is gone. A return of another copy of this
//     repo drops the entries whose work the host has, under the same lock
//     (tidyDeleted): in between it would find the ref still there, drop the
//     entry just written, and bring the branch home after the delete.
//   - The checks run with the lock held, not before it: waiting for it can take
//     seconds, in which the branch can be checked out.
//   - The import record is seeded here, while the branch is still there to seed
//     it from. Fetch asks it which commits are the box's own; without the
//     discarded ones a new commit on the branch would be refused as history a
//     person deleted (rewrittenAway) instead of coming home.
//   - A delete that did not happen takes its entry back. One that may have
//     happened (ErrDeleteUnconfirmed) keeps it: an entry for a branch that is
//     still there goes with the next return, a missing one undoes the delete.
func DiscardBoxBranch(ctx context.Context, g StdinGit, dataDir, of, base, baseSha string, b BoxBranch, before func() error) (kept string, err error) {
	want := []BoxBranch{b}
	if _, err := checkDelete(base, baseSha, want); err != nil {
		return "", err
	}
	if before == nil {
		return "", errors.New("delete box branches: no audit hook, so nothing was deleted")
	}
	l, err := lockDeleted(ctx, dataDir, of)
	if err != nil {
		return "", fmt.Errorf("delete box branches: %w", err)
	}
	defer l.unlock()

	var was []DeletedBranch
	listed := false
	res, err := deleteBoxBranches(ctx, g, of, base, baseSha, want, false, func([]BoxBranch) error {
		var err error
		if was, err = l.read(); err != nil {
			return err
		}
		if err := seedImportRecord(ctx, g, dataDir, of); err != nil {
			return fmt.Errorf("record the branch's commits: %s", sanitizeN(err.Error(), maxLongErr))
		}
		if err := before(); err != nil {
			return err
		}
		if err := l.write(withDeleted(was, DeletedBranch{Branch: b.Name, Tip: b.Tip, At: time.Now().UTC()})); err != nil {
			return fmt.Errorf("remember the deleted branch: %w", err)
		}
		listed = true
		return nil
	})
	if err != nil && listed && !errors.Is(err, ErrDeleteUnconfirmed) {
		if werr := l.write(was); werr != nil {
			// The host still has the branch, so the next return drops the entry.
			log.Printf("clone: box/%s in %s was not deleted, but its entry in the list of deleted branches could not be removed: %v", b.Name, of, werr)
		}
	}
	if err == nil && len(res.Kept) > 0 {
		kept = res.Kept[0].Why
	}
	return kept, err
}

// checkDelete is want without its duplicates, or an error when the base, its
// commit id, a name or a tip is not one git may be given.
func checkDelete(base, baseSha string, want []BoxBranch) ([]BoxBranch, error) {
	if err := ValidBranch(base); err != nil {
		return nil, err
	}
	if !shaRE.MatchString(baseSha) {
		return nil, fmt.Errorf("delete box branches: the base is not a commit id")
	}
	var list []BoxBranch
	seen := map[string]bool{}
	for _, b := range want {
		if err := ValidBranch(b.Name); err != nil {
			return nil, err
		}
		if !shaRE.MatchString(b.Tip) {
			return nil, fmt.Errorf("delete box branches: box/%s: the tip is not a commit id", b.Name)
		}
		if !seen[b.Name] {
			seen[b.Name] = true
			list = append(list, b)
		}
	}
	return list, nil
}

// deleteBoxBranches is the one body of DeleteMergedBoxBranches (mergedOnly) and
// DiscardBoxBranch, so both have every guard. Without mergedOnly a branch need
// not be an ancestor of baseSha; nothing else differs.
func deleteBoxBranches(ctx context.Context, g StdinGit, of, base, baseSha string, want []BoxBranch, mergedOnly bool, before func(del []BoxBranch) error) (DeleteResult, error) {
	res := DeleteResult{Deleted: []string{}, Kept: []KeptBranch{}}
	list, err := checkDelete(base, baseSha, want)
	if err != nil || len(list) == 0 {
		return res, err
	}
	fail := func(err error) error {
		if ctx.Err() != nil {
			return fmt.Errorf("delete box branches: %w", ctx.Err())
		}
		return fmt.Errorf("delete box branches: %s", sanitizeN(err.Error(), maxLongErr))
	}

	if err := refsLinked(ctx, g, of, list); err != nil {
		if errors.Is(err, ErrBoxRefsLinked) {
			return res, err
		}
		return res, fail(err)
	}
	checkedOut, err := CheckedOutRefs(ctx, g, of)
	if err != nil {
		return res, fail(err)
	}
	tips, symrefs, err := boxRefTips(ctx, g, of, "")
	if err != nil {
		return res, fail(err)
	}
	var merged map[string]string
	if mergedOnly {
		if merged, _, err = boxRefTips(ctx, g, of, baseSha); err != nil {
			return res, fail(err)
		}
	}
	var del []BoxBranch
	for _, b := range list {
		ref := boxRefPrefix + b.Name
		switch {
		case symrefs[ref]:
			res.Kept = append(res.Kept, KeptBranch{b.Name, "not a plain branch"})
		case tips[ref] != b.Tip:
			res.Kept = append(res.Kept, KeptBranch{b.Name, "moved"})
		case namedInUse(checkedOut, ref):
			res.Kept = append(res.Kept, KeptBranch{b.Name, "checked out"})
		case mergedOnly && merged[ref] != b.Tip:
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
	// From here on the delete must not be cut short by the caller's context.
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteTxTimeout)
	defer cancel()
	_, err = g.RunStdin(tctx, of, CleanEnv(), strings.NewReader(tx.String()), hardened("update-ref", "--no-deref", "--stdin")...)
	if err != nil {
		// Say what the repo now shows, not what git's exit code suggests: a
		// ref that is gone may have been deleted by this transaction.
		kept := DeleteResult{Deleted: []string{}, Kept: res.Kept}
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), deleteRereadTimeout)
		defer rcancel()
		now, _, rerr := boxRefTips(rctx, g, of, "")
		if rerr != nil {
			return kept, fmt.Errorf("%w: %s", ErrDeleteUnconfirmed, sanitizeN(err.Error(), maxLongErr))
		}
		moved := false
		for _, b := range del {
			cur, there := now[boxRefPrefix+b.Name]
			if !there {
				return kept, fmt.Errorf("%w: %s", ErrDeleteUnconfirmed, sanitizeN(err.Error(), maxLongErr))
			}
			moved = moved || cur != b.Tip
		}
		// Every ref is still there: nothing was deleted. A ref that no longer
		// holds what was sent (or a base that moved) made the transaction
		// refuse: say so, not "git failed".
		if moved {
			return kept, ErrBranchesMoved
		}
		bctx, bcancel := context.WithTimeout(context.WithoutCancel(ctx), deleteRereadTimeout)
		defer bcancel()
		sha, _, berr := baseTip(bctx, g, of, base)
		if berr != nil {
			// A base that is gone is a base that moved; one that could not be
			// read at all is a failure, not a reason to say "moved".
			if code, ok := exitCode(berr); !ok || code != 1 {
				return kept, fmt.Errorf("delete box branches: %s", sanitizeN(err.Error(), maxLongErr))
			}
		}
		if sha != baseSha {
			return kept, ErrBranchesMoved
		}
		return kept, fmt.Errorf("delete box branches: %s", sanitizeN(err.Error(), maxLongErr))
	}
	for _, b := range del {
		res.Deleted = append(res.Deleted, b.Name)
	}
	return res, nil
}

// namedInUse reports whether a worktree has ref checked out, in this or another
// case: on a file system that ignores case (macOS by default) HEAD can name the
// branch in another spelling. It only ever keeps more.
func namedInUse(checkedOut map[string]bool, ref string) bool {
	for other := range checkedOut {
		if strings.EqualFold(other, ref) {
			return true
		}
	}
	return false
}

// boxRefTips maps every refs/heads/box/* ref to its commit id; with mergedInto
// set, only those whose commit is an ancestor of (or is) that commit. mergedInto
// is a commit id checked by the caller; it is passed as --merged=<id>. symrefs
// is the set of those refs that are symbolic refs (their id is the target's).
func boxRefTips(ctx context.Context, g Git, of, mergedInto string) (tips map[string]string, symrefs map[string]bool, err error) {
	args := []string{"for-each-ref", "--format=%(refname) %(objectname) %(symref)"}
	if mergedInto != "" {
		if !shaRE.MatchString(mergedInto) {
			return nil, nil, fmt.Errorf("for-each-ref: not a commit id")
		}
		args = append(args, "--merged="+mergedInto)
	}
	args = append(args, boxRefPrefix)
	out, err := g.Run(ctx, of, CleanEnv(), hardened(args...)...)
	if err != nil {
		return nil, nil, err
	}
	tips, symrefs = map[string]string{}, map[string]bool{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.SplitN(l, " ", 3)
		if len(f) < 2 || !strings.HasPrefix(f[0], boxRefPrefix) || !shaRE.MatchString(f[1]) {
			continue
		}
		tips[f[0]] = f[1]
		if len(f) == 3 && f[2] != "" {
			symrefs[f[0]] = true
		}
	}
	return tips, symrefs, nil
}

// baseTip is the commit id of refs/heads/<base> ("" when it is gone).
func baseTip(ctx context.Context, g Git, of, base string) (string, bool, error) {
	out, err := g.Run(ctx, of, CleanEnv(), hardened("rev-parse", "--verify", "--quiet", "--end-of-options", "refs/heads/"+base+"^{commit}")...)
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(string(out)), true, nil
}

package clone

import (
	"context"
	"strings"
)

// checkedOutWhere maps each branch (full ref name, e.g. refs/heads/box/x) a
// worktree of of has checked out to the path of that worktree. A detached or
// bare worktree names no branch. It is the one parser of `worktree list
// --porcelain`; the first worktree listed for a ref keeps it.
func checkedOutWhere(ctx context.Context, g Git, of string) (map[string]string, error) {
	out, err := g.Run(ctx, of, CleanEnv(), hardened("worktree", "list", "--porcelain")...)
	if err != nil {
		return nil, gitFail(ctx, err)
	}
	where := map[string]string{}
	var path string
	for _, line := range strings.Split(string(out), "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			path = p
		} else if ref, ok := strings.CutPrefix(line, "branch "); ok {
			if _, seen := where[ref]; !seen {
				where[ref] = path
			}
		}
	}
	return where, nil
}

// CheckedOutRefs is the set of branches (full ref names, e.g.
// refs/heads/box/x) a worktree of of has checked out: the main worktree and
// every linked one. Host git, CleanEnv and hardened.
func CheckedOutRefs(ctx context.Context, g Git, of string) (map[string]bool, error) {
	where, err := checkedOutWhere(ctx, g, of)
	if err != nil {
		return nil, err
	}
	refs := make(map[string]bool, len(where))
	for ref := range where {
		refs[ref] = true
	}
	return refs, nil
}

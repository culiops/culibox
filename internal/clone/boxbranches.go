package clone

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// BoxBranch is one box/<Name> branch of clone_of.
type BoxBranch struct {
	Name  string // after "box/"; always passes ValidBranch
	Tip   string // the ref's commit id (shaRE-checked), as listed
	Ahead int    // commits on box/<Name> not on refs/heads/<Base>; 0 when counts were not asked for, and for merged branches
}

// BoxBranchList is clone_of's box/* branches against its base (BaseBranch: main, else master).
type BoxBranchList struct {
	Base      string      // "" when neither main nor master exists; the lists are then empty
	BaseSha   string      // Base's commit id when it was listed
	Ahead     []BoxBranch // not merged into Base, at most maxAhead, sorted by name
	Merged    []BoxBranch // already merged into Base, at most maxMerged, sorted by name; Ahead is 0
	Skipped   int         // box/* refs whose name fails ValidBranch or whose tip is not a commit id: counted, never listed or passed to git
	CutAhead  bool        // more than maxAhead branches not merged: Ahead stops at maxAhead
	CutMerged bool        // more than maxMerged merged branches: Merged stops at maxMerged
}

const boxRefPrefix = "refs/heads/box/"

// ListBoxBranches lists the box/* branches of clone_of, split into those with
// commits Base lacks and those already merged into it. It runs host git in the
// user's repo, so every call is CleanEnv + hardened, and a ref name reaches a
// git argument only after ValidBranch passed it (and after --end-of-options).
// The not-merged side lists at most maxAhead branches and the merged side at
// most maxMerged (both must be positive). counts asks for the commit count of
// each Ahead branch, one `rev-list` per branch; without it Ahead[i].Ahead is 0
// and no rev-list runs.
func ListBoxBranches(ctx context.Context, g Git, of string, maxAhead, maxMerged int, counts bool) (BoxBranchList, error) {
	var res BoxBranchList
	if maxAhead < 1 || maxMerged < 1 {
		return res, fmt.Errorf("list box branches: max must be positive")
	}
	base, baseSha, err := BaseBranch(ctx, g, of)
	if err != nil {
		return res, boxBranchErr("find the base branch", err)
	}
	if base == "" {
		return res, nil
	}
	res.Base, res.BaseSha = base, baseSha
	side := func(flag string, max int) (list []BoxBranch, cut bool, err error) {
		out, err := g.Run(ctx, of, CleanEnv(), hardened("for-each-ref", "--count="+strconv.Itoa(max+1),
			flag+"=refs/heads/"+base, "--format=%(refname) %(objectname)", boxRefPrefix)...)
		if err != nil {
			return nil, false, boxBranchErr("for-each-ref", err)
		}
		lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if len(lines) == 1 && lines[0] == "" {
			return nil, false, nil
		}
		if len(lines) > max {
			lines, cut = lines[:max], true
		}
		for _, l := range lines {
			ref, tip, ok := strings.Cut(l, " ")
			name, isBox := strings.CutPrefix(ref, boxRefPrefix)
			if !ok || !isBox || ValidBranch(name) != nil || !shaRE.MatchString(tip) {
				res.Skipped++
				continue
			}
			list = append(list, BoxBranch{Name: name, Tip: tip})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
		return list, cut, nil
	}
	ahead, cutA, err := side("--no-merged", maxAhead)
	if err != nil {
		return BoxBranchList{}, err
	}
	merged, cutM, err := side("--merged", maxMerged)
	if err != nil {
		return BoxBranchList{}, err
	}
	res.Merged, res.CutAhead, res.CutMerged = merged, cutA, cutM
	for _, b := range ahead {
		if counts {
			out, err := g.Run(ctx, of, CleanEnv(), hardened("rev-list", "--count", "--end-of-options",
				"refs/heads/"+base+"..refs/heads/box/"+b.Name)...)
			if err != nil {
				return BoxBranchList{}, boxBranchErr("rev-list", err)
			}
			n, err := strconv.Atoi(strings.TrimSpace(string(out)))
			if err != nil || n < 0 {
				return BoxBranchList{}, fmt.Errorf("rev-list --count: unexpected output %q", sanitize(string(out)))
			}
			b.Ahead = n
		}
		res.Ahead = append(res.Ahead, b)
	}
	return res, nil
}

// boxBranchError carries git's failure with its text cleaned and cut short, and
// still unwraps to the cause (a context deadline, an *exec.ExitError).
type boxBranchError struct {
	msg string
	err error
}

func (e *boxBranchError) Error() string { return e.msg }
func (e *boxBranchError) Unwrap() error { return e.err }

func boxBranchErr(what string, err error) error {
	return &boxBranchError{msg: fmt.Sprintf("list box branches: %s: %s", what, sanitize(err.Error())), err: err}
}

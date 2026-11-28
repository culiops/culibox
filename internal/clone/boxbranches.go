package clone

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// BoxBranch is one box/<Name> branch of clone_of with commits its base lacks.
type BoxBranch struct {
	Name  string // after "box/"; always passes ValidBranch
	Ahead int    // commits on box/<Name> not on refs/heads/<Base>; 0 when counts were not asked for
}

// BoxBranchList is clone_of's box/* branches against its base (BaseBranch: main, else master).
type BoxBranchList struct {
	Base    string      // "" when neither main nor master exists; the lists are then empty
	Ahead   []BoxBranch // not merged into Base, sorted by name
	Merged  []string    // names (after "box/") already merged into Base, sorted
	Skipped int         // box/* refs whose name fails ValidBranch: counted, never listed or passed to git
	Cut     bool        // more than max refs on a side: that list stops at max
}

const boxRefPrefix = "refs/heads/box/"

// ListBoxBranches lists the box/* branches of clone_of, split into those with
// commits Base lacks and those already merged into it. It runs host git in the
// user's repo, so every call is CleanEnv + hardened, and a ref name reaches a
// git argument only after ValidBranch passed it (and after --end-of-options).
// Each side lists at most max names (max must be positive). counts asks for the
// commit count of each Ahead branch, one `rev-list` per branch; without it
// Ahead[i].Ahead is 0 and no rev-list runs.
func ListBoxBranches(ctx context.Context, g Git, of string, max int, counts bool) (BoxBranchList, error) {
	var res BoxBranchList
	if max < 1 {
		return res, fmt.Errorf("list box branches: max must be positive")
	}
	base, _, err := BaseBranch(ctx, g, of)
	if err != nil {
		return res, boxBranchErr("find the base branch", err)
	}
	if base == "" {
		return res, nil
	}
	res.Base = base
	side := func(flag string) (names []string, cut bool, err error) {
		out, err := g.Run(ctx, of, CleanEnv(), hardened("for-each-ref", "--count="+strconv.Itoa(max+1),
			flag+"=refs/heads/"+base, "--format=%(refname)", boxRefPrefix)...)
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
			name, ok := strings.CutPrefix(l, boxRefPrefix)
			if !ok || ValidBranch(name) != nil {
				res.Skipped++
				continue
			}
			names = append(names, name)
		}
		sort.Strings(names)
		return names, cut, nil
	}
	ahead, cutA, err := side("--no-merged")
	if err != nil {
		return BoxBranchList{}, err
	}
	merged, cutM, err := side("--merged")
	if err != nil {
		return BoxBranchList{}, err
	}
	res.Merged, res.Cut = merged, cutA || cutM
	for _, name := range ahead {
		b := BoxBranch{Name: name}
		if counts {
			out, err := g.Run(ctx, of, CleanEnv(), hardened("rev-list", "--count", "--end-of-options",
				"refs/heads/"+base+"..refs/heads/box/"+name)...)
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

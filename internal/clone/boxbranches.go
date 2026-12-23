package clone

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// BoxBranch is one box/<Name> branch of clone_of.
type BoxBranch struct {
	Name  string // after "box/"; always passes ValidBranch
	Tip   string // the ref's commit id (shaRE-checked), as listed
	Ahead int    // commits of Tip not on BaseSha; 0 when it was not counted (Counted), and for merged branches
	// When is Tip's commit date in unix seconds, never later than the listing;
	// 0 when it cannot be read. The box wrote it: it orders and labels rows,
	// and decides nothing.
	When    int64
	Counted bool // Ahead was read
}

// BoxBranchList is clone_of's box/* branches against its base (BaseBranch: main, else master).
type BoxBranchList struct {
	Base      string      // "" when neither main nor master exists; the lists are then empty
	BaseSha   string      // Base's commit id when it was listed
	Ahead     []BoxBranch // not merged into Base, at most maxAhead, newest first (When), then by name
	Merged    []BoxBranch // already merged into Base, at most maxMerged, sorted by name; Ahead is 0
	Skipped   int         // box/* refs whose name fails ValidBranch or whose tip is not a commit id: counted, never listed or passed to git
	CutAhead  bool        // more than maxAhead branches not merged: Ahead is the newest maxAhead
	CutMerged bool        // more than maxMerged merged branches: Merged stops at maxMerged
}

const boxRefPrefix = "refs/heads/box/"

// maxNotMergedRead bounds what ListBoxBranches reads of the not-merged side
// before it keeps the newest: git lists by name and may not sort by date (see
// there), so a smaller bound could leave out the newest branch.
const maxNotMergedRead = 5000

// ListBoxBranches lists the box/* branches of clone_of, split into those with
// commits Base lacks and those already merged into it. It runs host git in the
// user's repo, so every call is CleanEnv + hardened, and a ref name reaches a
// git argument only after ValidBranch passed it (and after --end-of-options).
// The not-merged side lists at most maxAhead branches and the merged side at
// most maxMerged (both must be positive). Past maxAhead the newest are kept, of
// the first maxNotMergedRead by name; past maxMerged the first by name.
//
// counts is how many of the newest Ahead branches get a commit count, one
// `rev-list` per branch, by commit ids, so the count is of the tip that is
// listed even when the ref moves meanwhile. A count is best effort
// (boxCountBudget): a row without one has Counted false, and the list stands.
//
// The dates are read with %(committerdate:unix) and sorted here, never with
// git's --sort: --sort=-committerdate fails the whole list (exit 128) when one
// commit carries a date git cannot parse (measured, git 2.43), and a box writes
// its commits' dates.
func ListBoxBranches(ctx context.Context, g Git, of string, maxAhead, maxMerged, counts int) (BoxBranchList, error) {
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
	now := time.Now().Unix()
	// side lists one side by name, at most max branches.
	side := func(flag string, max int) (list []BoxBranch, cut bool, err error) {
		out, err := g.Run(ctx, of, CleanEnv(), hardened("for-each-ref", "--count="+strconv.Itoa(max+1),
			flag+"=refs/heads/"+base, "--format=%(refname) %(objectname) %(committerdate:unix)", boxRefPrefix)...)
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
			ref, rest, ok := strings.Cut(l, " ")
			tip, date, _ := strings.Cut(rest, " ")
			name, isBox := strings.CutPrefix(ref, boxRefPrefix)
			if !ok || !isBox || ValidBranch(name) != nil || !shaRE.MatchString(tip) {
				res.Skipped++
				continue
			}
			list = append(list, BoxBranch{Name: name, Tip: tip, When: boxDate(date, now)})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
		return list, cut, nil
	}
	ahead, cutA, err := side("--no-merged", max(maxAhead, maxNotMergedRead))
	if err != nil {
		return BoxBranchList{}, err
	}
	merged, cutM, err := side("--merged", maxMerged)
	if err != nil {
		return BoxBranchList{}, err
	}
	slices.SortStableFunc(ahead, func(a, b BoxBranch) int { return cmp.Compare(b.When, a.When) }) // by name already
	if len(ahead) > maxAhead {
		ahead, cutA = ahead[:maxAhead], true
	}
	res.Merged, res.CutAhead, res.CutMerged = merged, cutA, cutM
	countCtx, cancel := context.WithTimeout(ctx, boxCountBudget)
	defer cancel()
	for i, b := range ahead {
		if i < counts {
			b.Ahead, b.Counted = aheadCount(countCtx, g, of, baseSha, b.Tip)
		}
		res.Ahead = append(res.Ahead, b)
	}
	return res, nil
}

// boxCountBudget is the time all the commit counts of one list have. A count
// walks a history the box wrote, as long as it likes, and the list with its
// Review and Delete must not wait on it or fail with it.
var boxCountBudget = 3 * time.Second

// aheadCount is how many commits tip has that baseSha lacks; false when it
// cannot be told in ctx. An answer is kept (boxCounts), so a page that polls
// gets further each time and does not count twice.
func aheadCount(ctx context.Context, g Git, of, baseSha, tip string) (int, bool) {
	k := countKey{of, baseSha, tip}
	if n, ok := boxCounts.get(k); ok {
		return n, true
	}
	if ctx.Err() != nil {
		return 0, false
	}
	out, err := g.Run(ctx, of, CleanEnv(), hardened("rev-list", "--count", "--end-of-options", baseSha+".."+tip)...)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || n < 0 {
		return 0, false
	}
	boxCounts.put(k, n)
	return n, true
}

// maxCountCache bounds boxCounts; a full cache is emptied.
const maxCountCache = 2000

// countKey is one commit count: two commits fix it.
type countKey struct{ of, base, tip string }

type countCache struct {
	mu sync.Mutex
	m  map[countKey]int
}

var boxCounts countCache

func (c *countCache) get(k countKey) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.m[k]
	return n, ok
}

func (c *countCache) put(k countKey, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= maxCountCache {
		c.m = map[countKey]int{}
	}
	c.m[k] = n
}

// boxDate is a %(committerdate:unix) as BoxBranch.When. git prints nothing for a
// date it cannot represent and 0 for one it cannot parse: both are 0, unknown.
// A date past now is now: a future one, and one before 1970, which git prints
// wrapped, as a number near 2^64.
func boxDate(s string, now int64) int64 {
	n, err := strconv.ParseUint(s, 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange):
		return now
	case err != nil:
		return 0
	case n > uint64(now):
		return now
	}
	return int64(n)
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

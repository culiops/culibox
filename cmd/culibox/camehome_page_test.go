package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/handback"
	"github.com/culiops/culibox/internal/web"
)

// writeDeletedList writes of's deleted list as the clone package keeps it, so a
// test can set what only a return would (Gone).
func writeDeletedList(t *testing.T, dataDir, of string, list ...clone.DeletedBranch) {
	t.Helper()
	key, err := clone.CopyKey(of)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dataDir, "clone-deleted")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"v": 1, "deleted": list})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, key+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func aheadList(n int) clone.BoxBranchList {
	l := clone.BoxBranchList{Base: "main", BaseSha: tipM}
	for i := range n {
		l.Ahead = append(l.Ahead, clone.BoxBranch{Name: fmt.Sprintf("b%03d", i), Tip: fmt.Sprintf("%040x", i+1), Ahead: 3, When: int64(1000 - i)})
	}
	return l
}

func TestCameHomeDetailsAndChecksOnlyForTheNewest50(t *testing.T) {
	f := newCameHomeFix(t, "")
	l := aheadList(60)
	f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) { return l, nil }
	var mu sync.Mutex
	checked := map[string]bool{}
	f.c.jobs.check = func(_ context.Context, _, _, tip string) (clone.OnBase, error) {
		mu.Lock()
		defer mu.Unlock()
		checked[tip] = true
		return clone.OnBaseWaiting, fmt.Errorf("not decided")
	}
	// A verdict an earlier page load cached counts for any row.
	f.c.jobs.mu.Lock()
	f.c.jobs.store(onBaseKey{f.of, tipM, l.Ahead[55].Tip}, clone.OnBaseSame)
	f.c.jobs.mu.Unlock()

	v, err := f.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(checked) != 50 {
		t.Errorf("checks started for %d tips, want the 50 newest only", len(checked))
	}
	if v.Unchecked != 50 {
		t.Errorf("unchecked = %d, want 50", v.Unchecked)
	}
	if len(v.Branches) != 59 || len(v.OnBase) != 1 || v.OnBase[0].Branch != "b055" {
		t.Fatalf("%d rows, on base %+v", len(v.Branches), v.OnBase)
	}
	for i, b := range v.Branches {
		if b.Branch != l.Ahead[i].Name && i < 50 {
			t.Fatalf("row %d is %q: the order of the listing is kept", i, b.Branch)
		}
		detail := i < 50
		if b.Details != detail || (b.Ahead != 0) != detail || (b.HostFiles != nil) != detail || b.Review == "" || b.Tip == "" || b.When == 0 {
			t.Fatalf("row %d = %+v, want details %v", i, b, detail)
		}
	}
}

func TestCameHomeListReads500AndCounts50WithRealGit(t *testing.T) {
	d := newDeleteFix(t)
	d.c.list = newCameHome(d.c.hooks, d.c.flagged).list
	main := d.git(t, "rev-parse", "main")
	work := d.tip(t, "w")
	for i := range 52 {
		d.git(t, "branch", fmt.Sprintf("box/n%02d", i), work)
	}
	d.git(t, "checkout", "-q", "box/n00")
	v, err := d.c.Branches(context.Background(), "cl")
	d.git(t, "checkout", "-q", main)
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	details := 0
	for _, b := range v.Branches {
		if b.Details {
			details++
		}
		if b.CheckedOut != (b.Branch == "n00") || b.Tip != work || b.When == 0 {
			t.Fatalf("row %+v", b)
		}
	}
	if len(v.Branches) != 53 || details != 50 || v.Cut {
		t.Fatalf("%d rows, %d with details, cut %v", len(v.Branches), details, v.Cut)
	}
}

func TestCameHomeListShowsDeletedBranchesTheHostLacks(t *testing.T) {
	d := newDeleteFix(t)
	d.c.hooks.dataDir = t.TempDir()
	at := time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC)
	writeDeletedList(t, d.c.hooks.dataDir, d.repo,
		clone.DeletedBranch{Branch: "gone", Tip: tipA, At: at},
		clone.DeletedBranch{Branch: "back", Tip: d.tip(t, "w"), At: at}, // the host has this tip
		clone.DeletedBranch{Branch: "later", Tip: tipB, At: at.Add(time.Hour)})
	v, err := d.c.Branches(context.Background(), "cl")
	if err != nil || v.DeletedError != "" {
		t.Fatalf("%v %q", err, v.DeletedError)
	}
	want := []web.CameHomeDeletedBranch{
		{Branch: "later", Tip: tipB, At: "2026-12-23T02:02:03Z"},
		{Branch: "gone", Tip: tipA, At: "2026-12-23T01:02:03Z"},
	}
	if !slices.Equal(v.Deleted, want) {
		t.Fatalf("deleted = %+v, want %+v", v.Deleted, want)
	}

	// The host check cannot run (no stdin git): every entry is shown.
	d.c.hooks.env.Git = nopGit{}
	d.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) {
		return clone.BoxBranchList{Base: "main"}, nil
	}
	if v, _ = d.c.Branches(context.Background(), "cl"); len(v.Deleted) != 3 {
		t.Fatalf("with the host check failing: %+v", v.Deleted)
	}
}

func TestCameHomeUnreadableDeletedListIsItsOwnError(t *testing.T) {
	d := newDeleteFix(t)
	d.c.hooks.dataDir = t.TempDir()
	key, _ := clone.CopyKey(d.repo)
	dir := filepath.Join(d.c.hooks.dataDir, "clone-deleted")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, key+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := d.c.Branches(context.Background(), "cl")
	if err != nil || v.Error != "" {
		t.Fatalf("%v %q", err, v.Error)
	}
	if v.DeletedError == "" || v.Deleted == nil || len(v.Deleted) != 0 {
		t.Fatalf("deleted %+v error %q", v.Deleted, v.DeletedError)
	}
}

// A record that spells the repo through a symlink still flags the row, as the
// delete of it will refuse.
func TestCameHomeFlagsMatchTheRepoByResolvedPath(t *testing.T) {
	d := newDeleteFix(t)
	d.c.list = newCameHome(d.c.hooks, d.c.flagged).list
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(d.repo, link); err != nil {
		t.Fatal(err)
	}
	if _, err := d.c.flagged.store.Merge(handback.CloneKey(link, "w"),
		handback.Record{Kind: handback.KindClone, CloneOf: link, Branch: "box/w"}, time.Unix(1, 0),
		handback.Report{Flags: []handback.Flag{{Path: "a"}}}); err != nil {
		t.Fatal(err)
	}
	v, err := d.c.Branches(context.Background(), "cl")
	if err != nil || len(v.Branches) != 1 || v.Branches[0].Flagged != 1 {
		t.Fatalf("%v %+v", err, v.Branches)
	}
}

// Two spellings of one repo make two records of one branch. The row counts both
// and opens the newest that has flags: a record with fewer or none never hides
// one that has some.
func TestCameHomeCombinesTheRecordsOfOneBranch(t *testing.T) {
	d := newDeleteFix(t)
	d.c.list = newCameHome(d.c.hooks, d.c.flagged).list
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(d.repo, link); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	add := func(name, of, branch string, at int64, rep handback.Report) {
		t.Helper()
		rec, err := d.c.flagged.store.Merge(handback.CloneKey(of, branch),
			handback.Record{Kind: handback.KindClone, CloneOf: of, Branch: "box/" + branch}, time.Unix(at, 0), rep)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = rec.ID
	}
	two := handback.Report{Flags: []handback.Flag{{Path: "a"}, {Path: "b"}}}
	one := handback.Report{Flags: []handback.Flag{{Path: "c"}}}
	none := handback.Report{Truncated: "stopped early"} // listed, with no flags
	for _, b := range []string{"w", "m1"} {
		add(b+" two", d.repo, b, 100, two)
		add(b+" one", link, b, 200, one)
	}
	third := filepath.Join(t.TempDir(), "third")
	if err := os.Symlink(d.repo, third); err != nil {
		t.Fatal(err)
	}
	add("w none", third, "w", 300, none)

	v, err := d.c.Branches(context.Background(), "cl")
	if err != nil || len(v.Branches) != 1 {
		t.Fatalf("%v %+v", err, v.Branches)
	}
	if b := v.Branches[0]; b.Flagged != 3 || b.Record != ids["w one"] {
		t.Errorf("row flagged %d record %q, want 3 and %q", b.Flagged, b.Record, ids["w one"])
	}
	i := slices.IndexFunc(v.OnBase, func(e web.CameHomeOnBase) bool { return e.Branch == "m1" })
	if i < 0 || v.OnBase[i].Flagged != 3 {
		t.Errorf("on base %+v", v.OnBase)
	}
}

// A row outside the newest ones was not looked at, and says so: the commit date
// that puts it there is the box's.
func TestCameHomeSaysHowManyRowsWereNotChecked(t *testing.T) {
	for n, want := range map[int]int{3: 0, 60: 10} {
		f := newCameHomeFix(t, "")
		l := aheadList(n)
		f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) { return l, nil }
		v, err := f.c.Branches(context.Background(), "cl")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(v)
		if v.Undetailed != want || !strings.Contains(string(raw), fmt.Sprintf(`"undetailed":%d`, want)) {
			t.Errorf("%d branches: undetailed %d, want %d", n, v.Undetailed, want)
		}
		if got := strings.Count(string(raw), `"details":false`); got != want {
			t.Errorf("%d branches: %d rows send details false, want %d", n, got, want)
		}
	}
}

// A list the time ran out on says so, whichever rows it hit: the page then asks
// again. Rows past the newest ones are never looked at, so they do not count.
func TestCameHomeSaysTheListIsNotFinished(t *testing.T) {
	counted := func(n int) clone.BoxBranchList {
		l := aheadList(n)
		l.BaseSha = strings.Repeat("9", 40)
		for i := range l.Ahead {
			l.Ahead[i].Counted = true
		}
		return l
	}
	same := func(context.Context, string, string, string) (clone.OnBase, error) { return clone.OnBaseWaiting, nil }
	uncounted := counted(3)
	uncounted.Ahead[1].Counted = false
	for name, tc := range map[string]struct {
		list clone.BoxBranchList
		slow int // the host-files check that runs out of time, 0 none
		want bool
	}{
		"complete":               {list: counted(3)},
		"rows past the newest":   {list: counted(60)},
		"a commit count is late": {list: uncounted, want: true},
		"the last files check":   {list: counted(3), slow: 3, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCameHomeFix(t, "")
			f.c.list = func(context.Context, clone.Git, string) (clone.BoxBranchList, error) { return tc.list, nil }
			f.c.jobs.check = same
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			f.c.review.list = func(context.Context, clone.Git, string, string, string, string, clone.HostFileLimits) clone.HostFiles {
				if calls++; calls == tc.slow {
					cancel()
					return clone.HostFiles{Error: "stopped"}
				}
				return clone.HostFiles{}
			}
			v, err := f.c.Branches(ctx, "cl")
			if err != nil || v.Error != "" {
				t.Fatalf("%v %q", err, v.Error)
			}
			if v.Unfinished != tc.want {
				t.Errorf("unfinished %v, want %v (unchecked %d)", v.Unfinished, tc.want, v.Unchecked)
			}
		})
	}
}

// A check of host files that runs out of time leaves its rows not checked, and
// the list is served.
func TestCameHomeSlowHostFilesLeaveRowsUnchecked(t *testing.T) {
	d := newDeleteFix(t)
	d.c.list = newCameHome(d.c.hooks, d.c.flagged).list
	d.c.review.list = func(ctx context.Context, _ clone.Git, _, _, _, _ string, _ clone.HostFileLimits) clone.HostFiles {
		<-ctx.Done()
		return clone.HostFiles{Error: "stopped"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	v, err := d.c.Branches(ctx, "cl")
	if err != nil || v.Error != "" || len(v.Branches) == 0 {
		t.Fatalf("err %v, view error %q, %d rows", err, v.Error, len(v.Branches))
	}
	for _, b := range v.Branches {
		if b.Details || b.HostFiles != nil || b.Edited != nil || b.Ahead != 0 {
			t.Errorf("%s: %+v", b.Branch, b)
		}
	}
	if v.Undetailed != len(v.Branches) {
		t.Errorf("undetailed %d of %d", v.Undetailed, len(v.Branches))
	}
}

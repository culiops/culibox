package web

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countNameWalks replaces the walk hook with one that counts its calls and
// lets a test change the bounds; the real walk still runs.
func countNameWalks(t *testing.T, tweak func(*walkBounds)) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	old := nameWalk
	nameWalk = func(b walkBounds) ([]indexEntry, bool, []indexEntry, bool) {
		n.Add(1)
		if tweak != nil {
			tweak(&b)
		}
		return walkTree(b)
	}
	t.Cleanup(func() { nameWalk = old })
	return &n
}

// nameTestClock is a clock a test moves by hand.
type nameTestClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *nameTestClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *nameTestClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newNameTestServer(t *testing.T) (*Server, string, *nameTestClock) {
	t.Helper()
	s, home, _ := hostGitServer(t)
	clk := &nameTestClock{t: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	s.now = clk.now
	return s, home, clk
}

func TestNameIndexFindsByNameAndSuffix(t *testing.T) {
	s, home, _ := newNameTestServer(t)
	root := filepath.Join(home, "proj")
	mustMkdirAll(t, filepath.Join(root, ".git"))
	mustWrite(t, filepath.Join(root, "a", "x.md"))
	mustWrite(t, filepath.Join(root, "b", "c", "x.md"))
	mustWrite(t, filepath.Join(root, "b", "other.md"))

	snap := s.nameSnapshot(root, false)
	if got, want := snap.byNameOf("x.md"), []string{"a/x.md", "b/c/x.md"}; !slices.Equal(got, want) {
		t.Fatalf("byNameOf(x.md) = %v, want %v", got, want)
	}
	if got, want := snap.bySuffix("c/x.md"), []string{"b/c/x.md"}; !slices.Equal(got, want) {
		t.Fatalf("bySuffix(c/x.md) = %v, want %v", got, want)
	}
	if got, want := snap.bySuffix("x.md"), []string{"a/x.md", "b/c/x.md"}; !slices.Equal(got, want) {
		t.Fatalf("bySuffix(x.md) = %v, want %v", got, want)
	}
	// A suffix must start at a folder boundary: "ther.md" is not "other.md".
	if got := snap.bySuffix("ther.md"); len(got) != 0 {
		t.Fatalf("bySuffix(ther.md) = %v, want none", got)
	}
	if got := snap.bySuffix("a/c/x.md"); len(got) != 0 {
		t.Fatalf("bySuffix(a/c/x.md) = %v, want none", got)
	}
	if got := snap.byNameOf("nope.md"); len(got) != 0 {
		t.Fatalf("byNameOf(nope.md) = %v, want none", got)
	}
	if snap.root != root || snap.truncated {
		t.Fatalf("root = %q truncated = %v", snap.root, snap.truncated)
	}
}

func TestNameIndexSkipsNestedLinkedWorktree(t *testing.T) {
	s, home, _ := newNameTestServer(t)
	top := filepath.Join(home, "proj")
	mustMkdirAll(t, filepath.Join(top, ".git"))
	mustWrite(t, filepath.Join(top, "web", "app.css"))
	wt := filepath.Join(top, ".claude", "worktrees", "wt1")
	linkedWorktreeFile(t, wt, top, "wt1")
	mustWrite(t, filepath.Join(wt, "web", "app.css"))
	mustWrite(t, filepath.Join(wt, "web", "only-in-wt.css"))

	snap := s.nameSnapshot(top, false)
	if got, want := snap.byNameOf("app.css"), []string{"web/app.css"}; !slices.Equal(got, want) {
		t.Fatalf("byNameOf(app.css) = %v, want %v (the linked worktree's copy must not be indexed)", got, want)
	}
	if got := snap.byNameOf("only-in-wt.css"); len(got) != 0 {
		t.Fatalf("a linked worktree's file is indexed: %v", got)
	}
	// A walk rooted at the worktree still covers it.
	wsnap := s.nameSnapshot(wt, false)
	if got, want := wsnap.byNameOf("app.css"), []string{"web/app.css"}; !slices.Equal(got, want) {
		t.Fatalf("an index rooted at a worktree = %v, want %v", got, want)
	}
}

func TestNameIndexRebuildsOnMissAfter2s(t *testing.T) {
	s, home, clk := newNameTestServer(t)
	root := filepath.Join(home, "proj")
	mustMkdirAll(t, filepath.Join(root, ".git"))
	mustWrite(t, filepath.Join(root, "old.md"))
	builds := countNameWalks(t, nil)

	first := s.nameSnapshot(root, false)
	mustWrite(t, filepath.Join(root, "docs", "new.md"))

	clk.advance(1900 * time.Millisecond)
	if got := s.nameSnapshot(root, true); got != first {
		t.Fatal("a miss under 2 s after the build must return the same snapshot")
	}
	if got := s.nameSnapshot(root, false); got != first {
		t.Fatal("a plain call must return the cached snapshot")
	}
	if len(first.byNameOf("new.md")) != 0 {
		t.Fatal("the first snapshot must not hold the new file")
	}

	clk.advance(200 * time.Millisecond) // 2.1 s old
	if got := s.nameSnapshot(root, false); got != first {
		t.Fatal("without onMiss a 2.1 s old snapshot is still served")
	}
	second := s.nameSnapshot(root, true)
	if second == first {
		t.Fatal("a miss on a snapshot older than 2 s must rebuild")
	}
	if got, want := second.byNameOf("new.md"), []string{"docs/new.md"}; !slices.Equal(got, want) {
		t.Fatalf("the rebuilt snapshot byNameOf(new.md) = %v, want %v", got, want)
	}
	if n := builds.Load(); n != 2 {
		t.Fatalf("walks = %d, want 2", n)
	}
	// At most once per 2 s: another miss right away reuses the rebuilt one.
	if got := s.nameSnapshot(root, true); got != second {
		t.Fatal("a second miss inside 2 s of the rebuild must not rebuild again")
	}
	if n := builds.Load(); n != 2 {
		t.Fatalf("walks = %d, want 2", n)
	}
}

func TestNameIndexRebuildsAfter60s(t *testing.T) {
	s, home, clk := newNameTestServer(t)
	root := filepath.Join(home, "proj")
	mustMkdirAll(t, filepath.Join(root, ".git"))
	mustWrite(t, filepath.Join(root, "old.md"))
	builds := countNameWalks(t, nil)

	first := s.nameSnapshot(root, false)
	mustWrite(t, filepath.Join(root, "new.md"))

	clk.advance(59 * time.Second)
	if got := s.nameSnapshot(root, false); got != first {
		t.Fatal("a 59 s old snapshot is still served")
	}
	clk.advance(2 * time.Second)
	second := s.nameSnapshot(root, false)
	if second == first {
		t.Fatal("a snapshot older than 60 s must be rebuilt")
	}
	if len(second.byNameOf("new.md")) != 1 {
		t.Fatalf("the rebuilt snapshot lacks new.md: %v", second.byName)
	}
	if n := builds.Load(); n != 2 {
		t.Fatalf("walks = %d, want 2", n)
	}
}

func TestNameIndexSingleFlight(t *testing.T) {
	s, home, _ := hostGitServer(t)
	root := filepath.Join(home, "proj")
	mustMkdirAll(t, filepath.Join(root, ".git"))
	mustWrite(t, filepath.Join(root, "x.md"))

	var walks atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	old := nameWalk
	nameWalk = func(b walkBounds) ([]indexEntry, bool, []indexEntry, bool) {
		walks.Add(1)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return walkTree(b)
	}
	t.Cleanup(func() { nameWalk = old })

	const callers = 10
	snaps := make([]*nameSnap, callers)
	var arrived, done sync.WaitGroup
	arrived.Add(callers)
	done.Add(callers)
	for i := range callers {
		go func() {
			defer done.Done()
			arrived.Done()
			snaps[i] = s.nameSnapshot(root, i%2 == 0)
		}()
	}
	// One caller is inside the walk, held. Every goroutine has started; a
	// caller that would start a second walk has had the whole time the first
	// one was held to do it (the walk count is read after release, too).
	<-entered
	arrived.Wait()
	runtime.Gosched()
	close(release)
	done.Wait()

	if n := walks.Load(); n != 1 {
		t.Fatalf("walks = %d, want exactly 1", n)
	}
	for i, sn := range snaps {
		if sn == nil || sn != snaps[0] || len(sn.byNameOf("x.md")) != 1 {
			t.Fatalf("caller %d got %p, want the one shared snapshot %p", i, sn, snaps[0])
		}
	}
}

func TestNameIndexColdRootDoesNotBlockOtherRoots(t *testing.T) {
	s, home, _ := hostGitServer(t)
	slow := filepath.Join(home, "slow")
	fast := filepath.Join(home, "fast")
	for _, r := range []string{slow, fast} {
		mustMkdirAll(t, filepath.Join(r, ".git"))
		mustWrite(t, filepath.Join(r, "x.md"))
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	old := nameWalk
	nameWalk = func(b walkBounds) ([]indexEntry, bool, []indexEntry, bool) {
		if b.root == slow {
			close(entered)
			<-release
		}
		return walkTree(b)
	}
	t.Cleanup(func() { nameWalk = old })

	done := make(chan *nameSnap)
	go func() { done <- s.nameSnapshot(slow, false) }()
	<-entered
	got := make(chan *nameSnap)
	go func() { got <- s.nameSnapshot(fast, false) }()
	select {
	case sn := <-got:
		if len(sn.byNameOf("x.md")) != 1 {
			t.Fatalf("fast root index = %v", sn.byName)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a cold root's build blocked another root")
	}
	close(release)
	<-done
}

func TestNameIndexLRU16(t *testing.T) {
	s, home, _ := newNameTestServer(t)
	builds := countNameWalks(t, nil)
	roots := make([]string, maxNameIndexes+1)
	for i := range roots {
		roots[i] = filepath.Join(home, fmt.Sprintf("r%02d", i))
		mustMkdirAll(t, filepath.Join(roots[i], ".git"))
		mustWrite(t, filepath.Join(roots[i], "x.md"))
	}
	for _, r := range roots[:maxNameIndexes] {
		s.nameSnapshot(r, false)
	}
	if n := builds.Load(); n != maxNameIndexes {
		t.Fatalf("walks = %d, want %d", n, maxNameIndexes)
	}
	// Use roots[0] again so roots[1] is the least recently used.
	s.nameSnapshot(roots[0], false)
	s.nameSnapshot(roots[maxNameIndexes], false) // the 17th
	if n := builds.Load(); n != maxNameIndexes+1 {
		t.Fatalf("walks = %d, want %d", n, maxNameIndexes+1)
	}
	s.nameSnapshot(roots[0], false) // kept
	for _, r := range roots[2:] {
		s.nameSnapshot(r, false) // kept
	}
	if n := builds.Load(); n != maxNameIndexes+1 {
		t.Fatalf("a recently used index was evicted: walks = %d, want %d", n, maxNameIndexes+1)
	}
	s.nameSnapshot(roots[1], false) // evicted: built again
	if n := builds.Load(); n != maxNameIndexes+2 {
		t.Fatalf("the least recently used index was not evicted: walks = %d, want %d", n, maxNameIndexes+2)
	}
}

func TestNameIndexTruncated(t *testing.T) {
	s, home, _ := newNameTestServer(t)
	small := filepath.Join(home, "small")
	big := filepath.Join(home, "big")
	for _, r := range []string{small, big} {
		mustMkdirAll(t, filepath.Join(r, ".git"))
	}
	mustWrite(t, filepath.Join(small, "a.md"))
	for i := range 5 {
		mustWrite(t, filepath.Join(big, fmt.Sprintf("f%d.md", i)))
	}
	// Lower the cap through the hook, as the brief asks.
	countNameWalks(t, func(b *walkBounds) { b.maxPaths = 3 })

	if snap := s.nameSnapshot(small, false); snap.truncated {
		t.Fatal("a checkout under the cap must not be truncated")
	}
	snap := s.nameSnapshot(big, false)
	if !snap.truncated {
		t.Fatal("truncated must be set when the walk hit its cap")
	}
	n := 0
	for _, v := range snap.byName {
		n += len(v)
	}
	if n != 3 {
		t.Fatalf("indexed %d files, want 3", n)
	}
}

// A checkout's own index lifts the per-top-level cap; any other root keeps it,
// and the home skip list still applies below home.
func TestNameIndexBounds(t *testing.T) {
	s, home, _ := newNameTestServer(t)
	var got []walkBounds
	var mu sync.Mutex
	old := nameWalk
	nameWalk = func(b walkBounds) ([]indexEntry, bool, []indexEntry, bool) {
		mu.Lock()
		got = append(got, b)
		mu.Unlock()
		return walkTree(b)
	}
	t.Cleanup(func() { nameWalk = old })

	co := filepath.Join(home, "co")
	plain := filepath.Join(home, ".claude", "plain")
	mustMkdirAll(t, filepath.Join(co, ".git"))
	mustMkdirAll(t, plain)
	s.nameSnapshot(co, false)
	s.nameSnapshot(plain, false)
	if len(got) != 2 {
		t.Fatalf("walks = %d", len(got))
	}
	if b := got[0]; b.maxPaths != maxIndexPaths || b.maxPerRoot != maxIndexPaths || b.maxDepth != maxIndexDepth || b.budget != preferIndexBudget || b.relPrefix != "co" || b.noRelSkip {
		t.Fatalf("checkout bounds = %+v", b)
	}
	if b := got[1]; b.maxPerRoot != maxPerRootPaths || b.relPrefix != ".claude/plain" || b.noRelSkip {
		t.Fatalf("plain folder bounds = %+v", b)
	}
}

func nameCacheLen(s *Server) int {
	s.nameIdx.mu.Lock()
	defer s.nameIdx.mu.Unlock()
	return len(s.nameIdx.entries)
}

func TestNameIndexOutsideEveryRootIsEmptyAndNotCached(t *testing.T) {
	s, home, _ := newNameTestServer(t)
	live := filepath.Join(home, "live")
	mustMkdirAll(t, filepath.Join(live, ".git"))
	mustWrite(t, filepath.Join(live, "x.md"))
	s.nameSnapshot(live, false)
	builds := countNameWalks(t, nil)
	before := nameCacheLen(s)

	// More refused roots than the cache has slots: none may evict the live one.
	for range maxNameIndexes + 4 {
		outside := t.TempDir()
		mustWrite(t, filepath.Join(outside, "x.md"))
		snap := s.nameSnapshot(outside, false)
		if snap == nil || len(snap.byNameOf("x.md")) != 0 {
			t.Fatalf("a folder outside every served root must index nothing: %+v", snap)
		}
	}
	if builds.Load() != 0 {
		t.Fatal("a folder outside every served root must not be walked")
	}
	if got := nameCacheLen(s); got != before {
		t.Fatalf("cache entries = %d, want %d: a refused root took a slot", got, before)
	}
	if got := s.nameSnapshot(live, false); len(got.byNameOf("x.md")) != 1 || builds.Load() != 0 {
		t.Fatal("the live index was evicted by refused roots")
	}
}

func TestNameIndexRefusesHomeAndSkippedRoots(t *testing.T) {
	s, home, _ := newNameTestServer(t)
	refused := []string{
		home,
		filepath.Join(home, ".claude", "projects"),
		filepath.Join(home, ".claude", "projects", "x"),
		filepath.Join(home, ".config", "gh"),
		filepath.Join(home, "proj", "node_modules"),
		filepath.Join(home, "proj", "node_modules", "pkg"),
	}
	for _, r := range refused {
		mustWrite(t, filepath.Join(r, "secret.md"))
	}
	// The same folders are walkable where the rule does not apply, so a refusal
	// above is the rule and not an empty or unreadable folder.
	ok := filepath.Join(home, ".claude", "skills")
	mustMkdirAll(t, filepath.Join(ok, ".git"))
	mustWrite(t, filepath.Join(ok, "secret.md"))
	builds := countNameWalks(t, nil)

	for _, r := range refused {
		for _, onMiss := range []bool{false, true} {
			snap := s.nameSnapshot(r, onMiss)
			if snap == nil || len(snap.byName) != 0 {
				t.Errorf("%s: want an empty snapshot, got %v", r, snap.byName)
			}
		}
	}
	if n := builds.Load(); n != 0 {
		t.Fatalf("a refused root was walked %d times", n)
	}
	if got := nameCacheLen(s); got != 0 {
		t.Fatalf("refused roots took %d cache slots", got)
	}
	if got := s.nameSnapshot(ok, false).byNameOf("secret.md"); len(got) != 1 {
		t.Fatalf("a root the rule does not cover must be walked: %v", got)
	}
}

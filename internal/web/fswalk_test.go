package web

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Task 13 (security review): the walk behind the name index and Go to file never follows what a box swaps into its
// tree, never blocks on it, and stops at its budget; the index skips what the caller may not see and bounds its bytes.

// nameBounds are the bounds a name index walks root with.
func nameBounds(root string) walkBounds {
	return walkBounds{root: root, maxPaths: maxIndexPaths, maxPerRoot: maxIndexPaths, maxDepth: maxIndexDepth, budget: preferIndexBudget, noRelSkip: true}
}

// onWalkOpen sets walkOpenHook for the test's life; swap runs once, for the folder at dir.
func onWalkOpen(t *testing.T, dir string, swap func()) *bool {
	t.Helper()
	called := new(bool)
	var once sync.Once
	walkOpenHook = func(p string) {
		if p == dir {
			once.Do(func() { *called = true; swap() })
		}
	}
	t.Cleanup(func() { walkOpenHook = nil })
	return called
}

// walkWithin runs walkTree(b) and fails the test when it has not returned within two seconds.
func walkWithin(t *testing.T, b walkBounds) []indexEntry {
	t.Helper()
	done := make(chan []indexEntry, 1)
	go func() {
		files, _, _, _ := walkTree(b)
		done <- files
	}()
	select {
	case files := <-done:
		return files
	case <-time.After(2 * time.Second):
		t.Fatal("the walk blocked")
		return nil
	}
}

func relsOf(files []indexEntry) []string {
	var out []string
	for _, f := range files {
		out = append(out, filepath.ToSlash(f.rel))
	}
	return out
}

// swapFixture is a checkout with a folder b the walk is about to enter, and a folder outside the walk root holding
// a file the walk must never list.
func swapFixture(t *testing.T) (root, b, outside string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(home, "proj")
	mustMkdirAll(t, filepath.Join(root, ".git"))
	mustWrite(t, filepath.Join(root, "a", "keep.md"))
	b = filepath.Join(root, "b")
	mustWrite(t, filepath.Join(b, "inner.md"))
	mustWrite(t, filepath.Join(root, "c", "after.md"))
	outside = filepath.Join(home, "data")
	mustWrite(t, filepath.Join(outside, "z", "cookie.secret"))
	return root, b, outside
}

// A folder swapped for a link between the listing of its parent and its open: the walk does not enter it, and
// lists nothing of the target.
func TestWalkSwappedFolderForLinkIsNotEntered(t *testing.T) {
	root, b, outside := swapFixture(t)
	called := onWalkOpen(t, b, func() {
		if err := os.Rename(b, filepath.Join(filepath.Dir(root), "b-moved")); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(outside, b); err != nil {
			t.Error(err)
		}
	})
	got := relsOf(walkWithin(t, nameBounds(root)))
	if !*called {
		t.Fatal("the hook never ran: the walk did not reach b")
	}
	for _, r := range got {
		if strings.Contains(r, "cookie.secret") {
			t.Fatalf("the walk listed the link's target: %v", got)
		}
	}
	if !slicesHas(got, "a/keep.md") || !slicesHas(got, "c/after.md") {
		t.Fatalf("the walk lost the folders around b: %v", got)
	}
}

// The same swap for a FIFO: opening it as a folder neither blocks nor lists anything.
func TestWalkSwappedFolderForFIFODoesNotBlock(t *testing.T) {
	root, b, _ := swapFixture(t)
	called := onWalkOpen(t, b, func() {
		if err := os.Rename(b, filepath.Join(filepath.Dir(root), "b-moved")); err != nil {
			t.Error(err)
		}
		if err := syscall.Mkfifo(b, 0o644); err != nil {
			t.Error(err)
		}
	})
	got := relsOf(walkWithin(t, nameBounds(root)))
	if !*called {
		t.Fatal("the hook never ran: the walk did not reach b")
	}
	if !slicesHas(got, "a/keep.md") || !slicesHas(got, "c/after.md") {
		t.Fatalf("the walk lost the folders around b: %v", got)
	}
}

// A parent of the name index's root replaced by a link after the root was judged by its path: the walk follows no
// link on the way to its root either.
func TestNameIndexRootBelowALinkIsNotWalked(t *testing.T) {
	s, home, _ := newNameTestServer(t)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mustMkdirAll(t, filepath.Join(outside, "proj", ".git"))
	mustWrite(t, filepath.Join(outside, "proj", "z", "cookie.secret"))
	mustSymlink(t, outside, filepath.Join(home, "via"))
	snap := s.nameSnapshot(filepath.Join(home, "via", "proj"), false)
	if got := snap.byNameOf("cookie.secret"); len(got) != 0 {
		t.Fatalf("the index walked through a link above its root: %v", got)
	}
}

// A bounded flip race: a folder flips between itself and a link to a folder outside the root while the index is
// built again and again. No build may list the target.
func TestWalkFlipRaceNeverListsTheTarget(t *testing.T) {
	root, b, outside := swapFixture(t)
	// Files listed between b's listing and its open widen the window the race needs.
	for i := 0; i < 200; i++ {
		mustWrite(t, filepath.Join(root, "a", fmt.Sprintf("f%03d.md", i)))
	}
	parked := filepath.Join(filepath.Dir(root), "b-parked")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			os.Rename(b, parked)
			os.Symlink(outside, b)
			os.Remove(b)
			os.Rename(parked, b)
		}
	}()
	defer func() { close(stop); wg.Wait() }()
	for i := 0; i < 300; i++ {
		for _, r := range relsOf(walkWithin(t, nameBounds(root))) {
			if strings.Contains(r, "cookie.secret") {
				t.Fatalf("build %d listed the link's target: %s", i, r)
			}
		}
	}
}

func slicesHas(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// F3: a build that outlives the request's cut holds no request past it. Two requests arrive while the first build of
// the checkout's index stalls for 3 s: both answer within the cut plus a little, empty and truncated.
func TestSecSlowBuildHoldsRequests(t *testing.T) {
	s, h, _ := hostGitServer(t)
	repo := filepath.Join(h, "repo")
	mainRepo(t, repo)
	mustWrite(t, filepath.Join(repo, "d", "a.md"))
	built := make(chan struct{})
	var once sync.Once
	old := nameWalk
	nameWalk = func(b walkBounds) ([]indexEntry, bool, []indexEntry, bool) {
		defer once.Do(func() { close(built) })
		time.Sleep(3 * time.Second)
		return walkTree(b)
	}
	t.Cleanup(func() { nameWalk = old })

	type answer struct {
		took time.Duration
		out  resolveResp
	}
	answers := make(chan answer, 2)
	for range 2 {
		go func() {
			start := time.Now()
			_, out := resolvePost(t, s, resolveBody{Base: repo, Tokens: []string{"a.md"}})
			answers <- answer{time.Since(start), out}
		}()
	}
	for range 2 {
		a := <-answers
		if a.took > resolveBudget+500*time.Millisecond {
			t.Errorf("a request waited %v on a stalled build (the cut is %v)", a.took, resolveBudget)
		}
		if !a.out.Truncated || len(a.out.Results) != 1 || len(a.out.Results[0].Candidates) != 0 {
			t.Errorf("want an empty, truncated answer: %+v", a.out)
		}
	}
	<-built
}

// F3: a folder read stops at the first full chunk past the deadline, so one huge folder cannot carry a walk past its
// budget: none of its entries is visited.
func TestWalkHugeFolderStopsBetweenChunks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3*256; i++ {
		mustWrite(t, filepath.Join(root, "d", fmt.Sprintf("f%04d.md", i)))
	}
	b := nameBounds(root)
	b.budget = -time.Second // already past when the walk starts
	files, trunc, _, _ := walkTree(b)
	if !trunc || len(files) != 0 {
		t.Fatalf("truncated %v, %d files visited: the read of d ran past the deadline", trunc, len(files))
	}
}

// F4: files the caller may not see do not count toward the index's caps. A host checkout holding a denied folder and
// a boxed workspace, both sorting ahead of the visible files, with a cap the hidden files alone would fill: the index
// is not truncated, finds every visible file and none of the hidden ones, and the resolver says nothing was cut.
func TestSecHiddenFilesFillIndexCap(t *testing.T) {
	s, h, _ := boxedServer(t)
	proj := filepath.Join(h, "proj")
	mainRepo(t, proj)
	denied, box := filepath.Join(proj, "a-denied"), filepath.Join(proj, "b-box")
	for i := 0; i < 10; i++ {
		mustWrite(t, filepath.Join(denied, fmt.Sprintf("h%d.md", i)))
		mustWrite(t, filepath.Join(box, fmt.Sprintf("h%d.md", i)))
	}
	for i := 0; i < 3; i++ {
		mustWrite(t, filepath.Join(proj, "z", fmt.Sprintf("v%d.md", i)))
	}
	mustWrite(t, filepath.Join(box, "a", "inbox.md"))
	s.BoxTrees = func() BoxTrees {
		return BoxTrees{Denied: []string{filepath.Join(h, "data"), denied}, Contained: []string{filepath.Join(h, "ws"), box}}
	}
	countNameWalks(t, func(b *walkBounds) { b.maxPaths = 5 })

	snap := s.nameSnapshot(proj, false)
	if snap.truncated {
		t.Errorf("hidden files made the index truncated: %v", snap.byName)
	}
	for i := 0; i < 3; i++ {
		if got := snap.byNameOf(fmt.Sprintf("v%d.md", i)); len(got) != 1 {
			t.Errorf("v%d.md lost: %v", i, snap.byName)
		}
	}
	if got := snap.byNameOf("h0.md"); len(got) != 0 {
		t.Errorf("hidden files indexed: %v", got)
	}
	_, out := resolvePost(t, s, resolveBody{Base: proj, Tokens: []string{"nope.md"}})
	if out.Truncated {
		t.Errorf("the resolver says the index was cut: %+v", out)
	}
	// An index rooted in the boxed workspace (a boxed request's own checkout) still lists the workspace.
	if got := s.nameSnapshot(box, false).byNameOf("inbox.md"); len(got) != 1 {
		t.Errorf("an index rooted in the boxed workspace lost its files: %v", got)
	}
	// An index is never rooted in a denied tree.
	if got := s.nameSnapshot(denied, false); len(got.byName) != 0 {
		t.Errorf("an index rooted in a denied tree: %v", got.byName)
	}
}

// retainedBytes is the path text a name index holds.
func retainedBytes(sn *nameSnap) int {
	n := 0
	for _, paths := range sn.byName {
		for _, p := range paths {
			n += len(p)
		}
	}
	return n
}

// F5: an index of long, deep names is bounded by bytes, not only by its file count: the path text it holds stays
// under the per-index budget, and the index says it was cut.
func TestSecNameIndexBytesBounded(t *testing.T) {
	s, h, _ := hostGitServer(t)
	proj := filepath.Join(h, "proj")
	mainRepo(t, proj)
	longDeepTree(t, proj) // path text past the byte budget
	snap := s.nameSnapshot(proj, false)
	// The walk counts each path twice (as given and lowercased) against maxIndexBytes; retainedBytes counts it once.
	if got := retainedBytes(snap); got > maxIndexBytes/2+2000 {
		t.Errorf("the index holds %d bytes of path text, over half of %d plus one path", got, maxIndexBytes)
	}
	if !snap.truncated {
		t.Error("an index cut by its byte budget must say so")
	}
	// A checkout of ordinary names is not cut.
	small := filepath.Join(h, "small")
	mainRepo(t, small)
	mustWrite(t, filepath.Join(small, "a", "b.md"))
	if sn := s.nameSnapshot(small, false); sn.truncated || len(sn.byNameOf("b.md")) != 1 {
		t.Errorf("a small checkout: %+v", sn)
	}
}

// F5: the indexes kept together stay under the cache's byte budget: past it the least recently used are dropped (and
// built again on their next use), never the one just built.
func TestSecNameCacheBytesBounded(t *testing.T) {
	s, h, _ := newNameTestServer(t)
	old := nameCacheBytes
	nameCacheBytes = 3 * 10 * 200 // three of the roots below
	t.Cleanup(func() { nameCacheBytes = old })
	builds := countNameWalks(t, nil)
	var roots []string
	for i := 0; i < 5; i++ {
		r := filepath.Join(h, fmt.Sprintf("r%d", i))
		mainRepo(t, r)
		for j := 0; j < 10; j++ {
			mustWrite(t, filepath.Join(r, fmt.Sprintf("%02d", j)+strings.Repeat("n", 198)))
		}
		roots = append(roots, r)
		s.nameSnapshot(r, false)
		total := 0
		s.nameIdx.mu.Lock()
		for _, e := range s.nameIdx.entries {
			if sn := e.get(); sn != nil {
				total += retainedBytes(sn)
			}
		}
		s.nameIdx.mu.Unlock()
		if total > nameCacheBytes {
			t.Fatalf("after %d indexes the cache holds %d bytes, over its budget of %d", i+1, total, nameCacheBytes)
		}
	}
	// The newest is kept; the oldest was dropped and is built again.
	n := builds.Load()
	s.nameSnapshot(roots[4], false)
	if builds.Load() != n {
		t.Fatal("the index just built was dropped")
	}
	s.nameSnapshot(roots[0], false)
	if builds.Load() != n+1 {
		t.Fatal("the least recently used index was kept past the budget")
	}
}

// longDeepTree writes under root files whose path text, counted as the indexes count it (as given and lowercased),
// passes maxIndexBytes by about 5%, with every whole path at most fixturePathMax bytes. macOS refuses a path of 1024
// bytes or more (PATH_MAX, counted after /var resolves to /private/var), where Linux allows 4096 (#443), so the paths
// are as long as macOS allows and there are more of them. They sit in one deep folder, so a walk from root, or from
// its parent with root as one top-level folder, is cut by the byte budget before maxPerRootPaths.
func longDeepTree(t *testing.T, root string) {
	t.Helper()
	const (
		fixturePathMax = 1000 // the longest whole path; macOS refuses 1024
		nameLen        = 200  // each file's name
	)
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	deep := resolved
	for i, left := 0, fixturePathMax-len(resolved)-1-nameLen; left >= 4; i++ {
		seg := min(left-1, 240) // a folder name and its separator fit in left
		prefix := fmt.Sprintf("D%d", i)
		deep = filepath.Join(deep, prefix+strings.Repeat("x", seg-len(prefix)))
		left -= seg + 1
	}
	mustMkdirAll(t, deep)
	rel := len(deep) - len(resolved) + nameLen // a file's path from root, separators included
	need := maxIndexBytes/(2*rel) + 1          // the files the byte budget takes to cut
	if need >= maxPerRootPaths {
		t.Fatalf("the temp folder %q is too long for this fixture: %d files of %d bytes would reach the %d-file cap before the byte budget", resolved, need, rel, maxPerRootPaths)
	}
	n := min(need*21/20, maxPerRootPaths-1) // 5% past the cut where the cap allows
	if p := filepath.Join(deep, strings.Repeat("F", nameLen)); len(p) > fixturePathMax {
		t.Fatalf("a fixture path is %d bytes, over %d: macOS refuses 1024", len(p), fixturePathMax)
	}
	for i := 0; i < n; i++ {
		f, err := os.Create(filepath.Join(deep, fmt.Sprintf("F%05d", i)+strings.Repeat("y", nameLen-6)))
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
}

// The search indexes (home, added roots, prefer) hold the same names a box can write: their path text is bounded by
// bytes too, and an index cut by it says so.
func TestSecSearchIndexBytesBounded(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(home, "proj")
	mainRepo(t, proj)
	longDeepTree(t, proj)
	held := func(es []indexEntry) int {
		n := 0
		for _, e := range es {
			n += len(e.rel) + len(e.lower)
		}
		return n
	}
	s := &Server{Home: home}
	for name, ix := range map[string]*fileIndex{
		"home/root": newFileIndex(home),
		"prefer":    s.preferIndexIn(proj, "proj", false),
	} {
		ix.budget = 30 * time.Second // the cut under test is the byte budget, not the clock
		entries, trunc := ix.snapshot(kindFiles)
		if got := held(entries); got > 16<<20+8<<10 {
			t.Errorf("%s: the index holds %d bytes of path text, over 16 MiB", name, got)
		}
		if !trunc {
			t.Errorf("%s: an index cut by its byte budget must say so", name)
		}
	}
	// A tree of ordinary names is not cut.
	small := filepath.Join(home, "small")
	mustWrite(t, filepath.Join(small, "a", "b.md"))
	if _, trunc := newFileIndex(small).snapshot(kindFiles); trunc {
		t.Error("a small tree was cut")
	}
}

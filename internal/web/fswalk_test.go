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

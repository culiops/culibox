package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// hungDisk stands in for a disk that does not answer: every look at a path in
// dir blocks until back is called. One that is well still answers until it is
// not.
type hungDisk struct {
	dir  string
	mu   sync.Mutex
	well bool
	n    int
	gone chan struct{}
	back func()
}

func hangDisk(t *testing.T, dir string) *hungDisk {
	t.Helper()
	h := &hungDisk{dir: dir, gone: make(chan struct{})}
	h.back = sync.OnceFunc(func() { close(h.gone) })
	lstat, stat, eval, lookUp, reads := diskLstat, diskStat, diskEvalSymlinks, lookUpHostPath, ToolReads
	ToolReads = &FolderReads{Answer: 200 * time.Millisecond, Check: 200 * time.Millisecond}
	diskLstat = func(p string) (os.FileInfo, error) { h.look(p); return lstat(p) }
	diskStat = func(p string) (os.FileInfo, error) { h.look(p); return stat(p) }
	diskEvalSymlinks = func(p string) (string, error) { h.look(p); return eval(p) }
	lookUpHostPath = func(p string) error { h.look(p); return lookUp(p) }
	t.Cleanup(func() {
		h.back()
		h.settle(t, 0)
		ToolReads.idle(t)
		diskLstat, diskStat, diskEvalSymlinks, lookUpHostPath, ToolReads = lstat, stat, eval, lookUp, reads
	})
	return h
}

func (h *hungDisk) look(p string) {
	if !pathWithin(p, h.dir, false) {
		return
	}
	h.mu.Lock()
	if h.well {
		h.mu.Unlock()
		return
	}
	h.n++
	h.mu.Unlock()
	<-h.gone
	h.mu.Lock()
	h.n--
	h.mu.Unlock()
}

// setWell says whether the disk answers.
func (h *hungDisk) setWell(well bool) {
	h.mu.Lock()
	h.well = well
	h.mu.Unlock()
}

// stuck is how many looks block now.
func (h *hungDisk) stuck() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

func (h *hungDisk) settle(t *testing.T, want int) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if h.stuck() == want {
			return
		}
	}
	t.Errorf("%d looks are stuck, want %d", h.stuck(), want)
}

// nowStuck waits until a read that its caller just gave up counts as stuck: it
// began a moment after the caller, and its own limit ends that much later.
func nowStuck() { time.Sleep(50 * time.Millisecond) }

// idle waits for the end of every read that was left behind.
func (r *FolderReads) idle(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		r.mu.Lock()
		n := len(r.running)
		r.mu.Unlock()
		if n == 0 {
			return
		}
	}
	t.Error("a read is still running")
}

// soon fails the test when f takes longer than any time limit it was given.
func soon(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s waits for a disk that does not answer", what)
	}
}

// One program folder on a disk that does not answer: every box start is refused
// in time with the folder and the step, however many there are they leave one
// read behind, and once the folder is out of the Library the next start works
// while that read is still stuck.
func TestHungToolsFolderDoesNotHoldBoxStarts(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	base := ctxTmp(t)
	hung, fine, ws := filepath.Join(base, "net", "tools"), filepath.Join(base, "tools"), filepath.Join(base, "ws")
	mkdirs(t, hung, fine, ws)
	both := []ProtectedDir{ToolsDirProtected(fine), ToolsDirProtected(hung)}
	live := both
	m.opts.LiveProtected = func() []ProtectedDir { return live }
	wrap := func(ws string) error {
		_, _, _, err := m.Wrap(context.Background(), ws, "s-1", BoxKey{}, []string{"claude"}, nil, nil)
		return err
	}
	h := hangDisk(t, filepath.Join(base, "net"))

	soon(t, "a box start", func() {
		err := wrap(ws)
		if !errors.Is(err, ErrUnboxableWorkspace) || !strings.Contains(err.Error(), "a "+ToolFolderKind+" in the library ("+hung+")") ||
			!strings.Contains(err.Error(), folderNoAnswer+"; "+tryAgainFirst+unreadableToolsStep) {
			t.Errorf("Wrap = %v, want a refusal with the folder, that it does not answer and the step", err)
		}
	})
	nowStuck()
	before := runtime.NumGoroutine()
	soon(t, "twenty more", func() {
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if err := wrap(ws); !errors.Is(err, ErrUnboxableWorkspace) {
					t.Errorf("Wrap = %v, want a refusal", err)
				}
				if _, bad := m.UnboxableIgnoringShares(ws); !bad {
					t.Error("the record's filter passes")
				}
			})
		}
		wg.Wait()
	})
	h.settle(t, 1)
	n := runtime.NumGoroutine()
	for end := time.Now().Add(5 * time.Second); n > before+1 && time.Now().Before(end); n = runtime.NumGoroutine() {
		time.Sleep(time.Millisecond) // the last of the twenty may still be on its way out
	}
	if n > before+1 {
		t.Errorf("%d goroutines after twenty more starts, %d before", n, before)
	}
	// What the two paths say needs no disk.
	soon(t, "a start in the folder", func() {
		if err := wrap(ws); err == nil {
			t.Error("Wrap passes")
		}
		if got := ProtectedOverlap(fine, both); !strings.HasPrefix(got, "it is a "+ToolFolderKind) {
			t.Errorf("the other folder as a workspace: %q", got)
		}
	})
	if f.runCount != 0 {
		t.Fatalf("%d boxes were made", f.runCount)
	}

	live = both[:1] // removed from the Library
	soon(t, "a start after the folder was removed", func() {
		if err := wrap(ws); err != nil {
			t.Errorf("Wrap once the folder is removed = %v", err)
		}
	})
	h.settle(t, 1)

	// The disk is back: the folder is read again, no late answer is kept.
	live = both
	h.back()
	ToolReads.idle(t)
	soon(t, "a start on a disk that is back", func() {
		if err := wrap(ws); err != nil {
			t.Errorf("Wrap once the disk is back = %v", err)
		}
	})
}

// Every folder of a disk that does not answer costs the same one limit, and a
// tool mount is not looked at without one.
func TestHungToolsFoldersCostOneLimit(t *testing.T) {
	base := ctxTmp(t)
	ws := filepath.Join(base, "ws")
	mkdirs(t, ws)
	var live []ProtectedDir
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		live = append(live, ToolsDirProtected(filepath.Join(base, "net", n)))
	}
	h := hangDisk(t, filepath.Join(base, "net"))
	ToolReads.Answer = time.Second
	start := time.Now()
	soon(t, "the check", func() {
		if got := ProtectedOverlap(ws, live); !strings.Contains(got, folderNoAnswer) {
			t.Errorf("reason = %q", got)
		}
	})
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("eight folders took %v, want about the one limit", d)
	}
	h.settle(t, len(live))
	nowStuck()
	soon(t, "the tool mount", func() {
		start := time.Now()
		err := overlayOutsideWorkspace(ws, []Mount{ToolMount(live[0].Path, live[0].Path, nil)})
		if !errors.Is(err, ErrBoxUnavailable) || !errors.Is(err, ErrFolderNoAnswer) || !strings.Contains(err.Error(), live[0].Path) || !strings.HasSuffix(err.Error(), tryAgainFirst+unreadableToolsStep) {
			t.Errorf("the mount = %v, want a refusal with the folder and the step", err)
		}
		if d := time.Since(start); d > 500*time.Millisecond {
			t.Errorf("a folder known to be stuck took %v", d)
		}
	})
	soon(t, "the mountpoint", func() {
		root, err := os.OpenRoot(ws)
		if err != nil {
			t.Error(err)
			return
		}
		defer root.Close()
		if err := ensureMountpointsUnder(root, "/box", []Mount{ToolMount(live[0].Path, "/box/tools", nil)}); err != nil {
			t.Error(err)
		}
		if fi, err := os.Stat(filepath.Join(ws, "tools")); err != nil || !fi.IsDir() {
			t.Errorf("the mountpoint: %v, %v", fi, err)
		}
	})
	h.settle(t, len(live))
}

// The workspace is looked at once and by itself: one whose disk does not answer
// is named, no program folder is blamed for it, and no other workspace waits.
func TestHungWorkspaceIsNotBlamedOnAToolsFolder(t *testing.T) {
	withMountInfo(t, mountLine(1, 0, "8:1", "/", "/"), nil, nil)
	base := ctxTmp(t)
	ws, other := filepath.Join(base, "net", "ws"), filepath.Join(base, "ws")
	live := []ProtectedDir{ToolsDirProtected(filepath.Join(base, "a")), ToolsDirProtected(filepath.Join(base, "b"))}
	mkdirs(t, ws, other, live[0].Path, live[1].Path)
	h := hangDisk(t, filepath.Join(base, "net"))
	for range 2 {
		soon(t, "the check", func() {
			got := protectedOverlapResolved(ws, live)
			if !strings.HasPrefix(got, "the disk "+ws+" is on does not answer") || !strings.Contains(got, live[0].Path) ||
				strings.Contains(got, unreadableToolsStep) || !strings.HasSuffix(got, tryAgainOnce) {
				t.Errorf("reason = %q, want the workspace blamed and the step for it", got)
			}
		})
		if got := protectedOverlapResolved(other, live); got != "" {
			t.Errorf("another workspace is refused: %s", got)
		}
		nowStuck()
	}
	h.settle(t, 1)
}

// A disk that dies once a start holds the lock of box starts, before its box is
// made: no box is asked of docker for that source, and the next start of another
// project is not held up. A plain readable folder counts as a program folder does.
func TestHungSourceOfANewBoxDoesNotHoldTheLock(t *testing.T) {
	base := ctxTmp(t)
	src, ws, other := filepath.Join(base, "net", "src"), filepath.Join(base, "ws"), filepath.Join(base, "other")
	mkdirs(t, src, ws, other)
	for what, mt := range map[string]Mount{
		ToolFolderKind + " ": ToolMount(src, src, nil),
		": folder ":          {Host: src, Box: src, CheckID: true},
	} {
		t.Run(what, func(t *testing.T) {
			m, f := newTestManagerWithFake(t)
			h := hangDisk(t, filepath.Join(base, "net"))
			h.setWell(true)
			f.inspectHook = func(string) { h.setWell(false) }
			soon(t, "a start of a new box", func() {
				_, _, _, err := m.Wrap(context.Background(), ws, "s-1", BoxKey{}, []string{"claude"}, nil, []Mount{mt})
				if !errors.Is(err, ErrBoxUnavailable) || !errors.Is(err, ErrFolderNoAnswer) || !strings.Contains(err.Error(), what+src+": ") || !strings.Contains(err.Error(), "try again") {
					t.Errorf("Wrap = %v, want a refusal that names it and the step", err)
				}
			})
			if f.runs() != 0 {
				t.Error("a box was asked of docker")
			}
			soon(t, "a start of another project", func() {
				if _, _, _, err := m.Wrap(context.Background(), other, "s-2", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
					t.Errorf("Wrap of another project = %v", err)
				}
			})
		})
	}
}

// A claim reads its folder under the same lock.
func TestHungClaimDoesNotHoldTheLock(t *testing.T) {
	base := ctxTmp(t)
	cwd, other := filepath.Join(base, "net", "ws"), filepath.Join(base, "ws")
	mkdirs(t, cwd, other)
	m, _ := newTestManagerWithFake(t)
	hangDisk(t, filepath.Join(base, "net"))
	soon(t, "the claims", func() {
		if _, err := m.ClaimForGrant(context.Background(), cwd, ""); !errors.Is(err, ErrFolderNoAnswer) {
			t.Errorf("ClaimForGrant = %v", err)
		}
		if _, err := m.ClaimCovering(context.Background(), other, "", cwd); !errors.Is(err, ErrFolderNoAnswer) {
			t.Errorf("ClaimCovering = %v", err)
		}
	})
	soon(t, "a box start", func() {
		if _, _, _, err := m.Wrap(context.Background(), other, "s-1", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
			t.Errorf("Wrap = %v", err)
		}
	})
}

func TestReadFolder(t *testing.T) {
	r := &FolderReads{Answer: 100 * time.Millisecond, Check: 100 * time.Millisecond}
	defer r.idle(t)
	read := func(p, v string) (string, error) { return ReadFolder(r, p, func() (string, error) { return v, nil }) }

	// A read that works too long for its limit, on a disk that answers.
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	if v, err := ReadFolder(r, "/srv/a", func() (string, error) { <-release; return "late", nil }); !errors.Is(err, ErrFolderNoAnswer) || v != "" {
		t.Errorf("a read that hangs = %q, %v", v, err)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > 5*time.Second {
		t.Errorf("it took %v", d)
	}
	nowStuck()
	if v, err := read("/srv/a/", "x"); !errors.Is(err, ErrFolderNoAnswer) || v != "" {
		t.Errorf("a second read of it = %q, %v; want none while the first is stuck", v, err)
	}
	if v, err := read("/srv/b", "x"); err != nil || v != "x" {
		t.Errorf("another folder = %q, %v", v, err)
	}
	// Other boxes only look at the folder: the stuck check does not hold them.
	if v, err := lookInTime(r, "/srv/a", func() (string, error) { return "x", nil }); err != nil || v != "x" {
		t.Errorf("a look at it = %q, %v", v, err)
	}

	// A list has the short limit, and is of the same kind as the check.
	r.Check = 5 * time.Second
	start = time.Now()
	if _, err := ListFolder(r, "/srv/l", func() (string, error) { <-release; return "late", nil }); !errors.Is(err, ErrFolderNoAnswer) || time.Since(start) > 4*time.Second {
		t.Errorf("a list that hangs = %v after %v", err, time.Since(start))
	}
	nowStuck()
	if _, err := read("/srv/l", "x"); !errors.Is(err, ErrFolderNoAnswer) {
		t.Errorf("a check after a list that hangs = %v", err)
	}

	if _, err := ReadFolder(r, "/srv/d", func() (string, error) { panic("x") }); err == nil || errors.Is(err, ErrFolderNoAnswer) {
		t.Errorf("a read that panics = %v, want an error of its own", err)
	}
	if v, err := read("/srv/d", "x"); err != nil || v != "x" {
		t.Errorf("after a panic = %q, %v", v, err)
	}
	r.Look = func(string) error { <-release; return nil }
	ran := false
	if _, err := ReadFolder(r, "/srv/e", func() (string, error) { ran = true; return "", nil }); !errors.Is(err, ErrFolderNoAnswer) || ran {
		t.Errorf("a folder whose path does not answer = %v, read %v; want no read of what it holds", err, ran)
	}
}

// Many reads of one slow folder that works: a few at the same time, each with
// its own answer, the next once one of them ends, and no caller waits longer
// than one limit.
func TestReadFolderManyAtOnce(t *testing.T) {
	r := &FolderReads{Answer: 5 * time.Second, Check: 5 * time.Second}
	defer r.idle(t)
	begun, slow := make(chan int), make(chan struct{})
	var wg sync.WaitGroup
	for i := range foldersAtOnce + 1 {
		wg.Go(func() {
			v, err := ReadFolder(r, "/srv/a", func() (int, error) { begun <- i; <-slow; return i, nil })
			if err != nil || v != i {
				t.Errorf("read %d = %d, %v", i, v, err)
			}
		})
	}
	for range foldersAtOnce {
		select {
		case <-begun:
		case <-time.After(5 * time.Second):
			t.Fatalf("fewer than %d reads run at the same time", foldersAtOnce)
		}
	}
	select {
	case <-begun:
		t.Errorf("more than %d reads run at the same time", foldersAtOnce)
	case <-time.After(50 * time.Millisecond):
	}
	slow <- struct{}{}
	select {
	case <-begun:
	case <-time.After(2 * time.Second):
		t.Error("the next read does not start when one ends")
	}
	close(slow)
	wg.Wait()

	// The wait for a place counts: the last caller gives up at its own limit, and
	// what it did not start does not run.
	r.Check = 300 * time.Millisecond
	block := make(chan struct{})
	defer close(block)
	start := time.Now()
	for range foldersAtOnce {
		wg.Go(func() {
			_, _ = ReadFolder(r, "/srv/b", func() (int, error) { <-block; return 0, nil })
		})
	}
	for n := 0; n < foldersAtOnce; time.Sleep(time.Millisecond) {
		r.mu.Lock()
		if s := r.running[folderReadKey{"/srv/b", true}]; s != nil {
			n = len(s.until)
		}
		r.mu.Unlock()
	}
	if _, err := ReadFolder(r, "/srv/b", func() (int, error) { t.Error("a read too many runs"); return 0, nil }); !errors.Is(err, ErrFolderNoAnswer) {
		t.Errorf("a caller with no place = %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("it waited %v", d)
	}
	wg.Wait()
}

// The time a caller waited for a place is not the read's: a read that starts
// late is not taken for a stuck one when its caller gives up.
func TestReadThatStartsLateIsNotStuck(t *testing.T) {
	r := &FolderReads{Answer: time.Second, Check: time.Second}
	defer r.idle(t)
	first, late := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	for range foldersAtOnce {
		wg.Go(func() { _, _ = ReadFolder(r, "/srv/a", func() (int, error) { <-first; return 0, nil }) })
	}
	time.Sleep(50 * time.Millisecond)
	time.AfterFunc(700*time.Millisecond, func() { close(first) })
	if _, err := ReadFolder(r, "/srv/a", func() (int, error) { <-late; return 0, nil }); !errors.Is(err, ErrFolderNoAnswer) {
		t.Errorf("the late one = %v, want its caller to give up at one limit", err)
	}
	if v, err := ReadFolder(r, "/srv/a", func() (int, error) { return 7, nil }); err != nil || v != 7 {
		t.Errorf("the next read = %d, %v; want an answer beside the late one", v, err)
	}
	close(late)
	wg.Wait()
}

// However many starts ask at the same moment, a dead disk holds a few reads.
func TestHungFolderHoldsFewReads(t *testing.T) {
	base := ctxTmp(t)
	tools, ws := filepath.Join(base, "net", "tools"), filepath.Join(base, "ws")
	mkdirs(t, tools, ws)
	h := hangDisk(t, filepath.Join(base, "net"))
	soon(t, "forty checks", func() {
		var wg sync.WaitGroup
		for range 40 {
			wg.Go(func() {
				if got := ProtectedOverlap(ws, []ProtectedDir{ToolsDirProtected(tools)}); !strings.Contains(got, folderNoAnswer) {
					t.Errorf("reason = %q", got)
				}
			})
		}
		wg.Wait()
	})
	if n := h.stuck(); n < 1 || n > foldersAtOnce {
		t.Errorf("%d reads are stuck, want at most %d", n, foldersAtOnce)
	}
}

// The checks of one spawn's folders, two of each and two lists, end before the
// page gives a restart up (ACTION_SLOW_TIMEOUT_MS in app.js, 120 s).
func TestToolReadsFitTheRestart(t *testing.T) {
	if all := 2 * (ToolReads.Check + ToolReads.Answer); all > 100*time.Second {
		t.Errorf("they can take %v", all)
	}
}

// holdPlaces takes every place for a look at p until the test ends, with reads
// that are far from being stuck.
func holdPlaces(t *testing.T, p string) {
	t.Helper()
	release := make(chan struct{})
	var wg sync.WaitGroup
	for range foldersAtOnce {
		key := folderReadKey{path: p}
		until, err := ToolReads.begin(key, time.Hour, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() { <-release; ToolReads.end(key, until) })
	}
	t.Cleanup(func() { close(release); wg.Wait() })
}

// A start that found no place, while no read is stuck, does not blame the disk:
// the others are still at it, and the step is to try again.
func TestStartBehindOthersSaysSo(t *testing.T) {
	withMountInfo(t, mountLine(1, 0, "8:1", "/", "/"), nil, nil)
	base := ctxTmp(t)
	tools, ws, src := filepath.Join(base, "tools"), filepath.Join(base, "ws"), filepath.Join(base, "src")
	mkdirs(t, tools, ws, src)
	hangDisk(t, filepath.Join(base, "none")) // for its limits
	live := []ProtectedDir{ToolsDirProtected(tools)}
	busy := func(what, got string) {
		t.Helper()
		if !strings.HasSuffix(got, ": "+folderBusy) || strings.Contains(got, folderNoAnswer) || strings.Contains(got, "readable or remove") {
			t.Errorf("%s = %q, want that others still read the folder and nothing else to do", what, got)
		}
	}
	t.Run("the check", func(t *testing.T) {
		release := make(chan struct{})
		var wg sync.WaitGroup
		slow := &FolderReads{Answer: 200 * time.Millisecond, Check: time.Hour}
		for range foldersAtOnce {
			started := make(chan struct{})
			wg.Go(func() {
				_, _ = ReadFolder(slow, tools, func() (int, error) { close(started); <-release; return 0, nil })
			})
			<-started
		}
		_, err := ListFolder(slow, tools, func() (int, error) { return 0, nil })
		if !errors.Is(err, ErrFolderNoAnswer) || err.Error() != folderBusy {
			t.Errorf("ListFolder = %v, want %q, and to be handled like a time-out", err, folderBusy)
		}
		close(release)
		wg.Wait()
	})
	t.Run("the workspace check", func(t *testing.T) {
		holdPlaces(t, tools)
		got := protectedOverlapResolved(ws, live)
		busy("the reason", got)
		if !strings.Contains(got, tools) {
			t.Errorf("%q does not name the folder", got)
		}
	})
	t.Run("the workspace", func(t *testing.T) {
		holdPlaces(t, ws)
		got := protectedOverlapResolved(ws, live)
		busy("the reason", got)
		if !strings.Contains(got, ws) || !strings.Contains(got, tools) {
			t.Errorf("%q does not name both", got)
		}
	})
	t.Run("a mount", func(t *testing.T) {
		holdPlaces(t, src)
		for what, err := range map[string]error{
			ToolFolderKind + " " + src: overlayOutsideWorkspace(ws, []Mount{ToolMount(src, src, nil)}),
			"folder " + src:            sourcesAnswer([]Mount{{Host: src, Box: src}}),
		} {
			if !errors.Is(err, ErrBoxUnavailable) || !errors.Is(err, ErrFolderNoAnswer) || !strings.Contains(err.Error(), what) {
				t.Fatalf("%v, want a refusal that names %s", err, what)
			}
			busy(what, err.Error())
		}
		if err := lookUpAll([]string{src}); !errors.Is(err, ErrFolderNoAnswer) || !strings.HasSuffix(err.Error(), folderBusy) {
			t.Errorf("the look-up = %v", err)
		}
	})
}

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
// dir blocks until back is called, and asked counts them.
type hungDisk struct {
	dir  string
	mu   sync.Mutex
	n    int
	gone chan struct{}
	back func()
}

func hangDisk(t *testing.T, dir string) *hungDisk {
	t.Helper()
	h := &hungDisk{dir: dir, gone: make(chan struct{})}
	h.back = sync.OnceFunc(func() { close(h.gone) })
	lstat, stat, eval, reads := diskLstat, diskStat, diskEvalSymlinks, ToolReads
	ToolReads = &FolderReads{Answer: 200 * time.Millisecond, Check: 200 * time.Millisecond}
	diskLstat = func(p string) (os.FileInfo, error) { h.look(p); return lstat(p) }
	diskStat = func(p string) (os.FileInfo, error) { h.look(p); return stat(p) }
	diskEvalSymlinks = func(p string) (string, error) { h.look(p); return eval(p) }
	t.Cleanup(func() {
		h.back()
		h.settle(t, 0)
		ToolReads.idle(t)
		diskLstat, diskStat, diskEvalSymlinks, ToolReads = lstat, stat, eval, reads
	})
	return h
}

func (h *hungDisk) look(p string) {
	if !pathWithin(p, h.dir, false) {
		return
	}
	h.mu.Lock()
	h.n++
	h.mu.Unlock()
	<-h.gone
	h.mu.Lock()
	h.n--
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
			!strings.Contains(err.Error(), folderNoAnswer+"; "+unreadableToolsStep) {
			t.Errorf("Wrap = %v, want a refusal with the folder, that it does not answer and the step", err)
		}
	})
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
	if n := runtime.NumGoroutine(); n > before+1 {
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
	soon(t, "the tool mount", func() {
		start := time.Now()
		err := overlayOutsideWorkspace(ws, []Mount{ToolMount(live[0].Path, live[0].Path, nil)})
		if !errors.Is(err, ErrBoxUnavailable) || !errors.Is(err, ErrFolderNoAnswer) || !strings.Contains(err.Error(), live[0].Path) || !strings.HasSuffix(err.Error(), unreadableToolsStep) {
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

	// A later read waits for a slow one that is in time, and makes its own.
	r.Check = 5 * time.Second
	begun := make(chan struct{})
	slow := make(chan struct{})
	go func() {
		_, _ = ReadFolder(r, "/srv/c", func() (string, error) { close(begun); <-slow; return "old", nil })
	}()
	<-begun
	time.AfterFunc(50*time.Millisecond, func() { close(slow) })
	if v, err := read("/srv/c", "new"); err != nil || v != "new" {
		t.Errorf("a read after a slow one = %q, %v; want its own answer", v, err)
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

package box

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"
)

// How the checks of a program folder look at the disk. Variables so a test can
// stand in for a disk that does not answer.
var (
	diskLstat        = os.Lstat
	diskStat         = os.Stat
	diskEvalSymlinks = filepath.EvalSymlinks
)

// folderNoAnswer: draft, mine, not in the plan's Words table yet.
const folderNoAnswer = "the disk it is on does not answer"

// ErrFolderNoAnswer is a read of a program folder that was given up: the folder
// is on a disk that does not answer, a dead network mount for one.
var ErrFolderNoAnswer = errors.New(folderNoAnswer)

// FolderReads puts a time limit on the reads of the user's program folders
// (#437). Nothing can stop a read a dead disk holds, so it is left behind and
// what it answers later is dropped. While it is stuck its folder is not read
// again, so a folder costs one read of each kind however often it is asked for,
// and every later caller has the answer at once. Nothing is remembered of a read
// that ended: each caller makes its own, after the ones before it.
type FolderReads struct {
	Answer time.Duration // for a look at the folder's path
	Check  time.Duration // for a read of all it holds
	// Look is the look at the path that comes first; nil is WalkPath. A test's
	// can block.
	Look func(p string) error

	mu      sync.Mutex
	running map[folderReadKey]*folderRead
}

// folderReadKey: the two kinds do not wait for each other. A check can take
// long on a disk that works, or be stuck on another folder it compares with, and
// neither may hold a box that does not use the folder.
type folderReadKey struct {
	path  string
	check bool
}

type folderRead struct {
	done  chan struct{} // closed at the end of the read
	until time.Time     // stuck from then on
}

// ToolReads is the one set of limits of this process.
//
// Measured on a host whose disk was busy (load 7 to 13): the slowest of 100,000
// lookups took 0.11 s and a path is about ten of them, so 5 s is several times
// what a slow disk needs. A folder may hold 20,000 entries (ScanToolFolder), and
// 17,000 that were not in memory took 24 s to look at: 60 s is twice that.
var ToolReads = &FolderReads{Answer: 5 * time.Second, Check: 60 * time.Second}

func (r *FolderReads) look(p string) error {
	if r.Look != nil {
		return r.Look(p)
	}
	_, err := WalkPath(p)
	return err
}

// ReadFolder is what f answers, a read of what the folder p holds, or
// ErrFolderNoAnswer. It looks at p first, so a disk that is dead already costs
// the short limit. f must change nothing: it can be left behind.
func ReadFolder[T any](r *FolderReads, p string, f func() (T, error)) (T, error) {
	if _, err := lookInTime(r, p, func() (struct{}, error) { return struct{}{}, nil }); err != nil {
		var none T
		return none, err
	}
	return inTime(r, folderReadKey{filepath.Clean(p), true}, r.Check, f)
}

// lookInTime is what f answers, a short look at the folder p, or
// ErrFolderNoAnswer.
func lookInTime[T any](r *FolderReads, p string, f func() (T, error)) (T, error) {
	return inTime(r, folderReadKey{path: filepath.Clean(p)}, r.Answer, func() (T, error) {
		_ = r.look(p) // whether it answers at all; f finds what is wrong with p
		return f()
	})
}

func inTime[T any](r *FolderReads, key folderReadKey, limit time.Duration, f func() (T, error)) (T, error) {
	var none T
	own := &folderRead{done: make(chan struct{})}
	for {
		r.mu.Lock()
		before := r.running[key]
		if before == nil {
			break
		}
		r.mu.Unlock()
		select {
		case <-before.done:
		case <-time.After(time.Until(before.until)):
			return none, ErrFolderNoAnswer
		}
	}
	if r.running == nil {
		r.running = map[folderReadKey]*folderRead{}
	}
	own.until = time.Now().Add(limit)
	r.running[key] = own
	r.mu.Unlock()

	type answer struct {
		v   T
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		var a answer
		defer func() {
			if p := recover(); p != nil { // nothing else would catch it here
				log.Printf("%s: a read panicked: %q\n%s", ToolFolderKind, fmt.Sprint(p), debug.Stack())
				a.err = errors.New("reading it failed; the reason is in CuliBox's log")
			}
			r.mu.Lock()
			delete(r.running, key)
			r.mu.Unlock()
			close(own.done)
			ch <- a
		}()
		a.v, a.err = f()
	}()
	select {
	case a := <-ch:
		return a.v, a.err
	case <-time.After(limit):
		return none, ErrFolderNoAnswer
	}
}

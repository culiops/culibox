package box

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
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

// ErrFolderNoAnswer is a read of a folder that was given up: the folder is on a
// disk that does not answer, a dead network mount for one.
var ErrFolderNoAnswer = errors.New(folderNoAnswer)

// folderBusy, with its step: draft, mine, not in the plan's Words table yet.
const folderBusy = "other starts are still reading that folder; try again"

// errFolderBusy is a read that found no place in time while none of the others
// was stuck: nothing says that the disk is dead. Callers act as on
// ErrFolderNoAnswer, and only the words differ.
var errFolderBusy error = folderBusyError{}

type folderBusyError struct{}

func (folderBusyError) Error() string { return folderBusy }
func (folderBusyError) Unwrap() error { return ErrFolderNoAnswer }

// andStep is the end of a refusal for err, an ErrFolderNoAnswer, with the step
// for a disk that does not answer.
func andStep(err error, step string) string {
	if errors.Is(err, errFolderBusy) {
		return "" // it says its own
	}
	return "; " + step
}

// The step of a refusal for a disk that did not answer. A slow one that works
// needs only another try. Drafts, mine, not in the plan's Words table yet.
const (
	tryAgainFirst = "try again first, and if it still does not answer, " // then the step for the folder
	tryAgainOnce  = "try again once it does"
)

// FolderReads puts a time limit on the reads of folders whose disk may not
// answer: the user's program folders (#437), and what a box start looks at while
// it holds the lock of all box starts. Nothing can stop a read a dead disk holds,
// so it is left behind and what it answers later is dropped. While one is stuck
// its folder is not read again: every later caller has the answer at once, and a
// folder never holds more than foldersAtOnce reads of each kind, however often
// it is asked for. Nothing is remembered of a read that ended: each caller makes
// its own.
type FolderReads struct {
	Answer time.Duration // for a look at the folder's path
	Check  time.Duration // for a read of all it holds, the look before it included
	// Look is the look at the path that comes first; nil is WalkPath. A test's
	// can block.
	Look func(p string) error

	mu      sync.Mutex
	running map[folderReadKey]*sameReads
}

// foldersAtOnce is how many reads of one kind a folder may have at the same
// time. Starts of several projects that use one slow folder do not queue up, and
// a disk that dies holds no more than these.
const foldersAtOnce = 4

// folderReadKey: the two kinds do not wait for each other. A check can take
// long on a disk that works, or be stuck on another folder it compares with, and
// neither may hold a box that does not use the folder.
type folderReadKey struct {
	path  string
	check bool
}

// sameReads is the reads of one folder and kind that run now.
type sameReads struct {
	until []time.Time   // of each, when it is stuck
	ended chan struct{} // closed when one of them ends
}

// ToolReads is the one set of limits of this process.
//
// Measured on a host whose disk was busy (load 7 to 13): the slowest of 100,000
// lookups took 0.11 s and a path is about ten of them, so 5 s is several times
// what a slow disk needs. A folder may hold 20,000 entries (ScanToolFolder);
// 13,000 and 17,000 that were not in memory took 27 s and 24 s to look at, so a
// full one takes 28 to 40 s. A spawn checks its folders and lists their programs
// twice, 90 s with these limits, and the page gives a restart up after 120 s.
var ToolReads = &FolderReads{Answer: 5 * time.Second, Check: 40 * time.Second}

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
	return readFolder(r, p, r.Check, f)
}

// ListFolder is ReadFolder with the short limit, for an f that reads only what
// is directly in p. It is of the check's kind: a link in p can lead f to another
// disk.
func ListFolder[T any](r *FolderReads, p string, f func() (T, error)) (T, error) {
	return readFolder(r, p, r.Answer, f)
}

func readFolder[T any](r *FolderReads, p string, limit time.Duration, f func() (T, error)) (T, error) {
	giveUp := time.Now().Add(limit)
	if _, err := lookInTime(r, p, func() (struct{}, error) { return struct{}{}, nil }); err != nil {
		var none T
		return none, err
	}
	return inTime(r, folderReadKey{filepath.Clean(p), true}, limit, giveUp, f)
}

// lookInTime is what f answers, a short look at the folder p, or
// ErrFolderNoAnswer.
func lookInTime[T any](r *FolderReads, p string, f func() (T, error)) (T, error) {
	return inTime(r, folderReadKey{path: filepath.Clean(p)}, r.Answer, time.Now().Add(r.Answer), func() (T, error) {
		_ = r.look(p) // whether it answers at all; f finds what is wrong with p
		return f()
	})
}

// NoAnswer looks at all of paths together, which costs one limit, and returns
// the first that gave no answer in time and the ErrFolderNoAnswer of it, or "".
func (r *FolderReads) NoAnswer(paths []string) (string, error) {
	errs := make([]error, len(paths))
	var wg sync.WaitGroup
	for i, p := range paths {
		wg.Go(func() { _, errs[i] = lookInTime(r, p, func() (struct{}, error) { return struct{}{}, nil }) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return paths[i], err
		}
	}
	return "", nil
}

// inTime runs f as a read of key, which is stuck once it takes longer than
// limit. The caller waits until giveUp, for a place as for the answer. The two
// are apart: a read that began late in its caller's time is not stuck yet when
// the caller gives up.
func inTime[T any](r *FolderReads, key folderReadKey, limit time.Duration, giveUp time.Time, f func() (T, error)) (T, error) {
	var none T
	until, err := r.begin(key, limit, giveUp)
	if err != nil {
		return none, err
	}
	type answer struct {
		v   T
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		var a answer
		defer func() {
			if p := recover(); p != nil { // nothing else would catch it here
				log.Printf("a read of a folder panicked: %q\n%s", fmt.Sprint(p), debug.Stack())
				a.err = errors.New("reading it failed; the reason is in CuliBox's log")
			}
			r.end(key, until)
			ch <- a
		}()
		a.v, a.err = f()
	}()
	select {
	case a := <-ch:
		return a.v, a.err
	case <-time.After(time.Until(giveUp)):
		return none, ErrFolderNoAnswer
	}
}

// sameMoment is how far apart reads can begin that were asked for together. The
// ones that found no place then give up just before the others count as stuck.
const sameMoment = 100 * time.Millisecond

// begin takes a place for a read of key, stuck at until. It fails when one of its
// reads is stuck, and with errFolderBusy when they are not and no place is free
// before giveUp.
func (r *FolderReads) begin(key folderReadKey, limit time.Duration, giveUp time.Time) (until time.Time, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for {
		same := r.running[key]
		if same == nil {
			same = &sameReads{ended: make(chan struct{})}
		}
		wake, now := giveUp, time.Now()
		stuckSoon := false
		for _, u := range same.until {
			if u.Before(wake) {
				wake = u
			}
			stuckSoon = stuckSoon || !now.Add(sameMoment).Before(u)
		}
		full := len(same.until) >= foldersAtOnce
		if !now.Before(wake) {
			if full && !stuckSoon {
				return time.Time{}, errFolderBusy
			}
			return time.Time{}, ErrFolderNoAnswer
		}
		if !full {
			until = now.Add(limit)
			same.until = append(same.until, until)
			if r.running == nil {
				r.running = map[folderReadKey]*sameReads{}
			}
			r.running[key] = same
			return until, nil
		}
		ended := same.ended
		r.mu.Unlock()
		select {
		case <-ended:
		case <-time.After(time.Until(wake)):
		}
		r.mu.Lock()
	}
}

// end gives the place back that begin gave until.
func (r *FolderReads) end(key folderReadKey, until time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	same := r.running[key]
	i := slices.Index(same.until, until)
	same.until = slices.Delete(same.until, i, i+1)
	close(same.ended)
	same.ended = make(chan struct{})
	if len(same.until) == 0 {
		delete(r.running, key)
	}
}

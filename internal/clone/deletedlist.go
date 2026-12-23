package clone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
)

// The deleted list is the host's own memory of the box/<b> branches a person
// deleted although their work is on no other branch (DiscardBoxBranch). The box
// still has the work, and a return brings home every branch whose tip the host
// lacks, so without this list the next return would bring it back.
//
// It is one file per clone_of, not per clone and not part of the return state:
// two private copies can share a repo and its box/* branches, each return
// rewrites its own state, and that file's size cap protects other marks. Like
// the other records it lives in the host data dir and is only reached through
// os.Root, so nothing a box writes can forge an entry.
//
// Every doubt is resolved towards "the work comes home again": a list that
// cannot be read leaves nothing out, and an entry that is lost only brings a
// branch back.
const (
	deletedListDir = "clone-deleted" // <dataDir>/clone-deleted/<cloneKeyHash(clone_of)>.json, 0600, dir 0700
	maxDeletedFile = 256 << 10
	// maxDeletedBranches bounds the list. The oldest go first; such a branch may
	// come home again.
	maxDeletedBranches = 200
	// deletedLockRetry is how often a taken lock is tried again.
	deletedLockRetry = 25 * time.Millisecond
)

// DeletedBranch is one box/<Branch> that was deleted at Tip and must stay away.
type DeletedBranch struct {
	Branch string    `json:"branch"` // after "box/"; always passes ValidBranch
	Tip    string    `json:"tip"`    // a full commit id
	At     time.Time `json:"at"`
	// Gone is the copies (cloneKeyHash of the clone dir) whose last complete
	// listing had no work left that this entry keeps away. With every copy of
	// the repo in it the entry goes (tidyDeleted).
	Gone []string `json:"gone,omitempty"`
}

type deletedFile struct {
	V       int             `json:"v"` // 1
	Deleted []DeletedBranch `json:"deleted"`
}

// ReadDeleted is the deleted list of the repo of, oldest first; nil without a
// file. A link, a file that is not a regular one or is over the cap, and any
// entry that is not one this package writes, is an error for the whole list.
// It takes no lock: the file is only ever replaced by a rename.
func ReadDeleted(dataDir, of string) ([]DeletedBranch, error) {
	name, err := cloneKeyHash(of)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dataDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.OpenRoot(deletedListDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return readDeletedIn(dir, name+".json")
}

// ForgetDeleted drops the entry of branch at tip, or every entry of branch when
// tip is "", so a return may bring that work home again. It reports whether
// something went. No list is not an error and makes no file.
func ForgetDeleted(ctx context.Context, dataDir, of, branch, tip string) (bool, error) {
	if list, err := ReadDeleted(dataDir, of); err != nil || len(list) == 0 {
		return false, err
	}
	l, err := lockDeleted(ctx, dataDir, of)
	if err != nil {
		return false, err
	}
	defer l.unlock()
	list, err := l.read()
	if err != nil {
		return false, err
	}
	kept := slices.DeleteFunc(slices.Clone(list), func(e DeletedBranch) bool {
		return e.Branch == branch && (tip == "" || e.Tip == tip)
	})
	if len(kept) == len(list) {
		return false, nil
	}
	if err := l.write(kept); err != nil {
		return false, err
	}
	return true, nil
}

// withDeleted is list with e as its newest entry. An entry of the same branch at
// the same tip is replaced: who is done with it (Gone) starts over.
func withDeleted(list []DeletedBranch, e DeletedBranch) []DeletedBranch {
	out := slices.DeleteFunc(slices.Clone(list), func(o DeletedBranch) bool { return o.Branch == e.Branch && o.Tip == e.Tip })
	return append(out, e)
}

// hasEntry reports whether list has this very entry: the same branch at the same
// tip, deleted at the same moment.
func hasEntry(list []DeletedBranch, e DeletedBranch) bool {
	return slices.ContainsFunc(list, func(o DeletedBranch) bool {
		return o.Branch == e.Branch && o.Tip == e.Tip && o.At.Equal(e.At)
	})
}

// lockedDeleted is one repo's list with its lock held.
type lockedDeleted struct {
	dir  *os.Root
	file string
	lock *os.File
}

func (l *lockedDeleted) read() ([]DeletedBranch, error)   { return readDeletedIn(l.dir, l.file) }
func (l *lockedDeleted) write(list []DeletedBranch) error { return writeDeletedIn(l.dir, l.file, list) }

// unlock closes the lock file, which drops the lock.
func (l *lockedDeleted) unlock() { l.lock.Close(); l.dir.Close() }

// lockDeleted takes the exclusive lock of of's list: the daemon and the CLI are
// separate processes, and so are two returns of two copies of one repo.
//
// DiscardBoxBranch holds it from before it writes the entry until the ref is
// gone. That can take seconds, so the wait follows ctx: LOCK_NB with a retry,
// not a flock call that blocks past a closed page or a return's deadline.
func lockDeleted(ctx context.Context, dataDir, of string) (*lockedDeleted, error) {
	name, err := cloneKeyHash(of)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.MkdirAll(deletedListDir, 0o700); err != nil {
		return nil, err
	}
	dir, err := root.OpenRoot(deletedListDir)
	if err != nil {
		return nil, err
	}
	// A first creation racing another writer can fail with a spurious ENOENT on
	// macOS (#293, #346); see openCreateRetryENOENT.
	f, err := openCreateRetryENOENT(func() (*os.File, error) {
		return dir.OpenFile(name+".lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	})
	if err != nil {
		dir.Close()
		return nil, err
	}
	fail := func(err error) (*lockedDeleted, error) {
		f.Close()
		dir.Close()
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return fail(fmt.Errorf("waiting for the list of deleted branches: %w", err))
		}
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return &lockedDeleted{dir: dir, file: name + ".json", lock: f}, nil
		case errors.Is(err, syscall.EINTR):
			continue
		case !errors.Is(err, syscall.EWOULDBLOCK):
			return fail(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(deletedLockRetry):
		}
	}
}

func readDeletedIn(dir *os.Root, file string) ([]DeletedBranch, error) {
	raw, err := readBoxFile(dir, file, maxDeletedFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list of deleted branches: %w", err)
	}
	var df deletedFile
	if err := json.Unmarshal(raw, &df); err != nil {
		return nil, fmt.Errorf("list of deleted branches %s: %w", file, err)
	}
	if df.V != 1 {
		return nil, fmt.Errorf("list of deleted branches %s: version %d is not one this CuliBox reads", file, df.V)
	}
	// The names and tips reach git and the page: one that is not what was written
	// makes the whole file suspect.
	for i, e := range df.Deleted {
		bad := func(what string) ([]DeletedBranch, error) {
			return nil, fmt.Errorf("list of deleted branches %s: entry %d has no usable %s", file, i+1, what)
		}
		if ValidBranch(e.Branch) != nil {
			return bad("branch name")
		}
		if !shaRE.MatchString(e.Tip) {
			return bad("commit id")
		}
		if slices.ContainsFunc(e.Gone, func(k string) bool { return len(k) != 64 || !hexRE.MatchString(k) }) {
			return bad("copy key")
		}
	}
	return df.Deleted, nil
}

// writeDeletedIn replaces the list. Past maxDeletedBranches, or past what a
// read accepts, the oldest entries go. An empty list is no file, so a return
// takes no lock and runs no git for it.
func writeDeletedIn(dir *os.Root, file string, list []DeletedBranch) error {
	if len(list) == 0 {
		if err := dir.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if len(list) > maxDeletedBranches {
		list = list[len(list)-maxDeletedBranches:]
	}
	for {
		data, err := json.Marshal(deletedFile{V: 1, Deleted: list})
		if err != nil {
			return err
		}
		if len(data) <= maxDeletedFile {
			return replaceFileIn(dir, file, data)
		}
		if len(list) == 1 {
			return fmt.Errorf("the list of deleted branches is larger than %d bytes", maxDeletedFile)
		}
		list = list[1:]
	}
}

// cover is what is known of one tip against the deleted list.
type cover int

const (
	coverNo      cover = iota // not deleted work: it comes home
	coverYes                  // a listed tip, or an ancestor of one
	coverUnknown              // could not be checked: it comes home, and no entry goes because of it
)

// deletedCover says which of tips (commits the host has on no branch) are work a
// person deleted: a listed tip, or an ancestor of one, since a smaller branch
// inside the deleted work was home through it and must not turn up under its own
// name now. An equal tip needs no git, so it holds after git gc too.
func deletedCover(ctx context.Context, g Git, of string, list []DeletedBranch, tips []string) map[string]cover {
	res := make(map[string]cover, len(tips))
	var ask, listed []string
	for _, e := range list {
		if !slices.Contains(listed, e.Tip) {
			listed = append(listed, e.Tip)
		}
	}
	for _, t := range tips {
		if _, seen := res[t]; seen {
			continue
		}
		res[t] = coverUnknown
		if slices.Contains(listed, t) {
			res[t] = coverYes
		} else {
			ask = append(ask, t)
		}
	}
	sg, ok := g.(StdinGit)
	if len(ask) == 0 || !ok {
		return res
	}
	types, err := objectTypes(ctx, sg, of, slices.Concat(listed, ask))
	if err != nil {
		return res
	}
	var not strings.Builder
	for _, t := range listed {
		if types[t] == "commit" {
			not.WriteString("^" + t + "\n")
		}
	}
	for _, t := range ask {
		// A commit the host does not have is in the history of none it has.
		if types[t] != "commit" || not.Len() == 0 {
			res[t] = coverNo
			continue
		}
		// t without everything the listed tips reach: nothing left means t is in one
		// of them. t is always given and known to be there, for a rev-list of nothing
		// but "^" ids prints nothing as well.
		out, err := sg.RunStdin(ctx, of, CleanEnv(), strings.NewReader(t+"\n"+not.String()), hardened("rev-list", "--max-count=1", "--stdin")...)
		switch {
		case err != nil:
		case len(strings.TrimSpace(string(out))) == 0:
			res[t] = coverYes
		default:
			res[t] = coverNo
		}
	}
	return res
}

// tidyLockWait bounds how long a return waits for the list to tidy it. A delete
// holds it for the time of one transaction; past that the next return does it.
const tidyLockWait = 5 * time.Second

// tidyDeleted drops the entries that have done their work, after a listing of
// r.Clone in which every branch was looked at:
//
//   - the host has the entry's tip on a branch again, so no return brings it;
//   - no copy of the repo has work left that the entry keeps away. Each return
//     sees only its own copy, so it marks that copy in Gone, and the entry goes
//     when every copy is marked or has no folder. A copy still needs an entry
//     while a branch of it that is not home is covered by it, whatever the name.
//
// covered is deletedCover of the copy's branches that are not home, against
// read, the list as this return read it. An entry that is not in read, or not
// older than listedFrom, is not judged by this copy: its branch may have been
// made, brought home and deleted after the clone was listed.
//
// It holds the list's lock throughout, so it never sees a delete half done
// (DiscardBoxBranch): the entry written and the ref still there.
func tidyDeleted(ctx context.Context, g Git, r ReturnRequest, read []DeletedBranch, covered map[string]cover, listedFrom time.Time) error {
	sg, ok := g.(StdinGit)
	if !ok {
		return errors.New("this git runner cannot take stdin")
	}
	self, err := cloneKeyHash(r.Clone.Dir)
	if err != nil {
		return err
	}
	lctx, cancel := context.WithTimeout(ctx, tidyLockWait)
	defer cancel()
	l, err := lockDeleted(lctx, r.DataDir, r.Clone.Of)
	if err != nil {
		return err
	}
	defer l.unlock()
	list, err := l.read()
	if err != nil || len(list) == 0 {
		return err
	}
	tips := make([]string, len(list))
	for i, e := range list {
		tips[i] = e.Tip
	}
	inHost, err := TipsInHost(ctx, sg, r.Clone.Of, tips)
	if err != nil {
		return err
	}
	types, err := objectTypes(ctx, sg, r.Clone.Of, tips)
	if err != nil {
		return err
	}
	maybe := false // some branch of the copy is, or may be, deleted work
	for _, c := range covered {
		maybe = maybe || c != coverNo
	}
	needed := func(e DeletedBranch) (bool, error) {
		if _, listed := covered[e.Tip]; listed {
			return true, nil
		}
		if !maybe || types[e.Tip] != "commit" {
			return false, nil // nothing to cover, or only an equal tip could be
		}
		// The deleted commits: what the entry's tip reaches and no branch does.
		out, err := sg.RunStdin(ctx, r.Clone.Of, CleanEnv(), strings.NewReader(e.Tip+"\n"), hardened("rev-list", "--stdin", "--not", "--branches")...)
		if err != nil {
			return false, err
		}
		for _, c := range strings.Fields(string(out)) {
			if covered[c] != coverNo {
				return true, nil
			}
		}
		return false, nil
	}
	copies := copyKeys(r)
	var kept []DeletedBranch
	changed := false
	for _, e := range list {
		if inHost[e.Tip] {
			changed = true
			continue
		}
		judged := e.At.Before(listedFrom) && hasEntry(read, e)
		if !judged {
			kept = append(kept, e)
			continue
		}
		need, err := needed(e)
		if err != nil {
			return err
		}
		if marked := slices.Contains(e.Gone, self); marked == need {
			changed = true
			e.Gone = slices.DeleteFunc(slices.Clone(e.Gone), func(k string) bool { return k == self })
			if !need {
				e.Gone = append(e.Gone, self)
			}
		}
		if copies != nil && !slices.ContainsFunc(copies, func(k string) bool { return !slices.Contains(e.Gone, k) }) {
			changed = true
			continue
		}
		kept = append(kept, e)
	}
	if !changed {
		return nil
	}
	return l.write(kept)
}

// copyKeys is the Gone keys of the copies of r's repo that have a folder, this
// one included; nil when the copies are not known. A folder that cannot be
// looked at counts as there.
func copyKeys(r ReturnRequest) []string {
	if r.Copies == nil {
		return nil
	}
	keys := []string{}
	for _, dir := range append([]string{r.Clone.Dir}, r.Copies...) {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		k, err := cloneKeyHash(dir)
		if err != nil {
			return nil
		}
		keys = append(keys, k)
	}
	return keys
}

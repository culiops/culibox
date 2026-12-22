package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

// The service's part for a folder of the user's own programs (KindFolder): its
// check, its add, the view of its files and its removal. Nothing is staged: the
// folder is live, and only its path is kept.

// Texts of the refusals of a folder. Each is one constant so the founder can
// change it in one place.
const (
	FolderPathText = "Give the full path of a folder, starting with /."
	FolderFileText = "This is a file. Give the folder that holds it."
	// FolderUnsafeFormat takes FolderVerdict.Reason.
	FolderUnsafeFormat = "CuliBox cannot use this folder: %s."
	// FolderSameFormat and FolderOverlapFormat take the name of the entry.
	FolderSameFormat    = "The library already has this folder as %s."
	FolderOverlapFormat = "This folder overlaps %s, which is already in the library."
	// FolderNotCheckedText is for a check that could not be made (code
	// folder_not_checked). Draft, mine: not in the plan's Words table yet.
	FolderNotCheckedText = "CuliBox could not check this folder. The full error is in the CuliBox log."
)

// boxPlatform is the box image's platform. The box image is the docker
// daemon's, which runs on this machine or, on macOS, in a VM on it: the same
// processor either way.
const boxPlatform = "linux/" + runtime.GOARCH

// FolderGuard keeps boxes from writing to the folders of the Library. Pending
// protects a folder while an add checks it, until release is called; Commit
// keeps it protected once it is in the Library, and Drop lets it go once it is
// not. The service calls Commit and Drop while it is locked, so they must not
// call the service.
type FolderGuard interface {
	Pending(p string) (release func())
	Commit(p string)
	Drop(p string)
}

// folderHooks is what SetFolderEnv set.
type folderHooks struct {
	env   FolderEnv
	probe func([]string) (map[string]bool, error)
	guard FolderGuard
}

// SetFolderEnv lets the service check and add folders of programs: env is the
// checks' view of this machine, probe asks the box image which programs it has
// (nil when there is none to ask), guard protects the folders. Until it is
// called a path is refused like any other text that is no address.
func (s *Service) SetFolderEnv(env FolderEnv, probe func([]string) (map[string]bool, error), guard FolderGuard) {
	s.mu.Lock()
	s.folders = &folderHooks{env, probe, guard}
	s.mu.Unlock()
}

func (s *Service) folderHooks() *folderHooks {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.folders
}

// FolderCheck is the "folder" of a check result.
type FolderCheck struct {
	// Path is the folder as it is: the page shares it with the box VM by it. The
	// texts of the inventory are in the form the screen shows.
	Path string `json:"path"`
	Name string `json:"name"`
	FolderInventory
	// NotShared is absent when a box can read the folder.
	NotShared *FolderNotShared `json:"not_shared,omitempty"`
}

// FolderNotShared says why the box VM cannot read a folder. State is
// "not_shared", or "pending" for a folder that is listed and not applied yet.
type FolderNotShared struct {
	State string `json:"state"`
}

// stagedFolder is the folder of a staged check.
type stagedFolder struct {
	path string
	inv  FolderInventory
}

// checkFolder checks the folder p, lists what it holds and stages the answer.
func (s *Service) checkFolder(ctx context.Context, h *folderHooks, p string) (CheckResult, error) {
	if !s.takeSlot() {
		return CheckResult{}, errBusy()
	}
	defer s.freeSlot()
	// A slash at the end is how a shell completes a folder's name.
	if p = strings.TrimRight(p, "/"); p == "" {
		p = "/"
	}
	v, err := s.passFolder(ctx, h.env, p)
	if err != nil {
		return CheckResult{}, err
	}
	if err := s.folderClash(p); err != nil {
		return CheckResult{}, err
	}
	onDisk, err := readAlone(ctx, s, p, func() (folderOnDisk, error) { return readFolder(p) })
	if err != nil {
		return CheckResult{}, folderCheckFailed(ctx, p, quotedError{err})
	}
	// Not in the folder's turn: the image can take minutes to answer.
	inv, err := waitFor(ctx, func() (FolderInventory, error) { return onDisk.inventory(h.probe, boxPlatform), nil })
	if err != nil {
		return CheckResult{}, folderCheckFailed(ctx, p, quotedError{err})
	}
	id, err := newID(s.randSrc)
	if err != nil {
		return CheckResult{}, err
	}
	name := folderName(p)
	s.stage(&check{id: id, kind: KindFolder, at: s.now(), name: name, folder: &stagedFolder{path: p, inv: inv}})
	f := &FolderCheck{Path: p, Name: name, FolderInventory: inv}
	if ns := v.NotShared; ns != nil {
		f.NotShared = &FolderNotShared{State: "not_shared"}
		if ns.Pending {
			f.NotShared.State = "pending"
		}
	}
	return CheckResult{Check: id, Kind: KindFolder, Name: name, Folder: f}, nil
}

// passFolder is CheckFolder with its answer as an error: nil for a folder boxes
// may use, a *Refusal for one they may not or that could not be checked, and
// ctx's own error when the caller gave up.
func (s *Service) passFolder(ctx context.Context, env FolderEnv, p string) (FolderVerdict, error) {
	v, err := readAlone(ctx, s, p, func() (FolderVerdict, error) { return CheckFolder(env, p) })
	if err != nil {
		return v, folderCheckFailed(ctx, p, err)
	}
	switch v.Code {
	case "":
		return v, nil
	case FolderPath:
		return v, &Refusal{Code: "folder_path", Text: FolderPathText}
	case FolderFile:
		return v, &Refusal{Code: "folder_file", Text: FolderFileText}
	case FolderWritable:
		return v, &Refusal{Code: "folder_writable", Text: fmt.Sprintf(FolderWritableFormat, v.Reason)}
	}
	return v, &Refusal{Code: "folder_unsafe", Text: fmt.Sprintf(FolderUnsafeFormat, v.Reason)}
}

// folderCheckFailed is the refusal when p could not be checked. err goes to the
// log only; what it holds from the disk is quoted already.
func folderCheckFailed(ctx context.Context, p string, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	log.Printf("library: %s %q was not checked: %v", box.ToolFolderKind, p, err)
	return &Refusal{Code: "folder_not_checked", Text: FolderNotCheckedText}
}

// waitFor is what f answers, or ctx's error once ctx ends. A folder on a
// network disk that does not answer can hold a read for ever, and nothing stops
// that read: f is then left behind, so it must change nothing. A panic is an
// error, because outside the request nothing else would catch it.
func waitFor[T any](ctx context.Context, f func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		var a answer
		defer func() {
			if r := recover(); r != nil {
				logFolderPanic(r)
				a.err = fmt.Errorf("panic: %q", fmt.Sprint(r))
			}
			ch <- a
		}()
		a.v, a.err = f()
	}()
	select {
	case a := <-ch:
		return a.v, a.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}

// logFolderPanic logs what a read of a folder panicked with, and where.
func logFolderPanic(r any) {
	log.Printf("library: a read of a %s panicked: %q\n%s", box.ToolFolderKind, fmt.Sprint(r), debug.Stack())
}

// folderReadStale is how long a read of a folder may run before another may
// start beside it; it doubles with every read that is still running.
const folderReadStale = 5 * time.Minute

// folderStale reports whether another read of a folder may start: age is the
// youngest one's, running how many have not ended. A read that hangs for ever
// must not take its folder with it until a restart, and few may be left behind: 9
// after a day of asking, 17 after a year.
func folderStale(age time.Duration, running int) bool {
	return age >= folderReadStale<<(running-1)
}

// folderTurnWait is how long a read waits for the one before it. A var so a test
// can lower it.
var folderTurnWait = 5 * time.Second

// folderReads is the reads of folders that have not ended, by path, the oldest
// first. The zero value is ready to use.
type folderReads struct {
	mu      sync.Mutex
	running map[string][]*folderRead
}

type folderRead struct {
	since time.Time
	done  chan struct{} // closed when it ends
}

// errFolderReading: an earlier read of the folder has not ended.
type errFolderReading struct{ since time.Time }

func (e errFolderReading) Error() string {
	return "an earlier read of it has not ended since " + e.since.Format(time.RFC3339)
}

// start begins a read of p at now, or returns the one to wait for. A stale one is
// left behind (folderStale).
func (r *folderReads) start(p string, now time.Time) (mine, before *folderRead) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.running[p]); n > 0 {
		last := r.running[p][n-1]
		if !folderStale(now.Sub(last.since), n) {
			return nil, last
		}
		log.Printf("library: %s %q: %v; reading it again beside that (%d not ended)", box.ToolFolderKind, p, errFolderReading{last.since}, n)
	}
	mine = &folderRead{since: now, done: make(chan struct{})}
	if r.running == nil {
		r.running = map[string][]*folderRead{}
	}
	r.running[p] = append(r.running[p], mine)
	return mine, nil
}

func (r *folderReads) end(p string, fr *folderRead) {
	r.mu.Lock()
	defer r.mu.Unlock()
	left := slices.DeleteFunc(r.running[p], func(o *folderRead) bool { return o == fr })
	if r.running[p] = left; len(left) == 0 {
		delete(r.running, p)
	}
	close(fr.done)
}

// readAlone is waitFor for a read of the folder p, one at a time (but see
// start): a folder that hangs then holds one read, however often it is asked for.
// A later read waits for the running one, folderTurnWait at most, and then makes
// its own. It does not take the other's answer: an add must read where boxes
// write after its Pending. f reads the disk and nothing else, so that nobody
// waits here for docker.
func readAlone[T any](ctx context.Context, s *Service, p string, f func() (T, error)) (T, error) {
	var none T
	turn := time.NewTimer(folderTurnWait)
	defer turn.Stop()
	for {
		mine, before := s.folderReads.start(p, s.now())
		if mine != nil {
			return waitFor(ctx, func() (T, error) {
				defer s.folderReads.end(p, mine)
				return f()
			})
		}
		select {
		case <-before.done:
		case <-turn.C:
			return none, errFolderReading{before.since}
		case <-ctx.Done():
			return none, fmt.Errorf("%w; %w", ctx.Err(), errFolderReading{before.since})
		}
	}
}

// folderClash refuses p when it is, is inside or holds a folder of the Library:
// a box mounts each at its own path, so one mount would lie in the other. Only
// the paths are compared, so a folder that does not answer stops nothing here.
func (s *Service) folderClash(p string) error {
	for _, e := range s.st.List() {
		if e.Kind != KindFolder {
			continue
		}
		inside, holds := pathIn(p, e.Source.Path), pathIn(e.Source.Path, p)
		switch {
		case inside && holds:
			return &Refusal{Code: "folder_same", Text: fmt.Sprintf(FolderSameFormat, e.Name)}
		case inside || holds:
			return &Refusal{Code: "folder_overlap", Text: fmt.Sprintf(FolderOverlapFormat, e.Name)}
		}
	}
	return nil
}

// pathIn reports whether p is dir or below it, by the text of two clean paths.
func pathIn(p, dir string) bool {
	if foldPaths {
		return foldedIn(p, dir)
	}
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// folderName is the name a folder is offered under: its own name lowercased,
// every character outside [a-z0-9_-] replaced by "-", at most 63 characters. It
// is "" when the result is not a valid name.
func folderName(p string) string {
	name := nameCharsRE.ReplaceAllString(strings.ToLower(filepath.Base(p)), "-")
	if name = name[:min(len(name), 63)]; !ValidName(name) {
		return ""
	}
	return name
}

// folderNameErr is the refusal for a name a folder entry cannot take, or nil.
func (s *Service) folderNameErr(name string) error {
	if !ValidName(name) {
		return refuseBadPick("bad_name", BadNameText)
	}
	if _, ok := s.st.Get(KindFolder, name); ok {
		return refuseTaken(name)
	}
	return nil
}

// addFolder adds a checked folder. c is a copy of the staged check: s.mu is not
// held while the folder is checked again, which reads the disk, so the check is
// looked up again by id afterwards.
//
// The guard protects the folder before that second check and until the add is
// over. A box that starts meanwhile either finds the folder protected, or has
// recorded its workspace, which the check then finds. Whatever fails, only this
// add's own hold ends (release): Drop would also let go of a folder that is in
// the Library.
func (s *Service) addFolder(ctx context.Context, c *check, p AddPick, actor string) ([]Entry, error) {
	if err := s.folderNameErr(p.Name); err != nil {
		return nil, err
	}
	if !s.takeSlot() {
		return nil, errBusy()
	}
	defer s.freeSlot()
	h, dir := s.folderHooks(), c.folder.path
	// It passed when it was staged. Asked again because a "/" under Pending
	// would stop every box.
	if err := config.CheckToolFolderShape(dir); err != nil {
		return nil, folderCheckFailed(ctx, dir, err)
	}
	release := h.guard.Pending(dir)
	defer release()
	if _, err := s.passFolder(ctx, h.env, dir); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.checks[c.id]
	if !ok {
		return nil, ErrCheckExpired
	}
	if s.now().Sub(cur.at) > checkTTL {
		s.dropLocked(cur)
		return nil, ErrCheckExpired
	}
	// Under the lock, so that of two adds of one folder the second is refused.
	if err := s.folderClash(dir); err != nil {
		return nil, err
	}
	facts := &FolderFacts{BoxAsked: !c.folder.inv.ProbeFailed, Checked: c.at}
	for _, pr := range c.folder.inv.Programs {
		if pr.BoxHas && ValidProgramName(pr.File) {
			facts.BoxHas = append(facts.BoxHas, pr.File)
		}
	}
	e := Entry{Name: p.Name, Kind: KindFolder, Origin: OriginAdded, Source: Source{Type: SourceFolder, Path: dir}, Facts: facts}
	if err := s.st.Add(e, "", actor); err != nil {
		return nil, storeErr(KindFolder, p.Name, err)
	}
	h.guard.Commit(dir)
	delete(s.checks, c.id)
	added, _ := s.st.Get(KindFolder, p.Name)
	return []Entry{added}, nil
}

// Remove is Store.Remove, and lets go of the folder of a folder entry. Both
// happen under s.mu, as an add's store write and Commit do: otherwise a folder
// added again in between would lose its protection.
func (s *Service) Remove(k Kind, name, actor string) error {
	if k != KindFolder {
		return s.st.Remove(k, name, actor)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.st.Get(k, name)
	err := s.st.Remove(k, name, actor)
	// The list decides, not err: the store can fail after the entry is gone, and
	// a list edited by hand can hold the folder under a second name.
	inUse := slices.ContainsFunc(s.st.List(), func(o Entry) bool { return o.Kind == KindFolder && o.Source.Path == e.Source.Path })
	if ok && !inUse && s.folders != nil {
		s.folders.guard.Drop(e.Source.Path)
	}
	return err
}

// folderFile is a file the check of f listed, for viewing, as it is now: a program, a file
// that looks like a secret, or the file in the folder a link leads to. shown is
// its text on the page. Two files can have the same one (it is cut and
// escaped), and then neither is read. Whatever stops the read is ErrBadPath,
// but for a file that is too large; a folder that does not answer before ctx ends
// is one of them.
func (s *Service) folderFile(ctx context.Context, f *stagedFolder, shown string) ([]byte, error) {
	var files []string
	take := func(text, file string) {
		if text == shown && file != "" && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	for _, p := range f.inv.Programs {
		take(p.Name, p.File)
	}
	for _, l := range f.inv.Links {
		take(l.Target, l.File)
	}
	for _, x := range f.inv.Secrets {
		take(x.Path, x.File)
	}
	if len(files) != 1 {
		return nil, ErrBadPath
	}
	b, err := readAlone(ctx, s, f.path, func() ([]byte, error) { return readInFolder(f.path, files[0]) })
	if err != nil && !errors.Is(err, ErrFileTooLarge) {
		// The page only says that the file cannot be shown.
		late := errors.Is(err, context.DeadlineExceeded) || errors.As(err, new(errFolderReading))
		if late && !errors.Is(err, context.Canceled) {
			log.Printf("library: %s %q: a file was not shown: %v", box.ToolFolderKind, f.path, err)
		}
		return nil, fmt.Errorf("%w: %q", ErrBadPath, err.Error())
	}
	return b, err
}

// readInFolder reads the regular file rel of the folder dir. No part of either
// path may be a link: dir had none when it was checked.
func readInFolder(dir, rel string) ([]byte, error) {
	root, err := os.OpenRoot(dir + "/.")
	if err != nil {
		return nil, err
	}
	defer root.Close()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	if now, err := os.Lstat(dir); err != nil || real != dir || !os.SameFile(now, opened) {
		return nil, errors.New("the folder was replaced")
	}
	f, err := openRegular(root, rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readView(f)
}

// FolderCounts counts the programs in folders for a list that must stay fast.
// The zero value is ready to use.
type FolderCounts struct {
	mu     sync.Mutex
	byPath map[string]*folderCounted // the folders of the latest list
	// programs is FolderPrograms and now is time.Now; a test replaces them.
	programs func(p string) ([]string, error)
	now      func() time.Time
}

// folderCounted is the counts of one folder.
type folderCounted struct {
	running []*folderCount // the oldest first
	// last is the count that began last of those that ended, nil for none. It is
	// shown when it was late: no list had its answer.
	last *folderCount
}

// folderCount is one count of a folder; n and ok are set when done is closed.
type folderCount struct {
	since time.Time
	done  chan struct{}
	n     int
	ok    bool
	// late: it took longer than a list waits. No list waits for it again, and
	// its answer is kept for the next one. Guarded by FolderCounts.mu.
	late bool
	// gone: the folder left the list while it ran, so its answer is not used.
	// Guarded by FolderCounts.mu.
	gone bool
}

// Count is how many programs are directly in each of paths now, up to
// listedEntriesMax, and -1 for a folder that is not there. It waits at most wait
// for all of them together. A folder that has not answered by then, or cannot be
// read, is not in the map. paths is the whole list: a folder that is not in it is
// forgotten.
//
// A folder that takes longer than wait shows on the next list, which does not
// wait for it: that list gets the late answer and starts another count behind it.
//
// A read that hangs cannot be stopped, so a folder that is still being read is
// not read again at once. When the read is stale another starts beside it
// (folderStale).
func (c *FolderCounts) Count(paths []string, wait time.Duration) map[string]int {
	counts := make(map[string]*folderCount, len(paths))
	late := map[string]bool{}
	c.mu.Lock()
	c.forgetOthers(paths)
	for _, p := range paths {
		if counts[p] == nil {
			counts[p], late[p] = c.start(p, wait)
		}
	}
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	for p, fc := range counts {
		if !late[p] {
			select {
			case <-fc.done:
			case <-ctx.Done():
			}
		}
	}
	// Under the lock, as the end of a count is: one that ends now either answers
	// this list or knows that it is late.
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int, len(counts))
	for p, fc := range counts {
		select {
		case <-fc.done:
			if fc.ok && !fc.gone {
				out[p] = fc.n
			}
		default:
			fc.late = true
		}
	}
	return out
}

// forgetOthers forgets the folders that are not in paths: one that is added
// again must not show a number from before. Its running counts stay, because they
// cannot be stopped and few may run, but their answers are not used. c.mu is held.
func (c *FolderCounts) forgetOthers(paths []string) {
	for p, f := range c.byPath {
		if slices.Contains(paths, p) {
			continue
		}
		f.last = nil
		for _, fc := range f.running {
			fc.gone = true
		}
		if len(f.running) == 0 {
			delete(c.byPath, p)
		}
	}
}

// start begins to count p, unless a count that is not stale is running, and is
// the count whose answer a list takes; late says not to wait for it. wait is how
// long the list waits. c.mu is held.
func (c *FolderCounts) start(p string, wait time.Duration) (fc *folderCount, late bool) {
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	at := now()
	f := c.byPath[p]
	if f == nil {
		f = &folderCounted{}
		if c.byPath == nil {
			c.byPath = map[string]*folderCounted{}
		}
		c.byPath[p] = f
	}
	if n := len(f.running); n > 0 {
		fc = f.running[n-1]
		if folderStale(at.Sub(fc.since), n) {
			log.Printf("library: %s %q: %v; counting its programs again beside that (%d not ended)", box.ToolFolderKind, p, errFolderReading{fc.since}, n)
			fc = nil
		}
	}
	if fc == nil {
		fc = &folderCount{since: at, done: make(chan struct{})}
		f.running = append(f.running, fc)
		go c.run(p, f, fc, now, wait)
	}
	if f.last != nil && f.last.late {
		return f.last, false
	}
	return fc, fc.late || fc.gone
}

// run counts p for fc.
func (c *FolderCounts) run(p string, f *folderCounted, fc *folderCount, now func() time.Time, wait time.Duration) {
	n, ok := 0, false
	defer func() {
		if r := recover(); r != nil {
			logFolderPanic(r) // the count stays unknown
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		fc.n, fc.ok = n, ok
		fc.late = fc.late || now().Sub(fc.since) >= wait
		f.running = slices.DeleteFunc(f.running, func(o *folderCount) bool { return o == fc })
		// A read that hung can end after one that began later.
		if !fc.gone && (f.last == nil || !fc.since.Before(f.last.since)) {
			f.last = fc
		}
		if len(f.running) == 0 && f.last == nil && c.byPath[p] == f {
			delete(c.byPath, p)
		}
		close(fc.done)
	}()
	read := c.programs
	if read == nil {
		read = FolderPrograms
	}
	names, err := read(p)
	switch {
	case err == nil, errors.Is(err, ErrFolderPartial):
		n, ok = len(names), true
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		n, ok = -1, true
	}
}

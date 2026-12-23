package account

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/culiops/culibox/internal/renamex"
)

// The mover of Combine: it brings the Host chats that ran on claude-box into
// the default account's config folder, so /resume lists them there.
//
// A chat is projects/<slug>/<id>.jsonl, the folder projects/<slug>/<id>/ (its
// subagents and tool results) and the folder file-history/<id>/. The .jsonl
// moves last: while it is at the old place the chat still belongs there, and a
// later run finishes what this one left. No name at the target is ever
// replaced. On one disk everything is a rename, or a link and an unlink. Else
// each file is copied under a temp name, checked, and only then given its
// name, and the source goes last.
//
// Every step works on one name in an open folder, never on a path, so no link
// is followed on the way. The person's own ~/.claude/projects and
// ~/.claude/file-history may be links and are resolved once.

const (
	historyDir = "file-history"
	// chatTmpPrefix starts the name of a copy that is not complete yet. It
	// does not end in .jsonl, so neither Claude Code nor a usage pass reads it.
	chatTmpPrefix = ".culibox-tmp-"
	// takenMax caps CombineResult.Taken.
	takenMax = 50
	// chatDepthMax caps how deep a chat's side folder is followed.
	chatDepthMax = 32
)

// chatIDRe is a conversation id as Claude Code makes them. Any other *.jsonl
// in a project folder (agent-*.jsonl of older versions) moves too, but is not
// a chat of its own.
var chatIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// chatFS are the calls a test replaces; step, when set, runs after each step.
var chatFS = struct {
	link   func(fromfd int, from string, tofd int, to string) error
	rename func(fromfd int, from string, tofd int, to string) error
	// name gives a finished copy its name in its folder.
	name func(fromfd int, from string, tofd int, to string) error
	out  func(*os.File) io.Writer
	sync func(*os.File) error
	list func(folder) ([]string, error)
	step func(string)
}{
	link: func(fromfd int, from string, tofd int, to string) error {
		return unix.Linkat(fromfd, from, tofd, to, 0)
	},
	rename: renamex.NoReplace,
	name:   renamex.NoReplace,
	out:    func(f *os.File) io.Writer { return f },
	sync:   (*os.File).Sync,
	list: func(d folder) ([]string, error) {
		if _, err := d.f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		return d.f.Readdirnames(-1)
	},
}

func chatStep(name string) {
	if chatFS.step != nil {
		chatFS.step(name)
	}
}

// InUse is what live Host sessions hold: conversations by id, and the project
// folders (slugs) of live sessions whose conversation is not known, where every
// chat waits.
type InUse struct {
	IDs   map[string]bool
	Slugs map[string]bool
}

// MoveHooks are what serve hands the mover. None is called with the Store's
// lock held.
type MoveHooks struct {
	// Paused runs its function while no usage pass runs, and hands it the
	// carry of read offsets (analytics.Service.Paused). nil: no usage data. When
	// it cannot, because the usage data cannot be opened, it returns
	// ErrUsageData without a call, and every chat waits.
	Paused func(context.Context, func(move func(from, to string) error) error) error
	// InUse is asked right before each move, inside Paused: it must not wait
	// for a usage pass. Required; an error stops the run.
	InUse func() (InUse, error)
	// Moved is told each chat counted in Chats, after its .jsonl moved. It must
	// not call MoveHostChats. A crash can lose the call, never the chat.
	Moved func(sid string)
}

// ErrUsageData: there is usage data, and it cannot be opened. A chat that moved
// without its read offsets would be counted again once it can.
var ErrUsageData = errors.New("the usage database cannot be opened")

// MoveHostChats moves the chats of the combined claude-box account into the
// default config folder: all of them, or with only set just those ids. It is
// safe to run again after any interruption, and two calls take turns chat by
// chat, so a Restart does not wait for a whole run.
//
// The result covers this call. Chats counts a chat in the call that takes its
// .jsonl out of the account folder, which happens once, also when an earlier
// call was cut off before that; a call cut off right after it returns no
// result, so that one chat is in no count. Waiting is the chats in use now, or,
// with Blocked, all that could not move.
// Taken names what stays because the target name holds something else, or
// because it is a link or another thing that does not move; such a chat stays
// whole. With an error the result is what was done until then. One chat that
// fails does not stop the others; a full disk or an ended ctx does.
func (s *Store) MoveHostChats(ctx context.Context, only []string, h MoveHooks) (CombineResult, error) {
	dir := s.CombinedDir()
	if dir == "" {
		return CombineResult{}, errors.New("account: claude-box is not combined with default")
	}
	if h.InUse == nil {
		return CombineResult{}, errors.New("account: moving chats needs to know which are in use")
	}
	if h.Paused == nil {
		h.Paused = func(_ context.Context, fn func(func(from, to string) error) error) error {
			return fn(func(string, string) error { return nil })
		}
	}
	cr, err := s.openAccountClaude(BoxAccount)
	if err != nil || cr == nil {
		return CombineResult{}, err
	}
	defer cr.Close()
	f, err := cr.Open(".")
	if err != nil {
		return CombineResult{}, err
	}
	root := folder{f, dir}
	defer root.close()
	src, err := root.open(projectsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return CombineResult{}, nil
	}
	if notFolder(err) { // a link, most likely: not followed, but not silent
		return CombineResult{Taken: []string{projectsDir}}, nil
	}
	if err != nil {
		return CombineResult{}, err
	}
	defer src.close()

	sum := sha256.Sum256([]byte(s.dataDir))
	m := &chatMover{s: s, ctx: ctx, h: h, only: only, src: src,
		tmp: chatTmpPrefix + hex.EncodeToString(sum[:4]) + "-"}
	defer m.close()
	if m.srcHist, err = root.open(historyDir); notFolder(err) {
		m.taken(historyDir)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return CombineResult{}, err
	}
	err = m.run()
	return m.res, err
}

// StillLeft is which of names, as earlier results listed them in Taken, a new
// full run cannot say again although they are still there: the side and history
// folders of chats whose .jsonl has moved. Every other name such a run finds, and
// says, itself.
func (s *Store) StillLeft(names []string) ([]string, error) {
	cr, err := s.openAccountClaude(BoxAccount)
	if err != nil || cr == nil {
		return nil, err
	}
	defer cr.Close()
	var left []string
	for _, n := range names {
		slug, id, ok := chatFolder(n)
		if !ok {
			continue
		}
		rel := filepath.Join(projectsDir, slug, id)
		if slug == historyDir {
			rel = filepath.Join(historyDir, id)
		}
		switch _, err := cr.Lstat(rel); {
		case err == nil:
			left = append(left, n)
		case !errors.Is(err, fs.ErrNotExist):
			return nil, err
		}
	}
	return left, nil
}

type chatMover struct {
	s    *Store
	ctx  context.Context
	h    MoveHooks
	only []string
	// tmp starts the temp names of this data folder. Another CuliBox of the
	// same user can be moving into the same ~/.claude.
	tmp              string
	src, dst         folder // projects
	srcHist, dstHist folder // file-history; zero until needed or when missing
	noUsage          error  // ErrUsageData, once met: the other chats wait too
	res              CombineResult
}

func (m *chatMover) close() {
	for _, d := range []folder{m.dst, m.srcHist, m.dstHist} {
		d.close()
	}
}

func (m *chatMover) run() error {
	slugs, err := m.src.names()
	if err != nil {
		return err
	}
	var errs []error
	failed := 0
	for _, slug := range slugs {
		stop := false
		for _, err := range m.slug(slug) {
			if failed++; len(errs) < 5 {
				errs = append(errs, err)
			}
			stop = stop || m.stops(err)
		}
		if stop {
			break
		}
	}
	if failed > len(errs) {
		errs = append(errs, fmt.Errorf("and %d more", failed-len(errs)))
	}
	return errors.Join(errs...)
}

// stopErr is an error the next chat would meet too.
type stopErr struct{ error }

func (e stopErr) Unwrap() error { return e.error }

func (m *chatMover) stops(err error) bool {
	var s stopErr
	return errors.As(err, &s) || errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) || m.ctx.Err() != nil
}

// locked runs fn as the only mover.
func (m *chatMover) locked(fn func() error) error {
	if err := m.ctx.Err(); err != nil {
		return stopErr{err}
	}
	select {
	case m.s.chatMove <- struct{}{}:
	case <-m.ctx.Done():
		return stopErr{m.ctx.Err()}
	}
	defer func() { <-m.s.chatMove }()
	return fn()
}

func (m *chatMover) taken(name string) {
	if !slices.Contains(m.res.Taken, name) {
		m.res.Taken = capTaken(append(m.res.Taken, name))
	}
}

// chatFolder is the id in the name of a chat's side or history folder in Taken.
func chatFolder(name string) (parent, id string, ok bool) {
	parent, id, ok = strings.Cut(name, "/")
	return parent, id, ok && chatIDRe.MatchString(id)
}

// capTaken drops names from the end until takenMax are left: first those a later
// run says again, so not the folders of chats that moved.
func capTaken(names []string) []string {
	for i := len(names) - 1; i >= 0 && len(names) > takenMax; i-- {
		if _, _, ok := chatFolder(names[i]); !ok {
			names = slices.Delete(names, i, i+1)
		}
	}
	return names[:min(len(names), takenMax)]
}

// MergeTaken is the names of two results as one list, sorted and capped.
func MergeTaken(a, b []string) []string {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return capTaken(slices.Compact(out))
}

// slug moves the chats of one project folder and returns what failed.
func (m *chatMover) slug(slug string) []error {
	src, err := m.src.open(slug)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if notFolder(err) {
		if st, err := m.src.lstat(slug); err == nil && isType(st, unix.S_IFLNK) && m.only == nil {
			m.taken(slug)
		}
		return nil
	}
	if err != nil {
		return []error{err}
	}
	defer src.close()
	names, err := src.names()
	if err != nil {
		return []error{err}
	}
	var chats, loose []string
	for _, n := range names {
		id, ok := strings.CutSuffix(n, ".jsonl")
		switch {
		case !ok:
		case chatIDRe.MatchString(id):
			chats = append(chats, id)
		case m.only == nil:
			loose = append(loose, n)
		}
	}
	if m.only != nil {
		chats = slices.DeleteFunc(chats, func(id string) bool { return !slices.Contains(m.only, id) })
	}
	if len(chats)+len(loose) == 0 {
		return nil
	}

	var dst folder
	err = m.locked(func() (err error) {
		if m.dst.f == nil {
			if m.dst, err = m.s.openDefaultFolder(projectsDir); err != nil {
				return stopErr{err}
			}
		}
		dst, err = m.target(m.dst, slug)
		return err
	})
	if notFolder(err) {
		// The person's link or file: writing through it is not ours to do.
		for _, id := range chats {
			m.taken(slug + "/" + id + ".jsonl")
		}
		for _, n := range loose {
			m.taken(slug + "/" + n)
		}
		return nil
	}
	if err != nil {
		return []error{err}
	}
	defer dst.close()
	if sameFolder(src, dst) {
		return nil // ~/.claude/projects leads here: the chats are in place
	}

	var errs []error
	before := m.res.Waiting
	for _, id := range chats {
		err := m.locked(func() error { return m.chat(src, dst, slug, id) })
		if err != nil {
			errs = append(errs, fmt.Errorf("account: chat %s/%s: %w", slug, id, err))
			if m.stops(err) {
				return errs
			}
		}
	}
	// Which chat a loose file belongs to is only in its content, so they wait
	// for every chat of the project.
	busy := func(u InUse) bool {
		return u.Slugs[slug] || slices.ContainsFunc(chats, func(id string) bool { return u.IDs[id] })
	}
	for _, n := range loose {
		err := m.locked(func() error {
			_, err := m.one(busy, src, dst, n, slug+"/"+n)
			return err
		})
		switch {
		case waits(err):
			if m.res.Waiting == before {
				m.res.Waiting++ // the live session: the caller must come back
			}
		case err != nil:
			errs = append(errs, fmt.Errorf("account: %s/%s: %w", slug, n, err))
			if m.stops(err) {
				return errs
			}
		}
	}
	return errs
}

// chat moves one chat and files it in the result.
func (m *chatMover) chat(src, dst folder, slug, id string) error {
	busy := func(u InUse) bool { return u.IDs[id] || u.Slugs[slug] }
	file := id + ".jsonl"
	st, state, err := look(m.ctx, src, dst, file)
	if err != nil {
		return err
	}
	switch state {
	case nameGone: // moved by another call since the listing
		return nil
	case nameStays:
		m.taken(slug + "/" + file)
		return nil
	}
	sides := []side{{src, dst, id, slug + "/" + id}}
	if sd, ok, err := m.history(id); err != nil {
		return err
	} else if ok {
		sides = append(sides, sd)
	}
	err = errSlow
	if state == nameFree {
		err = m.quick(busy, sides, src, dst, file)
	}
	if errors.Is(err, errSlow) {
		err = m.slow(busy, sides, src, dst, file, st, state)
	}
	switch {
	case err == nil:
		m.res.Chats++
		if m.h.Moved != nil {
			m.h.Moved(id)
		}
		return nil
	case waits(err):
		m.res.Waiting++
		return nil
	case errors.Is(err, errTaken):
		m.taken(slug + "/" + file)
		return nil
	}
	return err
}

var (
	// errInUse and errChanged leave the chat for a later run.
	errInUse   = errors.New("in use by a live session")
	errChanged = errors.New("it changed while it was moved")
	// errTaken: something took the target name since the look.
	errTaken = errors.New("the target name is taken")
	// errSlow: not a matter of renames alone; go file by file, and copy.
	errSlow = errors.New("needs the file by file move")
)

func waits(err error) bool {
	return errors.Is(err, errInUse) || errors.Is(err, errChanged) || errors.Is(err, ErrUsageData)
}

// side is one folder that belongs to a chat; label is its name in Taken.
type side struct {
	src, dst    folder
	name, label string
}

// history is the chat's file-history folder, if it has one.
func (m *chatMover) history(id string) (side, bool, error) {
	if m.srcHist.f == nil {
		return side{}, false, nil
	}
	if has, err := m.srcHist.has(id); err != nil || !has {
		return side{}, false, err
	}
	if m.dstHist.f == nil {
		var err error
		if m.dstHist, err = m.s.openDefaultFolder(historyDir); err != nil {
			return side{}, false, err
		}
	}
	return side{m.srcHist, m.dstHist, id, historyDir + "/" + id}, !sameFolder(m.srcHist, m.dstHist), nil
}

// paused runs fn while no usage pass runs, unless a live session holds the
// chat, asked here because waiting for the pass can take minutes.
func (m *chatMover) paused(busy func(InUse) bool, fn func(move func(from, to string) error) error) error {
	if m.noUsage != nil {
		return m.noUsage
	}
	ran := false
	var inner error
	err := m.h.Paused(m.ctx, func(move func(from, to string) error) error {
		ran = true
		inner = func() error {
			if err := m.ctx.Err(); err != nil {
				return stopErr{err}
			}
			u, err := m.h.InUse()
			if err != nil {
				return stopErr{fmt.Errorf("which chats are in use is not known: %w", err)}
			}
			if busy(u) {
				return errInUse
			}
			return fn(func(from, to string) error {
				if err := move(from, to); err != nil {
					return stopErr{fmt.Errorf("carrying its usage: %w", err)}
				}
				chatStep("carried")
				return nil
			})
		}()
		return inner
	})
	if cause := cmp.Or(inner, err); errors.Is(cause, ErrUsageData) {
		m.noUsage, m.res.Blocked = cause, BlockedUsageData
		return cause
	}
	if !ran {
		if err == nil {
			err = errors.New("the move did not run")
		}
		return stopErr{err}
	}
	return inner
}

// quick moves a chat whose target names are all free by renames alone, in one
// pause. errSlow when that does not do; folders already moved stay moved.
func (m *chatMover) quick(busy func(InUse) bool, sides []side, src, dst folder, file string) error {
	return m.paused(busy, func(move func(from, to string) error) error {
		for _, sd := range sides {
			has, err := sd.src.has(sd.name)
			if err != nil {
				return err
			}
			if !has {
				continue
			}
			if err := renameFolder(sd.src, sd.dst, sd.name, move); err != nil {
				return err
			}
		}
		return linkFile(src, dst, file, move)
	})
}

// slow moves a chat file by file.
func (m *chatMover) slow(busy func(InUse) bool, sides []side, src, dst folder, file string, st unix.Stat_t, state nameState) error {
	for _, sd := range sides {
		left, err := m.tree(busy, sd.src, sd.dst, sd.name, 0)
		if err != nil {
			return err
		}
		if left {
			m.taken(sd.label)
		}
	}
	return m.file(busy, src, dst, file, st, state)
}

// renameFolder moves a whole folder to a free name on the same disk. errSlow
// when the name is taken, the disk is another one, or something in the folder
// does not move.
func renameFolder(src, dst folder, name string, move func(from, to string) error) error {
	if has, err := dst.has(name); err != nil {
		return err
	} else if has || !onlyFiles(src, name, 0) {
		return errSlow
	}
	if err := move(src.key(name), dst.key(name)); err != nil {
		return err
	}
	if err := chatFS.rename(src.fd(), name, dst.fd(), name); err != nil {
		if errors.Is(err, unix.EEXIST) || errors.Is(err, unix.ENOTEMPTY) || needsCopy(err) {
			err = errSlow
		} else {
			err = fmt.Errorf("moving its folder: %w", err)
		}
		return cmp.Or(forget(dst, name, move), err)
	}
	chatStep("folder renamed")
	if onlyFiles(dst, name, 0) {
		return nil
	}
	// Something else came into it, or took its name, since the look.
	if err := chatFS.rename(dst.fd(), name, src.fd(), name); err != nil {
		return fmt.Errorf("putting its folder back: %w", err)
	}
	return cmp.Or(forget(dst, name, move), errChanged)
}

// onlyFiles reports whether name in d is a folder of nothing but regular files
// and such folders.
func onlyFiles(d folder, name string, depth int) bool {
	sub, err := d.open(name)
	if err != nil || depth > chatDepthMax {
		sub.close()
		return false
	}
	defer sub.close()
	names, err := sub.names()
	if err != nil {
		return false
	}
	for _, n := range names {
		st, err := sub.lstat(n)
		if err != nil || !(isType(st, unix.S_IFREG) || isType(st, unix.S_IFDIR) && onlyFiles(sub, n, depth+1)) {
			return false
		}
	}
	return true
}

// tree moves the folder name, into the folder of that name at the target when
// there is one. left says that something in it stays.
func (m *chatMover) tree(busy func(InUse) bool, src, dst folder, name string, depth int) (left bool, err error) {
	st, err := src.lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !isType(st, unix.S_IFDIR) || depth > chatDepthMax {
		return true, nil
	}
	err = m.paused(busy, func(move func(from, to string) error) error { return renameFolder(src, dst, name, move) })
	if !errors.Is(err, errSlow) {
		return false, err
	}
	from, err := src.open(name)
	if err != nil {
		return false, err
	}
	defer from.close()
	to, err := m.target(dst, name)
	if notFolder(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer to.close()
	if sameFolder(from, to) {
		return true, nil
	}
	names, err := from.names()
	if err != nil {
		return false, err
	}
	for _, n := range names {
		var stays bool
		if st, lerr := from.lstat(n); lerr == nil && isType(st, unix.S_IFDIR) {
			stays, err = m.tree(busy, from, to, n, depth+1)
		} else {
			stays, err = m.one(busy, from, to, n, "")
		}
		if err != nil {
			return false, err
		}
		left = left || stays
	}
	if left {
		return true, nil
	}
	err = unix.Unlinkat(src.fd(), name, unix.AT_REMOVEDIR)
	if errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
		return false, errChanged // a file came since the listing
	}
	chatStep("folder emptied")
	return false, err
}

// one looks at a single file and moves it. stays says it does not move; it is
// then listed as label, unless that is "".
func (m *chatMover) one(busy func(InUse) bool, src, dst folder, name, label string) (stays bool, err error) {
	st, state, err := look(m.ctx, src, dst, name)
	if err != nil || state == nameGone {
		return false, err
	}
	if state != nameStays {
		err = m.file(busy, src, dst, name, st, state)
		if !errors.Is(err, errTaken) {
			return false, err
		}
	}
	if label != "" {
		m.taken(label)
	}
	return true, nil
}

// file moves one regular file that look found st and state for.
func (m *chatMover) file(busy func(InUse) bool, src, dst folder, name string, st unix.Stat_t, state nameState) error {
	if state == nameOurs {
		// Its offsets were carried before it got its name at the target. The
		// target may be the person's own by now: whatever fails, it stays.
		return m.paused(busy, func(func(from, to string) error) error {
			if err := saved(dst, name); err != nil {
				return err
			}
			chatStep("target synced")
			return removeSource(src, dst, name, st)
		})
	}
	err := m.paused(busy, func(move func(from, to string) error) error { return linkFile(src, dst, name, move) })
	if !errors.Is(err, errSlow) {
		return err
	}
	tmp, st, err := m.stage(src, dst, name)
	if err != nil {
		return err
	}
	chatStep("copied")
	err = m.paused(busy, func(move func(from, to string) error) error {
		return publish(src, dst, tmp, name, st, move)
	})
	if err != nil {
		_ = dst.unlink(tmp)
	}
	return err
}

// linkFile moves a file to a free name on the same disk. A link never replaces
// a name. errSlow when the file has to be copied.
func linkFile(src, dst folder, name string, move func(from, to string) error) error {
	if has, err := dst.has(name); err != nil {
		return err
	} else if has {
		return errTaken // since the look; its own offsets must not be replaced
	}
	if err := move(src.key(name), dst.key(name)); err != nil {
		return err
	}
	if err := chatFS.link(src.fd(), name, dst.fd(), name); err != nil {
		if errors.Is(err, unix.EEXIST) {
			err = errTaken
		} else if needsCopy(err) {
			err = errSlow
		} else {
			err = fmt.Errorf("linking it at the target: %w", err)
		}
		return cmp.Or(forget(dst, name, move), err)
	}
	chatStep("linked")
	st, err := dst.lstat(name)
	if err != nil {
		return err
	}
	if !isType(st, unix.S_IFREG) {
		// Another thing took the name since the look. The source still has it.
		if err := dst.unlink(name); err != nil {
			return fmt.Errorf("taking a link back from the target: %w", err)
		}
		return cmp.Or(forget(dst, name, move), errChanged)
	}
	return finish(src, dst, name, st, move)
}

// finish removes the source of a file that just got its name at the target.
// When it cannot, the new name goes again: under two names the usage of what is
// written next would count twice.
func finish(src, dst folder, name string, st unix.Stat_t, move func(from, to string) error) error {
	if err := removeSource(src, dst, name, st); err != nil {
		return undo(src, dst, name, err, move)
	}
	return nil
}

// removeSource removes the source, if it is still what the target holds: the
// very same file, or unchanged since st, when it was copied or compared. A
// source that is gone is done too: the target is the only copy. What is written
// between this check and the unlink, some microseconds, is not seen.
func removeSource(src, dst folder, name string, st unix.Stat_t) error {
	now, err := src.lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	to, err := dst.lstat(name)
	if err != nil {
		return errors.Join(errChanged, err)
	}
	if !sameFile(now, to) && (changed(st, now) || !isType(to, unix.S_IFREG) || to.Size < st.Size) {
		return errChanged
	}
	if err := src.unlink(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing it from the account folder: %w", err)
	}
	chatStep("source removed")
	return nil
}

// undo takes the name just given at the target away again, because of cause,
// and with it the offsets carried there. Only while the source holds all the
// target does: else each has bytes the other lacks and both stay, as two files
// whose usage counts apart from here on.
func undo(src, dst folder, name string, cause error, move func(from, to string) error) error {
	// ctx may be what ended; this must be answered all the same.
	_, state, err := look(context.Background(), dst, src, name)
	if err != nil {
		return errors.Join(cause, err)
	}
	if state != nameOurs {
		if waits(cause) {
			return errTaken
		}
		return cause
	}
	if err := dst.unlink(name); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, forget(dst, name, move))
}

// forget drops the offsets carried to a name that did not come to hold our
// file, so what is there, or comes there, is counted from its start. It is a
// carry from a name that never has any.
func forget(dst folder, name string, move func(from, to string) error) error {
	return move(dst.key(chatTmpPrefix), dst.key(name))
}

// saved puts a finished file and its name on disk.
func saved(d folder, name string) error {
	f, _, err := d.openFile(name)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := chatFS.sync(f); err != nil {
		return fmt.Errorf("saving the target: %w", err)
	}
	if err := chatFS.sync(d.f); err != nil {
		return fmt.Errorf("saving the target folder: %w", err)
	}
	return nil
}

// needsCopy reports whether a link or rename failed because the two folders
// are on different disks, or the disk has no hard links.
func needsCopy(err error) bool {
	for _, e := range []error{unix.EXDEV, unix.EPERM, unix.ENOTSUP, unix.EOPNOTSUPP, unix.ENOSYS, unix.EMLINK} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// stage copies a file to a temp name beside its target: same bytes (read back
// and compared), same mtime, 0600, on disk. st is the source as it was copied.
// Nothing is left on an error.
func (m *chatMover) stage(src, dst folder, name string) (_ string, st unix.Stat_t, err error) {
	in, st, err := src.openFile(name)
	if err != nil {
		return "", st, err
	}
	defer in.Close()
	var r [6]byte
	if _, err := rand.Read(r[:]); err != nil {
		return "", st, err
	}
	tmp := m.tmp + hex.EncodeToString(r[:])
	fd, err := unix.Openat(dst.fd(), tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return "", st, fmt.Errorf("copying it: %w", err)
	}
	out := os.NewFile(uintptr(fd), dst.key(tmp))
	defer func() {
		if err != nil {
			_ = dst.unlink(tmp)
		}
	}()
	want := sha256.New()
	n, err := io.Copy(io.MultiWriter(chatFS.out(out), want), ctxReader{m.ctx, in})
	if err == nil {
		err = out.Chmod(0o600)
	}
	if err == nil {
		err = unix.UtimesNanoAt(dst.fd(), tmp, []unix.Timespec{st.Mtim, st.Mtim}, unix.AT_SYMLINK_NOFOLLOW)
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", st, fmt.Errorf("copying it: %w", err)
	}
	back, _, err := dst.openFile(tmp)
	if err != nil {
		return "", st, err
	}
	defer back.Close()
	got := sha256.New()
	if _, err := io.Copy(got, ctxReader{m.ctx, back}); err != nil {
		return "", st, err
	}
	if [32]byte(got.Sum(nil)) != [32]byte(want.Sum(nil)) {
		return "", st, errors.New("the copy differs from the chat")
	}
	if now, err := src.lstat(name); err != nil || n != st.Size || changed(st, now) {
		return "", st, errors.Join(errChanged, err)
	}
	return tmp, st, nil
}

// publish gives a staged copy its name and removes the source.
func publish(src, dst folder, tmp, name string, st unix.Stat_t, move func(from, to string) error) error {
	if now, err := src.lstat(name); err != nil || changed(st, now) {
		return errors.Join(errChanged, err)
	}
	if has, err := dst.has(name); err != nil {
		return err
	} else if has {
		return errTaken // since the look; its own offsets must not be replaced
	}
	if err := move(src.key(name), dst.key(name)); err != nil {
		return err
	}
	// Again, for NoReplace's fallback: the carry can take a while.
	has, err := dst.has(name)
	if err == nil && has {
		err = errTaken
	}
	if err == nil {
		err = chatFS.name(dst.fd(), tmp, dst.fd(), name)
		if errors.Is(err, unix.EEXIST) {
			err = errTaken
		} else if err != nil {
			err = fmt.Errorf("naming the copy: %w", err)
		}
	}
	if err != nil {
		return cmp.Or(forget(dst, name, move), err)
	}
	chatStep("published")
	// The new name must be on disk before the only other copy goes.
	if err := chatFS.sync(dst.f); err != nil {
		return undo(src, dst, name, fmt.Errorf("saving the target folder: %w", err), move)
	}
	return finish(src, dst, name, st, move)
}

// target opens the folder name in d, made 0700 when missing, and removes what
// an interrupted copy of ours left in it.
func (m *chatMover) target(d folder, name string) (folder, error) {
	err := unix.Mkdirat(d.fd(), name, 0o700)
	if err == nil {
		_ = d.f.Sync()      // before a copy in it becomes the only one
		return d.open(name) // new: nothing in it, and listed as name
	}
	if !errors.Is(err, unix.EEXIST) {
		return folder{}, err
	}
	t, err := d.open(name)
	if err != nil {
		return folder{}, err
	}
	names, err := t.names()
	if err != nil {
		t.close()
		return folder{}, err
	}
	for _, n := range names {
		if strings.HasPrefix(n, m.tmp) {
			_ = t.unlink(n)
		}
	}
	listed, err := d.names()
	if err != nil {
		t.close()
		return folder{}, err
	}
	t.path = d.key(listedAs(listed, name))
	return t, nil
}

// listedAs is name as its folder lists it. A disk that ignores letter case
// opens a folder made under another case, and a usage pass keys what is in it
// by the name it lists.
func listedAs(names []string, name string) string {
	if !slices.Contains(names, name) {
		for _, n := range names {
			if strings.EqualFold(n, name) {
				return n
			}
		}
	}
	return name
}

// openDefaultFolder opens sub of the default config dir, made 0700 when
// missing. The person's own link there is resolved, as for project memory.
func (s *Store) openDefaultFolder(sub string) (folder, error) {
	p := filepath.Join(s.defaultDir, sub)
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return folder{}, err
		}
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return folder{}, err
	}
	f, err := os.OpenFile(real, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if err != nil {
		return folder{}, err
	}
	return folder{f, p}, nil
}

// nameState is what look found for one name.
type nameState int

const (
	nameGone  nameState = iota // not in the source
	nameFree                   // a file, and the target name is free
	nameOurs                   // the target already holds all of it
	nameStays                  // not a regular file, or the target holds something else
)

// look compares a name in both folders. The target holds all of the source
// when both are one file (a move stopped between its link and its unlink) or
// the source's bytes are the start of the target's: a copy we finished, which
// the person may have gone on writing to since.
func look(ctx context.Context, src, dst folder, name string) (unix.Stat_t, nameState, error) {
	st, err := src.lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nameGone, nil
	}
	if err != nil {
		return st, nameGone, err
	}
	if !isType(st, unix.S_IFREG) {
		return st, nameStays, nil
	}
	to, err := dst.lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nameFree, nil
	}
	if err != nil {
		return st, nameGone, err
	}
	if !isType(to, unix.S_IFREG) || to.Size < st.Size {
		return st, nameStays, nil
	}
	if sameFile(st, to) {
		if st.Nlink < 2 {
			return st, nameStays, nil // one name seen twice: removing it would lose the file
		}
		return st, nameOurs, nil
	}
	same, err := startsWith(ctx, src, dst, name)
	if err != nil {
		return st, nameGone, err
	}
	if !same {
		return st, nameStays, nil
	}
	return st, nameOurs, nil
}

// startsWith reports whether dst's file starts with all bytes of src's.
func startsWith(ctx context.Context, src, dst folder, name string) (bool, error) {
	a, _, err := src.openFile(name)
	if err != nil {
		return false, err
	}
	defer a.Close()
	b, _, err := dst.openFile(name)
	if err != nil {
		return false, err
	}
	defer b.Close()
	ba, bb := make([]byte, 128<<10), make([]byte, 128<<10)
	for {
		n, err := io.ReadFull(ctxReader{ctx, a}, ba)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return false, err
		}
		if n > 0 {
			if _, berr := io.ReadFull(b, bb[:n]); berr == io.EOF || berr == io.ErrUnexpectedEOF {
				return false, nil
			} else if berr != nil {
				return false, berr
			}
			if string(ba[:n]) != string(bb[:n]) {
				return false, nil
			}
		}
		if err != nil {
			return true, nil
		}
	}
}

// ctxReader ends a long read when ctx does.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// folder is an open folder. path is how usage rows and messages spell it; it
// is never opened.
type folder struct {
	f    *os.File
	path string
}

func (d folder) fd() int                { return int(d.f.Fd()) }
func (d folder) key(name string) string { return filepath.Join(d.path, name) }

func (d folder) close() {
	if d.f != nil {
		d.f.Close()
	}
}

func (d folder) names() ([]string, error) {
	l, err := chatFS.list(d)
	slices.Sort(l)
	return l, err
}

func (d folder) lstat(name string) (st unix.Stat_t, err error) {
	if err := unix.Fstatat(d.fd(), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return st, &fs.PathError{Op: "lstat", Path: d.key(name), Err: err}
	}
	return st, nil
}

// has reports whether d has the name, whatever is there.
func (d folder) has(name string) (bool, error) {
	_, err := d.lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// open opens the real folder name; notFolder(err) when it is anything else.
func (d folder) open(name string) (folder, error) {
	fd, err := unix.Openat(d.fd(), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return folder{}, &fs.PathError{Op: "open", Path: d.key(name), Err: err}
	}
	return folder{os.NewFile(uintptr(fd), d.key(name)), d.key(name)}, nil
}

func notFolder(err error) bool { return errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) }

// openFile opens the regular file name for reading.
func (d folder) openFile(name string) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	fd, err := unix.Openat(d.fd(), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err == nil {
		if err = unix.Fstat(fd, &st); err == nil && !isType(st, unix.S_IFREG) {
			err = errors.New("not a regular file")
		}
		if err != nil {
			unix.Close(fd)
		}
	}
	if err != nil {
		return nil, st, &fs.PathError{Op: "open", Path: d.key(name), Err: err}
	}
	return os.NewFile(uintptr(fd), d.key(name)), st, nil
}

func (d folder) unlink(name string) error {
	if err := unix.Unlinkat(d.fd(), name, 0); err != nil {
		return &fs.PathError{Op: "remove", Path: d.key(name), Err: err}
	}
	return nil
}

func isType(st unix.Stat_t, t uint32) bool { return uint32(st.Mode)&unix.S_IFMT == t }

func sameFile(a, b unix.Stat_t) bool { return a.Dev == b.Dev && a.Ino == b.Ino }

// changed reports whether a is not the file, or not the content, b is.
func changed(a, b unix.Stat_t) bool {
	return !sameFile(a, b) || a.Size != b.Size || a.Mtim != b.Mtim
}

func sameFolder(a, b folder) bool {
	var sa, sb unix.Stat_t
	return unix.Fstat(a.fd(), &sa) == nil && unix.Fstat(b.fd(), &sb) == nil && sameFile(sa, sb)
}
